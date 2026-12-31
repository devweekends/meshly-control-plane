#!/bin/bash
# Installs Meshly's gateway (decision 0044) on a server Meshly rents: the
# WireGuard hub that gives VPSs their private network, a fixed outgoing
# address and public addresses of their own. Run it as root on a fresh Ubuntu
# or Debian server (nothing else on it: the gateway keeps its own firewall),
# with the token from Admin -> Gateways:
#   curl -fsSL __SERVER__/install-gateway.sh -o /tmp/install-gateway.sh && sudo bash /tmp/install-gateway.sh TOKEN
# Run it again, without a token, to update the gateway to the newest build.
set -euo pipefail
SERVER=__SERVER__
ENV=/etc/meshly-gateway/gateway.env
TOKEN=${1:-}
if [ -z "$TOKEN" ] && [ -f "$ENV" ]; then
  TOKEN=$(sed -n 's/^TOKEN=//p' "$ENV")
fi
[ -n "$TOKEN" ] || { echo "usage: sudo bash /tmp/install-gateway.sh TOKEN   (the token is on $SERVER, Admin -> Gateways)"; exit 1; }
[ "$(id -u)" = 0 ] || { echo "run it as root: sudo bash /tmp/install-gateway.sh TOKEN"; exit 1; }
case "$(uname -m)" in
  x86_64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "this server's processor ($(uname -m)) isn't supported"; exit 1 ;;
esac

echo "[1/5] Installing WireGuard's tools and nftables..."
export DEBIAN_FRONTEND=noninteractive
if command -v apt-get >/dev/null; then
  apt-get update -qq
  apt-get install -y -qq wireguard-tools nftables curl iproute2 >/dev/null
elif command -v dnf >/dev/null; then
  dnf install -y -q wireguard-tools nftables curl iproute
else
  echo "install wireguard-tools and nftables yourself, then run this again"
  exit 1
fi
modprobe wireguard 2>/dev/null || true
ip link del mgwprobe 2>/dev/null || true # one left by a run that was stopped here
if ! ip link add mgwprobe type wireguard 2>/dev/null; then
  echo "this server's kernel has no WireGuard (Linux 5.6 and newer have it): pick another image"
  exit 1
fi
ip link del mgwprobe

echo "[2/5] Downloading the gateway..."
curl -fsSL "$SERVER/download/meshly-gateway-$ARCH" -o /usr/local/bin/meshly-gateway.new
chmod 755 /usr/local/bin/meshly-gateway.new
mv /usr/local/bin/meshly-gateway.new /usr/local/bin/meshly-gateway

echo "[3/5] Saving its token, and turning on forwarding..."
# wg reads its peers' file from /etc/wireguard/meshly: Ubuntu's AppArmor
# lets wg read files only under /etc/wireguard. Older builds wrote it in
# /var/lib/meshly-gateway, where it held the gateway's key twice.
install -d -m 700 /etc/meshly-gateway /var/lib/meshly-gateway /etc/wireguard /etc/wireguard/meshly
rm -f /var/lib/meshly-gateway/wg.conf /var/lib/meshly-gateway/wg.conf.new
( umask 077; printf 'SERVER=%s\nTOKEN=%s\n' "$SERVER" "$TOKEN" > "$ENV" )
echo 'net.ipv4.ip_forward = 1' > /etc/sysctl.d/90-meshly-gateway.conf
sysctl -q -p /etc/sysctl.d/90-meshly-gateway.conf

echo "[4/5] Keeping connection logs for abuse reports (90 days, at most 2 GB)..."
mkdir -p /etc/systemd/journald.conf.d
cat > /etc/systemd/journald.conf.d/90-meshly-gateway.conf <<'EOF'
[Journal]
Storage=persistent
MaxRetentionSec=90day
SystemMaxUse=2G
EOF
systemctl restart systemd-journald || true
# ufw drops forwarded traffic by default, and would block the tunnels' port
# and the sandboxes' proxy (TCP 443).
if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q '^Status: active'; then
  ufw allow 51820/udp >/dev/null
  ufw allow 443/tcp >/dev/null
  ufw default allow routed >/dev/null
  echo "      ufw is on: it now lets WireGuard (UDP 51820) and sandboxes' connections (TCP 443) in, and leaves forwarding to the gateway's own rules"
fi

echo "[5/5] Starting it..."
cat > /etc/systemd/system/meshly-gateway.service <<'EOF'
[Unit]
Description=Meshly gateway: WireGuard hub for VPSs, and sandboxes' fixed address
After=network-online.target
Wants=network-online.target

[Service]
EnvironmentFile=/etc/meshly-gateway/gateway.env
ExecStart=/usr/local/bin/meshly-gateway -state /var/lib/meshly-gateway
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable meshly-gateway >/dev/null 2>&1
systemctl restart meshly-gateway
sleep 3
if systemctl is-active --quiet meshly-gateway; then
  echo
  echo "Done. Within a minute it shows as online on $SERVER, Admin -> Gateways."
  echo "In your provider's firewall (on AWS: the security group), let in UDP port 51820 for the"
  echo "tunnels, TCP port 443 for sandboxes' connections, and, if this gateway gives VPSs public"
  echo "addresses, all TCP, UDP and ICMP too: visits to those addresses can come in on any port."
  echo "Its log: journalctl -u meshly-gateway -f"
else
  echo "It stopped right away:"
  journalctl -u meshly-gateway -n 10 --no-pager
  exit 1
fi
