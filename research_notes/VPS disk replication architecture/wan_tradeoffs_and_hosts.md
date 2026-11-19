# WAN replication trade-offs for a VPS disk on volunteer home hosts, and host constraints

Scope: replicating a running VM/container disk from a volunteer laptop or home server (home NAT, home internet, can vanish at any time) to an authoritative copy in AWS ap-southeast-2 (Sydney), optionally object storage. Covers: sync vs async vs hybrid, data-loss windows, bandwidth, compression and dedup, crash consistency, split brain, host (WSL2) constraints, Go libraries.

Note on "local measurement" citations: some findings were measured directly on the team's own dev laptop (Windows 11, WSL2, Lahore, PK, ISP AS151330 PLAY BROADBAND) on 2026-11-09. They are marked "[local measurement]". They are one sample from one machine, not survey data.

## 1. Sync vs async vs semi-sync: RPO/RTO, per-write cost at WAN RTT, and the "async writes, sync flush" hybrid

### Takeaway
Fully synchronous replication puts at least one network round trip on every acknowledged write. From Pakistan to Sydney the measured round trip is about 300 ms, not 20-80 ms, so full sync is ruled out. The established middle ground is to replicate ordinary writes asynchronously and make only flush/fsync (the "commit") wait for the remote ack, with a hard cap on how far the async lag can grow. PostgreSQL's `synchronous_commit` and DRBD protocol A with a congestion policy are the two well-documented versions of this. LINBIT's own decision rule is that a WAN link only works for continuous replication if peak (or average, with buffering) write rate fits the link. Otherwise you fall back to shipping snapshots on a schedule.

