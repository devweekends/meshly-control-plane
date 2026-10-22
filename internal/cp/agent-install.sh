#!/bin/bash
# Atrium server installer: installs Podman and the Atrium agent on this server
# and joins it to your organization. The portal shows this command with your
# organization's key filled in:
#
#   curl -fsSL {{CP}}/install.sh | sudo bash -s -- ORG_KEY [SERVER_NAME]
#
# By default the server offers all its CPU and memory except a little for the
# system. To choose: ... | sudo CPU=4000 MEM=8192 bash -s -- ORG_KEY NAME
set -euo pipefail
KEY=${1:-}
NAME=${2:-$(hostname)}
CP='{{CP}}'
PIKO='{{PIKO}}'

[ -n "$KEY" ] || { echo "usage: install.sh ORG_KEY [SERVER_NAME]" >&2; exit 2; }
case "$KEY" in *[!A-Za-z0-9_]*) echo "that does not look like an organization key" >&2; exit 2 ;; esac
case "$NAME" in *[!A-Za-z0-9._-]*) echo "the server name may use letters, digits, dots, dashes and underscores" >&2; exit 2 ;; esac
[ "$(id -u)" = 0 ] || { echo "run it as root, for example with sudo" >&2; exit 1; }
[ "$(uname -m)" = x86_64 ] || { echo "this installer supports x86-64 (amd64) Linux servers only" >&2; exit 1; }

echo "[1/4] Container runtime: Podman"
if ! command -v podman >/dev/null; then
  command -v apt-get >/dev/null || { echo "install Podman first, then run this again" >&2; exit 1; }
  apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq podman crun >/dev/null
fi
SYSTEMD=no
[ -d /run/systemd/system ] && SYSTEMD=yes
if [ "$SYSTEMD" = no ] && [ ! -f /etc/containers/containers.conf ]; then
  # Without systemd, Podman has to manage the containers' CPU and memory limits itself.
  mkdir -p /etc/containers
  printf '[engine]\ncgroup_manager = "cgroupfs"\nevents_logger = "file"\n' > /etc/containers/containers.conf
fi
podman --version

echo "[2/4] Agent and tunnel programs from $CP"
mkdir -p /opt/atrium /var/lib/atrium-agent
for p in agent piko; do
  curl -fsSL "$CP/download/$p" -o "/opt/atrium/$p.new"
  chmod 0755 "/opt/atrium/$p.new"
  mv -f "/opt/atrium/$p.new" "/opt/atrium/$p"
done

echo "[3/4] What this server offers"
CORES=$(nproc)
TOTAL_MB=$(awk '/MemTotal/ {print int($2 / 1024)}' /proc/meminfo)
CPU=${CPU:-$(( CORES > 1 ? CORES * 1000 - 500 : 1000 ))}
MEM=${MEM:-$(( TOTAL_MB > 2048 ? TOTAL_MB - 1024 : TOTAL_MB / 2 ))}
echo "      $CPU millicores and $MEM MB (set CPU= and MEM= to change)"

echo "[4/4] Starting the agent as $NAME"
ARGS="-cp $CP -piko-url $PIKO -piko /opt/atrium/piko -key $KEY -name $NAME -cpu $CPU -mem $MEM -state-dir /var/lib/atrium-agent -local \"\""
if [ "$SYSTEMD" = yes ]; then
  cat > /etc/systemd/system/atrium-agent.service <<EOF
[Unit]
Description=Atrium agent: runs your organization's apps on this server
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/opt/atrium/agent $ARGS
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable atrium-agent >/dev/null 2>&1
  systemctl restart atrium-agent
  echo "Done. The agent runs as the service atrium-agent (logs: journalctl -u atrium-agent -f)."
else
  pkill -TERM -f '^/opt/atrium/agent ' 2>/dev/null && sleep 3 || true
  eval "setsid /opt/atrium/agent $ARGS >> /var/log/atrium-agent.log 2>&1 < /dev/null &"
  echo "Done. The agent runs in the background (log: /var/log/atrium-agent.log)."
fi
echo "This server shows up on your organization's Servers page within a few seconds."
