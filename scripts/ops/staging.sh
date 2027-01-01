#!/bin/bash
# staging.sh USER@SERVER DOMAIN [SSH OPTIONS...]: make a new, empty server the
# staging server, from your own computer (decision 0075).
#
#   bash scripts/ops/staging.sh ec2-user@SERVER staging.meshlycloud.com -i KEY.pem
#
# The server: Amazon Linux 2023, x86-64, 2 GB of memory, 20 GB of disk, and
# ports 80 and 443 open to everyone. DNS, both pointing at it and, at
# Cloudflare, "DNS only" (grey cloud): DOMAIN and *.DOMAIN.
#
# It installs what the live server runs (PostgreSQL, Piko, VictoriaMetrics,
# VictoriaLogs), writes /etc/meshly/meshly.env with new secrets, and puts Caddy
# in front, which gets free certificates by itself. Then go-live.sh makes the
# server follow dev. Safe to run again: it keeps the data and the secrets.
set -euo pipefail

PIKO=v0.10.1 PIKO_SUM=11e1c4f25a2f5ca1f56576ca98222b63e8e35da2c3c197e37de5849053670199
VM=v1.106.1 VM_SUM=f8b9473446e0283e1a7959755ec3adee85a49161d07020410c2a0b893fd226ef
CADDY=2.11.9 CADDY_SUM=5b8cb7faf8726a2028ad96a66e54e6e81e8f361bc6175e5d22bbd997cc5177fb

usage() { echo "usage: staging.sh USER@SERVER DOMAIN [ssh options]" >&2; exit 2; }
die() { echo "staging.sh: $*" >&2; exit 1; }

check_domain() {
  [[ $1 =~ ^[a-z0-9-]+(\.[a-z0-9-]+)+$ ]] || die "'$1' isn't a domain name such as staging.meshlycloud.com"
  [ "$1" != meshlycloud.com ] || die "meshlycloud.com is the live site"
}

fetch() { # fetch URL SHA256 FILE
  curl --fail --silent --show-error --location --proto =https --proto-redir =https --retry 3 -o "$3" "$1"
  echo "$2  $3" | sha256sum -c --quiet - || die "$1 isn't the file this script was written for"
}

unit() { # unit NAME DESCRIPTION USER MEMORY COMMAND: a service like the live server's; more lines on stdin
  cat >"/etc/systemd/system/$1.service" <<EOF
[Unit]
Description=$2
After=network-online.target postgresql.service
Wants=network-online.target

[Service]
User=$3
ExecStart=$5
Restart=always
RestartSec=2
MemoryMax=$4
$(cat)

[Install]
WantedBy=multi-user.target
EOF
}

answers() { # answers URL: wait up to 20 seconds for it
  local i
  for ((i = 0; i < 20; i++)); do
    curl -s -o /dev/null --max-time 2 "$1" && return 0
    sleep 1
  done
  return 1
}

