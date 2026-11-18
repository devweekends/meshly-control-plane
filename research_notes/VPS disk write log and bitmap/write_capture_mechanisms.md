# Capturing every write to a VPS disk on Linux (continuous write log) — mechanisms, hazards, viability on WSL2 6.18 and stock distro kernels

Status: COMPLETE (2026-11-17). Some findings come from search-result summaries rather than full page reads; these are marked "per search summary".

Context from the task brief (Meshly's own measurements, not external sources):
- Each VPS = Podman system container on an ext4 disk image file (10-40 GB) on a loop device, image kept in an XFS reflink store. Every 60 s: FIFREEZE, FICLONE (reflink), thaw, ship changed 64 KiB blocks (RPO ~1 min).
- WSL2 kernel 6.18.33.2-microsoft-standard-WSL2: NBD =m available; ublk NOT available; DRBD, dm-era, dm-clone, dm-log-writes, dm-writecache NOT available; dm-snapshot, dm-thin, dm-mirror, dm-flakey, dm-delay, md raid1, FUSE, io_uring, TCM_USER2 (target_core_user), vhost available.
- Meshly fio (direct=1, 4 GB image): minimal Go NBD server (socketpair, goroutine/request, buffered pwrite, fdatasync on FLUSH) vs loop: rand 4k write 41k vs 25k IOPS; seq 1M write 492 vs 59 MB/s; rand 4k read 50k vs 42k IOPS; fsync p50 0.85 ms vs 4.6 ms.

## 1. NBD with a userspace server on the same host: deadlock, PR_SET_IO_FLUSHER, mlockall, crash/hang behaviour, dead_conn_timeout and reconnect

### Takeaway
A same-host userspace NBD server is used in production, but there is a real, long-debated memory-pressure deadlock risk. The known mitigations are: preallocate + mlock the server's memory, and set PR_SET_IO_FLUSHER (Linux 5.6+, needs CAP_SYS_RESOURCE). What happens when the server dies or hangs depends on the timeouts. With the netlink interface and dead_conn_timeout set, the kernel holds I/O and a new server process can reattach to the same /dev/nbdX (NBD_CMD_RECONFIGURE) without unmounting. With timeout 0 a hung server means I/O blocks forever ("Possible stuck request"). Once the kernel does return I/O errors, ext4 reacts per its errors= policy (read-only remount by default; see below).

### Cited Findings
**Deadlock mechanism and real-world reports**
- Mechanism as stated on the NBD list (2011): the kernel cannot free memory until the nbd server writes out dirty pages, and the nbd server cannot write out dirty pages without first allocating memory — [Debian nbd list, "Deadlock Issues with Local NBD Server", Sep 2011](https://lists.debian.org/nbd/2011/09/msg00113.html) (thread also at [msg00108](https://lists.debian.org/nbd/2011/09/msg00108.html), [msg00115](https://lists.debian.org/nbd/2011/09/msg00115.html), [msg00119](https://lists.debian.org/nbd/2011/09/msg00119.html)).
- Disagreement on scope: a 2006 qemu-devel analysis said it deadlocks only when *swapping* to an NBD device served from the same machine; the 2011 NBD maintainer said filesystems on NBD can deadlock too, and a 2006 reply noted non-O_SYNC writes can trigger it — [qemu-devel Dec 2006](https://lists.gnu.org/archive/html/qemu-devel/2006-12/msg00137.html); [Debian nbd list 2011](https://lists.debian.org/nbd/2011/09/msg00113.html).
- Production report (Feb 2019): CloudBD runs a modified nbdkit ("cbdkit") in production with kernel nbd as a loopback device; they hit kernel deadlocks from memory pressure and worked around them by preallocating and mlocking server and plugin memory — [Debian nbd list, Feb 2019](https://lists.debian.org/nbd/2019/02/msg00005.html) (part of the LKML thread "nbd, nbdkit, loopback mounts and memory management", [LKML mirror](https://lkml.indiana.edu/hypermail/linux/kernel/1902.1/09834.html)).
- NBD maintainer Wouter Verhelst (2019) said he had not been able to deadlock a reasonably recent machine with NBD — [LKML thread 2019](https://lkml.iu.edu/hypermail/linux/kernel/1903.1/03605.html) (per search summary; not read in full).
- For iSCSI, the analogous setup is treated as unsupported: "iscsi initiator and target on the same host must be considered unsupported" — [lore thread "deadlocks when the target server runs as initiator to itself"](https://lore.kernel.org/all/CAFL455m0amBULArG5dNHrrGKJ8Jg4n3SdnvzOavz4=i2FUR5Sg@mail.gmail.com/T/) (per search summary).

**PR_SET_IO_FLUSHER**
- Added in Linux 5.6. Setting state=1 puts the caller in the IO_FLUSHER state, which gives it "special treatment to make progress when allocating memory"; 0 clears it. Requires CAP_SYS_RESOURCE. Intended for "a user process involved in the block layer or filesystem I/O path" that may allocate memory while handling I/O; examples given: FUSE daemons, SCSI device emulation daemons, multipath path-recovery daemons. Inherited by fork(2) children and preserved across execve(2) — [man7: PR_SET_IO_FLUSHER(2const)](https://man7.org/linux/man-pages/man2/PR_SET_IO_FLUSHER.2const.html).

**Server crash / reconnect without unmount (netlink interface)**
- Commit 560bc4b3 "nbd: handle dead connections" (Josef Bacik, April 2017, part of the netlink series that landed in Linux 4.12): adds dead_conn_timeout + NBD_ATTR_DEAD_CONN_TIMEOUT; author's test: "take down the nbd server for less than the dead connection timeout and bring it back up, and everything resumed gracefully"; without a timeout set, wait_for_reconnect returns at once (I/O fails) — [commit 560bc4b3](https://lab.nexedi.cn/kirr/linux/-/commit/560bc4b39952ed77cdb0000992e9415b0ee89edb); [NBD list posting](https://lists.debian.org/nbd/2017/04/msg00027.html).
- Commit b7aa3d39 "nbd: add a reconfigure netlink command" (2017): NBD_CMD_RECONFIGURE lets userspace "reconnect dead connections to existing block" devices; timeout can be changed on the fly; most other changes need disconnect + reconnect; adding *new* connections is not supported this way — [commit b7aa3d39 (mirror in microsoft/WSL2-Linux-Kernel)](https://source-hub.etos-pro.ru/microsoft/WSL2-Linux-Kernel/commit/b7aa3d39385dc2d95899f9e379623fef446a2acd).
- Nov 2017 fixes, tagged for stable: "don't start req until after the dead connection logic" (6a468d59) so the per-request timer doesn't fire while waiting; and the wait made uninterruptible because a signal or a killed application would otherwise bring down the whole device — [NBD list, Nov 2017](https://lists.debian.org/nbd/2017/11/msg00010.html).
- 2019: with one connection that has died, userspace calls nbd_genl_reconfigure within dead_conn_timeout and the I/O is resubmitted; Bacik: commands time out and are resubmitted over live sockets — [LKML May 2019](https://lkml.iu.edu/hypermail/linux/kernel/1905.3/03513.html).
- July 2026 (proposal, not confirmed merged): "nbd: replace wait_for_reconnect with non-blocking retry" — blocking for the full dead_conn_timeout caused hung-task warnings during queue quiesce; replaced by a non-blocking nbd_reconnect_possible() check with a dead_conn_start timestamp; successful reconnect reruns the hardware queues — [NBD list Jul 2026](https://lists.debian.org/nbd/2026/07/msg00005.html); [LKML 2607.2](https://lkml.iu.edu/2607.2/05773.html).

**Server hang / timeouts**
- 2022 libguestfs thread: with nbdkit the kernel logged "Possible stuck request" (after ~30 s pending) and `zfs snapshot` hung; the nbd timeout was 0; Josef Bacik: the server wasn't answering fast enough and, with no timeout set, the request waits until the device is disconnected; Rich Jones suggested setting a timeout (`nbd-client -t`, NBD_SET_TIMEOUT) — [libguestfs list, May 2022](https://listman.redhat.com/archives/libguestfs/2022-May/028858.html); [lore copy](https://lore.kernel.org/all/20220515180525.GF8021@redhat.com/).
- A later patch states that with timeout 0 a closed/dead socket can cause a *permanent* I/O hang; fix makes the timeout handler check for a dead socket and requeue so the request fails under the normal policy — [syzbot patch](https://ci.syzbot.org/patches/bb481486-c3dd-4e7d-b689-c41948e7e09f) (per search summary; which kernel carries it not verified).

### Inferences
- For Meshly's Go server: call prctl(PR_SET_IO_FLUSHER, 1) at start (agent must hold CAP_SYS_RESOURCE; WSL2 6.18 is far above 5.6), mlockall(MCL_CURRENT|MCL_FUTURE), pre-allocate request buffers (sync.Pool sized at start), and keep GOGC/GOMEMLIMIT from growing the heap under load. Go's runtime allocates lazily and the GC can need fresh pages exactly under pressure, which is the deadlock trigger; mlockall + a memory limit reduce but do not remove it.
- Run the server as a separate small process (not inside the main agent), configured via netlink with dead_conn_timeout (e.g. 30-120 s) and a non-zero per-request timeout, so a crash means "I/O pauses, supervisor restarts server, server re-attaches with NBD_CMD_RECONFIGURE" instead of EIO into ext4.
- The dirty page cache of the ext4-on-NBD is the main "memory the server must free"; keeping vm.dirty_bytes small for that device (or per-bdi limits via /sys/class/bdi/<dev>/max_ratio or strict_limit) caps how much writeback depends on the server.

### Gaps
- Could not read the 2019 LKML thread in full (lore.kernel.org returned 403); quotes from it are from search summaries.
- Exact internal flags set by PR_SET_IO_FLUSHER (believed PF_MEMALLOC_NOIO + PF_LOCAL_THROTTLE) — the man page does not say; see later note if found.
- No source found yet for which kernel first carries the timeout-0 dead-socket hang fix.

## 2. md RAID1 --write-mostly / --write-behind + write-intent bitmap as an async mirror (local leg + NBD leg)

### Takeaway
md RAID1 can run one leg "write-mostly" with writes to it done in the background, up to a backlog limit, after which writes turn synchronous. A write-intent bitmap tracks dirty chunks; on a degraded array the bits are not cleared, so a returning leg only needs the dirty chunks resynced. This makes "local loop leg + NBD leg to our own server" a real option on WSL2 (md raid1 + NBD are both available). Its big plus: if the userspace server dies, md just fails that leg and the VPS keeps running on the local leg (no EIO into ext4).

### Cited Findings
- `writemostly` device flag: the device "will only be subject to read requests if there are no other options"; it "applies only to raid1 arrays" — [kernel docs, md admin guide](https://docs.kernel.org/admin-guide/md.html).
- Write-behind: "When write-mostly devices are active in a RAID1, write requests to those devices proceed in the background - the filesystem (or other user of the device) does not have to wait for them." `bitmap/backlog` "sets a limit on the number of concurrent background writes. If there are more than this, new writes will by [sic] synchronous." — [kernel docs, md](https://docs.kernel.org/admin-guide/md.html).
- Write-intent bitmap: `bitmap/chunksize` = size covered by one bit (for RAID1 the sync and write-intent chunk "come to the same thing"); bits are cleared "between 2 and 3 times `time_base`" after their blocks are known to be in sync; `bitmap/can_clear` is set to false automatically "when a write happens on a degraded array, or when the array becomes degraded during a write" — so dirty bits accumulate while a leg is missing — [kernel docs, md](https://docs.kernel.org/admin-guide/md.html).
- Two bitmap implementations are now documented: `bitmap` ("The default internal bitmap") and `llbitmap` ("The lockless internal bitmap", with a `daemon_sleep` knob = seconds between runs that clear dirty bits) — [kernel docs, md](https://docs.kernel.org/admin-guide/md.html).
- Failure states: `faulty` = "kicked from active use due to a detected fault"; `blocked` = failed but not yet acknowledged by the metadata handler, and writes that would go to it "are blocked" until cleared — [kernel docs, md](https://docs.kernel.org/admin-guide/md.html).

### Inferences
- Design that falls out of this: md RAID1 = [loop on the image (local, primary)] + [NBD to Meshly's userspace logger (write-mostly, write-behind)]. The logger sees every write in order of completion, ships it, and acks. If the logger is slow, only the backlog fills (then writes become synchronous = VPS slows down). If the logger dies or times out, md marks the NBD leg faulty, the VPS continues, and the bitmap remembers dirty chunks; re-adding the leg resyncs only those chunks (which the logger then sees as ordinary writes). This removes the "server crash = EIO/read-only ext4" risk of a pure-NBD design.
- For this leg the NBD timeouts should be the opposite of the pure-NBD case: a short per-request timeout and no long dead_conn_timeout, so md fails the leg quickly instead of stalling the VPS.
- The memory-pressure deadlock risk is reduced but not gone: once backlog is full, writes wait on the NBD leg until its timeout fails it.
- A degraded RAID1 with an internal bitmap is also a crude changed-block tracker (bits for written chunks stay set while the second leg is "missing"); granularity = bitmap chunk size. Speculative; not tested.

### Gaps
- mdadm(8) details (`--write-behind` default outstanding writes, requirement that a bitmap exists, `--bitmap-chunk` defaults, `failfast`) were not fetched in this session. The kernel md page does not mention failfast or slow-but-alive members.
- Found no recent production write-ups of md RAID1 + NBD write-behind as a replication method (it is an old pattern; DRBD replaced it in most deployments). Not verified in this session.
- Whether write-behind preserves write ordering on the NBD leg relative to flushes/FUA (important for crash consistency of the remote copy) was not established.

## 3. TCMU (target_core_user) and FUSE-backed loop as alternatives

### Takeaway
TCMU gives a userspace SCSI backstore, but to get a local block device you also need a LIO fabric (tcm_loop is the local one; iSCSI-to-self is considered unsupported). Its data path has known serialization and copy overheads, so it is unlikely to beat the NBD numbers Meshly measured. FUSE-backed loop: no strong sources found (see Gaps).

### Cited Findings
- tcm_loop is the local fabric used to expose TCMU devices; vendor docs (Alibaba Cloud Linux) say default tcm_loop parameters "may not deliver optimal I/O performance" with TCMU and expose nr_hw_queues, can_queue, cmd_per_lun, sg_tablesize — [Alibaba Cloud: configure tcm_loop parameters](https://help.aliyun.com/en/alinux/user-guide/how-to-configure-tcm-loop-parameters) (per search summary).
- tcmu-runner overview (README) — [tcmu-runner README (IBM fork)](https://github.com/IBM/tcmu-runner/blob/spp10.1.5/README.md) (not read in full).
- Performance issues reported: tcmu-runner waited until all outstanding commands completed before notifying the kernel, adding latency (fixed to notify on first completion; batching still happens) — [Red Hat bug 1549698](https://bugzilla.redhat.com/show_bug.cgi?id=1549698), [bug 1560475](https://bugzilla.redhat.com/show_bug.cgi?id=1560475); gluster-block device far slower than FUSE on the same setup — [Red Hat bug 1455992](https://bugzilla.redhat.com/show_bug.cgi?id=1455992) (2017-2018, may not reflect current code).
- 2022 kernel review: "tcmu still uses the cmdr_lock to serialize all work in kernel" — [lore, 2022](https://lore.kernel.org/fe702260-2aaa-1543-b461-05218683d60e@gmail.com/); extra data copy between the TCMU data area and userspace discussed as overhead — [lore "tcmu data area double copy overhead"](https://lore.kernel.org/all/69dbd44d-d1ae-38a7-6617-617571796115@gmail.com/T/).
- Same-host iSCSI initiator + target is treated as unsupported — [lore thread](https://lore.kernel.org/all/CAFL455m0amBULArG5dNHrrGKJ8Jg4n3SdnvzOavz4=i2FUR5Sg@mail.gmail.com/T/).
- PR_SET_IO_FLUSHER names "SCSI device emulation daemons" (i.e. tcmu-runner-type daemons) and FUSE daemons as intended users, so both share NBD's memory-pressure hazard class — [man7 PR_SET_IO_FLUSHER](https://man7.org/linux/man-pages/man2/PR_SET_IO_FLUSHER.2const.html).

### Inferences
- On WSL2, TCM_USER2 alone is not enough: Meshly must also check `CONFIG_LOOPBACK_TARGET` (tcm_loop) and configfs/targetcli. If tcm_loop is missing, TCMU is not usable locally without the unsupported iSCSI-to-self route.
- TCMU adds SCSI emulation (a full SCSI target in userspace) for no gain over NBD here; NBD is simpler and already measured fast.
- FUSE-backed loop (loop device whose backing file lives on a FUSE mount) puts two layers in the path (loop + FUSE) and has the same IO_FLUSHER-class deadlock; expected to be slower than NBD. Not measured.

### Gaps
- Did not confirm whether the WSL2 6.18 kernel ships tcm_loop (CONFIG_LOOPBACK_TARGET); not in the brief's measured list.
- No published TCMU vs NBD vs ublk numbers found.
- No sources found on FUSE-backed loop performance/hazards in this session.

## 4. Snapshots every few seconds instead of a write log: FIFREEZE + FICLONE cost, reflink fragmentation

### Takeaway
A freeze is not a cheap pause. It stops new writers, waits for in-flight transactions, writes back the filesystem's dirty data, and on ext4 checkpoints the whole journal (journaled blocks go to their final place, journal truncated). So freeze time grows with dirty data + journal contents. Under heavy writes it can plausibly take seconds, but no published timings were found. Cutting the interval to a few seconds caps dirty data per cycle, but makes every cycle a forced journal checkpoint plus a write stall for every writer in the VPS.

### Cited Findings
- On freeze, ext4 makes sure "all of the blocks that are written to the journal are writen [sic] to the final location on disk, and the journal is truncated" — [LKML, Oct 2017](https://www.lkml.org/lkml/2017/10/4/66).
- Freeze sequence (Dave Chinner, describing XFS; the VFS ordering is shared): new transactions are blocked, in-flight ones drain, then ->freeze_fs runs so the filesystem can flush its journal and dirty in-memory metadata — [lore, Dave Chinner](https://lore.kernel.org/all/Y%2FPx+avr7z4EsMN+@rh/).
- ext4 data=journal adds freeze work: Jan Kara's 2023 patch added another sync_filesystem() after flushing the whole journal to clear stray page dirty bits; later reverted in a 2023 series, so behaviour depends on kernel version and data= mode — [commit e6c28a26 "ext4: Fix warnings when freezing filesystem with journaled data"](https://lab.nexedi.com/kirr/linux/-/commit/e6c28a26b799c7640b77daff3e4a67808c74381c); [linux-ext4, Mar 2023](https://lists.openwall.net/linux-ext4/2023/03/15/27).
- XFS CoW allocation: the cowextsize hint makes CoW allocate larger chunks than the written range; only the range actually written is converted to real extents at writeback; a kernel comment says asking for bigger chunks less often "is exactly what we want for CoW"; reflink copies the source's cowextsize hint to the destination if the destination has none — [fs/xfs/xfs_reflink.c (kernel source mirror)](https://gbmc.googlesource.com/linux/+/refs/heads/master/fs/xfs/xfs_reflink.c) (per search summary).
- Fragmentation from random CoW is a known, tested case: xfstests creates two reflinked files (one with a zero extent-size hint), does random buffered writes, and counts extents; another test sets a cowextsize hint, reflinks, rewrites and compares extent counts — [xfstests xfs/344](https://evilpiepirate.org/cgit/xfstests.git/tree/tests/xfs/344), [xfs/345](https://evilpiepirate.org/cgit/xfstests.git/tree/tests/xfs/345), [xfs/182](https://evilpiepirate.org/cgit/xfstests.git/tree/tests/xfs/182) (per search summary).
- No published numbers found for FICLONE duration vs extent count.

**Reflink inferences (not sourced numbers):** Meshly's pattern (clone the live image, then random 4k writes land on it) is exactly the "random small CoW overwrite of a reflinked file" case, so the live image's extent count keeps growing, and each later FICLONE must walk and refcount every extent. Cloning every few seconds instead of every 60 s makes the first write to each block after each clone a CoW, multiplying fragmentation and write amplification. Mitigations to test: set a cowextsize hint on the store directory (inherited by new files), track extent counts (`filefrag` / `xfs_bmap`) and FICLONE time per VPS, and periodically rewrite heavily fragmented images.

### Inferences
- Before shrinking the interval, measure: freeze duration (FIFREEZE call to return) and Dirty/Writeback in /proc/meminfo just before each freeze. Running syncfs on the container's mount right before FIFREEZE moves most writeback outside the frozen window (writers keep running during syncfs), shortening the stall.
- A freeze every few seconds = a full ext4 journal checkpoint every few seconds = extra write amplification for metadata-heavy workloads.
- A write log (NBD or md+NBD) has no freeze on the hot path; freezes are then only needed occasionally to mark crash-consistent points in the remote copy.

### Gaps
- No measured numbers found for FIFREEZE duration vs dirty data on ext4 (searched; nothing citable).

## 5. Normal kernels: ublk vs NBD, distro ublk enablement, dm-era, blksnap, dattobd / elastio-snap

### Takeaway
ublk (Linux 6.0+, io_uring based) beats NBD in every published comparison found, but none isolates the transport cleanly, and distro availability is patchy: Debian 12's 6.1 kernel shipped without it (2023 bug), Ubuntu 24.04 status not confirmed here, and WSL2 6.18 lacks it. The out-of-tree change-tracking modules are a maintenance trap: blksnap is still not upstream (last post v7, Feb 2024, no maintainer response; not in 6.18), elastio-snap was archived Jan 2025 (supports up to v6.2), dattobd is described as unmaintained though Datto shipped a Feb 2025 hotfix.

### Cited Findings
**ublk vs NBD numbers**
- Oct 2022 LKML ("ublk-qcow2 is available"): 4k fio QD1 on preallocated qcow2: qemu-nbd ~21,439 randwrite / 30,336 randread IOPS vs ublk-qcow2 ~98,757 randwrite / 110,246 randread IOPS. Ming Lei conceded "a lot of other factors not directly related to NBD vs ublk"; reviewers asked for one-variable tests and noted qemu-nbd does not use io_uring for backend I/O — [LKML 2210.0/03750](https://lkml.iu.edu/hypermail/linux/kernel/2210.0/03750.html); [LKML 2210.1/05664](https://lkml.iu.edu/hypermail/linux/kernel/2210.1/05664.html); [lore, Denis Lunev](https://lore.kernel.org/lkml/4011cfc9-1f7d-2dbe-fc5b-2b43b960a79f@virtuozzo.com/).
- Same thread: a tester comparing ublk and VDUSE on a null backend said "ublk looks great here and worth considering even in cases where NBD or VDUSE is already being used" — [lore, Yongji Xie thread](https://lore.kernel.org/lkml/CACycT3uWiS9BoY6-qA3_ac2CZfA5LyqB7GY-4BFPr-mc6zE7Bw@mail.gmail.com/) (per search summary; speaker not verified).
- Vitastor (vendor docs, distributed store, 100G network, NVMe): "ublk is a fast implementation, outperforming both NBD and VDUSE iops-wise"; TCP 4k randread QD128 ~153k (NBD) vs ~172k (ublk); RDMA 4k randwrite QD128 ~182k (NBD) vs ~218k (ublk) — [Vitastor docs: ublk](https://vitastor.io/en/docs/usage/ublk.html).

**Distro enablement of ublk**
- Kconfig: CONFIG_BLK_DEV_UBLK, "Userspace block driver (Experimental)", module ublk_drv.ko — [kernelconfig.io](https://www.kernelconfig.io/CONFIG_BLK_DEV_UBLK); [LKDDB](https://cateee.net/lkddb/web-lkddb/BLK_DEV_UBLK.html).
- Debian 12: March 2023 bug report against 6.1.15 (the Debian 12 kernel) says CONFIG_BLK_DEV_UBLK is not set and asks to enable it; later status not confirmed — [debian-kernel list, Mar 2023](https://lists.debian.org/debian-kernel/2023/03/msg00089.html).
- Ubuntu 22.04 (5.15 GA kernel): a write-up says users must move to a 6.0+ kernel and enable the driver — [dev.to, "Testing ublk on Ubuntu 22.04"](https://dev.to/amarjargal/testing-ublk-on-ubuntu-2204-9pe). Ubuntu 24.04: not confirmed in this session.
- April 2025 upstream patch "ublk: don't suggest CONFIG_BLK_DEV_UBLK=Y" — [patchew](https://patchew.org/linux/20250416004111.3242817-1-csander@purestorage.com).

**blksnap (Veeam)**
- First posted Nov 2022 as "blksnap - creating non-persistent snapshots for backup" — [lore, Nov 2022](https://lore.kernel.org/all/20221102155101.4550-1-sergei.shtepa@veeam.com/); LWN coverage — [LWN 914031](https://lwn.net/Articles/914031/) (not read); v5 June 2023 — [patchwork](https://patchwork.kernel.org/project/linux-block/patch/20230612132137.10362-4-sergei.shtepa@veeam.com/mbox).
- Veeam forum (late 2025): last upstream submission v7 was ~Feb 2024 with no visible maintainer response; blksnap not in the 6.18 release candidate — [Veeam forums t95033](https://forums.veeam.com/veeam-agents-for-linux-mac-aix-solaris-f41/intergration-of-blksnap-module-in-linux-kernel-integration-in-upstream-kernel-t95033.html).
- Veeam ships it out of tree; KB2804: newer kernels supported via a patch from the My Account portal, e.g. RHEL 9.7 kernel 5.14.0-611.11.1.el9_7 — [Veeam KB2804](https://www.veeam.com/kb2804); Dec 2025 users reported "failed to create volume snapshot" after updating to RHEL 9.7 — [Veeam community](https://community.veeam.com/discussion-boards-66/veeam-no-hace-backup-despues-de-actualizar-a-rhel-9-7-12235).
- Veeam guidance (per search summary): blksnap on kernels newer than 5.10, veeamsnap on older; distribution kernels 3.10 to 7.0 listed as supported — [Veeam best practices](https://bp.veeam.com/vbr/Support/S_Agents/val.html); [Veeam help center](https://helpcenter.veeam.com/docs/vbr/userguide/platform_support_agent_management_linux.html).

**dattobd / elastio-snap**
- dattobd tracks changed blocks after the first snapshot so backups copy only changed data; its COW data lives on the source device itself — [datto/dattobd](https://github.com/datto/dattobd) (per search summary); Phoronix intro — [Phoronix](https://www.phoronix.com/news/Datto-Block-Linux-Driver).
- Datto release notes: dattobd 0.12.0 hotfix (Feb 2025) added Ubuntu 18.04/20.04/22.04 HWE kernels and fixed a RHEL/Rocky build failure — [Datto Linux Agent release notes](https://continuity.datto.com/help/Content/kb/siris-alto-nas/KB360015138952.htm); one listing calls the original project unmaintained — [relatedrepos](https://relatedrepos.com/gh/datto/dattobd) (weak source).
- elastio-snap: GPL fork of dattobd; v0.12.2 "Supported kernels: v3.10 - v6.2"; official repo archived 2 Jan 2025; Axcient fork referenced as successor — [elastio-snap releases (mirror)](https://github-users.yhajoa.workers.dev/elastio/elastio-snap/releases); [fork README](https://github.com/minigraygay/elastio-snap); [UrBackup forum on newer-kernel support](https://forums.urbackup.org/t/snapshot-tool-elastio-snap-vs-dattobd-support-of-newer-kernels/10798/3).

**dm-era**
- No external source read in this session. Per the brief it is NOT built in the WSL2 6.18 kernel.

### Inferences
- Out-of-tree modules (blksnap, dattobd, elastio-snap) need DKMS, kernel headers and Secure Boot signing on each volunteer machine, break on kernel updates (RHEL 9.7 example), and cannot be used on WSL2 without building against Microsoft's kernel. Not a fit for volunteer machines.
- ublk should be an optional fast path where `modprobe ublk_drv` works; NBD stays the baseline because it is the one userspace block transport present on WSL2. Keep the Go server's transport layer swappable.

### Gaps
- Ubuntu 24.04 / 22.04-HWE and current Debian 12/13 config for CONFIG_BLK_DEV_UBLK and CONFIG_DM_ERA not confirmed (check with `grep -E 'UBLK|DM_ERA' /boot/config-$(uname -r)`).
- No clean single-variable ublk vs NBD benchmark found; the 2022 numbers mix backends.
- dm-era kernel docs not read (version introduced, granularity).

## 6. Cloud Hypervisor microVM tier: vhost-user-blk backends that could log writes

### Takeaway
With vhost-user-blk, every guest write already arrives in a userspace process, so write logging can live there with no kernel tricks and no same-host block-device deadlock on the host's page cache. qemu-storage-daemon is a ready backend with block jobs and dirty bitmaps; a custom backend is the other route.

### Cited Findings
- qemu-storage-daemon can "export disk images, run block job operations"; vhost-user-blk export syntax: `--export type=vhost-user-blk,...,addr.type=unix,addr.path=<socket-path>[,writable=on|off][,logical-block-size=<block-size>][,num-queues=...]` (writable defaults to off); NBD exports can publish a named dirty `bitmap` to NBD clients — [qemu-storage-daemon docs](https://qemu.googlesource.com/qemu/+/refs/heads/master/docs/tools/qemu-storage-daemon.rst); [man page](https://man.archlinux.org/man/qemu-storage-daemon.1.en.raw).
- Cloud Hypervisor documents vhost-user-blk with SPDK as backend; the guest sees an extra virtio disk (e.g. /dev/vdb); newer docs pass `--disk vhost_user=true,socket=<path>,num_queues=..,queue_size=..` — [Cloud Hypervisor docs/vhost-user-blk-testing.md (mirror, tag v38.0)](https://git.phyllo.me/External/cloud-hypervisor/src/tag/v38.0/docs/vhost-user-blk-testing.md).
- The Cloud Hypervisor repo ships its own vhost-user-blk backend (`vhost_user_block`) built on the rust-vmm vhost-user-backend crate, with multi-queue via `num_queues` — [cloud-hypervisor vhost_user_block (mirror)](https://git.phyllo.me/External/cloud-hypervisor/src/commit/2987476e0aa9ba1c0f406e312a523e0c20814a4f/vhost_user_block).
- Firecracker's docs list open-source vhost-user block backends: QEMU, crosvm, SPDK and Cloud Hypervisor's; the VMM is the frontend and connects to the backend over a Unix domain socket — [Firecracker docs: block-vhost-user.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/api_requests/block-vhost-user.md).
- (Sources are a third-party mirror of the CH repo spanning several years; paths/flags should be re-checked upstream.)

### Inferences
- qemu-storage-daemon + a persistent dirty bitmap on the disk node gives changed-block tracking for the VM disk; its block-job framework is where a continuous mirror to a remote NBD target would come from.
- Simplest custom route: fork Cloud Hypervisor's Rust `vhost_user_block` and add the write log in its request handler. The backend also sees the guest's FLUSH requests, which are natural crash-consistent cut points for the replica, so no freeze is needed (same is true of NBD_CMD_FLUSH in the container tier).
- The host-side memory deadlock is much weaker here: the guest's dirty pages live inside the VM's memory, and the backend writes to a host file whose writeback does not depend on the backend process.

### Gaps
- Mirror job "copy-mode=write-blocking" (synchronous/active mirror) behaviour not verified in this session.

## 7. Viability summary (WSL2 6.18 vs stock distro kernels)

### Takeaway
On WSL2 6.18 with no custom modules, two write-capture paths work: (a) NBD to a same-host userspace server (fast per Meshly's own measurements; must be hardened against the memory-pressure deadlock and server crashes), and (b) md RAID1 with the loop device as the primary leg and an NBD leg marked write-mostly with write-behind (safest: if the logger fails, the mirror degrades and the VPS keeps running). Freeze + reflink stays as the fallback and as the periodic checkpoint. ublk, dm-era, dm-log-writes, DRBD and the out-of-tree snapshot modules are ruled out on WSL2. On stock distro kernels, ublk is the only extra worth adding, as an optional fast path; the out-of-tree modules are not worth the upkeep.

### Cited Findings
| Mechanism | WSL2 6.18 (no custom modules) | Stock distro kernels | Main hazards / failure behaviour |
|---|---|---|---|
| NBD + same-host userspace server | Yes (nbd =m, per brief) | Not verified here | Memory-pressure deadlock ([NBD list 2011](https://lists.debian.org/nbd/2011/09/msg00113.html), [CloudBD 2019](https://lists.debian.org/nbd/2019/02/msg00005.html)); mitigations: mlock + PR_SET_IO_FLUSHER, 5.6+ ([man7](https://man7.org/linux/man-pages/man2/PR_SET_IO_FLUSHER.2const.html)); hung server + timeout 0 = I/O waits forever ([libguestfs 2022](https://listman.redhat.com/archives/libguestfs/2022-May/028858.html)); dead server can be replaced without unmount within dead_conn_timeout ([560bc4b3](https://lab.nexedi.cn/kirr/linux/-/commit/560bc4b39952ed77cdb0000992e9415b0ee89edb), [b7aa3d39](https://source-hub.etos-pro.ru/microsoft/WSL2-Linux-Kernel/commit/b7aa3d39385dc2d95899f9e379623fef446a2acd)) |
| md RAID1: loop + NBD write-mostly/write-behind + bitmap | Yes (md raid1 + nbd, per brief) | Not verified here | Background writes up to `backlog`, then synchronous; bitmap keeps dirty bits while degraded, so re-add resyncs only dirty chunks ([kernel md docs](https://docs.kernel.org/admin-guide/md.html)) |
| TCMU (target_core_user) | TCM_USER2 yes; tcm_loop unverified | Not verified here | Needs a fabric (tcm_loop) ([Alibaba docs](https://help.aliyun.com/en/alinux/user-guide/how-to-configure-tcm-loop-parameters)); same-host iSCSI unsupported ([lore](https://lore.kernel.org/all/CAFL455m0amBULArG5dNHrrGKJ8Jg4n3SdnvzOavz4=i2FUR5Sg@mail.gmail.com/T/)); kernel cmdr_lock serializes work ([lore 2022](https://lore.kernel.org/fe702260-2aaa-1543-b461-05218683d60e@gmail.com/)) |
| FUSE-backed loop | FUSE yes (per brief) | Generally yes (not verified) | Same IO_FLUSHER hazard class ([man7](https://man7.org/linux/man-pages/man2/PR_SET_IO_FLUSHER.2const.html)); no performance data found |
| ublk | No (per brief) | Debian 12 6.1 shipped without it ([debian-kernel 2023](https://lists.debian.org/debian-kernel/2023/03/msg00089.html)); others unconfirmed | Faster than NBD in published tests, none clean ([LKML 2022](https://lkml.iu.edu/hypermail/linux/kernel/2210.0/03750.html), [Vitastor](https://vitastor.io/en/docs/usage/ublk.html)) |
| dm-era, dm-log-writes, dm-clone, DRBD | No (per brief) | Not verified here | — |
| blksnap / dattobd / elastio-snap | No (out of tree) | Out of tree, lag new kernels | blksnap not upstream, v7 Feb 2024 unanswered ([Veeam forum](https://forums.veeam.com/veeam-agents-for-linux-mac-aix-solaris-f41/intergration-of-blksnap-module-in-linux-kernel-integration-in-upstream-kernel-t95033.html)); elastio-snap archived Jan 2025, kernels up to v6.2 ([releases](https://github-users.yhajoa.workers.dev/elastio/elastio-snap/releases)); RHEL 9.7 breakage Dec 2025 ([Veeam community](https://community.veeam.com/discussion-boards-66/veeam-no-hace-backup-despues-de-actualizar-a-rhel-9-7-12235)) |
| Freeze + reflink at shorter intervals | Yes (today's design) | Yes | Freeze flushes dirty data and checkpoints the ext4 journal ([LKML 2017](https://www.lkml.org/lkml/2017/10/4/66), [Chinner](https://lore.kernel.org/all/Y%2FPx+avr7z4EsMN+@rh/)); random CoW fragments reflinked files ([xfstests xfs/344](https://evilpiepirate.org/cgit/xfstests.git/tree/tests/xfs/344)) |
| vhost-user-blk backend (microVM tier) | n/a (VM tier) | n/a | Backends: QEMU, crosvm, SPDK, Cloud Hypervisor's own ([Firecracker docs](https://github.com/firecracker-microvm/firecracker/blob/main/docs/api_requests/block-vhost-user.md)) |

### Inferences
- Recommended order to try on WSL2: (1) harden the existing Go NBD server (separate process, PR_SET_IO_FLUSHER, mlockall, preallocated buffers, netlink with dead_conn_timeout and a non-zero request timeout, supervisor that re-attaches via NBD_CMD_RECONFIGURE); (2) prototype md RAID1 (loop primary + NBD write-mostly) and compare against (1) for latency and failure behaviour; keep 60 s freeze + reflink as the safety net and checkpoint marker.
- Use the guest's FLUSH/FUA requests (NBD_CMD_FLUSH in the container tier, virtio-blk flush in the microVM tier) as the crash-consistent cut points in the write log, instead of freezing.
- Make the transport swappable so ublk can be used where `modprobe ublk_drv` works.

### Gaps
- No measured FIFREEZE durations vs dirty data; no FICLONE time vs extent count numbers.
- No clean single-variable ublk vs NBD benchmark.
- Not verified: Ubuntu 22.04-HWE/24.04 and current Debian ublk / dm-era config; tcm_loop on WSL2; VDUSE (CONFIG_VDPA_USER) on WSL2 — another userspace block option not researched here.
- mdadm(8) write-behind defaults and write ordering on the write-behind leg not verified.
