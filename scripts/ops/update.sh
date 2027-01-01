#!/bin/bash
# Update the live control plane and downloads (run with sudo from ~ec2-user/cc-upload).
# Keeps the old binary; puts it back if the new one does not answer.
set -uo pipefail
U=/home/ec2-user/cc-upload
TS=$(date +%Y%m%d-%H%M%S)
cp /opt/meshly/bin/controlplane /opt/meshly/bin/controlplane.old-$TS
install -m 755 $U/controlplane /opt/meshly/bin/controlplane
systemctl restart meshly-cp
ok=""
for i in $(seq 15); do
  sleep 1
  [ "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8080/login)" = 200 ] && { ok=1; break; }
done
if [ -z "$ok" ]; then
  echo "new control plane did not answer: putting the old one back"
  install -m 755 /opt/meshly/bin/controlplane.old-$TS /opt/meshly/bin/controlplane
  systemctl restart meshly-cp
  exit 1
fi
install -m 644 $U/Meshly.zip $U/agent-linux-amd64 /opt/meshly/download/
# The CLI, under its name meshly-* or its old name ccloud-* (decision 0033):
# the control plane hands each out under either. For Linux, and for people's
# own Macs and Windows PCs when they came along.
# The Mac app (meshly-desktop-macos), the ARM agent (ARM servers and the Mac's
# VM), the ARM CLI and the lab tools (labs-linux-*.tar.gz, and
# labs-pvm-linux-amd64.tar.gz for servers with PVM) go too when the
# upload has them. VERSION says which release the downloads are: the control
# plane tells machines on an older one to update (decision 0057).
for f in $U/meshly-linux-amd64 $U/ccloud-linux-amd64 $U/meshly-linux-arm64 $U/ccloud-linux-arm64 $U/meshly-macos-arm64 $U/meshly-macos-amd64 $U/meshly-windows-amd64.exe \
  $U/ccloud-macos-arm64 $U/ccloud-macos-amd64 $U/ccloud-windows-amd64.exe \
  $U/meshly-desktop-macos $U/agent-linux-arm64 $U/labs-linux-amd64.tar.gz $U/labs-linux-arm64.tar.gz $U/labs-pvm-linux-amd64.tar.gz $U/VERSION; do
  [ -f "$f" ] && install -m 644 "$f" /opt/meshly/download/
done
echo "control plane updated (old binary: controlplane.old-$TS); downloads updated"
systemctl is-active meshly-cp
journalctl -u meshly-cp -n 3 --no-pager -o cat
rm -rf $U
