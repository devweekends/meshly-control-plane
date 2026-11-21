#!/bin/bash
# Automatic deploys on the main server (run with sudo from ~ec2-user/cc-upload,
# with meshly-deploy.sh next to it): installs /opt/meshly/bin/meshly-deploy and
# a timer that runs it every minute, and asks for the GitHub token without
# showing it. Safe to run again: it updates meshly-deploy and keeps the token,
# the settings and what is live.
#
# The first time, automatic deploys start paused. Check that a bundle can be
# fetched with "sudo meshly-deploy check --dry-run", then turn them on with
# "sudo meshly-deploy resume".
set -euo pipefail
cd "$(dirname "$0")"
[ "$(id -u)" = 0 ] || { echo "run it with sudo"; exit 1; }
for c in curl python3 sha256sum flock runuser systemctl; do
  command -v $c >/dev/null || { echo "missing: $c"; exit 1; }
done
[ -x /opt/meshly/bin/controlplane ] || { echo "no /opt/meshly/bin/controlplane: is this the main server?"; exit 1; }

install -m 755 meshly-deploy.sh /opt/meshly/bin/meshly-deploy
# sudo looks for commands only on its own PATH (secure_path), which is the PATH
# this script runs with, and /opt/meshly/bin isn't on it. A link in the first of
# these folders that is makes "sudo meshly-deploy" work.
link=
for d in /usr/local/sbin /usr/local/bin /usr/sbin; do
  case ":$PATH:" in *":$d:"*) link=$d/meshly-deploy; break ;; esac
done
if [ -n "$link" ]; then
  ln -sfn /opt/meshly/bin/meshly-deploy "$link"
else
  echo "warning: no folder on sudo's PATH for a link, so use sudo /opt/meshly/bin/meshly-deploy"
fi
install -d -m 700 /var/lib/meshly-deploy /var/backups/meshly

ENV=/etc/meshly/deploy.env
if [ ! -s $ENV ]; then
  echo "A fine-grained GitHub token for Taimoo-r/meshly-atrium-mvp only, with read-only Actions and Contents."
  read -rsp "GitHub token: " token
  echo
  [ -n "$token" ] || { echo "no token given"; exit 1; }
  (umask 077 && printf 'DEPLOY_TOKEN=%s\nDEPLOY_REPO=Taimoo-r/meshly-atrium-mvp\nDEPLOY_BRANCH=dev\nDEPLOY_WORKFLOW=ci.yml\nDEPLOY_DB=cc\n' "$token" > $ENV)
  touch /var/lib/meshly-deploy/paused
  echo "wrote $ENV; automatic deploys start paused"
fi
chmod 600 $ENV

# Each deploy first dumps the database as the postgres user.
if command -v pg_dump >/dev/null && runuser -u postgres -- psql -Atqc 'select 1' cc >/dev/null 2>&1; then
  echo "a database dump before each deploy: on (database cc, kept in /var/backups/meshly)"
else
  echo "warning: the postgres user can't dump database cc, so deploys will wait at the backup. Fix it, or set DEPLOY_DB= (empty) in $ENV to deploy without one"
fi

cat > /etc/systemd/system/meshly-deploy.service <<'EOF'
[Unit]
Description=Meshly: deploy the newest tested build of the branch (scripts/ops/meshly-deploy.sh)
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=/opt/meshly/bin/meshly-deploy check
TimeoutStartSec=20min
PrivateTmp=yes
EOF

cat > /etc/systemd/system/meshly-deploy.timer <<'EOF'
[Unit]
Description=Meshly: look for a new tested build every minute

[Timer]
OnActiveSec=30s
OnBootSec=2min
OnUnitInactiveSec=1min
AccuracySec=5s

[Install]
WantedBy=timers.target
EOF
systemctl daemon-reload
systemctl enable --now meshly-deploy.timer
echo
/opt/meshly/bin/meshly-deploy status
echo
echo "Next: sudo meshly-deploy check --dry-run, then sudo meshly-deploy resume. Log: journalctl -u meshly-deploy"