on_server() {
  local domain=$1 env=/etc/meshly/meshly.env bin=/opt/meshly/bin t pw
  [ "$(id -u)" = 0 ] || die "run it with sudo"
  grep -q '^PLATFORM_ID="platform:al2023"' /etc/os-release || die "this needs Amazon Linux 2023"
  [ "$(uname -m)" = x86_64 ] || die "this needs an x86-64 server: the control plane's bundle is built for it"
  # Never on the live server, or on one that serves something else.
  if [ -e $env ]; then
    grep -qx "PUBLIC_URL=https://$domain" $env || die "this server already runs Meshly for another address: nothing was changed"
  elif [ -e $bin/controlplane ] || systemctl is-active --quiet nginx || systemctl is-active --quiet httpd; then
    die "this server already runs something: use a new one. Nothing was changed"
  fi

  echo "installing PostgreSQL, Piko, VictoriaMetrics, VictoriaLogs and Caddy"
  dnf install -y -q postgresql16-server tar gzip >/dev/null
  id meshly >/dev/null 2>&1 || useradd --system --no-create-home --shell /sbin/nologin meshly
  id caddy >/dev/null 2>&1 || useradd --system --no-create-home --shell /sbin/nologin caddy
  install -d -m 755 /opt/meshly /opt/meshly/bin /opt/meshly/download
  install -d -m 700 /etc/meshly
  t=$(mktemp -d)
  # shellcheck disable=SC2064 # $t is this function's own: expand it now
  trap "rm -rf '$t'" EXIT
  if [ ! -x $bin/piko ]; then
    fetch "https://github.com/andydunstall/piko/releases/download/$PIKO/piko-linux-amd64" $PIKO_SUM "$t/piko"
    install -m 755 "$t/piko" $bin/piko
  fi
  if [ ! -x $bin/victoria-metrics ]; then
    fetch "https://github.com/VictoriaMetrics/VictoriaMetrics/releases/download/$VM/victoria-metrics-linux-amd64-$VM.tar.gz" $VM_SUM "$t/vm.tar.gz"
    tar xzf "$t/vm.tar.gz" -C "$t" victoria-metrics-prod
    install -m 755 "$t/victoria-metrics-prod" $bin/victoria-metrics
  fi
  if [ ! -x $bin/caddy ]; then
    fetch "https://github.com/caddyserver/caddy/releases/download/v$CADDY/caddy_${CADDY}_linux_amd64.tar.gz" $CADDY_SUM "$t/caddy.tar.gz"
    tar xzf "$t/caddy.tar.gz" -C "$t" caddy
    install -m 755 "$t/caddy" $bin/caddy
  fi
  # A small server runs out of memory while a deploy unpacks its bundle.
  if [ -z "$(swapon --show --noheadings)" ] && [ ! -e /swapfile ]; then
    dd if=/dev/zero of=/swapfile bs=1M count=1024 status=none && chmod 600 /swapfile && mkswap -q /swapfile
    if swapon /swapfile; then echo '/swapfile none swap sw 0 0' >>/etc/fstab; else echo "warning: no swap"; rm -f /swapfile; fi
  fi

  # The database. Only this server reaches it, with a password.
  if [ ! -s /var/lib/pgsql/data/PG_VERSION ]; then
    postgresql-setup --initdb >/dev/null
    sed -i '1i host cc cc 127.0.0.1/32 scram-sha-256' /var/lib/pgsql/data/pg_hba.conf
  fi
  systemctl enable --now postgresql 2>/dev/null
  if [ ! -e $env ]; then
    pw=$(openssl rand -hex 24)
    (cd / && runuser -u postgres -- psql -q -v ON_ERROR_STOP=1 <<EOF
DO \$\$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'cc') THEN CREATE ROLE cc LOGIN; END IF; END \$\$;
ALTER ROLE cc PASSWORD '$pw';
SELECT 'CREATE DATABASE cc OWNER cc' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'cc') \gexec
EOF
    )
    # Secrets are made here and belong to this server only: never copy the live
    # server's, or one that leaks from staging opens both.
    (umask 077 && cat >$env.new <<EOF
# The staging server's settings, made by scripts/ops/staging.sh. Secrets:
# never print or commit this file. After a change: systemctl restart meshly-cp
DATABASE_URL=postgres://cc:$pw@127.0.0.1:5432/cc
PUBLIC_URL=https://$domain
TUNNEL_URL=https://tunnel.$domain
APP_URL=https://{name}.$domain/
VPS_LINK_URL=https://{port}-{name}.$domain/
CLIENT_IP_HEADER=X-Real-IP
VM_URL=http://127.0.0.1:8428
VL_URL=http://127.0.0.1:9428
PIKO_ADMIN=http://127.0.0.1:8002
PIKO_SECRET=$(openssl rand -hex 32)
SECRETS_KEY=$(openssl rand -base64 32)
ADMIN_TOKEN=$(openssl rand -hex 32)
# Off until set, each with an account or key of staging's own (docs/operations.md):
# GOOGLE_CLIENT_ID, GOOGLE_CLIENT_SECRET            sign in with Google
# GITHUB_CLIENT_ID, GITHUB_CLIENT_SECRET, GITHUB_APP_KEY, GITHUB_WEBHOOK_SECRET
# GITHUB_TOKEN                                      more than 60 GitHub requests an hour
# RESEND_API_KEY, MAIL_FROM                         emails and password resets
# REGISTRY_URL, REGISTRY_HOST                       building apps from source
# VPS_COPIES and its keys                           VPS copies, in a bucket of its own
EOF
    )
    mv $env.new $env
  fi

  unit meshly-piko "Meshly Piko (tunnels that carry visitors to apps)" meshly 150M \
    "$bin/piko server --proxy.bind-addr 127.0.0.1:8100 --upstream.bind-addr 127.0.0.1:8001 --admin.bind-addr 127.0.0.1:8002 --cluster.gossip.bind-addr 127.0.0.1:8003 --upstream.auth.hmac-secret-key \${PIKO_SECRET} --proxy.http.read-timeout 10m --proxy.http.write-timeout 1h --proxy.timeout 1h" \
    <<<"EnvironmentFile=$env"
  unit meshly-vm "VictoriaMetrics for Meshly" meshly 200M \
    "$bin/victoria-metrics -storageDataPath=/var/lib/meshly-vm -retentionPeriod=30d -httpListenAddr=127.0.0.1:8428 -memory.allowedPercent=15" \
    <<<"StateDirectory=meshly-vm"
  unit meshly-cp "Meshly control plane (staging)" meshly 200M \
    "$bin/controlplane -addr 127.0.0.1:8080 -metrics-db /var/lib/meshly/metrics.db -download-dir /opt/meshly/download" \
    <<<"EnvironmentFile=$env
