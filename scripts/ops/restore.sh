#!/bin/bash
# restore.sh: open and test the backups meshly-backup makes. For your own
# computer, never the main server: it needs the private key. Needs OpenSSL 3
# or later; "test" also needs PostgreSQL's programs, the server's version or newer.
#
#   restore.sh keygen DIR          make backup-key.pem (asks for a passphrase) and backup-cert.pem
#   restore.sh test FILE KEY       restore into a throw-away PostgreSQL, check it, delete it
#   restore.sh open FILE KEY DIR   decrypt into the new folder DIR, for a real restore
#
# A test changes no database but its own. docs/operations.md has the steps for
# putting a lost server back.
set -euo pipefail
umask 077
die() { printf 'restore: %s\n' "$*" >&2; exit 1; }
usage() { sed -n '6,8p' "$0" | sed 's/^# *//' >&2; exit 2; }

sums() { if command -v sha256sum >/dev/null; then sha256sum -c "$@"; else shasum -a 256 -c "$@"; fi; }

keygen() {
  mkdir -p "$1"
  [ ! -e "$1/backup-key.pem" ] || die "$1/backup-key.pem exists: a new key can't open old backups, so it isn't replaced"
  openssl req -x509 -newkey rsa:4096 -sha256 -days 3650 -subj "/CN=meshly backups" \
    -keyout "$1/backup-key.pem" -out "$1/backup-cert.pem"
  echo "made $1/backup-cert.pem (goes to the server) and $1/backup-key.pem (never does)."
  echo "Keep the key and its passphrase in two safe places: without them no backup opens."
}

unpack() { # unpack FILE KEY DIR: DIR gets db.dump and files.tar, checked
  [ -f "$1" ] || die "no file $1"
  [ -f "$2" ] || die "no key $2"
  openssl cms -decrypt -binary -inform DER -in "$1" -inkey "$2" -out "$3/backup.tar" ||
    die "it doesn't open: another key, a wrong passphrase, a damaged file, or an OpenSSL older than 3"
  tar -C "$3" --strip-components=1 -xf "$3/backup.tar"
  rm "$3/backup.tar"
  (cd "$3" && sums SHA256SUMS) || die "a file in the backup is damaged"
}

test_backup() {
  local c n
  for c in initdb pg_ctl pg_restore psql; do command -v $c >/dev/null || die "missing: $c (PostgreSQL's programs)"; done
  [ "$(id -u)" != 0 ] || die "run it as yourself, not root: PostgreSQL refuses root"
  T=$(mktemp -d /tmp/meshly-restore.XXXXXX)
  trap 'pg_ctl -D "$T/pg" -m immediate stop >/dev/null 2>&1 || true; rm -rf "$T"' EXIT
  mkdir "$T/b"
  unpack "$1" "$2" "$T/b"

  tar -xOf "$T/b/files.tar" etc/meshly/meshly.env | grep -Eq '^SECRETS_KEY=.+' ||
    die "the backup has no SECRETS_KEY, so stored secrets couldn't be opened"

  # Its own server, on a socket in its own folder: no port, no other database.
  initdb -D "$T/pg" -U postgres -A trust -E UTF8 --no-sync >/dev/null
  pg_ctl -D "$T/pg" -w -l "$T/pg.log" -o "-c listen_addresses='' -k $T" start >/dev/null || die "PostgreSQL didn't start: $(tail -1 "$T/pg.log")"
  createdb -h "$T" -U postgres cc
  pg_restore -h "$T" -U postgres -d cc --no-owner --no-privileges --exit-on-error "$T/b/db.dump" || die "the database doesn't restore"

  for c in users orgs machines workloads; do
    n=$(psql -h "$T" -U postgres -d cc -Atqc "SELECT count(*) FROM $c") || die "table $c is missing"
    echo "$c: $n"
    [ "$c" != users ] || [ "$n" -gt 0 ] || die "no users in it: this isn't the live database"
  done
  echo "OK: this backup restores"
}

case ${1:-} in
keygen) [ $# = 2 ] || usage; keygen "$2" ;;
test) [ $# = 3 ] || usage; test_backup "$2" "$3" ;;
open)
  [ $# = 4 ] || usage
  mkdir "$4" || die "$4 must be a new folder"
  unpack "$2" "$3" "$4"
  echo "opened in $4. It holds the live secrets: delete it when you are done"
  ;;
*) usage ;;
esac
