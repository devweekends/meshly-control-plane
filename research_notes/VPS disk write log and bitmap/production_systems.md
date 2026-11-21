# Production continuous block replication: write log (journal) + dirty-block bitmap

Status: COMPLETE. Research date: 2026-11-17. Sources marked "(search summary)" were seen only as search-engine summaries, not fetched in full; treat them as lower confidence.

Context: Meshly phase 2 plans a continuous write log shipped in batches cut at flushes, falling back to a dirty-block set when the log hits a ceiling, then catching up; fallback idea = drop unsent log and ship a fresh reflink snapshot diff applied atomically by the hub.

## 1. DRBD 8.4 / 9 (LINBIT): protocols, activity log, bitmap, pull-ahead, resync window, fencing

### Takeaway
DRBD is the closest analogue to Meshly's plan: it streams every write in order over TCP while connected (protocol A = async), keeps a per-peer out-of-sync bitmap, and with `on-congestion pull-ahead` stops replicating and only marks the bitmap ("Ahead/Behind"), then resyncs. The resync is not ordered, so the target is Inconsistent until it finishes; DRBD's answer is an optional `before-resync-target` handler that snapshots the target first. LINBIT people say pull-ahead is fragile and mainly meant for use with DRBD Proxy.

### Cited Findings
- Protocol A: "Writes to the DRBD device complete as soon as they have reached the local disk and the TCP/IP send buffer." Protocol B: complete after the local disk write and all peers acknowledge receipt (in memory). Protocol C: "Writes to the DRBD device complete as soon as they have reached the local and all remote disks." — [drbd.conf 9.0 man page (drbd-utils)](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- Activity log: `al-extents` default 1237, min 7, max 65536; each extent is a 4 MB segment; effective max with the default 32 kB metadata ring buffer is 6433. Trade-off: "The activity log saves meta-data writes, but the whole log must be resynced upon recovery of a failed node." Larger log = fewer metadata writes but longer resync after a primary crash. — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- Bitmap: per-device, per-peer bitmaps track out-of-sync blocks; on connect the nodes exchange bitmaps and resync the union; `use-rle` (default on since 8.4.0) run-length-encodes the bitmap on the wire to save time and bandwidth. — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- `on-congestion`: `block` is the default ("By default, DRBD blocks when the TCP send queue is full"). `pull-ahead` (since 8.3.10): DRBD enters Ahead/Behind mode, stops replicating new writes and records them in the bitmap instead; the peer becomes inconsistent during the following resync; normal replication resumes when buffer space frees up. — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- `congestion-fill` default 0 (feature disabled), max 10 GiB: how much data may be in flight before declaring congestion. `congestion-extents` default = al-extents (1237); only effective when set below al-extents (i.e., congestion is also declared when too many 4 MB extents are hot). — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- LINBIT guidance: congestion-fill about 90% of the TCP send buffer in non-Proxy setups; Proxy example uses `congestion-fill 200M; # ~80% memlimit`. — [LINBIT KB: Configuring congestion settings in DRBD Proxy](https://kb.linbit.com/configuring-congestion-settings-in-drbd-proxy) (search summary)
- Real-world misconfiguration: `congestion-fill 2G` with `sndbuf-size 512k` never triggered pull-ahead because the fill level could never be reached. — [drbd-user, Feb 2016](https://lists.linbit.com/pipermail/drbd-user/2016-February/022140.html) (search summary)
- LINBIT maintainer Lars Ellenberg: pull-ahead "is really only useful when using the DRBD proxy" (an emergency brake, not a normal mode). — [drbd-user, Mar 2011 "Ahead/behind and drbd-proxy"](https://lists.linbit.com/pipermail/drbd-user/2011-March/015822.html) (search summary)
- Flapping warning from the list: constantly cycling Connected -> Ahead/Behind -> SyncSource/SyncTarget "is a bad idea". Users also reported resources stuck in Ahead and never resyncing. — [drbd-user, Aug 2013 "Stay in ahead state"](https://lists.linbit.com/pipermail/drbd-user/2013-August/020135.html) (search summary)
- Bug report: on DRBD 9.1.7 a resync stalled at 98.12% with pull-ahead set; switching back to `block` let it continue. — [LINBIT/drbd GitHub issue #46](https://www.github.com/LINBIT/drbd/issues/46) (search summary)
- Handlers: `before-resync-target` runs on the resync target before resync starts, typically to snapshot the backing device so a consistent state can be restored if the source fails mid-resync; `after-resync-target` runs when the target goes Inconsistent -> Consistent, typically to drop the snapshot. `fence-peer` "should not use the same communication path that DRBD uses"; `split-brain` handler alerts an admin when automatic recovery is impossible. — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- Split-brain recovery policies: after-sb-0pri (disconnect, discard-younger-primary, discard-older-primary, discard-zero-changes, discard-least-changes, discard-node-X), after-sb-1pri (disconnect, consensus, violently-as0p, discard-secondary, call-pri-lost-after-sb), after-sb-2pri (disconnect, violently-as0p, call-pri-lost-after-sb). Fencing: `dont-care` (default), `resource-only`, `resource-and-stonith` (freeze I/O, call fence-peer). — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- DRBD 9 quorum: `quorum` off/majority/all/N (default off, kernel 9.0.7+); `on-no-quorum` suspend-io (default) or io-error (9.0.8+); `quorum-minimum-redundancy` (9.0.10+). — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- Resync throttling (dynamic controller): c-plan-ahead 20 (=2 s), c-fill-target 100 sectors, c-delay-target 10 (=1 s), c-max-rate 102400 KiB/s, c-min-rate 250 KiB/s; resync backs off to leave room for application I/O. — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- `csums-alg`: target sends a hash of its block, source sends data only if hashes differ (saves bandwidth, costs CPU/reads); `csums-after-crash-only` (8.4.5+). `verify-alg` enables online verify; scheduled (e.g., monthly) verify is recommended. — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)

### Inferences
- DRBD validates the overall shape of Meshly's plan (log while healthy, bitmap when behind, resync from bitmap), but also shows the main danger: a bitmap resync copies blocks in arbitrary order, so the replica is NOT crash-consistent mid-resync. DRBD needs an optional snapshot handler for this; Meshly's "apply the whole snapshot diff atomically on the hub" is the built-in equivalent and is a good choice.
- Default activity log: 1237 x 4 MiB is about 4.8 GiB of "maybe dirty" area that must be resynced after a primary crash. Meshly's reflink clone gives an exact dirty set instead, so no such over-resync.
- The congestion threshold must sit below a limit that is actually reachable, or the fallback never fires (2G vs 512k case). Meshly's log ceiling should be measured in the same unit as the real constraint (bytes on local disk / age of oldest unsent write) and have hysteresis to avoid flapping.
- Lars's comment suggests that, without a large buffer (Proxy), switching modes too often is harmful. Meshly's home links (5-30 Mbps) will often be slower than VM write bursts, so the switch will happen often; the design must make switching cheap and boring.

### Gaps
- Bitmap granularity (commonly cited as 4 KiB per bit) not verified in this session.
- The fetched 9.0 man page did not list `disconnect` as an on-congestion value (8.4 docs are believed to list it); not verified.
- DRBD Proxy internals (RAM buffer size, compression algorithms) not fetched.

## 2. Linux md RAID1 write-intent bitmap and write-behind

### Takeaway
md's write-intent bitmap is a coarse "maybe dirty" map: a bit is set before a write and cleared lazily after every mirror has finished it. It exists only to shorten resync after a crash or when a disk comes back, and it costs write speed. Write-behind turns a "write-mostly" member (slow or remote) into an async mirror. The write is acknowledged when the fast members finish, but the bitmap bit stays set until the slow member finishes too, so a crash only resyncs those regions.

### Cited Findings
- Write-behind is only enabled for a device flagged WriteMostly, on an array that has a bitmap whose superblock allows write-behind; a write is "acknowledged to the caller when all non-WriteMostly devices have completed, but not cleared from the bitmap until all devices complete." — [Kernel patch "md: add write-behind support for md/raid1"](https://android-review.linaro.org/plugins/gitiles/kernel/hikey-linaro/+/4b6d287f627b5fb6a49f78f9e81649ff98c62bb7) (search summary)
- `--write-behind` is only attempted on drives marked `--write-mostly`. — [md(4) man page](https://manpages.ubuntu.com/manpages/trusty/man4/md.4.html) (search summary)
- Neil Brown (md maintainer, 2011): an internal bitmap requires a synchronous write to both devices, which undercuts write-behind; the write-behind use case was designed around an external bitmap. A user in the thread saw no measurable gain with an internal bitmap. — [linux-raid thread "write-behind has no measurable effect?" (Feb 2011)](https://lore.kernel.org/all/20110215104109.06b12b33@notabene.brown/t/) (search summary)
- The bitmap reduces resync time after an unclean shutdown or a reconnected disk; it does not improve performance and can slow writes. — [Linux RAID wiki: Write-intent bitmap](https://raid.wiki.kernel.org/index.php/Bitmap) (search summary)

### Inferences
- The core invariant everyone uses: mark dirty durably BEFORE the write can be lost, clear only AFTER the replica confirms. Meshly's reflink base clone kept until the hub acknowledges a generation already satisfies this.
- Keeping the dirty-tracking metadata on the same slow path as data (internal bitmap) kills the benefit; tracking metadata must be cheap and local.
- Write-behind has a bounded number of outstanding writes; that bound is md's version of a "log ceiling".

### Gaps
- Default write-behind limit (believed 256 outstanding writes) and default bitmap chunk size were not verified in this session.

## 3. Ceph RBD mirroring (journal-based vs snapshot-based)

### Takeaway
Ceph shipped journal-based mirroring first (Jewel) and added snapshot-based mirroring in Octopus. Journaling writes every block twice, and the docs warn write latency "nearly doubles". Snapshot mode uses fast-diff to find changed blocks between periodic mirror snapshots; a delta must be fully synced before it can be used, and a partly applied delta is rolled back at failover, so the replica always lands on a complete snapshot.

### Cited Findings
- Journal mode: "Every write to the RBD image is first recorded to the associated journal before modifying the actual image." The remote cluster reads the journal and replays updates, giving "point-in-time, crash-consistent replication between clusters." — [Ceph docs: RBD Mirroring](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Cost: "expect write latencies to nearly double while using the RBD journaling image feature" (each write = two writes to the cluster). — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/); same statement in [Red Hat Ceph Storage 7 Block Device Guide](https://docs.redhat.com/it/documentation/red_hat_ceph_storage/7/html/block_device_guide/mirroring-ceph-block-devices)
- Versions: journal-based needs Jewel or later; snapshot-based needs Octopus or later. — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Snapshot mode: "With the help of the RBD fast-diff image feature, updated data blocks can be quickly determined without the need to scan the full RBD image." — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Snapshot mode is "not as fine-grained as journaling"; "the complete delta between two snapshots will need to be synced prior to use during a failover scenario"; "Any partially applied set of deltas will be rolled back at the moment of failover." — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Schedules: `rbd mirror snapshot schedule add [--pool] [--image] {interval} [{start-time}]`, interval suffixes w/d/h/m; snapshot creation is staggered across the interval to avoid spikes. Up to 5 mirror snapshots per image by default (`rbd_mirroring_max_mirroring_snapshots`). — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Resync: `rbd` only flags the image; the rbd-mirror daemon resyncs asynchronously; in snapshot mode "resync replicates the image contents only up to the most recent mirror-snapshot". If rbd-mirror detects split brain "it will not attempt to mirror the affected image until corrected". Forced promotion "will result in a split-brain scenario" and needs a forced resync later. — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Tuning hint: `rbd_journal_max_payload_bytes=8388608` (8 MiB) for single-volume migration, which "may allow rbd-mirror to present a substantial write workload to the destination cluster." — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Secondary (2026 blog, Rook): journal mode has a double-write penalty; snapshot mode has low write-path overhead because writes are not journaled. — [OneUptime blog, Mar 2026](https://oneuptime.com/blog/post/2026-03-31-rook-choose-journal-vs-snapshot-rbd-mirroring/markdown)

### Inferences
- Ceph moved from "log every write" to "periodic snapshot diffs" largely because the journal doubles the write path; that is exactly Meshly's current phase 1 design. A continuous log only pays off if its cost is kept off the VM's write path (append to a local file asynchronously, not synchronous double write).
- Ceph's "roll back partial deltas at failover" is the same guarantee Meshly wants from atomic hub apply: the replica is always either the old complete snapshot or the new complete snapshot.

### Gaps
- No published benchmark numbers for journal overhead beyond "nearly double" were found.
- Exact Octopus release date (believed March 2020) and minimum schedule interval were not verified here; Ceph docs give no official "recommended mode".

## 4. AWS Elastic Disaster Recovery (CloudEndure lineage)

### Takeaway
DRS uses an agent with a block-level driver that streams writes continuously ("CDP mode"). When the change rate exceeds bandwidth it falls out of CDP into Backlog and reports Lag and ETA. A hard reboot, crash, or driver unhook forces a "rescan": the agent rereads every replicated disk and sends only differences. Replication is crash-consistent, and recovery points are EBS snapshots on a fixed schedule.

### Cited Findings
- "During replication you may see a server fall out of Continuous Data Protection (CDP) mode ... typically related to the network throughput or interruption." Lag = time since last in CDP; Backlog = data written to disk still to be replicated to reach CDP; ETA = estimated time to return to CDP. — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)
- Backlog cause: "the volume of change is greater than the bandwidth available." — [AWS DRS Agent-related FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Agent-Related-FAQ.html) (search summary)
- Rescan: "the agent on the source server rereads the data on all replicated disks and transmits any differences from the previously replicated data ... similar to the initial sync but is faster because only changes are replicated." Causes: hard reboot or crash; disks added/removed/resized; OS not supported by the no-rescan feature; app writes while the driver is unhooked; installer replacing the driver; service-requested rescan "when it does not give the agent a point to resume replication from". — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)
- During a rescan point-in-time recovery is unavailable; a disaster during a rescan only allows restoring to points from before the rescan started. — [AWS DRS Recovery instance details view](https://docs.aws.amazon.com/drs/latest/userguide/recovery-instances-details.html) (search summary)
- A "no rescan after reboot" feature exists to stop clean reboots from forcing a rescan. — [AWS Storage Blog (SAP HANA restarts)](https://aws.amazon.com/blogs/storage/accelerating-recovery-during-restarts-for-sap-hana-using-aws-elastic-disaster-recovery) (search summary)
- Replication states: STOPPED, INITIATING, INITIAL_SYNC, BACKLOG, CREATING_SNAPSHOT, CONTINUOUS, PAUSED, RESCAN, STALLED, DISCONNECTED. — [AWS DRS API: DataReplicationInfo](https://docs.aws.amazon.com/drs/latest/APIReference/API_DataReplicationInfo.html)
- "Yes, AWS Elastic Disaster Recovery's replication is crash consistent." Data encrypted in transit; LZ4 compression giving "60-70% compression depending on the type of data". — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)
- Point-in-time schedule: every 10 minutes for the last hour, hourly for 24 hours, daily for 7 days (retention 1-365 days). — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)
- Staging: default replication server t3.small, about 15 volumes per server, 1:1 EBS volumes; replication servers recycled every 14 days, causing temporary lag while the agent reconnects. Replication uses TCP 1500. — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)

### Inferences
- DRS's change tracking appears to be volatile (driver memory): anything that breaks the driver's continuity (crash, hard reboot, driver swap) costs a full reread of every disk. Meshly's reflink clone is a durable change record and avoids full-disk rereads after a host crash, which matters on volunteer laptops that sleep and crash often.
- DRS keeps "the live replica" and "consistent recovery points" separate: the staging volume is the moving target; EBS snapshots are the safe points. Meshly's hub should likewise never let a half-applied catch-up be the only copy.

### Gaps
- Official "RPO of seconds" claim not fetched in this session; agent memory buffer size and how the agent behaves when its buffer overflows (does it switch to a bitmap?) are not documented in the pages read.

## 5. Zerto (journal-based CDP, bitmap sync)

### Takeaway
Zerto replicates every write from the hypervisor to a journal at the recovery site with frequent checkpoints. If the link is down or the VRA buffer fills, it switches to "Bitmap Syncing": an in-memory bitmap of changed areas, sent when capacity returns. A host reboot loses that bitmap, which forces a checksum "Delta Sync"; during a Delta Sync no checkpoints are written and recovery is impossible.

### Cited Findings
- Bitmap Syncing is listed as a substatus of "Meeting SLA": "A change tracking mechanism of the protected machines during a disconnected state or when a VRA buffer is full." — [Zerto 10.0 U3 docs: VPG Statuses](https://help.zerto.com/bundle/Admin.ZSSP.HTML.10.0_U3/page/VPG_Statuses.htm) (search summary)
- "Zerto maintains a smart bitmap in memory that tracks changed storage areas"; being in memory, no LUN/volume per VPG is needed on the protected side. — [Zerto 6.0 docs: VPG Statuses and Synchronization Triggers](https://s3.amazonaws.com/zertodownload_docs/6.0_Latest/Zerto%20Virtual%20Replication%20Zerto%20Virtual%20Manager%20(ZVM)%20-%20vSphere%20Online%20Help/AdministratorforZertoVirtualManager/ManageVPG_VC.09.23.html) (search summary)
- Delta Sync uses checksums to limit network use; "No new checkpoints are added to the journal during synchronization, and recovery is not possible during a Delta Sync." — [Zerto 6.0 docs](https://s3.amazonaws.com/zertodownload_docs/6.0_Latest/Zerto%20Virtual%20Replication%20Zerto%20Virtual%20Manager%20(ZVM)%20-%20vSphere%20Online%20Help/AdministratorforZertoVirtualManager/ManageVPG_VC.09.23.html) (search summary)
- If disaster strikes during a bitmap sync, the VPG shows "Recovery Possible" and you can recover to the last checkpoint written to the journal. — [Zerto community (myZerto)](https://zerto.com/myzerto/?p=22624) (search summary)

### Inferences
- Zerto's pattern = "journal while healthy, bitmap when behind, last good checkpoint stays recoverable". Its weak spot is the same as DRS: the bitmap is in RAM, so a host reboot turns a cheap bitmap sync into an expensive checksum delta sync with no recovery possible.

### Gaps
- Zerto's headline RPO (marketed as "seconds"), checkpoint interval and default journal history could not be verified: the HPE deep-dive page returned HTTP 403 and the follow-up search failed. Treat any such numbers as unverified.
- Status names and their grouping differ between Zerto versions (docs for 4.5, 6.0, 8.0 and 10.0 were seen); check the version in use.
- Not confirmed: what ends bitmap sync, and whether the journal only gets a new checkpoint after the whole bitmap has drained.

## 6. Azure Site Recovery

### Takeaway
ASR publishes hard churn limits per disk and per VM; whichever is hit first applies. Above them, recovery points stop being created and the VM goes unhealthy. Recovery points are crash-consistent every 5 minutes. A VM with no recovery point for 60 minutes raises error 153007, and the usual cause is "Data change rate beyond supported limits".

### Cited Findings
- Per-disk and per-VM churn limits both apply; a VM is bound by whichever it reaches first. Standard limits: about 20 MB/s per disk and 54 MB/s per VM. "High Churn" option: 50 MB/s per disk and 100 MB/s per VM. A preview tier allows up to 250 MB/s per disk and 500 MB/s per VM (Premium SSD v1/v2 or Ultra source disks). Per-disk limit depends on replica premium disk size; limits come from Microsoft's own tests and "can't cover all possible application I/O combinations". — [Microsoft Learn: ASR High Churn support](https://learn.microsoft.com/en-us/azure/site-recovery/concepts-azure-to-azure-high-churn-support); [Azure update: GA Higher Churn Support](https://azure.microsoft.com/updates/generally-available-azure-site-recovery-higher-churn-support/) (search summary; tier boundaries should be re-checked)
- ASR creates a crash-consistent recovery point every 5 minutes; if no recovery points are created for 60 minutes it raises error 153007; check VM events for "Data change rate beyond supported limits". — [Microsoft Learn: Troubleshoot Azure-to-Azure replication](https://learn.microsoft.com/en-us/azure/site-recovery/azure-to-azure-troubleshoot-replication) (search summary)
- Third-party claim: after a live disk resize ASR resyncs the replica and deletes existing recovery points. — [Lucidity blog](https://lucidity.cloud/feeds/blog/azure-site-recovery-premium-ssd-v2-support) (not confirmed in Microsoft pages)

### Inferences
- ASR's choice is to publish a churn budget and alert when it is exceeded, rather than promise a fixed RPO. For Meshly, churn budget = the volunteer's upload speed (5-30 Mbps = roughly 0.6-3.75 MB/s), about 10-100x lower than ASR's per-disk limits. A continuous log will often be over budget during bursts, so the fallback path is the normal path, not an edge case.

### Gaps
- How ASR resynchronization works internally (checksum compare vs full copy) was not confirmed in this pass.

## 7. VMware CBT, vSphere Replication, QEMU persistent dirty bitmaps

### Takeaway
Dirty-block tracking is easy to get silently wrong. VMware CBT shipped several bugs where QueryChangedDiskAreas missed changed blocks (ESXi 6.0, and around disk extension up to ESXi 8.0 U2), which silently corrupted incremental backups; the fix is always "reset tracking and take a new full copy". QEMU's persistent dirty bitmaps are only trusted after a clean close; after an unclean close they are marked inconsistent and a new full backup is needed.

### Cited Findings
- vSphere Replication RPO range is 5 minutes to 24 hours; with "Enhanced replication" it is 1 minute to 24 hours. Enhanced replication needs vSphere Replication 9.0.x, vCenter 8.0u2 and ESXi 8.0u2 on the target site (on-premises target). — [vSphere Replication 9.0 Administration Guide](https://docs.vmware.com/en/vSphere-Replication/9.0/administration-guide/GUID-C249300C-2BC0-4128-88B5-046C3DE6BC5B.html) (search summary)
- Release note: "the enhanced version when enabled with VMware Live Recovery provides a 1 minute RPO" (9.0.x line; 9.0.2 released 8 Aug 2024). — [vSphere Replication 9.0.1 release notes](https://docs.vmware.com/en/vSphere-Replication/9.0/rn/vsphere-replication-901-release-notes/index.html); [vSphere Replication 9.0.2 release notes](https://docs.vmware.com/en/vSphere-Replication/9.0/rn/vsphere-replication-902-release-notes/index.html) (search summary)
- Broadcom KB: an RPO below 5 minutes requires a VMware Live Recovery license. A 1-minute RPO needs enough bandwidth between sites to keep up with change rates, and storage with high write throughput and low latency, "as 1-minute RPO generates many delta files". — [Broadcom KB 397414](https://knowledge.broadcom.com/external/article/397414/unable-to-setreconfigure-1minute-rpo-val.html) (search summary)
- General trade-off stated in VMware docs: a smaller RPO loses less data but uses more bandwidth to keep the replica current. — [vSphere Replication 8.8 Administration Guide](https://docs.vmware.com/en/vSphere-Replication/8.8/administration-guide/GUID-C490BA45-484E-45B1-80AA-4D2B09F970A5.html) (search summary; exact page attribution uncertain)
- VMware KB 2136854 (ESXi 6.0.x): QueryChangedDiskAreas could return incorrect changed sectors; "all incremental backups which utilize CBT are potentially affected"; fix = patch and host reboot, then reset CBT on VMs and take a full backup. — [VMware KB 2136854](https://kb.vmware.com/kb/2136854); [Kaseya copy of the advisory](https://helpdesk.kaseya.com/hc/en-gb/articles/4407526586129-Backing-up-Virtual-Machines-in-ESXi-6-0-x-with-Changed-Block-Tracking-enabled-returns-incorrect-changed-sectors) (search summary)
- Disk-extension bugs: on ESXi 5.x and earlier, change tracking became unreliable after a disk was extended; on ESXi 8.0 U2, QueryChangedDiskAreas "may lose some data changed on the disk after disk is hot-extended"; fixes do not repair backups already taken. — [Broadcom KB 310751](https://knowledge.broadcom.com/external/article/310751/querychangeddiskareas-api-returns-incorr.html); [Broadcom KB 313038](https://knowledge.broadcom.com/external/article/313038/querychangeddiskareas-api-returns-incorr.html) (search summary)
- Before vSphere 6.5 the API returned an error when CBT data was corrupt; from 6.5 VMware no longer performs this check, so corrupt CBT can pass silently into backups. — [Backup Exec advisory 100033474](https://supportbackupexec.cloud.com/external/article/100033474/incremental-and-differential-virtual-mac.html) (search summary)
- Community (Veeam forum, 2018): calling QueryChangedDiskAreas("*") returned an incomplete block list and produced corrupt backups; calling with a changeId was the (undocumented) recommended pattern. — [Veeam forum thread t49960](https://forums.veeam.com/vmware-vsphere-f24/relevant-system-characteristics-affected-by-vsphere-cbt-bug-t49960.html) (search summary)
- QEMU bitmap granularity defaults to the drive's cluster size clamped to 4 KiB-64 KiB; qcow2 default 64 KiB. — [QEMU docs: Dirty Bitmaps and Incremental Backup](https://qemu-project.gitlab.io/qemu/interop/bitmaps.html)
- Persistent bitmaps (`persistent: true`, qcow2 only) are "written back to disk upon close"; "Transient bitmaps will not be saved on QEMU exit!" If QEMU "does not get a chance to close the file cleanly", the bitmap is flagged `inconsistent` at next load; only `block-dirty-bitmap-remove` is allowed; "Losing a bitmap in this way does not invalidate any existing backups", but the incremental chain cannot continue (new full anchor needed). — [QEMU docs](https://qemu-project.gitlab.io/qemu/interop/bitmaps.html)
- Anchor point = a `transaction` of `block-dirty-bitmap-add` (or `-clear`) plus `blockdev-backup` with `sync: "full"`; incrementals use `blockdev-backup` `sync: "incremental"` with the bitmap. Writes made after a backup starts are tracked and re-added. If a backup job fails, the bitmap is not cleared: it keeps old dirty bits plus new ones, so the next attempt still covers everything since the last success. — [QEMU docs](https://qemu-project.gitlab.io/qemu/interop/bitmaps.html)
- Warnings: "QEMU makes no effort to stop any writes if there are disabled bitmaps"; in multi-drive transactions successful jobs clear their bitmaps while failed ones do not; `completion-mode: "grouped"` means "no jobs will report success until all jobs are ready to report success"; a transaction can return success while a job fails later. — [QEMU docs](https://qemu-project.gitlab.io/qemu/interop/bitmaps.html)

### Inferences
- QEMU's model is very close to Meshly phase 1: freeze a point (clone), copy the dirty set, clear tracking only on confirmed success, merge back on failure. Meshly's reflink-diff "bitmap" is derived from durable on-disk state, so it does not suffer QEMU's "unclean close = bitmap lost" problem, provided the base clone is only released after the hub confirms.
- CBT history says dirty tracking needs an independent check: periodic full checksum comparison of replica vs source (DRBD recommends monthly `verify`), and a forced full resync after any resize.

### Gaps
- How vSphere Replication tracks changes between RPO cycles, and what it does on an RPO violation, was not researched in this pass.

## 8. LSVD, Neon safekeepers, Litestream / LiteFS

### Takeaway
These three newer systems show the main choices for a write log. LSVD (published at EuroSys 2022, not 2024 as the brief assumed) keeps an order-preserving log in both its local SSD cache and its object-store backend, so after a failure the backend holds a consistent prefix of the writes. Neon acknowledges a commit only after a quorum of safekeepers holds the WAL: no loss window, but it costs a network round trip on every commit and needs three servers. Litestream and LiteFS ship asynchronously and openly document that a crash loses the last moments of writes (Litestream's default sync interval is 1 s).

### Cited Findings
- LSVD paper: "Beating the I/O Bottleneck: A Case for Log-Structured Virtual Disks" by Hajkazemi, Aschenbrenner, Abdi, Kaynar, Mossayebzadeh, Krieger and Desnoyers; EuroSys '22, Rennes, 5-8 April 2022; DOI 10.1145/3492321.3524271. No EuroSys 2024 LSVD paper was found. — [NSF PAR record](https://par.nsf.gov/biblio/10392447-beating-bottleneck-case-log-structured-virtual-disks); [EPFL Infoscience](https://infoscience.epfl.ch/record/301026) (search summary)
- LSVD design: runs on the client on top of a local SSD cache and writes to immutable object storage (e.g., S3) for durability. Garbage collection rewrites live data into new objects when an object's live fraction drops below a threshold. "Both cache and backend store are order-preserving, enabling LSVD to provide strong consistency guarantees in case of failure." — [Red Hat Research summary](https://research.redhat.com/?p=243288); [paper PDF (rs3lab)](https://rs3lab.github.io/assets/papers/2022/hajkazemi-aschenbrenner:lsvd.pdf) (search summary)
- Open-source implementation: DIS ("blockDevice over Immutable Storage"), GitHub asch/dis. — [ecosyste.ms entry for asch/dis](https://awesome.ecosyste.ms/projects/github.com%2Fasch%2Fdis) (search summary)
- Neon: a transaction counts as committed once a quorum of safekeepers has acknowledged its WAL (Paxos); compute does not wait for pages to reach disk or object storage. — [Neon docs: Architecture overview](https://neon.com/docs/introduction/architecture-overview) (search summary)
- Neon's older WAL-service design: a WAL record is durable once more than half the safekeepers have flushed it to disk; Postgres compute = proposer, safekeepers = acceptors, pageservers = learners; compute must be elected leader before it can write WAL. — [Neon WAL service design doc (mirror)](https://github.com/andsilver/neon/blob/main/docs/walservice.md); [Jack Vanlightly, "Log Replication Disaggregation Survey - Neon and MultiPaxos" (Feb 2025)](https://jack-vanlightly.com/blog/2025/2/19/log-replication-disaggregation-survey-neon-and-multipaxos) (search summary)
- Neon safekeeper protocol: CommitLSN = WAL position confirmed by a quorum; RestartLSN = position confirmed by all safekeepers; pageservers report the WAL they have applied so safekeepers can garbage-collect it. — [Neon safekeeper protocol doc (mirror)](https://github.imc.re/neondatabase/neon/blob/main/docs/safekeeper-protocol.md) (search summary)
- Litestream: "by default, Litestream will replicate new changes to an S3 replica every second. During this time where data has not yet been replicated, a catastrophic crash on your server will result in the loss of data in that time window." `sync-interval` defaults to 1s; syncing more often can raise cloud storage costs significantly. — [Litestream: Tips & Caveats](https://litestream.io/tips/); [Litestream v0.3 config reference](https://litestream.io/v0.3/reference/config/) (search summary)
- LiteFS: "there can be a short window of data loss if the primary dies unexpectedly and a write has not been replicated to a replica yet"; synchronous replication is listed as future work. — [LiteFS FAQ (Fly.io)](https://www.fly.io/docs/litefs/faq) (search summary)

### Inferences
- LSVD-style prefix consistency is the right target for Meshly's log mode. If the hub applies batches strictly in order and only at flush boundaries, the replica is always a state the disk really passed through (crash-consistent), and losing the tail only loses the newest writes.
- Neon-style quorum-before-ack gives zero loss, but it puts a WAN round trip (60-310 ms here) on every flush. That is not acceptable for a VPS disk on home internet, so Meshly should stay async (like DRBD protocol A, Litestream) and state the loss window honestly.
- Litestream's contract is a good model to copy: "async; up to N seconds lost on crash; N configurable; syncing more often costs more".

### Gaps
- LSVD's measured overheads were not read; the PDF was not fetched, to stay within budget.
- Neon's current design (batched flushes) and older design (flush before ack) are described differently across sources; not resolved.
- LiteFS project status in 2026 was not verified.

## 9. Recurring patterns and pitfalls (synthesis for Meshly)

### Takeaway
Every production system uses the same two-mode shape. It sends an ordered stream while the link keeps up, keeps a dirty map when it cannot, then runs an unordered catch-up. The catch-up is where things go wrong:
- The replica is inconsistent until the catch-up finishes.
- Dirty maps kept in RAM vanish on reboot, which forces full-disk rescans.
- Switching modes too often causes stalls.
- Dirty tracking has had silent bugs.

Meshly's planned fallback is to drop the unsent log, ship a reflink snapshot diff and apply it atomically. That matches the safest patterns found: Ceph's snapshot mirroring with rollback, and DRBD's snapshot taken before resync.

### Cited Findings
Pattern 1: two modes, ordered stream plus dirty map
- DRBD replicates in order; with `pull-ahead` it stops replicating, records differences in the bitmap and resyncs later. — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- Zerto switches to "Bitmap Syncing ... during a disconnected state or when a VRA buffer is full". — [Zerto 10.0 U3 docs](https://help.zerto.com/bundle/Admin.ZSSP.HTML.10.0_U3/page/VPG_Statuses.htm) (search summary)
- AWS DRS falls out of CDP mode into Backlog when the change volume exceeds bandwidth, and rescans after a crash. — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)
- md write-behind acknowledges a write when the fast members finish and holds the bitmap bit until the slow member finishes. — [md write-behind kernel patch](https://android-review.linaro.org/plugins/gitiles/kernel/hikey-linaro/+/4b6d287f627b5fb6a49f78f9e81649ff98c62bb7) (search summary)

Pattern 2: the catch-up leaves the replica unusable unless it is protected
- DRBD peers are inconsistent during resync; the `before-resync-target` handler snapshots the target first. — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- Zerto writes no checkpoints during a Delta Sync, and recovery is not possible then. — [Zerto 6.0 docs](https://s3.amazonaws.com/zertodownload_docs/6.0_Latest/Zerto%20Virtual%20Replication%20Zerto%20Virtual%20Manager%20(ZVM)%20-%20vSphere%20Online%20Help/AdministratorforZertoVirtualManager/ManageVPG_VC.09.23.html) (search summary)
- AWS DRS has no new point-in-time recovery during a rescan. — [AWS DRS recovery instance details](https://docs.aws.amazon.com/drs/latest/userguide/recovery-instances-details.html) (search summary)
- Ceph snapshot mode needs the complete delta before use, and partly applied deltas are rolled back at failover. — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)

Pattern 3: dirty maps that are not durable cause expensive rescans
- AWS DRS rescans every disk after a hard reboot, a crash or a driver replacement. — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)
- Zerto keeps its bitmap in memory. — [Zerto 6.0 docs](https://s3.amazonaws.com/zertodownload_docs/6.0_Latest/Zerto%20Virtual%20Replication%20Zerto%20Virtual%20Manager%20(ZVM)%20-%20vSphere%20Online%20Help/AdministratorforZertoVirtualManager/ManageVPG_VC.09.23.html) (search summary)
- A QEMU persistent bitmap becomes `inconsistent` after an unclean close, so a new full backup is needed. — [QEMU bitmaps docs](https://qemu-project.gitlab.io/qemu/interop/bitmaps.html)

Pattern 4: dirty-tracking bugs are silent
- VMware CBT returned wrong changed areas on ESXi 6.0 ([KB 2136854](https://kb.vmware.com/kb/2136854)) and after a hot-extend on ESXi 8.0 U2 ([Broadcom KB 313038](https://knowledge.broadcom.com/external/article/313038/querychangeddiskareas-api-returns-incorr.html)).
- From vSphere 6.5 the API stopped returning an error when CBT data was corrupt. — [Backup Exec advisory](https://supportbackupexec.cloud.com/external/article/100033474/incremental-and-differential-virtual-mac.html)
- The fix is always to reset tracking and take a full copy. DRBD recommends a scheduled online `verify`. — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- All sources in this pattern were seen as search summaries only.

Pattern 5: mode switches and thresholds are fragile
- LINBIT says pull-ahead is mainly for use with DRBD Proxy. — [drbd-user, 2011](https://lists.linbit.com/pipermail/drbd-user/2011-March/015822.html)
- Cycling between modes is "a bad idea". — [drbd-user, 2013](https://lists.linbit.com/pipermail/drbd-user/2013-August/020135.html)
- A congestion threshold set above the real buffer (2G vs 512k) never fired. — [drbd-user, 2016](https://lists.linbit.com/pipermail/drbd-user/2016-February/022140.html)
- A resync stalled at 98.12% with pull-ahead set. — [LINBIT/drbd #46](https://www.github.com/LINBIT/drbd/issues/46)
- All sources in this pattern were seen as search summaries only.

Pattern 6: the log costs time on the write path
- Ceph journaling makes write latency "nearly double". — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- md's internal bitmap forces a synchronous write to both devices. — [linux-raid, 2011](https://lore.kernel.org/all/20110215104109.06b12b33@notabene.brown/t/) (search summary)

Pattern 7: publish the churn budget and the loss window
- ASR has per-disk and per-VM churn limits, a crash-consistent recovery point every 5 minutes, and an alert after 60 minutes without one. — [Microsoft Learn, ASR troubleshooting](https://learn.microsoft.com/en-us/azure/site-recovery/azure-to-azure-troubleshoot-replication) (search summary)
- A 1-minute vSphere RPO needs enough bandwidth, plus storage that copes with "many delta files". — [Broadcom KB 397414](https://knowledge.broadcom.com/external/article/397414/unable-to-setreconfigure-1minute-rpo-val.html) (search summary)
- Litestream loses up to its 1 s default sync interval on a crash. — [Litestream tips](https://litestream.io/tips/) (search summary)
- AWS DRS shows Lag, Backlog and ETA. — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)

Pattern 8: keep several recovery points and fence writers
- Ceph keeps up to 5 mirror snapshots per image. It stops mirroring an image when it detects split brain, and a forced promotion means a later forced resync. — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- AWS DRS keeps recovery points every 10 minutes for the last hour, hourly for a day and daily after that. — [AWS DRS Replication FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)
- DRBD can fence with `resource-and-stonith` and use quorum with `on-no-quorum suspend-io`. — [drbd.conf 9.0 man page](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html)
- Neon elects a leader and acknowledges a commit only after a quorum has the WAL. — [Neon docs](https://neon.com/docs/introduction/architecture-overview) (search summary)

### Inferences
Lessons for Meshly (small Go team, home internet):
1. **Keep the planned fallback.** Applying the whole snapshot diff atomically on the hub avoids the half-updated replica that DRBD, Zerto and AWS DRS all have during catch-up. While a diff is in flight, the hub keeps serving the last good generation, the same idea as Ceph's rollback.
2. **The reflink clone is a durable dirty map.** That beats the RAM bitmaps of Zerto and AWS DRS, which reread whole disks after a crash.
   - Rule: never release the base clone until Postgres records the hub's confirmed generation.
   - After a laptop sleeps or crashes, resume with a snapshot diff from the last confirmed clone; no full rescan is needed.
   - Exception: after a disk resize, or any doubt about the clone, do a full resync (the CBT lesson).
3. **On 5-30 Mbps uplinks the fallback will be the normal case, not an edge case.** Example: a VM writing 5 MB/s for 60 s produces 300 MB, and at 10 Mbps (about 1.25 MB/s) that takes about 4 minutes to send. So:
   - Make switching cheap and quiet.
   - Add hysteresis: return to log mode only after the backlog has stayed empty for a while (the DRBD flapping lesson).
   - Tie the ceiling to real limits (bytes of local log, age of the oldest unsent write) and test that it actually fires (the 2G-vs-512k lesson).
4. **Keep the log off the VM's critical path.** Ceph's journal doubled write latency because every write was written twice before completing. Meshly's log should be an async append, so the VM never waits on the WAN or the log.
5. **Cut log batches at flush boundaries and apply them in order on the hub.** This is LSVD-style prefix consistency: even in log mode the replica is always crash-consistent, and losing the tail only loses the newest writes.
6. **Stay async across the WAN.** DRBD's protocol A completes writes once they reach the local send buffer, and LINBIT pairs pull-ahead with DRBD Proxy for WAN links. Neon-style quorum-before-ack would add 60-310 ms to every flush. State the loss window honestly, as Litestream does: RPO = time since the hub last confirmed a batch.
7. **Show users the AWS DRS trio:** lag, backlog bytes and ETA. Alert, as ASR does, when no recovery point has been made for a set time.
8. **Throttle catch-up** so the volunteer's own internet and the VM still work. DRBD's resync controller uses a minimum rate, a maximum rate and a plan-ahead window.
9. **Verify on a schedule, independently of the tracking.** Dirty-tracking bugs are silent (VMware CBT). Periodically compare checksums of the hub replica against a source clone (like DRBD's `verify`), and force a full copy after any resize.
10. **Keep more than one good generation on the hub,** so one bad apply never destroys the only copy. Ceph keeps 5 mirror snapshots; AWS DRS keeps a 10-minute / hourly / daily ladder.
11. **Keep generation fencing,** so two hosts can never both write the same VPS disk (DRBD fencing, Ceph's split-brain stop). After a forced takeover, require a full resync.

### Gaps
- No public source measures log mode vs snapshot-diff RPO on consumer uplinks (5-30 Mbps, 60-310 ms RTT); the figures above are back-of-envelope.
- No vendor documents how often mode flapping happens in practice, or good hysteresis values.
- The agent buffer sizes of Zerto and AWS DRS (their "log ceiling") are not documented in the pages read.
- How ASR resynchronization works internally (checksum compare or full copy) was not confirmed.
