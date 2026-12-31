# Sandbox state and lifecycle on Firecracker: pause/resume with memory, fork, persistent volumes, surviving host loss, a volunteer tier, and reusable code (as of 26 December 2026)

*Scope: the reader's sandboxes are Firecracker 1.18 microVMs (jailer inside a locked-down Podman container). A template is a Full snapshot taken after setup. Each sandbox restores it onto a reflink copy of the template disk in about 0.5 s. A vsock guest helper handles run/write/read/list/init. The host agent is written in Go. A VPS feature already serves disks over NBD with a write log and copies changed blocks to S3 every minute. Items marked "(earlier project notes)" come from research saved in this repo earlier in December 2026 and were not fetched again in this session. Items marked "(search summary)" come from a search result summary whose page was not opened.*

## 1. Pause/resume with memory: full vs diff snapshots, sizes and times, compression, UFFD lazy restore, cross-host restore, post-resume fix-ups, auto-pause, and how platforms do it

### Takeaway
Firecracker provides the building blocks: pause, Full or Diff snapshots, KVM dirty-page tracking, and loading memory through a file mapping or a userfaultfd (UFFD) handler. It does not store, compress, encrypt or move snapshots, and it does not make them portable: a snapshot resumes only on "identical" hardware and software (same CPU model and vendor, same host kernel, same snapshot-format version). Diff snapshots are still a developer preview, even in v1.19.0 (released 17 Dec 2026). In the market, pausing costs about 4 s per GiB of RAM and resuming takes about 0.1–1 s (E2B, Fly, CodeSandbox). Memory snapshots either move only between identical machine types (Modal) or are thrown away when a machine moves to another host (Fly). Every vendor falls back to restoring only the filesystem.

### Cited Findings

