# Log-based ("write-ahead log") designs that separate compute from storage, and whether they transfer to a whole VM disk

Scope: how databases and block-replication products get local-speed writes plus a durable remote copy, with numbers, and whether this works for a VPS disk where we do not control the application. Assumed environment: volunteer hosts behind home NAT, 10-50 Mbps upload (about 1.25-6.25 MB/s), 20-80 ms RTT to the central server, and hosts that can vanish at any moment.

Research date: 2026-11-09. Tool budget limits: the Aurora paper PDF could not be fetched (403 / connection reset), so Aurora facts come from search snippets and a vendor slide deck, and are flagged where unverified.

---

## 1. PostgreSQL WAL: synchronous_commit levels, archiving vs streaming, async data-loss window

### Takeaway
PostgreSQL lets you choose per transaction when "commit OK" is returned: after a local WAL fsync (`local`/`on` without standbys), after the standby has written (`remote_write`), flushed (`on`) or replayed (`remote_apply`) the WAL, or without waiting at all (`off`). The async modes lose only a bounded tail of recent commits and never corrupt the database. With `off`, the window is at most 3 x `wal_writer_delay` (about 600 ms at defaults). WAL archiving by segment has a window of about `archive_timeout`, and the docs say about a minute is reasonable. Below that, streaming replication is the recommended tool.

