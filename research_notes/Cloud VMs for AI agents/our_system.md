# Our system (Meshly / "Community Cloud"): what an AI-agent VM feature can reuse, what is missing, and the problems specific to us

How sources are cited: every source is a file in this repository (links are relative to this notes file, so `../../` is the repository root) or a git commit (`git:<hash>`, read with `git show <hash>`). Line numbers are from the working tree on branch `feat/vps-console` (HEAD `b979c27`), read on 2026-12-22. Nothing was run; this is code and document reading only.

Warning about one document: `docs/PRODUCT-DEEP-DIVE.md` says it was written from commit `6fcbd84` (2026-10-29), before VPS (2026-11-15) and labs (2026-12-02). Where it disagrees with the code or `docs/roadmap.md`, the code wins. Example: it still says "Root Podman, no microVM" and "No rate limiting" ([docs/PRODUCT-DEEP-DIVE.md L5, L2275-2281](../../docs/PRODUCT-DEEP-DIVE.md)), but labs run Firecracker and sign-in limits were built 2026-12-13 ([docs/roadmap.md L51](../../docs/roadmap.md)).

## 1. Labs today: what it does, how tested it is, and how close it is to an E2B-style "sandbox for AI agents" API

### Takeaway
Labs is a working Firecracker microVM "session" service, built for one education customer (Edorax). It has create (from an image plus scripts, restored from a snapshot made after setup), exec of bash scripts, a browser terminal, stop/start/reset/delete, time and idle limits, a reaper, placement on opted-in KVM machines, per-minute billing and a draft TypeScript SDK. It covers about half of an E2B-style agent sandbox. The big missing pieces are internet access, file read/write, streaming or long exec, ports and preview URLs, pausing with memory kept, fork and snapshot of a live session, self-serve keys, metrics, and any recorded run on x86-64 hardware or WSL 2.

### Cited Findings

**What it is, who calls it, and how it is reached**
- The contract is a draft: "Community Cloud Labs API", version `0.1.0-draft`, "DRAFT for discussion". It says: "Not yet: baking images ahead (POST /images answers 501; a lab's first session makes its template)". Each lab machine "is a microVM on a machine with the labs role that reports KVM" — [contracts/labs-api.yaml L1-20](../../contracts/labs-api.yaml)
- Routes: `POST /labs/v1/sessions`, `GET`/`DELETE /labs/v1/sessions/{id}`, `POST .../exec`, `.../terminals`, `.../stop`, `.../start`, `.../reset`, `POST /labs/v1/images`, `GET /labs/v1/images/{id}`, `GET /labs/v1/terminal` (WebSocket) — [internal/cp/api.go L346-356](../../internal/cp/api.go)
- Service keys (`cck_…`, stored as SHA-256) are made only by the platform admin, with the static `ADMIN_TOKEN`, through `POST/GET/DELETE /v1/lab-keys`. A key carries an optional `org_id`, allowed browser `origins` and a `payer` (an account email) — [internal/cp/api.go L343-345, L386-394](../../internal/cp/api.go); [internal/cp/labs.go L85-186](../../internal/cp/labs.go); [internal/cp/store.go L446-455](../../internal/cp/store.go)
- The dashboard has no labs pages. The web client only knows a machine's role `"labs"` and a count of sessions on it — [web/src/api.ts L141-142](../../web/src/api.ts)
- Each session machine is reached through the control plane: control plane → the agent's own tunnel (WebSocket + yamux) → vsock port 10789 inside the microVM, where the guest agent answers — [internal/cp/labs.go L830-839](../../internal/cp/labs.go); [internal/agent/labs.go L2131-2153](../../internal/agent/labs.go); [internal/labguest/protocol.go L1-29](../../internal/labguest/protocol.go)

**Session lifecycle**
- Create needs an `Idempotency-Key` header (8-128 characters, kept 24 h). The body is at most 1 MiB with no unknown fields. If the learner already has a live session of the same lab, the call answers that one (200), not a new one (201). `exclusive` ends the learner's sessions of other labs first. There are at most 500 live sessions per organization (`labMaxLive`). Before inserting, it checks that some lab machine has room, else 503 `no_capacity` — [internal/cp/labs.go L44-55, L425-535](../../internal/cp/labs.go)
- Limits per session: 1-5 machines, exactly one `main`. Time limit 300-14400 s (default 3600). Idle limit 60-3600 s (default 1200). Memory 128-2048 MB per machine (up to 4096 with `vm: true`). CPUs 0.5-2 in halves. Images must be pinned (not `latest`). Scripts at most 64 KiB — [internal/cp/labs.go L249-340](../../internal/cp/labs.go); [contracts/labs-api.yaml L324-384](../../contracts/labs-api.yaml)
- States: `starting, ready, stopped, failed, expired, ended`. Progress steps: `queued, image, place, boot, setup, ready` — [contracts/labs-api.yaml L392-419](../../contracts/labs-api.yaml)
- Stop: each machine's shutdown script (10 s), then `sync`, then the microVM is killed. Disks are kept, memory is lost. Start boots again from those disks and runs boot scripts (a cold boot, not a resume). Reset raises `generation`, so the agent throws the machines away and makes fresh ones — [internal/agent/labs.go L909-944, L980-1035, L769-820](../../internal/agent/labs.go); [internal/cp/labs.go L618-668](../../internal/cp/labs.go)
- Reaper (runs after every placement round): past the time limit → `expired`. Ready but idle past `idle_seconds` → `stopped`. Stopped more than 24 h → `ended`. Machine not online and silent more than 2 minutes → `failed` ("its lab machine went offline"). A session nobody had room for fails after 2 minutes (`labPlaceWait`) — [internal/cp/labs.go L44-55, L1099-1192](../../internal/cp/labs.go)
- The SDK restarts a session that the idle limit stopped when the learner comes back ("its machines kept their disks, so the work is still there") — [git:d397637](git:d397637)

**Snapshot after setup, and restore**
- One-machine lab: the first session of a lab version makes a template. The image becomes a disk with the guest agent in it; the machine boots, runs the setup and boot scripts, is paused, and is snapshotted (memory + state). Every later session restores that snapshot on a reflink copy of the template's disk ("in a fraction of a second"; the VPS disk store does the copy) — [internal/agent/labs.go L3-12, L980-1035, L1484-1585](../../internal/agent/labs.go)
- The SDK README says a one-machine lab starts "in about half a second" from that snapshot — [sdk/labs-js/README.md L73](../../sdk/labs-js/README.md)
- A template's key includes the agent's tool hashes, the CPU type, image, packages, build script, `vm`, and (for snapshots) setup, boot, name, memory and vCPUs. So templates are made per lab machine and per lab version. Concurrent first sessions wait for one build — [internal/agent/labs.go L1276-1364](../../internal/agent/labs.go)
- Template store: 20 GB by default (`-labs-store-gb`), least recently used go first, never one used in the last 10 minutes. On a Mac, labs keep 10 GB of the owner's disk free and refuse new templates below that — [internal/agent/labs.go L177-179, L1366-1460](../../internal/agent/labs.go)
- Ready marks are written only after the disk, snapshot and memory files are synced, because "a VM crash on a test laptop left a VM disk template marked ready whose Docker no longer started" (2026-12-08) — [internal/agent/labs.go L1587-1629](../../internal/agent/labs.go)
- The Firecracker driver has `Boot`, `Restore`, `Pause`, `Resume` and `Snapshot` — [internal/microvm/microvm.go L76-150, L262-290](../../internal/microvm/microvm.go). The lab manager calls `Pause` and `Snapshot` only while making a template — [internal/agent/labs.go L1566-1576](../../internal/agent/labs.go). Nothing pauses or snapshots a running session.

