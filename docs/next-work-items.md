# Community Cloud: next work items

> **Replaced as the plan by [`roadmap.md`](roadmap.md) on 2026-11-08.** Kept for its detailed hand-in lists, and because the task sheet links here. The states below are from October; `roadmap.md` has what is true now. The branch for new work is `dev`, and the main server's name is now `meshlycloud.com`.

29 Oct 2026 · Muhammad Taimoor

Eight items for collaborators to pick up. Each section says what we are building and why, what exists today, what to hand in, and when it counts as done.

## At a glance

| # | Item | Size | Depends on | Owner | Status |
|---|------|------|------------|-------|--------|
| 1 | Logs and metrics (VictoriaLogs) | M | none | | Not started |
| 2 | Secrets, variables and storage | L | none | | Not started |
| 3 | Templates (one-click app stacks) | S, then L | 5 (health path); phase 2 needs 2 (volumes) | | Not started |
| 4 | App update and rollback | L | 5 | | Not started |
| 5 | App-level health checks | M | none | | Not started |
| 6 | Terminal access | M–L | none | | Not started |
| 7 | Custom domains | M–L | none (needs the live server) | | Not started |
| 8 | Cron jobs | M | 1 helps (run logs) | | Not started |

Start 5 before 4. Items 2, 5 and 6 all change the agent's sync messages (`internal/proto`), and items 4 and 8 both change the scheduler, so agree on those changes before you write code.

## How it fits

```
 visitors ──HTTPS──► nginx (EC2) ──► Piko proxy ──tunnel per app──► agent ──► app container (Podman)
                         │                                            ▲          on a laptop (WSL)
 dashboard / CLI ──HTTPS─┘──► control plane (Go) ◄──long-poll sync────┘          or a Linux server
                                  │        │
                              Postgres   VictoriaMetrics
```

- **Control plane (CP):** a Go API with the React dashboard built in. It keeps everything in Postgres and metrics in VictoriaMetrics. It decides which machine runs each app.
- **Agent:** runs on every machine. It makes one long-polled `POST /agent/v1/sync` at a time, held up to 10 s. The request reports app state, free capacity, metric samples and logs. The reply carries the full list of what should run.
- **Piko:** each serving copy of an app opens its own tunnel from the agent, so visitors reach `https://<app>.meshly.vendorzone.tech` without any port being open at home.

Where each item lands:

| Item | CP | Agent | Dashboard | Live server |
|---|---|---|---|---|
| 1 | yes | yes | yes | yes (VictoriaLogs service) |
| 2 | yes | yes | yes | yes (secrets key) |
| 3 | yes | phase 2 (pods) | yes | |
| 4 | yes | small | yes | |
| 5 | small | yes | yes | |
| 6 | yes | yes | yes | |
| 7 | yes | | yes | yes (nginx, certificates) |
| 8 | yes | | yes | |

## How we work

- **Repo:** `github.com/Taimoo-r/meshly-atrium-mvp`, branch `community-cloud`. Branch from it as `feat/<item>` and open a pull request back into `community-cloud`. Leave `main` alone.
- **Run it locally** (WSL Ubuntu as root, with Podman). The README section "Run it locally" has the two test databases. Then:
  - `bash scripts/dev-up.sh` starts the stack; open http://localhost:9080. The first account you sign up becomes the admin.
  - `bash scripts/dev-up.sh agent lab-1 KEY` adds a machine. Get the key from Provide → Add a machine.
  - `bash scripts/dev-up.sh down` stops it, and `reset` also deletes the data.
- **Every pull request brings:**
  - Go tests in the style of `internal/cp/web_test.go`; `go vet ./...` and `go test ./...` must pass.
  - API changes written into `contracts/openapi.yaml`, plus a short README note.
  - Dashboard changes in `web/`, built with `npm run build` (it writes `internal/cp/ui`). Update the desktop app (`cmd/meshly-desktop/ui`) too if laptop owners see the feature.
  - A one-minute demo: a screen recording or the exact steps.
- **Database:** the live database already holds data. New columns go in `internal/cp/store.go` as `ALTER TABLE … ADD COLUMN IF NOT EXISTS`, not only in `CREATE TABLE`.
- **Never commit** keys, tokens, `.env` files or `dist/`, and never print secret values in logs.
- **Live server:** only Taimoor deploys to it. Changes there (nginx, systemd, certificates) go through him. vendorzone.tech shares that nginx, so its site config must not change.

