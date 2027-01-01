#!/bin/bash
# meshly-deploy: put the newest tested build of a branch live on this server.
#
# cd-setup.sh installs it as /opt/meshly/bin/meshly-deploy, with a timer that
# runs "meshly-deploy check" every minute. GitHub can't reach in: this server
# asks GitHub's API, with a read-only token, for CI's newest run on the branch,
# and installs that run's release bundle only when the run passed and its
# commit is still the branch's tip. Before installing it saves the database and
# the live control plane, and it puts the old control plane back if the new one
# doesn't answer.
#
#   meshly-deploy check [--dry-run]  deploy the branch's newest tested build if it isn't live;
#                                    --dry-run downloads and checks it, installs nothing
#   meshly-deploy status             what is live, and what the last check found
#   meshly-deploy pause | resume     stop or start automatic deploys
#   meshly-deploy rollback           put back what was live before the last deploy
#
# Settings are in /etc/meshly/deploy.env (root only), written by cd-setup.sh.
set -euo pipefail
umask 022

ENV_FILE=/etc/meshly/deploy.env
BIN=/opt/meshly/bin           # controlplane; controlplane.prev after a deploy
DL=/opt/meshly/download       # what providers download; download.prev after a deploy
STATE=/var/lib/meshly-deploy  # live, prev, paused, skip/, history, last-note
BACKUPS=/var/backups/meshly   # a database dump before each deploy
SERVICE=meshly-cp
HEALTH=http://127.0.0.1:8080/login
WAIT=30                       # seconds a new control plane has to answer
KEEP=5                        # database dumps kept
ARTIFACT=meshly-release       # the CI job's artifact name (.github/workflows/ci.yml)

DEPLOY_TOKEN=""
DEPLOY_REPO=devweekends/meshly-control-plane
DEPLOY_BRANCH=main
DEPLOY_WORKFLOW=ci.yml
DEPLOY_DB=cc                  # empty = no database dump before a deploy
DEPLOY_API=https://api.github.com

log() { printf '%s\n' "$*"; }
die() { printf 'meshly-deploy: %s\n' "$*" >&2; exit 1; }

# The timer runs a check every minute: say each finding once, not every
# minute. In a terminal, always say it.
note() {
  if [ -t 1 ] || [ "$(cat "$STATE/last-note" 2>/dev/null)" != "$*" ]; then
    log "$*"
  fi
  printf '%s\n' "$*" >"$STATE/last-note"
}

history() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" >>"$STATE/history"; }

skip() { # skip SHA REASON: never deploy this commit by itself again
  mkdir -p "$STATE/skip"
  printf '%s\n' "$2" >"$STATE/skip/$1"
  history "${1:0:7} skipped: $2"
}

