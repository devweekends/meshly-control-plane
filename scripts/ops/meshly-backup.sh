#!/bin/bash
# meshly-backup: keep an encrypted copy of what must survive off this server.
#
# backup-setup.sh installs it as /opt/meshly/bin/meshly-backup, with a timer
# that runs it every 6 hours. One backup is one file in an S3-style bucket: the
# database, /etc/meshly (SECRETS_KEY and the other settings), and nginx's and
# Let's Encrypt's files. It is encrypted to a certificate whose private key is
# never on this server, so neither the server nor the bucket can open it.
# restore.sh opens one, and tests that it restores.
#
#   meshly-backup run      make a backup now and upload it
#   meshly-backup status   when the last one worked; fails if that is over 13 hours ago
#
# Settings are in /etc/meshly/backup.env (root only), written by backup-setup.sh.
set -euo pipefail
umask 077

ENV_FILE=/etc/meshly/backup.env
CERT=/etc/meshly/backup-cert.pem
STATE=/var/lib/meshly-backup
MAX_AGE=$((13 * 3600)) # two runs missed, and an hour

# Cloudflare R2's free plan, a month: 10 GB stored, 1 million writes (class A),
# 10 million reads (class B), free deletes and downloads. It bills what is over
# instead of refusing it, so this script keeps to it:
#   storage   BACKUP_MAX_MB, 9000 unless set: the oldest backups are deleted to
#             make room before a new one is sent (room)
#   writes    MAX_RUNS uploads in 31 days. The biggest upload allowed, 9 GB in
#             8 MB parts, each tried 3 times, is under 3,400 writes, so even
#             250 of those stay under 1 million. Usual: 124 uploads, a few each
#   reads     none: it never lists or reads the bucket
MAX_RUNS=250
KEPT=$((16 * 86400))         # the bucket's own rule deletes at 15 days, within a day
LOCKED=$((7 * 86400 + 3600)) # the bucket's lock rule: nothing younger can be deleted

BACKUP_S3=""       # s3://bucket/prefix
BACKUP_ENDPOINT="" # empty = AWS
BACKUP_REGION=""
BACKUP_ACCESS_KEY=""
BACKUP_SECRET_KEY=""
BACKUP_DB=cc
BACKUP_MAX_MB=9000 # the most the bucket may hold; 0 = no limit, and R2 may send a bill
BACKUP_PING_URL="" # asked after each backup that worked, so a monitor notices silence

die() { printf 'meshly-backup: %s\n' "$*" >&2; exit 1; }