## 1. Logs and metrics

**Goal:** keep app logs with history and search, and keep metrics as they are. Metrics and logs are different kinds of data, so each goes to the store built for it.

| Data | Example | Store | Why |
|---|---|---|---|
| Metrics: numbers over time | CPU %, memory MB, machines online | VictoriaMetrics (have) | Compact; fast graphs over a time range; Prometheus-compatible; under 200 MB of RAM on our server; kept 30 days |
| Logs: text lines from apps | `GET /cart 500 in 31 ms` | **VictoriaLogs (to add)** | VictoriaMetrics only stores numbers. VictoriaLogs is from the same team (one small binary, low RAM) and adds full-text search and live tail |
| Events: what the platform did | deployed, moved, failed over, evicted | Postgres | Few rows, joined with apps and users; a `failovers` table exists already |

**Today:**
- **Metrics are done.** The agent samples each app every 5 s and sends the samples with the sync. The CP writes them to `/api/v1/import/prometheus`, and the dashboard graphs read `/api/v1/query_range` (`internal/cp/metrics_vm.go`, `internal/agent/metrics.go`).
- **Logs are only a snapshot.** The agent sends the last 200 lines (at most 16 KB) every 30 s, or every 2 s while someone has the Logs page open. Postgres keeps only the latest batch (`instances.output`). There's no history and no search, and the lines are gone once the copy moves.

**Hand in:**
- VictoriaLogs on the live server: listening on localhost only, as a systemd unit with a memory cap and 7-day retention. Add it to the README's local setup too.
- Agent: send only new lines (`podman logs --since`), each tagged with app, copy, machine, org, stdout/stderr and time. Cap the lines per second and the line length per app.
- CP: write lines to VictoriaLogs (`/insert/jsonline`). `GET /api/v1/deployments/{name}/logs?since=&q=&limit=` reads them back. The CP checks who may read; VictoriaLogs is never exposed directly.
- Dashboard Logs tab: a time range, a search box, live tail, and a filter by copy or machine.
- Keep today's Postgres snapshot as the fallback when VictoriaLogs isn't configured, the same way metrics fall back to SQLite.
- Optional: an Events timeline per app, built from what the platform did.

**Watch out:** logs can hold personal data or keys, so only the app's owner and their org admins can read them. Laptops upload these lines over home internet, which is why the caps matter.

**Done when:** after a failover, the old copy's lines are still searchable. A test shows another account gets 404 on someone else's logs.

## 2. Secrets, variables and storage

**Goal:** an app's secrets never reach a machine we can't trust. Plain variables stay simple.

**Why not just keep them on the machines?** Community laptops belong to strangers. Whoever runs an app can read every key it holds, through `podman inspect` or the files the agent writes.

**Today:**
- Every variable is stored as plain JSON in Postgres (`workloads.env`) and sent with every sync.
- On the machine, the values land in `/var/lib/fyp-agent/state.json` and in `env/<copy>.env`. Both are 0600, which keeps other users out but not the machine's owner.

**Decided: secrets go through a proxy on the CP (option D).** The real key stays on the CP, encrypted. The app gets a stand-in token instead:

```
app on laptop ──Bearer ccs_…──► CP /egress ──Bearer sk-…──► api.openai.com
```

For example, the container gets `OPENAI_API_KEY=ccs_7f3a…` and `OPENAI_BASE_URL=https://meshly.vendorzone.tech/egress/v1`, and the app's code doesn't change. Fly.io's open-source [tokenizer](https://github.com/superfly/tokenizer) works on the same idea.

**Hand in:**
- Three kinds of variable in the API and the deploy form:
  - **plain:** visible.
  - **protected key:** goes through the proxy.
  - **private secret:** see the open decisions below.
- Encrypted storage: AES-256-GCM, with the key in the live server's environment file. Values are write-only, so the API and the dashboard never return them.
- A stand-in token for each copy and each secret:
  - Created when the copy is placed and revoked when it stops or moves.
  - Only its hash is stored.
