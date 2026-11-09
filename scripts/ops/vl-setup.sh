#!/bin/bash
# VictoriaLogs for Community Cloud on the EC2 (run with sudo, before update.sh):
# the binary from its GitHub release (SHA-256 checked), a systemd unit like
# meshly-vm's, and VL_URL in meshly.env. Safe to run again.
set -euo pipefail
V=v1.53.0
SUM=55feba89713cafa952673f91b8b38e7701bb0290989263da671b47a0de16edd3 # victoria-logs-linux-amd64-v1.53.0.tar.gz
TS=$(date +%Y%m%d-%H%M%S)

if [ ! -x /opt/meshly/bin/victoria-logs ]; then
  T=$(mktemp -d)
  curl -fsSL -o $T/vl.tar.gz https://github.com/VictoriaMetrics/VictoriaLogs/releases/download/$V/victoria-logs-linux-amd64-$V.tar.gz
  echo "$SUM  $T/vl.tar.gz" | sha256sum -c -
  tar xzf $T/vl.tar.gz -C $T victoria-logs-prod
  install -m 755 $T/victoria-logs-prod /opt/meshly/bin/victoria-logs
  rm -rf $T
fi

cat > /etc/systemd/system/meshly-vl.service <<'EOF'
[Unit]
Description=VictoriaLogs for Community Cloud (every line apps write, searchable for 7 days)
After=network-online.target

[Service]
User=meshly
StateDirectory=meshly-vl
ExecStart=/opt/meshly/bin/victoria-logs -storageDataPath=/var/lib/meshly-vl -retentionPeriod=7d -retention.maxDiskSpaceUsageBytes=2GiB -httpListenAddr=127.0.0.1:9428 -memory.allowedPercent=10
Restart=always
RestartSec=2
MemoryMax=150M

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now meshly-vl
for i in $(seq 15); do
  sleep 1
  [ "$(curl -s http://127.0.0.1:9428/health)" = OK ] && break
done
[ "$(curl -s http://127.0.0.1:9428/health)" = OK ] || { echo "VictoriaLogs does not answer"; journalctl -u meshly-vl -n 20 --no-pager -o cat; exit 1; }
echo "VictoriaLogs $V is up on 127.0.0.1:9428"

# The control plane finds it through VL_URL (applied when update.sh restarts it).
if ! grep -q '^VL_URL=' /etc/meshly/meshly.env; then
  cp -p /etc/meshly/meshly.env /etc/meshly/meshly.env.bak-$TS
  echo 'VL_URL=http://127.0.0.1:9428' >> /etc/meshly/meshly.env
  echo "VL_URL added to meshly.env (old file: meshly.env.bak-$TS)"
fi
free -m | sed -n 2p
