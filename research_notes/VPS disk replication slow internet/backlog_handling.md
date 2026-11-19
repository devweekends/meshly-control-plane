# How real replication systems handle a growing backlog when the link to the replica is slow or gone

Scope: what DRBD, PostgreSQL, MySQL, Kafka/Raft, Ceph rbd-mirror, AWS DRS, Zerto, Azure Site Recovery and vSphere Replication do when writes outpace the link, with defaults and numbers. These notes then apply the findings to Meshly's local write log (a laptop on 5-30 Mbps upload, 50-310 ms RTT to the hub). They do not repeat the earlier report `reports/VPS disk replication architecture.md`.

## 1. DRBD: send buffer, congestion policy, Ahead/Behind, falling back to a bitmap, and resync

### Takeaway
By default DRBD **blocks the application** when the TCP send queue is full (`on-congestion block`). With `pull-ahead` it stops replicating writes and only marks the changed blocks in a bitmap ("Ahead/Behind"). It resyncs later, and the peer is **Inconsistent** until that resync finishes. A `before-resync-target` snapshot exists so the peer still holds one consistent copy during the resync. LINBIT says to use `pull-ahead` only together with DRBD Proxy, which supplies a large RAM buffer.

### Cited Findings
- Protocol A: a write completes once the local disk write is done and the packet is in the local TCP send buffer. It is "most often used in long distance replication scenarios". Protocol C, where both disks confirm the write, is "by far the most commonly used". — [LINBIT DRBD 9 User Guide §2.3](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- When the socket output buffer is full, the writing application blocks (the guide points to `sndbuf-size`). — [DRBD 9 User Guide §2.3](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- `sndbuf-size`: the default 0 lets the size adjust dynamically. The maximum is 10 MiB. "Values below 32 KiB are harmful to the throughput". Large buffers help most with protocol A over high-latency links. — [drbd.conf(5), DRBD 9 man page](https://linbit.com/man/v9/?linbitman=drbd.conf.5.html)
- `on-congestion`: "By default, DRBD blocks when the TCP send queue is full." The default policy is `block`. `pull-ahead` (meant for use with DRBD Proxy) switches to Ahead/Behind mode before the queue fills: writes stop going to the peer, which falls behind until it is resynchronized. — [drbd.conf(5)](https://linbit.com/man/v9/?linbitman=drbd.conf.5.html). (DRBD 8.3/8.4 also had a `disconnect` value. The v9 page I read lists only `block` and `pull-ahead`, so I could not confirm `disconnect` for v9.)
- `congestion-fill`: "defines how much data is allowed to be 'in flight' in this connection". The default 0 disables it, and the maximum is 10 GiB. `congestion-extents`: "how many bitmap extents may be active". Its default and limits are the same as `al-extents`, and it only takes effect when set below `al-extents`. — [drbd.conf(5)](https://linbit.com/man/v9/?linbitman=drbd.conf.5.html)
- `al-extents`: "The activity log consists of a number of 4-Megabyte segments". The default is 1237, the minimum 7 and the maximum 65536. A larger value speeds up writes but lengthens the resync after a crash. — [drbd.conf(5)](https://linbit.com/man/v9/?linbitman=drbd.conf.5.html)
- Recommended config (§5.13): `on-congestion pull-ahead; congestion-fill 2G; congestion-extents 2000;`. Pull-ahead should be used "if and only if you are using DRBD with DRBD Proxy". A good `congestion-fill` is "90% of the allocated DRBD proxy buffer memory", and a good `congestion-extents` is "90% of your configured al-extents". — [DRBD 9 User Guide §5.13](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- Ahead state definition: "Data replication was suspended, since the link can not cope with the load." When bandwidth returns, replication resumes and a background sync follows. — [DRBD 9 User Guide §2.9 and §5.2.6](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- Bitmap cost: at the default 4 KiB granularity DRBD "needs about 32MiB of RAM per 1TiB of storage". With 1 MiB granularity (DRBD 9.3+), 1 PiB needs 128 MiB. — [DRBD 9 User Guide §1.5.2](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- During resync the target is "partly obsolete and partly already updated. This state of data is called inconsistent", and such a node "generally cannot be put into operation". Resync runs in on-disk block order ("natural on-disk block layout"), not in the order the writes happened. — [DRBD 9 User Guide §2.8](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- `before-resync-target`: "Called on a resync target before a resync begins … can be used for creating a snapshot of the lower-level device for the duration of the resync". If the source vanishes mid-resync, rolling back to that snapshot restores a consistent state. `after-resync-target` runs when the target goes from Inconsistent to Consistent and normally deletes the snapshot. — [drbd.conf(5)](https://linbit.com/man/v9/?linbitman=drbd.conf.5.html); LVM automation is described in [User Guide §2.8 / §10.3](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- Resync controller defaults: `c-plan-ahead` 20 (units of 0.1 s), `c-fill-target` 100 sectors, `c-max-rate` 102400 KiB/s (0 means unlimited since 9.0.28), `c-min-rate` 250 KiB/s. — [drbd.conf(5)](https://linbit.com/man/v9/?linbitman=drbd.conf.5.html)
- Resync tuning: "A good starting value for c-fill-target is BDP * 2". For a 100 Mbit WAN link with 200 ms latency, "a good starting value … would be 3MB". The example config uses `c-plan-ahead 5; c-max-rate 10M; c-fill-target 2M`. For a fixed rate, a rule of thumb is about 30% of replication bandwidth. Variable-rate sync is the default since 8.4.0. — [DRBD 9 User Guide §5.11](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- Checksum-based resync (`csums-alg` such as sha1, md5 or crc32c) sends only blocks whose checksums differ. — [DRBD 9 User Guide §5.12](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- DRBD Proxy: the buffer is "freely configurable, only limited by the address room size and available physical RAM". The example config uses `memlimit 512M`, and memlimit can only be raised at runtime. Compression: lz4 gives "1:2 to 1:4", zlib "1:3 to 1:5", lzma "1:10 to 1:40". With Proxy "the activity log should be reasonably large". — [DRBD 9 User Guide §2.18, §6.1, §6.5-6.7](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)

### Inferences
- DRBD's design matches Meshly's choice almost exactly. It keeps an ordered in-flight buffer (TCP sndbuf plus the Proxy RAM buffer, so a consistent replica at all times). When that buffer passes a fill threshold (`congestion-fill`, about 90% of the buffer) or the dirty-region set grows too large (`congestion-extents`), it drops to a dirty bitmap (Ahead/Behind). Recovery is then an out-of-order resync that leaves the replica inconsistent unless the target is snapshotted first. Meshly's local SSD log plays the role of DRBD Proxy's buffer, only on disk instead of RAM.
- LINBIT's own default is `block`: it prefers stalling the application to silently degrading the replica. That works for data-centre links, but on a 5 Mbps home uplink it would freeze the guest. So Meshly needs a pull-ahead-style mode.
- Meshly's hub should copy the `before-resync-target` idea: start every bitmap catch-up in a scratch copy or snapshot and switch it in atomically.

### Gaps
- I could not confirm whether `on-congestion disconnect` still exists in DRBD 9, or a documented default size for DRBD Proxy's buffer. The guide gives only a 512M example.
- I found no LINBIT failure story about pull-ahead.

## 2. PostgreSQL: slots that keep WAL until the disk fills, caps that invalidate the slot, and synchronous commit hangs

### Takeaway
A PostgreSQL replication slot keeps WAL on the primary **without limit by default** (`max_slot_wal_keep_size = -1`). A dead or slow consumer therefore fills `pg_wal` and takes the primary down. That is a well-documented outage pattern. The fix is a cap that sacrifices the replica (it must be rebuilt), not the primary. Synchronous replication does the reverse: commits wait, possibly forever, if the synchronous standby is gone.

### Cited Findings
- `max_slot_wal_keep_size`: the default is -1, so slots "may retain an unlimited amount of WAL files". When set, if a slot's `restart_lsn` falls behind by more than the limit, "the standby using the slot may no longer be able to continue replication due to removal of required WAL files". WAL availability shows in `pg_replication_slots`. — [PostgreSQL 18 docs, Replication config](https://www.postgresql.org/docs/18/runtime-config-replication.html)
- `idle_replication_slot_timeout` (new in PG 18): it invalidates slots that have been inactive longer than the setting. The default is 0 (disabled). The check runs at checkpoint. — [PostgreSQL 18 docs](https://www.postgresql.org/docs/18/runtime-config-replication.html)
- `wal_keep_size`: the default is 0. If a standby falls behind by more than this, "the sending server might remove a WAL segment still needed by the standby, in which case the replication connection will be terminated". — [PostgreSQL 17 docs](https://www.postgresql.org/docs/17/runtime-config-replication.html)
- `wal_sender_timeout` and `wal_receiver_timeout` both default to 60 s and end replication connections that are inactive for longer. `max_wal_senders` defaults to 10. — [PostgreSQL 17 docs](https://www.postgresql.org/docs/17/runtime-config-replication.html)
- The docs warn: "replication slots can cause the server to retain so many WAL segments that they fill up the space allocated for pg_wal." — [PostgreSQL 18 docs §26.2.6](https://www.postgresql.org/docs/18/warm-standby.html)
- Synchronous replication: commits "may never be completed if any one of the synchronous standbys should crash". Transaction locks stay held while waiting. The minimum added wait is one RTT. Advice: name several candidate standbys, use `FIRST n (...)` or `ANY n (...)` quorum, or lower or disable `synchronous_standby_names` and reload. — [PostgreSQL 18 docs §26.2.8](https://www.postgresql.org/docs/18/warm-standby.html)
- `synchronous_commit` levels: `remote_write` waits until the standby's OS has received the data but not flushed it, `on` waits for a durable flush on the standby, and `remote_apply` waits until the change is replayed and visible. — [PostgreSQL 18 docs §26.2.8](https://www.postgresql.org/docs/18/warm-standby.html)
- Incidents:
  - A near-outage write-up found a WAL directory filling most of the disk. Dropping the inactive slots brought usage down to about 40 GB. — [Sasi Kumar, DEV](https://dev.to/sasikumart/postgres-almost-outage-postmortem-the-hidden-dangers-of-replication-slots-and-autovacuum-2nem)
  - In a Qlik Replicate production outage, an inactive slot exhausted storage on the production database. — [Qlik Community](https://community.qlik.com/t5/Qlik-Replicate/Replicate-task-impacted-our-entire-DB/m-p/2163139)
  - Gunnar Morling's "insatiable replication slot" post describes the same pattern for logical replication / Debezium. — [morling.dev](https://morling.dev/blog/insatiable-postgres-replication-slot)
  - An Azure-flavoured RCA reports the server switched to read-only once storage passed 95%. — [Substack RCA](https://haiderzdbre.substack.com/p/postgresql-logical-replication-slots-disk-space) (a personal blog; treat as anecdotal)
- Common monitoring thresholds in vendor runbooks: alert on a slot inactive for more than 24 h, retained WAL above 10 GB, or storage above 90%. — [Netdata guide](https://www.netdata.cloud/guides/postgres/postgres-replication-slot-bloat/) (vendor guidance, not a standard)

### Inferences
- The lesson for Meshly: an **uncapped** local log is a PostgreSQL slot with `max_slot_wal_keep_size = -1`. It will eventually fill the volunteer's SSD, and the host's own workload is the victim. The cap must exist and must trigger degradation (bitmap mode or a forced re-seed), never host disk exhaustion.
- PostgreSQL's design is binary: a slot is either intact or invalidated, which means rebuild from a base backup. Meshly can do better by degrading to a dirty bitmap (as DRBD does) instead of a full re-seed.
- The synchronous-commit hang is the "pause the writer" option. On a residential link it turns a network outage into a VPS outage.

### Gaps
- I did not find a large-company public postmortem specifically about a physical-replica slot filling a primary's disk. The available stories are blogs and community threads.

## 3. MySQL semi-synchronous replication: timeout, then fall back to async, then switch back automatically

### Takeaway
MySQL waits up to **10 s** (`rpl_semi_sync_source_timeout = 10000` ms) for a replica's acknowledgement. After that it silently becomes asynchronous, and it returns to semi-sync automatically once a replica catches up. This is the classic "degrade instead of block" policy.

### Cited Findings
- "If a timeout occurs without any replica having acknowledged the transaction, the source reverts to asynchronous replication. When at least one semisynchronous replica catches up, the source returns to semisynchronous replication." — [MySQL 8.4 Semisynchronous Replication](https://dev.mysql.com/doc/refman/8.4/en/replication-semisync.html)
- `rpl_semi_sync_source_timeout`: default 10000 ms (10 s). — [MySQL 8.4 Source options](https://dev.mysql.com/doc/refman/8.4/en/replication-options-source.html)
- `rpl_semi_sync_source_wait_for_replica_count`: default 1 (range 1-65535). — [MySQL 8.4 Source options](https://dev.mysql.com/doc/refman/8.4/en/replication-options-source.html)
- `rpl_semi_sync_source_wait_no_replica`: default ON. When OFF, the source reverts to async as soon as the replica count drops below the required count, instead of waiting for the timeout. — [MySQL 8.4 Source options](https://dev.mysql.com/doc/refman/8.4/en/replication-options-source.html)
- `rpl_semi_sync_source_wait_point`: default `AFTER_SYNC`, which waits after the binlog is synced and before the engine commit. That makes failover lossless, but the old source "must be discarded" because its binlog may hold transactions that were never acknowledged. `AFTER_COMMIT` lets other clients see data that a failover can later lose. — [MySQL 8.4 Source options](https://dev.mysql.com/doc/refman/8.4/en/replication-options-source.html)

### Inferences
- Applied to Meshly: if any synchronous mode is ever offered (for example "flush waits for the hub ack"), it needs a MySQL-style timeout that drops to async, plus an automatic switch back once the backlog drains. Without that, a slow link becomes a stalled VPS.

### Gaps
- I did not pull a specific incident where a silent async fallback caused data loss. It is widely discussed but was not verified here.

## 4. Kafka ISR and Raft: detecting lagging followers, dropping them, and catching up from a snapshot

### Takeaway
Leader-based logs drop a follower that is too far behind from the set that writes wait on (Kafka's ISR: no catch-up within `replica.lag.time.max.ms`, default 30 s). The follower catches up in the background. If the leader has already discarded the log the follower needs, the follower gets a snapshot instead (Raft InstallSnapshot).

### Cited Findings
- `replica.lag.time.max.ms` was raised from 10000 to 30000 by KIP-537 (`zookeeper.session.timeout.ms` went from 6000 to 18000). The reason: cloud environments cause "more spurious timeouts which can have a bad impact on partition availability", and shrinking the ISR too aggressively can remove a node that would be a good leader if the fault was actually on the leader's side. — [KIP-537](https://cwiki.apache.org/confluence/display/KAFKA/KIP-537%3A+Increase+default+zookeeper+session+timeout)
- Raft (Ongaro & Ousterhout, §7 "Log compaction"): each server snapshots its state and discards log entries up to the last included index. When a follower lags so far that the leader has already discarded the entries it needs, the leader sends its snapshot with the InstallSnapshot RPC. The follower throws away its conflicting log and replaces its state with the snapshot. — [Raft paper (extended)](https://raft.github.io/raft.pdf)

### Inferences
- The pattern for Meshly: (a) a time-based lag threshold, not a byte threshold alone, to decide that the link is "behind" and degrade; (b) a hysteresis window long enough not to flap on home Wi-Fi (Kafka moved from 10 s to 30 s for exactly this reason); (c) when the log has been truncated past what the replica holds, catch up from a full or delta image (InstallSnapshot is the analogue of Meshly's bitmap or full resync).

### Gaps
- I could not fetch the Kafka documentation pages (kafka.apache.org returned a JS redirect shell). So the following are **not verified in this session**: `min.insync.replicas` (default 1), `unclean.leader.election.enable` (default false), the `NotEnoughReplicas` behaviour with `acks=all`, and follower OffsetOutOfRange handling.

## 5. Commercial and cloud DR products: churn limits and what they do when churn exceeds bandwidth

### Takeaway
Every DR product **falls back from an ordered journal or stream to a changed-block bitmap or rescan** when the link cannot keep up or drops (Zerto "Bitmap Sync", AWS DRS "backlog/rescan", DRBD Ahead/Behind). Each publishes per-disk churn limits of a few MB/s. Azure's baseline is **2 MB/s per disk (168 GB/day)** and **54 MB/s per VM**. That is already 3x more than a 5 Mbps (0.625 MB/s) home uplink can carry uncompressed.

### Cited Findings
**Azure Site Recovery (Azure-to-Azure)**
- Per-disk churn limits, by replica disk type and I/O size:
  - Standard storage, 8 KB I/O: 2 MB/s, 168 GB/day per disk.
  - Premium SSD 128 GiB or more: 2 MB/s at 8 KB I/O, 4 MB/s (336 GB/day) at 16 KB, 8 MB/s (672 GB/day) at 32 KB or more.
  - Premium SSD 512 GiB or more: 5 MB/s (421 GB/day) at 8 KB, 20 MB/s (1,684 GB/day) at 16 KB or more.

  "Normal Churn supports up to 54 MB/s per VM". Eligible High Churn configurations support "up to 500 MB/s per VM and 250 MB/s per disk", and other High Churn configurations are limited to 54 or 100 MB/s per VM. The limits "are based on tests but don't cover all possible application I/O combinations". — [ASR Azure-to-Azure support matrix (updated 2026-11-05)](https://learn.microsoft.com/en-us/azure/site-recovery/azure-to-azure-support-matrix)
- Cache storage account capacity: a V2 account holds 750 disks at 4 MB/s per disk, or 375 disks at 8 MB/s. A V1 account holds 300 or 150. — [ASR support matrix](https://learn.microsoft.com/en-us/azure/site-recovery/azure-to-azure-support-matrix)

**AWS Elastic Disaster Recovery (DRS)**
- When the server falls out of CDP mode: "Lag – the amount of time since the server was last in CDP mode. Backlog – the amount of data that was written to the disk and still needs to be replicated … ETA – estimated time remaining to return to CDP." — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)
- Cause, per AWS: "The rate of data changes on the source server exceeds the available replication bandwidth. Elastic Disaster Recovery cannot catch up with the ongoing writes". During a write spike, "lag grows until Elastic Disaster Recovery flushes the backlog". — [AWS DRS replication performance errors](https://docs.aws.amazon.com/drs/latest/userguide/replication-performance-errors.html)
- By default DRS uses all available bandwidth over 5 concurrent connections, and you can throttle it per server. — [AWS DRS replication performance errors](https://docs.aws.amazon.com/drs/latest/userguide/replication-performance-errors.html)
- "LZ4 compression during transit resulting in 60-70% compression depending on the type of data". — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)
- Rescan: "the agent … rereads the data on all replicated disks and transmits any differences". Causes include a hard reboot or crash, disk resize, writes made while the driver was unhooked, and the service having no resume point. Replication is crash-consistent. Point-in-time snapshots are kept every 10 min for the last hour, hourly for 24 h, and daily for 7 days (configurable 1-365 days). The replication server is a t3.small by default, at about 15 volumes per server. — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)

**Zerto**
- Bitmap Sync is triggered by "insufficient resources to sustain replication of the protected application's I/O load", such as a WAN failure, a network bottleneck, or host or storage problems. A "smart bitmap" tracks changed areas. DR remains available from earlier checkpoints, but "check points are not generated to journal" during the sync. It is the fastest sync type. — [AssureStor: How to interpret Zerto syncs](https://assurestor.freshdesk.com/support/solutions/articles/16000157227-how-to-interpret-zerto-syncs)
- Delta Sync compares source and target VMDKs by MD5 checksums. It runs after a host-down event, a pre-seed, or a failover with reverse protection. "No DR activity is available" during it. Initial Sync is the slowest, with no DR. — [AssureStor](https://assurestor.freshdesk.com/support/solutions/articles/16000157227-how-to-interpret-zerto-syncs)
- Journal hard limit (alert VRA0039): when the journal reaches its configured hard limit, Zerto removes older checkpoints to make room for new ones, which shortens the recoverable history. A warning threshold must be set below the hard limit. — [Zerto Alerts VRA0039](https://help.saas.zerto.com/ErrorsGuide/Alerts_ALL.2.132.html) (via search summary; page not fully read)
- Sources disagree on whether recovery is possible during Bitmap Sync: AssureStor/HPE say yes from older points, while some Zerto pages say no recovery during Delta Sync. — [Zerto/HPE search results](https://community.hpe.com/t5/around-the-storage-block/deep-dive-zerto-sync-types-and-long-term-retention-with-tiering/ba-p/7156056) (page returned 403 to me)

**VMware vSphere Replication**
- During an RPO violation, replication keeps running but the RPO is not met. Once it is behind, "the second incremental sync begins as soon as the first one completes", until a replica that satisfies the RPO exists. Common causes: an initial full sync taking longer than the RPO, too little bandwidth, and target storage latency. The suggested fixes are more bandwidth, a looser RPO, or disabling replication on high-churn VMs. — [Broadcom KB 312689](https://knowledge.broadcom.com/external/article/312689/troubleshooting-vsphere-replication-slow.html); [vSphere Replication 9.0 admin guide](https://docs.vmware.com/en/vSphere-Replication/9.0/administration-guide/GUID-EBC97E8C-DA29-473E-AC1E-32C383823791.html)
- Incoming delta data is staged in redo logs at the target during a sync, so the replica is only updated once the delta is complete. A VMware blog says the scheduler averages the last 15 transfers plus 20%, while a Broadcom KB says the last 5 sync jobs, so the sources conflict. — [vSphere Replication docs/KBs via search](https://knowledge.broadcom.com/external/article/334259/vsphere-replication-recovery-point-objec.html)

**Ceph rbd-mirror**
- Journal-based mirroring writes everything twice ("expect write latencies to nearly double") and replays the journal in order on the peer, which is crash-consistent. Snapshot-based mirroring ships the deltas between periodic mirror-snapshots, and "any partially applied set of deltas will be rolled back at the moment of failover". `rbd_mirroring_max_mirroring_snapshots` defaults to 5. A split-brain image is not mirrored until it is demoted and `rbd mirror image resync` is run. For snapshot mode, resync copies data only up to the most recent mirror-snapshot. — [Ceph RBD mirroring docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)

### Inferences
- The industry-standard ladder is: ordered journal while it fits, then a changed-block bitmap (Zerto Bitmap Sync, DRBD Ahead/Behind), then a checksum compare or rescan when even the bitmap is untrusted (Zerto Delta Sync, DRS rescan after a crash, DRBD `csums-alg`). Meshly should implement the same three tiers.
- Ceph snapshot mirroring and vSphere both apply a delta into a staging area (a redo log or a pending snapshot) and **roll back partial deltas**. That is the "catch up into a shadow copy, then switch atomically" pattern. Meshly's hub already applies only complete batches. A bitmap resync needs the same treatment: it lands in a scratch copy, and the replica switches only when the copy is consistent.
- Azure's lowest documented churn tier (2 MB/s per disk) is 3.2x a 5 Mbps uplink and roughly half of a 30 Mbps uplink (3.75 MB/s). So a Meshly VM with database-like churn will **regularly** exceed the link, not only during outages. Meshly needs a documented per-VM churn budget the same way Azure does.

### Gaps
- I did not retrieve Azure Site Recovery's RPO-threshold alert defaults, or what ASR does when churn exceeds the limits (RPO grows, then resync). The page fetched did not state this.
- I did not retrieve vSphere's configurable RPO range or Zerto's default journal size and hard-limit percentages from primary docs.
- I found no documented per-disk churn limit for AWS DRS or Zerto, only "change rate exceeds bandwidth".

## 6. Generic patterns: bounded log spilling to a bitmap, coalescing, compression, shadow catch-up, and throttle vs pause vs drop

### Takeaway
Real systems choose one of three responses to a slow link: **block or throttle the writer** (DRBD `block`, PostgreSQL sync, MySQL semi-sync before the timeout), **degrade to async plus a bitmap** (DRBD pull-ahead, Zerto Bitmap Sync, DRS backlog, MySQL fallback), or **drop the replica and re-seed** (PostgreSQL slot invalidation, Kafka ISR removal, Raft snapshot). Bitmap catch-up always gives up write ordering, so the target is inconsistent until it is done. Every mature system protects against that with a snapshot or staging area on the target.

### Cited Findings
- Bitmap resync goes in on-disk order, and the target is "Inconsistent" until it finishes. — [DRBD 9 User Guide §2.8](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- A snapshot of the target before resync keeps one consistent copy. — [drbd.conf(5) before-resync-target](https://linbit.com/man/v9/?linbitman=drbd.conf.5.html)
- Partial deltas are rolled back at failover (Ceph snapshot mirroring). — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Compression ratios seen in practice:
  - DRBD Proxy: lz4 1:2-1:4, zlib 1:3-1:5, lzma 1:10-1:40. — [DRBD 9 User Guide §6.7.1](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
  - AWS DRS LZ4: 60-70%. — [AWS DRS FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)
- During Bitmap Sync, Zerto writes no checkpoints, so no new consistent recovery points appear until the sync ends. — [AssureStor](https://assurestor.freshdesk.com/support/solutions/articles/16000157227-how-to-interpret-zerto-syncs)

### Inferences
- **Coalescing overwrites** of the same block inside the backlog saves bandwidth (only the last version is sent). But if it crosses a flush/barrier boundary, the hub can apply a later write without the earlier writes that the guest's filesystem relied on (journal commit before metadata). That breaks crash consistency. It is safe only **within one epoch** (between two guest flushes, where the guest promised nothing about order), or across a whole contiguous range of epochs applied atomically as one unit at the hub. That unit is what a bitmap resync into a shadow copy is. This reasoning is my own and is consistent with DRBD/Zerto treating the bitmap phase as non-crash-consistent. No source above states it explicitly.
- **Throttle vs pause vs drop for a volunteer laptop:**
  - Pausing the writer (sync mode) is unacceptable: a cut link would freeze every VPS.
  - Gentle throttling (adding latency to guest writes when the log passes a high-water mark) is a legitimate middle ground, which DRBD `block` does implicitly.
  - Degrading to a bitmap should be the backstop.
  - Dropping replication entirely (re-seed) only when the bitmap itself is lost, for example after a crash without a clean bitmap flush (the DRS "hard reboot means rescan" rule).
- A suggested state machine, mirroring DRS's Lag/Backlog/ETA vocabulary: `InSync` → `Lagging` (log growing; expose lag, backlog and ETA to the customer) → `Ahead/Bitmap` (log over its cap: stop appending payloads, record dirty extents) → `Resyncing` (into a hub-side shadow; the last consistent point stays in force) → `InSync`.

### Gaps
- I found no published measurement of how much same-block coalescing saves for typical VM workloads.

## 7. How big the local log should be, and how systems size their buffers

### Takeaway
Sizing guidance across the board is "buffer = (write rate − link rate) × outage duration you want to ride out", capped well below the disk's free space, with a warning threshold below a hard limit. Examples: Zerto's warning below its hard limit, DRBD's 90%-of-buffer `congestion-fill`, and PostgreSQL's `max_slot_wal_keep_size`. On Meshly's links, even modest churn needs gigabytes per hour of outage.

### Cited Findings
- DRBD sets the fill trigger at 90% of the Proxy buffer and the extent trigger at 90% of al-extents. — [DRBD 9 User Guide §5.13](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- Zerto's journal has a warning threshold set below the hard limit. At the hard limit it trims the oldest checkpoints instead of stopping. — [Zerto VRA0039](https://help.saas.zerto.com/ErrorsGuide/Alerts_ALL.2.132.html)
- PostgreSQL caps retention with `max_slot_wal_keep_size` (unlimited by default; above the cap the slot loses WAL it needs). — [PostgreSQL 18 docs](https://www.postgresql.org/docs/18/runtime-config-replication.html)
- Azure's lowest churn tier is 2 MB/s = 168 GB/day per disk, and the per-VM limit is 54 MB/s. — [ASR support matrix](https://learn.microsoft.com/en-us/azure/site-recovery/azure-to-azure-support-matrix)
- DRBD's resync rate rule of thumb is about 30% of replication bandwidth. `c-fill-target` is about 2 × BDP (3 MB for 100 Mbit at 200 ms). — [DRBD 9 User Guide §5.11](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)

### Inferences (worked numbers for Meshly, my arithmetic)
- **Link capacity:**
  - A 5 Mbps uplink is 0.625 MB/s, about 2.2 GB/h or 54 GB/day.
  - A 30 Mbps uplink is 3.75 MB/s, about 13.5 GB/h.
  - With LZ4 at 1:2 (DRBD Proxy's low end, or DRS's 60-70% saving), the effective rate is about 1.25-2 MB/s at 5 Mbps.
- **Backlog growth during a full outage** equals the guest's write rate.
  - A VPS averaging 0.2 MB/s of writes (17 GB/day, roughly a tenth of Azure's lowest per-disk tier) adds about 0.7 GB/h. An 8-hour outage (a night, or a long load-shedding block) is then about 5.8 GB.
  - A VPS at Azure's 2 MB/s tier adds 7.2 GB/h, so 8 h is about 58 GB. That does not fit on a typical laptop SSD, and the bitmap fallback is mandatory.
- **Drain time after the link returns** is backlog ÷ (link rate − ongoing write rate). For example, 5.8 GB at 0.625 MB/s with 0.2 MB/s still being written takes about 3.8 h, which is why ETA reporting (as DRS does) matters.
- **Suggested policy:**
  - Set a per-VM hard cap of min(a fixed amount such as 8-16 GiB, a percentage such as 10-20% of free SSD space). Reserve SSD headroom for the host so the volunteer's own laptop never fills (the PostgreSQL lesson).
  - Warn at 70-80% of the cap. Start throttling guest writes or prioritising the upload at about 90% (DRBD's 90% rule).
  - At 100%, switch to bitmap mode. The bitmap costs about 32 MiB per TiB at 4 KiB granularity (DRBD's figure), or much less at 64 KiB-1 MiB granularity.
  - Also add a **time-based** trigger, Kafka-style: if the oldest unacked batch is older than N hours, go to bitmap mode early. Otherwise the hub's last consistent point is many hours stale anyway, and replaying a huge log is slower than a bitmap resync once same-block overwrites are common.

### Gaps
- No vendor I found publishes an explicit "write rate × outage" sizing formula. The formula above is standard engineering arithmetic, not a cited recommendation.
- I found no data on real write rates for small VPS workloads (median MB/s or GB/day) to plug into the formula. Meshly should measure its own fleet.