- The proxy at `/egress`:
  1. Check the token. It must belong to a copy that is still running.
  2. Find the secret and the one host it may go to.
  3. Swap in the real key. The header is `Authorization: Bearer` by default and configurable, e.g. `x-api-key`.
  4. Forward the request and stream the reply back (including server-sent events).
  5. Rate-limit and count requests per secret, and show the counts on the usage page.
- Agent: delete the env file once the container has started, and don't keep real values in `state.json`.

**Open decisions** (proposals; confirm with Taimoor):
- **Secrets the code must hold itself** (database passwords, signing keys) can't go through the proxy. Proposal: allowed in organization clouds only, and refused in the community cloud.
- **Storage.**
  - Proposal for the community: a temporary disk that is wiped when the app moves.
  - Proposal for org servers: real volumes, with the app pinned to that server and backed up.
  - Later: a per-app bucket reached through the same proxy.

**Watch out:**
- The proxy only covers keys sent in an HTTP header.
- While the app runs on a laptop, its owner can use the stand-in token through our proxy, though they can never see the real key. That's why each token works for one host only and is rate-limited.
- Proxied traffic goes through our server, which costs bandwidth.

**Code:** `internal/cp/store.go`, `web.go` (create deployment), `desired.go` (what is sent to machines), `internal/agent/runtime.go` (`writeEnv`), `state.go`, `web/src/pages/deploy.tsx`.

**Done when:** a test deploys an app with a protected key. On the machine, `state.json`, the env file and `podman inspect` show only `ccs_…`. A request through `/egress` reaches a test server carrying the real key, and the same token is refused once the app stops.

## 3. Templates (one-click app stacks)

**Goal:** a catalog like RumptyCloud's: pick Umami, WordPress, n8n, Ghost, Plausible or Vaultwarden and get a working app, with its database and storage, without setting anything up.

**Today:** the user types the image, port and size by hand, and an app is one container with no storage.

**Why not WordPress and the others yet:** they keep data that must survive restarts: a database, uploaded files, accounts. We have no volumes today. When a laptop leaves, the app's container is deleted and a fresh one starts on another machine, so posts and accounts would be lost. Data on a community laptop can also be read by its owner. These templates wait for item 2's volumes and backups, on org servers first.

**Hand in, phase 1 (now):**
- A catalog in the repo (for example `templates/*.yaml`), built into the CP and served at `GET /api/v1/templates`.
- For each template:
  - name, description, icon and category (Analytics, CMS, Automation, Security…)
  - its components, shown as tags (e.g. UMAMI, POSTGRESQL)
  - images pinned to versions (never `:latest`)
  - port, default size and mode
  - variables, each with a description, a default, required or not, and plain or secret
  - the health check path (item 5)
  - a docs link
- A dashboard gallery page with category badges and component tags; "Deploy" opens the normal deploy form already filled in.
- The apps that already work without storage: a static site, IT-Tools, Excalidraw, CyberChef, Swagger UI, a PDF API (Gotenberg), and a Node or Python starter.
- A check script that pulls each image and confirms it answers on its port.

**Hand in, phase 2 (stacks):**
- **Multi-container apps:** each one runs as a Podman pod, placed on one machine, with its containers talking over localhost. Examples: WordPress + MariaDB, Umami + Postgres, Ghost + MySQL, Plausible + Postgres + ClickHouse. n8n and Vaultwarden run alone with a volume.
- **Generated passwords:** database passwords are created at deploy time.
- **Persistent volumes with backups,** from item 2.
- **Where stacks may run:** this follows item 2's storage decision. The proposal is org servers only until backups exist.

**Watch out:**
- Vaultwarden holds people's passwords, so it runs on org servers with backups only.
- Plausible is the heaviest because of ClickHouse; size its default to match.
- Prefer images under about 300 MB, since laptops download them over home internet. They must be amd64 and allow self-hosting under their licence.
- Write our own descriptions rather than copying RumptyCloud's.

**Done when:** every template deploys and serves on the local stack, and a stack keeps its data after a restart.

## 4. App update and rollback

**Goal:** change a running app (image, variables, size, command) without deleting it and without downtime, and go back to an earlier version in one click.

**Today:** there is no update. You delete the app and create it again, so the address is down in between and the app may land on another machine. There's no version history.