# KEY=value lines, read as text, never run.
settings() {
  [ -r "$ENV_FILE" ] || die "$ENV_FILE is missing: run backup-setup.sh"
  local k v
  while IFS='=' read -r k v || [ -n "$k" ]; do
    case $k in
    BACKUP_S3 | BACKUP_ENDPOINT | BACKUP_REGION | BACKUP_ACCESS_KEY | BACKUP_SECRET_KEY | BACKUP_DB | BACKUP_MAX_MB | BACKUP_PING_URL) printf -v "$k" '%s' "$v" ;;
    esac
  done <"$ENV_FILE"
  [[ $BACKUP_S3 =~ ^s3://[a-z0-9.-]+(/[A-Za-z0-9._/-]+)?$ ]] || die "BACKUP_S3 in $ENV_FILE isn't s3://bucket/prefix"
  [[ $BACKUP_DB =~ ^[A-Za-z0-9_]+$ ]] || die "BACKUP_DB in $ENV_FILE has odd characters"
  [[ $BACKUP_MAX_MB =~ ^[0-9]{1,9}$ ]] || die "BACKUP_MAX_MB in $ENV_FILE isn't a whole number"
  [ -s "$CERT" ] || die "$CERT is missing: run backup-setup.sh"
}

# The keys go in the environment, so they never show in the process list.
s3() {
  local args=(s3 "$1" --only-show-errors)
  [ -z "$BACKUP_ENDPOINT" ] || args+=(--endpoint-url "$BACKUP_ENDPOINT")
  shift
  AWS_ACCESS_KEY_ID=$BACKUP_ACCESS_KEY AWS_SECRET_ACCESS_KEY=$BACKUP_SECRET_KEY \
    AWS_DEFAULT_REGION=${BACKUP_REGION:-us-east-1} AWS_EC2_METADATA_DISABLED=true \
    AWS_MAX_ATTEMPTS=3 aws "${args[@]}" "$@"
}

# Counts this run, and refuses it when the month's uploads are used up. Failed
# ones count too: they also send requests.
count_run() {
  local now
  now=$(date +%s)
  touch "$STATE/runs"
  awk -v from=$((now - 31 * 86400)) '$1 > from' "$STATE/runs" >"$STATE/runs.new"
  mv "$STATE/runs.new" "$STATE/runs"
  [ "$(wc -l <"$STATE/runs")" -lt "$MAX_RUNS" ] || die "$MAX_RUNS uploads in 31 days: stopping here, to stay in the free plan"
  echo "$now" >>"$STATE/runs"
}

# room SIZE: make room for a file of SIZE bytes, deleting the oldest backups
# if need be, or say no. The bucket is never asked: $STATE/uploads lists what
# it holds, oldest first, as "time bytes name". The bucket's lock rule keeps the
# last 7 days from being deleted, by us or by whoever takes this server, so
# backups that grow a lot are spaced out to fit those 7 days.
room() {
  local size=$1 max=$((BACKUP_MAX_MB * 1000000)) now last held apart t name
  now=$(date +%s)
  touch "$STATE/uploads"
  awk -v from=$((now - KEPT)) '$1 > from' "$STATE/uploads" >"$STATE/uploads.new"
  mv "$STATE/uploads.new" "$STATE/uploads"
  [ "$max" -gt 0 ] || return 0

  last=$(tail -n 1 "$STATE/uploads" | cut -d' ' -f1)
  apart=$((size * LOCKED / max))
  if [ "$size" -gt "$max" ] || [ $((now - ${last:-0})) -lt "$apart" ]; then
    echo "not uploaded, to stay under $BACKUP_MAX_MB MB: at $((size / 1000000)) MB each, backups must be $((apart / 3600 + 1)) hours apart"
    return 1
  fi
  while :; do
    held=$(awk '{ n += $2 } END { printf "%.0f", n }' "$STATE/uploads")
    [ $((held + size)) -gt "$max" ] || return 0
    read -r t _ name <"$STATE/uploads"
    if [ $((now - t)) -le "$LOCKED" ]; then
      echo "not uploaded, to stay under $BACKUP_MAX_MB MB: the oldest backup is still locked, so it can't make room yet"
      return 1
    fi
    s3 rm "${BACKUP_S3%/}/$name" || die "couldn't delete $name to make room, so nothing was uploaded"
    sed 1d "$STATE/uploads" >"$STATE/uploads.new"
    mv "$STATE/uploads.new" "$STATE/uploads"
    echo "deleted $name to make room"
  done
}

run() {
  local size
  local name f paths=()
  name=meshly-$(date -u +%Y%m%dT%H%M%SZ)
  mkdir -p "$T/$name"

  # A dump from one moment, taken while the control plane runs. Listing it
  # proves the file is whole enough to read; restore.sh proves the rest.
  runuser -u postgres -- pg_dump --format=custom "$BACKUP_DB" >"$T/$name/db.dump" || die "pg_dump failed"
  pg_restore --list "$T/$name/db.dump" >"$T/list" || die "the dump can't be read back"
  grep -q 'TABLE DATA' "$T/list" || die "the dump holds no tables: is $BACKUP_DB the right database?"

  # This tool's own settings stay out: whoever opens a backup needs no key to the bucket.
  for f in etc/meshly etc/nginx/conf.d etc/nginx/meshlycloud etc/letsencrypt; do
    if [ -e "/$f" ]; then paths+=("$f"); else echo "not on this server, so not in the backup: /$f"; fi
  done
  tar -C / --exclude=etc/meshly/backup.env -cf "$T/$name/files.tar" "${paths[@]}"
  (cd "$T/$name" && sha256sum db.dump files.tar >SHA256SUMS)

  tar -C "$T" -cf - "$name" |
    openssl cms -encrypt -binary -stream -aes-256-gcm -outform DER -out "$T/$name.tar.cms" "$CERT" ||
    die "encrypting failed"
  rm -rf "${T:?}/$name"

  size=$(wc -c <"$T/$name.tar.cms" | tr -d ' ')
  room "$size" || return 0

  count_run
  s3 cp "$T/$name.tar.cms" "${BACKUP_S3%/}/$name.tar.cms" || die "the upload failed"

  date +%s >"$STATE/last-ok"
  echo "$(date +%s) $size $name.tar.cms" >>"$STATE/uploads"
  echo "${BACKUP_S3%/}/$name.tar.cms" >"$STATE/last-name"
  echo "backed up to ${BACKUP_S3%/}/$name.tar.cms ($(du -h "$T/$name.tar.cms" | cut -f1))"
  if [ -n "$BACKUP_PING_URL" ]; then
    curl -fsS --max-time 10 --retry 2 -o /dev/null "$BACKUP_PING_URL" || echo "the backup is safe, but the monitor didn't answer"
  fi
}

status() {
  [ -s "$STATE/last-ok" ] || die "no backup has worked yet"
  local age=$(($(date +%s) - $(cat "$STATE/last-ok")))
  echo "last backup: $(cat "$STATE/last-name"), $((age / 3600)) h $((age % 3600 / 60)) min ago"
  if [ -s "$STATE/uploads" ]; then
    echo "in the bucket: $(wc -l <"$STATE/uploads" | tr -d ' ') backups, $(awk '{ n += $2 } END { printf "%.0f", n / 1e6 }' "$STATE/uploads") MB; uploads in 31 days: $(wc -l <"$STATE/runs" | tr -d ' ') of $MAX_RUNS"
  fi
  [ "$age" -le "$MAX_AGE" ] || die "that is too old: it failed, or backups outgrew BACKUP_MAX_MB. See journalctl -u meshly-backup"
}

[ "$(id -u)" = 0 ] || die "run it as root: sudo meshly-backup ${1:-status}"
install -d -m 700 "$STATE"
case ${1:-} in
run)
  settings
  exec 9>"$STATE/lock"
  flock -n 9 || die "a backup is already running"
  # The lock is ours, so any folder here is from a run that was killed.
  rm -rf "$STATE"/tmp.*
  T=$(mktemp -d "$STATE/tmp.XXXXXX")
  trap 'rm -rf "$T"' EXIT
  run
  ;;
status) status ;;
*) echo "usage: meshly-backup run | status" >&2; exit 2 ;;
esac