# KEY=value lines, read as text, never run.
settings() {
  [ -r "$ENV_FILE" ] || die "$ENV_FILE is missing: run cd-setup.sh"
  local k v
  while IFS='=' read -r k v || [ -n "$k" ]; do
    case $k in
    DEPLOY_TOKEN | DEPLOY_REPO | DEPLOY_BRANCH | DEPLOY_WORKFLOW | DEPLOY_DB | DEPLOY_API) printf -v "$k" '%s' "$v" ;;
    esac
  done <"$ENV_FILE"
  [ -n "$DEPLOY_TOKEN" ] || die "DEPLOY_TOKEN is empty in $ENV_FILE"
  [[ $DEPLOY_REPO =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || die "DEPLOY_REPO in $ENV_FILE isn't owner/name"
  [[ $DEPLOY_BRANCH =~ ^[A-Za-z0-9_./-]+$ ]] || die "DEPLOY_BRANCH in $ENV_FILE has odd characters"
  [[ $DEPLOY_WORKFLOW =~ ^[A-Za-z0-9_.-]+$ ]] || die "DEPLOY_WORKFLOW in $ENV_FILE isn't a file name"
  [[ $DEPLOY_DB =~ ^[A-Za-z0-9_]*$ ]] || die "DEPLOY_DB in $ENV_FILE has odd characters"
  [[ $DEPLOY_API =~ ^https:// ]] || die "DEPLOY_API in $ENV_FILE must be https"
}

# GET from GitHub's API for the repository. The token goes in on stdin, so it
# never shows in the process list, and curl doesn't pass it on when GitHub
# redirects a download to its storage.
api() {
  local path=$1
  shift
  curl --fail --silent --show-error --location --proto =https --proto-redir =https \
    --connect-timeout 10 --max-time 60 \
    -H @- -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' \
    "$@" "$DEPLOY_API/repos/$DEPLOY_REPO/$path" <<<"Authorization: Bearer $DEPLOY_TOKEN"
}

# jget FILE PATH...: print values from a JSON file, one line each. A PATH is
# dotted, e.g. workflow_runs.0.head_sha; missing or null prints an empty line.
jget() {
  python3 - "$@" <<'PY'
import json, sys
try:
    doc = json.load(open(sys.argv[1]))
except ValueError:
    doc = None
for path in sys.argv[2:]:
    v = doc
    for k in path.split("."):
        if isinstance(v, list) and k.isdigit() and int(k) < len(v):
            v = v[int(k)]
        elif isinstance(v, dict):
            v = v.get(k)
        else:
            v = None
    print("" if v is None else str(v).lower() if isinstance(v, bool) else v)
PY
}

# unbundle ZIP DIR SHA: take the bundle's files out of GitHub's zip, and check
# them against the commit and their checksums. A bundle holds the control
# plane, COMMIT, SHA256SUMS, VERSION (the agent release's name, which the
# control plane reads from the downloads folder, decision 0057), and what
# providers download: Meshly.zip, the agent, the lab tools (labs-linux-*.tar.gz,
# labs-pvm-linux-amd64.tar.gz), and the CLI for each system,
# named meshly-* (or ccloud-*, its name before 2026-11-23, decision 0033), as
# is Meshly's gateway (meshly-gateway-amd64 and -arm64, decision 0044). Any
# other name is refused.
unbundle() {
  local zip=$1 dir=$2 sha=$3
  python3 - "$zip" "$dir" <<'PY' || return 1
import re, shutil, sys, zipfile
zpath, out = sys.argv[1], sys.argv[2]
allowed = re.compile(r"controlplane|COMMIT|SHA256SUMS|VERSION|Meshly\.zip|agent-linux-(amd64|arm64)|labs-linux-(amd64|arm64)\.tar\.gz|labs-pvm-linux-amd64\.tar\.gz|(meshly|ccloud)-[a-z0-9]+-[a-z0-9]+(\.exe)?")
needed = {"controlplane", "COMMIT", "SHA256SUMS", "Meshly.zip", "agent-linux-amd64"}
with zipfile.ZipFile(zpath) as z:
    names = z.namelist()
    odd = sorted(n for n in names if not allowed.fullmatch(n))
    if odd:
        sys.exit("the bundle holds files it shouldn't: " + " ".join(odd))
    if len(set(names)) != len(names):
        sys.exit("the bundle holds a file twice")
    if needed - set(names):
        sys.exit("the bundle lacks " + " ".join(sorted(needed - set(names))))
    if not {"meshly-linux-amd64", "ccloud-linux-amd64"} & set(names):
        sys.exit("the bundle lacks the CLI for Linux (meshly-linux-amd64)")
    for n in names:
        with z.open(n) as src, open(out + "/" + n, "wb") as dst:
            shutil.copyfileobj(src, dst)
PY
  if [ "$(cat "$dir/COMMIT")" != "$sha" ]; then
    echo "the bundle says it is commit $(head -c 40 "$dir/COMMIT")"
    return 1
  fi
  local listed expected
  listed=$(awk '{print $2}' "$dir/SHA256SUMS" | sort | tr '\n' ' ')
  expected=$(cd "$dir" && ls -1 | grep -vx SHA256SUMS | sort | tr '\n' ' ')
  if [ "$listed" != "$expected" ]; then
    echo "SHA256SUMS lists $listed"
    return 1
  fi
  local bad
  if ! bad=$(cd "$dir" && sha256sum --check --strict --quiet SHA256SUMS 2>/dev/null); then
    echo "$(printf '%s\n' "$bad" | sed 's/: FAILED.*//' | tr '\n' ' ')doesn't match SHA256SUMS"
    return 1
  fi
}

# A custom-format dump of the database, so a deploy that changes the tables can
# be undone. Kept until $KEEP newer ones exist. Says what it did, or why not.
backup_db() {
  [ -n "$DEPLOY_DB" ] || return 0
  command -v pg_dump >/dev/null || {
    echo "the database backup failed: pg_dump is missing"
    return 1
  }
  install -d -m 700 "$BACKUPS"
  local f
  f="$BACKUPS/before-$1-$(date -u +%Y%m%d-%H%M%S).dump"
  if ! (umask 077 && runuser -u postgres -- pg_dump --format=custom "$DEPLOY_DB" >"$f.part" 2>"$T/pg_dump.err"); then
    rm -f "$f.part"
    echo "the database backup failed: $(tail -1 "$T/pg_dump.err")"
    return 1
  fi
  mv "$f.part" "$f"
  local old
  for old in $(ls -1t "$BACKUPS"/before-*.dump | tail -n +$((KEEP + 1))); do rm -f "$old"; done
  echo "database saved to $f ($(du -h "$f" | cut -f1))"
}

install_cp() { # install_cp FILE: make FILE the control plane and restart it
  install -m 755 "$1" "$BIN/controlplane.new"
  mv -f "$BIN/controlplane.new" "$BIN/controlplane"
  systemctl restart "$SERVICE" 9>&- || true # 9 is the lock: nothing started here may keep it
}

install_downloads() { # install_downloads DIR: the bundle's files for providers
  local f n
  for f in "$1"/*; do
    n=${f##*/}
    case $n in controlplane | COMMIT | SHA256SUMS) continue ;; esac
    install -m 644 "$f" "$DL/.$n.new"
    mv -f "$DL/.$n.new" "$DL/$n"
  done
}

restore_downloads() { # the downloads folder exactly as it was before the last deploy
  [ -d "$DL.prev" ] || return 0
  rm -rf "$DL.new" "$DL.old"
  cp -a "$DL.prev" "$DL.new"
  mv "$DL" "$DL.old"
  mv "$DL.new" "$DL"
  rm -rf "$DL.old"
}

# The control plane answers /login, and systemd hasn't had to restart it 5
# seconds later.
healthy() {
  local i n
  n=$(systemctl show -p NRestarts --value "$SERVICE" 2>/dev/null || echo 0)
  for ((i = 0; i < WAIT; i++)); do
    sleep 1
    [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "$HEALTH")" = 200 ] || continue
    sleep 5
    systemctl is-active --quiet "$SERVICE" &&
      [ "$(systemctl show -p NRestarts --value "$SERVICE" 2>/dev/null || echo 0)" = "$n" ]
    return
  done
  return 1
}

deploy() { # deploy SHA DIR
  local sha=$1 dir=$2 live said
  live=$(cat "$STATE/live" 2>/dev/null || echo unknown)
  # A failed backup is tried again at the next check, so it is said once.
  if ! said=$(backup_db "${sha:0:7}"); then
    note "not deploying ${sha:0:7} yet: $said"
    return 0
  fi
  log "deploying ${sha:0:7} (live now: ${live:0:7})"
  [ -z "$said" ] || log "$said"

  # Keep what is live now, for a failed start and for "meshly-deploy rollback".
  cp -p "$BIN/controlplane" "$BIN/controlplane.prev"
  install -d "$DL"
  rm -rf "$DL.prev"
  cp -a "$DL" "$DL.prev"
  printf '%s\n' "$live" >"$STATE/prev"

  install_cp "$dir/controlplane"
  if healthy; then
    install_downloads "$dir"
    printf '%s\n' "$sha" >"$STATE/live"
    history "${sha:0:7} deployed"
    note "deployed ${sha:0:7}: $SERVICE answers"
    return 0
  fi

  log "${sha:0:7} didn't answer within ${WAIT}s: putting ${live:0:7} back (see journalctl -u $SERVICE)"
  install_cp "$BIN/controlplane.prev"
  skip "$sha" "it didn't answer after its deploy"
  if healthy; then
    log "${live:0:7} is back and answers"
  else
    log "${live:0:7} doesn't answer either. If ${sha:0:7} changed the database, restore the newest dump in $BACKUPS (docs/operations.md)"
  fi
  return 1
}

check() {
  local dry=false live
  [ "${1:-}" = --dry-run ] && dry=true
  live=$(cat "$STATE/live" 2>/dev/null || true)
  if ! $dry && [ -e "$STATE/paused" ]; then
    note "paused: nothing is deployed until meshly-deploy resume"
    return 0
  fi

  if ! api "branches/$DEPLOY_BRANCH" >"$T/branch.json" 2>"$T/err"; then
    note "can't ask GitHub about $DEPLOY_BRANCH: $(tail -1 "$T/err")"
    return 0
  fi
  local tip
  tip=$(jget "$T/branch.json" commit.sha)
  if ! [[ $tip =~ ^[0-9a-f]{40}$ ]]; then
    note "GitHub's answer about $DEPLOY_BRANCH has no commit"
    return 0
  fi

  # CI runs on a push, or started by someone who can write to the repository:
  # follow.yml does that for its own commits (decision 0074). Never a pull
  # request's run: a fork can name its branch $DEPLOY_BRANCH too.
  local r event run_id=0 run_status="" run_conclusion=""
  for event in push workflow_dispatch; do
    if ! api "actions/workflows/$DEPLOY_WORKFLOW/runs?branch=$DEPLOY_BRANCH&event=$event&head_sha=$tip&per_page=1" >"$T/runs.json" 2>"$T/err"; then
      note "can't ask GitHub for CI runs: $(tail -1 "$T/err")"
      return 0
    fi
    mapfile -t r < <(jget "$T/runs.json" workflow_runs.0.id workflow_runs.0.head_sha workflow_runs.0.status workflow_runs.0.conclusion workflow_runs.0.event)
    [[ ${r[0]:-} =~ ^[0-9]+$ && ${r[1]:-} = "$tip" && ${r[4]:-} = "$event" ]] || continue
    if [ "${r[0]}" -gt "$run_id" ]; then
      run_id=${r[0]} run_status=${r[2]:-} run_conclusion=${r[3]:-}
    fi
  done
  if [ "$run_id" = 0 ]; then
    note "waiting: CI hasn't started on ${tip:0:7}, the tip of $DEPLOY_BRANCH"
    return 0
  fi
  if [ "$run_status" != completed ]; then
    note "waiting: CI is running on ${tip:0:7}"
    return 0
  fi
  if [ "$run_conclusion" != success ]; then
    note "not deploying ${tip:0:7}: CI ended with $run_conclusion (run $run_id)"
    return 0
  fi
  if ! $dry; then
    if [ "$tip" = "$live" ]; then
      note "up to date: ${tip:0:7} is live"
      return 0
    fi
    if [ -e "$STATE/skip/$tip" ]; then
      note "not deploying ${tip:0:7}: $(cat "$STATE/skip/$tip")"
      return 0
    fi
  fi

  if ! api "actions/runs/$run_id/artifacts?name=$ARTIFACT" >"$T/artifacts.json" 2>"$T/err"; then
    note "can't ask GitHub for run $run_id's bundle: $(tail -1 "$T/err")"
    return 0
  fi
  local a
  mapfile -t a < <(jget "$T/artifacts.json" artifacts.0.id artifacts.0.expired artifacts.0.digest)
  local art_id=${a[0]:-} art_expired=${a[1]:-} art_digest=${a[2]:-}
  if ! [[ $art_id =~ ^[0-9]+$ ]]; then
    note "not deploying ${tip:0:7}: CI run $run_id has no $ARTIFACT bundle"
    return 0
  fi
  if [ "$art_expired" = true ]; then
    note "not deploying ${tip:0:7}: its bundle has expired; re-run CI run $run_id to make a new one"
    return 0
  fi

  if ! api "actions/artifacts/$art_id/zip" --max-time 900 -o "$T/bundle.zip" 2>"$T/err"; then
    note "couldn't download the bundle for ${tip:0:7}: $(tail -1 "$T/err")"
    return 0
  fi
  if [ -n "$art_digest" ] && [ "sha256:$(sha256sum "$T/bundle.zip" | cut -d' ' -f1)" != "$art_digest" ]; then
    note "the download for ${tip:0:7} doesn't match GitHub's digest; trying again next time"
    return 0
  fi
  mkdir "$T/b"
  local why
  if ! why=$(unbundle "$T/bundle.zip" "$T/b" "$tip" 2>&1); then
    $dry || skip "$tip" "its bundle failed the checks: $why"
    note "not deploying ${tip:0:7}: its bundle failed the checks: $why"
    return 1
  fi

  if $dry; then
    if [ "$tip" = "$live" ]; then
      log "dry run: the bundle for ${tip:0:7} (CI run $run_id) downloads and checks out; it is already live"
    else
      log "dry run: the bundle for ${tip:0:7} (CI run $run_id) downloads and checks out; a check would deploy it"
    fi
    [ -e "$STATE/paused" ] && log "automatic deploys are paused"
    return 0
  fi
  deploy "$tip" "$T/b"
}

rollback() {
  [ -x "$BIN/controlplane.prev" ] || die "nothing to roll back to: there's no $BIN/controlplane.prev"
  local live prev
  live=$(cat "$STATE/live" 2>/dev/null || echo unknown)
  prev=$(cat "$STATE/prev" 2>/dev/null || echo unknown)
  [ "$live" != "$prev" ] || die "${live:0:7} is already the earlier version"
  log "rolling back from ${live:0:7} to ${prev:0:7}"
  install_cp "$BIN/controlplane.prev"
  restore_downloads
  [ "$live" = unknown ] || skip "$live" "rolled back by hand"
  printf '%s\n' "$prev" >"$STATE/live"
  history "rolled back to ${prev:0:7}"
  if healthy; then
    log "rolled back: ${prev:0:7} answers. ${live:0:7} won't be deployed again; the next commit on $DEPLOY_BRANCH will be"
  else
    log "${prev:0:7} doesn't answer either. If ${live:0:7} changed the database, restore the newest dump in $BACKUPS (docs/operations.md)"
    return 1
  fi
}

status() {
  local live prev
  live=$(cat "$STATE/live" 2>/dev/null || echo "unknown (deployed by hand)")
  prev=$(cat "$STATE/prev" 2>/dev/null || echo none)
  echo "deploys from:  $DEPLOY_REPO, branch $DEPLOY_BRANCH, after $DEPLOY_WORKFLOW passes"
  echo "live:          $live"
  echo "rollback to:   $prev"
  if [ -e "$STATE/paused" ]; then echo "automatic:     paused (meshly-deploy resume)"; else echo "automatic:     on"; fi
  echo "last check:    $(cat "$STATE/last-note" 2>/dev/null || echo none yet)"
  if [ -d "$STATE/skip" ] && [ -n "$(ls -A "$STATE/skip")" ]; then
    echo "never deployed by themselves:"
    local f
    for f in "$STATE"/skip/*; do echo "  $(basename "$f" | cut -c1-7): $(cat "$f")"; done
  fi
  if [ -s "$STATE/history" ]; then
    echo "recent:"
    tail -n 5 "$STATE/history" | sed 's/^/  /'
  fi
}

usage() {
  echo "usage: meshly-deploy check [--dry-run] | status | pause | resume | rollback" >&2
  exit 2
}

[ "$(id -u)" = 0 ] || die "run it as root: sudo meshly-deploy ${1:-status}"
install -d -m 700 "$STATE"
settings
T=$(mktemp -d "$STATE/tmp.XXXXXX")
trap 'rm -rf "$T"' EXIT
exec 9>"$STATE/lock"

case ${1:-} in
check)
  shift
  [ $# -eq 0 ] || [ "$1" = --dry-run ] || usage
  flock -n 9 || exit 0 # a deploy is already running
  check "$@"
  ;;
status) status ;;
pause)
  touch "$STATE/paused"
  history paused
  log "automatic deploys paused"
  ;;
resume)
  rm -f "$STATE/paused" "$STATE/last-note" # the next check says what it finds
  history resumed
  log "automatic deploys on: within a minute, the newest tested commit on $DEPLOY_BRANCH goes live"
  ;;
rollback)
  flock -w 900 9 || die "a deploy is still running"
  rollback
  ;;
*) usage ;;
esac