**Firecracker snapshot mechanics (v1.18/v1.19)**
- Full snapshots "always create a complete, resume-able snapshot of the current microVM state and memory". Diff snapshots "are generally not resume-able, but must be merged with a base snapshot into a full snapshot". The one exception is a diff of a VM that has just booted, which can be resumed directly. "Diff snapshots are still in developer preview." — [Firecracker snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- Snapshotting as a feature went from developer preview to GA in v1.13.0, but incremental (diff) snapshots stayed in preview (#5165). — [Firecracker CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md)
- Dirty tracking: setting `track_dirty_pages` (on `/machine-config` or `/snapshot/load`) turns on KVM's dirty page log, so a diff holds only pages written since boot or since the last snapshot. The docs say it "comes at a cost" and "negates most of the benefits of huge pages". Without it, Firecracker finds pages with `mincore(2)`, which "will only work if swap is disabled" (added in v1.13; `enable_diff_snapshots` was deprecated in favour of `track_dirty_pages`). — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md); [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md)
- A Full snapshot writes all guest memory and "faults in" every page. Creating a snapshot is slower than resuming one because pages are written synchronously. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- API calls:
  - `PATCH /vm {"state":"Paused"}` pauses all vCPU threads and device emulation and drains async block I/O.
  - `PUT /snapshot/create` takes `snapshot_type` (Full or Diff), `snapshot_path` and `mem_file_path`. `sync_snapshot_files` defaults to true (fsync before returning) and was added in v1.17.
  - `PUT /snapshot/load` is allowed only before the VM is configured. It takes `resume_vm`, `track_dirty_pages` and `mem_backend`.
  - A failed load "ends the Firecracker process".
  - Sources: [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md); [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md)
- Memory backends when loading a snapshot:
  - `File`: the kernel handles page faults and the file is mapped `MAP_PRIVATE`, with writes going to anonymous copy-on-write memory. The memory file must stay for the VM's whole life and "must be considered immutable".
  - `Uffd`: a separate user-space process handles page faults.
  - `SharedMemfd`: like Uffd, but guest memory is one memfd. It was added in v1.19 as a developer preview.
  - `huge_pages` can be `Snapshot`, `None`, `Transparent` or `2M`. `2M` needs Uffd or SharedMemfd.
  - Sources: [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md); [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md)
- Disks are not part of a snapshot. Backing files are always fsync'd when a snapshot is created, backing them up is the user's job, and they must sit at the same relative paths when restoring unless `drive_overrides` is used. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- Merging: `snapshot-editor edit-memory rebase --memory-path <base> --diff-path <diff>` merges a diff memory file onto a base. The older `rebase-snap` is deprecated. `info-vmstate version/vcpu-states/vm-state` prints a vmstate, which helps when comparing two snapshots. — [snapshot-editor.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-editor.md); [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md) (layers must be merged in the order they were created)
- Releases: v1.19.0 came out 17 Dec and is marked "Latest"; v1.18.0 came out 9 Nov. The releases page shows no year, but the context makes it 2026. — [Firecracker releases](https://github.com/firecracker-microvm/firecracker/releases)
- v1.19 changes that matter here — [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md):
  - `drive_overrides` and `pmem_overrides` on `PUT /snapshot/load` (#6402).
  - The `SharedMemfd` backend (#6362).
  - Snapshots now save the vCPU register set of the host they were taken on (#6477).
  - Snapshot format moved to 13.0.0.
  - Dirty-page-tracking fixes (#6253, #6274, #6321).
  - A fix for a guest clock jump on the first resume after a load with `resume_vm: false` (#6562).

**Snapshot versions and cross-host restore**
- The snapshot format has its own `MAJOR.MINOR.PATCH` version, and each Firecracker version supports one format version. "Essentially every change in the microVM state description will result in bump of the format's MAJOR version." — [versioning.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/versioning.md)
- Format history: 1.0.0 in v1.7, 2.0.0 in v1.8 (VMGenID), 3.0.0 in v1.9, 5.0.0 in v1.11 … 13.0.0 in v1.19. v1.12 (AMX state) and v1.15 (vsock local port) told users to regenerate their snapshots. Since v1.6, Firecracker can no longer create snapshots for older Firecracker versions. — [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md)
- Compatibility rules — [versioning.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/versioning.md):
  - "SnapshotCreate and SnapshotLoad operations across different host kernels is considered unstable."
  - "Snapshots are not compatible across CPU architectures and even across CPU models of the same architecture."
  - Restoring from Intel to AMD, or the reverse, is not supported.
  - TAP names, block-device paths and the vsock socket must all match.
- Resuming needs "a software and hardware configuration which is identical". The only exception listed is m5n, m6i and m6a `.metal` hosts going from host kernel 5.10 to 6.1 (not the reverse), and the docs do not recommend it for production. On aarch64, restoring between GICv2 and GICv3 "is not possible". Without a CPU template, x86_64 `MSR_IA32_TSX_CTRL` overrides are not kept. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- CPU templates — [cpu-templates.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/cpu_templates/cpu-templates.md):
  - The static templates C3, T2, T2S, T2CL, T2A and V1N1 "are deprecated starting from v1.5.0".
  - T2S lets snapshots move between Intel Skylake and Cascade Lake hosts, but "comes with a performance penalty" and needs the latest microcode.
  - T2CL (Intel Cascade Lake/Ice Lake) and T2A (AMD Milan) aim for the same instruction set on Intel and AMD, but making one vendor look like another "is not supported".
  - Custom templates are set with `PUT /cpu-config`. "KVM may reject setting some bits quietly." Templates "shall not be used as a security protection".
- `cpu-template-helper` offers `template dump/strip/verify` and `fingerprint dump/compare`. Its documented workflow for one template across a mixed fleet: dump each CPU model, strip identical entries, write the template, verify it, test it. Check fingerprints again after Firecracker, kernel or microcode changes, because "a microcode update may alter the behavior of CPU instructions". — [cpu-template-helper.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/cpu_templates/cpu-template-helper.md)
- Host kernels Firecracker validates: 5.10 (support ended 2024-01-31), 6.1 (ended 2025-10-12) and 6.18 (needs v1.16.0 or later, supported to 2028-05-28). Guest kernel 6.18 needs v1.16.1 or later. Other versions "might work" but "are not periodically validated". — [kernel-policy.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/kernel-policy.md)
- Why CPU features matter for restored processes:
  - glibc picks function variants (IFUNC) once and keeps them in the PLT, so a restored process can crash on a CPU that lacks a feature such as AVX. — [glibc patchwork discussion](https://patchwork.sourceware.org/comment/139821/) (search summary)
  - CRIU needs `criu cpuinfo dump/check` (or `--cpu-cap`) for the same reason. — [CRIU Cpuinfo](https://criu.org/Cpuinfo) (search summary; the page timed out when fetched)
  - CRaC had to fix glibc IFUNC handling for `AVX_Fast_Unaligned_Load` in December 2025. — [crac-dev, Dec 2025](https://mail.openjdk.org/pipermail/crac-dev/2025-December/002956.html) (search summary)

**After resume: clock, entropy, network, vsock**
- Clock:
  - The guest wall clock carries on "from the moment of the snapshot creation", so time spent paused is hidden from the guest.
  - `clock_realtime: true` moves the clock forward. It needs x86_64, kvm-clock, host Linux 5.16 or later, and a TSC clock source on the host that took the snapshot. The docs warn it "may cause issues within the guest".
  - v1.16 added the flag and fixed a kvm-clock monotonic jump on restore. v1.14 fixed a watchdog soft lockup after restore.
  - Sources: [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md); [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md)
- Network and vsock: guest network connectivity "is not guaranteed to be preserved after resume". Open vsock connections "are closed", but guest listening sockets stay active, and the guest gets a transport-reset event. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- Overrides at load time:
  - `network_overrides` changes host TAP names (v1.12).
  - `vsock_override` changes the host socket path (v1.16).
  - `drive_overrides` and `pmem_overrides` arrived in v1.19. "An overriding backing file must have the same contents", and vhost-user block devices cannot be overridden.
  - Sources: [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md); [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md)
- Entropy — [random-for-clones.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/random-for-clones.md):
  - VMGenID is always enabled. Linux 5.18 and later reseeds its random number generator when told, but there is still "a race window between resuming vCPUs and Linux CSPRNG getting successfully re-seeded".
  - Kernels older than 5.18 need `RNDADDENTROPY` plus `RNDRESEEDCRNG` (CAP_SYS_ADMIN).
  - Delete `/var/lib/systemd/random-seed` before snapshotting.
  - `boot_id` is the same in every clone.
  - Use virtio-rng as an extra entropy source.
  - On ARM, VMGenID needs DeviceTree support from 6.10, back-ported to 6.1.
- VMClock: Firecracker added a VMClock device in v1.15. Its `vm_generation_counter` changes when a snapshot is taken. Guest support, including `poll()`, was merged in Linux v7.0 and back-ported to Amazon Linux microVM kernels. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md); [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md)
- Snapshots taken during early boot may crash on resume because of how the VMGenID interrupt is handled. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- Security: Firecracker "only verifies integrity using a 64-bit CRC". Snapshot files are trusted, and integrators must add their own "authentication and encryption schemes". Resuming the same state more than once is insecure unless unique values are handled. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- Known advisory: GHSA-48ww (4 Nov 2026, High). A VM restored with the `File` backend plus a balloon or virtio-mem device could expose Firecracker process memory after a failed discard. Fixed in 1.16.2/1.17.0; using `Uffd` is the workaround. — [GHSA-48ww](https://github.com/firecracker-microvm/firecracker/security/advisories/GHSA-48ww-rqpp-2mgm) (earlier project notes)
- With a balloon and the `File` backend, the docs recommend Uffd or a higher `vm.max_map_count` to avoid crashing from too many memory mappings. Free page hinting is a developer preview because of a race that could free memory the guest has already taken back. The docs do not say whether ballooning, hinting or reporting makes snapshot files smaller. — [ballooning.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/ballooning.md)

**UFFD lazy restore and prefetching**
- Handshake — [handling-page-faults-on-snapshot-resume.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/handling-page-faults-on-snapshot-resume.md):
  - The handler listens on a Unix socket inside the jail.
  - Firecracker sends the uffd file descriptor and the memory layout (regions and page size), and after that "no other communication happens".
  - The handler serves faults with `UFFDIO_COPY` and zeroes pages the balloon removed (`UFFD_EVENT_REMOVE`). On hugetlbfs, `UFFDIO_ZEROPAGE` fails.
  - If the handler dies, "Firecracker will hang when a page fault occurs", so watch it and restart it.
  - On host kernel 6.1 and later, uffd comes from `/dev/userfaultfd`, which needs file permissions.
  - Example handler: `src/firecracker/examples/uffd/on_demand_handler.rs`.
- Since v1.11, balloon removal messages are sent to the UFFD handler after a restore. — [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md)
- Research on prefetching:
  - REAP records the stable set of pages a function touches and prefetches it, cutting cold-start delay about 3.7× on average. — [REAP, ASPLOS'21](https://infoscience.epfl.ch/record/283308/files/asplos21-reap.pdf) (search summary of abstract)
  - FaaSnap pages memory in while the guest already runs. It is up to 3.5× faster than REAP and on average only 3.5% slower than snapshots held in memory. — [FaaSnap, EuroSys'22](https://www.sysnet.ucsd.edu/~voelker/pubs/faasnap-eurosys22.pdf) (search summary)
- Sabre (OSDI'24) uses Intel IAA hardware compression. It made microVM snapshots "up to 4.5×" smaller with no decompression overhead and memory restore up to 55% faster. It is built into Firecracker in host user space and is open source. — [Sabre, OSDI'24](https://www.usenix.org/conference/osdi24/presentation/lazarev) (search summary)

**Sizes and times (512 MB–4 GB guests)**
- Firecracker's docs give no create or restore times. Performance "depends on the memory size, vCPU count and emulated devices count", and "Depending on VM memory size, snapshots can consume a lot of disk space". — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md). The spec covers boot only: ≤125 ms to guest init, VMM overhead ≤5 MiB. — [SPECIFICATION.md](https://github.com/firecracker-microvm/firecracker/blob/main/SPECIFICATION.md)
- AWS measured Firecracker snapshot restore "as little as 4ms". — [Brooker et al., arXiv 2102.12892](https://arxiv.org/html/2102.12892v1) (earlier project notes)
- A full memory file is the size of guest memory (a 4 GB VM gives a 4 GB file). Writing a snapshot naively takes about 1 s per GB. Mapping memory `MAP_SHARED`, so the kernel writes dirty pages back all the time, cut CodeSandbox's snapshot save from 8–12 s to 30–100 ms. After resume, VMs read only 300–400 MB, and "most VMs load less than 1GB". — [CodeSandbox 2022](https://codesandbox.io/blog/how-we-clone-a-running-vm-in-2-seconds) (earlier project notes)
- E2B: pausing takes "about 4 seconds per 1 GiB of RAM" and resuming about 1 second. — [E2B persistence docs](https://e2b.dev/docs/sandbox/persistence)
- A competitor's benchmark (Tensorlake, a vendor) measured an E2B pause at 2.90–10.3 s for 1–8 GB written, and Modal `snapshot_filesystem` at 17.6–64.6 s for 1–8 GB. — [Tensorlake blog](https://tensorlake.ai/blog/firecracker-disk-snapshots-o-changed-bytes)
- Fly Machines: resume takes "a few hundred milliseconds", against about 2+ s for a cold start. Suspend needs 2 GB of memory or less, no swap and no schedule, and larger sizes are discouraged. — [Fly suspend/resume](https://docs.fly.io/reference/suspend-resume)
- CodeSandbox (2024): average resume 400 ms, P99 2 s, about 2.5 M resumes a month. — [CodeSandbox 2024](https://codesandbox.io/blog/how-we-scale-our-microvm-infrastructure-using-low-latency-memory-decompression) (earlier project notes; the page returned 403 in this session)

**Compression and deduplication of memory files**
- CodeSandbox splits memory snapshots into 8 KiB lz4 chunks with a page manifest and decompresses them on demand. An 8 GiB Next.js VM snapshot shrank to 745 MiB (412 MiB with whole-file zstd, but that takes 4–10 s to decompress). A hole-free layout cut resume from 4 s to 1 s. — [CodeSandbox 2024](https://codesandbox.io/blog/how-we-scale-our-microvm-infrastructure-using-low-latency-memory-decompression) (earlier project notes)
- E2B stores a snapshot as diffs against its template, joined up through `.header` files, with the layout `{buildID}/memfile`, `rootfs.ext4`, `snapfile`, `metadata.json`. Build-layer memfile diffs are deduplicated in 4 KiB units, and "snapshot uploads refuse a header that still maps the parent". — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)
- Lambda SnapStart splits encrypted snapshots into chunks and keeps them in an L2 cache with one copy per Availability Zone. Chunks are cached after first use. The container image path uses 512 KiB chunks across worker memory, an AZ cache and S3. — [AWS SnapStart blog](https://aws.amazon.com/blogs/compute/under-the-hood-how-aws-lambda-snapstart-optimizes-function-startup-latency/); [ATC'23](https://www.usenix.org/system/files/atc23-brooker.pdf) (earlier project notes)
- Vercel (disk snapshots) — [Vercel blog](https://vercel.com/blog/optimizing-vercel-sandbox-snapshots):
  - Its VHS format stores frames only for allocated regions.
  - Parallel S3 range downloads made downloads 2–5× faster, parallel decompression 2–4×, and streaming about 2× end to end.
  - Restore p75 went from over 40 s to under 1 s.
  - Hosts keep an LRU cache on NVMe with about a 95% hit rate.

**How platforms do memory pause/resume at scale**
- E2B — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md):
  - It restores "without loading memory". A UFFD handler serves pages from the template memfile, and an optional prefetcher warms known-hot pages.
  - Root-filesystem writes go to a per-sandbox copy-on-write cache served to Firecracker as an NBD device by an in-process server.
  - Pausing diffs memory (dirty pages) and the rootfs against the template, caches the result locally and uploads it in the background.
  - Templates can be fetched peer-to-peer from other nodes before their upload finishes.
  - Resume prefers the original node, so a cached snapshot means "no object-storage reads".
  - The API and the node share an 80 s budget for a pause.
  - Pauses are rate-limited per sandbox and return HTTP 429.
  - Memory is hot-plugged in 128 MiB slots and can shrink on resume (behind a flag).
- E2B lifecycle — [E2B persistence](https://e2b.dev/docs/sandbox/persistence):
  - `onTimeout` defaults to "kill"; "pause" turns on auto-pause. `autoResume` defaults to false.
  - If a node refuses a memory pause, E2B retries for about two minutes and then falls back to a filesystem-only pause.
  - Paused sandboxes are kept "indefinitely" unless a retention is set (1 hour to 100 years).
  - A pause is refused with 503 while the previous snapshot is still being written.
  - If the guest agent stops answering, the sandbox can later be resumed only by rebooting it.
  - The continuous runtime limit is 24 h on Pro and 1 h on Hobby, and a pause/resume resets it.
- Fly Machines suspend through Firecracker snapshots — [Fly suspend/resume](https://docs.fly.io/reference/suspend-resume):
  - `auto_stop_machines = "suspend"` makes the proxy check for idle machines every few minutes.
  - Snapshots "are not guaranteed to persist". They are thrown away on deploy, a move to another host, corruption or maintenance.
  - The clock can lag "a few seconds until NTP syncs".
  - Suspended machines still reserve capacity and are billed like stopped ones.
- Fly Sprites — [Sprites lifecycle](https://docs.fly.io/sprites/concepts/lifecycle):
  - The default idle timeout is 30 s (range 10 s to 24 h). A suspended Sprite keeps its memory and processes.
  - Sprites with more than 16 GiB of memory, or an ephemeral disk, cannot be suspended and do a warm stop instead.
  - Exec and shell sessions, open HTTP/WebSocket/TCP connections and a keep-awake lease (up to 1 h) keep a Sprite awake. Background processes do not.
- Modal:
  - Persistent Sandboxes save only the filesystem ("memory isn't") and can resume "in as little as 100 ms", possibly on another host. The idle timeout defaults to 300 s and the session timeout to 3,600 s (up to 86,400 s). — [Modal persistence](https://modal.com/docs/guide/sandbox-persistence.md)
  - Memory snapshots are alpha. Taking one ends the source sandbox. A restore needs "the same exact instance type" and cannot pin a region. GPUs are not allowed, TCP connections close, and snapshots expire after 7 days (chains inherit the first snapshot's expiry). — [Modal sandbox memory snapshots](https://modal.com/docs/guide/sandbox-memory-snapshots); [Modal VM memory snapshots](https://modal.com/docs/guide/vm-memory-snapshots)
  - With gVisor checkpoint/restore, `import torch` went from about 5 s to 1.05 s p50. — [Modal blog 2025](https://modal.com/blog/mem-snapshots) (earlier project notes)
- Daytona — [Daytona persistence](https://www.daytona.io/docs/en/persistence.md):
  - VM sandboxes support pause with memory intact, "hot" snapshots (filesystem plus memory) and forks. Container sandboxes cannot pause, and their memory is cleared on every stop.
  - VMs auto-pause after 60 min of inactivity. Containers auto-stop after 15 min and are auto-archived after 7 days stopped (30 days maximum).
- Vercel Sandbox snapshots hold only the filesystem. Persistent sandboxes take one automatically on stop. Taking a snapshot stops the session. Snapshots are stored per region and expire 30 days after last use. — [Vercel snapshots](https://vercel.com/docs/sandbox/concepts/snapshots)
- Morph:
  - Its snapshots are "immutable point-in-time copies of both memory and disk state". — [Morph snapshot docs](https://cloud.morph.so/docs/documentation/instances/creating-snapshot) (search summary)
  - Morph claims snapshot, branch and restore "in under 250ms" (vendor claim). — [Morph docs](https://cloud.morph.so/docs/developers) (earlier project notes)
  - The November 2024 Infinibranch beta post says its examples are "obsolete and have been retired". — [Morph blog](https://cloud.morph.so/docs/blog/authors/morph-team)
- CodeSandbox turns off memory snapshots for clones of VMs that contain secrets. — [CodeSandbox docs index](https://codesandbox.io/docs/learn/environment/vm) (search summary; weak source)

### Inferences

**Recommended design for this stack**
1. Upgrade to Firecracker 1.19 before building pause/resume. It has the dirty-tracking fixes, `drive_overrides`, `SharedMemfd` and the vCPU-register change. Rebuild all templates, because the snapshot format is now 13.0.0. Keep the 1.18 binary until no 1.18 snapshot is left. Record the Firecracker version, format version, host kernel and "host class" (CPU vendor/model/microcode, or the custom template used) in each snapshot's metadata, as E2B does for build metadata.
2. When restoring a sandbox from its template, pass `track_dirty_pages: true`.
3. Pause flow:
   - The guest helper runs a "freeze" hook (sync, flush application state).
   - `PATCH /vm Paused`, then `PUT /snapshot/create` with `snapshot_type: Diff`. The diff holds only pages written since the restore.
   - Build a full memory file cheaply: make a reflink copy of the template memfile, then run `snapshot-editor edit-memory rebase` with the diff. Only the dirty pages take new extents. Never write into the template memfile itself; it is mapped `MAP_PRIVATE` by live sandboxes and must not change.
   - The disk is already a per-sandbox reflink file. Stop the Firecracker process, mark the sandbox "paused" and stop compute billing.
   - Fallback: take a Full snapshot (about 0.5–4 s for 512 MB–4 GB at CodeSandbox's naive 1 s/GB).
4. Resume on the same host: start a new jail with the same relative file names (so path overrides are not needed), then `PUT /snapshot/load` with the File backend and `resume_vm: true`. The host agent reconnects vsock (guest listeners survive), then calls the existing `init`:
   - Step the clock; do not rely on `clock_realtime`.
   - Reseed the RNG (RNDADDENTROPY + RNDRESEEDCRNG for kernels before 5.18).
   - Push fresh tokens and identity.
   - Flush ARP / renew addresses.
   - Remount or reconnect network filesystems.

   Expected time: tens to hundreds of ms locally (Fly: a few hundred ms; E2B: about 1 s with its whole path).
5. Off-host copy of paused sandboxes, in the background:
   - Compress the memory diff in 8–64 KiB chunks (lz4 for speed, zstd for archive) and deduplicate against the template at 4 KiB.
   - Take the disk delta against the template disk (for example from the filesystem's shared-extent map, or by moving sandbox disks to the VPS NBD write-log path).
   - Encrypt per tenant, then upload with a chunk manifest.
   - A remote resume is allowed only on a host of the same class; otherwise do a filesystem-only resume (cold boot on the saved disk). E2B, Modal, Daytona and Vercel all offer that fallback.
6. Auto-pause on idle:
   - Idle means no running exec/PTY/file operation in the guest helper, no open proxied connection, and vCPU use under a few percent (from the jail cgroup's `cpu.stat`) for N minutes. Make it configurable, defaulting to 5–15 min (the market ranges from 30 s on Sprites and 300 s on Modal to 60 min on Daytona VMs).
   - Auto-resume when an API call or proxied request arrives, holding the request about 1–2 s.
   - If a memory pause fails (Firecracker error, disk full, guest agent not answering), fall back to a filesystem-only pause, as E2B does.
7. Later: a Go UFFD page server (borrow E2B's), for lazy resume from remote chunks, avoiding File-backend+balloon issues, and recording hot pages per template for REAP-style prefetch.

**Other inferences**
- `mincore`-based diffs need swap off, and WSL2 gives swap 25% of RAM by default. Volunteer hosts would need `swap=0` in `.wslconfig`, or the KVM dirty log, which costs speed.
- Paused-snapshot storage on S3/R2 is cheap: a 2 GiB guest compressed about 10× plus a 1 GiB disk delta is around 1.2 GB, roughly $0.02–0.03 a month. The real costs are pause latency, host disk for local copies, and upload bandwidth from home connections.
- A paused 4 GiB guest compressed about 10× (CodeSandbox-like) is about 400 MiB. At 20 Mbps upload that is about 3 minutes, so volunteer hosts should keep paused memory locally and not promise remote memory resume.
- Upgrades break old snapshots (every format MAJOR bump). That means either keeping old Firecracker binaries per snapshot, or turning old paused sandboxes into filesystem-only ones at upgrade time.
- Billing: paused = storage-only billing (Fly bills suspended machines like stopped ones). Pausing/resuming are short transition states, billed or not by policy.

**Main risks**
- Diff snapshots are a developer preview, so dirty-tracking bugs could cause silent memory corruption. Test with checksums of known guest buffers before and after.
- A failed load ends the Firecracker process. Always keep a filesystem-only fallback.
- Memory files contain tenant secrets in plain form. Encrypt them; never send them to volunteer hosts; consider turning off memory snapshots when secrets are present (CodeSandbox does this).
- Dirty tracking slows every sandbox somewhat and disables the benefit of huge pages.
- vsock and TCP resets break client sessions, so SDK clients must reconnect.
- Disk usage for paused sandboxes needs per-tenant quotas (Firecracker says integrators must enforce them).

**Rough effort (one engineer who knows the agent)**
- Same-host pause/resume plus auto-pause/auto-resume: M (3–4 weeks).
- Off-host upload plus cross-host resume within a host class plus fallback: another M (3–4 weeks).
- UFFD lazy remote paging and prefetch: L (2–3 months).

### Gaps
- No primary source gives Firecracker snapshot-creation time per GB on stated hardware, or diff-snapshot sizes for agent workloads. A community benchmark (forkd) came up in search, but its page returned 404 when fetched.
- Not confirmed whether Firecracker writes zero or discarded pages as holes in a Full snapshot memory file.
- Morph's mechanism (memory CoW, dedup, storage) is undocumented. Only vendor claims were found.
- The AWS SnapStart blog's chunk-latency numbers could not be re-read (the page did not render). The CodeSandbox 2024 post returned 403 in this session, so its figures come from earlier project notes.
- No reports were found on UFFD or diff-snapshot reliability inside WSL2 nested KVM or Lima nested KVM.
- A search snippet said Modal plans memory snapshots for Persistent Sandboxes in Q1 2027. The fetched page did not show this.

## 2. Fork/branch/clone of a running VM: how it works, performance and limits

### Takeaway
Forking means: snapshot the running VM (a brief pause), then restore it N times. The copies share memory pages copy-on-write, either through a `MAP_PRIVATE` file mapping or a UFFD server, and get copy-on-write disks (reflinks). Firecracker supports this on one host with no changes. The hard parts:
- making each copy unique (random numbers, IDs, network);
- keeping the parent memory file alive while children use it;
- page-cache and NVMe pressure;
- forking to another host.

Published numbers:
- CodeSandbox forks in about 1–2 s whatever the memory size.
- Morph claims under 250 ms (vendor claim).
- The zeroboot experiment forks in under a millisecond, but only for 1-vCPU VMs with no network.

### Cited Findings
- On load, Firecracker maps memory `MAP_PRIVATE` with on-demand paging, and writes go to anonymous copy-on-write memory. The memory file must stay unchanged for the VM's whole life. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- Resuming the same state more than once is "considered insecure" unless unique values are handled: the VMGenID race, the same `boot_id`, the `random-seed` file, and adding virtio-rng. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md); [random-for-clones.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/random-for-clones.md)
- Networking clones: put each clone in its own network namespace with the same TAP name, connected by a veth pair and NAT so every clone keeps the same guest IP, and flush the guest ARP cache. `network_overrides` can remap TAP names. — [Firecracker network-for-clones](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/network-for-clones.md) (earlier project notes)
- CodeSandbox:
  - 2022 clone steps: pause about 16 ms, save about 100 ms, copy-on-write copy of memory and disk about 800 ms, start about 400 ms, under 2 s in total. Disk copy-on-write on btrfs took about 50 ms. — [CodeSandbox 2022](https://codesandbox.io/blog/how-we-clone-a-running-vm-in-2-seconds)
  - 2023: a UFFD handler write-protects the parent and copies a page to the child before the parent writes to it. Average fork 921 ms and p99 1,833 ms, against 1,954 ms / 17,519 ms for the file-based approach. — [CodeSandbox 2023](https://codesandbox.io/blog/cloning-microvms-using-userfaultfd)
  - Both from earlier project notes.
- CodeSandbox docs give a fork time "within 2 seconds" and a resume of about 1.5 s. Together AI docs say about 3 s. — [CodeSandbox VM sandboxes](https://codesandbox.io/docs/learn/vm-sandboxes/overview); [Together Code Sandbox](https://docs.together.ai/docs/together-code-sandbox) (search summary)
- A CodeSandbox engineer said their first version used `MAP_PRIVATE`, and they "later moved to shared memory and userfaultfd because NVMe became the bottleneck". — [Hacker News thread on zeroboot (mirror)](https://sites-zeta.vercel.app/item/47412569)
- zeroboot — [same thread](https://sites-zeta.vercel.app/item/47412569):
  - Apache-2.0, Rust, tested with Firecracker 1.12.
  - Each run is a new KVM VM backed by a `MAP_PRIVATE` mapping of the snapshot memory. Forks start in under a millisecond, use about 258 KB of RAM each (a commenter's figure), and about 1,000 ran at once on a $50 machine.
  - Limits: 1 vCPU, no networking yet, and forks share random-number state.
  - The author calls cross-node cloning unsolved and suggests "userfaultfd with remote page fetch".
  - Commenters warned that duplicated RNG state and shared memory weaken ASLR-style protections.
- E2B snapshots — [E2B snapshots](https://docs.e2b.dev/sandbox/snapshots.md):
  - "The sandbox is briefly paused during the snapshot process but automatically returns to running state", keeping the same ID.
  - Taking one "causes all active connections (e.g. WebSocket, PTY, command streams) to be dropped".
  - One snapshot can create many sandboxes.
  - Templates are "faster and more resource-efficient than snapshots" because template builds restart the guest OS before capture, which makes memory compact and prefetch effective.
- E2B "node-local parents": a sandbox restored from a parent that exists only on that node "first copies that parent's RAM pages and disk blocks into itself while the guest runs". The grace period defaults to 10 minutes. — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)
- Daytona VM forks copy the filesystem and memory into a separate sandbox. A parent "cannot be deleted while it has active fork children". — [Daytona persistence](https://www.daytona.io/docs/en/persistence.md)
- Vercel `Sandbox.fork` copies only the filesystem from the last saved snapshot. Forks "exclude unsaved changes from a running session and don't inherit drive mounts", and making a fresh snapshot stops the source session. — [Vercel snapshots](https://vercel.com/docs/sandbox/concepts/snapshots)
- Modal: "Snapshotting a Sandbox will currently cause it to terminate." — [Modal sandbox memory snapshots](https://modal.com/docs/guide/sandbox-memory-snapshots)
- Morph `branch(count=N)` creates one snapshot and N instances. — [Morph branch docs](https://cloud.morph.so/docs/documentation/instances/branch) (earlier project notes)
- Tensorlake's Firecracker fork adds "a snapshot memory export API that freezes a copy-on-write view of guest memory in a parked child process". A disk snapshot after a 100 MB change took 167 ms. — [Tensorlake blog](https://tensorlake.ai/blog/firecracker-disk-snapshots-o-changed-bytes)
- Cloud Hypervisor's `copyonwrite` restore mode lets VMs restored from one snapshot share the page cache, using reflinks on XFS or btrfs. — [Cloud Hypervisor snapshot_restore.md](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/snapshot_restore.md) (earlier project notes)
- CubeSandbox (Tencent, Apache-2.0) advertises "hundred-millisecond snapshots (full memory or FS-only), rollback to any checkpoint, and parallel state forking". — [CubeSandbox](https://github.com/TencentCloud/CubeSandbox)

### Inferences

**Recommended design for this stack.** The current template-restore path is already "fork from a template". A live fork reuses it with a snapshot of the running sandbox:
1. `POST /sandboxes/{id}/fork?count=N`.
2. Pause the source, take a Diff snapshot (pages since its restore), and resume the source. The pause window is short if the diff is small; dirty pages are written at disk speed.
3. Turn the diff into an immutable "fork point": a reflink copy of the parent memfile with the diff merged in (rebase), plus a reflink copy of the source disk taken while paused, plus the vmstate.
4. For each child: a new jail and network namespace (same guest IP behind NAT, as in Firecracker's clone guide), a reflink copy of the fork-point disk, and `PUT /snapshot/load` with the File backend. Read pages are shared through the host page cache.
5. Child `init`:
   - new hostname and machine-id; bind-mount a new `boot_id`;
   - new tokens and secrets;
   - RNG reseed;
   - clock step;
   - restart network-facing services if they cache their IP.
6. Count references to each fork point (parent memfile and disk) and delete it only when no child or snapshot uses it (Daytona's rule).
7. Keep forks on the parent's host. A fork on another host means shipping the fork point first (seconds to minutes) and only within the same host class.
8. Cap N per request and per host, because each child's private writes add memory.

**Other inferences**
- Forks copy every in-memory secret (API keys, OAuth tokens, SSH agent keys) into each child. The fork API should either require the guest helper to rotate tokens in `init`, or refuse memory forks for sandboxes marked as holding secrets and offer a filesystem-only fork (Vercel-style).
- Chains (forks of forks) build up layers. Folding a child into its own full memfile in the background (E2B's node-local fold) keeps restore cost flat.
- If many children restore at once and the page cache is cold, NVMe reads become the bottleneck (CodeSandbox). Keep fork points on local NVMe, or pre-read the hot pages.

**Main risks**
- Uniqueness bugs: duplicate random numbers or tokens, and the same SSH host keys in every child.
- Memory growth as children dirty pages.
- Leaked fork-point files.
- Network identity clashes if the namespace isolation is skipped.

**Rough effort:** S–M (1–3 weeks) once pause/resume exists.

### Gaps
- No independent benchmark of Morph Infinibranch, and no public details of its design.
- No published data on how Firecracker's File backend behaves under heavy fork storms (dozens of children from one memfile).

## 3. Persistent volumes: what Firecracker supports, approaches, what vendors offer, and snapshot pitfalls

### Takeaway
Firecracker has no virtio-fs and no stable hot-plug:
- Drives must be declared before boot, so in this stack they must be baked into the template snapshot.
- `PATCH /drives` can swap a declared drive's backing file and size, but only on a cooperative guest.
- PCI hot-plug is a developer preview behind the optional PCI transport.
- vhost-user-blk cannot be snapshotted.

So a volume is either a pre-declared spare virtio-blk slot pointed at a volume image (local, NBD-backed, reflink-versioned), or a network filesystem inside the guest: NFS (E2B), FUSE over S3 (Daytona, Vercel), or JuiceFS (the model behind Fly Sprites). Every vendor limits volumes when snapshots are involved: mounts fixed at create time, volumes left out of snapshots, one writer at a time.

### Cited Findings
- Firecracker's FAQ lists its emulated devices as virtio-net, virtio-balloon, virtio-block and virtio-vsock, plus a serial console and a keyboard controller. There is no filesystem-sharing device. — [Firecracker FAQ](https://github.com/firecracker-microvm/firecracker/blob/main/FAQ.md)
- Later devices are virtio-pmem (v1.14) and virtio-mem memory hot-plug (v1.14), not virtio-fs. — [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md)
- firecracker-containerd says Firecracker "does not enable any filesystem-level sharing". — [firecracker-containerd snapshotter doc](https://github.com/firecracker-microvm/firecracker-containerd/blob/main/docs/snapshotter.md) (earlier project notes)
- `PATCH /drives` "only updates the emulation layer block device properties, path and length". The guest driver then resizes the disk. Supported use needs a cooperative guest: the "guest did not mount the device" and does not touch `/dev/vdX` during the update. The update is not atomic. — [patch-block.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/api_requests/patch-block.md)
- PCI hot-plug — [CHANGELOG](https://github.com/firecracker-microvm/firecracker/blob/main/CHANGELOG.md):
  - Hot-plug and unplug of block devices over PCI came as a developer preview in v1.16 and needed a manual bus rescan.
  - v1.19 added PCIe hot-plug auto-discovery (`pcie_hotplug_ports`).
  - The PCI transport has been optional since v1.13.
- CVE-2026-5747 (High) was an out-of-bounds write in the optional virtio-PCI transport (1.13.0–1.14.3 and 1.15.0). — [GHSA-776c](https://github.com/firecracker-microvm/firecracker/security/advisories/GHSA-776c-mpj7-jm3r) (earlier project notes)
- vhost-user block — [block-vhost-user.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/api_requests/block-vhost-user.md):
  - It is a developer preview, and "snapshotting is not supported for microVMs that have vhost-user devices configured".
  - Page faults on shared memory are "up to 24%" slower.
  - The backend runs outside the jailer and needs its own sandbox.
- `drive_overrides` (v1.19) at load needs "the same contents", so it relocates files; it cannot swap one volume for another. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- virtio-pmem — [pmem.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/pmem.md):
  - It can be the root device, read-only, or mounted with DAX.
  - Several VMs can share one backing file, but this "is not recommended" because of side channels.
  - The guest memory region must be 2 MB-aligned.
  - Snapshots record the pmem configuration (`pmem_overrides`).
  - Example: a 128 MB VM uses about 120 MB of RSS without DAX and about 96 MB with DAX.
- E2B volumes:
  - Private beta. Mounted "when creating" a sandbox.
  - "Mounts are set at sandbox creation. You can't add or replace mounts through resume, connect, or fork."
  - "Volumes can be deleted while mounted", which can stop paused sandboxes from resuming.
  - "The API and SDKs do not support snapshots, server-side copies, or read-only mounts."
  - Known problems: "File locking can hang"; "File metadata caching is disabled" (small files are slow); permission bits are not enforced between Linux users; "Stale file handles can occur" (ESTALE); file watchers miss outside changes; `df` is wrong.
  - Sources: [E2B volumes](https://docs.e2b.dev/volumes.md); [E2B mount](https://docs.e2b.dev/volumes/mount.md); [E2B volume limitations](https://docs.e2b.dev/faq/volumes-beta-limitations.md)
- In E2B's runtime, volumes are served over NFS. `/init` passes NFS exports as `/lifecycle_id/volume_name`, and a proxy checks the lifecycle before allowing a mount. — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)
- Daytona:
  - Volumes are "S3-backed mounts that persist independently of any sandbox". GPU sandboxes are deleted on stop, so results belong on volumes. — [Daytona persistence](https://www.daytona.io/docs/en/persistence.md)
  - Volumes are FUSE-based, a sandbox can mount several, several sandboxes can share one, subpath mounts work, and outside buckets mount with `mount-s3`. — [Daytona volumes](https://daytona.io/docs/en/volumes) (search summary)
- Modal: Volumes are recommended for datasets of 1 TiB or more; Modal "advises against creating one Volume per Sandbox or agent session"; filesystem snapshots leave out mounted Volumes. — [Modal persistence](https://modal.com/docs/guide/sandbox-persistence.md); [Modal VM memory snapshots](https://modal.com/docs/guide/vm-memory-snapshots)
- Vercel Drives — [Vercel Drives](https://vercel.com/docs/sandbox/concepts/drives):
  - "One sandbox can write to a drive at a time." Many sandboxes can read through read-only drive snapshots (named, or ephemeral at mount time), and a drive can be forked into a new writable drive.
  - Up to 4 drives per sandbox, mounted at creation. The drive's region must match.
  - "NVMe speed writes and cache hit reads, slower cache miss reads".
  - 1 TiB by default on paid plans, with a 16 TiB maximum quota.
- Vercel supports FUSE drivers (it shows `mount-s3`). It warns that passing credentials "exposes them inside the sandbox" and recommends a signing proxy that gets credentials through OIDC outside the sandbox. — [Vercel mount remote storage](https://vercel.com/docs/sandbox/examples/mount-remote-storage)
- Fly volumes sit on one server: "It is not network storage." — [Fly volumes](https://docs.fly.io/volumes/overview)
- The Fly Sprites root filesystem is "a very hacked-up JuiceFS": data chunks on S3-compatible storage, metadata in SQLite made durable with Litestream, and a sparse 100 GB NVMe read-through cache. "Nothing depends on local storage." — [Fly blog](https://fly.io/blog/design-and-implementation/)
- Mountpoint for S3 behaviour — [mountpoint-s3 SEMANTICS.md](https://github.com/awslabs/mountpoint-s3/blob/main/doc/SEMANTICS.md):
  - Writes must be sequential; there are no random writes.
  - Overwrites need `--allow-overwrite` plus `O_TRUNC`.
  - Appends and atomic rename work only on S3 Express One Zone. Directory rename works on no bucket type.
  - No hard links or symlinks, no POSIX locks, no chmod/chown.
  - One writer per file, with no coordination between mounts.
  - Metadata may be stale for up to 1 s by default, or the cache TTL if caching is on.
- JuiceFS (Community) — [JuiceFS architecture](https://juicefs.com/docs/community/architecture/):
  - Made of a client, a metadata engine (Redis, TiKV, MySQL, PostgreSQL or SQLite) and object storage.
  - 64 MB chunks and 4 MB blocks.
  - "Strong consistency guarantees", with caching options that can loosen them.
- CubeSandbox offers an "E2B-compatible Volume framework" with live hot-attach and plugins for S3, JuiceFS, NFS and COS. — [CubeSandbox](https://github.com/TencentCloud/CubeSandbox)

### Inferences

**The main snapshot pitfall.** The guest caches a mounted block volume in its own memory (page cache, ext4 metadata and journal). Since Firecracker does not snapshot disks, a memory snapshot and its block volumes must be versioned together. If the volume changes between pause and resume (another sandbox wrote to it, or it was rolled back), resuming the memory snapshot can corrupt the filesystem. Rules that follow:
- A block volume has exactly one writer.
- Its exact state is captured at pause (a reflink copy) next to the memory file.
- Forks get a copy (or read-only access), never a shared writable mount.

This matches Vercel's one-writer rule and E2B's "no new mounts on resume or fork". Network filesystems avoid the corruption (the server holds the truth) but break across pause/resume/fork: TCP connections drop (E2B's ESTALE) and forks become two writers.

**Recommended design for this stack**
1. Every template declares K spare virtio-blk drives (for example `vdb`–`vde`, read-write), backed by tiny placeholder files inside the jail, and never mounted by the guest at template time.
2. When creating or resuming with a volume, the host agent links or bind-mounts the volume image into the jail and calls `PATCH /drives/{id}` (new `path_on_host`, new size). The guest helper then mounts the device by label over vsock. Detaching works the same way in reverse (unmount, then point back at the placeholder).
3. Volume storage tiers:
   - Trusted servers: an ext4/xfs image in the reflink store. Volume snapshots and forks become instant reflinks.
   - Durability and moving between hosts: reuse the VPS path (agent-served NBD with a write log, changed blocks to S3 every minute). This means the NBD device node must be usable inside the locked-down Podman container and jail (`--device` pass-through), which needs checking.
4. One read-write attachment per volume, enforced by a control-plane lease with fencing. Read-only snapshot mounts (reflink plus the drive's read-only flag) for sharing, like Vercel's drive snapshots.
5. Object-store mounts as an optional in-guest recipe (`mount-s3` for datasets and artifacts, JuiceFS for POSIX-ish workspaces). Credentials stay out of the sandbox through the platform's egress proxy, which signs requests (Vercel pattern). After resume or fork, the guest helper restarts the FUSE daemon.
6. Avoid PCI hot-plug (preview, opt-in transport with a 2026 CVE) and vhost-user-blk (no snapshots) for now.
7. A volume deleted while a paused sandbox still uses it should block deletion or turn that sandbox into a filesystem-only one (E2B shows the failure mode).

**Main risks**
- The guest could mount a placeholder device early. Mitigation: keep placeholders zero-sized, and treat it as harmless because it is the guest's own device.
- `PATCH /drives` on a restored VM is not explicitly documented as tested.
- NBD device access inside the hardened container.
- A host crash during a volume write leaves the guest filesystem inconsistent. ext4 journal replay handles it on cold boot, but not on memory resume.

**Rough effort:** M (3–5 weeks) for block volumes with placeholders, leases, snapshots and forks; S (about 1 week) for documented object-store mount recipes plus the signing proxy.

### Gaps
- Modal CloudBucketMount and Modal Volume internals were not checked in this session.
- No document confirms that `PATCH /drives` works on a microVM restored from a snapshot (expected, not verified).
- Whether Daytona volumes use mountpoint-s3 or their own FUSE client is not confirmed. E2B's volume storage backend ("belt…") is undescribed.
- No official Firecracker statement or roadmap item on virtio-fs was found. Its absence comes from the FAQ device list and the changelog.

## 4. Surviving host loss: checkpoints to object storage, restart-elsewhere semantics, what vendors promise, continuous vs periodic cost

### Takeaway
No major sandbox vendor promises to keep a running sandbox's memory through a host failure. What survives:
- the last snapshot that finished uploading (E2B paused sandboxes);
- or the filesystem kept in object storage (Fly Sprites, Modal Persistent Sandboxes, Vercel auto-snapshots, Daytona archive).

Fly's own volumes are host-local and lost with the drive unless the app replicates them. For this stack, the VPS NBD write log already gives about 1-minute RPO for disks. Applying it to sandbox root disks and volumes, plus a cold boot elsewhere, gives Sprite-like durability. Memory checkpoints stay opportunistic (on pause or auto-pause), because uploading memory continuously is too heavy.

### Cited Findings
- Fly volumes — [Fly volumes](https://docs.fly.io/volumes/overview):
  - "Fly.io does not automatically replicate data among the volumes on an app."
  - If the drive fails with no second copy, "the data is lost".
  - Daily block-level snapshots are kept 1–60 days (5 by default) and "may not have your latest data".
  - "Always provision at least two volumes per app", and snapshots "shouldn't be your primary backup method".
- Fly Machine suspend snapshots are thrown away when the machine "migrates to another host", during maintenance, or after corruption. The machine then cold-starts with its volume data intact. — [Fly suspend/resume](https://docs.fly.io/reference/suspend-resume)
- Fly Sprites store state in object storage, so they "migrate (or recover from failed physicals) trivially". The filesystem survives warm stops, cold stops and host moves unless the disk is ephemeral. Recovery time and possible loss of unflushed writes are not stated. — [Fly blog](https://fly.io/blog/design-and-implementation/); [Sprites lifecycle](https://docs.fly.io/sprites/concepts/lifecycle)
- E2B — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md):
  - Snapshots are cached locally and uploaded in the background, and "a failed upload's local copy stays until its TTL expires".
  - Shutdown waits for in-flight pauses, so "a deploy cannot cut a snapshot short".
  - Caches start empty after a restart.
  - No procedure for a node failure is described.
  - "Checkpoints for migration" serve changed RAM straight from the paused guest's memory, at a rate set by `migration-checkpoint-transfer-mibps`.
- Modal: a Persistent Sandbox resumes from its filesystem snapshot "possibly on a different host". Failures show up only as termination reasons (`platform_error`; `preempted` applies to GPU sandboxes only). — [Modal persistence](https://modal.com/docs/guide/sandbox-persistence.md); [Modal lifecycle](https://modal.com/docs/guide/sandbox-lifecycle.md)
- Daytona archives container filesystems to object storage, and a stopped VM moves its filesystem to "nearby storage". Runner failure is not covered. — [Daytona persistence](https://www.daytona.io/docs/en/persistence.md)
- Vercel stores snapshots in the region where they were made. On failover, it loads the snapshot from the closest region that has it. — [Vercel snapshots](https://vercel.com/docs/sandbox/concepts/snapshots)
- Salad: "Machines can be interrupted without warning… No advance notification events." — [Salad architectural overview](https://docs.salad.com/container-engine/explanation/core-concepts/architectural-overview) (earlier project notes)
- Tensorlake: a snapshot costs time in proportion to changed bytes. A pause under write load took 219 ms, but the first PostgreSQL checkpoint paused for 3–6 s because "our pause flushes unsynced overlay pages". — [Tensorlake blog](https://tensorlake.ai/blog/firecracker-disk-snapshots-o-changed-bytes)
- Prices:
  - Cloudflare R2 Standard storage is $0.0185/GB-month (rising from $0.015; pay-as-you-go plans started before 1 Jan 2027 keep $0.015 until 15 Mar 2027). Class A operations cost $4.50 per million, Class B $0.36 per million, and egress is free. — [R2 pricing](https://developers.cloudflare.com/r2/pricing/)
  - S3 Standard is $0.023/GB-month for the first 50 TB, and PUT/COPY/POST/LIST cost $0.005 per 1,000 (secondary sources). — [usage.ai](https://www.usage.ai/blogs/aws/s3-pricing/); [Upstash 2026](https://upstash.com/blog/aws-s3-pricing-explained-2026)
  - S3 GET costs $0.0004 per 1,000 and data transferred in is free. — [AWS S3 pricing](https://aws.amazon.com/s3/pricing/)

### Inferences

**Cost arithmetic (my calculation from the prices above)**
- Continuous replication, uploading one object of changed blocks per minute whenever the disk is dirty:
  - 60 × 24 × 30 = 43,200 PUTs a month, which is about $0.22 on S3 or $0.19 on R2 per always-busy sandbox.
  - Storing a 10 GB disk plus deltas: about $0.23/month on S3, $0.15–0.19 on R2.
  - Restores to non-AWS hosts are free on R2 (S3 internet egress was not checked).
  - Bandwidth equals changed bytes only. Idle sandboxes cost nothing extra.
- Periodic memory checkpoints of a 2 GiB guest every 15 minutes:
  - Each one pauses the VM (about 8 s at E2B's 4 s/GiB).
  - Even at about 10× lz4 compression (CodeSandbox's example), that is about 200 MiB × 96 ≈ 19 GiB of upload a day per sandbox, about 2.3 hours a day at 20 Mbps.
  - Not workable as continuous protection; fine only on idle auto-pause.

**Recommended design for this stack**
1. Move sandbox root disks from "reflink copy" to the VPS-style disk path: an NBD-served copy-on-write overlay on the read-only template base, with the write log shipping changed blocks to S3/R2 every minute. Template blocks are already in object storage once. This is E2B's NBD-overlay design plus the existing replication. Start with an opt-in "durable sandbox" flag so ephemeral sandboxes keep the fast reflink path.
2. The control plane holds a per-sandbox lease tied to host heartbeats. When a host goes quiet, it fences the old host (reuse the VPS cut-off and fencing logic so a returning host cannot keep writing), places the sandbox on a healthy host, and cold-boots it from the template kernel and rootfs layout plus the latest replicated disk, fetching blocks lazily.
3. Paused sandboxes count as safe only after their memory and disk upload finishes. Until then, show "paused (local only)".
4. What to promise users (matching the industry): "If a machine fails, your sandbox restarts on another machine with its files as of about 1–5 minutes ago. Running processes and memory are lost. Paused sandboxes resume normally once their snapshot is uploaded."
5. RPO is about 1 minute plus any upload backlog. Earlier project analysis found a 500 MB burst at 10–50 Mbps takes 1.5–7 minutes to drain on home links. RTO is lease timeout plus placement plus about 1–3 s of cold boot plus lazy-fetch warm-up.

**Main risks**
- Split brain without strict fencing.
- NBD adds write latency to every sandbox.
- Upload backlog on busy sandboxes.
- Restoring a disk that was taken mid-write: crash-consistent only, so ext4 journal replay is needed, and the first database checkpoint can be slow (Tensorlake).
- Cost of keeping many idle durable disks.

**Rough effort:** M–L (4–8 weeks), most of it reusing the VPS disk code: NBD overlay for sandboxes, lease and fencing, restart orchestration, UI states.

### Gaps
- No vendor publishes a numeric RPO or RTO for sandboxes after a host failure.
- S3 internet-egress prices were not checked on the official page (it did not render its tables).

## 5. Volunteer/spot tier on untrusted home machines: WSL2 hardening, power and idle detection, eviction, result checks, host trust in other networks, nested-virtualization reliability

### Takeaway
Treat volunteer PCs as spot capacity with effectively no eviction notice:
- Windows gives apps about 2 s at suspend.
- Modern Standby can wedge WSL2 until a reboot.
- Nested KVM exists only on Windows 11 x86 and on M3+ Macs with macOS 15+.
- The mix of CPUs and host kernels means memory snapshots cannot move between machines.

The workable design:
- a dedicated, hardened WSL2 distro (automount and interop off, swap off, fixed limits);
- run only on AC power while the user is idle;
- replicate disks off the host continuously;
- restart elsewhere with a filesystem-only resume;
- never put secrets or trusted tenants' memory snapshots there;
- check results by sampling or replication (BOINC's adaptive replication costs about 5–10%).

### Cited Findings
- WSL configuration — [Microsoft Learn: WSL config (updated 16 Oct 2026)](https://learn.microsoft.com/en-us/windows/wsl/wsl-config):
  - `wsl.conf`: `[automount] enabled` defaults to true (it mounts `C:` at `/mnt/c`); `mountFsTab` defaults to true; `[interop] enabled` defaults to true (launching Windows programs) and `appendWindowsPath` to true; `[boot] systemd` defaults to false.
  - `.wslconfig` `[wsl2]`:
    - `memory` defaults to 50% of RAM, `processors` to all, `swap` to 25% of RAM (0 turns it off).
    - `nestedVirtualization` defaults to true but is Windows 11 only.
    - `vmIdleTimeout` is 60,000 ms.
    - `networkingMode` defaults to NAT (also none/mirrored/consomme).
    - `firewall` defaults to true and applies Windows and Hyper-V firewall rules to WSL traffic (Windows 11 22H2+).
    - `guiApplications` and `gpuSupport` default to true.
  - `[general] instanceIdleTimeout` is 15,000 ms (-1 turns off auto-shutdown).
  - Changes take effect only after the VM fully stops (the "8 second rule").
- KVM in WSL is x86 only. WSL on ARM64 cannot run KVM because it boots at EL1. The WSL 6.18 kernel config ships KVM modules. — [boxofcables.dev](https://www.boxofcables.dev/build-a-custom-wsl-2-kernel-in-2026/) (earlier project notes). Firecracker validates host kernel 6.18 from v1.16.0. — [kernel-policy.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/kernel-policy.md)
- Sleep problems:
  - WSL2 can enter an "unrecoverable zombie state after sleep/wake". The trace points to Modern Standby entry, and the "only working recovery" is a full reboot. — [microsoft/WSL #14005](https://github.com/microsoft/WSL/issues/14005)
  - After update KB5135566, one host froze entering Modern Standby "6 times in ~30 hours" with a WSL VM running. — [microsoft/WSL #42269](https://github.com/microsoft/WSL/issues/42269)
  - WSL2-to-Windows TCP connections are not restored after sleep. — [microsoft/WSL #4992](https://github.com/microsoft/WSL/issues/4992)
  - All three from earlier project notes.
- Clock:
  - Ubuntu says WSL time-sync problems were fixed by a kernel patch that makes Hyper-V time samples trigger an immediate sync, and warns of skew if chrony uses different servers from Windows. — [Ubuntu WSL time sync](https://documentation.ubuntu.com/wsl/stable/explanation/time-sync/) (search summary)
  - Drift has been reported coming back. The `wsl-clock` scheduled task, triggered on resume from hibernation, is a known workaround. — [wsl-clock](https://awesome.ecosyste.ms/projects/github.com%2Fstuartleeks%2Fwsl-clock) (search summary)
- Windows power and idle APIs:
  - `PBT_APMSUSPEND`: "the system allows approximately two seconds for an application to handle this notification". — [Microsoft Learn PBT_APMSUSPEND](https://learn.microsoft.com/en-us/windows/win32/power/pbt-apmsuspend) (search summary)
  - The 2-second limit is hard-coded, has been 2 s instead of 20 s since Vista, and applies to applications, not drivers. — [The Old New Thing](https://devblogs.microsoft.com/oldnewthing/20111124-00/?p=9043) (search summary)
  - `SYSTEM_POWER_STATUS.ACLineStatus` is 0 for offline, 1 for online, 255 for unknown. `BatteryFlag` has high/low/critical/charging/no-battery bits. `SystemStatusFlag` shows battery saver, with change notifications through `RegisterPowerSettingNotification(GUID_POWER_SAVING_STATUS)`. — [Microsoft Learn SYSTEM_POWER_STATUS](https://learn.microsoft.com/en-us/windows/win32/api/winbase/ns-winbase-system_power_status)
  - `GetLastInputInfo` "does not provide system-wide user input information across all running sessions", only for the calling session, and its tick count "is not guaranteed to be incremental". — [Microsoft Learn GetLastInputInfo](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-getlastinputinfo)
- How other networks run home machines (all earlier project notes):
  - Salad runs "Salad Enterprise Linux" in WSL2. It needs "an interactive desktop session" (WSL cannot start at the sign-in screen or over Remote Desktop). It starts work after the PC is idle (10 min by default) and stops when the user is active, losing the running job. It keeps the PC awake only on AC power. It gives no advance notice of interruption. Node reliability is 90–95%. — [Salad WSL](https://support.salad.com/guides/your-pc/what-is-wsl/); [Salad auto start](https://support.salad.com/guides/using-salad/how-to-enable-auto-start/); [Salad disable sleep](https://support.salad.com/guides/using-salad/how-to-disable-sleep-mode/); [Salad architecture](https://docs.salad.com/container-engine/explanation/core-concepts/architectural-overview); [Salad FAQs](https://docs.salad.com/container-engine/explanation/core-concepts/faqs)
  - Salad: "If a host machine tries to access the linux environment, we automatically implode the environment and blacklist the machine". It also uses Falco monitoring and passes secrets only at runtime. — [Salad FAQs](https://docs.salad.com/container-engine/explanation/core-concepts/faqs)
  - BOINC: owner settings "suspend when computer is in use", "suspend when on battery" and CPU-percent caps. — [BOINC computing preferences](https://github.com/BOINC/boinc/wiki/Computing-preferences)
  - BOINC result checks: redundancy with a majority quorum. Plain replication costs "at least 50%" of CPU. Adaptive replication skips copies for hosts with 10 valid results in a row, cutting overhead to "perhaps only 5% or 10%". — [BOINC JobIn](https://github.com/BOINC/boinc/wiki/JobIn); [BOINC adaptive replication](https://github.com/BOINC/boinc/wiki/Adaptive-Replication)
  - BOINC warns that "the whole Windows filesystem is accessible from WSL". — [BOINC Docker and WSL](https://github.com/BOINC/boinc/wiki/Docker-and-WSL)
  - Vast: Unverified, Verified and Secure Cloud tiers, and "Hosts can technically access files on their machines. For sensitive data, use verified datacenters." — [Vast find and rent](https://docs.vast.ai/guides/instances/choosing/find-and-rent); [Vast manage instances](https://docs.vast.ai/guides/instances/manage-instances)
  - Golem limits provider egress to an allow-list by default. — [Golem outbound settings](https://docs.golem.network/docs/providers/configuration/outbound). Its 2026 security review found the critical bug in file-transfer handling, not in the VM. — [Golem security review](https://blog.golem.network/golem-network-security-review-update/)
- Apple silicon:
  - Nested virtualization needs "Apple Silicon M3+ and macOS 15+". — [apple/container MachineCapabilities.swift](https://github.com/apple/container/blob/main/Sources/ContainerCommands/Machine/MachineCapabilities.swift) (earlier project notes)
  - Lima's `vz` driver supports `nestedVirtualization` only on M3+ with macOS 15+. — [DeepWiki: Lima macOS features](https://deepwiki.com/lima-vm/lima/16.2-macos-specific-features) (secondary)
  - Colima says the setting "is silently ignored" without M3+ and macOS 15+. — [DeepWiki: Colima vz](https://deepwiki.com/abiosoft/colima/7.2-vz-(virtualization.framework)) (secondary)
  - Lima's own vz page lists only "Lima >= 0.14, macOS >= 13.0" and no Intel-on-ARM guests. — [Lima vz](https://lima-vm.io/docs/config/vmtype/vz/)
- Firecracker on Macs:
  - Firecracker's maintainers "do not plan to support macOS any time soon". `/dev/kvm` inside a Linux VM on an M3 or newer with macOS 15 "runs Firecracker unmodified".
  - Upstream snapshots "only restore onto a matching architecture and Firecracker version".
  - Apple VZ snapshot saving failed with `VZErrorInternal` for third parties, without a private entitlement.
  - Source: [Encore blog, Aug 2026](https://encore.dev/blog/firecracker-apple-silicon)
- Firecracker on arm64: no restore between GICv2 and GICv3; ARM CPU templates need a host kernel patch (Linux 6.15+ for implementation ID registers); VMGenID on ARM needs DeviceTree support. — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md); [cpu-templates.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/cpu_templates/cpu-templates.md); [random-for-clones.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/random-for-clones.md)
- microsandbox runs microVMs natively on "macOS on Apple Silicon" and "Windows with WHP enabled", with no nesting. — [microsandbox](https://github.com/superradcompany/microsandbox)

### Inferences

**Recommended design for this stack**
1. A dedicated WSL distro just for the host agent, separate from the owner's dev distro, with:
   - `wsl.conf`: `[automount] enabled=false`, `mountFsTab=false`, `[interop] enabled=false`, `appendWindowsPath=false`, `[boot] systemd=true`.
   - `.wslconfig`: fixed `memory` and `processors` caps, `swap=0` (which also makes `mincore` diffs possible), `firewall=true` with Hyper-V firewall rules blocking the owner's LAN, `guiApplications=false`, `gpuSupport=false` unless GPUs are offered.
   - Egress only through the platform's WireGuard gateway, not the owner's home IP.
   - Firecracker plus jailer inside, as today.
2. A small Windows-side helper running in the user's session, because `GetLastInputInfo` is per session. It reports AC/battery/battery-saver changes, user idle time and suspend/resume events to the WSL agent over a local channel.
   - Accept work only when on AC power, battery saver is off, and the user has been idle for X minutes (Salad's default is 10).
   - On user activity: stop taking work, and pause or evict within seconds.
   - Use `SetThreadExecutionState` to stay awake only while on AC.
3. Treat suspend (2 s notice) and Modern Standby as eviction. Nothing useful can be snapshotted in 2 s. After resume, run a health check (vsock, KVM, clock) and restart WSL if it is wedged, then return capacity to the pool.
4. State: disks replicate off the host continuously (section 4). Memory snapshots stay local only, with a pause-in-place on short idle. Restart on another machine is filesystem-only. Never let memory snapshots of trusted tenants reach volunteer hosts; tenants must opt in to the volunteer tier.
5. Host classes for templates: build templates on each volunteer machine (cold boot plus setup locally) instead of shipping memory snapshots. WSL kernel updates arrive through the Store, so a local memory snapshot may not survive a WSL update. Re-check the kernel version before each restore and fall back to a cold boot.
6. Trust and result checks:
   - Sell as "spot, non-confidential".
   - For batch agent jobs (eval runs, test runs), re-run a random sample on trusted hosts and score hosts BOINC-style, with adaptive replication for good hosts.
   - For interactive sandboxes, checking results is not possible; allow only low-value, non-secret workloads.
   - Ban hosts that tamper (Salad-style) and pay hosts with delay, so cheating can be clawed back.
7. Macs: M3+ with macOS 15+ only, through Lima vz with nested virtualization. They form a separate arm64 host class with separate templates. M1/M2 Macs are out, or would need a different runtime such as microsandbox/libkrun, with a weaker isolation model.

**Main risks**
- The owner has admin rights and can read guest memory. There is no protection without a TEE.
- Residential-IP abuse if egress is not gated.
- Laptops sleeping often (Salad's 90–95% availability is for gaming desktops).
- WSL wedges that need a reboot.
- Owner complaints (heat, battery).
- Legal and payout complexity.

**Rough effort:** L (2–3 months) for the Windows helper, hardened distro installer, eviction and health handling, sampling verification and host scoring. Most of the state machinery reuses sections 1 and 4.

### Gaps
- No reports were found on Firecracker snapshot/restore or UFFD reliability inside WSL2 nested KVM, or inside Lima nested KVM on M3/M4.
- Not checked whether Hyper-V exposes the same CPUID to WSL2 on two PCs with the same CPU model and BIOS (this matters for sharing snapshots between identical volunteer machines).
- The GIC version, timers and performance of nested KVM on Apple silicon are undocumented in what was found.
- No data on how often volunteer laptops sleep, or on session lengths.

## 6. Open-source code worth reusing: license and status

### Takeaway
For a Go agent, the most reusable code is E2B's runtime (the repo formerly `e2b-dev/infra`, now shown as `e2b-dev/runtime`; Apache-2.0; Go). It has a UFFD page server, an NBD copy-on-write rootfs, diff headers, chunked object storage, an NFS volume proxy and auto-pause logic. The Firecracker org archived its Go SDK, firecracker-containerd and firectl on 10 Nov 2026 with no replacement, so write a thin REST client or fork the SDK. Others:
- flintlock: MPL-2.0, active.
- microsandbox: Apache-2.0, beta, runs natively on Mac and Windows.
- CubeSandbox: Apache-2.0, E2B-compatible, its own Cloud-Hypervisor-derived VMM.
- arrakis: AGPL-3.0, no push since mid-2025.
- drafter: AGPL-3.0, archived.
- ignite: archived.

### Cited Findings
- `github.com/e2b-dev/infra` now shows the name `e2b-dev/runtime`, described as "The runtime behind every E2B stack: Cloud, Enterprise, and your own machine". It is Apache-2.0, written in Go, not archived, with 8,725 commits. "Embed" is a single-host package shipped as Terraform for GCP, AWS and Azure. It "needs Linux with KVM". — [GitHub e2b-dev/infra](https://github.com/e2b-dev/infra)
- E2B package layout: `packages/orchestrator/pkg/sandbox/` with `fc/`, `uffd/`, `nbd/`, `rootfs/`, `block/`, `template/` and `network/`; `pkg/volumes/`; and `packages/shared/pkg/storage`. — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)
- firecracker-go-sdk — [firecracker-go-sdk](https://github.com/firecracker-microvm/firecracker-go-sdk):
  - "Archived by the owner on Nov 10, 2026"; "no longer maintained".
  - It was built around firecracker-containerd, "which is being sunsetted".
  - "There are no alternative solutions to this project", and the README suggests forking. Apache-2.0.
- firecracker-containerd and firectl are archived (Apache-2.0, last push 2026-11-10, per GitHub API metadata fetched 26 Dec 2026). — [firecracker-containerd](https://github.com/firecracker-microvm/firecracker-containerd); [firectl](https://github.com/firecracker-microvm/firectl)
- Firecracker itself is Apache-2.0 and active (last push 23 Dec 2026, about 38.7k stars, GitHub API). Its tools include `snapshot-editor`, `cpu-template-helper` and an example UFFD handler. — [Firecracker repo](https://github.com/firecracker-microvm/firecracker); [snapshot-editor.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-editor.md); [UFFD doc](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/handling-page-faults-on-snapshot-resume.md)
- flintlock — [flintlock](https://github.com/liquidmetal-dev/flintlock):
  - MPL-2.0, supports Firecracker and Cloud Hypervisor.
  - Features include pause/resume and "Snapshot, restore and clone microVMs on a host (with overlay root volumes)". It is "backed by containerd".
  - No maintenance notice; last push 24 Dec 2026 (GitHub API).
- microsandbox — [microsandbox](https://github.com/superradcompany/microsandbox):
  - Apache-2.0, "still beta software".
  - Runs on Linux KVM, macOS Apple Silicon and Windows WHP.
  - Supports snapshots (`msb snap create`) and forking live sandboxes, and credits libkrun. About 9.6k stars.
- arrakis: AGPL-3.0, last push 2 Jun 2025 (GitHub API). — [arrakis](https://github.com/abshkbh/arrakis)
- loopholelabs/drafter ("A Compute Primitive Designed for Live Migration"): AGPL-3.0, archived, last push 13 Oct 2025 (GitHub API). — [drafter](https://github.com/loopholelabs/drafter)
- weaveworks/ignite: archived, last push 7 Dec 2023 (GitHub API). — [ignite](https://github.com/weaveworks/ignite)
- kata-containers: Apache-2.0, active (GitHub API). — [Kata Containers](https://github.com/kata-containers/kata-containers). Its 2026 security advisories were in virtiofsd configuration and the Dragonball VMM. — [GHSA-2gv2-cffp-j227](https://github.com/kata-containers/kata-containers/security/advisories/GHSA-2gv2-cffp-j227) (earlier project notes)
- cloud-hypervisor: active (last push 25 Dec 2026). The GitHub API reports no single SPDX license. — [cloud-hypervisor](https://github.com/cloud-hypervisor/cloud-hypervisor). It has `copy`/`ondemand`/`copyonwrite` restore modes, sparse memory files, live migration and virtio-fs. — [CH snapshot_restore.md](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/snapshot_restore.md) (earlier project notes)
- CubeSandbox (Tencent) — [CubeSandbox](https://github.com/TencentCloud/CubeSandbox):
  - Apache-2.0, "built on RustVMM and KVM"; its CubeHypervisor credits Cloud Hypervisor.
  - Compatible with the E2B SDK.
  - Snapshots (full memory or filesystem only), parallel forking, AutoPause/AutoResume (v0.5), cross-node pause/resume as a preview (v0.7–v0.8), volumes with hot-attach.
  - Latest release v0.9.0. It claims an average cold start "<60ms" on bare metal.
- zeroboot: Apache-2.0, copy-on-write forks for Firecracker 1.12. — [HN thread (mirror)](https://sites-zeta.vercel.app/item/47412569). Sabre is open source (OSDI'24). — [Sabre](https://www.usenix.org/conference/osdi24/presentation/lazarev)
- Storage clients (GitHub API, 26 Dec 2026):
  - mountpoint-s3: Apache-2.0, active. — [mountpoint-s3](https://github.com/awslabs/mountpoint-s3)
  - JuiceFS: Apache-2.0, active. — [JuiceFS](https://github.com/juicedata/juicefs)
  - geesefs: active, license shown as NOASSERTION. — [geesefs](https://github.com/yandex-cloud/geesefs)

### Inferences
- Firecracker client: write a small in-house Go client for the REST API calls this stack uses (machine-config, drives, vsock, snapshot create/load, `PATCH /vm`, `PATCH /drives`, `cpu-config`), generated from Firecracker's own swagger spec. Do not depend on the archived SDK. If you already use it, vendor and fork it. About 1 week.
- Borrow from E2B's runtime (Apache-2.0; keep license headers and NOTICE):
  - the UFFD handler (Go, with the Firecracker handshake and balloon-remove handling);
  - the block-diff header and mapping format;
  - the chunked object-storage reader with local cache;
  - the NBD copy-on-write server pattern;
  - the auto-pause fallback rules.

  Expect to adapt them; they are built around E2B's orchestrator and Postgres/Redis.
- Use Firecracker's own `snapshot-editor` for rebasing diffs, and `cpu-template-helper` to fingerprint host classes and write a custom template per class.
- Study flintlock and CubeSandbox for API and lifecycle ideas. Avoid AGPL code (arrakis, drafter) unless the license is acceptable. Use Cloud Hypervisor only as a reference (virtio-fs, copy-on-write restore, live migration) or a future second VMM.
- Rough effort: S (1–2 weeks) to adopt the client and tools. M (3–6 weeks) to bring in and harden E2B's UFFD and storage pieces.

### Gaps
- E2B runtime code was not audited past ARCHITECTURE.md (API stability, how tied it is to Postgres/Redis, test coverage). The date of the repo rename was not found.
- Cloud Hypervisor's license was not confirmed in this session (the GitHub API returned none). geesefs's license is unclear (NOASSERTION).
- microsandbox's VMM is not named on its page beyond credits to libkrun, and its snapshot design was not checked.
