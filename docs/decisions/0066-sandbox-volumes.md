# 0066. Sandbox volumes: disks that outlive sandboxes, kept on one machine

Status: Accepted · 2026-12-30 · Builds on [0046](0046-agent-sandboxes.md) (agent sandboxes and their snapshots) and [0061](0061-pause-and-resume-sandboxes.md) (pause and resume) · Research: `reports/Sandbox billing and missing features.md` · Code: `internal/cp/sandboxvolumes.go`, `sandboxes.go`, `labs.go`, `store.go`, `storagebill.go`, `billing.go`, `desired.go`, `registry.go`; `internal/agent/sandboxvolumes.go`, `labs.go`, `sandboxpause.go`; `internal/microvm/microvm.go`; `internal/labguest/sandbox_volumes.go`, `sandbox_volumes_linux.go`; `internal/proto/proto.go`; `web/src/pages/sandboxes.tsx`; `sdk/labs-js/src/sandbox.ts`, `sdk/labs-js/mcp/server.ts`; `sdk/python/meshly/_sandboxes.py`, `_aio.py`

## Problem

A sandbox's files go when it ends (0046). That is right for a throw-away job, and wrong for an agent that works on one project for days.

1. **Every sandbox starts over.** An agent clones the repository again, installs its packages again, downloads its model again and fills its database again. On a big project that is minutes, every time.
2. **Pause is not storage.** A paused sandbox (0061) keeps everything, but for 7 days only, and as one whole computer: its memory, its programs, its template. A person can't start a new sandbox (a newer template, more memory) with the old one's files.
3. **Copying files out and back is slow.** The files API moves one file at a time, up to 100 MiB. A project with a `node_modules` folder or a few GB of data doesn't fit that.

Other sandbox services sell this as "volumes": a named disk that a sandbox has at a folder.

## Options

**Where a volume's data lives:**

- *A disk file on the machine* (chosen). The sandbox reads and writes it as a local disk, at local speed, with no network. But it is on one machine only: the volume's sandboxes run there.
- *Object storage* (S3-like), mounted in the sandbox through a FUSE filesystem. It is anywhere, but slow for many small files, needs the sandbox to reach the storage (a sandbox has no network unless it asks, 0049), and needs a storage service we don't run yet.
- *A network filesystem* (NFS) shared by the machines. The machines are often people's computers on home and office networks, not one data centre, so there is no fast network between them.

**How a volume gets into a sandbox restored from a snapshot:** a Firecracker snapshot fixes the VM's disks when it is taken, and Firecracker can't add a disk to a running VM.

- *Spare disks in the snapshot* (chosen). A template's first boot has two tiny, empty spare disks after its root disk. At a restore, the agent puts the volume's file where a spare disk's file was and tells Firecracker to open it again (`PATCH /drives/volN`); the guest's kernel then sees the disk at its new size, and the guest agent mounts it. The sandbox still starts from its snapshot in about a second.
- *Boot every sandbox with a volume from its disk.* Simple, but a cold boot takes seconds and loses the snapshot's programs (0065's `start`).
- *virtiofs* (sharing a folder of the machine). Firecracker doesn't have it.

**Who looks inside a volume:** only the sandbox (chosen). The machine makes a new volume's empty filesystem (`mkfs.ext4`) and never mounts or checks one after that: what it holds was written by a sandbox's code, and a crafted filesystem could attack the machine's own kernel if the machine mounted it.

**How many sandboxes share one:** one at a time (chosen). ext4 can't be mounted by two computers at once. Sharing one read-only is for later.

## Decision

**Keeping volumes:** `POST /sandbox/v1/volumes` with `{"name", "size_gb"?}` makes one, empty (201): a name of small letters, digits and dashes, starting with a letter, and 1 to 20 GB (5 by default). `GET /volumes` lists them, `GET /volumes/{name}` shows one, `DELETE /volumes/{name}` deletes one and what it holds (204; 409 while a sandbox has it). A volume's view has its `state`: `new` (no sandbox has had it yet), `ready` (it holds what sandboxes wrote) or `in_use` (with the `sandbox` that has it), and `unavailable` when no sandbox can have it now (its machine is offline, no longer runs sandboxes, or was removed). The dashboard has the same at `/api/v1/sandbox-volumes`.

**Using one:** `POST /sandboxes` with `"volumes": [{"name": "my-project", "path": "/data"}]`, at most 2. The sandbox has the volume at `/data` (made if missing). Its view lists `volumes`. A path is absolute and clean, at most 200 characters of letters, digits, `.`, `_` and `-`; not `/` or `/var`, not under a folder the system needs (`/proc`, `/sys`, `/dev`, `/run`, `/boot`, `/etc`, `/usr`, `/bin`, `/sbin`, `/lib*`, `/tmp`), and not inside another of its volumes. A volume another sandbox has (one that starts, runs or is paused) answers 409 `conflict`; a name the person doesn't keep, 400.

**Where it runs:** a new volume gets its machine with its first sandbox: any machine that runs sandboxes and says `sandbox_volumes` (the agent says it once its guest agent can mount volumes). From then on the volume stays on that machine, and every sandbox with it is placed there. A sandbox with two volumes on two machines answers 409. While the machine is offline or full, the create answers 503 `no_capacity` and says why; once the machine is removed, 410 `gone`: the volume went with it.

