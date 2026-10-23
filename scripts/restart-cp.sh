#!/bin/bash
# Restart only the control plane (coordinator). Piko, the tunnels and the agents
# keep running, so the public addresses stay the same; agents just retry their
# sync for a moment. Keeps the database and tokens.
set -euo pipefail
RUN=/var/lib/fyp
[ -f "$RUN/controlplane.cmd" ] || { echo "the coordinator was never started with up.sh"; exit 1; }
if [ -f "$RUN/controlplane.pid" ]; then
  kill -TERM -- "-$(cat "$RUN/controlplane.pid")" 2>/dev/null || true
  for _ in $(seq 20); do kill -0 "$(cat "$RUN/controlplane.pid")" 2>/dev/null || break; sleep 0.25; done
fi
eval "set -- $(cat "$RUN/controlplane.cmd")"
setsid "$@" >> "$RUN/logs/controlplane.log" 2>&1 < /dev/null &
echo $! > "$RUN/controlplane.pid"
for _ in $(seq 40); do fyp machines >/dev/null 2>&1 && break; sleep 0.25; done
echo "coordinator restarted (pid $(cat "$RUN/controlplane.pid"))"
sleep 4
fyp machines
