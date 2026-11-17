# How sandbox and microVM platforms store, snapshot, move and lazy-load VM disks and memory

Context for the reader: we are designing a "community cloud" VPS. CPU and RAM run on volunteer laptops behind home NAT, with about 10-50 Mbps upload, 50-300 Mbps download and 20-80 ms RTT, and these hosts can vanish at any time. The authoritative disk must live centrally. We want local-disk speed, bounded data loss, and fast restart on another host. The stack is Go, Linux/WSL2, Podman, and possibly microVMs.

Research date: 2026-11-09. Every claim below has an inline source. Items marked "(recalled)" were not re-fetched in this session and should be checked before anyone relies on them.

---

## Q1. Firecracker and Cloud Hypervisor: snapshots, diff snapshots, UFFD lazy memory, disk options, dirty-block tracking, KVM/nested virt (WSL2, EC2, GCP/Azure)

### Takeaway
Neither Firecracker nor Cloud Hypervisor snapshots or tracks the disk. They snapshot memory, vCPU state and device state, then fsync the disk and leave it to you. Every production platform therefore adds its own block layer (NBD/ublk/virtio-blk backend) that keeps a dirty-block bitmap or COW overlay. Memory restore is lazy by mmap or userfaultfd and takes from a few ms to hundreds of ms. KVM is now available almost everywhere we care about: WSL2 on Windows 11 by default on x86, EC2 virtual instances since Feb 2026 on Intel 7th/8th-gen families, and bare metal.