**On the machine** (`internal/agent/sandboxvolumes.go`):

- Every sandbox machine the control plane sends carries `volume_slots: 2`. The agent keeps it only when its guest can mount volumes. The slots count in the template's key, so templates are made again once, with the spare disks.
- A template's first boot has `vol1.img` and `vol2.img` (1 MiB, empty) as extra disks: `vdb` and `vdc` in the guest.
- At a restore, the agent takes each volume (one session at a time), makes a new one (`<lab store>/volumes/<id>.img`, ext4, sparse) or checks its file is there, links it in place of the slot's spare disk, restores the VM, sends `PATCH /drives/volN`, and asks the guest to mount it.
- Before a sandbox's VM stops for good, the guest writes its volumes out (`syncfs`) and unmounts them. A pause writes everything out and keeps them mounted in the saved memory; a resume, from memory or from the disk, puts the same volumes back.
- When a person deletes a volume, the control plane tells its machine (`volumes_gone`, for 7 days), and the agent removes the file. It never removes a file a session has, or one it wasn't told about.

**In the guest** (`internal/labguest/sandbox_volumes_linux.go`): `mount` waits up to 15 s for each disk to show the volume's size, makes the folder and mounts it (ext4, `noatime`); `unmount` writes each one out and unmounts it.

**Limits:** 10 volumes a person, 20 GB each, 50 GB together, 2 a sandbox.

**Billing:** a volume kept on a community machine is billed as storage for its size (the platform's disk rate, as a VPS disk is), from the moment it has a machine until it is deleted. A volume's owner counts as a payer, so one who keeps only volumes is billed too. Deleted rows are forgotten after 30 days.

**In the SDKs and the MCP server:**

- JavaScript: `sandboxes.volumes.create(name, {sizeGb})`, `.list()`, `.get(name)`, `.delete(name)`; `create({volumes: {"/data": "my-project"}})`; `sandbox.data.volumes`.
- Python: `create_volume(name, size_gb=)`, `volumes()`, `volume(name)`, `delete_volume(name)` and `Volume`, sync and async; `create(volumes={"/data": "my-project"})`; `Sandbox.volumes`.
- MCP: `sandbox_volumes` lists the person's volumes and `sandbox_create_volume` makes one; `sandbox_create` takes `volumes`. An agent can't delete a volume: the person does that on the dashboard.
- The dashboard's Sandboxes page has "Volumes": the list, with the sandbox that has each one, a new volume (name and size), and delete. A sandbox's row shows its volumes.

## What it doesn't do

- **A volume lives on one machine only.** It isn't copied anywhere else yet, so a machine that dies or is removed takes its volumes with it. Copies off the machine come next (0067).
- **Its sandboxes wait for its machine.** A sandbox with a volume can't run elsewhere when that machine is offline or full.
- **One sandbox at a time,** and no read-only sharing.
- **No resizing, no copies of a volume, no downloading one whole.** Its files come out one by one through the files API.
- **The size is checked when it is made, not kept.** The machine needs room for the whole size then, but the file is sparse and grows as it is written, so a machine whose lab store fills up can still refuse a volume's writes later.
- **Lab VMs** (machines with `vm`) don't get volumes; only sandboxes do.

## Measured

Unit tests, run by CI: `internal/cp/sandboxvolumes_test.go`, `internal/agent/sandboxvolumes_test.go`, `internal/labguest/sandbox_volumes_test.go` and `sandbox_volumes_linux_test.go`, `internal/microvm/microvm_test.go`; the SDKs' fakes and tests. The guest's checks and its mount request were also run on Windows, outside the package's Linux-only parts.

- **Control plane:** paths that pass and fail; then with Postgres: making volumes (names, sizes, a second by one name, 10 at most, 50 GB at most), a sandbox with a volume when no machine keeps volumes (503), placement on the one machine with room and volume support, the spec it gets (`new`, slots, paths), billing it, its first ready report making it `ready`, a second sandbox while the first has it (409), its machine offline (503), the next sandbox going to the same machine, two volumes on two machines (409), deleting it in use (409) and after, the machine told it is gone, and the dashboard's list and delete.
- **Agent:** spare disks in the template's first boot and in its key; each slot's file (the volume's or a spare); a second session waiting for the first to let a volume go; a missing file, a bad id; removing deleted volumes but not ones in use or not listed; what volumes take on the store.
- **Guest:** volumes checked (slots, paths, sizes, duplicates); its ping says it mounts volumes; the request sent; waiting for a disk's size.
- **Firecracker's API:** `PATCH /drives/volN` sent with the drive's file.

Not yet tried on a real Firecracker machine. The parts to try first are the disk swap after a restore (that Firecracker opens the new file, and the guest sees its size) and the disk order (`vdb`, `vdc`).

## Not yet

- **Copies off the machine,** and a sandbox with volumes starting on another machine when its own is gone (0067).
- **Sharing a volume read-only** with many sandboxes, and volumes an organization shares.
- **Resizing** a volume, and **copies** (snapshots) of one.