StateDirectory=meshly"
  unit meshly-caddy "Caddy, in front of Meshly (HTTPS for $domain and its apps)" caddy 200M \
    "$bin/caddy run --config /etc/caddy/Caddyfile" <<'EOF'
ExecReload=/opt/meshly/bin/caddy reload --config /etc/caddy/Caddyfile
StateDirectory=caddy
Environment=XDG_DATA_HOME=/var/lib/caddy XDG_CONFIG_HOME=/var/lib/caddy
AmbientCapabilities=CAP_NET_BIND_SERVICE
EOF

  install -d -m 755 /etc/caddy
  local re=${domain//./\\.}
  cat >/etc/caddy/Caddyfile <<EOF
# Made by scripts/ops/staging.sh. The same routes as the live server's nginx.
{
	${STAGING_TLS:-}
	on_demand_tls {
		ask http://127.0.0.1:8090/
	}
}

(controlplane) {
	reverse_proxy 127.0.0.1:8080 {
		# The visitor, replacing one they sent themselves (decision 0055).
		header_up X-Real-IP {remote_host}
		flush_interval -1
	}
}

(staging) {
	header X-Robots-Tag "noindex, nofollow"
}

$domain {
	import staging
	request_body {
		max_size 48MB
	}
	import controlplane
}

tunnel.$domain {
	reverse_proxy 127.0.0.1:8001
}

*.$domain {
	import staging
	tls {
		on_demand
	}
	@link header_regexp Host ^[0-9]+-[a-z][a-z0-9-]*\.
	handle @link {
		import controlplane
	}
	@app header_regexp app Host ^([a-z0-9-]+)\.
	handle @app {
		reverse_proxy 127.0.0.1:8100 {
			header_up x-piko-endpoint {re.app.1}
		}
	}
}

# Before it gets a certificate for a name, Caddy asks here. Yes only for an app
# or a link that runs now: Let's Encrypt gives 50 new ones a week for all of a
# domain's names together, and a stranger could use them up by asking for
# made-up names.
http://127.0.0.1:8090 {
	bind 127.0.0.1
	# Under the wildcard above, so Caddy asks about it too.
	@tunnel query domain=tunnel.$domain
	handle @tunnel {
		respond 200
	}
	@link vars_regexp link {query.domain} ^([0-9]+-[a-z][a-z0-9-]*)\.$re\$
	handle @link {
		rewrite * /?
		reverse_proxy 127.0.0.1:8080 {
			header_up Host {re.link.1}.$domain
			@none status 404 5xx
			handle_response @none {
				respond 403
			}
			handle_response {
				respond 200
			}
		}
	}
	@app vars_regexp app {query.domain} ^([a-z][a-z0-9-]*)\.$re\$
	handle @app {
		rewrite * /?
		reverse_proxy 127.0.0.1:8100 {
			header_up Host {re.app.1}.$domain
			header_up x-piko-endpoint {re.app.1}
			@none status 502
			handle_response @none {
				respond 403
			}
			handle_response {
				respond 200
			}
		}
	}
	handle {
		respond 403
	}
}
EOF
  $bin/caddy validate --config /etc/caddy/Caddyfile >"$t/caddy.log" 2>&1 || { tail -3 "$t/caddy.log" >&2; die "Caddy refuses its settings"; }

  # Holds the control plane's place until the first deploy.
  if [ ! -e $bin/controlplane ]; then
    printf '#!/bin/sh\n# Until the first deploy (scripts/ops/staging.sh).\nexec sleep infinity\n' >"$t/cp"
    install -m 755 "$t/cp" $bin/controlplane
  fi
  systemctl daemon-reload
  systemctl enable meshly-piko meshly-vm meshly-cp meshly-caddy 2>/dev/null
  systemctl restart meshly-piko meshly-vm meshly-caddy
  systemctl start meshly-cp
  bash "$(dirname "$0")/vl-setup.sh"
  answers http://127.0.0.1:8002/status/cluster/nodes || die "Piko doesn't answer: journalctl -u meshly-piko"
  answers http://127.0.0.1:8428/health || die "VictoriaMetrics doesn't answer: journalctl -u meshly-vm"
  answers http://127.0.0.1:8090/ || die "Caddy doesn't answer: journalctl -u meshly-caddy"
  echo
  echo "ready for the first deploy. Keep a copy of SECRETS_KEY only if staging's data matters to you."
}

