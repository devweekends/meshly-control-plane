# Block-level disk replication and snapshot-shipping tools for laptop-hosted VM disks

Scenario under evaluation: VM runs on a volunteer laptop/home server (behind NAT, 10-50 Mbps upload, 20-80 ms RTT to the central site, can vanish at any moment, possibly WSL2). The authoritative disk copy should live centrally. Goal: local-disk write speed on the laptop plus zero or small bounded data loss.

Research note: about 18 tool calls; several areas (Btrfs, sanoid/syncoid, LINSTOR/Piraeus specifics, Cloud Hypervisor source) were not verified against primary sources and are flagged in Gaps.

## DRBD 9 (protocols A/B/C, DRBD Proxy, resync, split-brain, WSL2, LINSTOR)

### Takeaway
DRBD protocol C (synchronous) gives zero data loss but adds at least one full WAN round trip (20-80 ms) to every write that has to reach stable storage. That rules out "local-disk speed". Protocol A acknowledges writes locally and is the long-distance mode, but on its own it only buffers as much as the TCP send buffer holds. LINBIT's closed-source, paid DRBD Proxy is what makes protocol A work over a WAN: it buffers and compresses with zstd. Disconnect and resync work through a dirty bitmap, but a resync target is inconsistent until the resync finishes. Nobody has documented running DRBD on WSL2.

