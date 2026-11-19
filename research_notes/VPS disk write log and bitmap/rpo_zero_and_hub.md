# RPO zero and the hub: what "no data loss" can honestly mean for a VPS on a home laptop, the cost of sync vs async, and where the hub should run

Researched 2026-11-17. Prices are dated where found. Labels:
- **[prior notes]**: a fact carried over, with its source, from earlier Meshly research in `research_notes/`. It was not re-fetched this session.
- **[local measurement]**: the team's own RTT measurement from Lahore on 2026-11-09 (one laptop, one ISP).
- **[not re-fetched]**: a well-known documentation fact quoted from memory. Its URL was not opened this session, so check it before quoting it as exact.

Baseline used in the arithmetic (Meshly's own setup):
- Home upload is 5-30 Mbps. 5 Mbps = 0.625 MB/s and 30 Mbps = 3.75 MB/s.
- RTT from Lahore: UAE about 60 ms, Mumbai about 85 ms, Sydney about 310 ms.
- Today each VPS disk is copied to S3 Sydney every 60 s, so the RPO is about 1 min. The target is about 1,000 VPSs.

## Q1. How often do real workloads flush, and what does a synchronous hub ack cost per flush at 60/85/310 ms?

### Takeaway
In safe mode every flush waits at least one full round trip. A program that flushes one step at a time is capped at about 16 flushes/s to the UAE, about 11 to Mumbai and about 3 to Sydney. That is fine for an idle server or a lightly used database. It is very bad for package installs, which flush per file: dpkg/apt can wait on thousands of flushes, so one install can grow from about a minute to 16-80 minutes. Group commit helps only when many clients commit at the same time.

### Cited Findings
- **dpkg/apt flush per file.** dpkg calls fsync() for each file. apt "uses several fsync() calls on each package it installs, which is very slow, especially on non-SSD." — [Whonix forum](https://forums.whonix.org/t/speedup-whonix-11-build-time/19106); [KDE CI merge request](https://invent.kde.org/libraries/qca/-/merge_requests/46)
- **dpkg timings on local disk** (a Debian-devel poster, short install):

  | Run | Time |
  |---|---|
  | normal | 1m6.561s |
  | eatmydata (fsync made a no-op) | 0m1.911s |
  | `force-unsafe-io` | 0m9.096s |

  So about 97% of that install was spent waiting on flushes, even on a local disk. — [debian-devel, Jan 2025](https://lists.debian.org/debian-devel/2025/01/msg00007.html) (thread: [msg00006](https://lists.debian.org/debian-devel/2025/01/msg00006.html))
- **A large install** (texlive-full, KDE, GCC): about 250 min by default, about 140 min with `force-unsafe-io` and about 22 min with eatmydata. `force-unsafe-io` removes only some of the syncs. — Debian bug report quoted in a search summary ([linux.debian.bugs.dist](https://groups.google.com/g/linux.debian.bugs.dist/c/-5c7oSsW5Zo)). I could not isolate the exact bug URL.
- **PikaOS flush count.** Batching a package set's file syncs through io_uring grouped them into 554 ring submissions instead of 15,671 separate waits. Without io_uring it falls back to the serial path. — [PikaOS blog](https://blog.pika-os.com/how-we-made-apt-and-dpkg-faster)
- **eatmydata and apt-eatmydata.** eatmydata turns fsync into a no-op, and apt-eatmydata makes APT run dpkg through it. This is safe for throwaway chroots, but can corrupt data on power loss. — [apt-eatmydata control](https://tracker.debian.org/media/packages/a/apt-eatmydata/control-1); [Speeding up CI on dpkg systems](https://medium.com/opsops/speeding-up-ci-cd-on-dpkg-based-systems-ae5af774c557)
- **SQLite synchronous modes.**
  - The default is `synchronous=FULL` (EXTRA with `SQLITE_EXTRA_DURABLE`).
  - WAL + FULL does one WAL sync per commit, which makes commits survive power loss.
  - WAL + NORMAL: "the checkpoint is the only operation to issue an I/O barrier or sync operation". A commit "might roll back following a power loss or system crash", but it still survives an application crash.
  - A popular Go SQLite driver sets NORMAL in WAL mode.

  — [SQLite WAL](https://www.sqlite.org/wal.html); [PRAGMA synchronous](https://www.sqlite.org/pragma.html#pragma_synchronous); [agwa: SQLite durability](https://www.agwa.name/blog/post/sqlite_durability); [avi.im: SQLite fsync](https://avi.im/blag/2025/sqlite-fsync/)
- **SQLite in rollback-journal mode** needs about two device flushes per transaction. The FAQ says a transaction "normally requires two complete rotations of the disk platter" (about 60 transactions/s on a 7200 RPM disk). — [SQLite FAQ #19](https://www.sqlite.org/faq.html#q19) [not re-fetched]
- **MySQL/MariaDB.** With `innodb_flush_log_at_trx_commit=1` (the default) and the binary log on, a commit costs "2 syncs shared between a group of transactions instead of 3". `sync_binlog=1` plus `flush_log=1` is the most durable setting. A lone client pays both syncs on every commit. — [MariaDB: binlog group commit and InnoDB flushing](https://mariadb.com/kb/en/binlog-group-commit-and-innodb_flush_log_at_trx_commit); [MariaDB group commit](https://mariadb.com/kb/en/group-commit)
- **PostgreSQL.**
  - With `synchronous_commit=on` (the default), each commit waits for a WAL flush.
  - `commit_delay` lets several transactions share one WAL flush (group commit).
  - The levels are `off`, `local`, `remote_write`, `on` and `remote_apply`.

  — [PostgreSQL WAL configuration](https://www.postgresql.org/docs/current/runtime-config-wal.html) [not re-fetched]
- **ext4 background flushes.** The `commit=nrsec` mount option defaults to 5 s. ext4 commits its journal at least every 5 s while anything changes, so there are background flushes even with no fsync. — [kernel ext4 docs](https://docs.kernel.org/admin-guide/ext4.html) [not re-fetched]
- **DRBD over distance.** LINBIT sets no distance limit for protocol C: "network latency between replicas will become I/O latency, which the application writing to DRBD will have to tolerate." In LINBIT's own test, adding 20 ms of delay left only 41% of the IOPS reached with minimal latency. — [LINBIT: impact of network latency on DRBD writes](https://linbit.com/blog/the-impact-of-network-latency-on-write-performance-when-using-drbd/)
- **No measured cross-region pgbench result was found.**
  - Kukushkin (PGConf.DE 2025) charts RTT against TPS with tc-netem, 10-250 clients and `synchronous_commit=on`. The charts are images, so no numbers could be read.
  - Fujitsu (2024) reports that TPS falls and write latency spikes as injected latency rises.
  - Cross-AZ Multi-AZ RDS/Aurora pgbench runs got about 47 and 36 TPS.

  — [Kukushkin slides](https://www.postgresql.eu/events/pgconfde2025/sessions/session/6559/slides/663/Myths%20and%20Truths%20about%20Synchronous%20Replication%20in%20PostgreSQL.pdf); [Fujitsu](https://www.postgresql.fastware.com/pzone/2024-09-fep-ha-network-latency-tests); [dev.to Multi-AZ commit waits](https://dev.to/aws-heroes/multi-az-postgresql-commit-wait-events-walsync-syncrep-xactsync-2hp2)
- **Neon** commits after a quorum of safekeepers acknowledges the WAL. Neon keeps compute and safekeepers in one region, so the quorum RTT is about 1 ms. — [Neon architecture](https://neon.com/docs/introduction/architecture-overview) [prior notes]

### Inferences
- **Cost model for one flush in safe mode:**

  t_flush ≈ RTT + (flush bytes ÷ uplink) + hub durable-write time

  The local SSD flush runs at the same time and is much smaller.
- **Time to send the bytes (serialization):**

  | Flush size | at 5 Mbps | at 30 Mbps |
  |---|---|---|
  | 4 KiB (32,768 bits) | 6.6 ms | 1.1 ms |
  | 16 KiB | 26.2 ms | 4.4 ms |
  | 1 MiB | 1.68 s | 0.28 s |

  On a 5 Mbps line a large flush costs more in sending time than in RTT.
- **Small flush (30 Mbps, about 1-2 ms hub write):** t_flush ≈ UAE 62 ms, Mumbai 87 ms, Sydney 312 ms. One thread that flushes, waits, then flushes again is capped at:

  | Hub | Flushes/s |
  |---|---|
  | UAE | 1000/62 ≈ 16 |
  | Mumbai | 1000/87 ≈ 11.5 |
  | Sydney | 1000/312 ≈ 3.2 |

  A local SSD manages hundreds to thousands per second. That local figure is an assumption, not measured here.
- **Workload effects:**

  | Workload | Flushes | UAE | Mumbai | Sydney |
  |---|---|---|---|---|
  | PostgreSQL, one client | 1 per commit | ≈16 TPS | ≈11 TPS | ≈3 TPS |
  | MySQL with binlog, one client | 2 per commit | ≈8 TPS | ≈5.7 TPS | ≈1.6 TPS |
  | SQLite rollback journal | ≥2 per transaction | ≤8 tx/s | ≤5.7 tx/s | ≤1.6 tx/s |
  | SQLite WAL+FULL | 1 per commit | ≈16 tx/s | ≈11 tx/s | ≈3 tx/s |
  | SQLite WAL+NORMAL | ~0 per commit | unaffected | unaffected | unaffected |

  NORMAL is unaffected only because it never asks for durability.
- **Group commit.** N concurrent committers share one flush, so throughput ≈ N ÷ t_flush. Upload speed then becomes the limit. At 5 Mbps (0.625 MB/s) with about 1-2 KB of WAL per transaction, the ceiling is about 300-600 TPS in any mode. That WAL size is an assumption; full-page writes after a checkpoint raise it a lot.
- **apt/dpkg (the worst common case):** using PikaOS's 15,671 serial flush waits.

  | Hub | 15,671 serial waits | 554 batched waits |
  |---|---|---|
  | UAE (62 ms) | 972 s ≈ 16 min | ≈ 34 s |
  | Mumbai (87 ms) | 1,363 s ≈ 23 min | ≈ 48 s |
  | Sydney (312 ms) | 4,889 s ≈ 81 min | ≈ 173 s |

  Safe mode therefore needs an escape hatch for package installs, such as eatmydata or a temporary switch to fast mode, or users will think the VPS is broken.
- **ext4's 5-second journal commit** adds about 0.2 background flushes/s per busy filesystem. In safe mode these delay only the threads waiting on that commit; they are not a per-call cost.
- **LINBIT's figure is a scale check.** 20 ms already cut IOPS to 41%. Our 60-310 ms is 3-15 times worse, so synchronous mode is a niche option, not the default.

### Gaps
- I found no source for how often git, npm, pip or `docker pull`/containerd layer extraction flush. Git's `core.fsync` default component set was not verified. Measure these on our own stack (count `REQ_PREFLUSH`/FUA at the virtual disk).
- I found no published cross-region PostgreSQL synchronous-standby benchmark with real RTT and TPS numbers. Reproduce one with tc-netem at 60/85/310 ms.
- The number of device flushes per dpkg file depends on ext4 behaviour (one journal commit may cover many files). The true count per package must be measured.
- Local flush latency of consumer NVMe in volunteer laptops was not sourced.

## Q2. What does async, seconds-level replication achieve and lose?

### Takeaway
Async keeps local-disk speed and loses only the writes still queued: about 1-2 s when the line keeps up. The catch is the uplink. Any burst bigger than 0.6-3.75 MB/s, even after compression, builds a backlog. For example, a 1 GB image pull on a 5 Mbps line leaves 14-27 minutes of unprotected writes unless the VPS is slowed down. So "seconds behind" is only honest if the lag is shown to the user and capped (by throttling the guest).

### Cited Findings
- **AWS DRS** replicates block changes continuously, with RPO "typically in the sub-second range". — [AWS DRS FAQ](https://aws.amazon.com/disaster-recovery/faqs/) [prior notes]
- **Zerto** (vendor claims):
  - "RPOs are measured in seconds", and checkpoints are created "every few seconds"; one Zerto page says "every 5-15 seconds".
  - The software approach gives benefits "nearly identical" to hardware synchronous replication, "but with RTOs of minutes and RPOs of seconds".
  - The journal keeps 1 hour to 30 days of history.
  - No checkpoints are made during the initial sync.

  — [Zerto datasheet](https://zerto.com/wp-content/uploads/2019/04/zerto-it-resilience-platform-datasheet.pdf); [Zerto RPO/RTO page](https://zerto.com/?p=38654); [AWS Marketplace listing](https://aws.amazon.com/marketplace/pp/prodview-bb3oxfw6q7nig)
- **DRBD protocol A** completes a write once it is in the primary's TCP send buffer, and "can help with high latency replication networks". With a thin link, "the writing application will block as soon as the socket output buffer is full". — [LINBIT blog](https://linbit.com/blog/the-impact-of-network-latency-on-write-performance-when-using-drbd/); [DRBD 9 User Guide](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/) [prior notes]
- **DRBD Proxy** adds a RAM buffer and compression (lz4 1:2-1:4, zlib 1:3-1:5, lzma 1:10-1:40). In a demo on a 40 Mb/s WAN, LINBIT raised the default 32 MB buffer to 100 MB to remove the bottleneck. Proxy is proprietary. — [DRBD 9 User Guide §6.7.1](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/) [prior notes]; [LINBIT DR demo](https://linbit.com/blog/demo-extending-linstor-managed-drbd-volume-linbit-dr-node/)
- **Azure Site Recovery** sets a churn baseline of 2 MB/s per disk (168 GB/day) and 54 MB/s per VM. That is already above a 5 Mbps home uplink. — [prior notes: backlog_handling.md]
- **Litestream** ships SQLite WAL pages asynchronously. LiteFS Cloud uploaded one compacted file per second. — [Litestream: how it works](https://litestream.io/how-it-works/); [Fly: LiteFS Cloud](https://fly.io/blog/litefs-cloud/) [prior notes]
- **Database async modes publish their loss window:**
  - PostgreSQL `synchronous_commit=off`: worst case is three times `wal_writer_delay` (default 200 ms), so about 0.6 s, with no corruption. — [PostgreSQL async commit](https://www.postgresql.org/docs/current/wal-async-commit.html) [not re-fetched]
  - InnoDB `innodb_flush_log_at_trx_commit=2/0`: flushes about once per second. — [MySQL docs](https://dev.mysql.com/doc/refman/8.0/en/innodb-parameters.html#sysvar_innodb_flush_log_at_trx_commit) [not re-fetched]

### Inferences
- **Lag when the line keeps up:** about the batch interval (1-2 s) plus half an RTT plus queueing. So 1-2 s of loss, in line with Zerto (5-15 s checkpoints) and Litestream/LiteFS (1 s).
- **Sustained write limit (assumes the data compresses 1:2 to 1:4, as lz4 does on typical filesystem blocks):**

  | Uplink | Raw | After compression |
  |---|---|---|
  | 5 Mbps | 0.625 MB/s | about 1.25-2.5 MB/s |
  | 30 Mbps | 3.75 MB/s | about 7.5-15 MB/s |

  Already-compressed data (image layers re-extracted, media, encrypted files) gets close to 1:1.
- **Backlog from a 1 GB burst** (for example, extracting a container image):

  | Uplink | Raw | At 2:1 compression |
  |---|---|---|
  | 5 Mbps | 1,024 ÷ 0.625 = 1,638 s ≈ 27 min | ≈ 14 min |
  | 30 Mbps | 273 s ≈ 4.6 min | ≈ 2.3 min |

  If the laptop dies during that window, everything still queued is lost. That is the real async RPO under load.
- **Two numbers to show the user** (Zerto/DRS-style): the age of the oldest unshipped write (the RPO right now), and the backlog drain time. To keep a promised bound such as "never more than 30 s behind", slow the guest's writes when the backlog would exceed about 30 s × the measured upload speed. This is the deliberate version of DRBD's "block when buffer full".
- **Async beats the 60 s photos on every axis that matters.** It brings RPO from about 60 s down to 1-2 s with no added write latency. The extra cost is a continuous upload stream instead of a burst every minute.

### Gaps
- No published figures were found on typical disk churn of a general-purpose small Linux VPS, or on real compression ratios for its blocks. These need field measurement.
- AWS DRS bandwidth needs and Zerto's journal defaults were not retrieved.

## Q3. What can "no data loss" honestly mean? Industry definitions and hidden assumptions

### Takeaway
In the industry, "zero data loss" always means a narrow thing: the writes the system confirmed survive the loss of one machine, provided the copy was in sync at that moment. If the copy falls behind, either the primary must stop (Oracle "Maximum Protection") or the guarantee quietly lapses (Oracle "Maximum Availability", MySQL semi-sync timeout). For Meshly, an honest safe mode promises only this: every write the VPS flushed is at the hub before the flush returns, and if the hub can't be reached, the VPS pauses instead of running unprotected. It does not cover data the app never flushed, deleted or corrupted files, or the loss of the hub's own region. The March 2026 Gulf data-centre strikes showed that last risk is real.

### Cited Findings
- **Oracle Data Guard, Maximum Protection:** it "ensures that zero data loss occurs if a primary database fails. To ensure that data loss cannot occur, the primary database will shut down, rather than continue processing transactions, if it cannot write its redo stream to at least one synchronized standby database." Oracle recommends at least two standbys so one standby failure does not stop the primary. — [Oracle DG protection modes (21c)](https://docs.oracle.com/en/database/oracle/oracle-database/21/sbydb/oracle-data-guard-protection-modes.html); [Broker: managing protection modes (26)](https://docs.oracle.com/en/database/oracle/oracle-database/26/dgbkr/managing-data-protection-modes.html)
- **Oracle Data Guard, Maximum Availability:** "If the primary does not receive acknowledgement from at least one synchronized standby, then it operates as if it were in maximum performance mode to preserve primary database availability until it is again able to write its redo stream to a synchronized standby database." So zero loss holds for one failure; a second fault while out of sync can lose data. Both modes need SYNC transport and standby redo logs. — [same Oracle docs](https://docs.oracle.com/en/database/oracle/oracle-database/21/sbydb/oracle-data-guard-protection-modes.html)
- **DRBD protocols:**
  - Protocol C completes when both disks confirm; "loss of a single node is guaranteed not to lead to any data loss".
  - Protocol B completes when the packet reaches the peer's memory.
  - Protocol A completes on the local write.

  — [DRBD 9 User Guide](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/) [prior notes]
- **MySQL semi-sync falls back.** It waits for a replica ack (`AFTER_SYNC`, "lossless", the default wait point). After `rpl_semi_sync_source_timeout` (default 10,000 ms) it silently falls back to async, which is the "Maximum Availability" pattern. — [MySQL semisync](https://dev.mysql.com/doc/refman/8.0/en/replication-semisync.html) [not re-fetched]
- **Zerto on what sync covers:** "a Recovery Point Objective (RPO) of zero only applies to disk writes and only if the disaster requires recovery to the most recent point in time". Synchronous replication copies corruption and deletions instantly too. — [Zerto blog](https://zerto.com/?p=9755)
- **External synchrony.** Rethink the Sync (OSDI '06) returns control to the app before data is committed. It "buffers all output that causally depends on the uncommitted modification" until the commit completes. Remus (NSDI '08) applies the same idea to VM replication: it holds outbound network packets until the VM state is replicated, so nothing the outside world saw is ever lost. — [Rethink the Sync](https://db.usenix.org/events/osdi06/tech/nightingale/nightingale_html/index.html); [Remus](https://courses.cs.duke.edu/spring15/cps210/readings/remus-nsdi08.pdf)
- **Volatile caches and power loss.** Linux flush/FUA semantics make durability depend on the device honouring cache flushes. — [kernel writeback cache control](https://docs.kernel.org/block/writeback_cache_control.html) [not re-fetched]. In power-fault tests, 13 of 15 SSDs lost or corrupted data. — [Zheng et al., FAST '13](https://www.usenix.org/conference/fast13/technical-sessions/presentation/zheng) [not re-fetched]
- **Regional loss is real.**
  - On 1 March 2026, drones struck two of the three AZs in AWS me-central-1 (UAE): mec1-az2 and mec1-az3.
  - A strike nearby physically damaged me-south-1 (Bahrain).
  - AWS urged customers to move to other regions.
  - In updates on 15 Sep 2026, AWS said it can no longer recover customer data stored in me-south-1 or in mec1-az2. It said the Bahrain damage exceeded what its regional and multi-AZ services are designed to withstand.

  — [The Register](https://www.theregister.com/2026/03/02/amazon_outages_middle_east/); [DCD](https://www.datacenterdynamics.com/en/news/aws-uae-outage-after-objects-struck-the-data-center-cause-fire-amid-iran-attacks/); [Help Net Security, 17 Sep 2026](https://www.helpnetsecurity.com/2026/09/17/aws-middle-east-outage-permanent-data-loss-bahrain-uae/); [InfoQ](https://www.infoq.com/news/2026/09/aws-middle-east-data-loss/); [W.Media](https://w.media/aws-cant-recover-resources-and-data-stored-in-uae-region-hit-during-us-iran-conflict/)

### Inferences
- **Ladder of honest promises** (strongest first). Each level needs both conditions to hold at the moment of failure:

  | Level | Promise | Holds if |
  |---|---|---|
  | **Safe-strict** (Oracle Max Protection / DRBD C) | Every write the VPS flushed is on the hub's durable storage before fsync returns | If the hub can't be reached, the VPS freezes its writes. On home internet that means visible stalls on every outage. |
  | **Safe-fallback** (Oracle Max Availability / MySQL semi-sync) | Same, while connected | When it can't reach the hub it runs async and shows "unprotected for N s". Zero loss only if the laptop doesn't die during a hub or internet outage. |
  | **External synchrony** (Remus / xsyncfs) | Nothing anyone outside the VPS has seen is lost | Outbound packets wait until the hub has the writes behind them; fsync stays local-speed. After a laptop death the VPS rolls back to a state no client ever saw past. Each response is delayed by about RTT plus the batch time. |
  | **Fast** (DRBD A / Zerto) | At most N seconds of loss, N shown live | Guest writes are slowed if the backlog would pass N. |

- **What the hub acks matters.**
  - Ack from hub RAM (DRBD B, Oracle FASTSYNC/NOAFFIRM) is lost if the hub and laptop fail together.
  - Ack after the hub's EBS write survives a hub crash, but not the loss of an EBS volume or AZ.
  - Ack after a 2-of-3 cross-AZ quorum (Neon-style) survives an AZ loss.
  - Nothing short of a second region survives a regional loss like Bahrain.
- **What any promise must exclude, stated plainly:**
  - Data the app never flushed: Redis "everysec", SQLite WAL+NORMAL, eatmydata. A real disk loses these too.
  - Deletions, corruption and ransomware, which are copied at once. Point-in-time history covers these, not RPO.
  - Losing the hub's region.
- **Volatile caches and the laptop.** Safe mode does not depend on the laptop's own SSD telling the truth about flushes, because the acked copy is at the hub. Async mode does: a home server with no battery during load-shedding can lose both its volatile cache and the unshipped queue.

### Gaps
- No vendor was found that publishes a definition of "RPO zero" over links with 60-300 ms RTT. Metro-distance limits of sync products (vSAN stretched clusters, Pure ActiveCluster and similar) were not retrieved.
- Remus's checkpoint frequency and network latency overhead numbers were not extracted from the paper.

## Q4. Where should the receiving hub run? Region latency from Pakistan and provider options

### Takeaway
Use Mumbai (ap-south-1) as the main hub region:
- It is close enough (about 75-92 ms measured) for async seconds-level replication and for an optional safe mode.
- It is the nearest region that has S3 Express One Zone.
- It is outside the war zone that destroyed customer data in the UAE and Bahrain regions in 2026.

The UAE is about 25 ms closer but now carries proven physical risk. Sydney (about 310 ms) should only receive copies of the hub's data, not take writes. A Pakistani data centre could be a very-low-RTT first stop, but its tier claims are unverified, so treat it as a relay, not the only durable copy.

### Cited Findings
- **Measured RTT from a Lahore laptop on PLAY BROADBAND** (TCP connect) [local measurement, 2026-11-09, prior notes: wan_tradeoffs_and_hosts.md]:

  | Region | RTT |
  |---|---|
  | me-central-1 (UAE) | about 49-72 ms |
  | ap-south-1 (Mumbai) | about 75-92 ms |
  | ap-southeast-2 (Sydney) | about 310 ms |

- **Routing varies by ISP.** A gaming-latency vendor (an estimate, not a measurement) says Karachi-Mumbai fibre should give 40-70 ms RTT, but PTCL-routed users see 100-150 ms to Mumbai. No measured Pakistan-to-Bahrain or Pakistan-to-Hyderabad pings were found. — [NoPing: Valorant in Pakistan](https://noping.com/blog/valorant-in-pakistan-youre-close-to-mumbai-fix-the-routing); [NoPing: 900 km from Mumbai](https://noping.com/blog/rocket-league-pakistan-you-are-900km-from-mumbai-why-is-your-ping-150ms)
- **S3 Express One Zone regions.** It is available in ap-south-1 (AZ IDs aps1-az1 and aps1-az3) and ap-southeast-2 (apse2-az1), among others. It is **not** listed for me-central-1, me-south-1 or ap-south-2 (Hyderabad). — [AWS: S3 Express One Zone AZs and Regions](https://docs.aws.amazon.com/AmazonS3/latest/userguide/s3-express-Endpoints.html)
- **Gulf regions:** drone strikes in March 2026 damaged mec1-az2/az3 and Bahrain. In September AWS said data in me-south-1 and mec1-az2 cannot be recovered. On 30 Apr 2026 AWS said recovery would take months and suspended billing for the region. — [Help Net Security](https://www.helpnetsecurity.com/2026/09/17/aws-middle-east-outage-permanent-data-loss-bahrain-uae/); [Tom's Hardware](https://www.tomshardware.com/desktops/servers/amazons-middle-east-data-centers-damaged-by-iran-drone-and-missile-attacks-will-be-down-for-several-months-during-repairs-u-s-and-iran-currently-observing-an-uneasy-truce-but-renewed-strikes-possible-if-talks-break-down); [developingtelecoms](https://developingtelecoms.com/telecom-technology/data-centres-networks/20192-aws-says-restoring-uae-and-bahrain-cloud-regions-will-take-several-months.html)
- **Pakistani providers** (vendor claims; I found no independent Uptime Institute certification for any):

  | Provider | Claim |
  |---|---|
  | Multinet | Tier 3 data centres in Karachi, Lahore and Islamabad |
  | TMC | Its own Tier 3 data centre at Arfa Software Technology Park, Lahore |
  | Wateen | Colocation in Lahore, Islamabad and Karachi; tier certification still "being planned" |
  | Zenlayer | Tier-3+ facility in Islamabad, 99.99% SLA for bare metal |
  | Virtury | Islamabad, connected to PkIX |
  | LightNode | Karachi VDS from about $21.20/month |

  — [Multinet cloud](https://cloud.multinet.com.pk/); [datacenters.com: Multinet](https://www.datacenters.com/providers/multinet); [TMC](https://www.services.tmcltd.com/cloud-hosting-pakistan); [Wateen Cloud](https://wateen.com/wateen-cloud); [Zenlayer Islamabad](https://cloud.zenlayer.com/datacenters/islamabad); [Virtury (Data Center Map)](https://datacentermap.com/pakistan/islamabad/virtury-cloud.html); [LightNode](https://go.lightnode.com/pakistan-vds)
- **Object storage prices:** Cloudflare R2 Standard $0.015/GB-month with free egress; S3 Standard $0.023/GB-month with $0.09/GB egress; Backblaze B2 about $6-6.95/TB-month. — [prior notes: wan_tradeoffs_and_hosts.md]

### Inferences
- **Each hub region against a safe-mode flush and Meshly's needs:**

  | Region | Safe-mode flush | Verdict |
  |---|---|---|
  | UAE | ≈ 60 ms | Fastest, but proven war risk |
  | Mumbai | ≈ 85 ms | Has S3 Express and AWS-grade durability. Best overall |
  | Hyderabad | not measured | No S3 Express; latency likely no better than Mumbai |
  | Sydney | ≈ 310 ms | Fine for second-region copies and the control plane; wrong for the write path |

- **Two-tier option:** a small receiver in a Pakistani data centre (likely 10-30 ms domestically; not measured) acks fast, then forwards async to Mumbai. This gives a low-latency "safe" ack at the risk of a less proven facility. Use it only if domestic RTT turns out much lower than Mumbai's.
- **Measure, don't assume.** Since PTCL and other ISPs route differently, each volunteer host should test its RTT to each candidate hub during onboarding. Offer safe mode only to hosts below a threshold, for example under 100 ms.
- **Other providers:** R2 suits a cold, cheap-egress tier, not the write path. Hetzner has no region near Pakistan. DigitalOcean (Bangalore) and Oracle (Dubai, Mumbai, Hyderabad) are possible, but none was measured from Pakistan.

### Gaps
- No measured RTTs from Pakistan to me-south-1, ap-south-2, DigitalOcean BLR1, Oracle regions, or Pakistani data centres. Measure these from several ISPs (PTCL, Nayatel, StormFiber and others).
- The live status of me-central-1 after mid-September 2026 was not confirmed. Check the AWS Health Dashboard.
- Cloudflare R2 location hints near South Asia were not verified.

## Q5. How durable is the hub, and what does it cost at 1,000 VPSs?

### Takeaway
Don't write one S3 object per VPS per second: that costs about $13,000/month in PUT requests alone. Instead, let the hub combine every VPS's writes:
- Receive into a write log on local EBS.
- Ack from there, or after a 2-of-3 cross-AZ quorum for strict safe mode.
- Upload one combined object every 1-2 s to S3, which costs about $7-13/month in requests.
- Keep the existing per-VPS snapshots less often.

The hub then costs tens to low hundreds of dollars a month. Durability comes from EBS plus a cross-AZ quorum or S3 copy, with copies sent to a second region.

### Cited Findings
- **EBS durability:**

  | Volume type | Durability | Annual failure rate |
  |---|---|---|
  | io2 / io2 Block Express | 99.999% | ≤ 0.001% (about 1 in 100,000 volumes a year) |
  | gp2 / gp3 / io1 | 99.8-99.9% | 0.1-0.2% |

  — [AWS EBS features](https://aws.amazon.com/ebs/features/); [EBS Provisioned IOPS docs](https://docs.aws.amazon.com/ebs/latest/userguide/provisioned-iops.html); [AWS prescriptive guidance](https://docs.aws.amazon.com/prescriptive-guidance/latest/sql-server-ec2-ha-dr/ebs-storage-types.html); [AWS Storage Blog](https://aws.amazon.com/blogs/storage/how-to-choose-the-best-amazon-ebs-volume-type-for-your-self-managed-database-deployment)
- **EBS gp3 latency:** "single-digit millisecond". — [AWS EBS volume types](https://aws.amazon.com/ebs/volume-types/) [prior notes]
- **S3 Express One Zone pricing,** after the 10 Apr 2025 cut (us-east-1):
  - Storage: $0.16 → $0.11/GB-month (-31%).
  - PUT: $0.0025 → $0.00113 per 1,000 (-55%), with no 512 KB cap.
  - GET: down 85%.
  - Per-GB upload and retrieval charges: down 60%, and now applied to all bytes.
  - It is stored in one AZ, designed for 99.95% availability.

  — [AWS News Blog](https://aws.amazon.com/blogs/aws/up-to-85-price-reductions-for-amazon-s3-express-one-zone); [What's New, Apr 2025](https://aws.amazon.com/about-aws/whats-new/2025/04/amazon-s3-express-one-zone-reduces-storage-request-prices); [AWS: S3 Express regions](https://docs.aws.amazon.com/AmazonS3/latest/userguide/s3-express-Endpoints.html)
- **S3 Standard PUT price** in me-central-1 is $0.0055 per 1,000. — [AWS price list](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonS3/current/me-central-1/index.json) [prior notes]. us-east-1 is $0.005 per 1,000. — [S3 pricing](https://aws.amazon.com/s3/pricing/) [not re-fetched]
- **Neon** commits on a safekeeper quorum (Paxos) and replaces a failed safekeeper "as long as quorum remains". — [Neon architecture](https://neon.com/docs/introduction/architecture-overview) [prior notes]
- **Multi-AZ did not save Bahrain:** AWS said the damage exceeded what multi-AZ services are designed to withstand. — [Help Net Security](https://www.helpnetsecurity.com/2026/09/17/aws-middle-east-outage-permanent-data-loss-bahrain-uae/)

### Inferences
- **Request-cost arithmetic** (30-day month = 2,592,000 s; 1,000 VPSs):

  | Design | PUTs per month | Cost per month |
  |---|---|---|
  | One object per VPS every 1 s, S3 Standard | 2.592 billion | ≈ $12,960 at $0.005/1k (≈ $14,256 at the UAE's $0.0055) |
  | Same, every 2 s | 1.296 billion | ≈ $6,480 |
  | One object per VPS every 1 s, S3 Express | 2.592 billion | ≈ $2,929 (+ per-GB upload fee) |
  | Same, every 2 s, S3 Express | 1.296 billion | ≈ $1,464 (+ per-GB upload fee) |
  | One combined object (all VPSs) every 1 s | 2.592 million | ≈ $13 |
  | Same, every 2 s | 1.296 million | ≈ $6.50 |
  | Same, 3 shards each every 1 s | 7.8 million | ≈ $39 |
  | **For comparison, today:** per VPS every 60 s, 1 PUT per copy | 43.2 million | ≈ $216 (Sydney $0.0055 → ≈ $238) |
  | Today, about 3 PUTs per copy (pack + manifest + HEAD) | ≈ 130 million | ≈ $650-710 |

  So the combined design is also much cheaper than today's per-VPS photos.
- **Hub local disk** (assumes a 1 GB write-log buffer per VPS): 1 TB of gp3 at about $0.08/GB-month (the us-east-1 list price, not re-fetched; ap-south-1 is somewhat higher) ≈ $80-100/month.
  - Instance: a 2-4 vCPU Graviton (assumed about $50-150/month each).
  - Three-AZ quorum: three small instances plus three volumes, about $300-600/month (assumption, not priced this session).
  - Ingress to AWS is free.
- **Bandwidth** (assumes an average of 20 KB/s per VPS):
  - 1,000 × 20 KB/s = 20 MB/s ≈ 160 Mbps ≈ 52 TB/month into the hub.
  - It mostly folds into snapshots, so stored bytes ≪ ingress.
  - The theoretical peak if every uplink saturates is 5-30 Gbps, so the hub must apply backpressure.
- **Durability of the acked tail** (assumes the hub ships each write onward within 60 s):
  - The risk to recent writes is the chance a single gp3 volume fails inside that 60 s window.
  - Window as a share of a year: 60 ÷ 31.5 million s ≈ 1.9 × 10⁻⁶.
  - Chance per window: 0.002 × 1.9 × 10⁻⁶ ≈ 3.8 × 10⁻⁹.
  - That is negligible next to AZ or region loss. So add a cross-AZ quorum or ship to S3 quickly, rather than paying for io2.
- **Latency of a cross-AZ quorum:** a 2-of-3 quorum inside one region adds about 1-2 ms (Neon runs at sub-ms to low-ms) on top of an 85 ms WAN RTT. That is cheap protection against losing an AZ, and only matters for strict safe mode.
- **Second region:** copy the combined objects and snapshots asynchronously to a second region (Sydney already exists, or Singapore). Even a total loss of Mumbai then costs only seconds to minutes of data, not everything.

### Gaps
- ap-south-1 prices for EBS gp3/io2, EC2 and S3 Standard, and the exact S3 Express per-GB upload fee, were not fetched. Price these before committing.
- No published latency figure for S3 Standard PUT (versus Express) was retrieved this session.
- Neon's current safekeeper count and AZ placement are not stated in its docs.

## Q6. What modes should users get, and what do similar products expose?

### Takeaway
Every serious product exposes this as a named setting with a stated loss window:
- PostgreSQL: `synchronous_commit` levels.
- MySQL: semi-sync with a timeout.
- Oracle: three protection modes.
- DRBD: protocols A, B and C.
- Zerto: a target RPO.

Meshly should offer **Fast** (the default: seconds behind, live lag shown, capped by throttling) and **Safe** (fsync waits for the hub). For Safe, say clearly what happens when the line drops (pause vs fall back) and warn that package installs and tight database loops become 10-80 times slower. Consider external synchrony later as a "safe for clients" middle option.

### Cited Findings
- **Oracle:** Maximum Protection (stop rather than lose), Maximum Availability (sync, falls back), Maximum Performance (async). — [Oracle DG protection modes](https://docs.oracle.com/en/database/oracle/oracle-database/21/sbydb/oracle-data-guard-protection-modes.html)
- **DRBD:** protocols A, B and C. "By far, the most commonly used replication protocol in DRBD setups is protocol C", but within LANs. — [DRBD 9 User Guide](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/) [prior notes]
- **PostgreSQL:** `synchronous_commit` = off / local / remote_write / on / remote_apply, settable per transaction. — [PostgreSQL WAL config](https://www.postgresql.org/docs/current/runtime-config-wal.html) [not re-fetched]
- **MySQL:** semi-sync with `AFTER_SYNC` and a 10 s timeout that falls back to async. — [MySQL semisync](https://dev.mysql.com/doc/refman/8.0/en/replication-semisync.html) [not re-fetched]
- **Zerto:** a target RPO per protection group, with alerts relative to it. — [Zerto VPG0010](https://help.saas.zerto.com/ErrorsGuide/Alerts_ALL.2.056.html) [prior notes]
- **Package installs:** apt-eatmydata / `force-unsafe-io` exist exactly because flush-per-file installs are slow even on local disks. — [apt-eatmydata](https://tracker.debian.org/media/packages/a/apt-eatmydata/control-1)

### Inferences
- **Proposed user-facing copy:**
  - **Fast (default):** "If this computer dies, you lose about the last few seconds of writes. We show how far behind we are right now."
  - **Safe:** "Every save your programs confirm is already stored in our Mumbai hub. Saves take about 0.1 s each instead of about 0.001 s. Installing software can take many times longer. If the host's internet drops, your VPS pauses until it's back." (That last sentence is the strict variant.) If we choose fallback instead, say: "If the internet drops, we keep running and warn you that you are unprotected."
- **Per-host gate:** offer Safe only where the measured RTT to the hub is under about 100 ms. Sydney (310 ms) should never be a Safe target.
- **Package installs in Safe mode:** offer a "pause safe mode for 10 minutes" switch, or recommend eatmydata, rather than letting apt take over an hour.
- **Same promise as a real disk:** both modes cover only flushed writes. State this in the docs, as a real disk makes the same promise.
- **Possible later option, "Safe for clients" (external synchrony):** hold the VPS's outbound packets until the hub acks. Disk speed stays local and every response gets about 85 ms slower. Its loss window, "nothing anyone saw", is easy to explain. It needs packet buffering in the agent, so it is a phase-3 option.

### Gaps
- Consumer-facing products that offer a sync/async choice for VM disks over home internet were not found. This appears to be new ground, so the wording above is a proposal, not an industry copy.
- No user research on whether customers would pay the latency cost of Safe mode.
