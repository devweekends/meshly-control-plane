# Remote / network disks with a local cache: can the disk live centrally while the VM runs on a home laptop?

Scope: what happens to disk performance when the authoritative disk is remote (cloud-datacenter vs. 20-80 ms home WAN), how hyperscalers build persistent disks, how network block protocols behave over WAN and on link loss, which local caching layers (read / write-back) recover local speed and what they risk, lazy-load / copy-on-read designs, and filesystem consistency when the remote disk vanishes.

Research date: 2026-11-09. Note: several numbers (NVMe QD1, WAN QD1 IOPS) are derived arithmetic and are marked as inferences.

---

## 1. Latency numbers: local NVMe vs. cloud network disks vs. a 20-80 ms WAN

### Takeaway
Local NVMe serves a 4K I/O in roughly 15-80 µs. Cloud network disks work because the network adds only tens to hundreds of µs inside one zone (EBS io2 Block Express averages under 0.5 ms; gp3 is "single-digit ms"). At 20-80 ms WAN RTT, every synchronous I/O costs at least one RTT. That is about 250-1000x slower than in-zone cloud disks and about 1000x slower than NVMe. A queue-depth-1 workload gets only about 12-50 IOPS, and fsync-heavy software degrades to a few commits per second. A remote-only disk over home WAN is not viable as the live disk. Local speed requires the hot path to be local.

