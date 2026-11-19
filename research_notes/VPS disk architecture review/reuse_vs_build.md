# Reuse vs build: existing "local fast disk + durable remote copy" projects for the Meshly VPS disk

Scope: projects to reuse instead of building the planned Go NBD agent (local image + ordered log, batches cut at guest flushes, hub applies only complete batches, dirty-block bitmap after a log cap, generation fencing). Repo metadata (stars, licence, language, last push) was read from the GitHub REST API on 2026-11-10 unless another source is given. Topics already covered in `research_notes/VPS disk replication architecture/*` (DRBD protocols, Longhorn latency, Ceph rbd-mirror, ZFS/zrepl) are summarised briefly and not re-researched.

## Q1. Log-structured / object-storage-backed virtual disks: what exists, is it open, and how mature?

### Takeaway
Many projects now do "NBD server, writes land on local disk, dirty data goes to object storage later, metadata/manifest in the bucket". The production-grade ones (Fly SBD, Replit margarine, Modal ImageFS-blk) are closed. The open ones are either AGPL Rust (ZeroFS, GlideFS), AGPL Go (Viperblock), young hobby code (epochnbd, MIT Go), or abandoned/unlicensed (lab47/lsvd, asch/dis). E2B's Apache-2.0 Go infra has production NBD code but only snapshots on pause; it does not replicate continuously. Nothing open source matches our needs (laptop WAN uplink, ordered and flush-consistent continuous shipping, a hub that applies only complete batches, generation fencing, a permissive licence, Go) closely enough to adopt whole.

### Cited Findings