### Cited Findings
- `synchronous_commit` "Specifies how much WAL processing must complete before the database server returns a 'success' indication to the client." Valid values are `remote_apply`, `on` (default), `remote_write`, `local` and `off`. — [PostgreSQL docs, WAL config](https://www.postgresql.org/docs/current/runtime-config-wal.html)
- `off`: "there is no waiting, so there can be a delay between when success is reported to the client and when the transaction is later guaranteed to be safe against a server crash. (The maximum delay is three times wal_writer_delay.)" `wal_writer_delay` defaults to 200 ms, so the window is about 600 ms. The 3x rule is from the docs and the 600 ms is derived from it. — [PostgreSQL docs](https://www.postgresql.org/docs/current/runtime-config-wal.html)
- Async commit does not cause inconsistency: "an operating system or database crash might result in some recent allegedly-committed transactions being lost, but the database state will be just the same as if those transactions had been aborted cleanly." — [PostgreSQL docs](https://www.postgresql.org/docs/current/runtime-config-wal.html)
- Without synchronous standbys, "the only meaningful settings are on and off". All non-`off` modes wait for a local WAL flush. — [PostgreSQL docs](https://www.postgresql.org/docs/current/runtime-config-wal.html)
- `remote_write`: waits until the standby "received the commit record ... and written it to their file systems". This survives a standby PostgreSQL crash but "not if the standby suffers an operating-system-level crash". — [PostgreSQL docs](https://www.postgresql.org/docs/current/runtime-config-wal.html)
- `on` with sync standbys: waits until the standby has "flushed it to durable storage", so the transaction "will not be lost unless both the primary and all synchronous standbys suffer corruption of their database storage." — [PostgreSQL docs](https://www.postgresql.org/docs/current/runtime-config-wal.html)
- `remote_apply`: also waits for replay on the standby, which "will cause much larger commit delays than previous settings since it waits for WAL replay." — [PostgreSQL docs](https://www.postgresql.org/docs/current/runtime-config-wal.html)
- The level can be set per transaction (`SET LOCAL synchronous_commit TO OFF`), so critical and non-critical transactions can share a server. Turning it off for non-critical work "can provide much of the potential performance benefit of turning off fsync, without the attendant risks of data corruption." — [PostgreSQL docs](https://www.postgresql.org/docs/current/runtime-config-wal.html)
- WAL archiving (file shipping): `archive_timeout` forces a segment switch so archived data is never older than the timeout. Segments closed early are still full size, so "it is unwise to use a very short archive_timeout ... settings of a minute or so are usually reasonable. You should consider using streaming replication, instead of archiving, if you want data to be copied off the primary server more quickly than that." — [PostgreSQL docs](https://www.postgresql.org/docs/current/runtime-config-wal.html)

### Inferences
- PostgreSQL defines three separate durability windows: local fsync, remote receipt or flush, and remote apply. A VM-disk design can copy this directly: the guest's flush can be acknowledged after a local flush (async, RPO equals replication lag), after the central server receives it (like `remote_write`), or after the central server makes it durable (like `on`).
- Synchronous modes cost at least one network RTT per commit. On our links that is 20-80 ms per fsync, against well under 1 ms for a local NVMe flush. PostgreSQL limits that cost with per-transaction opt-out. A VM cannot do that, because the guest kernel has one flush semantics for all applications.
- Async PostgreSQL loses a bounded, clean tail ("as if aborted cleanly") only because WAL is replayed in order up to a prefix. Any block-level design must keep the same prefix property (see section 6).

### Gaps
- The docs give no measured commit-latency numbers per mode. Real costs depend on RTT and fsync speed.
- Default `wal_writer_delay` = 200 ms is from my knowledge of PostgreSQL defaults. The fetched page states the 3x rule but not the default.

---

## 2. Neon: compute, safekeepers, pageservers, object storage, lazy page fetch

### Takeaway
Neon makes Postgres compute stateless. WAL goes over the network to a Paxos quorum of safekeepers, and a commit is acknowledged once a quorum has it. Pageservers rebuild any page at any LSN (GetPage@LSN) from WAL plus immutable layer files kept in S3. Compute reads RAM, then a local NVMe "Local File Cache", then the pageserver. If compute dies, "queries stop, but data is safe", and a new compute attaches to the same history. This works because Postgres WAL is a logical, ordered, application-aware log and Neon changed Postgres to emit it remotely.

### Cited Findings
- "A transaction is considered committed once a quorum of safekeepers has acknowledged the WAL record" (Paxos). Commit latency is bound mainly by quorum and network speed, and safekeepers batch WAL flushes rather than depend on compute-local fsync. A failed safekeeper is replaced and replication continues "as long as quorum remains." — [Neon architecture overview](https://neon.com/docs/introduction/architecture-overview)
- The pageserver "is not on the commit path". Page materialization and uploads to object storage are asynchronous. A failed pageserver can be rebuilt from WAL plus object storage. — [Neon architecture overview](https://neon.com/docs/introduction/architecture-overview)
- Compute: "Compute nodes do not own durable state and can be replaced freely." "If a compute node dies → queries stop, but data is safe." A new compute "attaches immediately and continues from the same history." — [Neon architecture overview](https://neon.com/docs/introduction/architecture-overview)
- Read path: RAM, then local NVMe cache, then pageserver on a miss. Pages fetched from the pageserver are cached in RAM and NVMe. Most reads run at "memory or microsecond-level latencies". Object-storage reads "may take hundreds of milliseconds" but happen only inside the pageserver, never directly on the query path. — [Neon architecture overview](https://neon.com/docs/introduction/architecture-overview)
- On a miss, the compute requests the page "specifying the page identifier and the logical point in time (LSN)". The pageserver returns a cached page or rebuilds it by replaying WAL to that LSN (GetPage@LSN). — [Neon blog: GetPage@LSN](https://neon.com/blog/get-page-at-lsn); [Neon docs](https://neon.com/docs/introduction/architecture-overview)
- Original design (2022): safekeepers run consensus that "ensures durability, even if one of the safekeeper nodes is down" and also ensures "only one Postgres instance is acting as the primary at any given time" (split-brain prevention). Data is kept in immutable files and compacted in the background. "The page servers are just a cache of what's stored in the object storage." — [Neon: Architecture decisions](https://neon.com/blog/architecture-decisions-in-neon)
- The 2022 PGConf.eu slides describe three safekeepers on local SSDs. This is older and may not match the current setup. — [Neon PGConf.eu 2022 slides](https://www.postgresql.eu/events/pgconfeu2022/sessions/session/3934/slides/328/Neon%20-%20PGConf.eu%202022.pdf)
- Cold-read numbers come only from weak sources: a personal blog reports about 30 ms of overhead on cold start, and a comparison site says a few hundred ms after scale-to-zero. — [pratz.is-a.dev](https://pratz.is-a.dev/blog/neon-serverless-postgres); [comparedge](https://comparedge.com/tools/neon-db/performance)

### Inferences
- Neon puts its safekeepers, pageservers and compute in the same cloud region, with sub-millisecond to low-millisecond RTT. A quorum commit over a 20-80 ms home link would make every fsync cost at least that RTT. Our environment has much higher latency than the one Neon was designed for.
- Neon's split-brain fence (consensus allows one writer at a time) is directly relevant. When a volunteer laptop "vanishes", it may only be partitioned. The central server must fence the old writer (epoch/term number on the write stream) before a replacement host resumes the VM.
- Lazy page fetch maps to a remote block device with a local read cache. With a 20-80 ms RTT, each cold 4 KB miss costs a full RTT, and a VM boot doing thousands of random reads would take minutes. The VM case needs bulk prefetch or a full image copy to the host before or while starting. Neon avoids this because the data centre RTT is small and the LFC is warm.

### Gaps
- No official Neon numbers for commit latency (quorum RTT) or GetPage cold-miss latency were found.
- The current number of safekeepers and their AZ placement are not stated in the current docs page.

---

## 3. Amazon Aurora: "the log is the database"

### Takeaway
Aurora's database instance writes only redo log records to a distributed storage tier. Storage nodes apply the redo themselves. Data pages, double-writes and binlogs never cross the network from the instance. AWS says this cuts network IOPS by about an order of magnitude. A 2021 AWS presentation reports 35x more transactions and 7.7x fewer I/Os per transaction than mirrored MySQL.

### Cited Findings
- "By only writing redo log records to storage, [the system] is able to reduce network IOPS by an order of magnitude." — [Aurora SIGMOD 2017 paper (Purdue copy)](https://www.cs.purdue.edu/homes/csjgwang/CS592DisaggregatedDB/AuroraSIGMOD17.pdf), via search excerpt (full PDF fetch failed).
- AWS SNIA SDC21 deck (Murali Brahmadesam), I/O profile of a 30-minute Sysbench run: Aurora about 27 M transactions ("35x more") and 0.95 I/Os per transaction ("7.7x less"), against 7.4 I/Os per transaction for mirrored MySQL. These numbers come from a vendor slide. I could not match them to the paper's benchmark section in this session. — [SNIA SDC21 Aurora storage slides](https://www.snia.org/sites/default/files/2025-05/SNIA-SDC21-Brahmadesam-Amazon-Aurora-storage.pdf)
- Background on the commit and quorum protocol: [Aurora SIGMOD 2017 paper (MIT copy)](https://pdos.csail.mit.edu/6.824/papers/aurora.pdf); [Murat Demirbas summary of Aurora design / avoiding consensus](https://muratbuffalo.blogspot.com/2022/03/amazon-aurora-design-considerations-and.html)

### Inferences
- Aurora's win depends on knowing the semantics of the log. Shipping redo records of a few hundred bytes instead of 16 KB pages, plus double-write, binlog and FRM writes, is what gives the I/O reduction. A generic VM disk has no redo semantics, so the equivalent block stream must carry whole blocks. The "ship only the delta" saving does not transfer. The structural idea does transfer: an append-only, ordered stream to a quorum, applied asynchronously on the storage side, with the compute side never writing pages remotely.

### Gaps
- Unverified in this session because the PDF fetch failed: 6 copies across 3 AZs, write quorum 4/6, read quorum 3/6, 10 GB protection-group segments, about 10 s segment repair on 10 Gbps. These details are widely reported from the SIGMOD 2017 paper ([MIT copy](https://pdos.csail.mit.edu/6.824/papers/aurora.pdf)). Check them against the PDF before quoting.

---

## 4. Litestream and LiteFS (SQLite WAL shipping), plus SQLite VFS approaches

### Takeaway
Litestream is an async sidecar. It holds a read transaction to take over SQLite checkpointing, copies new WAL pages into LTX files (v0.5 format), and uploads them to object storage. The default `sync-interval` is 1 s, so in practice the RPO is about 1 s plus upload time. Restore takes the latest snapshot (default every 24 h) and replays LTX files in TXID order. LiteFS used FUSE to intercept SQLite writes and ship them to replicas. FUSE capped one database at about 100 write transactions per second. LiteFS Cloud, the managed backup service, was shut down on 15 Oct 2024.

### Cited Findings
- Litestream "continuously copies write-ahead log pages from disk to a replica". Replication is asynchronous, with one replica destination per database. — [litestream.io How it works](https://litestream.io/how-it-works/)
- v0.5 mechanism: Litestream takes over checkpointing with a long-running read transaction so no other process can restart the WAL. It packages new pages into LTX files with increasing TXIDs (a TXID covers a batch of pages, not one SQL transaction). A sync with no new pages writes nothing. Pending WAL above `max-sync-wal-bytes` ("64 MiB by default") is split across files. v0.5 replaces v0.3's "generations" and shadow-WAL directory. — [litestream.io How it works](https://litestream.io/how-it-works/)
- Compaction: L1/L2/L3 merges "every 30 seconds, 5 minutes, and 1 hour by default". Snapshot "every 24 hours by default". Retention defaults to 24 h, and `l0-retention` to 5 m. — [litestream.io How it works](https://litestream.io/how-it-works/)
- Restore: fetch the newest snapshot not past the target, then apply LTX files in TXID order, checking for gaps first. Files are replayed whole, never partially. — [litestream.io How it works](https://litestream.io/how-it-works/)
- Default `sync-interval` is `1s` ("Frequency in which frames are pushed to the replica"). Shorter intervals "can significantly increase cloud storage costs due to more frequent PUT requests". The page's S3 estimate with constant writes: about $12.96/month at 1 s, $1.30 at 10 s, $0.22 at 1 m. — [litestream.io config reference](https://litestream.io/reference/config/)
- `litestream-vfs` is an optional extension that serves read-only queries directly from replica storage. — [litestream.io How it works](https://litestream.io/how-it-works/)
- LiteFS FUSE limit: the FAQ says FUSE caps a single database at roughly 100 transactions per second, so write-heavy apps may not fit. Writes are serialized per database, so several databases can exceed this together. Fly said a VFS that avoids FUSE would improve write speed significantly. — [LiteFS FAQ](https://fly.io/docs/litefs/faq); [Fly community thread](https://community.fly.io/t/litefs-with-transactions/17682)
- LiteFS Cloud was sunset and stayed available until 15 Oct 2024. Fly recommended LiteFS + Litestream for disaster recovery instead. LiteFS Cloud batched changes and sent "a single, compacted LTX file" every second. — [Fly community: Sunsetting LiteFS Cloud](https://community.fly.io/t/sunsetting-litefs-cloud/20829); [Fly blog: LiteFS Cloud](https://fly.io/blog/litefs-cloud/)

### Inferences
- Litestream shows that a single-node, async, 1 s-batched log ship to object storage gives about 1 s RPO at very low cost, and it scales because SQLite's WAL frames are already page-sized and ordered. For a VM disk, the 1 s-batched epoch upload with periodic snapshots and compaction is the closest model. Litestream's own figures show per-PUT cost matters at 1 s granularity, which argues for a central log-receiver (append to local disk, compact later) rather than writing objects directly to S3 per epoch.
- LiteFS shows the cost of intercepting I/O in userspace (FUSE): about 100 tx/s per database. A userspace block interceptor for a VM (NBD, vhost-user-blk, ublk) has similar per-request crossing overhead and must be benchmarked. Batching and queue depth matter.
- Because restore replays whole files only, partial uploads are never applied. This is the "atomic epoch" property a block design needs (section 6).

### Gaps
- No published Litestream RPO or restore-time numbers were found. Restore time scales with snapshot size plus LTX replay at the download bandwidth.
- mvsqlite (FoundationDB-backed SQLite VFS) was not researched within the tool budget.
- Whether LiteFS's FUSE limit has changed, or whether its VFS has shipped, was not confirmed in search results.

---

## 5. Block-level equivalents of WAL shipping

### Takeaway
Block-level journal replication exists at every layer and has the same shape: intercept writes below the filesystem, append them in order to a journal, ship it asynchronously, and on the remote side apply only up to consistent cut points (flush barriers or periodic checkpoints). Claimed RPOs: AWS DRS "typically sub-second", Zerto "seconds" (checkpoints every few seconds), DRBD protocol A "consistent but may lose data", Azure Site Recovery crash-consistent points every 5 minutes, Ceph RBD journaling continuous with about 2x write latency, Ceph snapshot mirroring at its schedule interval.

### Cited Findings
**Linux dm-log-writes (the flush-barrier semantics reference)**
- Purpose: for "file system developers wishing to verify the integrity of metadata or data". It logs every WRITE to a second device so history can be replayed to any mark. — [kernel docs: dm-log-writes](https://docs.kernel.org/admin-guide/device-mapper/log-writes.html)
- Ordering rule: completed WRITEs are not logged immediately. They are queued and attached to the next REQ_PREFLUSH. Example: `W1,W2,W3,C3,C2,Wflush,C1,Cflush` is logged as `W3,W2,flush,W1...`, which simulates "the worst case scenario with regard to power failures". Only writes completed before the flush belong to the pre-flush set. — [kernel docs: dm-log-writes](https://docs.kernel.org/admin-guide/device-mapper/log-writes.html)
- FUA writes skip the queue and are logged on completion. DISCARDs are handled like writes so the order is preserved. — [kernel docs: dm-log-writes](https://docs.kernel.org/admin-guide/device-mapper/log-writes.html)
- Block-layer contract: REQ_PREFLUSH "explicitly guarantees that previously completed write requests are on non-volatile storage before the flagged bio starts". REQ_FUA means completion "is only signaled after the data has been committed to non-volatile storage." — [kernel docs: writeback cache control](https://docs.kernel.org/block/writeback_cache_control.html)

**DRBD (kernel block replication, long-distance async)**
- Protocol A: a write is complete when the local write finishes. "In case of forced fail-over, data loss may occur", but the peer stays consistent. With DRBD Proxy, "it makes an effective disaster recovery solution." — [DRBD 9 User Guide](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- Protocol B: complete when "the replication packet has reached the peer node". Protocol C: complete when both disks confirm, and "loss of a single node is guaranteed not to lead to any data loss". "By far, the most commonly used replication protocol in DRBD setups is protocol C." — [DRBD 9 User Guide](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- With protocol A over thin links, "the writing application will block as soon as the socket output buffer is full". DRBD Proxy buffers and compresses changed data to absorb bursts. Protocol choice affects "protection and latency", while "Throughput ... is largely independent of the replication protocol selected." — [DRBD 9 User Guide](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- DRBD bypasses the write cache when needed to enforce "implicit write-after-write dependencies" and activity-log updates. — [DRBD 9 User Guide](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)

**Ceph RBD mirroring**
- Journal-based: "Every write to the RBD image is first recorded to the associated journal before modifying the actual image". The journal "records all modifications to the image in the order they occur". The remote replays it for crash-consistent replicas. Cost: "expect write latencies to nearly double". Requires Jewel or later. — [Ceph docs: RBD mirroring](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Snapshot-based (Octopus or later): periodic mirror-snapshots. The remote copies diffs (fast via `fast-diff`), and "the complete delta between two snapshots will need to be synced prior to use during a failover". Partial deltas are rolled back at failover. Schedules are set in m/h/d/w, with 5 mirror-snapshots kept by default. — [Ceph docs: RBD mirroring](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)

**ZFS ZIL / SLOG (local intent log for sync writes)**
- Sync writes are not acknowledged until logged in the ZIL. The ZIL is read back only after a crash, to replay what had not yet reached a committed transaction group. A SLOG moves the log to a fast separate device without changing the logic. With `sync=standard`, async writes are not protected by the ZIL, and `sync=always` forces all writes through it. — [TrueNAS: ZIL and SLOG demystified](https://www.truenas.com/blog/zfs-zil-and-slog-demystified); [TrueNAS: To SLOG or not to SLOG](https://www.truenas.com/blog/o-slog-not-slog-best-configure-zfs-intent-log)

**Commercial continuous data protection (CDP)**
- AWS Elastic Disaster Recovery (formerly CloudEndure): an agent on each source server does an initial sync, then "monitors and replicates block-level changes in real time" to EBS volumes in a staging subnet. RPO is "typically in the sub-second range". — [AWS DRS concepts](https://docs.aws.amazon.com/drs/latest/userguide/CloudEndure-Concepts.html); [AWS DRS FAQ](https://aws.amazon.com/disaster-recovery/faqs/)
- Zerto: hypervisor-level write splitting into a journal at the target. "Every few seconds, a checkpoint is also written to each journal". These crash-consistent checkpoints "guarantee write order fidelity", and recovery picks one checkpoint. Zerto claims recovery points at "a granularity of seconds". A third-party guide gives 5-15 s as typical. — [Zerto docs: How Zerto recovery works](https://s3.amazonaws.com/zertodownload_docs/8.5_Latest/Zerto%20Virtual%20Replication%20Zerto%20Virtual%20Manager%20(ZVM)%20-%20AWS%20Online%20Help/Content/AdminVC/How_Zerto_Recovery_Works.htm); [Zerto docs: Role of the journal](https://s3.amazonaws.com/zertodownload_docs/8.5_Latest/Zerto%20Virtual%20Replication%20Zerto%20Virtual%20Manager%20(ZVM)%20-%20AWS%20Online%20Help/Content/AdminVC/The_Role_of_the_Journal_During_Protection.htm); [third-party guide](https://erikevenson.github.io/architect/providers/zerto/dr-migration)
- Azure Site Recovery (Azure-to-Azure): crash-consistent recovery points every 5 minutes by default, and this cannot be changed. App-consistent points have a minimum frequency of 1 hour and are off in the default policy. — [Microsoft Learn: Azure-to-Azure common questions](https://learn.microsoft.com/azure/site-recovery/azure-to-azure-common-questions)

### Inferences
- These products show that crash-consistent remote copies of arbitrary VMs, with RPO from under a second to seconds, are a solved problem. They do it with an ordered write journal plus consistent cut points, not by understanding the application. ASR's 5-minute points and Ceph's snapshot mode are the cheap alternative: periodic dirty-block diffs, where RPO equals the interval and bandwidth is lower because overwrites inside the interval collapse.
- Ceph's "latency nearly doubles" for journaling is the cost of a synchronous journal write in front of the data write in the same cluster. In our design the local journal append on the laptop should be cheap (sequential). The remote ship should be async so WAN latency stays off the write path.
- DRBD protocol A's "block when buffer full" is the behaviour we must copy deliberately to bound RPO: if the guest writes faster than the uplink, stall or throttle the guest instead of letting lag grow without limit.

### Gaps
- Ceph: the current docs page has no deprecation statement or recommendation between journal and snapshot mirroring. I could not confirm in this session the common view that snapshot mode is now preferred and journaling is less maintained.
- `zfs_txg_timeout` default (5 s) was not confirmed by a fetched source. It is from my knowledge of OpenZFS.
- AWS DRS bandwidth needs and on-disk journal design are not public. Zerto's per-VM journal sizing guidance was not fetched.
- I did not find whether Btrfs has an equivalent continuous replication (send/receive is snapshot-based and periodic).

---

## 6. Key insight: does the WAL idea help when the app inside the VM is arbitrary? What is the minimum to ship for crash consistency?

### Takeaway
Yes, in its structural form, not its semantic form. An arbitrary guest (filesystem plus apps) already relies only on the block-device contract: writes completed before a FLUSH (REQ_PREFLUSH) must be durable before anything after the flush, and FUA writes are durable on completion. Writes between two flushes have no guaranteed order. So the minimum to ship is the stream of block writes (and discards), grouped into epochs bounded by guest flush/FUA, applied at the central server one epoch at a time and atomically, in order. A remote image cut at any epoch boundary looks exactly like a power cut to the guest, which journaling filesystems and databases already survive. The RPO is then the replication lag (seconds), and it is bounded only if the guest is throttled when lag exceeds a budget. Zero loss needs the guest's flush to wait for a remote ack, which costs one WAN RTT (20-80 ms) per fsync.

### Cited Findings
- The block-device contract is only PREFLUSH ("previously completed write requests are on non-volatile storage before the flagged bio starts") and FUA (completion "only signaled after the data has been committed to non-volatile storage"). — [kernel docs: writeback cache control](https://docs.kernel.org/block/writeback_cache_control.html)
- dm-log-writes sets the consistent cut at the flush. Writes completed before the flush go into one group, which may be reordered internally. That is enough to reproduce any state a power failure could produce. — [kernel docs: dm-log-writes](https://docs.kernel.org/admin-guide/device-mapper/log-writes.html)
- Commercial products use the same idea. Zerto's periodic checkpoints "guarantee write order fidelity", Ceph's journal "records all modifications to the image in the order they occur", and Ceph/Litestream roll back or skip partially applied deltas. — [Zerto docs](https://s3.amazonaws.com/zertodownload_docs/8.5_Latest/Zerto%20Virtual%20Replication%20Zerto%20Virtual%20Manager%20(ZVM)%20-%20AWS%20Online%20Help/Content/AdminVC/How_Zerto_Recovery_Works.htm); [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/); [Litestream](https://litestream.io/how-it-works/)
- An async tail loss is "as if aborted cleanly" when the replica is an in-order prefix (PostgreSQL). DRBD protocol A peers are likewise consistent but may lose data. — [PostgreSQL docs](https://www.postgresql.org/docs/current/runtime-config-wal.html); [DRBD guide](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)

### Inferences (design-level, for the report writer)
- **Minimal crash-consistent protocol:** (1) Intercept every guest write, discard and flush at the virtual disk (e.g., NBD, ublk, vhost-user-blk, or a qemu/Cloud Hypervisor block backend). (2) Append to a local sequential journal with a monotonic sequence number and an epoch id that increments at each guest FLUSH/FUA. (3) Serve reads and writes from a full local copy of the disk, so I/O runs at local speed. (4) Stream journal records to the central server over one ordered connection. (5) The central server applies an epoch only after receiving it completely (atomic, like Litestream's "files replayed whole" and Ceph's rollback of partial deltas). The central image is then always some past power-cut state. (6) Fence with a term/generation number, so that a host which only partitioned cannot write after its VM has been resumed elsewhere (as Neon's safekeeper consensus does).
- **Three durability modes, mirroring `synchronous_commit` and DRBD A/B/C:**
  - *Async (DRBD A / sync_commit=off):* guest flush is acknowledged after a local flush. Writes run at local-NVMe latency. RPO equals the current lag: about the batch interval (e.g., 1 s, as in Litestream) under light load, unbounded under heavy load unless throttled.
  - *Bounded async:* async, but stall guest flushes (or all writes) once unshipped bytes or seconds exceed a budget, e.g. 5 s or N MB. This gives the "very small, bounded data loss" requirement. DRBD protocol A already blocks when its send buffer fills.
  - *Sync on flush (DRBD C / sync_commit=on):* guest FLUSH/FUA waits for the central server's durable ack. Ordinary buffered writes stay local-speed. Each fsync costs about 1 RTT (20-80 ms) plus upload time for that epoch's dirty data. This gives zero loss of acknowledged-durable data, but fsync-heavy guests (databases, package managers) slow down a lot. Possible hybrid: sync-on-flush only while the uplink keeps up, falling back to bounded async otherwise.
- **Bandwidth arithmetic:** 10-50 Mbps is about 1.25-6.25 MB/s. A guest writing a 1 GB file (e.g., `apt upgrade`, docker pull, build output) creates about 160-800 s of lag before compression or coalescing. Sustained guest write rates above about 1-6 MB/s cannot be protected at a low RPO, so throttling is required to keep the RPO bounded. Mitigations: compress journal records, and coalesce overwrites of the same block within an epoch, which is safe because epochs apply atomically. Larger epochs (snapshot-diff style, like ASR's 5 min or Ceph snapshot mode) save more bandwidth but raise the RPO.
- **Why the database WAL's efficiency does not transfer:** Aurora's order-of-magnitude network saving comes from shipping small logical redo records instead of pages. A block journal ships whole 4 KB+ blocks, including the guest filesystem's own journal writes, so a single app fsync may produce data, FS-journal and metadata block writes (write amplification). Logical log shipping only works if you control the app, as Neon does by changing Postgres and Litestream/LiteFS do by sitting under SQLite. Offer those as opt-in higher tiers (e.g., managed Postgres via WAL to the center) but not as the generic VPS mechanism.
- **Neon-style lazy fetch for a VM disk:** a laptop with no local copy could read blocks on demand from the center, like GetPage@LSN. At 20-80 ms per miss, cold boot and random reads would be very slow. Practical design: copy the base image to the laptop in the background (or keep a cached base image per host) and use lazy fetch only to start fast, prioritizing blocks on demand. A local cache tier as in Neon's LFC is mandatory.
- **Recovery when a laptop vanishes:** the central server holds base image plus applied epochs, which is a crash-consistent disk. Restart the VM on another host after fencing, with RPO equal to the lag at death. The guest sees an unclean shutdown (fsck/journal replay, DB crash recovery), which is the standard behaviour all the CDP products accept ("crash-consistent", not "application-consistent").
- **Snapshots and point-in-time recovery:** keeping the epoch log centrally, with compaction as in Litestream's L1/L2/L3 and Neon's layer files, gives point-in-time restore of VPS disks almost for free.

### Gaps
- No public measurements were found for userspace block interception overhead (NBD/ublk/vhost-user-blk) on WSL2 or Firecracker. This needs benchmarking. LiteFS's FUSE ceiling of about 100 tx/s per database is a cautionary data point.
- Firecracker/Cloud Hypervisor's handling of guest FLUSH (whether virtio-blk flush reaches the backend, and their cache modes) was outside this researcher's scope and should be checked.
- No source quantified the typical flush rate or write volume of a generic Linux VPS, which sets the bandwidth and RPO budget. Field measurement is needed.
