#!/bin/bash
# Join this machine to meshlycloud.com with a join key from the dashboard
# (Admin > Builders). The key is read without showing
# it and kept only in /etc/ccloud/agent.env (root only).
set -euo pipefail
[ "$(id -u)" = 0 ] || { echo "run it with sudo"; exit 1; }
read -rsp "Join key (it is not shown): " KEY; echo
[ -n "$KEY" ] || { echo "no key given"; exit 1; }
( umask 077; printf 'CP=https://meshlycloud.com\nPIKO_URL=https://tunnel.meshlycloud.com\nKEY=%s\nNAME=meshly-builder\nCPU=1800\nMEM=3000\n' "$KEY" > /etc/ccloud/agent.env )
systemctl enable ccloud-agent >/dev/null 2>&1
systemctl restart ccloud-agent
for i in $(seq 20); do
  sleep 1
  if curl -s http://127.0.0.1:7070/local/status | grep -q '"last_sync_ok":[1-9]'; then
    echo "joined: meshly-builder now shows in the dashboard"
    exit 0
  fi
done
echo "the agent has not synced yet; its log:"
journalctl -u ccloud-agent -n 15 --no-pager -o cat
exit 1