### Cited Findings
- **Local enterprise NVMe (Micron 7450, PCIe Gen4).** Spec tables list 4KB read latency of 80 µs and write latency of 15 µs. The 15 µs write is acknowledged into the drive's power-protected cache. I found these figures in retailer spec tables, not in Micron's own datasheet. — [StockInTheChannel listing](https://us.stockinthechannel.com/Product/Micron-7450-PRO-U-3-1-92-TB-PCI-Express-4-0-3D-TLC-NAND-NVMe/48370214); [Micron 7450 product page](https://www.microncpg.com/products/ssd/micron-7450-ssd)
- **QD1 random read is set by the medium.** "Almost every latency metric on a spec sheet is measured at QD1 and usually for 4kB transfers", and QD1 random-read performance is "mostly determined by the inherent latency of the underlying storage medium." — [AnandTech enterprise NVMe review](https://at-web1.www.anandtech.com/show/15491/enterprise-nvme-hynix-samsung-dapustor-dera/5)
- **AWS EBS io2 Block Express.** On Nitro instances it is "designed to deliver an average latency of under 500 microseconds for 16KiB I/O operations". It also reduces "the frequency of I/Os exceeding 800 microseconds by over 10 times compared with General Purpose volumes", and delivers provisioned IOPS 99.9% of the time. — [AWS EBS Provisioned IOPS docs](https://docs.amazonaws.cn/en_us/ebs/latest/userguide/provisioned-iops.html); [AWS EBS volume types](https://aws.amazon.com/ebs/volume-types/)
- **AWS EBS gp3.** "Single-digit millisecond latency", delivering provisioned performance 99% of the time. — [AWS EBS volume types](https://aws.amazon.com/ebs/volume-types/)
- **Third-party OLTP benchmark (single test, not official).** io2 Block Express averaged 0.39 ms and gp3 averaged 1.67 ms. — [CloudThat io2 BX PostgreSQL test](https://www.cloudthat.com/resources/blog/boosting-postgresql-performance-with-amazon-ebs-io2-block-express)
- **Azure.** Ultra Disks are "designed to provide consistently low sub millisecond latencies". Premium SSD v2 is "also designed to provide sub millisecond latencies". Premium SSD v2 cannot be an OS disk and does not support host caching. — [Azure managed disk types](https://docs.azure.cn/en-us/virtual-machines/disks-types)
- **Google Cloud.** Hyperdisk Balanced and Hyperdisk Extreme deliver sub-millisecond latency. Hyperdisk uses Titanium storage offload, and data travels over the network on each read or write. — [GCP Hyperdisk overview](https://docs.cloud.google.com/compute/docs/disks/hyperdisks)
- **EBS latency history.**
  - At the 2008 launch (HDD era), latency was "measured in the 10s of milliseconds". The network added "10s of microseconds", which was "a small fraction of overall latency".
  - The 2012 SSD-backed PIOPS launch brought "~2-3 ms average latency, a 5-10x improvement".
  - Today EBS delivers "consistent sub-millisecond IO operations" on io2 Block Express.
  - After moving to Nitro, "it almost immediately shifted the overhead to the network itself."
  - EBS serves "over 140 trillion operations daily".
  - — [Marc Olson, "Continuous reinvention: A brief history of block storage at AWS", All Things Distributed, Aug 2024](https://www.allthingsdistributed.com/2024/08/continuous-reinvention-a-brief-history-of-block-storage-at-aws.html)
- **First-touch reads from a remote snapshot are much slower.** AWS says that once EBS initialization (pre-warming) is complete, "the average read latency reaches the level of single-digit milliseconds". A third-party post reports a 10-75x read-latency penalty for hours on restored RDS volumes. That figure comes from the author's own testing. — [AWS Storage Blog: I/O latency when restoring EBS from snapshots](https://aws.amazon.com/blogs/storage/addressing-i-o-latency-when-restoring-amazon-ebs-volumes-from-ebs-snapshots); [Cloud Odyssey EBS snapshots deep dive](https://cloudodyssey.substack.com/p/beyond-backup-a-deep-dive-into-ebs)

### Inferences
- **QD1 arithmetic.** A synchronous I/O at queue depth 1 cannot finish faster than one network RTT plus server time, so the IOPS ceiling is roughly 1/RTT. Server time is negligible here.

  | RTT | QD1 IOPS ceiling | 4 KiB QD1 throughput |
  |---|---|---|
  | 20 ms | ~50 | ~200 KB/s |
  | 50 ms | ~20 | ~80 KB/s |
  | 80 ms | ~12.5 | ~50 KB/s |

  For comparison, NVMe at 80 µs reads gives ~12,500 QD1 IOPS, and an EBS io2 volume at about 0.5 ms gives ~2,000. Higher queue depth helps throughput but not per-request latency. Bandwidth also caps throughput: 10-50 Mbps upload is only 1.25-6.25 MB/s for writes.
- **fsync-heavy workloads.** A durable commit on ext4/xfs usually needs data write, then journal write, then flush/FUA. These are partly serialized, so each fsync likely costs 1-3 RTTs. At 50 ms that is roughly 7-20 fsyncs/s. A database doing one fsync per transaction is capped near that rate, compared with thousands per second on local NVMe.
- **Boot and `apt install`.** Both are mostly small, dependent reads (dynamic loader, libraries, config files). `dpkg` also fsyncs per package. Over a 50 ms link, each dependent read miss costs 50 ms. Boot and `apt` will feel slow unless reads are prefetched or cached locally and writes are acknowledged locally. I found no source with measured WAN boot times; see Gaps.
- **Why clouds look fine but WAN does not.** EBS-style designs work because in-zone network latency is tens to hundreds of µs, which is comparable to flash latency. A 20-80 ms WAN is 2-3 orders of magnitude worse, so the hyperscaler model of "the disk is always remote" does not transfer to home WAN.

### Gaps
- I found no first-party 2024-2026 datasheet giving QD1 latency for a current consumer NVMe drive (e.g., Samsung 990 Pro). The Micron 7450 numbers come from reseller spec tables.
- I found no published benchmark of boot time or `apt install` over NBD/iSCSI at 20-80 ms RTT. The figures above are arithmetic estimates.
- I found no official GCP latency figure for Persistent Disk (pd-balanced/pd-ssd) beyond Hyperdisk's "sub-millisecond".

---

## 2. How AWS EBS, GCP PD/Hyperdisk and Azure disks are built, and why VM and disk must share a zone

### Takeaway
Hyperscaler disks are replicated inside a zone, or synchronously across two zones in one region, on dedicated storage servers. They are reached over a purpose-built low-latency fabric (AWS Nitro and SRD; GCP Titanium). A small, highly available control plane (EBS's Physalia) decides which replica is primary. The VM must be in the same AZ because every I/O, and every synchronous replica write, crosses the network, and the latency budget only works inside a datacenter fabric. Even GCP's cross-zone option stays inside one region.

### Cited Findings
- **EBS placement.** "Amazon EBS volumes are placed in a specific Availability Zone where they are automatically replicated to protect you from the failure of a single component." — [AWS EBS features](https://aws.amazon.com/ebs/features/)
- **Same-AZ rule.** "You can attach volumes to instances that are in the same Availability Zone only." The AttachVolume API says: "The volume and instance must be within the same Availability Zone." — [AWS EBS attach volume docs](https://docs.aws.amazon.com/ebs/latest/userguide/ebs-attaching-volume.html); [EC2 AttachVolume API](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_AttachVolume.html)
- **Block Express transport.** Block Express servers talk to Nitro instances over the Scalable Reliable Datagram (SRD) protocol, implemented in the Nitro card dedicated to EBS I/O. — [AWS EBS Provisioned IOPS docs](https://docs.amazonaws.cn/en_us/ebs/latest/userguide/provisioned-iops.html)
- **SRD design.**
  - Work on SRD began in 2014.
  - Storage I/O can be reordered in flight, so SRD sends "different requests down different network paths, and execute them upon arrival" rather than using TCP's in-order delivery.
  - Barriers are enforced at the client before sending.
  - Adding a small random delay on storage servers reduced both average and outlier latency.
  - Xen defaults once limited a host to 64 outstanding I/Os, "not per device".
  - — [All Things Distributed, Aug 2024](https://www.allthingsdistributed.com/2024/08/continuous-reinvention-a-brief-history-of-block-storage-at-aws.html)
- **EBS write staging in 2013.** EBS added an SSD to each of thousands of storage servers. Writes were staged on the SSD, acknowledged, then flushed asynchronously to HDD. This is effectively a server-side write-back cache, sitting behind in-zone replication. — [All Things Distributed, Aug 2024](https://www.allthingsdistributed.com/2024/08/continuous-reinvention-a-brief-history-of-block-storage-at-aws.html)
- **Physalia (NSDI 2020).** The paper is "Millions of Tiny Databases" by Brooker, Chen and Ping.
  - Each EBS volume has its own Paxos "cell" of 7 replicas of its configuration data on 7 servers.
  - Nodes are chosen using knowledge of power and network topology. AWS calls this "blast radius reduction".
  - Physalia's behaviour was specified in TLA+.
  - It is the configuration store that decides which storage replica is authoritative after failures. One secondary source describes it as the reconfiguration master for EBS's chain replication; I could not verify that wording in the primary paper.
  - — [Amazon Science: EBS addresses the CAP theorem at scale](https://amazon.science/blog/amazon-ebs-addresses-the-challenge-of-the-cap-theorem-at-scale); [Murat Demirbas summary](https://muratbuffalo.blogspot.com/2020/03/millions-of-tiny-databases.html); [The Next Platform](https://www.nextplatform.com/2020/02/18/the-jellyfish-inspired-database-under-aws-block-storage/)
- **GCP replication.**
  - Hyperdisk Balanced High Availability writes synchronously to two zones in one region.
  - Asynchronous Replication to a secondary region exists for Hyperdisk Balanced, Balanced HA and Extreme, with fail-over during a regional outage.
  - — [GCP Hyperdisk overview](https://docs.cloud.google.com/compute/docs/disks/hyperdisks)
  - An informal post by an ex-Googler says Persistent Disk uses Colossus as its backend. — [JBD (rakyll), "Persistent Disks and Replication"](https://medium.com/@rakyll/persistent-disks-and-replication-9b9412fd9565)
- **Cross-AZ latency.** A dated third-party note (pre-Block Express) says EBS traffic stays on the local network within an AZ. Crossing AZs would involve L3 routing and higher latency. — [KX: Appendix A – EBS](https://code.kx.com/q/cloud/aws/app-a-ebs/)

### Inferences
- The hyperscaler pattern has three parts: synchronous replication across nearby failure domains for durability, sub-ms fabric for latency, and a tiny consensus-backed authority that decides who is primary for fencing. In our product, that maps to "central store is authoritative + a lease/epoch service decides which laptop may write a given disk". A laptop that has lost its lease must be fenced so a stale node cannot write after failover. EBS needed Physalia for exactly this.
- No hyperscaler runs VM-to-disk I/O synchronously across a WAN. GCP's synchronous option spans zones a few ms apart in one region, and cross-region replication is asynchronous. That is strong evidence the laptop must hold the live working set, with asynchronous (bounded-lag) replication to the central store.
- EBS's 2013 design shows write-back staging is acceptable when the staging device is protected by replication. On a single volunteer laptop it is not, because the laptop is a single failure domain.

### Gaps
- I found no official AWS document describing EBS's in-AZ replica count or the exact chain-replication protocol. Physalia's paper discusses it, but I did not retrieve the PDF text.
- I found no official Azure document on managed-disk internals (LRS keeps 3 copies, but I did not retrieve a 2023+ source in this pass).

---

## 3. Network block protocols over WAN (NBD, iSCSI, NVMe/TCP, Ceph RBD, NFS/SMB): latency and link-drop behaviour

### Takeaway
All of these protocols turn a network outage into blocked I/O, and after a timeout into I/O errors. NBD has a history of stuck kernel threads and hangs on dead connections. Fly.io abandoned it for iSCSI for that reason. iSCSI and NVMe/TCP queue I/O for configurable windows (iSCSI `replacement_timeout` default 120 s; NVMe-oF `ctrl_loss_tmo` default 600 s) and then fail it. The guest filesystem then aborts its journal and goes read-only. None of them make WAN latency go away. They only choose between hanging and erroring.

### Cited Findings
- **Fly.io on NBD vs. iSCSI.** Fly.io first tried NBD for remote volume access during migrations: "We kept getting stuck `nbd` kernel threads when there was any kind of network disruption." They switched to iSCSI, which "didn't get jammed up when the network hiccuped", while noting iSCSI is more complicated. — [Fly.io, "Making Machines Move" (2024)](https://fly.io/blog/machine-migrations/)
- **NBD history and timeouts.**
  - Without a timeout, I/O to a dead NBD connection hangs. Enough hung I/O can freeze userspace until the TCP timeout, about 15 minutes by default. A 2007 patch added `NBD_SET_TIMEOUT`, and about 6 s was suggested as a value.
  - With `-persist`, the timeout had to be re-applied after reconnect, and there is "a (short) window during which I/O errors" can occur.
  - A later kernel feature, the dead-connection timeout, pauses requests while waiting for reconnect. A server outage shorter than that timeout "resumes gracefully".
  - A recent syzbot fix addressed a permanent hang when timeout=0 and the socket dies with a request in flight.
  - — [Debian NBD list 2007, "allow hung network I/O to be cancelled"](https://lists.debian.org/nbd/2007/08/msg00009.html); [LKML 2019 nbd reconnect patch](https://lkml.iu.edu/hypermail/linux/kernel/1905.3/04463.html); [syzbot nbd patch](https://ci.syzbot.org/patches/bb481486-c3dd-4e7d-b689-c41948e7e09f)
- **iSCSI timers.**
  - NOP-Out probes run every 5 s with a 5 s timeout by default (`noop_out_interval` / `noop_out_timeout`).
  - On timeout, running commands are failed and requeued. Without multipath they are retried 5 times before failing.
  - `replacement_timeout` (default 120 s) is how long I/O waits for the session to be re-established before it fails.
  - With dm-multipath `queue_if_no_path`, I/O is queued indefinitely instead of erroring.
  - — [Red Hat RHEL 7: modifying link loss behavior](https://docs.redhat.com/de/documentation/Red_Hat_Enterprise_Linux/7/html/storage_administration_guide/modifying-link-loss-behavior); [Red Hat RHEL 6: replacement_timeout](https://docs.redhat.com/en/documentation/Red_Hat_Enterprise_Linux/6/html/storage_administration_guide/iscsi-replacement-timeout); [RHEL 5 replacement_timeout](https://docs.redhat.com/en/documentation/red_hat_enterprise_linux/5/html/online_storage_reconfiguration_guide/iscsi-replacements_timeout)
- **NVMe-oF (incl. NVMe/TCP).**
  - `ctrl-loss-tmo` defaults to 600 s and `reconnect-delay` to 10 s, giving about 60 reconnect attempts. I/O waits during that window.
  - A `fast_io_fail_tmo` option was added to fail I/O sooner.
  - Vendors tune these to 1800 s for production HA, or shorter for faster failover.
  - — [nvme-connect man page](https://manpages.ubuntu.com/manpages/plucky/man1/nvme-connect.1.html); [Everpure NVMe-TCP HA guide](https://support.everpuredata.com/r/linux/suse-nvme-tcp-best-practices-high-availability); [linux-nvme 2020 "reject I/O to offline device"](https://lists.infradead.org/pipermail/linux-nvme/2020-August/018812.html)
- **dm-cache over a network origin.** A 2013 dm-devel thread found that writes which must reach a network backing device block during an outage. It recommended bcache writethrough as safer over a network volume, because a client crash then loses nothing. A 2019 linux-lvm post warns dm-cache reports errors if a network-attached origin is unreliable. — [dm-devel 2013 "dm-cache caching network volume"](https://listman.redhat.com/archives/dm-devel/2013-June/019806.html); [linux-lvm 2019](https://listman.redhat.com/archives/linux-lvm/2019-April/025106.html)

### Inferences
- **Protocol choice.** For a Go team, a userspace NBD server is easy to write, but the kernel NBD client is the component Fly.io found fragile. If a kernel block protocol is used, prefer iSCSI or NVMe/TCP with deliberately chosen timeouts. Better still, keep the guest's disk local and move replication into our own userspace agent (Go), so WAN failures never surface as guest block-layer errors.
- **Timeout trade-off.** Long timeouts (120-600 s) mean the guest freezes during a home-internet blip rather than corrupting itself. Short timeouts mean fast I/O errors and a read-only filesystem. Neither is acceptable for a remote-primary disk on home internet. This again argues for local-primary plus asynchronous replication.
- **Ceph RBD.** RBD over WAN would inherit Ceph's synchronous replication. Every write waits for all replicas, plus WAN RTT to the client. I found no source in this pass with WAN numbers, but the per-I/O RTT arithmetic from §1 applies.

### Gaps
- I found no 2023-2026 measured benchmarks of NBD/iSCSI/NVMe-TCP/RBD at 20-80 ms RTT.
- I did not find NFS/SMB hard-mount vs. soft-mount behaviour documentation in this pass. From general knowledge: NFS "hard" mounts retry forever (hang), and "soft" mounts return EIO, which can corrupt applications. This is unverified here.

---

## 4. Local caching layers in front of a remote disk: bcache, dm-cache/lvmcache, dm-writecache, Open CAS, EnhanceIO

### Takeaway
Read caches and writethrough caches are safe: losing the cache loses nothing, because the origin always has every acknowledged write. But writethrough does not recover write latency over WAN, since every write still waits for the remote origin. Write-back caches (bcache writeback, dm-cache writeback, dm-writecache, Open CAS WB) give local write speed. However, the origin is not a consistent point-in-time image: blocks are written back out of order. If the cache device dies with dirty data, the documentation itself says to expect filesystem corruption, not just loss of recent writes. This is exactly the failure mode of a volunteer laptop disappearing. Plain write-back caches therefore cannot meet the "small, bounded loss" goal. An order-preserving log (LSVD-style, journal/epoch shipping) is needed.

### Cited Findings
- **bcache.**
  - It "goes to great lengths to protect your data - it reliably handles unclean shutdown" and "doesn't return writes as completed until they're on stable storage".
  - But "in writeback mode you'll lose data if something happens to your SSD".
  - If you force-run the backing device without its cache: "If there was dirty data in the cache, don't expect the filesystem to be recoverable", and "whatever data was on the backing device has likely been corrupted".
  - On too many cache errors (the threshold is configurable and defaults to 0), it "shuts down the cache device and switches all the backing devices to passthrough mode".
  - For writeback writes that fail on the cache, "we currently pass that error back up to the filesystem/userspace".
  - Sequential I/O larger than 4 MB bypasses the cache by default.
  - Writeback "can be switched on and off arbitrarily at runtime".
  - — [Linux kernel docs: bcache](https://docs.kernel.org/admin-guide/bcache.html)
- **bcache on a remote origin, quoted by its researchers.** A Red Hat Research article on LSVD quotes bcache docs: "you will have massive filesystem corruption, though ext4's fsck does work miracles". It notes that local write-back caches in front of RBD are fine "unless the local SSD or the virtualization host fails permanently", and then "things get messy". — [Red Hat Research Quarterly, Desnoyers, "Translation layers for the cloud"](https://research.redhat.com/blog/article/translation-layers-for-the-cloud-speeding-storage-performance)
- **dm-cache (lvmcache) modes.**
  - Writeback (the default): "a write to a block that is cached will go only to the cache and the block will be marked dirty in the metadata."
  - Writethrough: "a write to a cached block will not complete until it has hit both the origin and cache devices."
  - Passthrough serves all reads from and forwards all writes to the origin.
  - "The origin device always contains a copy of the logical block", which "may be out of date".
  - After a crash, "all cache blocks will be assumed dirty when restarted".
  - Metadata failure sets `needs_check`, or in the worst case the device enters "Fail".
  - — [Linux kernel docs: dm-cache](https://docs.kernel.org/admin-guide/device-mapper/cache.html)
- **lvmcache.** Writeback "can lose data if the cache device is lost". The man page suggests making cache sub-LVs RAID1 for users worried about cache failure. A Proxmox user who lost a writeback SSD was told the LVM had "no consistent state to recover from". — [lvmcache(7)](https://manpages.ubuntu.com/manpages/focal/man7/lvmcache.7.html); [Proxmox forum: LVM failure caused by cache SSD failure](https://forum.proxmox.com/goto/post?id=327456)
- **dm-writecache.**
  - It caches writes only: "It doesn't cache reads because reads are supposed to be cached in page cache in normal RAM."
  - It has pmem and SSD modes.
  - SSD-mode autocommit is 65536 blocks or every 1000 ms if no FLUSH arrives. Writeback starts at a high watermark (default 50%) and stops at a low watermark (default 45%).
  - A `cleaner` mode drains the cache. Documented safe removal is flush_on_suspend, then switch to linear.
  - The doc does not describe behaviour if the cache device is lost.
  - — [Linux kernel docs: dm-writecache](https://docs.kernel.org/admin-guide/device-mapper/writecache.html)
- **Open CAS (Intel Open Cache Acceleration Software).**
  - Write-back carries a "risk of data loss if the cache storage fails before the data is written to the backend storage". Similarly, "a failure of the cache device may lead to the loss of data that has not yet been flushed to the core device."
  - The docs recommend `casctl stop --flush`.
  - The sources conflict on behaviour when cache I/O fails in WB/WO mode. One doc says Open CAS keeps processing I/O; an Intel community answer says it returns an error and stops.
  - — [Open CAS cache configuration](https://open-cas.github.io/cache_configuration); [Open CAS configuration tool details](https://open-cas.github.io/guide_tool_details.html); [Open CAS Running guide](https://open-cas.github.io/guide_running.html); [Intel community thread](https://community.intel.com/t5/Software-Storage-Technologies/Using-Intel-Cache-Acceleration-Software-what-happens-when-a/m-p/653936)
- **Caching a remote origin works mechanically.**
  - A local device can cache NBD/iSCSI/AoE/SAN/DRBD targets. — [LWN](https://lwn.net/Articles/394672/)
  - bcache needs write access to its backing device; NBD copy-on-write export was the workaround, and dm-cache over NBD "works fine" if the NBD device stays connected. — [Debian NBD list 2014](https://lists.debian.org/nbd/2014/02/msg00017.html)
  - One 2017 report found dm-cache topped out around 8K IOPS with fluctuations, while bcache was smoother. — [DRBD-user 2017](https://lists.linbit.com/pipermail/drbd-user/2017-September/023565.html)
- **LSVD (Log-Structured Virtual Disk, EuroSys 2022).**
  - Authors: Hajkazemi, Aschenbrenner, Desnoyers et al.
  - The motivation is that existing SSD write-back caches "risk corruption and loss in the case of failure, or limit how much data can be cached".
  - Design: writes are logged to the local SSD, then batched into backend objects whose names carry a sequence number. "Both cache and backend store are order-preserving, enabling LSVD to provide strong consistency guarantees in case of failure."
  - Recovery finds the first sequence-number gap and discards objects after it. The surviving image is therefore a consistent earlier point in time that respects commit barriers.
  - The paper reports 0.25 backend I/Os per 16 KB random write vs. 6 for RBD, and 50,000 client IOPS vs. 12,000 for RBD.
  - Workloads with few barriers gain hugely. SQLite, which issues barriers every few writes, gains little over write-through.
  - The prototype is a kernel device-mapper plus a Go userspace daemon.
  - — [LSVD paper, EuroSys 2022 (PDF)](https://rs3lab.github.io/assets/papers/2022/hajkazemi-aschenbrenner:lsvd.pdf); [EPFL Infoscience record](https://infoscience.epfl.ch/handle/20.500.14299/195843); [Red Hat Research Quarterly](https://research.redhat.com/blog/article/translation-layers-for-the-cloud-speeding-storage-performance)
  - Fly.io's 2024 migrations post mentions it had launched LSVD (backed by object storage; Tigris in every region makes it "more practical"). — [Fly.io, "Making Machines Move"](https://fly.io/blog/machine-migrations/)

### Inferences
- **Mapping to our requirement.**
  - **Read caching** (bcache/dm-cache writethrough, or a local full copy) is safe, and recovers read speed once warm.
  - **Writethrough** keeps every write at WAN latency, so fsync-heavy workloads stay at about 10-20 commits/s. It fails the "local speed" goal.
  - **Classic write-back** gives local speed but makes the central copy a torn, non-point-in-time image if the laptop vanishes. It fails the "no corruption" goal, per bcache's own docs.
  - **An ordered write log shipped asynchronously** (LSVD, or DRBD-protocol-A-like or journal/epoch shipping in our own Go agent) gives local speed and a crash-consistent central image. Loss is bounded to the un-shipped tail (RPO = replication lag). This is the only design among those surveyed that meets both goals.
- **Bounding RPO with home upload bandwidth.** At 10 Mbps upload (~1.25 MB/s), a 1 GB write burst takes about 13 minutes to drain; at 50 Mbps about 2.7 minutes. A hard RPO bound therefore needs back-pressure: throttle or block guest writes when un-shipped dirty bytes exceed a cap. dm-writecache's watermarks and bcache's writeback rate controls only bound cache fill, not consistency.
- **"Small, bounded loss" vs. "no loss".** Zero loss requires a synchronous remote ack on every flush/FUA, which means WAN latency on every fsync. A hybrid is possible: acknowledge plain writes locally, but make guest FLUSH/FUA wait for remote ack. That yields zero loss of fsync'd data at the cost of about 1 RTT per fsync. It is LSVD's barrier-aware idea in reverse, and is an inference, not a sourced design.
- **EnhanceIO** is unmaintained (from general knowledge; I found no 2023+ source) and should not be considered.

### Gaps
- I found no authoritative statement on dm-writecache behaviour when the cache device is lost. It is almost certainly the same as other write-back caches, since dirty data exists only on the cache.
- I could not read the LSVD PDF text, because the fetch returned binary. Numbers come from search-result summaries of the paper and the Red Hat article.
- I found no source on Fly.io's production LSVD results or whether it is still in use.

---

## 5. Lazy-loading / copy-on-read designs (stream the image on first read, keep new writes local)

### Takeaway
Lazy hydration is a proven, production-grade pattern. Examples are EBS snapshot restore from S3, GKE image streaming, Fly.io's dm-clone migrations, and QEMU block-stream. A VM can start in seconds on a new host with reads falling through to the remote source, while a background copier hydrates the rest. The cost is slow first-touch reads, and a hard dependency on the source until hydration completes. This solves placement and migration (moving a disk from central to laptop), not durability. Writes stay local and still need separate replication back.

### Cited Findings
- **dm-clone (Linux device mapper).**
  - Purpose: to "clone a potentially remote, high-latency, read-only, archival-type block device" into a fast local device. "The cloned device is visible/mountable immediately."
  - Background hydration "pauses ... when there is I/O in-flight".
  - "A write to a not yet hydrated region will be delayed until the corresponding region has been hydrated."
  - A discard on an unhydrated region is a hint to skip hydration.
  - The recommended region size is 4 KB (the filesystem block size).
  - `hydration_threshold` defaults to 1 region.
  - Metadata commits on every FLUSH/FUA or every second; "If power is lost you may lose some recent writes", but "The metadata should always be consistent".
  - On source read errors, "the hydration process continues indefinitely, until it succeeds".
  - — [Linux kernel docs: dm-clone](https://docs.kernel.org/admin-guide/device-mapper/dm-clone.html)
- **Fly.io migrations (2024).**
  - A new Machine boots on the target with a dm-clone device whose source is the old worker's volume, exported over iSCSI.
  - Unhydrated reads fetch over the network. Writes don't touch the network. kcopyd hydrates in the background, and the clone is converted to a linear device when done.
  - They issue DISCARD/fstrim so empty blocks are marked hydrated without copying. A typical volume is 100 GiB allocated with 5 MiB used.
  - They hit a LUKS2 header-size mismatch (4 MiB vs. 16 MiB across cryptsetup versions).
  - The post calls the approach "asymptotically as fast as stateless migration". Earlier "kill, copy, boot" was too slow, and "copy, boot, kill" lost data.
  - — [Fly.io, "Making Machines Move"](https://fly.io/blog/machine-migrations/)
- **EBS snapshot restore is lazy.**
  - "If you access data that hasn't been loaded yet, the volume immediately downloads the requested data from Amazon S3, and then continues loading the rest of the volume's data in the background."
  - Pre-reading every block ("initialization", formerly pre-warming) avoids this. A configurable volume initialization rate (MiB/s) now exists.
  - Fast Snapshot Restore (FSR) eliminates the penalty using a per-snapshot-AZ credit bucket. It is billed per minute with a one-hour minimum and supports snapshots ≤16 TiB.
  - — [AWS Storage Blog](https://aws.amazon.com/blogs/storage/addressing-i-o-latency-when-restoring-amazon-ebs-volumes-from-ebs-snapshots); [AWS EBS create volume docs](https://docs.aws.amazon.com/ebs/latest/userguide/ebs-creating-volume.md); [AWS FSR announcement 2024](https://aws.amazon.com/about-aws/whats-new/2024/08/amazon-ebs-fast-snapshot-restore-six-additional-regions/)
- **GKE image streaming.**
  - GKE "uses a remote filesystem as the root filesystem" for eligible containers, while "GKE downloads the entire container image onto the local disk in the background and caches it."
  - "Raw read performance is slightly slower with image streaming" until the image is fully local.
  - In one example, end-to-end startup for a 5.4 GB Triton image dropped from 191 s to 30 s.
  - Client read-ahead and backend work in 2025 improved performance by up to ~30% (GKE ≥1.32.1-gke.1729000).
  - — [GKE docs: image streaming](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/image-streaming); [Google Cloud blog: introducing image streaming](https://cloud.google.com/blog/products/containers-kubernetes/introducing-container-image-streaming-in-gke); [Google Cloud blog: improving image streaming (2025)](https://cloud.google.com/blog/products/containers-kubernetes/improving-gke-container-image-streaming-for-faster-app-startup); [Google Cloud blog: cold-start tips](https://cloud.google.com/blog/products/containers-kubernetes/tips-and-tricks-to-reduce-cold-start-latency-on-gke)
- **QEMU block-stream.** It does a "Live copy of data from backing files into overlay files". The guest runs on a local overlay whose backing file can be remote, and QEMU then drops the backing link. Progress is visible via `query-block-jobs`. — [QEMU docs: live block operations](https://qemu.googlesource.com/qemu/+/refs/tags/v8.0.5/docs/interop/live-block-operations.rst)

### Inferences
- **Fit to our product.**
  - dm-clone (local SSD file or LV as destination, central iSCSI/NBD export as source) is the Linux-native way to start a VPS on a laptop before its disk is local.
  - The QEMU qcow2-overlay plus block-stream is the alternative if QEMU is used. Firecracker and Cloud Hypervisor take raw block devices, so dm-clone underneath them is natural.
- **Behaviour on a 20-80 ms link.** Each first-touch read miss costs one RTT. Boot will be noticeably slower until hot blocks hydrate. Prefetching the known boot set (record-and-replay the first-boot block trace) and trimming unused blocks, as Fly does, mitigate this.
- **Laptop death mid-hydration.** Nothing central is lost, because the source is read-only and authoritative. Only new local writes are at risk, and that is the replication problem in §4.
- **Central link loss mid-hydration.** dm-clone retries hydration indefinitely, so guest reads of unhydrated blocks will block. This is the same hang-vs-error trade-off as §3.
- **Combined pipeline (inference).** central image → dm-clone lazy hydrate onto laptop SSD → guest writes land locally → an ordered write log is shipped asynchronously back to central (LSVD-like). When the laptop dies, central holds the last consistent shipped epoch, and a new laptop dm-clones from that.

### Gaps
- I did not find documentation for QEMU's `copy-on-read` filter driver specifically. Only block-stream was confirmed.
- I found no measured boot-time numbers for dm-clone over a WAN.

---

## 6. Filesystem consistency when the network disk disappears mid-write; how ext4/xfs journaling + flush/FUA protect it

### Takeaway
Journaling filesystems stay consistent across a crash as long as the block device honours write ordering through FLUSH and FUA. That holds on the device directly, and on any cache that preserves barrier order (dm-clone and dm-cache metadata, LSVD). A plain write-back cache whose dirty blocks are lost breaks this, because the backing device sees later blocks without earlier ones. When the remote device returns I/O errors, ext4 typically aborts the journal and remounts read-only (`errors=remount-ro`). The VM keeps running but cannot write until it is rebooted and fsck'd.

### Cited Findings
- **ext4 on I/O errors.**
  - Behaviour is set by `errors=continue|remount-ro|panic`; the default is stored in the superblock and changeable via tune2fs.
  - A typical sequence is: JBD2 detects I/O errors while flushing file data, aborts the journal, then "Remounting filesystem read-only".
  - A plain I/O error triggers ext4_error only if the returned data is corrupted enough to trip checks.
  - `data_err=abort` aborts the journal on a file-data write error in ordered mode; the default `data_err=ignore` just logs.
  - A 2025 patch series reworked errors=remount-ro shutdown handling.
  - — [Launchpad bug 438379](https://bugs.launchpad.net/bugs/438379); [kernel bugzilla 14602](https://bugzilla.kernel.org/show_bug.cgi?id=14602); [ext4 data_err=abort commit](https://gitlab.collabora.com/martyn/linux/-/commit/5bf5683a33f3584da6eced480967c4f7e11515a8.patch); [LKML 2025 ext4 errors=remount-ro patch](https://lkml.iu.edu/hypermail/linux/kernel/2501.2/01719.html)
  - An AWS re:Post answer for EBS I/O errors suggested errors=continue as an alternative. That trades away the read-only protection. — [AWS re:Post: EBS volume I/O error](https://repost.aws/questions/QUGqXF7BcOQKCopHJcnnDrRA/ebs-volume-i-o-error)
- **Order preservation is the key property.**
  - dm-clone and dm-cache commit metadata on each FLUSH/FUA and claim "metadata should always be consistent in spite of any crash", losing only "some recent writes". — [dm-clone docs](https://docs.kernel.org/admin-guide/device-mapper/dm-clone.html); [dm-cache docs](https://docs.kernel.org/admin-guide/device-mapper/cache.html)
  - bcache "doesn't return writes as completed until they're on stable storage". If the cache is lost with dirty data, though, the backing device "has likely been corrupted". — [bcache docs](https://docs.kernel.org/admin-guide/bcache.html)
  - LSVD's design goal is exactly to keep cache and backend "order-preserving" so the backend is crash-consistent. — [LSVD / Red Hat Research](https://research.redhat.com/blog/article/translation-layers-for-the-cloud-speeding-storage-performance)
  - SRD reorders I/O on the wire but enforces "barriers ... at the client before sending". — [All Things Distributed](https://www.allthingsdistributed.com/2024/08/continuous-reinvention-a-brief-history-of-block-storage-at-aws.html)
- **dm-writecache honours FLUSH.** In SSD mode, data is committed on FLUSH, or autocommitted after 65536 blocks or 1000 ms. — [dm-writecache docs](https://docs.kernel.org/admin-guide/device-mapper/writecache.html)

### Inferences
- **The central image's guarantee should be "a prefix of the guest's write stream cut at a FLUSH boundary".** If our replication agent ships writes in order, grouped by guest FLUSH epochs, and the central store applies an epoch only when it is complete, then the central image after laptop death is equivalent to a power cut at that point. ext4/xfs journal replay then makes it mountable and consistent. Applications with correct fsync usage, such as databases, lose only transactions committed after the last shipped epoch.
- **Never let the guest see a torn central image.** Anything that writes back dirty blocks out of order (bcache/dm-cache writeback flushing by LRU or heat) cannot provide that guarantee. Do not use them as the replication mechanism.
- **Split-brain risk.** If a "dead" laptop comes back and keeps writing after the central store has failed over, the image forks. Use epoch numbers and leases, and reject writes from a stale epoch. This is the Physalia lesson from §2.
- **Prefer hang-then-fence over erroring the guest.** If the guest's disk is local, central link loss only grows the replication lag and never surfaces as guest I/O errors. That avoids the ext4 remount-ro scenario entirely. Our agent should block guest writes (back-pressure) only when the RPO cap is reached.

### Gaps
- I did not retrieve kernel documentation explicitly describing ext4/xfs FLUSH/FUA (formerly "barrier") requirements. The claim that journaling depends on them is standard knowledge but uncited here.
- I found no source on xfs-specific behaviour on remote I/O errors (xfs shuts down the filesystem, from general knowledge). This is not verified in this pass.
- I found no published post-mortems of laptop- or edge-hosted VMs with remote disks.
