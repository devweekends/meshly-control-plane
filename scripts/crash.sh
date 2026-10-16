#!/bin/bash
# Simulate a machine losing power: kill its agent and tunnels with no goodbye and
# remove its containers. Usage: crash.sh laptop-1   (bring it back with revive.sh)
set -euo pipefail
NAME=$1
RUN=/var/lib/fyp
MODE=$(cat "$RUN/up.mode")
PID=$(cat "$RUN/agent-$NAME.pid")
kill -KILL -- "-$PID" 2>/dev/null || true
ID=$(sed -n 's/.*"machine_id":"\([^"]*\)".*/\1/p' "$RUN/$MODE/$NAME/identity.json")
podman ps -aq --filter "label=fyp.machine=$ID" | xargs -r podman rm -f -t 0 >/dev/null 2>&1
echo "$NAME ($ID) is gone: no sync, no tunnel, containers removed"