**Exec and terminal**
- Exec: 1-64 runs per call, each a bash script, at most 60 s each (default 12), as a named user (root by default), one after another. The whole call answers within 25 s (`labExecBudget`, "under Heroku's 30 s"). After the first run, a run starts only if its whole time limit still fits; the rest come back `not_run` and must be sent again — [internal/cp/labs.go L684-790](../../internal/cp/labs.go)
- Output is standard output and error merged, only the last 4096 bytes. No standard input. The environment is fixed (PATH, HOME, USER, LOGNAME, LANG) and the folder is the user's home. Programs started in the background keep running — [internal/labguest/protocol.go L68-98](../../internal/labguest/protocol.go); [internal/labguest/server.go L66-147](../../internal/labguest/server.go)
- The guest protocol has exactly three operations: `ping`, `exec`, `pty` — [internal/labguest/protocol.go L61-66](../../internal/labguest/protocol.go)
- Terminal: `POST .../terminals` gives a `wss://` address with a ticket valid once, for 60 s. The browser's `Origin` must be one the key lists. Frames: 0 data, 1 resize, 3 exit. Pings every 25 s. Typing counts as activity — [internal/cp/labs.go L792-828, L847-972](../../internal/cp/labs.go); [contracts/labs-api.yaml L281-304](../../contracts/labs-api.yaml)
- On the live server, every lab terminal got a 400 until nginx passed WebSocket upgrades for `/labs/v1/terminal` (fixed 2026-12-15) — [docs/operations.md L251-269](../../docs/operations.md)

**Networks and internet**
- One-machine session: no network card at all (no TAP device is given) — [internal/agent/labs.go L980-1035](../../internal/agent/labs.go); [internal/microvm/microvm.go L53-57](../../internal/microvm/microvm.go)
- 2-5 machines: a bridge with one TAP device per machine, in a network namespace of the session's own when jailed. Addresses are 10.66.0.N, names come through `labs.hosts=`, and there is "no way out" — [internal/agent/labs.go L14-18, L432-503, L1074-1205](../../internal/agent/labs.go); [contracts/agent-protocol.md L604](../../contracts/agent-protocol.md)
- The API's `network` field is checked but never stored or sent to the agent. `pids`, `capabilities` and `sudo` are also checked but dropped: `proto.LabMachineSpec` has no such fields — [internal/cp/labs.go L267-269, L325-334](../../internal/cp/labs.go); [internal/proto/proto.go L811-832](../../internal/proto/proto.go)
- Only the image build has network: `podman run --network host … bash -c <packages + build script>` on the lab machine itself — [internal/agent/labs.go L1771-1802](../../internal/agent/labs.go); [contracts/labs-api.yaml L373](../../contracts/labs-api.yaml)
- `vm: true` machines boot systemd and run Docker's engine. Six container images are preloaded "since labs have no network" — [internal/agent/labs.go L20-27, L145-175](../../internal/agent/labs.go); [sdk/labs-js/README.md L75](../../sdk/labs-js/README.md)

**Placement**
- `labMachineWithRoom`: role `labs`, `labs` true, online and synced, the organization's own servers or community machines (never another organization's), a CPU type in the session's list. Room means the machine's offered memory (`m.mem_mb`) minus the memory of its starting or ready sessions. Order: organization servers first, then non-Macs, then most room — [internal/cp/labs.go L1079-1097](../../internal/cp/labs.go)
- All of a session's machines run on one lab machine — [internal/cp/labs.go L1033-1037](../../internal/cp/labs.go)
- Which CPU types an image has is read from its registry at create time (kept an hour; a failed read is retried after 10 minutes and the image may then go to either type) — [internal/cp/labs.go L974-1077](../../internal/cp/labs.go); [git:79d94e8](git:79d94e8)
- Labs is the owner's opt-in (desktop app's "Edorax labs" card, `meshly labs on`, `POST /local/labs`). A machine that shares gets role `labs`, runs labs and nothing else, and its apps move away. When the owner stops sharing, its sessions fail — [internal/cp/labs.go L1194-1237](../../internal/cp/labs.go); [contracts/agent-protocol.md L567-580](../../contracts/agent-protocol.md)

**Metering and pricing**
- A ready, switched-on session holds a lease with role `lab`. Units are memory only: one per 256 MB. The meter charges 1 credit (1000 millicredits) per unit per minute. The machine's owner earns. The key's payer pays, or nobody if the key has no payer. On an organization's own server nobody pays. Minutes spent making a template are free — [internal/cp/labs.go L1244-1295](../../internal/cp/labs.go); [internal/cp/leases.go L13-40](../../internal/cp/leases.go); [contracts/agent-protocol.md L582-587](../../contracts/agent-protocol.md)
- The meter runs every minute and bills services "to the millisecond" — [internal/cp/api.go L208-209](../../internal/cp/api.go); [internal/cp/leases.go L20-22](../../internal/cp/leases.go)