[ $# -ge 2 ] || usage
if [ "$1" = --on-server ]; then
  check_domain "$2"
  on_server "$2"
  exit
fi
host=$1 domain=$2
shift 2
case $host in -* | "") usage ;; esac
check_domain "$domain"
cd "$(dirname "$0")"

# Both names must answer with the same address, and not Cloudflare's: with its
# proxy on, the certificates below fail, and its own free one doesn't cover
# names two levels down.
if command -v dig >/dev/null; then
  a=$(dig +short A "$domain" | tail -1)
  b=$(dig +short A "certainly-not-an-app.$domain" | tail -1)
  case $a in
  "") die "$domain has no DNS record yet: add A records for $domain and *.$domain, both DNS only" ;;
  104.1[6-9].* | 104.2[0-9].* | 172.6[4-9].* | 172.7[01].* | 188.114.*) die "$domain points at Cloudflare's proxy: add A records for $domain and *.$domain with the server's address, both DNS only (grey cloud)" ;;
  esac
  [ "$a" = "$b" ] || die "*.$domain points at '$b' and $domain at '$a': both need the server's address, DNS only"
fi

echo "setting up $host as https://$domain"
tar -cf - staging.sh vl-setup.sh | ssh "$@" "$host" 'mkdir -p ~/meshly-staging && tar -xf - -C ~/meshly-staging'
ssh -t "$@" "$host" "sudo bash ~/meshly-staging/staging.sh --on-server $domain"
bash go-live.sh "$host" dev "$@"
echo
echo "Within a minute or two: https://$domain"
echo "Sign up there at once: the first account becomes the admin."