### Cited Findings
- **DRBD protocols (definitions):** In Protocol A, a write is complete once it reaches the local disk and is queued in the local TCP send buffer (async). In Protocol B, it is complete once the peer has it in memory (semi-sync). In Protocol C, it is complete once the peer's disk has acknowledged it (sync, so no data loss from a single-node failure, but it needs low-latency links). — [DRBD-user list quoting the user guide](https://lists.linbit.com/pipermail/drbd-user/2015-October/021867.html); [oneuptime 2026 RHEL cross-site guide](https://oneuptime.com/blog/post/2026-03-04-set-up-cross-site-rhel-replication-disaster-recovery/view)
- **Old anecdote on the cost of sync:** with 10 ms of added per-packet delay through a TCP proxy, Protocol C writes got progressively slower, up to 25x. — [DRBD-user, 2007](https://lists.linbit.com/pipermail/drbd-user/2007-October/007668.html) (old, but the physics has not changed)
- **Even async is capped by bandwidth:** LINBIT says a DR node behind a 40 Mb/s WAN link will "bottleneck your writes to 40Mb/s, even when using DRBD's asynchronous protocol A". This is because the TCP send buffer fills and writes block. DRBD Proxy acts as a RAM buffer to absorb bursts. — [LINBIT blog: long-distance replication with LINSTOR & DRBD Proxy](https://linbit.com/blog/demo-extending-linstor-managed-drbd-volume-linbit-dr-node/)
- **LINBIT decision rules for WAN replication** (quoted from the KB):
  - "If peak write rate ≤ sustainable WAN bandwidth → DRBD is sufficient."
  - "If average write rate ≤ sustainable WAN bandwidth → DRBD Proxy without compression is sufficient."
  - "If peak write rate ÷ compression ratio ≤ WAN bandwidth → DRBD Proxy with compression is effective."
  - If none of these hold: "use asynchronous backups, such as thin-provisioned volume snapshots shipped off-site on a schedule."
  - Measure I/O "over multiple days", including p99 bursts.
  - Size the buffer at "`peak_MiBps × burst_duration × 2`".
  - CPU cost: "0.5 cores per 200–300 MiB/s".
  - DRBD Proxy v4 needs Linux ≥ 5.6, and it does not encrypt traffic.
  
  — [LINBIT KB: DRBD Proxy, when to use](https://kb.linbit.com/drbd/drbd-proxy/drbd-proxy-when-to-use/)
- **DRBD "async with bounded lag" (`on-congestion pull-ahead`):** when the send buffer passes `congestion-fill` (LINBIT suggests about 90% of the TCP send buffer without Proxy) or `congestion-extents` (about 90% of `al-extents`), DRBD stops replicating writes and goes "Ahead". It then tracks dirty blocks in a bitmap, and when congestion ends it resyncs the peer. During that resync the peer is a sync target, so it is inconsistent until the resync finishes. The default policy is `block`, which stalls the application. — [LINBIT KB: configuring congestion settings](https://kb.linbit.com/drbd/drbd-proxy/configuring-congestion-settings-in-drbd-proxy/); [DRBD-user 2018 thread on pull-ahead](https://lists.linbit.com/pipermail/drbd-user/2018-March/024025.html)
- A LINBIT developer called pull-ahead an "emergency break" that is "only really useful in conjunction with DRBD proxy". Users have reported nodes staying "Ahead" for a long time, and a DRBD 9.1.7 GitHub issue had stalled resyncs with pull-ahead. — [DRBD-user 2017](https://lists.linbit.com/pipermail/drbd-user/2017-August/023471.html); [DRBD-user 2013 "Stay in ahead state"](https://lists.linbit.com/pipermail/drbd-user/2013-August/020135.html); [LINBIT/drbd issue #46](https://www.github.com/LINBIT/drbd/issues/46)
- **A 2016 report that resync is not async:** I/O latency degraded during resync even with async replication. — [DRBD-user 2016](https://lists.linbit.com/pipermail/drbd-user/2016-June/022443.html)
- **PostgreSQL as the template for "sync on commit only":**
  - `on`: the commit waits until the synchronous standby has flushed the commit record to durable storage.
  - `remote_write`: the commit waits until the standby has written it to its OS, which survives a standby Postgres crash but not a standby OS crash.
  - `remote_apply`: "much larger commit delays".
  - `local`: waits for local flush only.
  - `off`: no wait. The maximum delay before a commit is crash-safe is "three times wal_writer_delay" (default 200 ms, so about 600 ms). A crash loses recent commits but the database stays consistent ("just the same as if those transactions had been aborted cleanly").
  
  — [PostgreSQL docs, WAL config 19.5.1](https://www.postgresql.org/docs/current/runtime-config-wal.html)
- **Measured RTT from the team's laptop, Lahore** (TCP connect time with curl, 3 samples each, first sample may include DNS) [local measurement, 2026-11-09]:

  | AWS region | TCP connect time |
  |---|---|
  | ap-southeast-2 (Sydney) | about 307-323 ms |
  | ap-south-1 (Mumbai) | about 75-92 ms |
  | me-central-1 (UAE) | about 49-72 ms |
  | eu-central-1 (Frankfurt) | about 148-168 ms |

  The route to Sydney from Pakistan is clearly not direct. It probably goes through Europe or Singapore, but that is an inference: no traceroute was run.

### Inferences
- **RPO and RTO.** RPO (recovery point objective) is how much recently acknowledged data you can lose. RTO (recovery time objective) is how long until service is back. Sync replication gives RPO = 0 for acknowledged writes. Async gives RPO = replication lag. The hybrid gives RPO = 0 for anything the guest has fsync'd, and RPO = lag for un-fsync'd page-cache writes. This matches the guarantee a single local disk already gives, since un-fsync'd data is lost on power cut anyway. RTO is driven by detection (lease expiry) plus restarting the VM elsewhere plus pulling the disk if it is not already local there. These are textbook definitions. I did not fetch a vendor page for them, so treat the wording as the writer's own.
- **Per-write cost (arithmetic).** A synchronous ack costs at least 1 RTT. At 300 ms (Lahore to Sydney), a single-threaded workload that fsyncs after every commit tops out at about 3 commits/s. At 75 ms (Mumbai) it is about 13/s, and at 20 ms about 50/s. With a local NVMe disk, fsync takes roughly 0.05-2 ms. So sync-on-fsync to Sydney makes every `COMMIT`, `apt` dpkg fsync, and similar call about 100-1000x slower. That is acceptable for "durable commit" semantics only if the workload commits rarely or in batches (group commit).
- **Design rule A.** Use "async writes + bounded lag + optional sync on flush". Put a hard cap on unacknowledged bytes and time (for example 64 MiB or 5 s). When the cap is hit, either throttle the guest (DRBD's `block` policy, which hurts latency) or switch to dirty-bitmap tracking (`pull-ahead`, which makes the RPO unbounded until the link catches up). Make this a per-VPS policy and show the current lag in the UI.
- **Design rule B.** The authoritative copy for a Pakistani host should not sit 300 ms away if sync-on-flush is wanted. Mumbai or the UAE is 4-6x closer for this machine. Alternatively, replicate async to a nearby relay or object store and accept that RPO is greater than 0.
- **Bandwidth-delay product.** 20 Mbps × 0.3 s ≈ 750 KB. TCP windows and any app-level window must be well above this, or async throughput will collapse on high-RTT links. The Go transport should use large windows or several parallel streams.

### Gaps
- No published per-write latency benchmark for DRBD protocol C at 20-80 ms from 2024-2026 turned up. The cost figures above are arithmetic, not measurements.
- I did not fetch commercial products' public docs on how they choose (e.g. AWS Elastic Disaster Recovery, Zerto, Ceph RBD mirroring journal vs snapshot mode). Their "continuous async with seconds of RPO" claims are not cited here.
- Packet loss on Pakistani home links to AWS was not measured or found.

## 2. Real home-internet numbers (2024-2026), CGNAT, and whether 5-20 Mbps upload keeps up

### Takeaway
Pakistan's fixed broadband is among the slowest measured. The national median download was about 15.6 Mbps (Oct 2024), and the best FTTH ISPs report medians of about 30 Mbps upload. The global fixed median is about 50-57 Mbps up and about 100 Mbps down. A 5-20 Mbps upload moves 2.25-9 GB/hour. That is ample for steady-state web servers and small databases if the stream is compressed, but a large `apt upgrade`, image pull, or DB restore can create minutes to tens of minutes of lag. CGNAT is the norm on mobile and present at a meaningful minority of fixed ISPs, so hosts must dial out; they cannot be dialled in.

### Cited Findings
- **Pakistan national median:** in October 2024, Pakistan ranked 141 of 158 countries for fixed broadband in the Ookla Speedtest Global Index, with a median of 15.6 Mbps. Only the download figure was reported. — [Digital Rights Foundation, Dec 2024](https://digitalrightsfoundation.pk/?p=6114); [ThePrint](https://theprint.in/world/pakistan-ranked-among-lowest-12-pc-globally-for-internet-speeds-in-october-report/2395238)
- **Pakistan ISP-level, H2 2025 (Ookla Connectivity Report):**
  - Transworld: median download 34.86 Mbps, median **upload 30.5 Mbps**.
  - Islamabad led cities with a median fixed download of 24.57 Mbps.
  - PTCL Flash Fiber was named best fixed network.
  
  — [CW Pakistan, H2 2025](https://cwpakistan.com/transworld-fastest-fixed-isp-ptcl-flash-fiber-named-best-fixed-network-in-ookla-2h-2025-report/); [ProPakistani, Sep 2025](https://propakistani.pk/2025/09/25/pakistans-best-broadband-internet-providers-ranked-again-ookla-report/)
- **PTA FY2024-25:** about 200 million telecom subscriptions, about 150 million broadband users (mostly mobile), and "more than two million" FTTH connections. This is a secondary report. — [PhoneWorld](https://www.phoneworld.com.pk/pakistans-telecom-industry-in-2025-revenue-growth-challenges-and-the-road-to-5g/); [CW Pakistan](https://cwpakistan.com/pta-annual-report-2024-25-shows-growth-in-telecom-subscribers-revenues-and-infrastructure/)
- **Global fixed medians (Ookla):**
  - Early 2025: 97.61 Mbps down / 52.84 Mbps up, 9 ms latency.
  - An undated later figure: 103.09 / 56.75 Mbps.
  - August 2024: 93.99 / 48.36 Mbps.
  
  — [Neowin, 2025](https://www.neowin.net/amp/ookla-speed-test-report-these-countries-have-the-fastest-internet-in-2025-so-far/); [Statista](https://www.statista.com/statistics/896779/average-internet-connection-speed-worldwide/). These are secondary reports of Ookla data with inconsistent dates.
- **CGNAT prevalence:**
  - 10% (6 of 64) of tested European and US ISPs had CGN, with localized CGN in 5 more. — [Mandalari et al. 2017, "Tracking the Big NAT"](https://arxiv.org/pdf/1704.01296)
  - CGN deployment correlates with IPv4 scarcity, and CGN is "the norm, rather than the exception" on mobile operators. — [Richter et al., IMC 2016](https://arxiv.org/pdf/1605.05606)
  - A passive study found about 4.1K ASes deploying CGN, 6x earlier estimates. — [NSF PAR](https://par.nsf.gov//servlets/purl/10076481)
- **DRBD Proxy compression:** LINBIT gives no compression ratio. It says to test zstd on real data and assume worst case for already-compressed data (video, DB dumps). — [LINBIT KB](https://kb.linbit.com/drbd/drbd-proxy/drbd-proxy-when-to-use/)

### Inferences
- **Upload capacity:** 5 Mbps ≈ 0.625 MB/s ≈ 2.25 GB/h. 20 Mbps ≈ 2.5 MB/s ≈ 9 GB/h. 30 Mbps (a good PK FTTH line) ≈ 13.5 GB/h. Replication must share this with the VPS's own user-facing upload, so the VPS's public traffic and its disk replication compete for the same uplink. Budget, for example, at most 50% of upload for replication.
- **Typical VPS write volume.** No measured source was found. Order-of-magnitude reasoning:
  - An idle Linux VM with journald, an nginx access log and small cron jobs writes in the low MB to tens of MB per hour.
  - A small Postgres/MySQL with light OLTP writes tens to hundreds of MB/h of WAL plus checkpoints.
  - An `apt upgrade` or container image pull writes hundreds of MB to a few GB in a burst. Package payloads are already compressed, so expect a ratio near 1x.
  - Steady state fits easily in 5 Mbps. Bursts need a large local log (spill to disk, not RAM) and an exposed "replication lag" metric. This matches LINBIT's "average fits but peak doesn't → buffer" case.
- **Rule:** hosts behind CGNAT can only make outbound connections. The replication channel must be host-initiated (to the AWS endpoint or a relay), long-lived, and resumable.
- **Placement:** the measured 300 ms to Sydney (Section 1) is far worse than the global median latency of 9 ms (to the nearest Speedtest server). Region choice dominates sync cost.

### Gaps
- No authoritative 2025 national median upload figure for Pakistan was found. The Ookla country page was not fetched.
- No Ofcom or FCC 2024-2025 upload statistics were collected (not fetched in this session).
- No 2024-2026 measured CGNAT share for Pakistani fixed ISPs was found. The newest prevalence studies found are from 2016-2018.
- No empirical dataset of "disk write bytes per hour" for typical small VPS workloads was found. This should be measured on our own fleet with `/sys/block/*/stat` or `iostat` before sizing.

## 3. Compression and dedup of the change stream; backup tools; object-storage cost

### Takeaway
zstd level 1 compresses general data about 2.9:1 at about 510 MB/s per core, and lz4 about 2.1:1 at about 675 MB/s. Either is far faster than any home uplink, so compress the replication stream by default (zstd -1, or level 3 when the link is the bottleneck). Content-defined chunking (FastCDC) is about 10x faster than Rabin CDC with similar dedup. It helps snapshot shipping to object storage (cross-VM and cross-snapshot dedup) more than it helps a live block-write stream. For an object-store tier, Cloudflare R2 (free egress) or Backblaze B2 (cheapest storage) beat S3 Standard on cost for restore-heavy patterns.

### Cited Findings
- **zstd README benchmark** (lzbench, Silesia corpus, i7-9700K @ 4.9 GHz, Ubuntu 24.04):

  | Compressor | Ratio | Compression | Decompression |
  |---|---|---|---|
  | zstd 1.5.7 -1 | 2.896 | 510 MB/s | 1550 MB/s |
  | zstd --fast=1 | 2.439 | 545 MB/s | 1850 MB/s |
  | zstd --fast=4 | 2.146 | 665 MB/s | 2050 MB/s |
  | lz4 1.10.0 | 2.101 | 675 MB/s | 3850 MB/s |
  | snappy | 2.089 | 520 MB/s | — |
  | zlib -1 | 2.743 | 105 MB/s | — |

  — [facebook/zstd README](https://github.com/facebook/zstd)
- **FastCDC (Xia et al., USENIX ATC 2016):** about 10x faster than Rabin-based CDC and about 3x faster than Gear/AE-based CDC, with "nearly the same" dedup ratio. Three techniques: simplified hash judgment, skipping sub-minimum cut points, and normalized chunking. The 2020 TPDS extension reports 3-12x faster than state-of-the-art CDC. — [USENIX ATC'16 page](https://www.usenix.org/conference/atc16/technical-sessions/presentation/xia); [paper PDF](https://ranger.uta.edu/~jiang/publication/Conferences/2016/2016-USENIX-ATC-FastCDC-%20Design%20of%20a%20Fast%20and%20Efficient%20Content-Defined%20Chunking%20Approach%20for%20Data%20Deduplication.pdf); [TPDS 2020 (arXiv 2101.00172)](https://bohrium.dp.tech/paper/arxiv/2101.00172)
- **QEMU dirty bitmaps as the incremental-forever mechanism:**
  - Dirty bitmaps track writes.
  - `blockdev-backup` with `sync: "incremental"` copies only dirty regions. On success the bitmap is cleared, and on failure the dirty bits are kept, so the job can be retried.
  - Only qcow2 can persist bitmaps.
  - If QEMU exits uncleanly, a persistent bitmap is marked inconsistent, and the only valid operation is to remove it. Existing backups stay valid, but that incremental chain cannot continue, which forces a new full backup.
  - Transactions let you take a bitmap plus a backup at a single point in time.
  
  — [QEMU docs: Dirty Bitmaps and Incremental Backup](https://qemu-project.gitlab.io/qemu/interop/bitmaps.html)
- **Object storage pricing** (secondary comparison pages from 2026; verify on the vendor pages):

  | Provider | Storage | Egress | Notes |
  |---|---|---|---|
  | Cloudflare R2 Standard | $0.015/GB-mo | free | Class A ops $4.50/M; Infrequent Access $0.01/GB-mo |
  | Backblaze B2 | about $6-6.95/TB-mo | free up to 3x stored, then $0.01/GB | free via Cloudflare |
  | S3 Standard | $0.023/GB-mo | $0.09/GB to internet | |

  — [mecanik.dev comparison](https://mecanik.dev/en/posts/cloudflare-r2-pricing-explained-real-costs-vs-s3-and-backblaze/); [infratally 2026](https://infratally.com/articles/cloudflare-r2-vs-aws-s3-vs-backblaze-b2-2026/)

### Inferences
- **CPU is not the bottleneck.** At 20 Mbps (2.5 MB/s), zstd -1 uses well under 1% of a core. Even zstd -3 to -6 is affordable, so trade CPU for bandwidth. The Silesia corpus (text, binaries, DB files) is not disk blocks. Expect higher ratios on zero-filled or freshly allocated blocks and logs, and about 1.0x on compressed packages, media and encrypted filesystems. Skip zero blocks explicitly (send a "zero range" or discard record).
- **Two tiers fit the evidence:**
  - Tier 1, a live async write-log stream to the AWS server: ordered, compressed, small RPO.
  - Tier 2, periodic consistent snapshots chunked with FastCDC, deduped, and stored in R2/B2: cheap long-term history and fast fresh-host bootstrap via dedup with a shared base image.
- **Shared base images.** Many VPSes start from the same Ubuntu or Debian image, so chunk-level dedup across tenants should cut tier-2 storage substantially. This is an inference; it was not measured.
- **Avoid S3 Standard egress if restores are frequent.** Restoring a 20 GB disk to a new host costs about $1.80 per restore at $0.09/GB, versus $0 on R2.

### Gaps
- No published zstd/lz4 ratios specifically on VM disk-block write streams (as opposed to Silesia) were found.
- restic, borg, kopia, casync/desync and rclone docs and benchmarks were not fetched in this session. Their dedup and compression characteristics are not cited here (see Section 6 for the library pointers).
- Ingress to AWS is free, but egress from the ap-southeast-2 server for restores (about $0.098-0.114/GB for APAC regions) was not verified this session.

## 4. Crash consistency, write ordering, and point-in-time snapshots

### Takeaway
A replica is only usable if it equals the source disk as it was at some instant: every write before a point present, none after. Shipping blocks out of order, or shipping "the latest contents of each dirty block" without a consistent cut, can produce a state that never existed on disk. Such a state breaks journaling filesystems' ordering assumptions around flush/FUA barriers. Use either an ordered write log (replay in order, respecting flush boundaries) or a consistent snapshot (dm-thin, LVM thin, reflink, ZFS, qcow2 plus QEMU transaction) as the unit you ship.

### Cited Findings
- QEMU transactions let you start a backup and create or clear a bitmap with "no guest writes" in between, which gives a single point in time. The bitmap doc does not cover guest quiescing (fsfreeze). — [QEMU bitmaps doc](https://qemu-project.gitlab.io/qemu/interop/bitmaps.html)
- **"Crash-safe" at the database level:** Postgres with `synchronous_commit=off` loses recent commits on crash but stays consistent, because its WAL is written and flushed in order. This is the property a block replica must preserve: ordered prefix loss is fine, reordering is not. — [PostgreSQL docs](https://www.postgresql.org/docs/current/runtime-config-wal.html)
- **DRBD pull-ahead and resync:** when the connection goes "Ahead", the peer later becomes a sync target. A bitmap-driven resync copies blocks in arbitrary order, so the peer is inconsistent until the resync completes. DRBD marks it Inconsistent for this reason. — [DRBD-user 2018](https://lists.linbit.com/pipermail/drbd-user/2018-March/024025.html)
- **Local WSL2 kernel [local measurement]:** `dm_thin_pool` loads, and `CONFIG_DM_SNAPSHOT=m`, `CONFIG_BTRFS_FS=m` and `CONFIG_XFS_FS=y` are set. So dm-thin snapshots and reflink copies (btrfs, or XFS with reflink) are available on stock WSL2 kernel 6.18. `CONFIG_DM_LOG_WRITES` and `CONFIG_DM_ERA` are not set.

### Inferences
- **Definitions:**
  - *Crash-consistent* means the image equals what a power cut at instant T would leave. Journaling filesystems and DBs recover from it.
  - *Application-consistent* means the app or filesystem was quiesced first: `fsfreeze -f` inside the guest, or `guest-fsfreeze-freeze` via qemu-guest-agent, which flushes dirty pages and blocks new writes. On restore the image needs no recovery.

  Crash-consistent is sufficient for the failover use case. App-consistent is nicer for backups. These definitions are standard, but no vendor page was fetched this session.
- **Why reordering corrupts.** A journaling filesystem relies on "journal commit block durable only after journal blocks durable", enforced by FLUSH/FUA. If the replica receives the commit block but not the earlier journal blocks, which can happen when a dirty-bitmap sync sends blocks in LBA order, replay produces garbage.
- **Rule:** async streaming must be either (a) a strictly ordered log applied in order on the server, or (b) epoch-based. In (b), writes are grouped between guest flushes, each epoch is shipped atomically, and the server applies an epoch only when it is complete. A server copy is then always at some flush boundary.
- **Rule:** bitmap-based catch-up (after a disconnect) must target a *new* snapshot or a scratch copy on the server. The last consistent copy must remain intact until catch-up completes, and only then switch atomically. Otherwise, a laptop that dies mid-resync leaves the authoritative copy corrupt. This is exactly the DRBD "Inconsistent sync target" hazard.
- **Point-in-time snapshot options on a Linux or WSL2 host, by verified availability:**
  - dm-thin / LVM thin snapshot: O(1) and cheap, and the module loads in WSL2.
  - Classic dm-snapshot: module present. Copy-on-write makes writes slow with many snapshots.
  - btrfs subvolume snapshot or `cp --reflink`: module present.
  - XFS `cp --reflink`: XFS built in, but the filesystem must be made with reflink=1.
  - qcow2 internal or external snapshot plus a QEMU transaction, if running QEMU.
  - ZFS: not in the WSL2 kernel. It is out-of-tree and needs a custom kernel or DKMS.
- **Incremental diffs between two thin snapshots:** `thin_delta` (thin-provisioning-tools) can compute changed blocks between two dm-thin snapshots. This was not verified this session; see Gaps.

### Gaps
- Kernel docs for dm-thin, the `thin_delta` tool, and qemu-guest-agent fsfreeze were not fetched. The snapshot-delta workflow above is from prior knowledge.
- No source quantifying corruption rates from out-of-order block shipping was found. The argument is mechanistic.

## 5. Split brain when a laptop disappears and the VPS restarts elsewhere

### Takeaway
No source was fetched this session specifically on fencing. The design rules below are inferences from standard distributed-systems practice and DRBD behaviour, and the report writer should treat them as design guidance, not cited fact. The core rule: the central server owns a monotonically increasing *generation (epoch) number* per VPS disk and grants time-bounded *leases*. Every write batch carries the epoch, and the server rejects any batch whose epoch is not current. A host that reappears with an old epoch is therefore fenced at the storage layer, its local copy is treated as a stale cache, and its divergent writes are discarded or kept only as a forensic snapshot.

### Cited Findings
- DRBD's congestion and resync handling shows that the replication peer can be made a "sync target" whose data is overwritten by the authoritative side after reconnection. That is the same mechanism as "old host comes back and must be overwritten". — [DRBD-user 2018](https://lists.linbit.com/pipermail/drbd-user/2018-March/024025.html)
- Dual-primary DRBD (both sides writable) requires synchronous Protocol C, so async plus multi-writer is unsupported. — [DRBD-user 2009](https://lists.linbit.com/pipermail/drbd-user/2009-July/012404.html)
- The WSL2 VM pauses entirely during host sleep or hibernate, including its clock, and does not resync on resume. Common workarounds are `hwclock -s` or a scheduled task triggered on resume (e.g. stuartleeks/wsl-clock). — [bitExpert blog](https://blog.bitexpert.de/blog/wsl-2-date-incorrect); [wsl-clock](https://awesome.ecosyste.ms/projects/github.com%2Fstuartleeks%2Fwsl-clock); [codegenes write-up](https://www.codegenes.net/blog/wsl2-rest-api-error-due-to-wsl2-clock-out-of-sync-with-windows-clock/)

### Inferences
- **No local-clock lease checks.** A laptop that sleeps "freezes time" (the WSL2 clock does not advance during sleep, per above). A host-side lease check based on its own clock would wrongly believe its lease is still valid on wake. Lease validity must be decided by the server. On wake, the host must contact the server before it lets the guest issue any further I/O; one way is to pause the guest on lease expiry or on resume detection.
- **STONITH equivalent.** You cannot power off a volunteer laptop, so fencing must be *storage fencing*. The server stops accepting writes tagged with the old epoch, and any credential or token tied to that epoch is revoked. The guest on the zombie host may keep running locally, so also cut its public ingress, e.g. the tunnel or relay refuses that host's old session. Its local writes then go nowhere and are discarded.
- **Generation numbers.** Store `(vps_id, epoch, last_applied_seq)` on the server. On failover:
  1. Increment the epoch.
  2. Pick the last consistent server snapshot.
  3. Start the VPS on the new host with the new epoch.

  When the old host reconnects with an old epoch, the server answers "fenced: epoch N+1 exists". The host then marks its local disk read-only or stale and either deletes it or re-syncs it as a cache from the new authoritative copy.
- **Expected data loss on failover** = un-replicated tail at death (bounded by the lag cap) + anything written by a zombie after the lease expired (always discarded). Make the lease shorter than the time needed to restart elsewhere, so there is never a period with two valid writers.
- **The reconciler/orchestrator must be the only epoch issuer.** The project memory notes an earlier "reconciler double-start race" bug. A compare-and-swap on the epoch in the DB is the guard against exactly that class of bug.

### Gaps
- Fencing and lease literature (Chubby/etcd lease semantics, Pacemaker STONITH docs, DRBD fencing handlers and `resource-and-stonith`) was not fetched in this session.

## 6. Host constraints (WSL2, KVM, sleep, disk) and Go libraries

### Takeaway
The stock WSL2 kernel on this laptop (6.18.33.2-microsoft-standard-WSL2) has more than older GitHub issues suggest. `nbd`, `dm-thin`, `dm-snapshot`, `btrfs`, `xfs`, `userfaultfd`, `vhost-vsock` and KVM (with Intel nested=Y) are all present and loadable. `/dev/kvm` exists. Missing: DRBD, ublk, dm-era, dm-clone, dm-cache, dm-writecache, dm-log-writes, dm-integrity, and ZFS. So DRBD is not an option without a custom kernel, but an NBD-based or userspace (FUSE or QEMU block layer) replication design works on stock WSL2. Sleep pauses the whole WSL2 VM, including its clock, which affects leases.

### Cited Findings
- **WSL2 kernel config, this laptop** (WSL2 kernel 6.18.33.2-microsoft-standard-WSL2; the default distro is Docker Desktop's, and WSL2 distros share one kernel) [local measurement, 2026-11-09, `/proc/config.gz`]:
  - **Set, built in or as module:** `KVM=m`, `KVM_INTEL=m`, `KVM_AMD=m`, `USERFAULTFD=y`, `BLK_DEV_LOOP=y`, `BLK_DEV_NBD=m`, `BLK_DEV_DM=y`, `DM_SNAPSHOT=m`, `DM_THIN_PROVISIONING=m`, `DM_MIRROR=m`, `DM_DELAY=m`, `DM_VERITY=y`, `XFS_FS=y`, `BTRFS_FS=m`, `FUSE_FS=y`, `TUN=m`, `VHOST_NET=m`, `VHOST_VSOCK=m`.
  - **Not set:** `BLK_DEV_DRBD`, `BLK_DEV_UBLK`, `DM_CACHE`, `DM_WRITECACHE`, `DM_ERA`, `DM_CLONE`, `DM_LOG_WRITES`, `DM_INTEGRITY`. No ZFS.
  - `modprobe nbd` succeeded and created `/dev/nbd0`. `modprobe dm_thin_pool` succeeded.
  - `/dev/kvm` exists, `crw-rw---- root:991`.
  - `/sys/module/kvm_intel/parameters/nested = Y` on an Intel Core i5-1240P (12th gen).
- **The history: NBD was missing from older WSL2 kernels.** WSL issue #5968 (Sept 2020) requested `CONFIG_BLK_DEV_NBD`, and the reporter built a custom kernel. Community kernels (okibcn/WSL2-linux-kernel) shipped NBD-enabled builds. — [microsoft/WSL#5968](https://github.com/microsoft/WSL/issues/5968); [okibcn/WSL2-linux-kernel](https://www.github.com/okibcn/WSL2-linux-kernel). Current kernels have it as a module (local measurement above), which suggests the request was resolved by kernel modules support. That is an inference: the issue status was not re-checked.
- **Nested virtualization on AMD:**
  - Supported on Zen (Ryzen) and later.
  - Sources disagree on whether it is on by default. One says it is enabled by default and can be disabled with `nestedVirtualization=false` in `.wslconfig`; a ServerFault answer says it is not enabled by default.
  - Check with `dmesg | grep kvm`.
  - Windows-in-a-VM-on-AMD setups (Proxmox, VirtualBox) often report "Nested virtualization is not supported on this machine". A QEMU issue tracks SVM/NPT not being exposed to WSL2 under nested Hyper-V on AMD.
  
  — [Mynavi WSL guide (JP)](https://news.mynavi.jp/article/20231121-2823959/); [ServerFault archive](https://kiwix.lema.org/serverfault.com_en_all_2023-11/questions/1043441/how-to-run-kvm-nested-in-wsl2-or-vmware); [Proxmox forum: Win11 24H2 WSL2 nested not supported](https://forum.proxmox.com/threads/windows-11-24h2-wsl2-wsl-nested-virtualization-is-not-supported-on-this-machine-message.158758); [QEMU issue 3177](https://gitlab.com/qemu-project/qemu/-/work_items/3177)
- **`/dev/kvm` permissions:** add the user to the `kvm` group and make `/dev/kvm` group-accessible through a boot command in `/etc/wsl.conf` so it persists. — [ServerFault archive](https://kiwix.lema.org/serverfault.com_en_all_2023-11/questions/1043441/how-to-run-kvm-nested-in-wsl2-or-vmware)
- **Sleep:** the WSL2 VM pauses during host sleep or hibernate and its clock is not resynced on resume. — [bitExpert](https://blog.bitexpert.de/blog/wsl-2-date-incorrect); [codegenes](https://www.codegenes.net/blog/wsl2-rest-api-error-due-to-wsl2-clock-out-of-sync-with-windows-clock/). Modern Standby keeps the system in S0, so its interaction with the WSL2 VM may differ from S3 sleep. No source confirms the exact behaviour. — [codegenes](https://www.codegenes.net/blog/wsl2-rest-api-error-due-to-wsl2-clock-out-of-sync-with-windows-clock/)
- **Go libraries:**
  - **r3map (pojntfx):** a Go library for remote memory/block regions with migration support. Its own benchmarks claim up to about 3 GB/s throughput, about 100 µs access latency, and about 12 ms init. It has a transport-independent backend interface (S3, Redis, etc.) and uses the NBD kernel module for direct mounts. It is the reference implementation from a bachelor's thesis comparing userfaultfd, NBD and other approaches. — [pojntfx/r3map](https://www.Github.com/pojntfx/r3map); [thesis](https://pojntfx.github.io/networked-linux-memsync/main.html)
  - **go-nbd:** a pure-Go NBD server and client library, used with r3map in the ram-dl demo. — [pojntfx/ram-dl](https://github.com/pojntfx/ram-dl)

### Inferences
- **Feasible on stock WSL2 today**, verified on this laptop:
  - A Go NBD server (go-nbd) exposes a block device. The VM or container uses `/dev/nbdX` backed by a local file. The Go server sees every write and every FLUSH command, so it can implement "async writes, sync flush" and the ordered or epoch log described in Section 4.
  - Alternatively, run QEMU with a qcow2 disk, persistent dirty bitmaps and `blockdev-backup` incremental.
  - Local snapshots via dm-thin or btrfs reflink.
- **Not feasible without a custom kernel:** DRBD (also needs the out-of-tree drbd9 module even on normal Linux), ublk (a faster userspace block alternative to NBD), dm-era (changed-block tracking in kernel), dm-clone, and ZFS. Asking volunteers to install a custom WSL kernel is a support burden. Design to the stock kernel.
- **NBD caveat:** an NBD device whose userspace server dies hangs I/O. The Go server must run on the same host as the guest. Only the *replication* leg crosses the WAN; NBD itself never runs over the WAN on the hot path.
- **KVM/microVMs in WSL2:** feasible on Intel 12th gen here (nested=Y, `/dev/kvm` present). AMD laptops are probably fine on bare-metal Windows 11 with Ryzen, but the sources conflict on defaults and on failure modes under hypervisors. Probe at host enrolment (`/dev/kvm` present, `kvm_*` nested=Y) and fall back to Podman containers when it is absent.
- **On resume from sleep:** treat it as "lease possibly lost". The host agent should block guest I/O (pause the VM or freeze the NBD queue) until it re-validates its epoch with the server. Fix the clock (`hwclock -s` or chrony) before trusting any timestamps.

### Gaps
- No Microsoft documentation was fetched on ext4.vhdx growth, compaction or `sparseVhd`, or on laptop disk-space norms. The vhdx growth and size behaviour is not cited here.
- The Modern Standby (S0ix) vs S3 behaviour of the WSL2 VM is not documented in any source found.
- kopia, restic, desync (Go casync), rclone-as-library and klauspost/compress (pure-Go zstd) were not fetched or benchmarked in this session. They are known candidates but uncited here: kopia and restic (Go, content-defined chunking, S3 backends), desync (Go casync implementation for chunked block-image distribution), rclone (Go, many storage backends), and klauspost/compress/zstd.
- AMD-specific WSL2 `/dev/kvm` behaviour was not tested locally; this laptop is Intel.
