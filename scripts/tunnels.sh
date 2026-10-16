#!/bin/bash
# Give the coordinator and Piko's agent port public HTTPS addresses with two
# Cloudflare quick tunnels (no account). The addresses change on every restart.
# Usage: tunnels.sh start|stop|show
set -euo pipefail
RUN=/var/lib/fyp
start_one() { # name, local port
  local name=$1 port=$2
  : > "$RUN/logs/tunnel-$name.log"
  setsid cloudflared tunnel --no-autoupdate --url "http://localhost:$port" >> "$RUN/logs/tunnel-$name.log" 2>&1 < /dev/null &
  echo $! > "$RUN/tunnel-$name.pid"
}
url_of() { grep -o 'https://[a-z0-9-]*\.trycloudflare\.com' "$RUN/logs/tunnel-$1.log" | head -1; }

case "${1:-show}" in
  start)
    start_one cp 8080
    start_one piko 8001
    for _ in $(seq 60); do [ -n "$(url_of cp)" ] && [ -n "$(url_of piko)" ] && break; sleep 1; done
    url_of cp > "$RUN/public-cp"
    url_of piko > "$RUN/public-piko"
    ;;
  stop)
    for n in cp piko; do [ -f "$RUN/tunnel-$n.pid" ] && kill "$(cat "$RUN/tunnel-$n.pid")" 2>/dev/null; rm -f "$RUN/tunnel-$n.pid"; done
    rm -f "$RUN/public-cp" "$RUN/public-piko"
    echo "tunnels stopped"; exit 0
    ;;
esac
echo "coordinator: $(cat "$RUN/public-cp" 2>/dev/null)"
echo "piko:        $(cat "$RUN/public-piko" 2>/dev/null)"
