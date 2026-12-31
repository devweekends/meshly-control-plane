#!/bin/bash
# Local stack for working on the dashboard and the agent: Piko, and the control
# plane on :9080 with its own database, which starts empty (the first account
# to sign up becomes the admin). Machines join the way real ones do: promise
# one in the dashboard (Provide → Add a machine → A Linux server), then start a
# local agent here with the key from its join command.
# Needs the cc-pg, cc-vm, cc-vl and cc-reg test containers (see README) and podman, as root in WSL.
# The agent is built from a meshly-agent checkout next to this one, or from MESHLY_AGENT.
# Usage: scripts/dev-up.sh                            start, or restart, keeping the data
#        scripts/dev-up.sh agent NAME [KEY [CPU MEM]]  start a local agent; the key only the first
#                                                     time; CPU in millicores, MEM in MB (default 2000 2048)
#        scripts/dev-up.sh down                       stop everything
#        scripts/dev-up.sh reset                      stop everything and delete all the data
set -u
cd "$(dirname "$0")/.."
R=$(pwd)
W=/tmp/cc-dev
AGENT_SRC=${MESHLY_AGENT:-$R/../meshly-agent}
# The machines' folders hold their VPS stores (a sparse file of up to 20 GB
# each): on the real disk, since /tmp in WSL is memory. $W/agents points there.
D=/var/lib/cc-dev
SECRET=dev-secret-123
export CGO_ENABLED=0

agents_dir() {
  mkdir -p $W $D/agents
  [ -L $W/agents ] && return
  [ -d $W/agents ] && cp -a $W/agents/. $D/agents/ && rm -rf $W/agents
  ln -s $D/agents $W/agents
}

stop() {
  pkill -f "[/]tmp/cc-dev/" 2>/dev/null
  pkill -f "[p]iko server --proxy.bind-addr 127.0.0.1:9100" 2>/dev/null # one started from elsewhere
  sleep 1
  # Only the local machines' containers: a real agent on this computer (the
  # desktop app's, or one meshly (or ccloud) installed) runs its own fyp- containers here too.
  for f in $W/agents/*/identity.json; do
    [ -f "$f" ] || continue
    m=$(sed -n 's/.*"machine_id": *"\([^"]*\)".*/\1/p' "$f")
    [ -n "$m" ] && podman ps -aq --filter "label=fyp.machine=$m" | xargs -r podman rm -f >/dev/null 2>&1
  done
}