### Cited Findings
- Protocol A: a write "is considered completed as soon as the local disk write has finished". Data can be lost on forced failover. Protocol B: completed once the local write has happened and "the replication packet has reached the peer node". Protocol C: completed "only after both the local and the remote disk write(s) have been confirmed". — [DRBD 9.0 User Guide §2.3](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- The user guide says the protocol choice affects "protection and latency", and that throughput "is largely independent of the replication protocol selected". The fetched portion gave no specific latency figure. — [DRBD 9.0 User Guide §2.3](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- "DRBD Proxy is one of the few parts of the DRBD product family that is not published under an open source license". You get evaluations through LINBIT sales. DRBD itself (kernel module) is GPL. — [DRBD 9.0 User Guide §2.18](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/); proxy closed-source also stated in [LINBIT KB: when to use DRBD Proxy](https://kb.linbit.com/drbd/drbd-proxy/drbd-proxy-when-to-use/)
- DRBD Proxy "will place changed data from the DRBD device on the primary node into its buffers" and drains them as fast as the link allows. It is a userland process meant to pair with protocol A for high-latency links. — [DRBD User Guide §2.18](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/); [drbd-user list 2008](https://lists.linbit.com/pipermail/drbd-user/2008-August/010061.html)
- The default Proxy buffer is 32 MB. In a LINBIT demo it was raised to 100 MB to remove a bottleneck on a 40 Mb/s link. — [LINBIT blog: LINSTOR & DRBD Proxy DR demo](https://linbit.com/blog/demo-extending-linstor-managed-drbd-volume-linbit-dr-node/)
- DRBD Proxy v4 supports only Zstandard compression (levels 1-22). Older versions used LZMA/LZ4. — [Introducing DRBD Proxy version 4](https://linbit.com/blog/introducing-drbd-proxy-version-4)
- DRBD Proxy does not encrypt traffic, and DRBD's TLS feature does not secure the Proxy hop. LINBIT recommends a WireGuard or similar tunnel between sites. — [LINBIT KB (via search summary)](https://kb.linbit.com/drbd/drbd-proxy/drbd-proxy-when-to-use/)
- `on-congestion pull-ahead` switches the resource to Ahead/Behind mode. Replication stops but the connection stays up, so the application is not slowed. Changed blocks are then resynced later. `congestion-fill` ranges from 0 to 10 GiB and defaults to 0 (disabled). The man page says the option is most useful with DRBD Proxy. — [drbdsetup(8) man page](https://manpages.debian.org/testing/drbd-utils/drbdsetup-8.3.8)
- LINBIT's Lars Ellenberg says pull-ahead is "really only useful when using the DRBD proxy" and should be an emergency measure. He also says cycling between Connected and Ahead/Behind and SyncSource/SyncTarget is a bad idea. — [drbd-user list 2016](https://lists.linbit.com/pipermail/drbd-user/2016-February/022140.html); [drbd-user 2017](https://lists.linbit.com/pipermail/drbd-user/2017-August/023472.html)
- Without Proxy, one working configuration set congestion-fill to about 90% of the TCP send buffer. — [drbd-user list 2016](https://lists.linbit.com/pipermail/drbd-user/2016-February/022136.html)
- Resync: "Synchronization is necessary if the replication link has been interrupted for any reason", and "DRBD does not synchronize modified blocks in the order they were originally written." — [DRBD User Guide §2.8](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- Split brain: DRBD can notify the operator automatically. Its automatic recovery policies are: discard the younger primary's changes, discard the older primary's changes, discard the primary with fewer changes, or recover gracefully if one side had no changes. LINBIT recommends manual resolution. — [DRBD User Guide §2.12](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- Searches turned up no reports of DRBD running on WSL2. The only DRBD-in-restricted-kernel results were about Talos Linux system extensions. — [search result: Talos custom kernel modules](https://oneuptime.com/blog/post/2026-03-03-include-custom-kernel-modules-via-image-factory/markdown)
- WSL2's stock Microsoft kernel can't load out-of-tree modules: `modprobe zfs` fails with "Module zfs not found". Out-of-tree modules need a custom kernel, set through `.wslconfig` `kernel=`, and module loading has to be enabled in that kernel. — [alexhaydock/zfs-on-wsl](https://github.com/alexhaydock/zfs-on-wsl); [Microsoft Q&A: enable modules in WSL2](https://learn.microsoft.com/en-us/answers/questions/1426263/how-to-enable-modules-in-wsl2)
- LINSTOR can extend a DRBD volume to a remote DR node through DRBD Proxy. LINBIT's demo does exactly this. — [LINBIT blog DR demo](https://linbit.com/blog/demo-extending-linstor-managed-drbd-volume-linbit-dr-node/)

### Inferences
- **Write latency.** Protocol C makes every write that needs a remote acknowledgment (fsync, FUA, flush) wait at least one RTT: 20-80 ms here, plus the time to transmit the data at 10-50 Mbps. A 1 MiB burst at 10 Mbps takes about 0.8 s to send. On home uplinks, a database that fsyncs often would see a 100x slowdown or worse compared with local NVMe. Protocol B's latency on this link is about the same as C's. Only protocol A keeps local-disk latency.
- **Protocol A without Proxy.** The data-loss window (RPO) is only as big as the kernel TCP send buffer plus in-flight data, typically a few MB, so RPO is near zero to sub-second. The catch is that once a burst fills the buffer, writes block. With `pull-ahead` the volume goes Ahead/Behind instead, and the central copy then stays stale until a bitmap resync finishes. LINBIT's guidance is to treat that as an emergency state, not a routine one.
- **Protocol A with Proxy.** A RAM buffer (32 MB to GBs) absorbs bursts. RPO is roughly buffer contents divided by uplink rate: 100 MB at 25 Mbps is about 32 s of unshipped data at worst. Zstd compression helps with compressible blocks. Proxy is a proprietary per-node license, which makes it a poor fit for a fleet of volunteer laptops.
- **Resync risk.** During a bitmap-based resync after a disconnect, the central secondary is inconsistent because blocks arrive out of order. If the laptop dies mid-resync, the central copy is unusable unless it was snapshotted (for example LVM or ZFS) before the resync began. DRBD has a before-resync-target handler for this, but that comes from memory and wasn't verified this session. Laptops reconnect often, so this case would be common.
- **Split brain.** If the central side promotes the volume to run the VM elsewhere and the laptop then comes back, you get split brain. The control plane must fence the laptop (refuse its reconnects as primary) and discard its changes.
- **Hosts.** DRBD needs a matching kernel module on every laptop. That means a custom WSL2 kernel plus a DRBD build per kernel version. It's feasible but adds a lot of operational load. Native Linux hosts can use DKMS packages.
- **RTO.** The central copy is a plain block device, so after promotion a VM can boot on central or another host in seconds to minutes. RTO is dominated by detection time and VM boot.

### Gaps
- No published measurement of DRBD write latency at 20-80 ms RTT was found. The latency figures above are first-principles reasoning.
- DRBD Proxy pricing and license terms aren't public. You have to contact LINBIT.
- I didn't fetch the quick-sync bitmap and activity-log sections of the user guide (sections 16.3 and 16.4). Bitmap granularity (believed to be 4 KiB per bit) is unverified.
- Building DRBD 9 against a WSL2 kernel is undocumented in public sources.

## ZFS (zvols, incremental send/receive, snapshot frequency, resumable sends, zrepl/sanoid, WSL2)

### Takeaway
Snapshot shipping with ZFS (`zfs send -i` of zvol snapshots, automated by zrepl or syncoid) is the most practical open-source way to get bounded RPO over a slow, flaky WAN. Writes always run at local speed. RPO is about snapshot interval plus transfer time, so 1 minute or more in practice. Interrupted transfers resume using receive_resume_token. The catch is that it needs ZFS on every laptop, which on WSL2 means a custom kernel.

### Cited Findings
- zrepl's periodic snapshotter takes snapshots at a fixed interval, and the docs tie that interval to RPO. A cron-style spec with an optional seconds field allows sub-minute snapshots. — [zrepl docs: snapshotting](https://zrepl.github.io/configuration/snapshotting.html)
- An incremental send needs the `@from` snapshot to exist on the receiver. The sender can use a bookmark as `from` instead of keeping the snapshot, but the receiver must still hold the snapshot. — [zrepl Overview & Terminology](https://zrepl.github.io/configuration/overview.html)
- Interrupted transfers resume by passing the receiver's `receive_resume_token` to `zfs send -t`. Resuming only works while the `@to` snapshot still exists, and an incremental resume also needs `@from` or its bookmark. — [zrepl overview](https://zrepl.github.io/configuration/overview.html); [zrepl v0.5.0 overview](https://gitea.mueller.network/extern/zrepl/raw/tag/v0.5.0/docs/configuration/overview.rst)
- If pruning removes a partially received snapshot, the interrupted replication can't be resumed. — [zrepl quickstart: backup to external disk](https://zrepl.github.io/v0.5.0/quickstart/backup_to_external_disk.html)
- ZFS on WSL2 needs a custom kernel with ZFS built in, either statically or as a module, wired up through `.wslconfig`. The alexhaydock/zfs-on-wsl project provides scripts for it, and the author wrote it up in November 2024. — [alexhaydock/zfs-on-wsl](https://github.com/alexhaydock/zfs-on-wsl); [blog.infected.systems 2024-11-24](https://blog.infected.systems/posts/2024-11-24-zfs-on-wsl/); [wsl.dev WSL2+ZFS](https://wsl.dev/wsl2-kernel-zfs)
- Microsoft's documented route for modules on a rebuilt WSL kernel is `make modules_install` then `modprobe`. — [Microsoft Q&A](https://learn.microsoft.com/en-us/answers/questions/1426263/how-to-enable-modules-in-wsl2)

### Inferences
- **Snapshot frequency.** ZFS snapshots are copy-on-write metadata operations and are essentially instant. Taking them every 10 s to 1 min is technically possible. In practice the limits are snapshot count and pruning churn, plus per-send overhead (process start, stream headers, one round trip per send/receive handshake). A 1-minute interval is a realistic floor for a fleet; 10 s works only with careful pruning (e.g. keep 10-second snapshots for 5 minutes). zrepl docs examples mostly use 10-15 minute intervals.
- **Incremental size.** An incremental is the set of blocks changed between snapshots, at recordsize/volblocksize granularity. A small volblocksize (8-16K) reduces amplification on random writes, but at a metadata cost. Raw or compressed sends (`zfs send -c` / `-w`) send the on-disk compressed blocks, so LZ4/zstd zvol compression cuts WAN bytes directly. `-w` also allows encrypted-at-rest replication where the central side never sees keys. Those flags are standard OpenZFS behaviour but weren't re-verified this session.
- **Throughput.** 10 Mbps is about 75 MB/min. A VM writing more than about 1 MB/s sustained will fall behind and RPO will grow without bound. RPO is therefore bounded only when the write rate stays below the uplink. The control plane should measure the backlog (the unsent snapshot range) and throttle or alert.
- **RPO and RTO on sudden power loss.** RPO is about the snapshot interval plus the in-flight send time, typically 1-5 minutes. The central copy is always a consistent (crash-consistent) snapshot, which is a big advantage over DRBD resync. RTO: the central zvol can be cloned and booted in seconds on a central or other host. If the laptop later returns, roll it back to the last common snapshot (`zfs rollback` / `recv -F`). This gives clean "split-brain" handling: the laptop's divergent tail is discarded.
- **Tooling.** zrepl is written in Go (MIT license), runs as a daemon with push/pull and TLS/SSH transports, and handles resume tokens, bookmarks and pruning. That makes it a natural fit for a Go team; it could be used directly or forked. sanoid/syncoid (Perl, GPL) is the simpler cron-based alternative.
- **Licensing.** OpenZFS is CDDL, so it ships out-of-tree on Linux. That's fine for self-built WSL kernels and DKMS, but it means a custom WSL kernel for every laptop.
- **Using zvols with microVMs.** Firecracker and Cloud Hypervisor can open a zvol (`/dev/zvol/...`) as a raw block device. Podman containers can use a ZFS dataset or a zvol formatted with ext4/xfs.

### Gaps
- No published benchmark of zrepl or syncoid at 1-minute or 10-second intervals over residential links was found.
- No measurements of zvol incremental sizes for typical VM workloads were found.
- The sanoid/syncoid docs weren't fetched this session.

## Btrfs send/receive

### Takeaway
Btrfs send/receive is conceptually the same as ZFS incremental send: read-only subvolume snapshots, `btrfs send -p parent`. It's in-tree (GPL), which makes it easier on WSL2. But it has no resumable sends, and VM disk images on Btrfs need nodatacow, which disables snapshot-friendly behaviour. Btrfs is weaker than ZFS for this use case.

### Cited Findings
- No primary sources were fetched for Btrfs this session.

### Inferences
- Btrfs is in-tree in the Linux kernel, so the Microsoft WSL2 kernel may include it. If so, no custom kernel would be needed, which is a real operational advantage.
- Btrfs send works on subvolumes, not block devices. The VM disk would be a file (raw/qcow2) inside a subvolume. Large VM image files on CoW Btrfs fragment heavily unless `chattr +C` (nodatacow) is set. With nodatacow set, snapshots force CoW on the next write anyway, so frequent snapshots erode the benefit.
- Btrfs send has no equivalent to ZFS resume tokens (from memory, unverified). An interrupted stream must be restarted from the parent, which hurts on flaky links.

### Gaps
- Whether the current Microsoft WSL2 kernel config enables CONFIG_BTRFS_FS is unverified.
- Resumable btrfs send status (send protocol v2, 2022+) is unverified.
- No Btrfs-specific WAN replication tool (btrbk etc.) docs were fetched.

## Ceph RBD mirroring (journal vs snapshot) and suitability for small/home sites

### Takeaway
Ceph's rbd-mirror mirrors between two Ceph clusters. Each laptop would have to run a Ceph cluster (MON, MGR, OSD), which is far too heavy and wrong-shaped for single laptops. Journal mode roughly doubles write latency. Snapshot mode gives RPO equal to the schedule interval (minutes) and has reported stalls under high latency. Ceph is a candidate for the central store, not for the laptop side.

### Cited Findings
- Journal-based mirroring uses the RBD journaling feature for point-in-time, crash-consistent replication. Every write goes to the journal before the image. "expect write latencies to nearly double while using the RBD journaling image feature." — [Ceph docs: RBD Mirroring](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Snapshot-based mirroring copies the differences between periodic or manual mirror-snapshots. A full delta must sync before failover, and partially applied deltas are rolled back. Intervals can be given with `w/d/h/m` suffixes; the docs state no minimum. Snapshot mirroring needs Octopus or later; journal mirroring needs Jewel or later. — [Ceph docs: RBD Mirroring](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- Each rbd-mirror daemon "must be able to connect to both the local and remote Ceph clusters simultaneously." For latency, the docs only say bandwidth must be "sufficient". — [Ceph docs: RBD Mirroring](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)
- KRBD (the kernel RBD client) does not support journal-based mirroring. — [Proxmox wiki: Ceph RBD Mirroring](https://pve.proxmox.com/wiki/Ceph_RBD_Mirroring)
- A Ceph Days NYC 2024 talk reported that snapshot mirroring could hang under high latency. rbd-mirror's attempts to remove old snapshots stalled when it couldn't get the exclusive lock. The talk also cites journal mode as about 2x write latency. — [Ceph Days NYC 2024 slides: Making RBD snapshot based mirroring robust](https://wip-cds-teuth.ceph.io/assets/pdfs/events/2024/ceph-days-nyc/Making%20RBD%20snapshot%20based%20mirroring%20robust%20for%20disaster%20recovery.pdf)
- Ceph stretch clusters (synchronous across sites) need consistent, low-jitter latency between OSD sites. Only the tiebreaker site can tolerate up to 100 ms RTT. — [Ceph blog: Stretch Clusters Part 2 (2025)](https://www.ceph.io/en/news/blog/2025/stretch-cluuuuuuuuusters-part2/)

### Inferences
- A per-laptop Ceph cluster can't be justified: it needs at least one MON, MGR and OSD, several GB of RAM, and a dedicated disk or partition. Stretching one central cluster out to laptops as OSDs would put the 20-80 ms RTT into every replicated write, and a vanishing OSD would trigger cluster-wide recovery and backfill.
- Ceph RBD still makes sense as the central authoritative store that laptops ship into via ZFS, DRBD or custom deltas, or that a recovered VM boots from.

### Gaps
- The minimum supported mirror-snapshot schedule interval isn't documented. Whether `1m` is supported or practical is unknown.

## Longhorn, OpenEBS Mayastor, LINSTOR/Piraeus (Kubernetes-native replicated storage)

### Takeaway
All three replicate synchronously by default and assume a LAN. Longhorn's write latency equals that of its slowest replica, so a WAN replica turns every write into a WAN round trip. Mayastor needs hugepages, dedicated cores and NVMe-oF kernel modules, which is too heavy for laptops. LINSTOR/Piraeus inherits DRBD's protocol options, so asynchronous long-distance replication there again points to the proprietary DRBD Proxy. None of them is a good fit for laptop-to-central replication.

### Cited Findings
- Longhorn: "the latency of a write is currently always determined by the slowest replica". The engine waits for every replica, and a maintainer confirmed it uses synchronous I/O between replicas. A user asked for asynchronous multi-zone volumes. — [Longhorn issue #13776](https://github.com/longhorn/longhorn/issues/13776); [Longhorn discussion #3593: Asynchronous multi-zone volumes](https://github.com/longhorn/longhorn/discussions/3593)
- There is an open proposal for optional 2-of-3 early acknowledgment for V1 engine writes. It's a request, not a shipped feature. — [Longhorn issue #13776](https://github.com/longhorn/longhorn/issues/13776)
- Longhorn v1.0 (2020) added about 400-500 µs on top of native disk latency of roughly 100 µs, on a LAN. — [Longhorn performance report Aug 2020](https://longhorn.io/blog/performance-scalability-report-aug-2020/)
- Longhorn has iSCSI and engine-to-replica timeouts, and their tuning has been a known issue. — [Longhorn issue #4491](https://github.com/longhorn/longhorn/issues/4491)
- Mayastor needs about 2 GiB of 2 MiB hugepages per node and the `nvme_tcp`/`nvme_fabrics` kernel modules on every host, and dedicates CPU cores to storage I/O (SPDK). Third-party guides suggest a 10 Gbps network and give conflicting core counts. — [MicroK8s Mayastor addon docs](https://canonical.com/microk8s/docs/addon-mayastor?format=md); [stackharbor guide](https://stackharbor.com/en/knowledge-base/openebs-mayastor-nvmeof-deploy/); [oneuptime guide 2026](https://oneuptime.com/blog/post/2026-01-30-openebs-mayastor/markdown)
- For comparison, other synchronous stretched storage systems put a hard limit around 5 ms RTT between data sites: Windows Storage Replica at 5 ms and vSAN stretched clusters at 5 ms. — [Microsoft Learn: stretch clusters](https://learn.microsoft.com/en-us/training/modules/implement-windows-server-failover-cluster/6-implement-stretch-clusters); [VMware vSAN network design guide](https://docs.vmware.com/en/VMware-vSphere/8.0/vsan-network-design-guide/GUID-F3401655-6EFA-477B-B072-E8F001B50BCC.html)

### Inferences
- The industry consensus is that synchronous block replication needs an RTT of 5 ms or less. 20-80 ms home links are 4-16x past that.
- Longhorn does have DR volumes and backups to S3, which are periodic and snapshot-based, so RPO is minutes to hours. Functionally that is the ZFS-shipping model with more overhead.
- All three need Kubernetes on each node. Running k8s plus a storage engine on every volunteer laptop is far more footprint than ZFS + zrepl or a custom Go agent.

### Gaps
- No official Longhorn statement of a maximum supported inter-node latency was found.
- Official Mayastor resource requirements weren't fetched (third-party sources conflict).
- Piraeus/LINSTOR-specific WAN docs weren't fetched beyond the LINBIT DR demo.

## Linux CBT: dm-era, dm-clone, dm-thin; QEMU dirty bitmaps; Firecracker/Cloud Hypervisor

### Takeaway
Linux has building blocks for changed-block tracking. dm-era records which blocks were written per era and is crash-safe. dm-thin offers cheap snapshots, and diffs between thin snapshots can be computed from metadata. dm-clone hydrates a device from a remote source, which is how Fly does live volume migration. QEMU has mature dirty bitmaps and incremental backup. Firecracker has no upstream disk dirty tracking (only memory dirty pages), and nothing found shows Cloud Hypervisor has it either. A custom Go agent on dm-era or dm-thin could ship deltas without ZFS, but you would be building your own zrepl.

### Cited Findings
- dm-era "keeps track of which blocks were written within a user defined period of time called an 'era'". The block size is configurable. You advance eras with a `checkpoint` message. Userspace reads a stable view through `take_metadata_snap`/`drop_metadata_snap`. Backup software is a named use case. Metadata is written before the first write to a block, so it tolerates crashes such as power failure. Memory use is about 4 bytes per block. — [Linux kernel docs: dm-era](https://docs.kernel.org/admin-guide/device-mapper/era.html)
- dm-era has no direct "query changed blocks" command. You take a metadata snapshot and check each block's era; thin-provisioning-tools (era_invalidate) provides the userland tooling. — [Linux kernel docs: dm-era](https://docs.kernel.org/admin-guide/device-mapper/era.html)
- QEMU dirty bitmaps: "each '1' bit in the vector indicates a modified ('dirty') segment". Default granularity is the cluster size clamped to 4-64 KiB (64 KiB for qcow2). Bitmaps persist only in qcow2. With raw images "any changes to the bitmap will be discarded upon exit". — [QEMU docs: Dirty Bitmaps and Incremental Backup](https://www.qemu.org/docs/master/interop/bitmaps.html)
- Incremental backups use `blockdev-backup` with `sync: "incremental"` plus a bitmap, started atomically with the bitmap in a transaction. On success the bitmap resets, and writes made during the backup are merged back. — [QEMU docs: bitmaps](https://www.qemu.org/docs/master/interop/bitmaps.html)
- After an unclean QEMU shutdown, a persistent bitmap loads as `+inconsistent`. It can only be removed, and no further incrementals can come from that chain, so a new full backup is needed. — [QEMU docs: bitmaps](https://www.qemu.org/docs/master/interop/bitmaps.html)
- libvirt documents its incremental-backup integration on top of QEMU block dirty bitmaps. — [libvirt kbase: incremental-backup internals](https://sources.debian.org/src/libvirt/11.9.0-2/docs/kbase/internals/incremental-backup.rst)
- Firecracker upstream has `track_dirty_pages` for incremental memory snapshots only. Its virtio-block device uses raw images with no disk dirty tracking, so a disk snapshot means copying the whole file. Block-level dirty bitmaps exist only in forks or unmerged PRs (Tensorlake's CoW overlay with 4 KiB dirty tracking; superserve-ai PR #5). — [Firecracker CHANGELOG](https://cocalc.com/github/aos/firecracker/blob/main/CHANGELOG.md); [Tensorlake blog](https://tensorlake.ai/blog/firecracker-disk-snapshots-o-changed-bytes); [superserve-ai/firecracker PR #5](https://github.com/superserve-ai/firecracker/pull/5)
- Cloud Hypervisor has VM snapshot/restore through its HTTP API. No source found says it does disk dirty-block tracking. — [wrenn-releases commit referencing CH snapshot API](https://git.omukk.dev/tksadik92/wrenn-releases/commits/commit/dd8a94043190125aeba6a0a045fab4b4ee68a863/internal/vm/manager.go)
- Fly uses dm-clone to migrate volumes. The new host's device reads unhydrated blocks over the network from the source volume while a metadata bitmap tracks copied regions and kcopyd hydrates in the background. Writes go to the new local volume. — [Fly.io blog: Making Machines Move](https://fly.io/blog/machine-migrations/)

### Inferences
- **Hypervisor-agnostic CBT.** The robust option is to track changes below the hypervisor in the host block layer: a dm-era or dm-thin device, a ZFS zvol, or a DRBD device. Firecracker and Cloud Hypervisor then just see a raw block device. That avoids depending on hypervisor dirty bitmaps, which these VMMs lack.
- **dm-era plus dm-thin as a do-it-yourself pipeline.** Snapshot a dm-thin volume, `checkpoint` dm-era, read changed blocks from the snapshot, and ship them with a Go agent: resumable chunks over HTTP/QUIC, zstd, checksums. Central applies them to its copy and then snapshots. This is essentially ZFS send rebuilt by hand, with in-tree kernel modules (likely available or enableable in WSL2 kernels, but unverified). The main cost is engineering effort to get correctness (crash consistency, ordering) right.
- **dm-clone for recovery.** dm-clone is the right primitive for fast RTO in the reverse direction. A new laptop (or the returning one) can boot the VM immediately against the central copy over iSCSI or NBD and hydrate locally in the background. RTO drops to seconds regardless of disk size. Fly found NBD kernel threads hung during network disruptions and switched to iSCSI.
- **QEMU.** If QEMU were used instead of microVMs, qcow2 persistent bitmaps give CBT for free. But an unclean shutdown, which is the laptop-vanishes case, invalidates the bitmap and forces a full resync. That is a poor match for hosts that vanish often.

### Gaps
- No primary dm-thin docs on `thin_delta` were fetched this session.
- Whether the stock Microsoft WSL2 kernel ships dm-era, dm-thin or dm-clone is unverified.
- Cloud Hypervisor's source wasn't checked for block dirty logging.

## Fly.io volumes: host-tied local NVMe, snapshots, data loss, lessons

### Takeaway
Fly chose local NVMe for speed and cost, and openly accepts that a volume lives on one host. Their snapshots are daily, kept 5 days by default, so a dead host loses up to about a day of data unless the app replicates itself (e.g. HA Postgres). Their stated future direction is log-structured virtual disks (LSVD): NVMe as a cache, with writes persisted to object storage (Tigris). That is very close to the community-cloud design under discussion.

### Cited Findings
- A volume "is a slice of an NVMe drive on the same physical server as the Machine on which it's mounted". "Each volume exists on one server in a single region." "Volumes don't have built-in replication between them." Fly recommends at least two volumes per app. — [Fly docs: Volumes overview](https://docs.fly.io/volumes/overview)
- Fly "takes daily block-level snapshots of volumes", retained 5 days by default (configurable 1-60 days). "Daily automatic snapshots may not have your latest data." If a single-copy volume's drive fails, the data is lost. — [Fly docs: Volumes overview](https://docs.fly.io/volumes/overview)
- Fly staff in forums: volumes are "persistent storage, but not durable long-term storage". You should trust them "about as much as you trust your local hard drive". If a server can't be restarted, the data is gone. Single-host failures aren't treated as platform failures. — [community.fly.io: persistent but not resilient?](https://community.fly.io/t/persistent-but-not-resilient/3477); [volumes disappeared after hardware failure](https://community.fly.io/t/volumes-disappeared-after-hardware-failure/19849); [Postgres unreachable due to irreparable damage](https://community.fly.io/t/postgres-unreachable-due-to-irreparable-damage-on-host-machine/27891)
- When hosts fail, Fly has restored volumes from the most recent daily snapshot onto another host, and recent writes were lost for volumes not in a multi-node cluster. — [community.fly.io: MAD region hardware failure](https://community.fly.io/t/mad-region-hardware-failure/25954); [How to recover data... no host/volume redundancy](https://community.fly.io/t/how-to-recover-data-and-redeploy-an-app-that-has-no-host-volume-redundancy/24918)
- From "Making Machines Move" (2024): attached NVMe means an app with a volume "is anchored to a particular worker physical". Restoring from backups loses data "no matter the backup interval". The clone operation (dm-clone plus iSCSI, after NBD proved unreliable) lets migration finish without data loss. TRIM/discard lets dm-clone skip unused blocks, which conflicted with per-volume LUKS2 encryption. An EBS-style SAN in every region was too expensive for a startup. Fly is "more interested" in LSVD (NVMe as cache, writes persisted to object storage), made practical by Tigris S3 in every region. — [Fly.io blog: Making Machines Move](https://fly.io/blog/machine-migrations/)

### Inferences
- Fly's model is "local disk, application-level replication, daily snapshots". In effect they accept up to 24 h RPO at the infrastructure layer. For a volunteer-host product, where host loss is much more frequent than in Fly's data centres, that RPO would be unacceptable. Something like ZFS/zrepl-style minute-level shipping or LSVD-style continuous log shipping is needed.
- **LSVD-style design.** Local NVMe as a write-back cache, with an append-only log of writes streamed continuously to the central or object store. This gives RPO equal to the unshipped log tail (seconds when the uplink keeps up) and fast local reads. It generalizes DRBD protocol A plus Proxy into an open design the team could build in Go (e.g. ublk or NBD userspace device). It's worth a dedicated follow-up.

### Gaps
- No Fly blog post with quantified data-loss incident statistics was found.
- An LSVD-specific Fly post or implementation details beyond the migration blog weren't fetched.

## Expected RPO/RTO summary when a laptop suddenly loses power (synthesized from findings above)

### Takeaway
Only synchronous replication (DRBD C, Longhorn, Mayastor) gives RPO = 0, and over 20-80 ms home links it destroys write latency. Every local-speed option trades that for a bounded but non-zero RPO: seconds for async log or block streaming, minutes for snapshot shipping. Only snapshot shipping guarantees a consistent central copy at all times.

### Cited Findings
- Protocol C means a single node loss shouldn't lose data. Protocol A can lose data on forced failover. — [DRBD User Guide §2.3](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)
- RBD snapshot mirroring's RPO equals the snapshot interval; journal mirroring is seconds behind but costs about 2x write latency. — [Ceph docs](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/); [oneuptime: journal vs snapshot RBD mirroring (2026)](https://oneuptime.com/blog/post/2026-03-31-rook-choose-journal-vs-snapshot-rbd-mirroring/markdown)
- Fly volumes: up to a day of loss, given daily snapshots. — [Fly docs](https://docs.fly.io/volumes/overview)

### Inferences (comparison table, first-principles estimates for a 10-50 Mbps / 20-80 ms link)

| Option | Laptop write latency | RPO on sudden power loss | Central copy consistent? | RTO (boot elsewhere) | Laptop host requirements | License |
|---|---|---|---|---|---|---|
| DRBD protocol C | +1 RTT (20-80 ms) per sync write, plus transmit time | 0 | Yes, unless mid-resync | Seconds-minutes (promote) | DRBD kmod (custom WSL2 kernel) | GPL |
| DRBD protocol A (no Proxy) | Local until the TCP buffer fills, then blocks or goes Ahead/Behind | ~sub-second normally; unbounded while Ahead/Behind | Inconsistent during resync | Seconds-minutes | DRBD kmod | GPL |
| DRBD A + DRBD Proxy | Local | Buffer / uplink (e.g. 100 MB at 25 Mbps ≈ 30 s) | Inconsistent during resync | Seconds-minutes | DRBD kmod + Proxy | GPL + proprietary Proxy |
| ZFS zvol + zrepl/syncoid | Local | Snapshot interval + in-flight send (≈1-5 min) | Always (last snapshot) | Seconds (clone + boot) | ZFS (custom WSL2 kernel) | CDDL; zrepl MIT |
| Btrfs send/receive | Local (watch CoW fragmentation) | Snapshot interval + send; no resume | Always | Seconds | In-tree (WSL2 support unverified) | GPL |
| dm-era/dm-thin + custom Go shipper | Local | Interval, or seconds if streaming | Depends on design | Seconds; dm-clone allows instant boot + background hydrate | In-tree DM targets | GPL kernel; own code |
| Ceph rbd-mirror | Journal ~2x latency; snapshot local | Journal ~seconds; snapshot = interval | Yes | Minutes | Full Ceph cluster per site, not viable | LGPL |
| Longhorn / Mayastor / LINSTOR sync | Slowest-replica = WAN RTT | 0 | Yes | Seconds-minutes | k8s + engine (Mayastor: hugepages, SPDK) | Apache / GPL |
| Fly-style (local + daily snapshot) | Local | ≤ 24 h | Yes (snapshot) | Minutes-hours | None | n/a |

- RTO also includes failure detection: heartbeats from a NATed laptop mean tens of seconds. It also includes the time to boot the VM on a central or replacement host. Boot can be instant using a central copy plus dm-clone/iSCSI hydration on the new host.
- With any async scheme, RPO is bounded only while the VM's sustained write rate stays under the uplink, roughly 1.2-6 MB/s for 10-50 Mbps. The product needs per-VM write-rate limits or backlog-based throttling to make an RPO SLA meaningful.

### Gaps
- None of the RPO/RTO figures above come from measured benchmarks on residential links. They are derived from protocol semantics and should be validated with a prototype (e.g. tc netem at 50 ms RTT and 10 Mbps).
