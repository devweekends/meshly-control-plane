# Operations

How the live platform is put together, and how to update and recover it. Secret values and the main server's public IP are deliberately not here: get the IP from the AWS console (the instance named `multivendor`).

Only Taimoor deploys to the live server.

## What runs where

| Machine | What | Notes |
|---|---|---|
| Main server (`multivendor`) | Everything below | AWS, Sydney (`ap-southeast-2`), t3.small, 30 GB, Amazon Linux 2023. SSH as `ec2-user` with `multivendor-key.pem` |
| `meshly-builder` | Builds apps from source | AWS, same zone, c7i-flex.large, Docker + Railpack + BuildKit. **Costs about $0.11 an hour, so keep it stopped when idle.** Its public IP changes on every start |
| `meshly-amd-1`, `meshly-amd-2` | Community capacity | Oracle Cloud Always Free, 1 GB, Oracle Linux 9, Mumbai. SSH as `opc` with `meshly-oci` |

The main server's security group decides who can reach SSH. If SSH times out, check that your current IP is allowed; home ISPs change it.

Services on the main server:

| Service | Listens on | Data and config |
|---|---|---|
| `meshly-cp` (control plane) | 127.0.0.1:8080 | Binary in `/opt/meshly/bin`, downloads in `/opt/meshly/download` |
| `meshly-piko` | proxy 127.0.0.1:8100, upstream 127.0.0.1:8001, admin 127.0.0.1:8002, gossip 127.0.0.1:8003 | Timeouts in `/etc/systemd/system/meshly-piko.service.d/timeouts.conf` |
| `postgresql` | 127.0.0.1:5432 | Database and role `cc` |
| `meshly-vm` (VictoriaMetrics) | 127.0.0.1:8428 | `/var/lib/meshly-vm` |
| `meshly-vl` (VictoriaLogs) | 127.0.0.1:9428 | `/var/lib/meshly-vl`, 7 days, 2 GiB at most |
| `meshly-registry` | 127.0.0.1:5000 | `/var/lib/meshly-registry`, config `/opt/meshly/registry.yml` |
| `nginx` | 80, 443 | `conf.d/meshlycloud.conf`, `conf.d/meshlycloud-registry.conf`, `conf.d/meshly.conf` (the old vendorzone names) |

**Secrets, never to be printed or committed:** `/etc/meshly/meshly.env` (database URL, Piko secret, admin token, `SECRETS_KEY`) and `/etc/meshly/registry.env`.

**Keep a copy of `SECRETS_KEY` off the server.** Without it, stored secrets can't be opened.

## GitHub token

Without a token, the control plane has 60 GitHub API requests an hour, shared by every deploy and import. The control plane logs this when it starts, and stops imports while keeping the last 20 for deploys.

Create a fine-grained personal access token on GitHub with **public repositories, read-only** and no other permissions. Don't give it access to private repositories. Then, on the main server:

```bash
sudo bash -c 'read -rsp "GitHub token: " t; echo; echo "GITHUB_TOKEN=$t" >> /etc/meshly/meshly.env'
```

```bash
sudo systemctl restart meshly-cp
```

## GitHub App

This lets people connect GitHub and deploy private repositories. Without it, public repositories work as before. It takes four values from the App's settings on GitHub: the client ID, a client secret, the private key (`.pem`) and the webhook secret. The webhook secret must be the one saved there.

On the main server, this asks for each one without showing it:

```bash
sudo bash -c 'read -rp "Client ID: " id; read -rsp "Client secret: " sec; echo; read -rsp "Webhook secret: " hook; echo; echo "Paste the whole private key, then press Enter and Ctrl-D:"; stty -echo; key=$(base64 -w0); stty echo; { echo "GITHUB_CLIENT_ID=$id"; echo "GITHUB_CLIENT_SECRET=$sec"; echo "GITHUB_WEBHOOK_SECRET=$hook"; echo "GITHUB_APP_KEY=$key"; } >> /etc/meshly/meshly.env'
```

```bash
sudo systemctl restart meshly-cp
```

If a value is wrong the rest of the platform still runs, and the log says why connecting GitHub is off:

```bash
sudo journalctl -u meshly-cp -n 50 --no-pager | grep -i "github"
```

