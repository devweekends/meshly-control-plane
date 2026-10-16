#!/bin/bash
# Stop everything up.sh started. Agents get SIGTERM first, so they leave cleanly.
RUN=/var/lib/fyp
for f in "$RUN"/agent-*.pid; do [ -f "$f" ] && kill -TERM -- "-$(cat "$f")" 2>/dev/null; done
sleep 4
for f in "$RUN"/*.pid; do [ -f "$f" ] && kill -KILL -- "-$(cat "$f")" 2>/dev/null; rm -f "$f"; done
podman ps -aq --filter label=fyp.machine | xargs -r podman rm -f >/dev/null
rm -f "$RUN/up.mode"
echo "stopped"
