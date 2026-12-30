# 0061. Pause a sandbox and resume it where it was, on the machine that keeps it

Status: Accepted · 2026-12-30 · Builds on [0046](0046-agent-sandboxes.md) (agent sandboxes), [0052](0052-real-billing.md) (billing) and [0053](0053-sandbox-terminal.md) · Research: `reports/Sandbox billing and missing features.md` · Code: `internal/cp/sandboxpause.go`, `sandboxes.go`, `labs.go`, `storagebill.go`; `internal/agent/sandboxpause.go`, `labs.go`; `internal/labguest/sandbox_linux.go`; `web/src/pages/sandboxes.tsx`; `sdk/labs-js/src/sandbox.ts`, `sdk/labs-js/mcp/server.ts`; `sdk/python/meshly/_sandboxes.py`, `_aio.py`

## Problem

A sandbox (0046) lives at most an hour, and when it ends its files and programs are gone. That is wrong for much of what agents do:

- **An agent that waits.** It asks a person a question, or waits for a build or a review, for minutes or a day. Keeping its sandbox running costs credits all that time; ending it loses the work.
- **Work longer than an hour.** A data job, a long test run or an agent's long task.
- **Picking up tomorrow.** A person's coding agent stops in the evening and goes on in the morning, with its checkout, its installed packages and its running dev server.

Every sandbox seller we compared has this: E2B's pause and resume keeps memory and files, Daytona stops and archives, Modal snapshots memory. Our sandboxes are Firecracker microVMs restored from snapshots, so we can do the same thing they do: snapshot the VM.

## Options

**What to keep:**

1. **The disk only.** Simple and small, but programs are gone: a dev server, a Jupyter kernel, a shell's state.
2. **The disk and the memory** (chosen): Firecracker's snapshot of the paused VM. Resuming carries on mid-instruction, with every program. If the memory can't be brought back, the disk still is, so this is option 1 at worst.

**Where to keep it:**

1. **On the machine that ran it** (chosen). Nothing moves, so pausing takes a second or two. The cost: it resumes only there, so when that machine is offline it can't resume until it is back.
2. **In object storage**, so any machine can resume it. Gigabytes for each pause over home internet, and the sandboxes' machines have no storage yet. Later, with "surviving a dead machine".

**How long a sandbox may live:** with pause, an hour is too short for the work above. The limit becomes 24 hours of running at a time (`timeout_seconds` up to 86400), and a paused one is kept 7 days.

## Decision

**Pausing:** `POST /sandbox/v1/sandboxes/{id}/pause`, or the **Pause** button on the dashboard (`POST /api/v1/sandboxes/{id}/pause`).

- The sandbox is `pausing` until its machine has saved it, then `paused`. Its `expires_at` becomes when it ends unless it is resumed: 7 days on.
- A sandbox still starting answers 409 `not_ready`; one on a machine whose agent can't pause, 409 `not_supported`; an ended one 410. Pausing a paused one is fine.
- A person keeps at most 20 paused (429 `rate_limited`).
- While paused, its commands, files, terminals and time limit answer 409 `paused`. Its internet list may change; it applies when it resumes. `DELETE` ends it, and its machine removes what it kept.

**Resuming:** `POST .../resume` with an optional `{"timeout_seconds"}` (default what it had), or the **Resume** button.

- It is `starting` (progress step `resume`) until its machine has brought it back, then `running`, with that time from then.
- While its machine is still saving it, 409 `pausing` with `Retry-After: 2`. After 5 minutes with no word from the machine it is taken as paused.
- It resumes only on its own machine: when that is offline, 503 `unavailable`, and when it is full, 503 `no_capacity`, both with `Retry-After: 60`.
- On a community machine its credits must cover the time, as for a create (402 `no_credits`, 0052). It counts towards the person's running sandboxes again.

**Pausing instead of ending:** a create may say `"on_timeout": "pause"`. When its time runs out, it pauses instead of ending. It is placed only on a machine that can pause (503 when none can). The idle check that ends a stopped lab after a day applies to labs only now.

**On the machine:** the sync lists a paused sandbox with `"power": "off"` and `"paused": true` ([agent protocol](../../contracts/agent-protocol.md)).

1. The agent runs `sync` in the guest, so its files are on its disk.
2. It pauses the VM and takes a full snapshot (state and memory) into new files. It checks first that the disk has room for the memory; if not, or the snapshot fails, it keeps the disk alone.
3. It stops the VM and moves the disk, the snapshot and the memory into `store/paused/<id>/`, with `paused.json` saying which template key they came from, and reports the size it kept (`paused_mb`).

When the sandbox is switched on again, the agent restores the snapshot with the memory file shared, as for a template. The guest's `init` carries `"wake": true`: the clock is set and the random pool reseeded as after any restore, and the machine id is kept, since it is the same sandbox. Then the memory and snapshot files are deleted, since a restored VM no longer needs them. If the restore fails or there was no snapshot, the agent boots the kept disk and readies it as a new sandbox: its files are there, its programs are not. The log says which (`"woke": "memory"` or `"disk"`).

**What a machine keeps, and for how long:**

- The agent keeps a paused folder while the control plane lists its sandbox.
- While the machine isn't sharing (stopped, paused or labs off), it keeps every folder, so stopping the agent or rebooting doesn't lose them. The control plane keeps paused sandboxes when a machine leaves or its owner pauses it. Only stopping sharing for good, or the admin taking sandboxes away from the machine, ends them.
- Folders no sandbox lists are removed while it shares, and any older than 8 days when the agent starts.

**Billing:** a paused sandbox costs no CPU or memory credits. On a community machine its saved memory is billed as storage, at the snapshot rate, and the storage line on the bill says "N paused sandboxes (size)". On an organization's own servers it is free.

**In the SDKs and the MCP server:**

- JavaScript: `sandbox.pause()` and `resume({ timeoutSeconds })`, and `onTimeout` on create.
- Python: `pause()` and `resume(timeout_seconds=...)`, sync and async, and `on_timeout` on create. A `with` block keeps a sandbox that was paused in it.
- MCP: `sandbox_pause` and `sandbox_resume`. A sandbox the agent paused is kept when the agent goes away.
- `resume` in each waits while the machine still saves the sandbox.

## Measured

Unit tests: `internal/cp/sandboxpause_test.go` and `internal/agent/sandboxpause_test.go`; the SDKs' fakes and tests (`sdk/labs-js/test`, `sdk/python/tests`).

- **Control plane:** checks on input; 503 when no machine can pause; `not_ready` and `not_supported`; pausing to paused with the machine's report; calls while paused; the bill's storage line; a machine leaving keeps paused sandboxes while running ones fail; 503 while its machine is offline; resuming to running with the event "carried on from its saved memory"; the reaper pausing a sandbox made with `on_timeout: "pause"`, and ending it after 7 days.
- **Agent:** `paused.json` read and written, refusing paths and half pairs; a paused sandbox found again after the agent restarts; a paused sandbox whose folder is gone fails; folders kept while not sharing; old folders removed; the memory files deleted after a resume.

## Not yet

- **Resuming on another machine:** what is kept stays on its machine. Copying it to object storage would let any machine resume it, and keep it when its machine dies.
- **Snapshots a person keeps and starts many sandboxes from** (a fork), and pausing that copies only the memory that changed since the template.
- **Compressing** what is kept on the disk.
