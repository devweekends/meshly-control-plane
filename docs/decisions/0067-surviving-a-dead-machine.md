# 0067. Surviving a dead machine: volumes copied off their machines, sandboxes that start again elsewhere

Status: Accepted · 2026-12-30 · Builds on [0066](0066-sandbox-volumes.md) (volumes), [0021](0021-vps-copies.md) (VPS copies) and [0046](0046-agent-sandboxes.md) (agent sandboxes) · Research: `reports/Sandbox billing and missing features.md` · Code: `internal/cp/sandboxsurvival.go`, `sandboxvolumes.go`, `vpscopies.go`, `labs.go`, `sandboxes.go`, `store.go`, `desired.go`, `registry.go`, `api.go`; `internal/agent/sandboxvolumecopies.go`, `copies.go`, `sandboxvolumes.go`, `labs.go`, `syncclient.go`, `agent.go`; `internal/proto/proto.go`; `web/src/pages/sandboxes.tsx`; `sdk/labs-js/src/sandbox.ts`, `sdk/labs-js/mcp/server.ts`; `sdk/python/meshly/_sandboxes.py`, `_aio.py`

## Problem

Sandboxes run on people's machines. A machine can be switched off, lose its power or its network, or leave the platform at any time. Before this decision:

1. **A volume died with its machine.** A volume (0066) is one file on one machine. If the machine was removed, the volume was gone (410). If it was only offline, every sandbox with the volume waited for it (503).
2. **A sandbox died with its machine.** Two minutes after its machine went offline, a sandbox failed. An agent in the middle of a long job had to notice, make a new sandbox and start over.

Big clouds hide this: a disk is copied inside the data centre, and a VM moves to another host. We have no shared disk between machines (they are in homes and offices), but we already copy VPS disks off their machines (0021).

## Options

**How to keep a volume safe:**

- *Copy it off its machine, the way VPS disks are* (chosen). The same copier, the same encrypted packs, the same store (`VPS_COPIES`), the same tables. A copy is a photo of the volume's file, so at most about a minute of writes is lost.
- *Write every change to two machines at once* (like a mirror). It loses nothing, but every write waits for a second machine over a home internet line, and that machine must be up too.
- *Keep volumes only in object storage.* Slow for many small files, and the sandbox would need a network (0066 explains why not).

**When to copy:** a sandbox writes its volume while it runs, and the guest has the filesystem mounted.

- *A photo every minute, even while a sandbox runs* (chosen), plus one at once when its sandbox stops. The photo is a reflink clone of the file: what Firecracker wrote before it is in it, what came after is not, as after a power cut. ext4's journal recovers from that, as it would on the machine itself. The photo taken after a stop is whole: the guest unmounts the volume first.
- *Only when no sandbox has the volume.* Every photo is whole, but a sandbox that runs for a day and loses its machine loses that day's writes.
- *Freeze the guest's filesystem for each photo*, as a VPS's copies do. Every photo is whole, but it needs a new guest request and a pause in the sandbox's writes; it is for later.

**What to do with a sandbox whose machine died:**

- *Start it again elsewhere, if its maker asked for that* (chosen): `on_machine_loss: "restart"`. Its memory is lost, so the code must cope with starting over (an agent that keeps its work in a volume does).
- *Move its memory too* (a live copy of the VM). Needs the memory to be copied off the machine all the time: too much data for home lines.
- *Always restart.* A sandbox that ran a half-finished payment or a one-off job should not run again by surprise, so it is the maker's choice; the default stays "fail".

**How to be sure a sandbox never runs in two places:** the control plane can't reach a dead machine to stop it, and a machine that only lost its network still runs its sandboxes.

- *The machine stops it first* (chosen). An agent that hasn't had a good answer from the control plane for 75 s stops its restart sandboxes. The control plane starts one elsewhere only after its machine has been offline for 2 minutes. A machine is offline when it hasn't synced for some time, and a sync is held at most 10 s, so 75 s on the machine comes well before 2 minutes on the control plane.
- *Trust the machine to come back and stop.* If it doesn't, two copies of the sandbox write to two copies of its volume.

## Decision

**Copies of volumes.** When the platform keeps copies (`VPS_COPIES` and `SECRETS_KEY`, as for VPSs), every volume gets its own copy key when it is made (sealed in the vault, `vps-copy:<id>`); older volumes get one within a minute. The sync answer lists the volumes a machine holds (`volume_copies`: id, generation, newest copy, key, size). Every minute, and at once when a sandbox with volumes stops, the agent copies each listed volume whose file changed (its size and time against `copy.json`), whether a sandbox has it or not: it clones the file (reflink), compares the clone with its last copy in 64 KiB blocks, and sends the blocks that changed in sealed packs, with the additional data `meshly-volume:<id>`. The control plane takes them on new paths (`/agent/v1/volumes/{id}/packs/…`, `/copies`, `/copy`) that share the VPS copy handlers, by the `sv_` id. A volume's copy has no write log. A volume's view has `copied_at`.