**Hand in:**
- **Versions:** a `workload_versions` table holding number, image, command, variables, port, size, health settings, who and when. `workloads` points to its current version.
- **API:**
  - `PATCH /api/v1/deployments/{name}` creates a new version.
  - `GET …/versions` lists them.
  - `POST …/rollback` takes a version number.
- **Rolling switch, one copy at a time** (scheduler):
  1. Start a copy of the new version.
  2. Wait until it is ready (item 5).
  3. Open its tunnel. Copies share one Piko endpoint, so old and new both serve for a moment.
  4. Stop the old copy.
- **Automatic rollback:** if the new version isn't ready within a time limit (e.g. 3 min), stop it, keep the old one serving, and mark the version failed.
- **Dashboard:** an Edit button, plus a version list that shows what changed and has a "Roll back" button.

**Watch out:** during the switch an app briefly needs room for both copies, and that overlap must be billed fairly. A size change may need a different machine. For jobs, an update applies from the next run.

**Depends on:** item 5. Until it lands, "ready" means the container is running and its tunnel is up.

**Code:** `internal/cp/scheduler.go`, `store.go`, `web.go`, `desired.go`, `web/src/pages/deploy.tsx`. The agent should need little or nothing, since it already runs whatever the list says.

**Done when:** a test changes an app's image while a loop of requests sees no errors. Rollback brings the old image back, and a broken image rolls back on its own.

## 5. App-level health checks

**Goal:** notice an app that is running but not working, and fix it automatically: restart it first, then move it.

**Today:** we only check machines (syncs arriving, Piko tunnels, Podman working). Podman restarts a crashed process up to 3 times. An app that hangs, or answers 500 to everything, stays as it is.

**Hand in:**
- **Health settings per app** (API, deploy form, template defaults):
  - an HTTP path (e.g. `/healthz`) or a TCP port check
  - interval 10 s, timeout 2 s
  - 3 failures before acting
  - a startup grace period (60 s; longer for Java)
- **Agent:** probe `http://127.0.0.1:<port><path>` for each copy. Each copy is starting, ready or unhealthy.
- **Readiness:** open the Piko tunnel only once a copy is ready, and close it while it isn't. This lives in the `endpoints` map in `internal/agent/reconciler.go`.
- **Liveness:**
  1. After 3 failures in a row, restart the container.
  2. If it still fails after a few restarts, report the copy as failed with "health check failed".
  3. The existing failover then moves it, and the scheduler skips that machine for 10 min.
- **Reporting:** add a health field to the sync report. The CP stores it and the dashboard shows it per copy.
- **Standbys:** probe warm standbys too, so a broken standby is never promoted.

**Watch out:**
- An app without a health path keeps today's behaviour: a running container counts as healthy.
- Any 2xx or 3xx answer counts as healthy, and the probe must not follow redirects to other hosts.
- Keep the interval at 5 s or more to spare laptops' CPU.

**Code:** `internal/agent/reconciler.go`, `tunnel.go`, `internal/proto`, `internal/cp/api.go` (sync handler), `scheduler.go` (prefer healthy standbys), `web.go`, `web/src`.

**Done when:** a test app that starts answering 500 gets restarted and then moved. Its tunnel doesn't open until `/healthz` answers.

## 6. Terminal access

**Goal:** a shell inside your running app from the dashboard, for debugging, the way you would SSH into a cloud server. A second, optional goal is spot-style instances: a plain Linux container you rent cheaply and get a shell into, which can vanish when its laptop leaves (like an AWS Spot Instance).

**Today:** there's no way in; you only have logs.

**Hand in:**
- A dashboard terminal (xterm.js) → WebSocket to the CP → agent → `podman exec` with a PTY inside the container.
- A way to reach the agent, since machines can't accept incoming connections (home NAT). Pick one:
  - The agent opens a short-lived Piko endpoint for the session, and the CP connects through Piko with a one-time token.
  - The CP asks the agent, through the sync, to dial out to a CP WebSocket.
- **Who can open one:** only the app's owner and their org admins. Sessions time out after 15 min idle or 1 hour in total, and each one is recorded (who, when, which copy).
- **Optional "instance" kind:** an image like Ubuntu, kept running, with no port and terminal-only access, priced like spot. Its files are lost when it moves.

