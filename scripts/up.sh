#!/bin/bash
# Start a local MVP inside WSL: Piko, the control plane, and N agents that act
# as N machines. Usage: up.sh meshly|atrium [N]
# Demo timings: offline after 20 s, lost after 40 s (production defaults: 60 s and 5 min).
set -euo pipefail
MODE=${1:-meshly}
N=${2:-2}
RUN=/var/lib/fyp
BIN=/opt/fyp/bin
mkdir -p "$RUN/logs"
[ -f "$RUN/up.mode" ] && { echo "already running ($(cat "$RUN/up.mode")); run down.sh first"; exit 1; }

rand() { od -An -tx1 -N24 /dev/urandom | tr -d ' \n'; }
for f in piko-secret admin-token member-token; do
  [ -f "$RUN/$f" ] || { rand > "$RUN/$f"; chmod 600 "$RUN/$f"; }
done
SECRET=$(cat "$RUN/piko-secret")
ADMIN=$(cat "$RUN/admin-token")
MEMBER=$(cat "$RUN/member-token")

start() { # name, command...; each process gets its own process group
  local name=$1; shift
  printf '%q ' "$@" > "$RUN/$name.cmd"
  setsid "$@" >> "$RUN/logs/$name.log" 2>&1 < /dev/null &
  echo $! > "$RUN/$name.pid"
}

start piko piko server --upstream.auth.hmac-secret-key "$SECRET" --admin.bind-addr 127.0.0.1:8002
# 0.0.0.0 (IPv4), not ":8080": with a dual-stack listener, WSL sometimes forwards
# only [::1] to Windows after a restart, and apps using 127.0.0.1 can't connect.
start controlplane $BIN/controlplane -addr 0.0.0.0:8080 -mode "$MODE" -db "$RUN/$MODE.db" -piko-secret "$SECRET" \
  -admin-token "$ADMIN" -member-token "$MEMBER" \
  -hold "${HOLD:-8s}" -offline-after "${OFFLINE_AFTER:-20s}" -lost-after "${LOST_AFTER:-40s}"
echo "$MODE" > "$RUN/up.mode"

for _ in $(seq 50); do fyp machines >/dev/null 2>&1 && break; sleep 0.2; done
KEY=$(fyp key create -uses 20)
prefix=laptop; [ "$MODE" = atrium ] && prefix=server
for i in $(seq "$N"); do
  name=$prefix-$i
  [ "$N" = 1 ] && [ -n "${NAME:-}" ] && name=$NAME
  start "agent-$name" $BIN/agent -key "$KEY" -name "$name" -cpu "${CPU:-2000}" -mem "${MEM:-2048}" \
    -state-dir "$RUN/$MODE/$name" -local "127.0.0.1:$((7069 + i))"
done
sleep 3
echo "MVP up in $MODE mode with $N machine(s). Logs: $RUN/logs/"
fyp machines
