# Community Cloud

One platform, one API and one database for two clouds:

- **Community cloud**: anyone shares a laptop's spare CPU and memory (desktop app) or uses capacity others share. Providers earn credits for every minute their machines run apps; consumers spend them. `org_id` is empty.
- **Organization clouds**: an organization's own Linux servers, used only by its members, at no cost (usage is still recorded). `org_id` is set.

Consumers deploy a container image and get a public URL (`https://<app>.<apps-domain>`). The owner of a shared machine always comes first.

### How an organization works

1. Anyone signs up and picks **New organization**: they become its **admin**.
2. The admin's **Servers** page shows the organization's **server key** and the command that uses it. Whoever runs a Linux server (Podman, systemd, root) runs `sudo ccloud join --server URL --key sk_…`: it asks how much CPU and memory to share and installs the agent. Any number of servers join with the key, without an account, until the admin replaces it (servers that joined stay).
3. The **Members** page has the **invite link**. Whoever signs up through it is a **member**: they deploy, see their apps, logs, metrics and usage. Admins also see every app, the servers, the members and everyone's usage; they can make a member admin or remove them (their apps stop).
4. Nobody else sees the organization: the platform admin (the first account) is the only one who can look at another cloud (`?org=`).

Words: a **deployment** (workload) is what a consumer asked for; a **copy** (instance) runs on one machine as its **primary** (serving through a Piko tunnel) or **standby** (warm, no tunnel); an app's **size** is small, medium, large or custom CPU and memory, billed in **units** of ¼ core + 256 MB (whichever resource needs more); a **capacity promise** is what a provider shares, through the statuses **promised → provisioned → usable → used → offline**; a **lease** records one copy's use of a machine and, in the community cloud, bills its units by the minute.

## What is where (matches the LLD)

| Part | Code |
|---|---|
| Contracts: dashboard/desktop/CLI API, agent protocol | `contracts/openapi.yaml`, `contracts/agent-protocol.md` |
| API: config, Agent API (enroll, long-poll sync) | `internal/cp/api.go` |
| Router auth: sign-up (community provider/consumer, new organization, invite link), sessions | `internal/cp/accounts.go` |
| Organizations: server key, invite link, members, who sees which cloud | `internal/cp/orgs.go` |
| Capacity: promises, statuses, free memory, sizes | `internal/cp/capacity.go` |
| Machine registry: join (capped at the hardware), check-in | `internal/cp/registry.go` |
| Scheduler: `Strategy` (Community, Org, Standby), standby promotion, failovers | `internal/cp/scheduler.go` |
| Desired state, versions, wake-ups | `internal/cp/desired.go` |
| Health: offline 30 s, lost 2 min, Piko tunnel status (down in ~15 s), lease ends | `internal/cp/liveness.go` |
| Leases, the per-minute credit meter (community only), usage | `internal/cp/leases.go` |
| Metrics ingest: VictoriaMetrics, SQLite fallback | `internal/cp/metrics_vm.go`, `internal/cp/metrics.go` |
| Database: PostgreSQL 16 | `internal/cp/store.go`, `internal/cp/db.go` |
| Dashboard API and the embedded dashboard | `internal/cp/web.go`, built from `web/` into `internal/cp/ui` |
| Agent: enroll, host report, owner guard, sync, reconcile, Podman (`--env-file`), tunnels (Piko's Go library), local API | `internal/agent/` |
| Desktop app for Windows laptops (WebView2) | `cmd/meshly-desktop` |
| CLI for Linux servers (`ccloud join` installs the agent as a systemd service) | `cmd/ccloud` |
| Admin-token CLI | `cmd/fyp` |

## Reliability modes

| Mode | Copies | When a machine is lost |
|---|---|---|
| spot | 1 | a new copy starts elsewhere (image pull + start) |
| standby | 1 primary + 1 warm standby on another provider's machine | the standby is promoted: its tunnel opens (measured ~17 s for an abrupt drop: 15 s to be sure the machine is gone, then about 1 s) |
| active | 2–5, all serving | Piko spreads requests over the others; a replacement starts |

Every failover is recorded (from, to, how, seconds back to serving) and shown in the dashboard.

## Run it locally (WSL Ubuntu as root, Podman installed)

Test databases:

```bash
podman run -d --name cc-pg -p 127.0.0.1:5433:5432 -e POSTGRES_USER=cc -e POSTGRES_PASSWORD=cc docker.io/library/postgres:16-alpine
podman run -d --name cc-vm -p 127.0.0.1:8428:8428 docker.io/victoriametrics/victoria-metrics:v1.106.1 -retentionPeriod=30d
```

The local stack (Piko, and the control plane on :9080 with an empty database: the first account to sign up becomes the admin). Machines join as real ones do: promise one in the dashboard (Provide → Add a machine → A Linux server), then start a local agent with the key from its join command:

```bash
bash scripts/dev-up.sh                         # then open http://localhost:9080
bash scripts/dev-up.sh agent lab-1 KEY         # optionally: CPU (millicores) and memory (MB) after the key
bash scripts/dev-up.sh down                    # stop; `reset` also deletes the data
```

Tests (`go test ./...`) use the same Postgres and VictoriaMetrics, and skip those tests when they are not running. The dashboard: `cd web && npm install && npm run build` (or `npm run dev` against a running control plane).

## Deploy

- `scripts/package-provider.sh SERVER_URL TUNNEL_URL` builds `dist/Meshly.zip` (desktop app + agent for WSL) and `dist/download/{ccloud,agent}-linux-amd64`; copy them to the control plane's `-download-dir`.
- The control plane reads `DATABASE_URL`, `VM_URL`, `PIKO_SECRET`, `PIKO_ADMIN`, `PUBLIC_URL`, `TUNNEL_URL`, `APP_URL` and `ADMIN_TOKEN` from its environment.
- nginx terminates TLS: the dashboard/API, Piko's upstream port for tunnels (WebSocket, 1 h timeout), and `*.apps` to Piko's proxy port.

## How the owner of a shared laptop is protected

1. **CPU:** shared containers get the lowest CPU weight (`--cpu-shares 2`).
2. **Memory, slow path:** the agent reports only what is free beyond a reserve (512 MB or 10% of RAM); the scheduler uses the smaller of that and the owner's offer.
3. **Memory, fast path:** below the reserve, the owner guard evicts the newest shared copy at once; it moves elsewhere.
4. **Last resort:** `--oom-score-adj 1000`, so the kernel kills shared containers first.
5. **Hard caps:** every container has CPU, memory and PID limits; the offer itself is capped at what the machine has.

## On purpose, for now

- Which cloud a request sees is one helper (`scopeOf` in `orgs.go`): the platform admin picks with `?org=`, everyone else is pinned to their own. The final split into two projects changes that one place.
- An organization's server key and invite code are kept in plain text, so its admin can see them again; replacing one is a click.
- Podman runs as root (WSL has no systemd); rootless Podman and microVMs (Kata) are later.
- Secrets in environment variables are visible to the machine's owner (root on their machine); trust-based placement and a credential proxy are designed, not built.
