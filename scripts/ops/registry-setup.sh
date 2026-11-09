#!/bin/bash
# The image registry for apps deployed from source (run with sudo from
# ~ec2-user/cc-upload, before update.sh): CNCF Distribution from its GitHub
# release (SHA-256 checked) on 127.0.0.1:5000, images on this disk; the nginx
# block for registry.meshlycloud.com; REGISTRY_URL and REGISTRY_HOST in
# meshly.env (applied when update.sh restarts the control plane). Safe to run again.
set -euo pipefail
U=/home/ec2-user/cc-upload
V=3.1.1
SUM=6f330a3ba9ea1d23a6ee189f449d792595240585bb2f159123d76ac594f70dd8 # registry_3.1.1_linux_amd64.tar.gz
TS=$(date +%Y%m%d-%H%M%S)

if [ ! -x /opt/meshly/bin/registry ]; then
  T=$(mktemp -d)
  curl -fsSL -o $T/reg.tar.gz https://github.com/distribution/distribution/releases/download/v$V/registry_${V}_linux_amd64.tar.gz
  echo "$SUM  $T/reg.tar.gz" | sha256sum -c -
  tar xzf $T/reg.tar.gz -C $T registry
  install -m 755 $T/registry /opt/meshly/bin/registry
  rm -rf $T
fi
install -m 644 $U/registry.yml /opt/meshly/registry.yml

# The upload secret signs uploads in progress, so one survives a restart.
if [ ! -f /etc/meshly/registry.env ]; then
  ( umask 077; echo "REGISTRY_HTTP_SECRET=$(openssl rand -hex 32)" > /etc/meshly/registry.env )
fi

cat > /etc/systemd/system/meshly-registry.service <<'EOF'
[Unit]
Description=Image registry for apps built from source (reached only through the control plane's gate)
After=network-online.target

[Service]
User=meshly
EnvironmentFile=/etc/meshly/registry.env
Environment=OTEL_TRACES_EXPORTER=none
StateDirectory=meshly-registry
ExecStart=/opt/meshly/bin/registry serve /opt/meshly/registry.yml
Restart=always
RestartSec=2
MemoryMax=200M

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable meshly-registry
systemctl restart meshly-registry
for i in $(seq 15); do
  sleep 1
  [ "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:5000/v2/)" = 200 ] && break
done
[ "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:5000/v2/)" = 200 ] || { echo "the registry does not answer"; journalctl -u meshly-registry -n 20 --no-pager -o cat; exit 1; }
echo "registry $V is up on 127.0.0.1:5000"

# nginx: registry.meshlycloud.com/v2/ goes to the control plane's gate.
NEW=/etc/nginx/conf.d/meshlycloud-registry.conf
OLD=""
[ -f $NEW ] && { OLD=/root/meshlycloud-registry.conf.bak-$TS; cp -p $NEW $OLD; }
install -m 644 $U/meshlycloud-registry.conf $NEW
if ! nginx -t 2>/dev/null; then
  nginx -t || true
  if [ -n "$OLD" ]; then cp -p $OLD $NEW; else rm -f $NEW; fi
  echo "nginx refused the registry block: put the old state back"
  exit 1
fi
systemctl reload nginx
echo "nginx serves registry.meshlycloud.com"

ENV=/etc/meshly/meshly.env
if ! grep -q '^REGISTRY_URL=' $ENV || ! grep -q '^REGISTRY_HOST=' $ENV; then
  cp -p $ENV $ENV.bak-$TS
  grep -q '^REGISTRY_URL=' $ENV || echo 'REGISTRY_URL=http://127.0.0.1:5000' >> $ENV
  grep -q '^REGISTRY_HOST=' $ENV || echo 'REGISTRY_HOST=registry.meshlycloud.com' >> $ENV
  echo "REGISTRY_URL and REGISTRY_HOST added to meshly.env (old file: meshly.env.bak-$TS)"
fi
df -h / | tail -1