**Fly.io Sprites Block Device (SBD), closed**
- SBD "takes a bucket and presents it to the Linux kernel as a block device, over NBD". A daemon, `sbd serve`, "answers the kernel's block reads and writes from its own local cache, uploads dirty blocks to object storage in the background, and flushes on demand". The metadata lives in the bucket beside the blocks. A checkpoint is "a block snapshot of the whole volume, with a version number". — [Fly blog: SBD](https://fly.io/blog/sprites-block-device/)
- It is fail-stop: "SBD checks every block it reads back from object storage against what it wrote. If SBD itself dies, the whole Sprite restarts." — [Fly blog: SBD](https://fly.io/blog/sprites-block-device/)
- Why it replaced their hacked JuiceFS: chunks, a SQLite metadata DB (Litestream) and `checkpoints.db` were "each made durable separately, so each one could be right while the others were wrong". — [Fly blog: SBD](https://fly.io/blog/sprites-block-device/); earlier design in [Fly: Design & Implementation of Sprites](https://fly.io/blog/design-and-implementation/)
- SBD is "in early access" and opt-in per organization. — [Fly Sprites page](https://fly.io/sprites/)
- A secondary write-up says the post "does not describe the layout: how big a block is, how the map is stored, or how a write of blocks and map is made atomic". — [HastCode on SBD, 2026-10-28](https://hastcode.com/infrastructure-cloud/fly-io-sbd/)
- I found no public SBD source repository (see Gaps).

**Fly's 2023 LSVD experiment and lab47/lsvd (Go)**
- In 2023 Fly shipped an experimental "bottomless S3-backed volume" built on LSVD research. It was "not ready for production use", needed "2 MiB of memory per GiB of disk", and did not GC overwritten data. The objects are sequential write logs with a 12 KiB header of 1,024 (offset, length) entries. Stopping replay between objects gives a valid snapshot; stopping mid-object does not, because writes are merged within an object. — [Fly community: Bottomless S3-backed volumes](https://community.fly.io/t/bottomless-s3-backed-volumes/15648)
- lab47/lsvd: Go, "Status: Alpha", NBD export, LZ4 compression on top of the paper's design. 36 stars, last push 2024-09-24, main contributor evanphx. — [lab47/lsvd](https://github.com/lab47/lsvd); GitHub API reports no licence, and `raw.githubusercontent.com/lab47/lsvd/main/LICENSE` returns 404.
- The same author (evanphx) later replaced the LSVD/NBD subsystem in Miren's runtime. The new "Universal mode" uses loop devices on raw/qcow2 images, plus an "accelerator mode with LBD log-structured writes and cloud segment upload/download/replay" and a LogWatcher that uploads completed log segments (PR #639, March 2026). — [mirendev/runtime PR #639](https://github.com/mirendev/runtime/pull/639). mirendev/runtime is Apache-2.0, Go, 120 stars, pushed 2026-11-09 (GitHub API).

**LSVD paper / asch/dis (reference implementation)**
- LSVD logs writes plus metadata in the local SSD cache. Batches become objects "where the object name identifies the order in the storage log". It "recovers all committed writes … in the case of a client crash" and "guarantees prefix consistency in the case where the local cache is lost". — [LSVD EuroSys'22 PDF](https://www.ugurkaynar.com/publications/lsvd-eurosys22.pdf)
- Results: 0.25 backend I/Os per 16 KB client write versus 6 for Ceph RBD. 50,000 IOPS with backend disks ~10% busy versus ~12-13k IOPS for RBD. Up to 4x bcache on sync-heavy workloads. Write amplification 1.046-1.75. Writeback over 600 MB/s. Async replication of a volume by copying objects (§4.8). — [LSVD PDF](https://www.ugurkaynar.com/publications/lsvd-eurosys22.pdf); "order-preserving" cache and backend — [ACM abstract](https://dl.acm.org/doi/10.1145/3492321.3524271)
- asch/dis is the code: a Go user-space part plus a device-mapper kernel module. It needs "Linux Kernel 5.0.0 + Headers (Newer kernels not supported.)". — [asch/dis](https://github.com/asch/dis). GPL-2.0, 81 stars, last push 2022-03-14 (GitHub API).

**Replit margarine, closed (Rust)**
- Replit "needed to build something ourselves. That service we called margarine … we wrote it in Rust". The disk is sliced into 16 MiB blocks fetched whole from GCS and cached on local scratch disk and in memory. — [Replit: Storage next generation (2023)](https://frontier.replit.com/replit-storage-the-next-generation/)
- Consistency trick: they ended up "completely ignoring the kernel's flush / FUA requests" and instead detect btrfs superblock-write commit sequences. On each commit they persist new blocks (UUID per clean-to-dirty transition) plus a manifest. This couples margarine to btrfs. — [Replit blog](https://frontier.replit.com/replit-storage-the-next-generation/)
- Margarine runs on dedicated servers, so the VM host talks NBD over the network to it (three tiers). A 4 KB write can become a 16 MB GCS write. — [Tiger Data on Replit storage](https://www.tigerdata.com/blog/lessons-replit-tiger-data-storage-agentic-experimentation)

**E2B infra, open source (Go, Apache-2.0)**
- Licence is Apache-2.0 — [e2b-dev/infra LICENSE](https://raw.githubusercontent.com/e2b-dev/infra/main/LICENSE).
- Copy-on-write rootfs: the template rootfs stays read-only. Writes go to a per-sandbox COW cache that an in-process userspace NBD server exposes to Firecracker. "On pause, the dirty blocks are exported as a diff." The device attaches via NBD netlink (serialized node-wide) or, behind a flag, via ioctl. — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)
- Pause diffs memory and rootfs against the template, caches locally, and "uploads asynchronously to object storage (with a retry budget)". Objects are keyed by build ID (`rootfs.ext4`, `memfile`, `.header` index). — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)
- A deferred rootfs export reflinks the COW cache in the background. The upload "gates header publish on the seal so storage cannot get a header without a body". — [E2B PR #3320](https://github.com/e2b-dev/infra/pull/3320)
- Storage layer: GCS/S3 (AWS SDK v2) providers, 4 MB chunked read-through cache with async writeback, Header/BuildMap block mapping with merge and normalize, NBD `ioTimeout` 90 s and `deadconnTimeout` 30 s. — [DeepWiki summary of e2b-dev/infra storage](https://deepwiki.com/e2b-dev/infra/3.5-storage-layer-and-caching) (secondary, AI-generated index of the repo; file paths cited there)

**Modal, closed**
- Modal's VM sandboxes are built on Cloud Hypervisor. — [Modal: VM Sandboxes](https://modal.com/blog/vm-sandboxes-agent-computers)
- ImageFS-blk is a host daemon behind virtio-blk. "On write: we persist the blocks to the sparse file and mark them as dirty in a bitmap", and snapshots consult it. bun install went from 12.5 s to 1.07 s. — [Modal: Building fast filesystems for VMs (2026-10-16)](https://modal.com/blog/vm-sandbox-filesystem)

**ZeroFS (Rust, AGPL-3.0 + commercial)**
- Serves S3 buckets as NFS/9P/NBD. File contents are split into 32 KiB extents, compressed (zstd/lz4), encrypted (XChaCha20-Poly1305) and packed into immutable segments of up to 256 MiB. Metadata lives in an LSM tree (SlateDB) on the same store. "FLUSH and FUA replies return only after data is durable", and "a FLUSH on any connection covers all connections". Optional leader/standby HA over the same bucket. — [Barre/ZeroFS README](https://github.com/Barre/ZeroFS)
- Recommended client settings: `-timeout 600 for S3 latency`. — [ZeroFS README](https://github.com/Barre/ZeroFS)
- Maturity: first stable v1.0.0 on 2026-01-13; v2.3.6 on 27 Oct (2026). v0.15.0 broke the storage format (migrate via dd). — [ZeroFS releases](https://github.com/barre/zerofs/releases); [v1.0.0](https://github.com/Barre/ZeroFS/releases/tag/v1.0.0); [v0.15.0](https://github.com/Barre/ZeroFS/releases/tag/v0.15.0). 3,178 stars, pushed 2026-11-06 (GitHub API).
- Licence: "Dual-licensed under the GNU AGPL v3 … and a commercial license". — [ZeroFS README](https://github.com/Barre/ZeroFS)
- The author's own Postgres demo runs PostgreSQL → ZFS → NBD → ZeroFS → S3 and relies on ZFS ARC/L2ARC for latency. — [pgsql-general post, 2025-07](https://postgrespro.com/list/id/a9fe5ddb-9685-4139-bc1f-88161a7a4da3@app.fastmail.com)

**SlateDB (Rust, Apache-2.0)**
- An embedded LSM that writes everything to object storage. Writes return a handle; `await_durable()` waits for durability. Releases come roughly every 2 months, with storage-format compatibility only between adjacent versions and no API-compatibility guarantee. — [slatedb/slatedb](https://github.com/slatedb/slatedb/)
- Expected write latency 50-100 ms on S3 Standard/GCS/Azure, 5-20 ms on MinIO. — [SlateDB tuning](https://slatedb.io/docs/operations/tuning/)
- Fencing: each Db instance gets a u64 epoch when fencing the manifest. It fences the WAL by writing an empty "Fencing WAL File" to the next WAL ID with `If-None-Match`, so older writers fail on their next write. Rows from older epochs are replayed before serving. — [SlateDB RFC-0030 pluggable WAL](https://slatedb.io/rfcs/0030-pluggable-wal/); [docs.rs WriterInit](https://docs.rs/slatedb/latest/slatedb/wal/trait.WriterInit.html)
- v0.18.1 on 07 Nov (2026), including "Validate writer ownership after WAL replay". Uniffi bindings are being expanded. — [SlateDB releases](https://github.com/slatedb/slatedb/releases). 3,633 stars (GitHub API).

**GlideFS (Rust, AGPL-3.0)**
- NBD or ublk server. Writes `pwrite()` to local SSD (~5 µs) and are synced to S3 asynchronously as zstd, content-addressed packs. Cache misses take 50-300 ms and are BLAKE3-verified. Forks and snapshots are manifest operations. HTTP API: `drain`, `snapshot` (returns sequence + manifest ETag), `promote`. — [beyondoss/glidefs](https://github.com/beyondoss/glidefs)
- Durability: "Writes are durable on local SSD immediately. They are **not** in S3 until flushed. Local disk loss before flush = data loss for unflushed blocks." The authors advise putting database WAL on a separate non-GlideFS volume. — [GlideFS README](https://github.com/beyondoss/glidefs)
- Maturity: created 2026-02-03, 9 stars, 148 of ~155 commits from one author, AGPL-3.0, pushed 2026-11-07. — [GlideFS repo page](https://github.com/beyondoss/glidefs); GitHub API

**Viperblock (Go, AGPL-3.0)**
- "WAL-backed durability: writes are acknowledged from memory, flushed to a write-ahead log on fast local storage, then consolidated into 4 MB chunks on the backend". 16 WAL shards, extent map, snapshots and clones, S3 backend. Served to QEMU/KVM via an nbdkit plugin (`nbdkit-viperblock-plugin.so`). It is the "EBS backend for Spinifex" from Mulga Defense Corporation. — [mulgadc/viperblock](https://github.com/mulgadc/viperblock/)
- 14 stars, AGPL-3.0, pushed 2026-11-09 (GitHub API).

**epochnbd (Go, MIT)**
- Pure Go (`CGO_ENABLED=0`) NBD engine: sparse local `cache.img`, CRC32 WAL, and persisted present/dirty bitmaps. Dirty chunks upload as immutable epoch-tagged objects, and `manifest.json` advances by CAS (GCS `ifGenerationMatch`) "only after every dirty chunk in the epoch succeeds". The manifest also holds a single-writer `lease_holder`. Two flush modes: `local-wal` (default; fsync is local only) and `cloud-strict` (each flush uploads a WAL segment before acking). — [c789a123/epochnbd](https://github.com/c789a123/epochnbd)
- Backends: GCS, Google Drive and local are "Production"; `s3://` is an "Interface stub (roadmap)". — [epochnbd README](https://github.com/c789a123/epochnbd)
- Maturity: the README says "Experimental Hobby Project … developed with Gemini Argon". Created 2026-11-01, 0 stars, 12 commits, MIT. — [epochnbd](https://github.com/c789a123/epochnbd). The GitHub REST API returned "Not Found" for this repo on 2026-11-10 while the web page was readable, so it may have been made private or renamed.

**JuiceFS, s3backer, SeaweedFS, Neon (adjacent)**
- JuiceFS: Go, Apache-2.0, 14,713 stars, pushed 2026-11-09 (GitHub API: [juicedata/juicefs](https://github.com/juicedata/juicefs)). It is a filesystem with a separate metadata engine, which is the arrangement Fly abandoned for disks ([Fly blog: SBD](https://fly.io/blog/sprites-block-device/)).
- s3backer: C, GPL with an OpenSSL linking exception ([COPYING](https://raw.githubusercontent.com/archiecobbs/s3backer/master/COPYING)), 621 stars, last push 2025-11-22 (GitHub API).
- s3blkdev: an NBD-to-S3 gateway with a local LRU chunk cache and daily or weekly cache sync to S3. — [s3blkdev](https://ogris.de/s3blkdev/)
- SeaweedFS (Go, Apache-2.0, 35,990 stars) and Neon (Rust, Apache-2.0, 23,313 stars) are active (GitHub API). I found no source showing either offering a general VM block device with local write-back (see Gaps).

### Inferences
- **epochnbd and Viperblock are almost exactly our planned design.** epochnbd has the WAL, sparse image, dirty bitmap, epoch manifest committed by CAS, and a lease. Viperblock has the local WAL and chunk consolidation to S3. Both are useful design references. Neither should be a dependency: epochnbd is days old, AI-written, has no S3 backend and no users; Viperblock is AGPL, has 14 stars and is cgo/nbdkit-based.
- **What none of the open projects does is our core problem.** None has a hub that applies only complete, flush-delimited batches in order while the provider is on a 5-30 Mbps uplink with long outages. epochnbd's "epoch" (dirty-chunk snapshot every 5 s idle / 32 MiB) is the closest. Its consistency comes from snapshotting the whole dirty set at a point in time. It does not ship an ordered log, so after a cache loss it rolls back to the last committed epoch. That is the bitmap-mode behaviour of our plan, not the log mode.
- **ZeroFS's FLUSH semantics are wrong for the provider side.** Every guest fsync would wait for an S3-durable write over a 50-310 ms, 5-30 Mbps link, which is the "phoning the safe for every line" failure in our earlier report. As a hub backend it is possible: the hub writes applied batches into a ZeroFS NBD device or file. But it adds an AGPL Rust process, a SlateDB format that changes across versions, and a second log-structured layer under our own batch log. Plain immutable batch objects plus a CAS manifest, LSVD-style, are simpler.
- **AGPL implications.** Running unmodified ZeroFS, GlideFS or Viperblock as separate processes is generally compatible with a proprietary control plane. Modifying them and offering them as a network service triggers source-release obligations. This is a legal judgment and should be checked with counsel. It is not sourced here.
- **Replit's lesson argues against relying on FLUSH/FUA alone.** Replit's chaos testing led them to detect filesystem commits instead. Our plan cuts batches at flushes. That is correct for ext4 with barriers, but it needs its own crash/chaos testing.
- **Fly's lesson argues for one source of truth.** Keep the batch log and the manifest in the same durable store and order uploads so the manifest never points at missing data. E2B's "header never before body" gating is the same rule.

### Gaps
- No public source repository for Fly SBD was found. The blog and product pages describe it but never mention open-sourcing it, and no repo turned up in searches. Treat it as closed.
- Margarine and ImageFS-blk appear closed. The Replit and Modal blogs describe them but link no code.
- No published benchmarks were found for GlideFS, Viperblock or epochnbd beyond README claims (5 µs local write, for example).
- I did not verify whether SlateDB has official Go bindings. Uniffi bindings exist, but the release notes did not show the language list.
- No source was found on SeaweedFS or Neon offering a VM block device with local write-back. Neon's pageserver serves Postgres pages, not arbitrary blocks (general knowledge, not verified this session).

## Q2. Block replication stacks (Longhorn v2, Mayastor, LINSTOR/DRBD, Ceph rbd-mirror, zrepl/ZFS, btrfs send)

### Takeaway
All of these assume a LAN cluster, need modules our WSL2 kernel lacks (DRBD, ZFS), or are periodic snapshot shippers. None gives "ordered, async, flush-consistent shipping from one laptop to a hub over a slow uplink" without heavy infrastructure. Reuse the ideas, not the stacks.

### Cited Findings
- Longhorn: "the latency of a write is currently always determined by the slowest replica" (synchronous replicas). — [Longhorn issue #13776](https://github.com/longhorn/longhorn/issues/13776) (from prior notes)
- The Longhorn V2 (SPDK) data engine is listed as "General Availability" in the 1.12.x important notes, with known 1.12.1 limitations: ARM64 stuck I/O, and no live upgrade of V2 volumes between patch releases. — [Longhorn 1.12.2 important notes](https://longhorn.io/docs/1.12.2/important-notes/). Older SUSE docs (1.9) still call it experimental. — [SUSE Longhorn V2 docs](https://documentation.suse.com/external-tree/en-us/cloudnative/virtualization/v1.9/en/storage/longhorn-v2-data-engine.html)
- Mayastor (Rust, Apache-2.0, pushed 2026-11-09) and LINSTOR server (Java, GPL-3.0, pushed 2026-10-21) are active. — GitHub API: [openebs/mayastor](https://github.com/openebs/mayastor), [LINBIT/linstor-server](https://github.com/LINBIT/linstor-server)
- DRBD protocol A acks on local write. DRBD Proxy, which buffers protocol A over WAN links, "is not published under an open source license". — [DRBD 9 User Guide](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/) (from prior notes)
- Ceph journal mirroring: "expect write latencies to nearly double". Snapshot mirroring gives RPO equal to the schedule interval, and a full delta must sync before failover. — [Ceph RBD mirroring docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/) (from prior notes)
- zrepl: Go, MIT, 1,163 stars, last push 2026-05-19 (GitHub API: [zrepl/zrepl](https://github.com/zrepl/zrepl)). It handles resumable incremental sends and the snapshot interval sets the RPO. — [zrepl docs](https://zrepl.github.io/configuration/snapshotting.html) (from prior notes)

### Inferences
- zrepl is the most reusable Go code in this group (transport, resume, pruning), but it is ZFS-specific. ZFS is absent from the stock WSL2 kernel, per the task brief. Its activity has also slowed: no push since May 2026.
- Longhorn V2 reaching GA does not change the fit. Replicas stay synchronous, and SPDK needs hugepages and dedicated cores, which is wrong for volunteer laptops.

### Gaps
- No vendor guidance was found on maximum inter-replica latency for Longhorn V2 or Mayastor.

## Q3. Hypervisor-level options: does QEMU (or vhost-user-blk) give us mirroring "for free"?

### Takeaway
QEMU's block layer gives us dirty bitmaps (persistent in qcow2), point-in-time incremental "push" backups to an NBD target, and drive-mirror. Its synchronous mirror mode costs a WAN round trip per write. Its background mode, and the incremental backups, are periodic or unordered rather than a flush-ordered log. So QEMU would hand us our bitmap/catch-up mode, not our log mode. A middle path keeps Firecracker or Cloud Hypervisor and puts a vhost-user-blk backend, possibly QEMU's, under the guest. Cloud Hypervisor supports vhost-user-blk well; in Firecracker it is a developer preview without snapshot support.

### Cited Findings
- Mirror sync modes are `top`, `full`, `none`, `incremental`/`bitmap`. Copy modes: `background`, and `write-blocking`, where data written to the source is written "(synchronously) to the target as well". Mirror options include `speed` and `buf-size`. — [QEMU storage-daemon QMP reference](https://www.qemu.org/docs/master/interop/qemu-storage-daemon-qmp-ref.html)
- Documented live-migration recipe: `drive-mirror … target=nbd:…, sync=top, mode=existing`. — [QEMU live block operations](https://www.qemu.org/docs/master/interop/live-block-operations.html)
- Dirty bitmaps "are not enabled by default". In the push model, `blockdev-backup` copies blocks changed since the last backup. "The backup's 'point in time' is when the backup starts". Writes made during the backup are re-added to the bitmap for the next run. — [QEMU dirty bitmaps & incremental backup](https://www.qemu.org/docs/master/interop/bitmaps.html)
- `qemu-nbd --bitmap` and qemu-storage-daemon NBD exports expose a bitmap as the `qemu:dirty-bitmap:NAME` meta-context, so an external client can pull only changed blocks. — [qemu-nbd docs](https://www.qemu.org/docs/master/tools/qemu-nbd.html); [qemu-storage-daemon docs](https://www.qemu.org/docs/master/tools/qemu-storage-daemon.html)
- Firecracker vhost-user-blk is in "developer preview". Guest memory must be a shared memfd, and "page faults to a shared memory mapping take significantly longer (up to 24% in our testing)". The backend loses the host page cache. Listed backends include QEMU, Cloud Hypervisor, crosvm and SPDK. — [Firecracker block-vhost-user.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/api_requests/block-vhost-user.md)
- A 2026 PoC for a generic vhost-user device in Firecracker has snapshotting "stubbed out (returns error), consistent with vhost-user block". — [Firecracker issue #5687](https://github.com/firecracker-microvm/firecracker/issues/5687)
- Cloud Hypervisor added vhost-user-blk in v0.3.0 (2019) with a Rust vhost-user-blk daemon. — [CH v0.3.0](https://github.com/cloud-hypervisor/cloud-hypervisor/releases/tag/v0.3.0); [CH issue #130](https://github.com/cloud-hypervisor/cloud-hypervisor/issues/130); [CH vhost-user-blk doc](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/vhost-user-blk-testing.md). CH is Apache-2.0 (LICENSES dir) and pushed 2026-11-09.
- E2B and Modal both keep Firecracker or CH and put their own block daemon underneath, via NBD for E2B and virtio-blk for Modal, rather than switching to QEMU. — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md); [Modal blog](https://modal.com/blog/vm-sandbox-filesystem)

### Inferences
- **What "free" QEMU would actually give.** (a) `write-blocking` mirror to an NBD target at the hub gives RPO 0 at WAN RTT per write; this is rejected in the earlier reports. (b) A `background` mirror is async but copies dirty regions in bitmap order, so the hub image is not crash-consistent until the job converges. That is fine for moving a VPS, not for disaster recovery. (c) Frequent `blockdev-backup sync=bitmap` to a new hub target gives point-in-time-consistent deltas. That equals snapshot shipping with an RPO of the backup interval, which is our bitmap mode. None of these is an ordered, flush-delimited log. We would still write the hub "apply only complete batches" logic and fencing.
- **Costs of switching VMM to QEMU.** It means a larger attack surface and a heavier per-VM footprint, and it gives up Firecracker or CH snapshot/restore tooling we may already depend on. These are general considerations, not measured here.
- **Cheaper middle path.** Run `qemu-storage-daemon` as the disk backend for Cloud Hypervisor via vhost-user-blk, or export it over NBD to the kernel and hand `/dev/nbdX` to Firecracker as E2B does. That gives QEMU's bitmaps and backup jobs without changing the VMM. I did not verify this session that qemu-storage-daemon offers a vhost-user-blk export type; Firecracker's doc lists a "Qemu backend" for vhost-user-blk.
- **Firecracker vhost-user-blk is not production-ready for us** (preview, no snapshots, slower page faults). If we want vhost-user rather than NBD, Cloud Hypervisor is the safer VMM.

### Gaps
- No measurements were found of QEMU blockdev-backup or mirror over residential 5-30 Mbps links.
- I did not confirm whether the mirror job's background mode preserves any write ordering at the target.

## Q4. Libraries for building our own (Go first)

### Takeaway
For the NBD server, fork either pojntfx/go-nbd (Apache-2.0, small, unmaintained since mid-2024) or E2B's in-repo NBD/block packages (Apache-2.0, production, actively maintained but entangled with E2B's codebase). r3map has useful push/pull and migration ideas. Go ublk libraries are toys, and ublk is absent from the stock WSL2 kernel anyway.

### Cited Findings
- go-nbd: "lean NBD server and client library supporting the baseline protocol", pure Go, no cgo. Backends implement `ReadAt`, `WriteAt`, `Size` and `Sync`. It implements only the "fixed newstyle" handshake, and its `Handle` function is transport-independent. — [pojntfx/go-nbd](https://github.com/pojntfx/go-nbd); [author's thesis notes](https://pojntfx.github.io/networked-linux-memsync/notes.slides.html). Apache-2.0, 408 stars, last push 2024-07-30 (GitHub API).
- r3map: managed mounts with "background pull and push" for high-latency networks, and a two-phase migration protocol (seeder/leecher) to minimise downtime. Claims up to 3 GB/s and ~100 µs latency on a desktop. Built on go-nbd. — [pojntfx/r3map](https://github.com/pojntfx/r3map/). Apache-2.0, 108 stars, last push 2024-08-16 (GitHub API).
- E2B's orchestrator contains a userspace NBD server, a device pool, netlink/ioctl attach, 90 s/30 s timeouts, a chunked cache, and GCS/S3 multipart uploaders with retry and jitter. — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md); [DeepWiki E2B storage](https://deepwiki.com/e2b-dev/infra/3.5-storage-layer-and-caching)
- GlideFS creates `/dev/nbdN` via generic netlink with an internal socketpair, so no external `nbd-client` is needed. This is a pattern worth copying. — [GlideFS README](https://github.com/beyondoss/glidefs)
- Go ublk libraries found: semistrict/go-ublk (0 stars, MIT), Kampadais/GoUblksrv (1 star), binwiederhier/blkmap (1 star). — GitHub search API, 2026-11-10. ublksrv (C++, MIT) is the reference — [ublk-org/ublksrv](https://github.com/ublk-org/ublksrv).

### Inferences
- go-nbd advertises only "the baseline protocol". Our design depends on NBD_CMD_FLUSH, and ideally FUA, multi-connection and TRIM, so check its FLUSH/FUA handling before forking. If it lacks them, adding them is a few hundred lines; the protocol is small.
- E2B's code is the best production reference for kernel NBD attach and timeouts on Firecracker hosts. Lifting packages out of a monorepo costs real untangling effort. Apache-2.0 allows copying with attribution.
- For compression (zstd for batches) and S3, the obvious choices are klauspost/compress and the AWS SDK v2 or minio-go. E2B uses AWS SDK v2. Licences and versions were not verified this session.

### Gaps
- I did not inspect go-nbd's source for FLUSH, FUA, TRIM or multi-conn support.
- klauspost/compress and minio-go licence and maintenance status were not verified this session.

## Q5. Verdict: reuse what, build what, rough effort

### Takeaway
Build the core replication agent and hub apply logic ourselves in Go. No open project solves flush-ordered, async, fenced shipping from a laptop on a slow uplink, and the closest open ones are AGPL Rust, AGPL Go, or immature. Reuse aggressively at the edges: an NBD server library or E2B's NBD code, the LSVD/epochnbd object-and-manifest layout, SlateDB's epoch-fencing protocol as a design model, standard S3-compatible storage at the hub, and optionally QEMU's bitmap machinery via qemu-storage-daemon if we ever want it. Do not adopt ZeroFS on the provider side; its FLUSH waits for remote durability.

### Cited Findings
(Supporting facts are cited in Q1-Q4.) Key anchors:
- Production players built their own: Fly SBD, Replit margarine (Rust), Modal ImageFS-blk, E2B's in-process NBD COW. — [Fly](https://fly.io/blog/sprites-block-device/); [Replit](https://frontier.replit.com/replit-storage-the-next-generation/); [Modal](https://modal.com/blog/vm-sandbox-filesystem); [E2B](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)
- The open, permissively licensed Go pieces are go-nbd and r3map (Apache-2.0, quiet since 2024), E2B infra (Apache-2.0, active), epochnbd (MIT, a hobby project days old) and mirendev/runtime (Apache-2.0, has an "accelerator mode" that uploads log segments to the cloud). — sources in Q1/Q4

### Inferences
**Candidate ranking (best reuse value first)**
1. **E2B infra NBD/block packages (Apache-2.0, Go).** Reference for, or copy of, the kernel NBD attach, device pool, timeouts and S3/GCS upload with retries. High value, moderate extraction cost.
2. **pojntfx/go-nbd (Apache-2.0, Go).** Fork as the NBD protocol layer if E2B's is too entangled. Verify or add FLUSH/FUA.
3. **epochnbd (MIT, Go).** Read it as a near-match design: WAL, sparse cache, dirty bitmap, epoch manifest CAS, lease, local-wal vs cloud-strict modes. MIT permits copying fragments. Do not depend on it.
4. **SlateDB fencing protocol (Apache-2.0).** Copy the idea: a monotonically increasing epoch, fencing by conditional create (`If-None-Match`) of the next log object, and replaying the older epoch's tail before serving. This maps directly onto our generation numbers at the hub.
5. **LSVD paper and Fly's 2023 object format.** Hub layout: sequentially numbered immutable batch objects and a manifest. A volume is valid at any batch boundary, and asynchronous DR copies are object copies.
6. **mirendev/runtime "accelerator mode" (Apache-2.0, Go).** A newer, active Go codebase from the lab47/lsvd author that uploads completed log segments. Worth reading. I did not inspect it beyond the PR summary.
7. **ZeroFS or GlideFS (AGPL Rust).** Only as optional hub-side storage or benchmarks to compare against, not on providers.
8. **QEMU (qemu-storage-daemon).** A fallback for the bitmap/catch-up mode or for VPS moves (`blockdev-backup sync=bitmap`, NBD bitmap export). Not a replacement for the log mode.

**Must build ourselves**
- The ordered local log with batch cut at FLUSH, and the log-cap switch to a dirty bitmap with a consistent re-snapshot.
- The upload scheduler on a slow, shared uplink: rate limiting, resume, zstd.
- Hub batch apply (all-or-nothing, in order), the manifest, and generation fencing.
- Catch-up, resync, rejoin and "old laptop returns" handling.
- Crash and chaos tests (kill -9 mid-batch, power loss, link flaps) of the kind Replit relied on.

**Rough effort, assuming 2-3 Go engineers and an inference-only estimate**
| Piece | Effort |
|---|---|
| NBD server, from fork or E2B code: FLUSH/FUA, netlink attach, timeouts | 2-3 engineer-weeks |
| Local ordered log + image + crash recovery | 3-4 weeks |
| Batch upload pipeline: zstd, resume, rate limit | 2-3 weeks |
| Hub apply + manifest + generation fencing | 3-4 weeks |
| Bitmap mode + resync | 2-3 weeks |
| Chaos/crash test harness and fixing what it finds | 4-6 weeks |
| **MVP total** | **~4-6 calendar months for 2 engineers** |

Adopting any existing engine would not remove the hub apply, fencing and WAN-scheduling work, which is where most of the risk lies. It would add a Rust/AGPL dependency or immature code.

### Gaps
- Effort figures are judgment calls, not drawn from any source.
- No source compared these projects head-to-head on a WAN or residential uplink. All published numbers (LSVD, GlideFS, ZeroFS) are datacenter or local-object-store measurements.
- Whether Fly or Replit would open-source SBD or margarine is unknown.