The private key can make tokens for every installation, so it needs the same care as `SECRETS_KEY`. The App was made public on 2026-11-21, so anyone can connect, before the [Phase 0](roadmap.md#phase-0-safe-for-strangers) fixes are done.

The same App signs people in with GitHub ([0023](decisions/0023-sign-in-with-google-and-github.md)), through the same callback. For that it needs one more permission: in the App's settings, **Permissions & events > Account permissions > Email addresses: Read-only**, then **Save**. GitHub asks each person to accept it the next time they authorize. Without it, only people with a public email on their GitHub profile can sign in with GitHub; the rest see "We did not get a verified email address".

nginx allows request bodies of 2 MB on the dashboard's address, and the control plane reads webhooks up to that size. Deploy on push will need more for very large pushes.

## Sign in with Google

This adds "Continue with Google" to the log-in and sign-up pages ([0023](decisions/0023-sign-in-with-google-and-github.md)). Without it the button is hidden and nothing else changes. It takes two values from an OAuth client in Google Cloud.

1. In the [Google Cloud console](https://console.cloud.google.com/), pick or create a project for Meshly.
2. Open **Google Auth Platform**. Under **Branding**, set the app name (Meshly), a support email and a developer contact email. Under **Audience**, choose **External**.
3. Under **Clients**, click **Create client**:
   - Application type: **Web application**.
   - **Authorized redirect URIs:** `https://meshlycloud.com/api/v1/auth/google/callback`. This must match `PUBLIC_URL` plus that path exactly.
   - **Authorized JavaScript origins:** none needed.
4. Copy the **client ID** and **client secret**. Google may show the secret only once.
5. Under **Audience**, click **Publish app**. While it is in **Testing**, only the test users listed there can sign in. We ask only for `openid`, `email` and `profile`, so Google needs no review. Uploading a logo starts a brand check, so leave it out unless you want that.

On the main server, this asks for both without showing the secret:

```bash
sudo bash -c 'read -rp "Google client ID: " id; read -rsp "Google client secret: " sec; echo; { echo "GOOGLE_CLIENT_ID=$id"; echo "GOOGLE_CLIENT_SECRET=$sec"; } >> /etc/meshly/meshly.env'
```

```bash
sudo systemctl restart meshly-cp
```

If only one of the two is set, the rest of the platform still runs and the log says why Google is off:

```bash
sudo journalctl -u meshly-cp -n 50 --no-pager | grep -i "google"
```

Sign-ins under way use a key made from `PIKO_SECRET`. Changing that secret only makes people who are halfway through a sign-in start again.

## Addresses

| Name | What |
|---|---|
| `meshlycloud.com` | Dashboard and API |
| `tunnel.meshlycloud.com` | Piko upstream, for agents |
| `registry.meshlycloud.com` | Image registry |
| `{name}.meshlycloud.com` | Apps |

DNS is at Cloudflare, proxied, and a domain admin controls it. The origin certificate (`/etc/nginx/meshlycloud/origin.pem`) is self-signed for Cloudflare, so the records must stay proxied ([incident](incidents/2026-11-06-cloudflare-dns-only-broke-https.md)). Cloudflare Free caps request bodies at 100 MB and proxied requests at 100 s.

## Update the control plane and downloads

Build in WSL from a clean `dev`. If the dashboard changed, run `npm run build` in `web/` first and commit `internal/cp/ui`.

```bash
export CGO_ENABLED=0
bash scripts/package-provider.sh https://meshlycloud.com https://tunnel.meshlycloud.com
mkdir -p dist/server
GOOS=linux GOARCH=amd64 go build -ldflags "-s -w" -o dist/server/controlplane ./cmd/controlplane
```

Upload these to `~/cc-upload` on the main server: `dist/server/controlplane`, `dist/Meshly.zip`, `dist/download/ccloud-linux-amd64`, `dist/download/agent-linux-amd64` and `scripts/ops/update.sh`.

Then, on the main server:

```bash
cd ~/cc-upload && sudo bash update.sh
```

[`update.sh`](../scripts/ops/update.sh) keeps the old binary as `controlplane.old-<time>`, restarts the service, and puts the old one back if the new one doesn't answer within 15 seconds. It then copies the downloads and deletes `~/cc-upload`, so a leftover `~/cc-upload` means an update hasn't been applied.

**Only the desktop app.** When only `cmd/meshly-desktop` or `packaging/` changed, replace just `Meshly.zip` and leave the control plane alone. Build it from a clean commit, as above. If the agent didn't change, put the live zip's `agent/meshly-agent` in it, so laptops get exactly the agent they already run. Upload it to `~` on the main server, then:

```bash
sudo install -m 644 -b -S .old-$(date +%Y%m%d-%H%M%S) ~/Meshly.zip /opt/meshly/download/Meshly.zip && rm ~/Meshly.zip
```

The old one stays next to it as `Meshly.zip.old-<time>`. Cloudflare checks the file with the server again (`cf-cache-status` REVALIDATED or EXPIRED), so the new zip was served at once on 2026-11-18. A browser that fetched it in the last 4 hours may still hand out its own copy.

New columns go in `internal/cp/store.go` as `ALTER TABLE … ADD COLUMN IF NOT EXISTS`: the live database already holds data.

**Roll back by hand:**

```bash
sudo install -m 755 /opt/meshly/bin/controlplane.old-<time> /opt/meshly/bin/controlplane
sudo systemctl restart meshly-cp
```

## Update an agent

```bash
sudo install -m 755 agent-linux-amd64 /usr/local/bin/ccloud-agent
sudo systemctl restart ccloud-agent
```

**This moves the machine's apps** until the [open incident](incidents/2026-11-07-agent-restart-counted-as-leaving.md) is fixed: the restart counts as leaving the pool, and any files the app wrote are lost with the container.

## Set up from scratch

The scripts are in [`scripts/ops/`](../scripts/ops/). Upload what each needs to `~/cc-upload`, then run it with `sudo`. They are safe to run again.

| Script | What it does |
|---|---|
| `vl-setup.sh` | VictoriaLogs, its service, and `VL_URL` |
| `registry-setup.sh` (with `registry.yml`, `meshlycloud-registry.conf`) | The registry, its nginx block, `REGISTRY_URL` and `REGISTRY_HOST` |
| `piko-timeouts.sh` | Piko's request timeouts ([why](decisions/0011-piko-timeouts.md)) |
| `builder-setup.sh` (with `origin.pem`, `agent-linux-amd64`, `join-builder.sh`) | Prepares the builder: private route to the registry, certificate trust, agent |
| `join-builder.sh` | Joins the builder with a key from Admin > Builders. Reads the key without showing it |

The builder also needs Docker, Railpack and a `buildkit` container; `ccloud join --builder` checks for them. Generate `SECRETS_KEY` once with `openssl rand -base64 32` and add it to `meshly.env`.

## The builder

Start it for a build or a test, and stop it afterwards:

```bash
ID=$(aws ec2 describe-instances --filters Name=tag:Name,Values=meshly-builder --query 'Reservations[].Instances[].InstanceId' --output text)
aws ec2 start-instances --instance-ids "$ID"
```

```bash
ID=$(aws ec2 describe-instances --filters Name=tag:Name,Values=meshly-builder --query 'Reservations[].Instances[].InstanceId' --output text)
aws ec2 stop-instances --instance-ids "$ID"
```

While it is stopped, builds wait in the queue. Its agent only dials out, so the changing IP doesn't matter. In Git Bash, set `MSYS_NO_PATHCONV=1` if an AWS CLI argument contains `/dev/`.

## Prepare a 1 GB Oracle Linux 9 machine

The image's defaults can hang a 1 GB machine ([incident](incidents/2026-11-07-amd-2-hung-on-first-boot.md)). Before anything else:

```bash
sudo systemctl stop dnf-makecache.timer dnf-makecache.service
sudo systemctl disable --now kdump dnf-makecache.timer
sudo grubby --update-kernel=ALL --remove-args=crashkernel
sudo sed -i "s/ *crashkernel=[^ \"]*//" /etc/default/grub
sudo systemctl reboot
```

Install Podman with its memory capped, and only the two repositories it needs:

```bash
sudo systemctl stop oracle-cloud-agent
sudo systemd-run --unit=podman-install -p MemoryMax=650M -p MemorySwapMax=2G -p Nice=10 -p IOSchedulingClass=idle dnf install -y --disablerepo="*" --enablerepo=ol9_baseos_latest,ol9_appstream --setopt=install_weak_deps=False podman
```

Join with `ccloud join`, then add `-reserve-mem 200` to the agent's service: the default 512 MB reserve leaves nothing for apps on 1 GB. Oracle's agent (about 200 MB) and PCP (about 100 MB) are disabled on `meshly-amd-2` to make room; `meshly-amd-1` still runs them.

## What must survive

| On the main server | If lost |
|---|---|
| Postgres: accounts, organizations, apps, sealed secrets | Everything is gone |
| `/etc/meshly/meshly.env` | Secrets unreadable, agents can't connect |
| `/var/lib/meshly-registry` | Apps built from source can't be pulled on new machines until rebuilt |
| Certificates in `/etc/nginx/meshlycloud/` and `/etc/letsencrypt` | HTTPS down until replaced |
| VictoriaMetrics and VictoriaLogs data | History only |

**There are no automatic backups on this server** (checked 2026-11-08). This is in [Phase 0](roadmap.md#phase-0-safe-for-strangers). Until then, take an EBS snapshot before any risky change.

## Local development

See the README's "Run it locally". `scripts/dev-up.sh` must only ever remove the local machines' containers ([incident](incidents/2026-11-01-dev-script-removed-real-containers.md)). Never commit `dist/`.
