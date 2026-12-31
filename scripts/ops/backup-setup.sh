#!/bin/bash
# Off-server backups on the main server (run with sudo, with meshly-backup.sh
# and backup-cert.pem next to it; "restore.sh keygen" makes the certificate on
# your own computer). Installs meshly-backup, asks for the bucket, makes a first
# backup, and turns the timer on only once that one worked. Safe to run again:
# it keeps the settings.
set -euo pipefail
cd "$(dirname "$0")"
[ "$(id -u)" = 0 ] || { echo "run it with sudo"; exit 1; }
for c in aws openssl pg_dump pg_restore runuser flock tar sha256sum curl systemctl; do
  command -v $c >/dev/null || { echo "missing: $c"; exit 1; }
done

ENV=/etc/meshly/backup.env
CERT=/etc/meshly/backup-cert.pem
if [ -f backup-cert.pem ]; then
  ! grep -q 'PRIVATE KEY' backup-cert.pem || { echo "backup-cert.pem holds a private key: that must never be on this server"; exit 1; }
  openssl x509 -in backup-cert.pem -noout || { echo "backup-cert.pem isn't a certificate"; exit 1; }
  install -m 600 backup-cert.pem $CERT
fi
[ -s $CERT ] || { echo "put backup-cert.pem next to this script (restore.sh keygen makes it)"; exit 1; }

if [ ! -s $ENV ]; then
  read -rp "Bucket and prefix (s3://bucket/prefix): " s3
  read -rp "Endpoint (empty for AWS): " endpoint
  read -rp "Region: " region
  read -rp "Access key that can only upload: " access
  read -rsp "Secret key: " secret
  echo
  read -rp "Monitor address to ask after each backup (empty for none): " ping
  (umask 077 && printf 'BACKUP_S3=%s\nBACKUP_ENDPOINT=%s\nBACKUP_REGION=%s\nBACKUP_ACCESS_KEY=%s\nBACKUP_SECRET_KEY=%s\nBACKUP_DB=cc\nBACKUP_PING_URL=%s\n' \
    "$s3" "$endpoint" "$region" "$access" "$secret" "$ping" >$ENV)
fi
chmod 600 $ENV
install -m 755 meshly-backup.sh /opt/meshly/bin/meshly-backup

cat >/etc/systemd/system/meshly-backup.service <<'UNIT'
[Unit]
Description=Meshly: an encrypted backup off this server (scripts/ops/meshly-backup.sh)
After=network-online.target postgresql.service
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=/opt/meshly/bin/meshly-backup run
TimeoutStartSec=1h
Nice=10
IOSchedulingClass=idle
UNIT
cat >/etc/systemd/system/meshly-backup.timer <<'UNIT'
[Unit]
Description=Meshly: a backup every 6 hours

[Timer]
OnCalendar=*-*-* 00/6:20:00
RandomizedDelaySec=5min
Persistent=true

[Install]
WantedBy=timers.target
UNIT
systemctl daemon-reload

echo "making the first backup…"
/opt/meshly/bin/meshly-backup run || { echo "it failed, so the timer is off. Fix it (settings: $ENV) and run this again"; exit 1; }
systemctl enable --now meshly-backup.timer
echo "backups are on. Now download that one to your own computer and run: restore.sh test FILE KEY"