**SDK**
- `@community-cloud/labs`, TypeScript, "Status: draft". Tests run "against a fake of the contract". Server part: `LabsClient`, `HostedLabs`, `verifyLab`. Browser part: `HostedLabRuntime`, `connectTerminal`. Much of it is Edorax-specific (`toSessionRequest`, `checkLab` with Edorax's `SHELL_MACHINE_LIMITS`) — [sdk/labs-js/README.md L1-16, L69-92](../../sdk/labs-js/README.md); [sdk/labs-js/src/client.ts L71-211](../../sdk/labs-js/src/client.ts)
- No Python SDK was found in `sdk/` (only `labs-js`).

**Test status (the question was: tested only on arm64 in Lima on a Mac?)**
- Confirmed. The first labs commit says: "Tested on arm64 in a Lima VM on a Mac, with Edorax running locally. Not yet run on x86-64 hardware or in WSL 2." — [git:759b27c](git:759b27c)
- Later lab commits (2026-12-13 to 2026-12-15) are about Macs. On an M4 Mac the VM disk builds, but "the machines booted from it are still too slow there to be ready in reasonable time, so heavy labs belong on native Linux hosts" — [git:d7bbb23](git:d7bbb23). On an M5: "one `docker run` inside a lab machine took about 8.5 s, a Docker lab's first template took more than 15 minutes to make, and k3s never became ready" — [README.md L256](../../README.md)
- The first lab ran on the live server on 2026-12-15, but the document does not say which lab machine or CPU ran it — [docs/operations.md L269](../../docs/operations.md)
- CI builds both lab kernels but never boots a microVM. Unit tests use fakes, and root-only tests skip — [.github/workflows/ci.yml L124-194](../../.github/workflows/ci.yml); [internal/agent/labs_test.go L236, L563, L581](../../internal/agent/labs_test.go)
- No commit, document or test found reports a lab running on x86-64 hardware or in WSL 2.

**E2B-style capability check (exists / partial / missing)**

| Capability | Status | Evidence |
|---|---|---|
| Create from a template | Partial | Each create sends the full spec (image, packages, build, setup). A hidden per-machine snapshot template makes later starts fast. There is no named template resource, and `POST /images` answers 501 — [internal/cp/labs.go L841-845](../../internal/cp/labs.go) |
| Run commands / code | Partial | Bash scripts only, 25 s per call, 60 s per run, last 4 KiB of merged output, no streaming, no stdin, no env or folder per call, no code-interpreter kernel — [internal/cp/labs.go L684-790](../../internal/cp/labs.go); [internal/labguest/server.go L66-147](../../internal/labguest/server.go) |
| Read / write files | Missing | No file operation in the guest protocol (`ping`, `exec`, `pty` only). The only way is through scripts: 64 KiB in, 4 KiB out — [internal/labguest/protocol.go L61-74](../../internal/labguest/protocol.go) |
| PTY / terminal | Exists | Single-use ticket, origin check, resize, exit code — [internal/cp/labs.go L792-972](../../internal/cp/labs.go) |
| Ports / preview URLs | Missing | Sessions have no network; there is no link mechanism for labs (VPSs have one, see question 2) |
| Pause / resume | Partial | Stop/start keeps disks and loses memory (cold boot). Idle auto-stop. The driver can pause and snapshot, but this is not exposed — [internal/microvm/microvm.go L262-290](../../internal/microvm/microvm.go) |
| Snapshots / fork | Partial | Copy-on-write "fork from the template" exists inside the agent. No API to snapshot or fork a live session |
| Timeouts | Exists | 5 min to 4 h total, 1-60 min idle, stopped sessions kept 24 h. No endpoint to extend — [internal/cp/labs.go L270-275, L1144-1172](../../internal/cp/labs.go) |
| Internet access | Missing | "No machine reaches the internet" — [contracts/labs-api.yaml L344](../../contracts/labs-api.yaml) |
| Custom templates | Partial | Any pinned OCI image with an amd64 or arm64 build, plus packages and a build script, built lazily on each lab machine at first use |
| Metrics | Missing | No usage or metrics endpoint for sessions (VPSs have `GET /api/v1/vps/{name}/metrics` — [internal/cp/web.go L177](../../internal/cp/web.go)) |
| Multi-machine private network | Exists | Up to 5 machines, private names and addresses |
| Isolation | Exists | Firecracker microVM, run by the jailer inside a locked-down Podman container (question 4) |
| Self-serve keys, SDKs | Missing / partial | Admin-only keys; TypeScript SDK only |
| Rate limits | Partial | The contract promises 429 for "too many calls or live sessions" — [contracts/labs-api.yaml L515-519](../../contracts/labs-api.yaml). The code enforces only the 500 live-session cap; no per-key request rate limit was found in [internal/cp/labs.go](../../internal/cp/labs.go) |

**Small inconsistencies in the code and docs**
- The header of `internal/cp/labs.go` still says "Not yet: sessions with more than one machine (a private network each)" — [internal/cp/labs.go L16-17](../../internal/cp/labs.go). But the agent runs up to five machines on a private network — [internal/agent/labs.go L14-18, L1074-1205](../../internal/agent/labs.go). The comment is out of date.
- `docs/roadmap.md` does not mention labs at all (no match for "lab"). No decision record covers labs; only 0017 and 0020 mention Firecracker or microVMs — [docs/decisions/](../../docs/decisions/)

### Inferences
- Labs is the strongest starting point for an AI-agent sandbox. The hard low-level parts already exist: a Firecracker driver without the archived Go SDK, the jailer setup, a vsock guest agent, snapshot templates with reflink disks, the relay through the agent's tunnel, and a billing lease. What is missing is mostly API surface (files, streaming exec, ports, pause, fork, keys) and networking (internet access).
- The "no network" rule keeps volunteers safe, but AI agents need the internet (package installs, web pages, LLM APIs). Opening the network on volunteer machines brings back the home-IP abuse problem (question 4).
- The 25-second synchronous exec with a 4 KiB output tail suits graders. It does not suit agents that run long builds or read full logs.
- Restoring many sessions from one template's memory file should let them share memory pages, which helps density. This is not measured anywhere in the repository.

### Gaps
- No measured create-to-ready time, exec round trip or sessions-per-host number on x86-64 or WSL 2 exists in the repository.
- Whether any lab has run on x86 hardware is unknown. The live server's first lab run (2026-12-15) does not name its lab machine.
- Whether `labspike` (a measurement tool, [cmd/labspike/main.go L1-12](../../cmd/labspike/main.go)) results were ever written down: none were found.

## 2. VPS: which parts matter for long-lived "always-on agent" VMs, and what VPS isolation is today

### Takeaway
The VPS feature is the platform's long-lived box, and most of what an always-on agent needs is already built around it: a lasting disk with copies or a write log, moves to another machine, systemd boot, setup scripts, snapshots (roll back), resize, per-port links, SSH and a browser terminal, and WireGuard gateways (private network, fixed outgoing address, public IPs, a firewall at the gateway). But a VPS is a Podman system container that shares the host's kernel, uses a user namespace only where the host allows it, and runs only on x86 machines that are not lab machines. The VPS microVM tier (planned as Cloud Hypervisor, not Firecracker) is not built.

### Cited Findings

**What runs a VPS (isolation)**
- "A Podman system container (`fyp-vps-<id>`) with the same CPU, memory and priority limits as apps, a network of its own, and its own user namespace where the host allows it… A microVM tier for machines with KVM comes next" — [README.md L176](../../README.md)
- Container flags: `--cpus`, `--memory` equal to `--memory-swap`, `--pids-limit 4096`, `--cpu-shares 2`, `--oom-score-adj 1000`, no `no-new-privileges` ("sudo and people's crontabs need setuid programs"), `--systemd=always` in systemd mode, `--userns=auto:size=65536` with an idmapped root — [internal/agent/vps.go L756-812](../../internal/agent/vps.go)
- If the runtime refuses user namespaces, the agent makes the VPS again without one and remembers that for the machine (`noUserns`) — [internal/agent/vps.go L819-832](../../internal/agent/vps.go); incident [docs/incidents/2026-12-11-vps-userns-mtab-eoverflow.md](../../docs/incidents/2026-12-11-vps-userns-mtab-eoverflow.md)
- Decision 0020 on the cost: "A container is not a VM. Root inside it is root in a user namespace when the host allows `--userns=auto`, otherwise real root confined by Podman's defaults" — [docs/decisions/0020-vps-first-version.md L52-54](../../docs/decisions/0020-vps-first-version.md)
- Docker inside a VPS fails with today's settings. It worked in a test only after five extra capabilities, and during that test a 16 GB Windows laptop ran out of memory and WSL froze. Verdict: "Everyone else waits for the microVM tier" — [reports/Making Meshly VPS work like EC2.md L195](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md)

**The microVM tier for VPSs: chosen runtime and status**
- Decision 0017 proposed two tiers: a "Shell" container tier and a "Full" microVM tier "on machines that pass a KVM check: organizations' servers and machines the platform owns" — [docs/decisions/0017-vps.md L9-27](../../docs/decisions/0017-vps.md)
- Decision 0020 compared runtimes. Cloud Hypervisor: "Needs KVM and a 6.8+ host kernel… not tried on our machines yet". Firecracker: "Its Go SDK was archived on 2026-11-10; needs our own kernel and root filesystem". It decided "The microVM tier comes next, on machines whose host report says KVM works" — [docs/decisions/0020-vps-first-version.md L11-20, L46](../../docs/decisions/0020-vps-first-version.md)
- The roadmap still lists, as VPS step 5: "The microVM tier (Cloud Hypervisor, the Ubuntu cloud image, cloud-init) on machines that report `kvm`; its write log behind vhost-user-blk" — [docs/roadmap.md L210](../../docs/roadmap.md)
- Labs later built their own Firecracker driver, calling Firecracker's HTTP API on its Unix socket directly ("Firecracker's Go SDK was archived on 2026-11-10, and the few calls needed are plain JSON"; `go.mod` has no Firecracker module), and their own guest kernels built from Firecracker's v1.18.0 configs — [internal/microvm/api.go L14-28](../../internal/microvm/api.go); [internal/microvm/microvm.go L1-15](../../internal/microvm/microvm.go); [docs/operations.md L227](../../docs/operations.md). So the platform now has one microVM runtime (Firecracker, for labs), and a different one (Cloud Hypervisor) is planned for VPSs.

**Disk, copies, write log and moves**
- Disk: an ext4 image of 10, 20 or 40 GB in an XFS store that clones files instantly (a `vps-store.xfs` file when the folder isn't on XFS) — [README.md L172](../../README.md)
- Copies (only when the control plane has `VPS_COPIES`, an S3 bucket or folder, and `SECRETS_KEY`): every minute the changed blocks go out, sealed with the VPS's own key. If its machine is offline more than 5 minutes (or on **Move now**), the VPS restarts elsewhere from its newest copy — [README.md L173](../../README.md); [docs/operations.md L271-280](../../docs/operations.md)
- Write log (where the machine has NBD; WSL2 does): every write is logged and sent every 2 seconds, so a move loses only the last few seconds. Photos every 15 minutes are the fallback. A disk can be slowed when its upload can't keep up — [README.md L174](../../README.md)
- Without copies, a VPS stays where it is, and a machine that leaves for good takes its VPSs with it — [README.md L175](../../README.md)
- "A move is still a restart: open connections and what was only in memory are gone" — [README.md L177](../../README.md)
- An agent restart does not touch running VPSs — [README.md L174](../../README.md); [docs/operations.md L376](../../docs/operations.md)
- If the agent hears nothing from the control plane for 60 s (`vpsFence`), its VPSs are paused (frozen), "so a VPS the control plane may restart elsewhere never runs twice" — [internal/agent/vps.go L52-66](../../internal/agent/vps.go)
- The roadmap's first VPS "next" step is "Turn copies on for the live server: an S3 bucket, xfsprogs on providers…" — [docs/roadmap.md L206](../../docs/roadmap.md). Whether copies are on in production now was not confirmed.

**Inside the box**
- systemd boots first where the machine has cgroup v2, so enabled services come back after a reboot or a move. A startup command is kept running — [README.md L177](../../README.md); [docs/decisions/0035-vps-boots-like-a-server.md](../../docs/decisions/0035-vps-boots-like-a-server.md)
- Setup script (runs once), rescue mode, and a read-only `/run/meshly/metadata.json` — [README.md L178](../../README.md)
- Resize CPU and memory live (`podman update`); grow disks online — [README.md L179](../../README.md)
- Snapshots (where copies are on): take one now, roll the same VPS back, optional daily snapshots (7 kept) — [README.md L180](../../README.md). "Restore a snapshot into a new VPS" was considered and not chosen, so there is no fork — [docs/decisions/0039-vps-snapshots.md L9-20](../../docs/decisions/0039-vps-snapshots.md)
- Images: only `ubuntu-24.04` and `debian-12` — [internal/cp/vps.go L61-64](../../internal/cp/vps.go)

**Ways in, and the network**
- Terminal and SSH go over the agent's own tunnel (one WebSocket per agent with yamux), not Piko, because Piko's renewals "would cut every SSH session". The SSH server is the agent; `ssh -L` works, `-R` is refused — [README.md L184-185](../../README.md); [internal/cp/tunnel.go L23-35](../../internal/cp/tunnel.go)
- Links per port (`https://5173-box.meshlycloud.com/`) survive moves. "The control plane takes the visit and carries it down the tunnel". "Websites and WebSockets only" — [README.md L186](../../README.md)
- Gateways (decision 0044): a WireGuard tunnel from each VPS to a Meshly-rented gateway gives a private network (100.64.x.y, kept for life), one fixed outgoing address, and a public address (one per VPS, two per person). Tunnels fail closed. `VPS_EGRESS` can force VPSs through a gateway — [README.md L187-194](../../README.md)
- Firewall rules live on the gateway and cover the public address only. Also delete protection and moving an address between VPSs — [docs/decisions/0045-vps-console-and-firewall.md L25-44](../../docs/decisions/0045-vps-console-and-firewall.md)
- The first real gateway was an AWS t3.micro. It could hold one extra private IP (so one VPS address), and a region starts with 5 Elastic IPs — [docs/incidents/2026-12-15-first-gateway-on-ubuntu-aws.md L7, L22](../../docs/incidents/2026-12-15-first-gateway-on-ubuntu-aws.md)

**Where VPSs can be placed, and billing**
- Candidate machines: `m.status = 'online' AND m.role = ''` (not builders, not lab machines), same organization, enough free CPU and memory, and x86 only ("A VPS's disk is an x86 system: an ARM machine (a Mac's VM) can't boot it") — [internal/cp/vps.go L200-235](../../internal/cp/vps.go)
- VPSs are not evicted by the owner guard. Their containers carry `fyp.vps` labels "so the app reconciler, the owner guard and leave()… never see them". On pause they are stopped — [internal/agent/vps.go L31-55](../../internal/agent/vps.go)
- Billing: "per minute while it runs, like a primary copy; nothing while it is stopped" — [README.md L195](../../README.md)
- The VPS API needs a signed-in user (`s.signedIn`, a session cookie or a CLI session token). There is no API key for programs — [internal/cp/web.go L161-196](../../internal/cp/web.go); [internal/cp/accounts.go L510-519](../../internal/cp/accounts.go). The CLI has `ssh` but no `vps create` — [cmd/meshly/main.go L175-202](../../cmd/meshly/main.go)

### Inferences
- For an always-on agent VM, these VPS parts carry over directly: the disk store with copies or write log (state survives a laptop dying), planned moves, systemd boot, setup script plus metadata (agent bootstrap), the tunnel for terminal and SSH, per-port links (agent web UIs and previews), and gateways (a fixed egress IP, so volunteers' home IPs stay hidden).
- The weak point is isolation. A container VPS on a stranger's laptop is not a safe home for untrusted, AI-written code that runs all day, and Docker inside does not work. The answer is a microVM tier. Labs already has a working Firecracker stack, while the roadmap still plans Cloud Hypervisor for VPSs. The team must pick one.
- Firecracker restores snapshots only on identical hardware and software ([research_notes/Making Meshly VPS work like EC2/live_migration_state.md L270-274](../../research_notes/Making%20Meshly%20VPS%20work%20like%20EC2/live_migration_state.md)), so a long-lived VM moving between unlike laptops would always be a cold restart from its disk. This fits the VPS "a move is a restart" model.

### Gaps
- Whether VPS copies and links are turned on in production now could not be confirmed from the repository.
- No measurement of a container VPS under sustained heavy CPU or memory (an agent's typical load) on a laptop was found, apart from the Docker test that froze WSL.

## 3. KVM and hosts: how KVM is detected, where microVMs can run, and what is known about WSL 2 nested virtualization

### Takeaway
The agent checks KVM by opening `/dev/kvm` once at start, in `internal/agent/hostreport.go` (not in `internal/detect`, which detects apps in repositories). The control plane does not store that flag. It only stores whether the machine can run labs (KVM, the lab tools, the jailer and Podman), its reason if not, and its CPU type. Today microVMs can run on Linux servers with KVM, on Macs with M3 or later through nested virtualization (slow), and in theory on Windows 11 laptops in WSL 2 (untested for labs). VPSs do not use KVM at all.

### Cited Findings
- `kvmWorks` opens `/dev/kvm` read-write once per agent start, "since some Windows builds have stopped offering nested virtualization to WSL". The host report carries it as `kvm` — [internal/agent/hostreport.go L30-40, L82](../../internal/agent/hostreport.go); [internal/proto/proto.go L160-161](../../internal/proto/proto.go)
- The lab manager says a machine can run labs only if KVM opens, `firecracker`, `vmlinux` and `labguest` exist, and (when jailed, the default) the `jailer` and Podman exist — [internal/agent/labs.go L249-307](../../internal/agent/labs.go)
- The host report then says `labs` true, or false with `labs_error`, plus `arch`. The control plane stores `labs`, `labs_error` and `arch` on the machine row — [internal/proto/proto.go L171-181](../../internal/proto/proto.go); [internal/cp/store.go L493-496](../../internal/cp/store.go). No control-plane code that stores or uses the `kvm` flag was found (repository-wide search for `kvm`).
- `internal/detect` is the app detection engine ("finds apps 3 levels deep, by framework") — [docs/roadmap.md L111](../../docs/roadmap.md). It has no KVM check.
- Why KVM fails, as the agent tells the owner. In WSL 2: "it needs Windows 11, a CPU with virtualization switched on, and nestedVirtualization not turned off in .wslconfig". On a Mac: "an Apple M3 chip or later, macOS 15 or later and Lima 1.0 or later" — [internal/agent/labs.go L309-320](../../internal/agent/labs.go)
- `meshly join` on a Linux server downloads the lab tools only when `/dev/kvm` opens. Otherwise "this server can't run Edorax's labs (it shares apps as before)" — [cmd/meshly/labs.go L26-40](../../cmd/meshly/labs.go). The Windows installer takes the tools from Meshly.zip; a Mac's VM downloads them — [contracts/agent-protocol.md L540-552](../../contracts/agent-protocol.md)
- The provider guide for Windows laptops: labs "needs virtualization inside WSL: Windows 11, virtualization switched on in the PC's firmware, and nestedVirtualization not turned off in your .wslconfig" — [packaging/README-PROVIDER.txt L30-36](../../packaging/README-PROVIDER.txt)
- Macs: the desktop app makes the Lima VM with `nestedVirtualization: true` on M3 or later with macOS 15 and Lima 1.0 or later. Other Macs share apps only — [git:da07ffa](git:da07ffa); [README.md L254](../../README.md); [docs/operations.md L356](../../docs/operations.md)
- Macs are slow two levels deep (numbers in question 1). The placement puts non-Macs first — [README.md L256](../../README.md); [internal/cp/labs.go L1086-1097](../../internal/cp/labs.go)
- What the team measured on WSL 2: the stock WSL2 kernel 6.18 has "KVM (Intel nested = Y)", and "AMD laptops are less certain" — [reports/VPS disk replication architecture.md L93-99](../../reports/VPS%20disk%20replication%20architecture.md). `/dev/kvm` was "verified locally" on one Windows 11 Pro laptop with an i5-1240P. Reports say it can be missing on some Windows 10 builds and on Snapdragon machines, and Firecracker's maintainers call nested virtualization "outside the scope" (both via search summary) — [research_notes/Making Meshly VPS work like EC2/live_migration_state.md L276-279](../../research_notes/Making%20Meshly%20VPS%20work%20like%20EC2/live_migration_state.md)
- Cloud servers: AWS t3/c7i expose no `/dev/kvm` (except newer nested-capable types, unverified), and Oracle Free AMD has none — [research_notes/VPS build research/vps_runtime.md L292-297](../../research_notes/VPS%20build%20research/vps_runtime.md)
- "No measured numbers for CH or Firecracker boot or IO under WSL2 nested virtualization" — [research_notes/VPS build research/vps_runtime.md L80](../../research_notes/VPS%20build%20research/vps_runtime.md)

### Inferences
- Machines that can run microVMs today, best first: (1) organization or community Linux servers on bare metal with KVM; (2) Windows 11 laptops on Intel in WSL 2 (likely works, never tested for labs); (3) Macs with M3 or later (works, too slow for heavy work); (4) cloud VMs mostly not.
- An AI-agent VM product would need a KVM-based tier and a clear capability flag per machine. The data is half there: `kvm` is reported but not stored, and `labs` mixes KVM with the owner's opt-in and installed tools.

### Gaps
- No test on an AMD laptop under WSL 2, and no Firecracker boot or restore time under WSL 2, is recorded.
- How many shared laptops in the pool report `kvm` today is unknown: the control plane does not store it.

## 4. Security model: owner root, home IPs, abuse, guardrails, and the gaps for untrusted AI code and customers' API keys

### Takeaway
The documents are honest that the machine's owner is root and can read or change any workload, labs included. Labs contain code well (Firecracker plus jailer, no network). VPSs get network guardrails (no LAN, no cloud metadata, no port 25) and optional gateways to hide home IPs. API keys can be kept off machines through a stand-in key proxy, but only for apps, not for labs or VPSs. For untrusted AI-written code that needs the internet and for holding customers' LLM keys, the gaps are: no egress bandwidth or connection limits, no abuse detection, the lab image build on the host network, no secrets feature for VMs, and the owner able to read everything inside.

### Cited Findings

**The owner is root**
- "On a machine we don't control, the owner has root. They can read an app's files and environment, change them, and read its traffic on that machine, and we can't reliably detect it… The only real fix is confidential computing (AMD SEV-SNP, Intel TDX), which volunteers' laptops don't have" — [docs/roadmap.md L220-224](../../docs/roadmap.md)
- Labs: "The owner is root on their machine and could read a session or change what its checks return, so labs whose results must be trusted (graded or certified) need machines the platform trusts; there is no way yet to ask for that (open question)" — [contracts/labs-api.yaml L41-44](../../contracts/labs-api.yaml)
- VPS: "on a community machine its owner can look inside a running VPS (the dashboard asks people to confirm they understand)" — [README.md L198](../../README.md)
- "Never… hiding a running VPS from a skilled volunteer. … No consumer CPU can hide a running VM from its owner" — [reports/Making Meshly VPS work like EC2.md L268-275](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md)
- Provider guide: "This is a student project (MVP), not a hardened sandbox: share with a community you trust" — [packaging/README-PROVIDER.txt L38-45](../../packaging/README-PROVIDER.txt)

**How labs contain code**
- Each lab machine's Firecracker runs under the jailer: a chroot with only its files, its own user (from uid 1,900,000,000), KVM and TAP devices only, Firecracker's seccomp filters. All of that sits in a Podman container with a read-only root, no network (or the session's namespace), Podman's seccomp, no capabilities, no new privileges, at most 64 processes, memory 2× the machine plus 256 MB, lowest CPU weight. "Its mandatory access control is off (apparmor=unconfined, label=disable): the jailer's mounts need it so" — [internal/microvm/jail.go L14-37](../../internal/microvm/jail.go); [contracts/agent-protocol.md L601](../../contracts/agent-protocol.md)
- Lab machines run at nice 19 with `oom_score_adj` 1000 — [contracts/agent-protocol.md L579-580](../../contracts/agent-protocol.md)
- The image build runs on the host's network: `podman run --network host --entrypoint bash <image> -c <packages + build script>` — [internal/agent/labs.go L1796](../../internal/agent/labs.go)

**Outgoing traffic, home IPs and abuse**
- Why it matters: abuse "lands on the volunteer"; email from home addresses is blocklisted; shared (CGNAT) addresses get rate-limited more — [reports/Making Meshly VPS work like EC2.md L137-149](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md)
- VPS guardrails (built): no access to the host (DNS only), the home network, cloud metadata, any private, link-local, CGNAT or multicast address, and no port 25. They live in an nftables table of the agent's own, ahead of Podman's rules — [internal/agent/vpsguard.go L15-39](../../internal/agent/vpsguard.go); [README.md L196](../../README.md)
- The research also proposed per-VPS limits "on new connections per second and on bandwidth (for example at most half of the host's measured upload)" and flow logs — [reports/Making Meshly VPS work like EC2.md L151-153](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md). No per-VPS bandwidth or connection-rate limit was found in the agent. The gateway only logs new outgoing connections at up to 200 per second — [internal/gateway/rules.go L150](../../internal/gateway/rules.go)
- Gateways hide home IPs, fail closed, and keep "an address history" that "answers abuse reports". Still to come: "sending one flagged VPS through it, and a second gateway per region" — [docs/roadmap.md L205, L211](../../docs/roadmap.md). Even through a gateway, "its DNS lookups go through the machine" — [README.md L198](../../README.md)
- Open items in Phase 0: no rate limits on keys and deploys, apps share one Podman network on a machine, nothing caps an app's writable layer, no database backups, nothing happens at a zero balance — [docs/roadmap.md L57-87](../../docs/roadmap.md)
- The older guide also lists "No image scanning or allowlist, no egress limits" as a gap ("crypto miners, spam, attacks from a provider's home IP") — [docs/PRODUCT-DEEP-DIVE.md L2000](../../docs/PRODUCT-DEEP-DIVE.md) (stale document, but no scanning or allowlist code was found either)

**Holding customers' API keys**
- Decision 0006: secrets are sealed on the control plane (AES-256-GCM). A community app gets a stand-in key `ccs_…` for each API key. It calls `/egress/…`, and the control plane swaps in the real key and calls only that key's host over HTTPS. Limits: header keys only (not signed requests such as S3); database passwords stay readable by the owner; "While an app runs on a laptop, its owner can use the stand-in through our proxy, though they never see the real key"; "Proxied traffic uses our bandwidth" — [docs/decisions/0006-secrets-stand-in-keys.md](../../docs/decisions/0006-secrets-stand-in-keys.md)
- The code's own example is an LLM call: `app ──Bearer ccs_…──► /egress/v1/chat ──Bearer sk-…──► https://api.openai.com/v1/chat`. It refuses non-public addresses — [internal/cp/egress.go L18-30](../../internal/cp/egress.go)
- A stand-in is tied to a running app copy (`secrets` joined to `instances` and `workloads`). The limit is 10 calls per second per copy by default — [internal/cp/egress.go L100-115, L256-275](../../internal/cp/egress.go)
- Labs and VPSs have no secrets or stand-in feature (no match for secret or stand-in handling in `internal/cp/labs.go`, `internal/cp/vps.go`, `internal/agent/labs.go`, `internal/agent/vps.go`).

### Inferences
- For running untrusted AI-written code: a Firecracker microVM with the jailer is the right base (labs has it). A container VPS is not. The jail turning AppArmor and SELinux off is a known trade-off and should be written down if this becomes a product for strangers.
- Agents need the internet. Giving lab-style microVMs internet access on volunteer machines needs the VPS guardrails plus things not built yet: bandwidth and connection limits, abuse detection, a kill switch, and gateway egress by default for community machines.
- Agents usually hold an LLM key. The stand-in proxy is a strong reusable piece, but it must be extended from app copies to VM sessions. It also routes every LLM call (often long, streaming answers) through the one control plane.
- The lab build step on the host network is acceptable for one trusted customer's lab files. For strangers' templates it would let a build script reach the volunteer's home network and the cloud metadata address.

### Gaps
- No threat model document for "strangers run arbitrary code with internet on volunteers' machines" was found. The labs work assumed one trusted platform (Edorax) and learners with no network.
- No abuse-handling process (who answers complaints, how fast a VM is cut off) is documented beyond the gateway address history.

## 5. Problems specific to this system for an AI-agent VM product

### Takeaway
The biggest problems come from running on volunteers' machines through one central server. Sessions die when a laptop sleeps, pauses, restarts its agent or needs its memory. Nothing can reach a machine from outside, so all interactive traffic passes through one control plane (in Sydney, per the November report). Capacity is placed by memory only, and lab machines and VPS machines are separate pools. Images are built lazily on each machine, and first builds take minutes. Self-serve access, SDKs and real payments do not exist.

### Cited Findings

**1. Sessions end when the owner's machine changes (sleep, pause, restart, memory)**
- Lab sessions do not survive an agent restart: "Not yet: sessions that survive an agent restart". On start, the agent kills leftover Firecracker processes, containers and networks — [internal/agent/labs.go L35-36, L342-375](../../internal/agent/labs.go)
- A "leaving" sync (owner pauses, agent stops) fails every live session on the machine at once — [internal/cp/api.go L650](../../internal/cp/api.go); [contracts/agent-protocol.md L575-577](../../contracts/agent-protocol.md). While paused or not sharing, the agent runs no lab machine at all — [internal/agent/labs.go L2103-2108](../../internal/agent/labs.go)
- The owner guard: when available memory falls below the reserve (512 MB or 10% of RAM), it stops the newest ready lab session and reports it failed ("its machine's owner needed the memory"), at most once every 10 s — [internal/agent/ownerguard.go L11-26, L56-69](../../internal/agent/ownerguard.go); [internal/agent/hostreport.go L59-64](../../internal/agent/hostreport.go)
- A machine with no sync for 30 s (the default of `-offline-after`) is marked offline; its lab sessions fail after 2 minutes. They are never moved, because their disks are on that machine — [cmd/controlplane/main.go L51-53](../../cmd/controlplane/main.go); [internal/cp/labs.go L51, L1170-1172](../../internal/cp/labs.go)
- Laptop sleep: decision 0027 keeps WSL running while Windows is awake. No code that stops a Windows laptop or a Mac from sleeping was found (searched `cmd/meshly-desktop` for `SetThreadExecutionState`, `caffeinate` and power requests) — [docs/decisions/0027-keep-wsl-awake.md L15-23](../../docs/decisions/0027-keep-wsl-awake.md). After a Windows restart, the owner must open Meshly and press Start sharing — [README.md L247](../../README.md)
- VPSs freeze after 60 s without the control plane, and move after 5 minutes offline only when copies are on; a move is a restart that loses memory — [internal/agent/vps.go L52-66](../../internal/agent/vps.go); [README.md L173, L177](../../README.md)

**2. NAT: nothing can reach a machine from outside**
- Machines connect out only (a long poll, Piko tunnels, the agent's WebSocket tunnel). "No port opens on any machine, and no machine's address shows" — [README.md L184-186](../../README.md)
- "Machines behind NAT can't offer a public IP themselves. A VPS gets one only through Meshly's gateways" — [docs/roadmap.md L226](../../docs/roadmap.md)
- Public addresses are scarce: two per person; the first AWS gateway could hold one; "There is no automatic switch to a second gateway yet" — [docs/decisions/0044-vps-network-through-gateways.md L105-117](../../docs/decisions/0044-vps-network-through-gateways.md); [docs/incidents/2026-12-15-first-gateway-on-ubuntu-aws.md L22](../../docs/incidents/2026-12-15-first-gateway-on-ubuntu-aws.md)

**3. Bandwidth: one server carries the interactive traffic**
- Lab exec and terminals, VPS terminals, `meshly ssh`, and VPS links all pass through the control plane — [internal/cp/labs.go L742-751](../../internal/cp/labs.go); [internal/cp/tunnel.go L23-35](../../internal/cp/tunnel.go); [README.md L186](../../README.md). For links: "Every visit goes through this server: watch its bandwidth" — [docs/operations.md L352](../../docs/operations.md)
- The control plane "sits in Sydney… a t3.small, with a baseline of 128 Mbps… Twenty VPSs each sending 10 Mbps would fill it", and Pakistan to Sydney is about 310 ms — [reports/Making Meshly VPS work like EC2.md L105-107](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (report from late November 2026; the server may have changed since)
- Gateways carry every byte of an egress VPS both ways; estimated $20-50 a month small, a few hundred at 1,000 VPSs, about ten times that on AWS; about 60 ms more per connection to the UAE — [docs/decisions/0044-vps-network-through-gateways.md L107-108](../../docs/decisions/0044-vps-network-through-gateways.md)
- The home upload also carries the VPS write log; a disk is slowed when the upload falls behind — [README.md L174](../../README.md)

**4. Capacity and placement**
- Lab placement counts only memory, against the owner's offer (`m.mem_mb`), not the machine's free memory right now (`host_free_mem`, which exists on the row), and not CPU — [internal/cp/labs.go L1086-1097](../../internal/cp/labs.go); [internal/cp/store.go L45-53](../../internal/cp/store.go)
- Separate pools: a lab machine runs labs only (its apps are moved away); VPSs go only to role `''` x86 machines; builders run nothing else — [internal/cp/labs.go L1196-1226](../../internal/cp/labs.go); [internal/cp/vps.go L200-207](../../internal/cp/vps.go)
- A session's machines must fit on one host; with no room, create answers 503, and a queued session fails after 2 minutes — [internal/cp/labs.go L48, L504-507, L1121-1128](../../internal/cp/labs.go)
- Laptops start with small offers ("up to 2 cores and 2 GB to start") — [README.md L245](../../README.md); [git:9e0176d](git:9e0176d)

**5. Image distribution**
- No pre-baking (`POST /images` answers 501). Each lab machine pulls the image itself with Podman and makes its own templates on first use — [internal/cp/labs.go L841-845](../../internal/cp/labs.go); [internal/agent/labs.go L1771-1869](../../internal/agent/labs.go)
- First templates are slow: a VM disk's first boot clean-up gets up to 600 s; on an M5 Mac, a Docker lab's first template took more than 15 minutes — [internal/agent/labs.go L127-133](../../internal/agent/labs.go); [README.md L256](../../README.md)
- Templates are capped at 20 GB per machine and evicted least-recently-used — [internal/agent/labs.go L177-179, L1387-1460](../../internal/agent/labs.go)
- Firecracker snapshots must be restored "on an software and hardware configuration which is identical", so templates cannot simply be copied between unlike hosts — [research_notes/Making Meshly VPS work like EC2/live_migration_state.md L270-274](../../research_notes/Making%20Meshly%20VPS%20work%20like%20EC2/live_migration_state.md)
- For apps, "Every image byte passes through the control plane… and sits on its disk" — [docs/roadmap.md L183](../../docs/roadmap.md)

**6. Latency**
- Every exec run opens a new stream control plane → agent tunnel → vsock, and waits up to 5 s for the machine's tunnel — [internal/cp/labs.go L742-751, L830-839](../../internal/cp/labs.go)
- Placement runs in the scheduler's loop every 5 s, or at once when kicked; agents long-poll for up to 10 s (the default of `-hold`) and are woken on change — [internal/cp/scheduler.go L123-150](../../internal/cp/scheduler.go); [cmd/controlplane/main.go L51](../../cmd/controlplane/main.go)
- A one-machine restore is "about half a second" (claimed). A boot (after a stop, or a multi-machine lab) may wait up to 5 minutes for the guest agent — [sdk/labs-js/README.md L73](../../sdk/labs-js/README.md); [internal/agent/labs.go L77-83](../../internal/agent/labs.go)

**7. Control-plane scale**
- One control plane: "Wakeups are in-process… and the scheduler, liveness and metering loops have no leader lock… A second copy can't safely run, and the one copy is a single point of failure". One Piko server — [docs/roadmap.md L177-187](../../docs/roadmap.md)
- Database pool of 8 connections — [internal/cp/db.go L25](../../internal/cp/db.go)
- Labs, VPSs, builds and apps are all placed in one sequential loop — [internal/cp/scheduler.go L132-155](../../internal/cp/scheduler.go)

**8. Billing granularity and money**
- Lab sessions are billed by memory only (1 credit per minute per 256 MB), metered every minute and billed to the millisecond; billing starts at ready — [internal/cp/labs.go L1244-1295](../../internal/cp/labs.go); [internal/cp/leases.go L13-40](../../internal/cp/leases.go)
- VPSs: per minute while running, nothing while stopped (disk storage not billed) — [README.md L195](../../README.md)
- Credits only: no payment code was found (the only "Stripe" match is an egress-proxy preset in [web/src/pages/deploy.tsx L438](../../web/src/pages/deploy.tsx)). "Nothing happens when a community balance reaches zero" — [docs/roadmap.md L85](../../docs/roadmap.md)

**9. Self-serve access**
- Lab keys: admin-only (`ADMIN_TOKEN`). VPSs: a signed-in user only. No personal API tokens were found. Only a TypeScript SDK. The CLI has no `vps create` — [internal/cp/api.go L343-345, L386-394](../../internal/cp/api.go); [internal/cp/accounts.go L510-519](../../internal/cp/accounts.go); [cmd/meshly/main.go L175-202](../../cmd/meshly/main.go)
- The owner-facing wording names one customer ("Edorax labs" card, "Edorax's labs") — [internal/agent/labs.go L309-320](../../internal/agent/labs.go); [packaging/README-PROVIDER.txt L30](../../packaging/README-PROVIDER.txt)

### Inferences
- Laptops suit short, throwaway agent sandboxes (minutes, like E2B's default), restarted elsewhere when a host goes away. Always-on agents belong on organization servers or on the VPS path with copies, and even then a move is a restart.
- The control plane relay is fine for terminals and occasional checks. It will become the bottleneck for agents that stream long outputs, move files or serve preview pages, unless the data path moves closer (a regional relay, or peer connections).
- Because placement counts only offered memory, an agent VM can land on a laptop whose owner is busy and then be evicted by the owner guard. Agents would see this as random failures.

### Gaps
- No load test of the control plane with many interactive sessions exists in the repository.
- Whether the control plane still runs in Sydney on a t3.small today was not confirmed.

## 6. Map: reusable piece → what an AI-agent product needs from it → what must be added

### Takeaway
Most building blocks exist in two halves: labs gives a safe microVM sandbox API with fast snapshot starts, and VPS gives a lasting, reachable box with networking. An AI-agent VM product is mostly joining these, adding agent-specific APIs (files, streaming exec, ports, pause and fork), turning on safe internet access, extending the secrets proxy to VMs, and opening self-serve keys and SDKs.

### Cited Findings

| Reusable piece (where) | What an AI-agent product needs from it | What must be added |
|---|---|---|
| Firecracker driver: boot, restore, pause, resume, snapshot ([internal/microvm/microvm.go](../../internal/microvm/microvm.go)) | Isolated VM per agent, fast start | Expose pause/resume with memory, snapshot of a live VM, fork; test on x86-64 and WSL 2 |
| Jailer in a Podman container ([internal/microvm/jail.go](../../internal/microvm/jail.go)) | Defence in depth for untrusted code | Document the AppArmor/SELinux-off trade-off; keep it on by default |
| Guest agent over vsock: `ping`, `exec`, `pty` ([internal/labguest/](../../internal/labguest/)) | Run commands, terminals | File read/write and upload, streaming exec output, stdin, env and folder per call, long-running process handles, a code-interpreter kernel |
| Snapshot-after-setup templates with reflink disks ([internal/agent/labs.go L1276-1585](../../internal/agent/labs.go)) | Sub-second start from a template | Named templates per customer, pre-baking (`POST /images` is 501), image distribution to hosts |
| Labs API: sessions, idempotency, limits, reaper ([internal/cp/labs.go](../../internal/cp/labs.go); [contracts/labs-api.yaml](../../contracts/labs-api.yaml)) | Create/get/delete/stop/start/reset, timeouts | General naming (not "learner/lab"), longer limits, an extend call, metrics, real per-key rate limits, webhooks or events |
| Multi-machine private networks ([internal/agent/labs.go L432-503](../../internal/agent/labs.go)) | Multi-VM agent setups | Optional internet egress with guardrails |
| VPS network guardrails in nftables ([internal/agent/vpsguard.go](../../internal/agent/vpsguard.go)) | Safe internet for agent VMs | Apply them to microVM TAP networks; add bandwidth and connection limits, flow logs, a kill switch |
| Gateways: private net, fixed egress, public IPs, firewall ([docs/decisions/0044](../../docs/decisions/0044-vps-network-through-gateways.md), [0045](../../docs/decisions/0045-vps-console-and-firewall.md)) | Hide volunteers' home IPs; stable addresses | Egress by default for community agent VMs; a second gateway per region; cost model |
| Per-port links through the control plane ([README.md L186](../../README.md)) | Preview URLs for apps an agent builds | Extend from VPSs to agent VMs; a regional relay for bandwidth and latency |
| Agent tunnel, terminal and SSH ([internal/cp/tunnel.go](../../internal/cp/tunnel.go); [internal/agent/sessions.go](../../internal/agent/sessions.go)) | Human and agent access (SSH, IDE) | SSH into microVMs (today `ssh` targets VPS containers through `podman exec`) |
| VPS disk store, copies, write log, moves ([README.md L172-175](../../README.md)) | Long-lived agent state that survives a dead laptop | Put a microVM's disk behind the same store and write log (the roadmap plans vhost-user-blk for Cloud Hypervisor, [docs/roadmap.md L210](../../docs/roadmap.md)) |
| Setup script and metadata file ([docs/decisions/0037](../../docs/decisions/0037-vps-rescue-setup-metadata.md)) | Agent bootstrap and self-knowledge | Same for microVMs |
| Stand-in keys and `/egress` proxy ([docs/decisions/0006](../../docs/decisions/0006-secrets-stand-in-keys.md); [internal/cp/egress.go](../../internal/cp/egress.go)) | LLM keys never reach the volunteer's machine | Bind stand-ins to VM sessions, raise limits for streaming LLM calls, move the proxy off the single control plane |
| Leases and the per-minute meter ([internal/cp/leases.go](../../internal/cp/leases.go)) | Usage billing | CPU in the units (labs bill memory only), storage for stopped VMs and templates, real payments, a stop at zero balance |
| Placement with org-first and CPU-type matching ([internal/cp/labs.go L1079-1097](../../internal/cp/labs.go)) | Put agents on suitable hosts | Count live free memory and CPU; a pool that can take both lab-style and VPS-style VMs; a "trusted machines only" option |
| Owner guard, offers, nice 19 / OOM score ([internal/agent/ownerguard.go](../../internal/agent/ownerguard.go)) | Protect volunteers | Tell agents before eviction; move or snapshot instead of fail |
| TypeScript SDK ([sdk/labs-js/](../../sdk/labs-js/)) | Developer access | A general SDK (Python first for agent builders), self-serve keys in the dashboard, CLI commands |

### Inferences
- Shortest path to a first version: build on labs, not VPS. Labs already isolates with a microVM and starts in about half a second from a snapshot. Add files, streaming exec, guarded internet egress through gateways, stand-in LLM keys, preview links, and self-serve keys. Run it first on organization servers and native Linux hosts with KVM, as the labs commits themselves advise for heavy work.
- For "always-on" agents, the VPS path (disk copies, moves, networking) is the right shape, but it first needs its microVM tier. The team must choose between labs' working Firecracker stack and the roadmap's planned Cloud Hypervisor (live migration, cloud images) before building it.

### Gaps
- No cost, demand or sizing study for agent workloads on this pool exists in the repository.
- No decision record covers labs, so the reasons for some labs choices (Firecracker over Cloud Hypervisor, no network) are known only from commit messages and code comments.
