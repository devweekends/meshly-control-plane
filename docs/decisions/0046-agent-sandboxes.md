# 0046. Agent sandboxes: throw-away microVMs from labs, through an API of their own

Status: Accepted · 2026-12-25 · Builds on labs (`contracts/labs-api.yaml`, `internal/agent/labs.go`) · Research: [Cloud VMs for AI agents](../../reports/Cloud%20VMs%20for%20AI%20agents.md)

## Problem

AI agents write code and need somewhere to run it: a Linux computer that starts in about a second, runs a command, takes and gives files, and is thrown away. E2B, Daytona, Modal and Vercel Sandbox sell this. People asked whether Meshly can do it.

Labs already do most of it. A lab machine is a Firecracker microVM, jailed, restored from its template's snapshot on a reflink copy of the template's disk, in well under a second. The control plane reaches its guest agent over the agent's tunnel. What labs lack, for an agent:

- **An API for people.** The Labs API is for a learning platform: an admin makes its key; it starts sessions for learners and runs checks. Nobody else can call it.
- **Streaming commands, files, stdin, environment.** A lab's exec runs a script and answers its output when it ends (25 seconds at most). An agent needs output as it comes, long commands, standard input, and files in and out.
- **Fresh state after a restore.** Every restore of a snapshot wakes with the snapshot's clock, its random number generator's state, its machine id. For a learner that is harmless. For people's code it is not: two sandboxes would make the same "random" keys.
- **A machine people's code is safe on.** A community machine's owner is root on it and can read a lab. A lab is a learner's exercise; a sandbox may hold someone's data and keys.

## Options

1. **A product of its own** (gVisor or Kata containers, or a new Firecracker manager). Much more to build, and labs already have the hard parts.
2. **Hand people the Labs API.** No new code, but its keys, sessions, learners and checks fit agents badly, and it has none of the missing calls.
3. **Sandboxes on top of labs** (chosen): a sandbox is a lab session of one machine, with a `kind` of its own. A new API and dashboard page for people; new calls in the guest agent; the same placement, templates, billing and agent.

For what a sandbox may reach (v1):

- **No network** (chosen). Labs' machines already have no way out. What a sandbox needs comes with its template: a custom template's packages and build script run with internet once, when the template is made. An agent that needs the internet waits for a later version with an allow-list through a gateway.
- Internet through the machine's own connection was turned down: a stranger's code would use the machine owner's home address.

For where they run:

- **Only on machines the admin trusts** (chosen): the platform's own servers, or an organization's, at first. A community laptop is not trusted unless its admin says so.

For keys: **self-serve on the dashboard** (chosen), paid with credits like apps and labs, free on an organization's own servers.

## Decision

**The API** (`contracts/sandbox-api.yaml`, `internal/cp/sandboxes.go`), at `PUBLIC_URL/sandbox/v1`, with a sandbox key (`sbk_…`) as the bearer token:

- `POST /sandboxes` starts one: a template (`base`, `python`, `node`), or a custom one (`image`, `packages`, `build`); `memory_mb` 512 to 4096, `cpus` 1 or 2, `timeout_seconds` 10 to 3600 (default 300), `metadata`. It answers at once in state `starting`; an `Idempotency-Key` makes a retry answer the same sandbox.
- `GET /sandboxes/{id}`, `GET /sandboxes`, `DELETE /sandboxes/{id}`, `POST /sandboxes/{id}/timeout`, `GET /templates`.
- `POST /sandboxes/{id}/exec`: a command (bash -c) or args, with `cwd`, `env`, `stdin`, `timeout_seconds`, `user`. One JSON answer (each output kept to 1 MiB), or a stream of JSON lines (`?stream=1`) as the output comes. A command is killed when its time is up, when the caller hangs up, and when its sandbox ends.
- `PUT`/`GET /sandboxes/{id}/files?path=` (up to 100 MiB) and `GET /sandboxes/{id}/files/list?path=`. A relative path is under `/work`.
- Limits per person: 20 keys, 20 sandboxes starting or running.

