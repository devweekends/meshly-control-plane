# Meshly & Atrium MVP

One code base, two products:

- **Meshly** (`-mode meshly`): community laptops. No units. A job asks for CPU and RAM, and goes to a laptop whose *live* spare capacity fits. The laptop's owner always comes first.
- **Atrium** (`-mode atrium`): organization servers. An admin cuts each server into **units** and gives them to owners. A deploy runs inside its owner's free units and takes the unit's size.

Words: a **workload** is what someone asked for (a service or a job); an **instance** is one running copy or attempt of it on one machine; a **unit** exists only in Atrium.

## What is where (matches the design doc)

| Design part | Code |
|---|---|
| Control plane: Agent API, User API | `internal/cp/api.go` |
| Machine registry, heartbeat log | `internal/cp/registry.go` |
| Capacity tracker (Meshly: live spare capacity; Atrium: units) | `internal/cp/capacity.go` |
| Unit manager (Atrium only) | `internal/cp/units.go` |
| Desired-state store, notifier for held syncs | `internal/cp/desired.go` |
| Assigner (the MVP scheduler) | `internal/cp/assigner.go` |
| Liveness monitor | `internal/cp/liveness.go` |
| Route table, Piko tokens | `internal/cp/routes.go`, `internal/jwt` |
| Database (SQLite for the MVP) | `internal/cp/store.go` |
| Agent: enroller, identity file | `internal/agent/enroller.go` |
| Host reporter | `internal/agent/hostreport.go` |
| Owner guard (Meshly only) | `internal/agent/ownerguard.go` |
| Sync client (long-poll) | `internal/agent/syncclient.go` |
| Local state cache | `internal/agent/state.go` |
| Reconciler | `internal/agent/reconciler.go` |
| Runtime driver (Podman) | `internal/agent/runtime.go` |
| Tunnel client (Piko) | `internal/agent/tunnel.go` |
| Local API for the desktop app | `internal/agent/localapi.go` |
| Shared JSON contract | `internal/proto/proto.go` |
| CLI | `cmd/fyp` |
| Meshly desktop app (Windows, WebView2) | `cmd/meshly-desktop` |

## Run it (Windows + WSL Ubuntu)

Everything except the desktop app runs inside WSL as root. Set up once (already done on this PC):

```bash
apt-get install -y golang-go podman crun
CGO_ENABLED=0 go install github.com/andydunstall/piko@v0.10.1 && install /root/go/bin/piko /usr/local/bin/
```

Build and start (from PowerShell, prefix each with `wsl -d Ubuntu -u root --`):

```bash
bash scripts/build.sh                 # control plane, agent, CLI -> /opt/fyp/bin
bash scripts/up.sh meshly 2           # Piko + control plane + 2 laptops (or: atrium 2 -> 2 servers)
bash scripts/down.sh                  # stop everything
```

Try it:

```bash
fyp machines
fyp deploy hello -image docker.io/traefik/whoami -port 80 -cpu 250 -mem 64 -replicas 2
curl -H 'x-piko-endpoint: hello' http://localhost:8000/      # or open http://hello.localhost:8000/
fyp run sq -image docker.io/library/python:3.12-alpine -- python -c "print(sum(i*i for i in range(10**6)))"
fyp result sq
```

Scripted demos:

| Script | Shows |
|---|---|
| `scripts/demo-crash.sh` | A laptop dies mid-job; the job is lost, re-run on the other laptop, and finishes |
| `scripts/demo-owner.sh` | The owner suddenly uses most of the memory; the owner guard evicts shared work and it comes back later |
| `scripts/demo-atrium.sh` | Units, deploy into an owner's units, revoke a unit, give it to someone else (run after `up.sh atrium 2`) |
| `scripts/crash.sh NAME` / `revive.sh NAME` | Kill a machine with no goodbye / bring it back |

Desktop app: `bash scripts/build-desktop.sh` builds `dist/Meshly.exe`. Run it on Windows while `up.sh meshly` is running. It talks to the coordinator at `localhost:8080` and to laptop-1's agent at `127.0.0.1:7070` (WSL forwards both).

The demo scripts use short timings (hold 8 s, offline 20 s, lost 40 s). The binaries' defaults are 25 s, 60 s and 5 min.

## How the owner of a Meshly laptop is protected

1. **CPU:** shared containers get the lowest CPU weight (`--cpu-shares 2`). The owner's programs win the CPU whenever they want it, so nothing has to be stopped.
2. **Memory, slow path:** the host reporter keeps a reserve (512 MB or 10% of RAM). It reports only what is free beyond the reserve, and the assigner uses the smaller of that and the owner's offer. As the owner's usage grows, new work stops arriving.
3. **Memory, fast path:** if available memory drops below the reserve, the owner guard evicts the newest shared instance straight away. The control plane re-queues it elsewhere.
4. **Last resort:** shared containers have `--oom-score-adj 1000`, so if memory runs out before the guard acts, the kernel kills them before anything of the owner's.
5. **Hard caps:** every container has a CPU and memory limit (cgroups v2), so it can never take more than it was given.

## MVP shortcuts (on purpose, to replace later)

- **SQLite instead of PostgreSQL.** One connection serialises writes, so placements still can't overbook.
- **Podman runs as root.** This WSL has no systemd, which rootless Podman needs for CPU and memory limits. Enable systemd in WSL, then switch to rootless.
- **Tunnels run as `piko agent http` subprocesses** instead of Piko's Go library.
- **Tokens:** Piko tokens use HS256 (a shared secret), not ES256. The CLI and desktop app use one admin token.
- **Jobs run a command in an image.** Uploading a code folder, terminal access to a job's container, and Windows agents (WSL2 packaging) come next.
