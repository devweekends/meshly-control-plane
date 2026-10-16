#!/bin/bash
# Start your side for friends over the internet: the coordinator, Piko, one agent
# for this PC, and two Cloudflare quick tunnels. Keeps the database and tokens,
# so friends' laptops stay enrolled. Quick-tunnel addresses change each time:
# send friends the two new addresses printed at the end (they paste them in
# Meshly -> Settings).
set -euo pipefail
cd "$(dirname "$0")"
bash down.sh >/dev/null
bash tunnels.sh stop >/dev/null
WINHOST=$(powershell.exe -NoProfile -Command '$env:COMPUTERNAME' 2>/dev/null | tr -d '\r' | tr 'A-Z' 'a-z')
NAME=${WINHOST:-my-pc} HOLD=25s OFFLINE_AFTER=60s LOST_AFTER=2m bash up.sh meshly 1
bash tunnels.sh start
