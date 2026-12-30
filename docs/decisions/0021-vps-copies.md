# 0021. VPS copies: a sealed copy of each disk every minute, and a restart elsewhere when its machine is gone

Status: Accepted · 2026-11-16 · Builds on [0020](0020-vps-first-version.md) · Moving and leftovers changed by [0023](0023-vps-stays-put-newest-disk-wins.md)

## Problem

In [0020](0020-vps-first-version.md) a VPS's disk lives only on its machine. Volunteers' laptops sleep, lose power, lose their internet and leave the platform: when that happens the VPS is unreachable for as long as the machine is away, and gone for good if the machine never comes back. People need their files to outlive one machine, without a provider's slow home upload (5–30 Mbps, 50–310 ms to a region) slowing the VPS down, and without an old machine that comes back ever overwriting newer work.

The research is in `reports/VPS disk replication architecture.md`, `reports/VPS disk replication slow internet.md` and `reports/VPS disk architecture review.md` (notes in `research_notes/`).

## Options

| Option | Good | Problem |
|---|---|---|
| Disk on a central server, CPU and RAM on the provider (network block device) | One copy, always current | Every disk read and write crosses a home connection: 60–310 ms per write, and the VPS stops when the link does |
| Every write logged and streamed (our own write log, DRBD, NBD mirroring) | Loses seconds, not minutes | A log that grows without limit on slow links, a block-device layer in the hot path, and a lot of code to get right |
| Copies to two or more other providers (erasure coding across volunteers) | No central storage bill | Volunteers are the least reliable place to keep the only copy; repair traffic on home links |
| **A snapshot every minute or so, sending only what changed, to object storage** | The VPS runs at local disk speed; a slow link only makes copies older; plain S3 is cheap and lasts | Up to about a minute of changes can be lost when a machine dies; needs a filesystem that can clone |

## Decision

1. **Each VPS has its own disk image** (`vpsdisk`): an ext4 image of 10, 20 or 40 GB (`disk_gb` at create), mounted on its machine and used as the container's root (`podman create --rootfs`). This is also the disk quota that 0020 lacked.
2. **The images live in a store that can clone** (reflink): XFS made with `reflink=1`. When the agent's state folder isn't on such a filesystem (WSL, most laptops), the agent makes one inside a sparse file, `vps-store.xfs` (`-vps-store-gb`, default 200), and loop-mounts it. A machine without `mkfs.xfs` (xfsprogs) reports `vps_store: false` and gets no VPSs.
3. **A copy is a photo of the disk**: freeze the filesystem (FIFREEZE), clone the image (FICLONE, tens of milliseconds), thaw. The agent compares the new photo with the last one it sent (FIEMAP extents, then the bytes of 64 KiB blocks) and sends only the blocks that changed, in packs of up to 512 blocks, compressed (flate) and **sealed with AES-256-GCM** using the VPS's own key (bound to the VPS's id). The control plane makes the key, keeps it sealed with `SECRETS_KEY`, and hands it only to the machine that keeps the VPS. The object store sees sealed packs only.
4. **The control plane decides which copy counts** (`internal/cp/vpscopies.go`, endpoints in [the agent protocol](../../contracts/agent-protocol.md)). A copy is applied only if it builds on the newest one (`base`) and comes from the machine holding the VPS's current **generation**; anything else is refused with 409 (`fenced` or `base`). The check is a Postgres transaction, not an S3 feature, so any S3-compatible store works. A machine that lost its base sends a full copy, which starts a new chain.
5. **Where copies are kept**: `VPS_COPIES`, a folder (`file:///…`) or an S3-compatible bucket (`s3://bucket/prefix`, with endpoint, region and keys from the environment). Objects are `vps/<id>/<generation>/<copy>-<n>.pack`. Every 20 copies the control plane merges them into a checkpoint; packs no copy needs are deleted after 6 hours. Without `VPS_COPIES` (or without `SECRETS_KEY`) copies are off and VPSs behave exactly as in 0020.
6. **Copies are sent every minute** (`-vps-copy-every`), one VPS at a time, only while the machine is reachable and its owner shares. A slow link makes copies older; it never slows the VPS.
7. **Moving.** When a VPS's machine has been offline longer than its `move_after_min` (default 5, 0 = wait for the machine, owner's setting) and it has a copy, the control plane raises its generation and places it on another machine, which restores the newest copy and goes on from it, sending changes only. The owner can also press **Move now**. A machine that leaves the platform loses no VPS that has a copy.
8. **Fencing on the old machine.** An agent that hasn't reached the control plane for 60 s pauses its VPSs, so a machine cut off from the platform stops changing a disk that may be about to move. Since [0051](0051-vps-fence-keeper.md) a fence keeper outside the agent does the same when the agent itself is gone, and an agent that starts after over 60 s without an answer keeps its VPSs paused until the control plane answers. When the old machine comes back, its copies are refused, its VPS is stopped, and its disk is kept for 7 days (`vps_leftovers`) in case its owner needs the changes that never reached a copy, then removed through `vps_remove`.

## Why

It keeps the VPS at local disk speed, which is what people feel every second, and puts the network on the side where slowness only costs freshness. It uses things that already exist and are well tested (XFS reflink, filesystem freeze, S3) instead of a block layer of our own in the write path. The fencing lives in the database we already trust for placement.

## What it costs

- **Up to about a minute of changes** (plus the time to send them) can be lost when a machine dies. Programs restart on the new machine; open sessions end.
- **ext4 rewrites its superblock on every freeze and thaw**, so an idle VPS still sends one tiny pack per interval: about 1,440 PUTs a day per VPS. At S3's price per PUT that is cents per VPS per month; a bigger interval for idle VPSs is a later improvement.
- **Providers need xfsprogs**, and the desktop app's WSL image needs it too.
- **The provider can still read a running VPS** (same as 0020): the copy's encryption protects it in storage and in transit, not from the machine it runs on.
- A restore downloads the whole used disk on the new machine before it starts; big disks take minutes.
- Two agents on one host (the dev stack) share Podman, so a restore there clashes with the old container's name until it is removed.
