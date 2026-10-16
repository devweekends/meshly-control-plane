#!/bin/bash
# Start a crashed or stopped machine's agent again. Usage: revive.sh laptop-1
set -euo pipefail
NAME=$1
RUN=/var/lib/fyp
eval "set -- $(cat "$RUN/agent-$NAME.cmd")"
setsid "$@" >> "$RUN/logs/agent-$NAME.log" 2>&1 < /dev/null &
echo $! > "$RUN/agent-$NAME.pid"
echo "$NAME is back"
