#!/bin/bash
# Give the coordinator and Piko's agent port public HTTPS addresses with two
# Cloudflare quick tunnels (no account). The addresses change on every restart.
# Usage: tunnels.sh start|stop|show
set -euo pipefail
RUN=/var/lib/fyp
mkdir -p "$RUN/logs"
start_one() { # name, local port
  local name=$1 port=$2
  : > "$RUN/logs/tunnel-$name.log"
  setsid cloudflared tunnel --no-autoupdate --url "http://localhost:$port" >> "$RUN/logs/tunnel-$name.log" 2>&1 < /dev/null &
  echo $! > "$RUN/tunnel-$name.pid"
}
# url_of prints the tunnel's own address. api.trycloudflare.com is Cloudflare's
# service that hands out addresses: it shows up in the log when a request fails.
url_of() {
  grep -o 'https://[a-z0-9-]*\.trycloudflare\.com' "$RUN/logs/tunnel-$1.log" 2>/dev/null | grep -v '^https://api\.' | head -1 || true
}
running() { kill -0 "$(cat "$RUN/tunnel-$1.pid" 2>/dev/null)" 2>/dev/null; }
stop_all() { # a tunnel that already exited is fine: it is stopped either way
  for n in cp piko; do
    [ -f "$RUN/tunnel-$n.pid" ] && kill "$(cat "$RUN/tunnel-$n.pid")" 2>/dev/null || true
    rm -f "$RUN/tunnel-$n.pid"
  done
  rm -f "$RUN/public-cp" "$RUN/public-piko"
}

case "${1:-show}" in
  start)
    start_one cp 8080
    start_one piko 8001
    for _ in $(seq 60); do
      [ -n "$(url_of cp)" ] && [ -n "$(url_of piko)" ] && break
      # cloudflared exits when Cloudflare does not hand out an address
      { running cp || [ -n "$(url_of cp)" ]; } && { running piko || [ -n "$(url_of piko)" ]; } || break
      sleep 1
    done
    if [ -z "$(url_of cp)" ] || [ -z "$(url_of piko)" ]; then
      echo "Cloudflare did not give a public address. The tunnel logs say:" >&2
      grep -h -iE 'failed|error' "$RUN/logs/tunnel-cp.log" "$RUN/logs/tunnel-piko.log" | tail -2 >&2 || true
      echo "Check the internet connection, then run: bash scripts/tunnels.sh start" >&2
      stop_all
      exit 1
    fi
    url_of cp > "$RUN/public-cp"
    url_of piko > "$RUN/public-piko"
    ;;
  stop)
    stop_all
    echo "tunnels stopped"; exit 0
    ;;
esac
echo "coordinator: $(cat "$RUN/public-cp" 2>/dev/null)"
echo "piko:        $(cat "$RUN/public-piko" 2>/dev/null)"