**Watch out:**
- Any abuse (scanning, mining, spam) would come from the laptop owner's home IP. In the community cloud, cap CPU, limit outgoing traffic and block port 25, or allow instances in organization clouds only.
- Keep today's container limits (no-new-privileges, process limit).
- The laptop's owner can see everything typed, so never paste secrets.

**Code:** a new `internal/agent/terminal.go`, `tunnel.go`, a new `internal/cp/terminal.go` plus a route, and a terminal page in `web/src`.

**Done when:** on the local stack, the owner opens a terminal into a running app, runs `ls` and closes it. Another account gets 403, and the session appears in the record.

## 7. Custom domains

**Goal:** let an app answer on its owner's own domain (`shop.example.com`) as well as on `<app>.meshly.vendorzone.tech`.

**Who owns a name:**
- Our own addresses (`<app>.meshly.vendorzone.tech`) stay first come, first served across the whole platform. App names are unique today.
- A custom domain is unique by its full hostname and belongs to whoever proves they control its DNS. So one user's `shop.example.com` and another's `shop.example.io` don't conflict, while nobody can claim a domain they don't control.

**Hand in:**
- **API:** `POST /api/v1/deployments/{name}/domains` takes a host and returns two DNS records to add:
  - routing: a CNAME to our apps hostname, or an A record for a bare domain
  - ownership: a TXT record `_meshly-verify.<host>` holding a token
- **Verification:** the CP checks both records. A unique index on the host makes it one owner per hostname. Recheck now and then, and stop routing a domain that no longer points at us.
- **Certificates:** automatic Let's Encrypt certificates, issued only for verified hosts. Pick an option that keeps vendorzone.tech's site untouched:
  - certbot plus a generated nginx server block per domain
  - nginx loading certificates by server name
  - Caddy's on-demand TLS behind an "ask" check on the CP
- **Routing:** the front proxy looks up which app owns the host and passes `x-piko-endpoint: <app>` to Piko, which uses that header to pick the tunnel.
- **Dashboard:** a Domains panel on the app page showing waiting for DNS, verified, certificate issued, or the error.
- **Related security fix:**
  - The problem: apps share the dashboard's site, so an app can plant a cookie that makes a visitor's dashboard use the attacker's account.
  - Now: rename the session cookie to `__Host-meshly_session`.
  - Later: serve app addresses from a separate domain.

**Watch out:** respect Let's Encrypt's rate limits. Cap the number of domains per app, e.g. 3.

**Done when:** after adding the two DNS records, a domain you own serves an app over HTTPS, and a second account can't claim the same host.

## 8. Cron jobs

**Goal:** run a container on a schedule (hourly, nightly) for backups, reports, scrapers and batch work. This suits laptops well, because a failed run can retry elsewhere.

**Today:** one-off jobs already work in the scheduler and agent. They run to completion, retry, go back in the queue when a laptop is lost, and keep their output. But only the admin CLI (`fyp run`, `POST /v1/workloads`) can start one. The dashboard deploys services only.

**Hand in:**
- **Jobs in the dashboard and API:** run once now, plus a list of runs with status, duration, machine, exit code and output (item 1's logs when ready).
- **Schedules:**
  - a cron expression (e.g. `0 2 * * *`) and a time zone
  - the job (image, command, variables, size)
  - retries and a maximum run time
  - an overlap rule: skip if the last run is still going, or allow it
  - an on/off switch
- **A CP loop every minute** that turns due schedules into job runs, which the existing scheduler places. If the CP was down, run the latest missed run once. Kill runs that go over their maximum time.
- **Billing:** community credits per run-minute, like services; organizations track usage.
- **Parser:** `robfig/cron/v3`.

**Watch out:** a run may start twice if a laptop vanishes mid-run, so jobs must be safe to repeat. For short jobs the image download dominates, so pre-downloading on likely machines helps. Show the time zone in the dashboard.

**Code:** a new `internal/cp/cron.go`, `scheduler.go` (jobs already handled), `store.go`, `web.go`, `web/src`.

**Done when:** a schedule of `*/2 * * * *` runs twice on the local stack. A run on a stopped agent is retried on another machine, and the history shows both runs.
