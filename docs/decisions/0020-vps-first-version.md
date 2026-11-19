# 0020. The first VPS: a system container that stays on its machine, reached over the agent's own tunnel

Status: Accepted · 2026-11-15 · Builds on [0017](0017-vps.md) · Point 4 (the disk stays with its machine) is replaced by [0021](0021-vps-copies.md) when copies are on

## Problem

People want a Linux box with root, a disk that lasts and a way in, on the pool's machines. [0017](0017-vps.md) proposed two tiers (a container shell, and a microVM on machines with KVM). Three things had to be settled before code: what runs the box, how people reach it through home NAT, and what happens to its disk when its machine goes away. The research behind this is in `research_notes/VPS build research/` and the three reports in `reports/`.

## Options

**What runs it**

| Option | Good | Problem |
|---|---|---|
| Podman system container | Runs on every machine we have, with the limits we already set; nothing to install | Shares the host's kernel: weaker than a VM |
| Cloud Hypervisor microVM | Real isolation; boots the stock Ubuntu cloud image with a cloud-init seed; snapshots | Needs KVM and a 6.8+ host kernel; a second runtime; not tried on our machines yet |
| Firecracker | Fastest boot | Its Go SDK was archived on 2026-11-10; needs our own kernel and root filesystem |
| Kata, gVisor, Incus | | A second daemon (against [0004](0004-podman-for-containers.md)), or systemd not proven under it |

**How people reach it**

| Option | Good | Problem |
|---|---|---|
| A Piko endpoint per VPS, dialled with Piko's TCP path (`/_piko/v1/tcp/…`) | Exists in v0.10.1 | Piko closes an upstream's whole connection when its token expires, and our renewal ends with `Shutdown` ([0010](0010-tunnel-renewal.md)): every SSH session would be cut about every 6 minutes. Long tokens would give up revocation |
| A WireGuard overlay (tsnet, Headscale) | Sessions survive reconnects | Much more work; a browser can't join it |
| A public TCP port or `ssh -J` gateway | Plain `ssh` | Cloudflare Free proxies only 443 and a few HTTPS ports; a grey-cloud name would expose the server's IP |
| **The agent's own reverse tunnel:** one outgoing WebSocket to the control plane, carrying yamux streams | No token expiry; works through nginx and Cloudflare on 443; the browser terminal and `ssh` share it | One more connection per machine; an agent reconnect ends open sessions |

**Its disk when the machine goes away**

| Option | Problem |
|---|---|
| Move it like an app (a new copy elsewhere) | A new copy is an empty disk: the person's files would be gone |
| Keep it on its machine and wait | A machine that never comes back takes the disk with it |
| A copy on the control plane's side every 30–60 s (reflink clone + changed blocks, `reports/VPS disk architecture review.md`) | Needs XFS or btrfs under the disk, object storage and fencing: the next step, not this one |

## Decision

1. **A VPS is its own resource** (`vps` table, `internal/cp/vps.go`), not a workload: the scheduler, the reconciler and liveness never treat it as a copy that can be replaced. It is placed once, on one machine (community or the organization's), and stays there.
2. **It runs as a Podman system container** (`fyp-vps-<id>`, labelled `fyp.vps`, not `fyp.machine`, so the app reconciler never sees it) with the same CPU, memory, process and priority limits as apps, from Ubuntu 24.04 or Debian 12. Its files live in the container and survive stop, start, reboot and agent restarts. The agent removes it **only** when the control plane lists it under `vps_remove`: never because it is missing from the desired state, never on an unknown state. A VPS missing from the desired state is stopped, not removed.
3. **The way in is the agent's tunnel** (`/agent/v1/tunnel`, a WebSocket with yamux, the machine's own token). The control plane opens a stream per session. Two kinds:
   - `pty`: the dashboard's terminal (xterm.js), relayed by `/api/v1/vps/{name}/terminal`.
   - `ssh`: a real SSH server in the agent (`golang.org/x/crypto/ssh`), checking the owner's SSH keys, that runs `podman exec` inside the container. `ccloud ssh NAME` reaches it with a `ProxyCommand` over `/api/v1/vps/{name}/ssh`. Images need no sshd.
4. **Its disk stays with its machine for now.** While the machine is offline the VPS shows *host offline* and waits; nothing moves and nothing is deleted. A machine that leaves the platform for good loses its VPSs, and the page says so. The 30–60 s copies, fencing and restart elsewhere are the next step.
5. **Billing** uses the leases and meter apps use: a running VPS is billed per minute like a primary copy; a stopped one is free.
6. **The microVM tier** comes next, on machines whose host report says KVM works (`host.kvm`).

## Why

It ships a real, safe-to-try VPS on every machine in the pool today, with code we can test end to end, and doesn't lock anything in: the runtime is behind the agent's VPS manager, and the tunnel will carry the microVM tier's SSH just the same. Keeping the disk in place is the honest choice until the copies exist: moving a VPS would hand its owner an empty disk.

## What it costs

- A container is not a VM. Root inside it is root in a user namespace when the host allows `--userns=auto`, otherwise real root confined by Podman's defaults. Organizations' servers are fine; on community laptops this is the same trust as apps.
- No disk quota: the container's writable layer can grow until the host's disk is full (the same open item as apps' writable layers, [roadmap Phase 0](../roadmap.md#phase-0-safe-for-strangers)).
- No outbound limits yet beyond what apps have: port 25 is not blocked and traffic leaves from the provider's IP.
- An agent reconnect, or a control plane restart, ends open terminal and SSH sessions; people reconnect (tmux helps).
- nginx must pass WebSocket upgrades for `/agent/v1/tunnel` and `/api/v1/vps/` ([operations](../operations.md)).