### Cited Findings
**Firecracker snapshot semantics**
- Full snapshot = all guest memory + microVM state. Diff snapshot = device state + only the pages changed since the last snapshot. A diff is not resumable by itself and must be merged into the base with `snapshot-editor edit-memory rebase`. Diff snapshots are still in **developer preview**. — [Firecracker snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- Dirty pages: with `track_dirty_pages`, Firecracker uses KVM's dirty page log. Without it, it falls back to `mincore(2)`, which only works with swap off. Tracking costs CPU and "negates most of the benefits of huge pages". — [same](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- Memory backends on load:
  - `File` maps the memory file MAP_PRIVATE, so the kernel serves faults and writes are COW.
  - `Uffd` hands page faults to a user-space process over a Unix socket. Explicit 2M huge pages require Uffd.
  - [same](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- **Disk is NOT in the snapshot.** "Block device backing files are drained and fsync'd during snapshot creation". Backing up the disk is the user's job. Disk, TAP and vsock must exist at the same relative paths on the restoring host. — [same](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- **Portability limits matter a lot for volunteer hosts.**
  - Snapshots must resume on an "identical" software and hardware configuration. A snapshot from an m6i.metal cannot restore on an m5n.metal.
  - A 5.10 host kernel snapshot may restore on 6.1, but not the other way round.
  - Network connectivity after resume is not guaranteed, and open vsock connections are closed.
  - Cloned snapshots duplicate RNG and token state. VMGenID helps on Linux 5.18+ guests.
  - [same](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- Restore latency: the doc gives no numbers. It says latency is high under cgroups v1 and recommends v2. — [same](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- AWS measured Firecracker snapshot restore "as little as 4ms". Lambda microVM boot plus network setup is about 200 ms. — [Brooker et al., Restoring Uniqueness in MicroVM Snapshots (arXiv 2102.12892)](https://arxiv.org/html/2102.12892v1)
- (recalled) Firecracker's own marketing gives about 125 ms to user-space code, under 5 MiB memory overhead per microVM, and up to 150 microVMs/s per host. — [firecracker-microvm.github.io](https://firecracker-microvm.github.io/)

**Cloud Hypervisor snapshot/restore**
- A snapshot is `config.json`, `memory-ranges` (raw RAM; 4 GiB VM gives a 4,294,967,296-byte file) and `state.json` (about 218 KB). Disk images are not included and must be copied separately. — [cloud-hypervisor docs/snapshot_restore.md](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/snapshot_restore.md)
- `memory_restore_mode` has three values:
  - `copy` (default) loads all memory before restore finishes.
  - `ondemand` loads pages on first access through userfaultfd. It needs Linux 6.6+ for poisoning and `/dev/userfaultfd` access, and it rejects vhost-user, VFIO and vDPA devices.
  - `copyonwrite` maps the snapshot privately so many VMs can share page cache. It uses reflinks, which need XFS or btrfs.
  - [same](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/snapshot_restore.md)
- Cloud Hypervisor supports live migration (send-/receive-migration) and a VM Generation ID device that changes on every restore. With `preserve_source=on`, disk locks stay held, so "copy disks while paused first". — [same](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/snapshot_restore.md)
- Northflank uses Kata Containers with Cloud Hypervisor as its main microVM isolation, and Firecracker or gVisor where supported. — [Northflank vs Daytona (2026-09)](https://northflank.com/blog/northflank-vs-daytona)

**UFFD lazy memory in production**
- CodeSandbox handles Firecracker page faults with userfaultfd. Memory snapshots are split into 8 KiB chunks and compressed with lz4.
  - An 8 GiB Next.js VM snapshot compresses to 745 MiB (412 MiB with whole-file zstd, but whole-file decompression takes 4-10 s).
  - Average resume is 400 ms: P99 2 s, P01 150 ms, at about 2.5 M resumes per month.
  - A hole-free "desparsified" layout plus a page manifest cut resume from 4 s to 1 s.
  - [CodeSandbox, low-latency memory decompression (2024-05)](https://codesandbox.io/blog/how-we-scale-our-microvm-infrastructure-using-low-latency-memory-decompression)
- CodeSandbox forks a running VM in about 1.5 s regardless of memory size by sharing memory through UFFD. — [CodeSandbox, cloning microVMs via userfaultfd (2023-05)](https://codesandbox.io/blog/cloning-microvms-using-userfaultfd)
- The earlier mmap approach: resume reads only 300-400 MB, and "most VMs load less than 1GB" after resume.
  - Writing a memory snapshot naively takes about 1 s/GB.
  - Using MAP_SHARED so the kernel flushes dirty pages continuously cut snapshot save from 8-12 s to 30-100 ms.
  - Clone steps: pause about 16 ms, save about 100 ms, COW-copy memory and disk about 800 ms, start about 400 ms, for under 2 s total.
  - Preview start time: 132 s fresh, 0.6 s from a memory snapshot.
  - [CodeSandbox, clone a running VM in 2 s (2022-09)](https://codesandbox.io/blog/how-we-clone-a-running-vm-in-2-seconds)
- E2B serves Firecracker resume page faults from the template memfile with a userfaultfd handler. An optional prefetcher warms known-hot pages. — [e2b-dev/infra ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)

**KVM availability / nested virtualization**
- WSL2's `nestedVirtualization` setting defaults to `true`. — [Microsoft Learn, WSL config](https://learn.microsoft.com/en-us/windows/wsl/wsl-config)
- The current WSL kernel (6.18 config) ships KVM, KVM_INTEL and KVM_AMD as modules, so no custom kernel is needed: `/dev/kvm` appears after `wsl --shutdown`. This is x86 only; WSL on ARM64 cannot do KVM because it boots at EL1. — [boxofcables.dev, Custom WSL2 kernel in 2026](https://www.boxofcables.dev/build-a-custom-wsl-2-kernel-in-2026/)
- Known pitfall: `/dev/kvm` may be missing until `kvm_intel` or `kvm_amd` is loaded. Since WSL 2.5.1 the modules live on a separate VHD. — [microsoft/WSL#13262](https://github.com/microsoft/WSL/issues/13262); [ServerFault](https://serverfault.com/questions/1043441/how-to-run-kvm-nested-in-wsl2-or-vmware)
- Older WSL kernels needed a rebuild for Firecracker device-mapper options. — [Medium, WSL2 + Firecracker (2023)](https://medium.com/@veltun/configuring-wsl2-to-support-firecracker-vms-i-e-for-containerlab-a3d36ca8ed8a)
- **EC2 non-metal now supports nested virtualization (since 2026-02-16).**
  - Launch families were C8i, M8i and R8i. On 2026-06-18 AWS extended it to C7i, M7i, R7i, the -flex variants, the 8id families, I7i and X8i.
  - Supported L1 hypervisors are KVM and Hyper-V, enabled with `--cpu-options NestedVirtualization=enabled`.
  - No Graviton. AWS still recommends bare metal for latency-sensitive work.
  - [AWS What's New 2026-02](https://aws.amazon.com/about-aws/whats-new/2026/02/amazon-ec2-nested-virtualization-on-virtual/); [AWS What's New 2026-06](https://aws.amazon.com/about-aws/whats-new/2026/06/nested-virtualization-intel-us-gov-cloud/); [EC2 nested virt docs](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/amazon-ec2-nested-virtualization.html); [InfoQ](https://www.infoq.com/news/2026/03/aws-ec2-nested-virtualization/)

### Inferences
- With heterogeneous volunteer CPUs (Intel and AMD, many generations), **cross-host memory-snapshot restore is unreliable**, because Firecracker requires identical hardware and software. A CPU template or a baseline CPU model would lower the risk but not remove it. The robust design is to treat the **disk as the only portable state** and cold-boot on the new host, which takes a few seconds for a microVM. Memory snapshots are an optimization for resuming on the same or an identical host.
- The VMM gives us no disk dirty tracking. We must own the block backend: a userspace NBD/ublk server or a vhost-user-blk backend that records dirty blocks and ships them centrally. That is exactly what E2B, Modal, Fly SBD and Replit margarine do (see Q2 and Q5).
- WSL2 laptops can likely run Firecracker or Cloud Hypervisor with `/dev/kvm` on x86 Windows 11. ARM Windows laptops cannot.

### Gaps
- I found no published head-to-head restore-latency numbers for Cloud Hypervisor.
- I did not verify GCP or Azure nested-virtualization specifics in this session. (Recalled: GCP supports nested virt on Intel N1/N2-class VMs through a `enable-nested-virtualization` flag, and Azure supports it on Dv3/Ev3 and later. Check before use.)
- Firecracker's vhost-user-blk support status was not verified in this session.

---

## Q2. What platforms use for persistent disk and how they ship changes centrally (Lambda SnapStart, Fly, CodeSandbox, E2B, Modal, Daytona, Northflank, Railway, Render, Koyeb, Replit, Gitpod/Ona, Codespaces)

### Takeaway
Two families exist:
- **Local-NVMe + periodic snapshot** (Fly Machines volumes, Railway ZFS, Render, Koyeb, Northflank). Data loss can be up to a day, and the volume is pinned to one host.
- **Object storage as the root of truth, with a local NVMe write-back cache exposed as a block device** (Replit margarine, Fly Sprites SBD, Modal ImageFS-blk, E2B diff upload on pause).

The second family is the right model for us. Its hard lessons:
- (a) Persist only at filesystem-consistent points, or use an atomic manifest.
- (b) Never let metadata point at chunks that have not been uploaded yet.

### Cited Findings
**Replit (margarine, 2023)**
- Old design:
  - btrfs on LVM thin-pool devices, with a 1 GiB quota and overlayfs.
  - Every file change triggered a full snapshot serialized to stable storage, which burned about 50% of CPU.
  - Restore took minutes for large Repls, which is why the 1 GiB cap existed.
  - [Replit Storage: The Next Generation (2023-07-19)](https://replit.com/blog/replit-storage-the-next-generation)
- New design: **margarine**, a Rust NBD server backed by GCS.
  - The guest still runs btrfs locally on `/dev/nbd`, so boot is "instant regardless of size".
  - The virtual disk is cut into **16 MiB blocks** fetched from GCS onto a local scratch disk, then sliced into 512 KiB blocks in memory. Many templates need only one or two 16 MiB objects.
  - [same](https://replit.com/blog/replit-storage-the-next-generation)
- Consistency:
  - Chaos testing with `tcpkill` corrupted btrfs within seconds.
  - The fix was to ignore kernel flush/FUA and detect btrfs `write_all_supers`: a flush, then the first superblock written with FUA, then the rest at fixed 4 KiB offsets. Only then is a consistent state persisted. Anything after the last safe point is discarded on disconnect.
  - [same](https://replit.com/blog/replit-storage-the-next-generation)
- Global COW:
  - A per-Repl **manifest** maps used blocks to UUIDs, and a block gets a new UUID when it turns dirty.
  - On each btrfs commit, the manifest is copied, new blocks are uploaded, and the manifest is persisted.
  - A fork copies only the manifest, and the design also gives full filesystem history.
  - Repls went from 1 GiB to 256+ GiB.
  - [same](https://replit.com/blog/replit-storage-the-next-generation)

**Fly.io**
- Machines suspend uses Firecracker snapshots.
  - Resume takes "a few hundred ms" versus about 2+ s cold start.
  - Suspend is recommended only for machines with 2 GB RAM or less, and no swap.
  - Snapshots can be discarded on deploy, host migration or maintenance, which forces a cold start.
  - Volumes are separate from snapshots and survive suspend.
  - [Fly docs, suspend/resume](https://fly.io/docs/reference/suspend-resume/)
- Fly Machines volumes are NVMe attached to the physical server. — [Fly blog, Design & Implementation of Sprites](https://fly.io/blog/design-and-implementation/)
- **Sprites v1:**
  - The root of storage is S3-compatible object storage, with NVMe as a read-through cache: "nothing in that NVMe volume should matter".
  - Built on a heavily modified JuiceFS with a SQLite metadata backend kept durable by Litestream. It stored one 100 GB disk image as a loop-mounted ext4.
  - Checkpoint and restore "merely shuffle metadata", taking about 300 ms with COW of changed blocks only.
  - [Design & Implementation](https://fly.io/blog/design-and-implementation/); [Sprites checkpoint page](https://fly.io/sprites/checkpoint-restore/)
- **Sprites v2, SBD (Sprites Block Device), 2026.**
  - Failure mode that forced it: JuiceFS in writeback mode recorded a chunk in metadata *before* uploading it. A host killed in between left the metadata pointing at a missing chunk (S3 404). ext4 then failed checksums and went read-only, and every checkpoint shared the gap.
  - A test harness ran 400 Sprites through about 5,000 write/checkpoint/sleep/wake/restore cycles, and some permanently lost the ability to checkpoint.
  - SBD presents a bucket as a **block device over NBD**, with ext4 on top.
  - Metadata lives in the bucket next to the blocks, with no separate DB.
  - The `sbd serve` daemon answers reads and writes from a local cache, uploads dirty blocks in the background, and flushes on demand.
  - A checkpoint is a versioned block snapshot of the volume, and restore rewinds the volume in place, about the cost of a restart.
  - SBD verifies every block read back. If SBD dies, the Sprite restarts.
  - [Fly blog, SBD: We Have a Filesystem at Home](https://fly.io/blog/sprites-block-device/)
- Sprites docs: the filesystem "syncs to [object storage] continuously, not as a snapshot taken at hibernation". Storage is TRIM-friendly and billed on written bytes. — [Sprites lifecycle docs](https://docs.fly.io/sprites/concepts/lifecycle)

**E2B (open source, Firecracker)**
- A sandbox is a resumed snapshot: templates are pre-booted memory, disk and VM-state snapshots stored in object storage.
- The rootfs is read-only. Writes go to a **per-sandbox COW cache exposed to Firecracker as an NBD device served by an in-process userspace NBD server**.
- On pause, the orchestrator diffs memory (dirty-page tracking) and rootfs (COW cache) against the template, caches the result locally, and **uploads it asynchronously to object storage**.
- Resume prefers the origin node so it can skip object-storage reads.
- [e2b-dev/infra ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)
- Pause takes about **4 s per GiB of RAM**, and resume about **1 s**. A filesystem-only snapshot mode exists, and booting from it takes "several seconds" while blocks stream from storage. — [E2B docs, persistence](https://docs.e2b.dev/sandbox/persistence); [filesystem-only snapshots](https://docs.e2b.dev/sandbox/filesystem-only-snapshots)

**Modal**
- ImageFS is a Rust FUSE lazy loader that pulls a metadata index of about 5 MB in 1-100 ms and FUSE-mounts in about 2 ms.
- It is backed by a content-addressed tiered cache. Approximate latencies by tier:

  | Tier | Latency |
  |---|---|
  | Page cache | under 0.1 µs |
  | SSD | about 100 µs |
  | AZ cache server | about 1 ms |
  | Regional CDN | about 100 ms |
  | Blob storage | about 200 ms |

- [Modal, truly serverless GPUs (2026-05)](https://modal.com/blog/truly-serverless-gpus); [Modal containers talk (2024-09)](https://modal.com/blog/jono-containers-talk)
- **VM Sandboxes (2026-10).** virtio-fs over ImageFS was much slower:
  - Recursive `chown` went from 4 s to over 1 minute, and one `chown` needed 3 guest-host round trips taking 99 µs.
  - Modal switched to **ImageFS-blk**: a host daemon serving **virtio-blk**. It synthesizes ext4 inodes and extents from image metadata, leaves the data sparse, and fetches blocks lazily from ImageFS.
  - **Writes go to a sparse file and are marked in a dirty bitmap.** Snapshots consult the bitmap. COW is block-level, so worst-case overhead is one block.
  - `chown` over virtio-blk takes about 2.1 µs. `bun install` dropped from 12.5 s to 1.07 s.
  - [Modal, Building fast filesystems for VMs (2026-10-16)](https://modal.com/blog/vm-sandbox-filesystem)
- gVisor memory snapshots restore pages in the background through the same FUSE system.
  - `import torch` takes about 5 s cold versus 1.05 s p50 from a snapshot. Stable Diffusion goes from 13 s to 3.5 s.
  - A worst-case page miss costs tens of ms.
  - [Modal memory snapshots (2025-01)](https://modal.com/blog/mem-snapshots)

**AWS Lambda / SnapStart**
- SnapStart stores snapshot chunks in a purpose-built L2 distributed cache, with one copy per AZ.
- Chunks may be cached only after their first access. Only a subset of the snapshot is needed per invoke.
- [AWS Compute Blog, under the hood of SnapStart (2025-08)](https://aws.amazon.com/blogs/compute/under-the-hood-how-aws-lambda-snapstart-optimizes-function-startup-latency/)
- Container images use 512 KiB chunks across three tiers: worker memory, an AZ cache, then S3. See Q4. — [ATC'23 paper](https://www.usenix.org/system/files/atc23-brooker.pdf)

**Daytona**
- Container sandboxes keep their filesystem on the runner while stopped. "Archive" moves it to object storage.
- VM sandboxes offload the filesystem to "nearby storage" on stop.
- Hot snapshots capture memory and filesystem; cold snapshots capture the filesystem only.
- Volumes are S3-backed mounts.
- [Daytona docs, persistence](https://www.daytona.io/docs/en/persistence/)

**Local-disk PaaS volumes (for contrast)**
- **Railway** volumes are ZFS on NVMe. — [Railway blog (2023-09)](https://blog.railway.com/p/launch-01-next-gen-databases) Backups are incremental COW, scheduled daily, weekly or monthly. — [Railway backups docs](https://docs.railway.com/volumes/backups)
- **Render** takes automatic daily snapshots kept for 7 days. A disk is single-instance and adding one blocks zero-downtime deploys. — [Render disks](https://render.com/docs/disks)
- **Koyeb** volumes are "local... bound to a single machine... no redundancy", and the docs tell users to rely on snapshots. — [Koyeb volumes](https://www.koyeb.com/docs/reference/volumes)
- **Northflank** offers incremental disk snapshots, hourly, daily or weekly. — [Northflank persistent storage](https://northflank.com/docs/v1/application/production-workloads/persistent-storage-in-production)

### Inferences
- The best-proven pattern for "central authoritative disk + local speed" is **guest ext4/btrfs → block device (NBD/ublk/virtio-blk) → userspace daemon with a local write-back cache and dirty bitmap → background upload of dirty blocks to object storage → atomic manifest commit**. Replit margarine, Fly SBD, GlideFS, Viperblock and epochnbd all converge on it.
- The data-loss window equals the time since the last committed manifest. Replit commits on btrfs transaction boundaries, which happen about every 30 s by default (recalled btrfs `commit=30`). epochnbd commits on 5 s write-idle or 32 MiB of WAL, and has an RPO-0 "cloud-strict" mode that uploads on every fsync.
- At 10-50 Mbps of home upload (about 1.2-6 MB/s), a burst of writes such as `apt upgrade` or `npm install` writing 500 MB takes about 1.5-7 minutes to drain. Expect the bounded loss window to be dominated by uplink backlog, not commit cadence. Writes should be compressed (memory compresses ~10-20x per CodeSandbox; disk blocks less) and deduplicated against the base image before upload.
- Replit's lesson applies directly: do not persist arbitrary flushed block states. Commit at filesystem-consistent points (btrfs superblock writes or ext4 journal commits/FIFREEZE) or use a WAL plus atomic manifest. Fly's lesson: never publish a manifest that references un-uploaded chunks.

### Gaps
- I found no current primary sources on how **GitHub Codespaces** or **Gitpod/Ona** store and ship disks. (Recalled: Codespaces runs on Azure VMs with managed persistent disks; Gitpod Classic backed up workspace content to object storage on stop. Unverified.)
- I found nothing on whether Replit's design changed after 2023.
- Fly SBD's block size, upload cadence and whether it is open source are not published in the post.

---

## Q3. Container image lazy loading: eStargz, Nydus, SOCI, overlaybd; startup-time numbers

### Takeaway
Lazy loading cuts *pull* time by 10-65x because only the index or TOC is downloaded. The cost reappears as *first-access* latency, and per-file FUSE fetches over high-RTT links hurt. End-to-end gains in independent benchmarks are 14-64%. overlaybd is the only **block-level** format: it works for VM disks, has writable layers and is a containerd sub-project, but it is written in C++.

### Cited Findings
**overlaybd**
- overlaybd implements the DADI paper (USENIX ATC'20).
- It merges stacked block layers into one virtual block device exposed via TCMU or **ublk (Linux 6.0+)**, so it can back qemu/KVM.
- It has a writable layer with create/commit, a live snapshot API that stacks a new writable layer on a running device, ZFile seekable compression, and file, OCF and download caches with background download.
- It is C++ (CMake/gcc) with a separate Rust rewrite. The containerd integration is "accelerated-container-image".
- [containerd/overlaybd](https://github.com/containerd/overlaybd)
- Azure Artifact Streaming is based on overlaybd. Google Image Streaming is closed and FUSE-based. — [zmalik.dev (2026-02)](https://blog.zmalik.dev/p/lazy-pulling-container-images-a-deep)

**SOCI**
- SOCI keeps the original image and adds an external zTOC with decompressor checkpoints every 4 MB.
- Reads may decompress up to 4 MB of unwanted data.
- [zmalik.dev](https://blog.zmalik.dev/p/lazy-pulling-container-images-a-deep)

**Nydus**
- Nydus uses the RAFS format with content-addressable chunks and cross-layer dedup, which saves 20-30% of download for ML images.
- Its EROFS kernel backend (Linux 5.19+) drops per-operation latency from about 100-500 µs (FUSE) to about 10-50 µs.
- [zmalik.dev](https://blog.zmalik.dev/p/lazy-pulling-container-images-a-deep)

**Benchmarks**
- nginx: pull is 65x faster with FUSE lazy loading (0.088 s vs 5.782 s), but readiness after start is 20x slower (0.271 s vs 0.013 s). Total is 0.589 s vs 5.981 s. — [zmalik.dev](https://blog.zmalik.dev/p/lazy-pulling-container-images-a-deep)
- Tensorfuse:
  - SOCI and Nydus cut completion time 24-61% versus overlayfs on 125 MB/s disks, and 14-43% at 1000 MB/s. eStargz showed no gain.
  - On an LLM server: time-to-first-log fell 93-94%, but library fetch added 45-92 s, for a net 64% (SOCI) or 47% (Nydus) reduction.
  - [Tensorfuse Fastpull](https://tensorfuse.io/docs/blogs/snapshotter_graphs)
- Grab (2026-01): SOCI kept app startup equal to overlayfs (Airflow 5.0 s), while eStargz took 25.0 s. "Lazy loading doesn't eliminate download time; it redistributes it." — [Grab engineering](https://engineering.grab.com/docker-lazy-loading)
- CERN (CHEP 2025): lazy snapshotters downloaded only a few MB at start and saved over 65% bandwidth in some cases. Against a *remote* registry, SOCI and stargz got slower, and a nearby proxy is recommended. — [EPJ Conf. CHEP2025](https://www.epj-conferences.org/articles/epjconf/pdf/2025/22/epjconf_chep2025_01197.pdf)
- FAST'26 CoFS lists the limits of each approach: FUSE context-switch overhead for Nydus-fuse and eStargz, long fscache call chains for Nydus-erofs, and no page-cache sharing for overlaybd. It also found background prefetch can *hurt* on constrained bandwidth. — [CoFS FAST'26 slides](https://www.usenix.org/system/files/fast26_slides_wang-li.pdf)
- Modal cites the Slacker (FAST'16) finding that most image files are never read. — [Modal](https://modal.com/blog/truly-serverless-gpus) (Recalled: Slacker reports about 6.4% of image data is read at startup.)

### Inferences
- With a 20-80 ms RTT to the central server, per-file or per-block on-demand fetches are expensive: hundreds of serial misses at 50 ms each add up to tens of seconds.
- For VPS base images we should **pre-seed the base image on every volunteer host** (it is shared by thousands of VPSes, so the cost amortizes) and lazy-load only the per-VPS overlay. Block-level fetches should be large (Replit uses 16 MiB) with readahead or prefetch based on recorded access traces.
- A block-level format (overlaybd-style, or our own) fits a full-VM disk better than file-level formats.

### Gaps
- I found no benchmark of these snapshotters over home-broadband RTT and bandwidth.

---

## Q4. Copy-on-write base images with per-VM overlays; typical size of a fresh VPS delta

### Takeaway
Every platform shares one immutable base image and stores per-VM deltas:
- **Block COW:** qcow2 backing files, dm-thin or LVM thin, E2B's NBD COW cache, Modal's sparse file plus dirty bitmap, overlaybd writable layers.
- **Filesystem COW:** btrfs or ZFS clones (CodeSandbox, Railway, Replit's old design).

Deltas over a common base are tiny. In Lambda, the median newly uploaded image has 2.5% unique chunks and 80% have zero unique chunks. In Replit, many templates fit in one or two 16 MiB blocks.

### Cited Findings
- Replit's old design provisioned per-Repl devices from **LVM thin pools** and used **btrfs COW snapshots**. — [Replit](https://replit.com/blog/replit-storage-the-next-generation)
- CodeSandbox uses COW for both disks ("disk CoW snapshots") and memory, cutting clone copy time from several seconds to about 50 ms. A fork that changes one file stores only that file. Their host filesystem is btrfs. — [CodeSandbox 2022](https://codesandbox.io/blog/how-we-clone-a-running-vm-in-2-seconds); [CodeSandbox 2024](https://codesandbox.io/blog/how-we-scale-our-microvm-infrastructure-using-low-latency-memory-decompression)
- E2B keeps the template rootfs read-only. A per-sandbox COW cache is served over NBD, and pause exports dirty blocks as a diff. — [e2b infra](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)
- Modal ImageFS-blk does block-level COW with a dirty bitmap, avoiding overlayfs whole-file copy-up, which "in degenerate cases... incurs gigabytes of overhead to write individual bytes". — [Modal VM FS](https://modal.com/blog/vm-sandbox-filesystem)
- Railway volumes run on ZFS, with incremental COW backups billed only for exclusive data. — [Railway](https://blog.railway.com/p/launch-01-next-gen-databases); [Railway backups](https://docs.railway.com/volumes/backups)
- Lambda dedup (ATC'23):
  - About 80% of newly uploaded functions have **zero** unique chunks.
  - Of the rest, the mean is 4.3% unique chunks and the median **2.5%**. All-zero chunks are excluded.
  - "75% of container images contain less than 5% unique bytes."
  - [ATC'23 paper](https://www.usenix.org/system/files/atc23-brooker.pdf); [Marc Brooker blog](https://brooker.co.za/blog/2023/05/23/snapshot-loading.html)
- Cloud Hypervisor's `copyonwrite` restore mode uses reflinks on XFS or btrfs for memory files. — [CH docs](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/snapshot_restore.md)

### Inferences
- A qcow2 overlay or dm-thin snapshot over a pre-seeded Ubuntu base gives a per-VPS delta that starts near zero and grows with what the user installs or writes. For a typical fresh VPS after first boot (cloud-init, apt metadata, logs, ssh host keys), the delta is probably tens to low hundreds of MB. This is an estimate, not measured.
- qcow2 has persistent dirty bitmaps (QEMU) but needs QEMU. Firecracker and Cloud Hypervisor use raw files. For microVMs, a **userspace NBD/ublk COW server with its own dirty bitmap** (E2B/Modal style) is the most controllable choice, and it is what makes "ship only changed blocks" simple.

### Gaps
- **I found no measured figure for the delta size of a fresh Ubuntu VPS.** We should measure it ourselves: boot the cloud image on a qcow2 overlay or thin LV and check the allocated size after first boot and after `apt upgrade`.
- I did not fetch primary sources on dm-thin or qcow2 internals in this session.

---

## Q5. Chunked, content-addressed storage of disk images in object storage, and open-source (esp. Go) "VM disk on S3 with local cache" projects

### Takeaway
Production systems use fixed-size chunks or blocks (Lambda 512 KiB, Replit 16 MiB in GCS, Viperblock 4 MB) or content-defined chunks (casync/desync, 16-256 KB). They add dedup through content hashing, a manifest per volume version, and multi-tier caches. Several open-source NBD-over-S3 block stores exist, including Go ones (desync, Viperblock, epochnbd, lsvd, E2B's orchestrator, dis). None is a proven drop-in, so expect to build on one or fork it.

### Cited Findings
**Lambda's design**
- Images are deterministically flattened to ext4, cut into 512 KiB chunks and encrypted convergently (key = SHA-256 of the chunk, AES-CTR). The manifest's key table is encrypted with a per-customer KMS key.
- The manifest is under 3 MiB for a 16 GiB image, about 0.02% overhead.
- An AZ cache hit takes a median 550 µs versus 36 ms from S3. At p99.9 it is 3.7 ms versus 175 ms.
- Chunks came 67% from the worker cache, 32% from the AZ cache and 0.06% from S3.
- The AZ cache uses 4-of-5 erasure coding to cut tail latency.
- [ATC'23 paper](https://www.usenix.org/system/files/atc23-brooker.pdf); [Stuyvenberg summary](https://aaronstuyvenberg.com/posts/containers-on-lambda-pt-two)

**Replit's design**
- 16 MiB GCS objects, a manifest of block UUIDs and COW forks. See Q2. — [Replit](https://replit.com/blog/replit-storage-the-next-generation)

**Fly Sprites**
- v1 was JuiceFS (Go) holding a single disk image, with metadata in SQLite plus Litestream. v2 is SBD over NBD with metadata in the bucket. — [Fly SBD](https://fly.io/blog/sprites-block-device/)
- Litestream's VFS buffers writes and syncs to object storage "every second or so". It also does background "hydration" in the style of dm-clone, serving reads remotely while copying the full data locally. — [Fly blog, Litestream writable VFS](https://fly.io/blog/litestream-writable-vfs/)

**Open-source projects**

**desync** (Go, folbricht)
- Implements casync with content-defined chunks of 16-256 KB, SHA512-256 IDs and zstd compression.
- Chunk stores can be local, HTTP, S3/GCS, SFTP or an OCI registry, with chained caches.
- Seeds and reflinks mean only the delta between image versions is downloaded. A null-seed handles zero ranges.
- `mount-index` exposes an image over FUSE and fetches chunks on read, "so a VM can boot from a disk image in a remote store". `--cor-file` fills a local sparse copy on the way.
- It supports chunk encryption and has a Go library API.
- Fit: read-mostly or versioned images. It is not a live read/write block device.
- [folbricht/desync](https://github.com/folbricht/desync); [concepts](https://gh.p.csz.net/folbricht/desync/blob/master/docs/concepts.md)

**Viperblock** (Apache 2.0)
- A block store with a WAL on local NVMe and 16 sharded WALs. Writes are acknowledged from memory, then flushed to the WAL and consolidated into **4 MB chunks** uploaded to S3.
- Snapshots and clones are COW and freeze the block-to-object map. Volumes are served to QEMU/KVM through an nbdkit plugin.
- Its "arena allocator... reduces GC pressure" points to Go.
- [mulgadc/viperblock](https://github.com/mulgadc/viperblock/)

**epochnbd** (pure Go, `CGO_ENABLED=0`)
- An NBD engine with a sparse local cache, a CRC32 WAL and **atomic CAS manifest commits** (GCS `ifGenerationMatch`).
- Dirty chunks are uploaded as immutable epoch-tagged objects (512 KiB default).
- It compacts after 5 s of write idle or when the WAL reaches 32 MiB.
- `local-wal` mode makes fsync durable locally. `cloud-strict` uploads a WAL segment before acknowledging each fsync, giving **RPO = 0**.
- A warm cache is reused across hosts by invalidating changed chunks only.
- S3 support is a stub on the roadmap. Maturity is unclear.
- [c789a123/epochnbd](https://github.com/c789a123/epochnbd)

**GlideFS** (Beyond)
- "Block device server that turns S3 into fast local storage. Built for microVM storage." It serves NBD or ublk.
- Local SSD writes take about 5 µs, cache hits about 500 µs and S3 misses 50-300 ms.
- Dirty blocks are packed, compressed with zstd and uploaded as content-addressed packs. The host cache is BLAKE3 content-addressed and shared across volumes.
- Forks and snapshots are metadata-only.
- The project states plainly: "Local disk loss before flush = data loss for unflushed blocks."
- Language not confirmed.
- [beyondoss/glidefs](https://github.com/beyondoss/glidefs)

**lsvd** (lab47, alpha)
- Implements the LSVD paper (log-structured virtual disk on object storage) with LZ4 compression and a local cache, served over NBD.
- [lab47/lsvd](https://github.com/lab47/lsvd)

**ZeroFS** (Rust, AGPL or commercial)
- A log-structured filesystem on S3 that serves NFS, 9P or **NBD** with TRIM.
- FLUSH and FUA replies return only after data is durable. It encrypts with XChaCha20-Poly1305, has memory and disk cache tiers, and offers optional leader/standby high availability.
- [Barre/ZeroFS](https://github.com/Barre/ZeroFS)

**DIS** (Go + device-mapper, GPL)
- Uses a block device as a cache with an S3 or Rados backend, and is crash-consistent. Requires kernel 5.0 and is old (2020; "newer kernels not supported").
- [asch/dis](https://github.com/asch/dis)

**Other projects**
- **s3blkdev** (C) is an NBD gateway with compressed chunks, LRU eviction and *daily* sync by cron. That is too coarse for our needs. — [s3blkdev](https://ogris.de/s3blkdev/)
- **nbd-s3-server** (Rust) uses 4 MB blocks and a Moka LRU cache. — [nbd-s3-server](https://github.com/lohith-bellad/nbd-s3-server)
- **E2B infra** (Firecracker orchestrator with in-process NBD COW server, UFFD handler and object-storage snapshot upload) is a strong Go reference implementation. — [e2b-dev/infra](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md) (Recalled: the repo is Go and Apache-2.0.)

### Inferences
- The **recommended shape for our product**:
  1. A pre-seeded, content-addressed base image (desync or our own chunk store on MinIO/R2/S3) on each volunteer host.
  2. A per-VPS **userspace NBD or ublk daemon in Go** on the laptop, holding a local sparse cache, a WAL and a dirty bitmap.
  3. Continuous background upload of compressed, deduplicated dirty chunks to the central object store over the volunteer's outbound connection (NAT-friendly, client-initiated).
  4. **Atomic manifest commits** at filesystem-consistent points, as in Replit and epochnbd. The central side never trusts a manifest whose chunks are not all present (the Fly lesson).
- Bounded loss ≈ data written since the last committed epoch plus the upload backlog. An optional "cloud-strict" fsync mode gives RPO 0 at the cost of WAN latency per fsync (20-80 ms+).
- Restart on another laptop:
  1. Fetch the manifest.
  2. Attach the device lazily: missing chunks come from the central store, and base chunks come from the local pre-seed.
  3. Cold-boot the microVM, about 1-3 s plus lazy reads.
- Memory snapshots are optional and only work across identical CPUs and kernels.
- Chunk size trade-off:
  - Larger chunks (4-16 MiB) amortize the 20-80 ms RTT and S3 per-request cost on reads.
  - Smaller chunks or blocks (64-512 KiB) reduce upload amplification on a 10-50 Mbps uplink.
  - Doing both is common: GlideFS keeps small blocks but packs them, and Replit fetches 16 MiB but caches 512 KiB slices.

### Gaps
- I could not confirm the implementation language of GlideFS or lsvd in this session. lsvd is probably Go (lab47). The maturity and production use of Viperblock, epochnbd and GlideFS are unknown.
- I did not research SeaweedFS, s3backer, SlateDB-based block stores, Tigris or Neon-style page servers in this session. (Recalled only: s3backer is C/FUSE, SeaweedFS and JuiceFS are Go, SlateDB is Rust.)
