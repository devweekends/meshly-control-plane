#!/bin/bash
# Give app requests through Piko the time they need (run with sudo on the main server).
# Piko's defaults allow 10 s to read a whole request and 10 s to write its answer,
# so uploads and slow answers through a tunnel were cut. Now: 10 minutes to read
# a request, and an hour to answer, like nginx in front of it.
set -euo pipefail
d=/etc/systemd/system/meshly-piko.service.d
mkdir -p $d
cat > $d/timeouts.conf <<'EOF'
[Service]
ExecStart=
ExecStart=/opt/meshly/bin/piko server --proxy.bind-addr 127.0.0.1:8100 --upstream.bind-addr 127.0.0.1:8001 --admin.bind-addr 127.0.0.1:8002 --cluster.gossip.bind-addr 127.0.0.1:8003 --upstream.auth.hmac-secret-key ${PIKO_SECRET} --proxy.http.read-timeout 10m --proxy.http.write-timeout 1h --proxy.timeout 1h
EOF
systemctl daemon-reload
systemctl restart meshly-piko
sleep 3
systemctl is-active meshly-piko
ps -o args= -C piko | sed 's/--upstream.auth.hmac-secret-key [^ ]*/--upstream.auth.hmac-secret-key …/'