**A sandbox is a lab session** with `kind = 'sandbox'` in `lab_sessions`, plus `owner_id`, `key_prefix`, `timeout_seconds` and `metadata`. Labs' code leaves sandboxes alone: the Labs API, learners' live sessions and idle stops look only at `kind = 'lab'`. Its time starts when it runs: `expires_at` is the time it was reported ready plus `timeout_seconds`, and `reapLabs` ends it then (`end_reason` `timeout`). One that hasn't run 20 minutes after it was made fails ("its template took too long to make").

**Where it runs:** `labMachineWithRoom` as for labs (an organization's own servers first, community ones next, never another organization's; room by memory; CPU type), and also only machines with `sandboxes` (the agent's host report: its guest agent has the sandbox calls) and `sandbox_trusted` (the admin's switch, `PUT /api/v1/admin/machines/{id}/sandboxes`). Switching it off fails the sandboxes on that machine at once.

**Billing:** as labs: a lease with role `lab`, 1 credit a minute per 256 MB, from the report that it runs; the person pays on a community machine (402 `no_credits` with none left), nobody on their organization's server.

**The guest agent** (`internal/labguest/sandbox.go`) gained five calls, on the same vsock connection the control plane reaches through the agent's tunnel (no change to the agent's data path):

- `run`: the command, with output, exit, standard input, end of input and signals as frames (the terminal's frame format); the process group is killed on time out or hang-up.
- `write`, `read`, `list`: files, written to a temporary file then renamed.
- `init`, before a restored sandbox is handed out: the host's clock; 64 bytes of the host's randomness added to the kernel's pool (`RNDADDENTROPY`) and the pool reseeded (`RNDRESEEDCRNG`); hostname `sandbox`; a new `/etc/machine-id`; `/work`; `/tmp` sized to half its memory.

Its ping says `ops: labguest/sandbox-ops/v1`, and the agent reports `sandboxes: true` only when the guest binary has that mark: a machine with old lab tools runs labs but no sandboxes.

**Templates ahead:** the sync answer lists `sandbox_templates` for a trusted machine. The agent makes each one in the background, one at a time, at most once an hour each, never while its disk is short or the owner paused. The first sandbox of a template then restores at once.

**The dashboard:** a Sandboxes page (`web/src/pages/sandboxes.tsx`): keys (shown once), the person's sandboxes with an End button, a quick start, the templates; for the admin, the lab machines with the trust switch (`GET /api/v1/admin/sandbox-machines`, every lab machine however it joined).

**The SDK:** `Sandboxes`, `Sandbox` and `SandboxFiles` in `@community-cloud/labs` (`sdk/labs-js/src/sandbox.ts`).

## Measured

On a 16-core x86-64 laptop's WSL2 (Firecracker 1.18, jailed), 2026-12-25:

| What | Time |
|---|---|
| The `python` template's first making (pull, pip install, boot, snapshot) | 304 s, most of it pip downloading |
| A sandbox from a made template, create to running | 0.5 s |
| Three at once | 0.56 s |
| First command's round trip | 40 ms |
| Clock after restore | within 8 ms of the host |
| 20 MiB file up / down | 0.09 s / 0.12 s |

Two sandboxes from one snapshot had different machine ids and different `os.urandom` output.

## Consequences

- A machine must have new lab tools (`labguest`) and a new agent to run sandboxes. Until then it reports `sandboxes: false` and is offered no trust switch.
- nginx: `/sandbox/v1/` needs `client_max_body_size 100m`, and the exec stream must not be buffered (the control plane sends `X-Accel-Buffering: no`; keepalives every 10 seconds keep proxies from closing a long command). See `docs/operations.md`.
- A custom image needs bash, and apt-get or dnf for its packages, as a lab's image does.
- A sandbox's files live only on its machine. If the machine goes offline, the sandbox is lost; there is no pause, no copy elsewhere.

## Not in v1

Internet through an allow-list (since [0049](0049-sandbox-internet.md), through a filter on the machine); pause and resume (memory snapshots kept); sandboxes that move or outlive their machine; persistent volumes; a terminal (the lab terminal exists and could be offered); a Python SDK; templates from a Dockerfile; per-sandbox CPU and memory use on the page.