# agent NAME [KEY [CPU MEM]]: without a key, the machine must have joined before.
agent() {
  local name=$1 key=${2:-} dir=$W/agents/$1
  [ -n "$key" ] || [ -f "$dir/identity.json" ] || { echo "$name has not joined yet: pass the key from the dashboard" >&2; return 1; }
  mkdir -p "$dir"
  [ $# -ge 4 ] && echo "$3 $4" > "$dir/size"
  local size
  size=$(cat "$dir/size" 2>/dev/null || echo "2000 2048")
  pkill -f "[/]tmp/cc-dev/agent .*-name $name " 2>/dev/null
  setsid $W/agent -cp http://127.0.0.1:9080 -piko-url http://127.0.0.1:9001 ${key:+-key $key} -name "$name" \
    -cpu ${size% *} -mem ${size#* } -state-dir "$dir" -local "" -vps-store-gb 20 >> $W/$name.log 2>&1 < /dev/null &
  echo "agent $name started (log: $W/$name.log)"
}

case "${1:-}" in
down)
  stop; echo stopped; exit 0 ;;
reset)
  stop
  # vps_dev B V: the device whose backend file is B serves VPS V's disk. It
  # is named meshly-vps:V by agents before 2026-12-27, meshly-vps:V@<folder>
  # after (the folder's hash: another agent's device for V isn't it).
  vps_dev() {
    case "$(cat "$1" 2>/dev/null)" in "meshly-vps:$2" | "meshly-vps:$2@"*) return 0 ;; esac
    return 1
  }
  # stop keeps the local machines' VPSs (their disks), as a restarted agent
  # does; reset deletes the data that knows about them, so they go too.
  for f in $W/agents/*/identity.json; do
    [ -f "$f" ] || continue
    m=$(sed -n 's/.*"machine_id": *"\([^"]*\)".*/\1/p' "$f")
    [ -n "$m" ] || continue
    for c in $(podman ps -aq --filter "label=fyp.vpsmachine=$m"); do
      v=$(podman inspect -f '{{index .Config.Labels "fyp.vps"}}' "$c" 2>/dev/null)
      # A disk served through NBD whose agent is gone waits up to 10 minutes
      # for the next one, and so would its container's removal: let it go.
      for b in /sys/block/nbd*/backend; do
        [ -n "$v" ] && vps_dev "$b" "$v" || continue
        n=${b#/sys/block/nbd}; n=${n%%/*}
        [ -x $W/agent ] && $W/agent -release-nbd "$n" >/dev/null 2>&1
      done
      podman rm -f -v "$c" >/dev/null 2>&1
      [ -n "$v" ] && podman network rm "fyp-vpsnet-$v" >/dev/null 2>&1
    done
  done
  # A VPS its agent was removing when stop came may have no container left,
  # but its disk device still there with nothing serving it: the unmounts and
  # the deletion below would wait on it. Its folder in the store names it.
  for d in $W/agents/*/vps-store/*/; do
    v=$(basename "$d")
    for b in /sys/block/nbd*/backend; do
      vps_dev "$b" "$v" || continue
      n=${b#/sys/block/nbd}; n=${n%%/*}
      [ -x $W/agent ] && $W/agent -release-nbd "$n" >/dev/null 2>&1
    done
  done
  # Their disks and the agents' VPS stores are mounted under $W: unmount them
  # (deepest first) before the files go.
  for mnt in $(awk -v w="$W/" -v d="$D/" 'index($2, w) == 1 || index($2, d) == 1 {print $2}' /proc/mounts | sort -r); do
    umount "$mnt" 2>/dev/null || umount -l "$mnt"
  done
  podman exec cc-pg psql -U cc -d cc -qc 'DROP SCHEMA IF EXISTS dev CASCADE;' >/dev/null 2>&1
  rm -rf $W $D
  echo "stopped, and the data is deleted"; exit 0 ;;
agent)
  [ $# -ge 2 ] || { echo "usage: scripts/dev-up.sh agent NAME [KEY [CPU MEM]]" >&2; exit 1; }
  agents_dir && (cd "$AGENT_SRC" && go build -o $W/agent ./cmd/agent) || exit 1
  shift; agent "$@"; exit ;;
esac

PIKO=${PIKO:-$(command -v piko || echo "$R/dist/Meshly/agent/piko")}
[ -x "$PIKO" ] || { echo "piko v0.10.1 not found: go install github.com/andydunstall/piko@v0.10.1, or set PIKO=" >&2; exit 1; }
stop
agents_dir && cp "$PIKO" $W/piko
# Apps' secrets and VPSs' copy keys are sealed with this key: made once, and
# deleted by reset with the data it sealed. It is kept on the real disk: a
# Windows restart empties /tmp, and copies sealed with a lost key never open
# again (O-15 in the VPS move test of 2026-12-28). One kept in $W before moves.
[ -s $D/secrets.key ] || { [ -s $W/secrets.key ] && cp $W/secrets.key $D/secrets.key; }
[ -s $D/secrets.key ] || (umask 077 && head -c 32 /dev/urandom | base64 > $D/secrets.key)
go build -o $W/controlplane ./cmd/controlplane && (cd "$AGENT_SRC" && go build -o $W/agent ./cmd/agent) || exit 1
podman start cc-pg cc-vm cc-vl cc-reg >/dev/null 2>&1; sleep 2
podman exec cc-pg psql -U cc -d cc -qc 'CREATE SCHEMA IF NOT EXISTS dev;' >/dev/null 2>&1
setsid $W/piko server --proxy.bind-addr 127.0.0.1:9100 --upstream.bind-addr 127.0.0.1:9001 --admin.bind-addr 127.0.0.1:9002 \
  --cluster.gossip.bind-addr 127.0.0.1:9003 --upstream.auth.hmac-secret-key $SECRET \
  --proxy.http.read-timeout 10m --proxy.http.write-timeout 1h --proxy.timeout 1h > $W/piko.log 2>&1 < /dev/null &
# VPS copies go to a folder, or to S3 with VPS_COPIES=s3://… and its
# VPS_COPIES_* variables set (docs/operations.md has a local test server).
# Emails (a password reset's link and code) are written to cp.log, unless
# RESEND_API_KEY is set; MAIL_LOG= (empty) turns that off.
MAIL_LOG=${MAIL_LOG-1} DATABASE_URL="postgres://cc:cc@127.0.0.1:5433/cc?search_path=dev" VM_URL=http://127.0.0.1:8428 VL_URL=http://127.0.0.1:9428 \
  REGISTRY_URL=http://127.0.0.1:5000 REGISTRY_HOST=127.0.0.1:9080 PIKO_SECRET=$SECRET VPS_COPIES=${VPS_COPIES:-$W/copies} \
  PIKO_ADMIN=http://127.0.0.1:9002 SECRETS_KEY=$(cat $D/secrets.key) setsid $W/controlplane -addr 127.0.0.1:9080 -public-url http://localhost:9080 \
  -tunnel-url http://127.0.0.1:9001 -meter-every 20s -app-url 'http://{name}.apps.localhost:9100/' > $W/cp.log 2>&1 < /dev/null &
sleep 2
for d in $W/agents/*/; do # machines that joined before come back
  [ -f "$d/identity.json" ] && agent "$(basename "$d")"
done
echo "up: http://localhost:9080 (the first account to sign up becomes the admin)"
echo "add a machine: promise it in the dashboard, then: scripts/dev-up.sh agent NAME KEY"
echo "an app through Piko: curl -H 'x-piko-endpoint: APP' http://127.0.0.1:9100/"