**A volume moves** to another machine when its sandbox needs it and:

- its machine has been offline for 5 minutes, or was removed; or
- its machine is online but no longer runs sandboxes, no session has the volume, and its newest copy came after its last sandbox ended;

and it holds nothing yet, or it has a copy. A move raises its generation (copies from the old machine are refused from then on, 409 `fenced`), clears its machine, and records the move. The machine its next sandbox goes to gets `restore: true` and the copy key: it makes the file from the newest copy (the map, then each pack, into a fresh sparse file), keeps a clone as its base, and copies from there. If the old machine comes back, `volumes_gone` lists the volume for it, and it removes the file and its copies.

**A sandbox that starts again.** `POST /sandboxes` takes `"on_machine_loss": "restart"` (or `"fail"`, the default). Such a sandbox runs only on a machine that copies volumes (the host report's `sandbox_copies`); without one, 503. When its machine has been offline for 2 minutes, or is removed, the control plane starts it again: a new generation, no machine, state `starting`, `restarts` + 1, at most 3 times. It is placed on any machine that fits, or waits for its volumes to move (up to 5 more minutes). It keeps its id, its preview links, its secrets, its fixed address and its volumes. Once it runs, its time starts again. Its memory and the files outside its volumes are lost. A paused sandbox still waits for its machine: its memory is saved there.

**The fence.** A restart sandbox's entry in `labs` carries `restart: true`. The agent drops such entries when its last good sync is more than 75 s old (`proto.SandboxRestartFence`), so the sandbox stops on a machine that lost the control plane. If that machine then reports the sandbox `preparing` while the control plane still has it `ready` (it was cut off for a short while and the control plane didn't notice), the sandbox starts again in place: `starting`, `restarts` + 1.

**In the SDKs and the MCP server:**

- JavaScript: `create({ onMachineLoss: "restart" })`; `sandbox.data.on_machine_loss`, `.restarts`; a volume's `copied_at`.
- Python: `create(..., on_machine_loss="restart")`; `Sandbox.on_machine_loss`, `.restarts`; `Volume.copied_at`, sync and async.
- MCP: `sandbox_create` takes `on_machine_loss`; describing a sandbox says it starts again elsewhere and how often it did; describing a volume shows its newest copy.
- The dashboard's Sandboxes page shows when each volume was last copied, which sandboxes start again elsewhere and how often they did, and a line on the quick start.

## What it doesn't do

- **A photo taken while a sandbox runs is like a power cut.** What the sandbox's programs had not written out yet is not in it, and a program that keeps its own files (a database) recovers them as after a power cut. A freeze in the guest would make it whole (later).
- **Memory is never moved.** A restarted sandbox starts from its template. A paused sandbox waits for its machine.
- **A copy is about a minute old.** What was written after it is lost when a volume moves.
- **Copies aren't billed on their own.** A volume is already billed as storage for its size (0066); its copies use the platform's store.
- **No choice of where to copy.** Volumes share the VPS copies store.

## Measured

Unit tests, run by CI: `internal/cp/sandboxsurvival_test.go`, `internal/agent/sandboxvolumecopies_test.go`, `internal/agent/copies_test.go`, `internal/agent/sandboxvolumes_test.go`; the SDKs' fakes and tests.

- **Control plane:** with Postgres: a restart sandbox when no machine copies (503), a bad `on_machine_loss` (400); placement; a volume listed for copies only once it holds something; VPS paths with a volume's id (404); copies from another machine fenced; a write log in a volume's copy refused; a full copy; its machine offline for 3 minutes (the sandbox restarts, the volume stays) and 6 minutes (the volume moves with `restore` and its key, the old machine is fenced and told to remove it); the new machine reading the map; ready clearing `restore`; copies from the new machine at generation 2; a cut-off machine's `preparing` restarting it in place; a plain sandbox failing as before; a fresh sandbox moving the volume back; deleting it.
- **Agent:** a full copy, no calls while the file is unchanged, an incremental copy; a newer generation fencing the old machine; a second machine restoring it (a second restore fetches nothing), the restored file matching, and copies going on from there; removing a moved volume's files; the fence dropping restart entries after 75 s; the volume paths and additional data.

Not yet tried on real machines. The parts to try first: a machine switched off while a restart sandbox with a volume runs, and the volume's newest copy coming back on another machine.

## Not yet

- **Whole photos while a sandbox runs** (freezing the guest's filesystem for a moment).
- **Paused sandboxes elsewhere**, with their memory copied off the machine.
- **A person's own copy store**, and copies kept as snapshots of a volume.
