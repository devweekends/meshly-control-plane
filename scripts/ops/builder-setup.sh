#!/bin/bash
# Make meshly-builder ready to build (run with sudo from ~ec2-user/cc-upload):
#   - drop the buildpacks comparison's images and trim BuildKit's cache;
#   - registry.meshlycloud.com goes to the main server's private address, so
#     pushes stay inside AWS (Cloudflare refuses uploads over 100 MB), and
#     Docker trusts that server's own certificate for the name;
#   - the agent, installed where ccloud join puts it, set up for Docker and
#     Railpack. It starts once join-builder.sh is given a join key.
# Safe to run again.
set -euo pipefail
U=/home/ec2-user/cc-upload
MAIN=172.31.35.99

docker image prune -a -f >/dev/null
docker exec buildkit buildctl prune --keep-storage 4096 >/dev/null
docker system df

sed -i '/registry\.meshlycloud\.com/d' /etc/hosts
echo "$MAIN registry.meshlycloud.com # pushes go to the main server over AWS's private network" >> /etc/hosts
install -d -m 755 /etc/docker/certs.d/registry.meshlycloud.com
install -m 644 $U/origin.pem /etc/docker/certs.d/registry.meshlycloud.com/ca.crt
code=$(curl -s -o /dev/null -w '%{http_code}' --cacert $U/origin.pem https://registry.meshlycloud.com/v2/)
[ "$code" = 401 ] || { echo "the registry over the private network answered $code, not 401"; exit 1; }
echo "registry.meshlycloud.com answers over the private network (401: asks for a login)"

install -m 755 $U/agent-linux-amd64 /usr/local/bin/ccloud-agent
install -m 755 $U/join-builder.sh /usr/local/bin/join-builder
install -d -m 700 /etc/ccloud
cat > /etc/systemd/system/ccloud-agent.service <<'EOF'
[Unit]
Description=Community Cloud agent: this machine builds apps from source (a builder)
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service

[Service]
EnvironmentFile=/etc/ccloud/agent.env
Environment=BUILDKIT_HOST=docker-container://buildkit
ExecStart=/usr/local/bin/ccloud-agent -cp ${CP} -piko-url ${PIKO_URL} -key ${KEY} -name ${NAME} -cpu ${CPU} -mem ${MEM} -state-dir /var/lib/ccloud-agent -local 127.0.0.1:7070 -runtime docker -railpack /usr/local/bin/railpack
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
echo "agent installed; run: sudo join-builder"
df -h / | tail -1
