# Ship every save, keep photos as backup

**Yes, Meshly should add the continuous write log ("the list"). When the home upload keeps up, it shrinks the loss window from about a minute to about one or two seconds, and it does not slow the disk: on our own WSL2 tests, the Go NBD server that captures every write was faster than the loop device used today (41k vs 25k random-write IOPS, fsync 0.85 vs 4.6 ms).** The fallback ("the bitmap") should not be a separate list of ticked boxes. It should be what the team is leaning towards: a comparison of two reflink photos of the disk, applied at the safe all at once. Photos are already built, they survive crashes because they live on disk, and they avoid the in-memory change maps that make AWS DRS and Zerto reread whole disks after a reboot ([AWS DRS FAQ](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html); [Zerto docs](https://s3.amazonaws.com/zertodownload_docs/6.0_Latest/Zerto%20Virtual%20Replication%20Zerto%20Virtual%20Manager%20(ZVM)%20-%20vSphere%20Online%20Help/AdministratorforZertoVirtualManager/ManageVPG_VC.09.23.html)). The team's plan is sound, with seven changes. Keep "ship only up to the last finished flush", because the crash fallback is only correct with that rule. Never skip a changed block just because its bytes look the same. Measure photo differences from the newest photo the safe holds *in S3*. Add the safe's own list of changed blocks to the crash difference. Take photos at a flush point instead of freezing the filesystem. In Safe mode, let the safe's copy win after a crash. Build the coalescing from the list, never from the live disk. On a 5-30 Mbps upload the fallback will run often, so it must be one cheap, well-tested path. The safe (hub) should be a separate service in Mumbai, not the Sydney t3.small, because Sydney's ~310 ms round trip caps a waiting save at about 3 a second. It should also write one combined S3 object for all VPSs every 1-2 s: about $13 a month in request fees, against about $13,000 for one object per VPS per second (estimate). Honestly, "no data loss" can only mean this: **in Safe mode, every save a program confirmed is already at the safe, as long as the safe's region survives.** Fast mode, the default, promises "at most a few seconds, shown live". Neither mode protects writes that were never flushed, or deletions, which are copied straight away.

*How to read this: "(our measurement)" is a test from this project. "(estimate)" is our arithmetic. "(proposal)" is a design idea we reasoned out. Everything else is cited. The main body is plain English. The engineers' section, gaps and glossary come after it.*

## The picture: a notebook, a list, photos and a safe

Each VPS disk is a **notebook** on the volunteer's laptop. Today (phase 1) Meshly takes a **photo** of the notebook every 60 seconds. It freezes the filesystem for a moment, makes an instant copy (a reflink clone: a copy that shares unchanged pages with the original), and sends only the 64 KiB pieces that changed, encrypted, to the **safe**. A **lock number** (the generation) makes sure only the current laptop's copies count. If the laptop dies, the user loses up to about a minute of work, plus however long the last photo takes to upload.

Phase 2 adds a **list**. Every write the VPS makes is noted, in order, at the moment it happens, by our own Go program that pretends to be the disk (an NBD server: "network block device", a Linux feature that lets a normal program act as a disk; here it runs on the same machine). A **courier** sends the list to the safe in **bundles**. Each bundle ends at a **flush**, the moment a program says "make sure everything so far is truly saved". The safe pastes in a bundle only when all of it has arrived. Its copy therefore always looks like the notebook at some real moment, as if the power had been cut then. Linux and databases are built to recover from exactly that. When the list grows too long for the upload, the courier throws the list away and sends a photo difference instead. That is "the bitmap".

## Why yes: seconds instead of a minute, at no cost to disk speed

The strongest argument is the measurement. On WSL2 kernel 6.18 (16 cores, 8 GB RAM), fio with direct I/O on a 4 GB image gave these results (our measurement):

| Test | Go NBD server | Loop device (today) |
|---|---|---|
| Random 4k write | 41k IOPS | 25k IOPS |
| Sequential 1M write | 492 MB/s | 59 MB/s |
| Random 4k read | 50k IOPS | 42k IOPS |
| fsync, middle value | 0.85 ms | 4.6 ms |
| Second run under load, plain | 13.6k IOPS, fsync 2.4 ms | — |
| Same, list appended (not synced) | 12.5k IOPS | — |
| Same, list also synced on each flush | fsync 8.8 ms | — |

The numbers are noisy. Still, they show that putting our program in the write path does not make the VPS slower than today, and that appending to the list costs about 8%. The last row matters too: syncing the list separately makes every save more than three times slower, so the list must not be synced. That is safe, as explained below.

The second argument is that every serious system uses this shape. They send an ordered stream while the link keeps up, keep a map of changed pages when it cannot, and then catch up. DRBD (Linux's disk-mirroring software) calls the second state "Ahead/Behind". Zerto calls it "Bitmap Syncing". AWS DRS falls "out of CDP mode" into a backlog ([drbd.conf](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html); [Zerto](https://help.zerto.com/bundle/Admin.ZSSP.HTML.10.0_U3/page/VPG_Statuses.htm); [AWS DRS](https://docs.aws.amazon.com/drs/latest/userguide/Replication-Related-FAQ.html)). Litestream ships every second and says plainly that a crash loses that second ([Litestream](https://litestream.io/tips/)). When the link keeps up, Meshly's loss window becomes the bundle interval: about 1-2 s (estimate).

There are three honest costs. First, the disk's code path now runs through our program. Fly.io moved away from NBD after "stuck nbd kernel threads" during network disruption ([Fly.io](https://fly.io/blog/machine-migrations/)). Replit left NBD after "unexpected deadlocks and node failures" with hundreds of devices on one host ([Replit](https://frontier.replit.com/sandbox-engine-microvms-part-1/)). Meshly's risk is smaller: no network sits between the kernel and our server (a local socketpair), and a laptop runs a few VPSs, not hundreds. E2B runs this same Go, socketpair and netlink setup in production ([E2B](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)). Second, Ceph found that writing every block twice before answering "nearly double[s]" write latency ([Ceph](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)). Our list avoids that only because it is a plain, unsynced append. Third, the home upload. 5 Mbps carries 0.625 MB/s and 30 Mbps carries 3.75 MB/s. A 1 GB burst, such as a container image pull, takes about 27 minutes to send at 5 Mbps and about 4.6 minutes at 30 Mbps (estimate). So the fallback is the normal case on busy VPSs, not a rare edge case.

## The design, in plain words, with the seven changes

### Catching every write: NBD on WSL2 and on Linux

On WSL2, NBD is the only practical choice. The kernel there has no ublk (a newer, faster user-space disk interface) and no DRBD, dm-era or dm-log-writes. Out-of-tree change-tracking modules break on kernel updates: Veeam's blksnap is still not in the main kernel, and elastio-snap was archived in January 2025 ([Veeam forum](https://forums.veeam.com/veeam-agents-for-linux-mac-aix-solaris-f41/intergration-of-blksnap-module-in-linux-kernel-integration-in-upstream-kernel-t95033.html); [elastio-snap](https://github-users.yhajoa.workers.dev/elastio/elastio-snap/releases)). Linux's own mirroring (md RAID1 with the loop device as one side and NBD as a "write-mostly" side) would survive our program crashing. But it is limited to the loop device's slower speed, its write-intent bitmap adds synchronous writes ([linux-raid](https://lore.kernel.org/all/20110215104109.06b12b33@notabene.brown/t/)), and nobody has shown that it keeps write order on the slow side. Keep it as a research option only. On ordinary Linux hosts, use the same NBD server, and add ublk later as a faster transport wherever `modprobe ublk_drv` works. Debian 12's kernel, for example, shipped without it ([debian-kernel](https://lists.debian.org/debian-kernel/2023/03/msg00089.html)). A host with no NBD keeps running VPSs the phase 1 way. For a later microVM tier, the same list logic can sit behind a vhost-user-blk backend.

The NBD server is already built and tested on branch `feat/vps-write-log`. It attaches over netlink, keeps writes in one ordered line, shares back-to-back flushes, handles FUA (a write that must be durable before it is answered), and lets a new process take over a mounted disk with `NBD_CMD_RECONFIGURE`. That takeover is the method the kernel's authors intended: "take down the nbd server for less than the dead connection timeout ... and everything resumes gracefully" ([commit 560bc4b](https://lab.nexedi.cn/kirr/linux/-/commit/560bc4b39952ed77cdb0000992e9415b0ee89edb)). What remains is protection against one known danger. A disk served by a program on the same machine can deadlock when memory runs low: the kernel needs our program to save pages, and our program needs memory to do it ([NBD list](https://lists.debian.org/nbd/2011/09/msg00113.html)). CloudBD fixed this in production by preallocating and locking its memory ([NBD list 2019](https://lists.debian.org/nbd/2019/02/msg00005.html)). `PR_SET_IO_FLUSHER` (already set) gives the program priority for memory ([man7](https://man7.org/linux/man-pages/man2/PR_SET_IO_FLUSHER.2const.html)).

### The list on the laptop does not need its own fsync

Not syncing the list is safe because **nothing ever trusts the list after the computer restarts.** If only our program crashes, the list's pages are still in Linux's memory cache, and a checksum on each record finds a half-written last record. If the whole computer restarts, which shows up as a new **boot id** (a random number Linux picks at every start), the list is thrown away and recovery uses a photo difference instead. The disk image itself is still synced on every flush, which is what the 2.4 ms figure measures.

### Bundles: send only up to the last finished flush, merge, apply all at once

The courier closes a bundle about every second. A bundle contains every write up to the **last flush the laptop has finished saving**, never anything later. This rule is not just tidiness; the crash fallback depends on it (change 1). If the safe received a write the laptop then lost in a power cut, the photo comparison after the restart would not show that block as changed. The safe would keep a block the laptop no longer has, and the two copies would silently differ. Inside a bundle, a page written ten times is sent once (last write wins). That is legal because the safe applies the whole bundle at once, so nobody can ever see the in-between states. The merged contents must come from the list, never from re-reading the live disk, because the disk may already hold newer writes from after the bundle's end (change 7).

### The fallback is a photo difference, measured carefully

The laptop keeps taking photos every 60 s, but now only as recovery points, not for upload. Each photo is taken at a flush point in the server's write line: the line pauses, the clone is made, the line resumes. No filesystem freeze is needed, and an ext4 freeze is costly because it forces the whole journal out to disk ([LKML](https://www.lkml.org/lkml/2017/10/4/66)) (change 5). Each photo is tagged with its position in the list. When the safe has stored everything up to that position in S3, the photo becomes the **base**, and older photos can be deleted (change 3: base on S3, not merely received).

The fallback runs in four cases: the list passes its ceiling, the computer restarted (new boot id), the list is damaged, or the safe lost recent data. In every case it works the same way. Take a new photo, send every block that differs from the base according to the file's block map (FIEMAP: the list of where each part of a file sits on disk), and have the safe paste the whole difference in at once. Meanwhile the safe keeps showing its last good copy. DRBD needs an optional snapshot hook to avoid a half-updated copy during catch-up, and Ceph rolls back half-applied differences ([drbd.conf](https://manpages.debian.org/testing/drbd-utils/drbd.conf-9.0.5.en.html); [Ceph](https://docs.ceph.com/en/latest/rbd/rbd-mirroring/)). Meshly gets the same protection by design.

**Change 2: no "the bytes look the same" shortcut.** Phase 1 skips a block whose bytes equal the old photo. In phase 2 that is wrong. Suppose a block held A in the base. The list then sent X, and the safe applied it. Later the VPS wrote A back. The new photo matches the base byte for byte, so the shortcut skips the block, and the safe keeps X for ever. Send every block the block map marks as changed.

**Change 4: add the safe's own list.** The safe knows which blocks it changed since the base, because it applied those bundles. After a restart, the laptop also sends those blocks. If the laptop's disk is honest, they are already in the difference. If a block the safe changed is missing from the laptop's difference, the laptop's SSD lost a write it had promised was saved. Microsoft warns that consumer drives may not honour these promises, and that a Hyper-V virtual disk always reports its write cache as on ([Microsoft Learn](https://learn.microsoft.com/en-us/troubleshoot/windows-server/virtualization/hyper-v-storage-caching-layers-data-consistency-requirements)). That host is then flagged, and the safe's copy wins.

**Change 6: who wins after a crash.** In Fast mode, the laptop's disk wins, as the team plans. It holds saves that were not yet sent, and they are legal to keep. In Safe mode, the **safe wins**. Every confirmed save is already there, so the laptop can only add writes nobody confirmed, which may legally be dropped. This also protects Safe mode from a lying SSD.

After a fallback, the list simply carries on from the new photo's position. If it overflows again, the courier takes another photo, which is exactly phase 1's behaviour. To avoid flapping, the courier re-enters list mode only when the list is below half its ceiling (proposal). DRBD's maintainers call constant mode-cycling "a bad idea" ([drbd-user](https://lists.linbit.com/pipermail/drbd-user/2013-August/020135.html)). Switching is cheap here because the safe's copy is never left half-updated.

### Where the safe lives

The safe should be its own program (`meshly-hub`) on its own server in **Mumbai (ap-south-1)**. Mumbai is 75-92 ms from Lahore (our measurement, one ISP). It has S3 Express ([AWS](https://docs.aws.amazon.com/AmazonS3/latest/userguide/s3-express-Endpoints.html)), and it lies outside the Gulf. There, the March 2026 strikes left data in me-south-1 and one UAE zone that AWS said it cannot recover ([Help Net Security](https://www.helpnetsecurity.com/2026/09/17/aws-middle-east-outage-permanent-data-loss-bahrain-uae/)). The UAE is about 25 ms closer, but that risk is now proven. The Sydney t3.small stays the control plane: placement, the Postgres lock-number check, and the dashboard. It can also host a second-region copy. It should not be the write target: at 310 ms, Safe mode would allow about 3 waiting saves a second. A 1,000-VPS fleet averaging 20 KB/s each also sends about 160 Mbps, or 52 TB a month, into the safe (estimate), which is far too much for a small burstable instance. For an early beta of Fast mode only, the hub program can run in Sydney, since it adds only about 0.3 s of delay (proposal).

The safe gives two receipts. Receipt 1 means "on the safe's own disk". Receipt 2 means "in S3", where one combined object for all VPSs is written every 1-2 s. The laptop deletes list pages and old photos only after receipt 2. A single cloud disk (EBS gp3) is rated only 99.8-99.9% durable a year ([AWS](https://docs.aws.amazon.com/prescriptive-guidance/latest/sql-server-ec2-ha-dr/ebs-storage-types.html)).

| Cost item at 1,000 VPSs | Monthly | Basis |
|---|---|---|
| One S3 object per VPS every second | ≈ $13,000-14,000 | $0.005-0.0055 per 1,000 PUTs ([AWS price list](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonS3/current/me-central-1/index.json)) (estimate) |
| One combined object every 1-2 s | ≈ $6.50-13 | Same price (estimate) |
| Today's phase 1 photos, about 3 PUTs per copy | ≈ $650-710 | Same price (estimate) |
| Hub server plus 1 TB of gp3 disk | ≈ $130-250 | (estimate) |
| Later: a three-zone quorum for strict Safe | ≈ $300-600 | (estimate) |
| Upload into AWS | $0 | |

### Fast and Safe modes in numbers

In **Fast** mode (the default), saves finish at laptop speed. The loss window is about 1-2 s while the link keeps up, and the dashboard shows the age of the oldest unsent write. Three presets decide what happens when the list grows (proposal). "Protect my data" slows the VPS's writes so the list never needs more than about 30 s to empty. "Balanced" sets that limit at about 300 s. "Keep me fast" never slows the VPS and falls back to photos at the ceiling. In **Safe** mode, a save first finishes on the laptop (about 1-3 ms), then waits for receipt 1 from the safe. It costs about one round trip plus the time to send the bytes. A 4 KiB save takes 6.6 ms to send at 5 Mbps; a 1 MiB save takes 1.7 s (estimate).

| Hub | Waiting saves per second, one program | One-client PostgreSQL | Big apt install (15,671 waits) |
|---|---|---|---|
| UAE, ~62 ms | ≈ 16 | ≈ 16 TPS | ≈ 16 min |
| Mumbai, ~87 ms | ≈ 11.5 | ≈ 11 TPS | ≈ 23 min |
| Sydney, ~312 ms | ≈ 3.2 | ≈ 3 TPS | ≈ 81 min |

All figures are estimates. The flush count comes from PikaOS ([PikaOS](https://blog.pika-os.com/how-we-made-apt-and-dpkg-faster)). Even on a local disk, one dpkg run took 66 s normally and 1.9 s with fsync disabled ([debian-devel](https://lists.debian.org/debian-devel/2025/01/msg00007.html)). So Safe mode needs a "pause Safe for 15 minutes" switch for installs. It should be offered only to hosts measured under about 100 ms from the safe. If the safe cannot be reached, saves wait, and after 60 s the VPS pauses, the same rule as today. It never quietly runs unprotected. For comparison, Oracle's strictest mode shuts the database down rather than lose data ([Oracle](https://docs.oracle.com/en/database/oracle/oracle-database/21/sbydb/oracle-data-guard-protection-modes.html)).

## What "no data loss" honestly means

In the industry, "zero data loss" always has a narrow meaning. Zerto says RPO zero "only applies to disk writes and only if the disaster requires recovery to the most recent point in time" ([Zerto](https://zerto.com/?p=9755)).

| Mode | What Meshly can promise | What it does not cover |
|---|---|---|
| Safe | "Every save your programs confirmed is already in our Mumbai safe. If the host's internet drops, your VPS pauses rather than run unprotected." | Writes never flushed (a real disk loses those too); deleted or corrupted files (copied at once, so restore points are needed); loss of the whole Mumbai region (a second-region copy narrows this to seconds or minutes) |
| Fast | "If this computer dies you lose about the last few seconds. We show the number live and slow your disk before it passes your limit." | Same as above, plus the unsent tail, and data a lying laptop SSD lost |
| Later: Safe for visitors | "Nothing anyone outside saw is lost": outbound packets wait until the safe has the writes behind them, the idea behind Remus ([Remus](https://courses.cs.duke.edu/spring15/cps210/readings/remus-nsdi08.pdf)) | Each reply gets about 85 ms slower |

## Build order

| Step | What | Gate before the next step | Rough time (estimate) |
|---|---|---|---|
| 0 | Count flushes and write rates per workload inside the NBD server; measure round trips to Mumbai and the UAE from several ISPs | Real numbers for the budgets | 1-2 weeks |
| 1 | VPS disks on NBD (no list yet), behind a flag; memory hardening, device pool, fail-stop; photos at flush points instead of freezing | fio and pgbench at least as fast as loop; kill and memory-pressure tests pass | 3-4 weeks |
| 2 | The list on the laptop (sequence numbers, checksums, boot-id check), plus a replay harness that checks every flush point | Every flush point passes e2fsck, with file contents intact | 2-3 weeks |
| 3 | `meshly-hub` (Fast mode): bundles, lock number, all-at-once apply, two receipts, S3 group commit, photo markers | Seeded simulation and network-fault runs clean | 5-6 weeks |
| 4 | One fallback path: overflow, restart, damaged list, safe lost data; changes 2, 4 and 6 | Forced fallback tests, including the A→X→A test | 2-3 weeks |
| 5 | Lag metrics, slowing the VPS, presets, "seconds not yet safe" on the dashboard | Lag stays within budget in the network-emulator matrix | 2 weeks |
| 6 | Safe mode, round-trip gate, install pause | 5,000-cycle chaos run with zero lost confirmed saves | 2-3 weeks |
| 7 | Later: three-zone quorum, Safe for visitors, ublk, vhost-user-blk | | — |

In total this is about 4-5 months for two Go engineers (estimate). Phase 1 keeps working throughout.

## How to prove it, in plain words

Every test checks four rules. A confirmed save is never lost. The safe's copy always equals the notebook at some flush point. The safe is never seen half-updated. An old lock number never writes. The strongest test is cheap: replay the recorded list to every flush point and check the filesystem each time. xfstests does this with dm-log-writes ([generic/482](https://git.kernel.org/pub/scm/fs/xfs/xfstests-dev.git/tree/tests/generic/482)), and our own list makes that kernel module unnecessary. Small tests find most bugs: CrashMonkey found 24 of 26 known crash bugs using workloads of three operations or fewer ([OSDI 2018](https://www.usenix.org/conference/osdi18/presentation/mohan)). Fly.io found its storage bugs only with about 5,000 kill cycles across 400 machines ([Fly.io](https://fly.io/blog/sprites-block-device/)). The full matrix is in the engineers' section.

## For engineers

**Server hardening.** Run the server as its own process. Call `mlockall(MCL_CURRENT|MCL_FUTURE)`, preallocate request buffers (E2B found per-request `make([]byte)` was 47% of allocations, [PR #2395](https://github.com/e2b-dev/infra/pull/2395)), set `GOMEMLIMIT`, and cap dirty pages on the nbd bdi (`/sys/class/bdi/<dev>/max_ratio`, `strict_limit`). Use netlink CONNECT with a non-zero `TIMEOUT` and `DEAD_CONN_TIMEOUT` (E2B uses 90 s / 30 s). Do not set `DISCONNECT_ON_CLOSE`. Use a large `nbds_max`, the udev `nowatch` rule, a retry on a busy index and a quarantine list ([E2B README](https://github.com/e2b-dev/infra/blob/cf8f15bd/packages/orchestrator/README.md)). Advertise `HAS_FLAGS|SEND_FLUSH|SEND_FUA|SEND_TRIM|SEND_WRITE_ZEROES`, with no `CAN_MULTI_CONN` and one connection ([NBD proto](https://github.com/NetworkBlockDevice/nbd/blob/master/doc/proto.md)). Answer a write only after both the list append and the image pwrite, so the kernel resends any unanswered write (duplicates are harmless). On a panic, stop the VPS (Fly SBD's fail-stop rule). Still to verify on 6.18: in-flight requests are requeued after RECONFIGURE when TIMEOUT > 0.

**List record format** (etcd/LevelDB style, [etcd WAL](https://pkg.go.dev/go.etcd.io/etcd/server/v3/storage/wal)). Each record is `len|pad (u64, 8-byte aligned) | crc32c | type{WRITE,ZERO,TRIM,FLUSH,PHOTO} | vps_id | generation | seq | offset | length | payload`. Use 64 MiB preallocated segments and no fsync. Keep the boot id in the segment header. If a checksum fails before the end of the list, treat the list as damaged and fall back, never skip the record. A torn last record is truncated.

**Photos.** At a FLUSH in the write line, write back the image's dirty pages (`sync_file_range`/`fdatasync`) without pausing, then pause the line, FICLONE, fsync the photo, append a `PHOTO(seq)` marker and resume. Keep the S3-confirmed base plus at most two pending photos. Watch fragmentation: `filefrag` extent counts and FICLONE time, with a cowextsize hint on the store ([xfstests xfs/344](https://evilpiepirate.org/cgit/xfstests.git/tree/tests/xfs/344)).

**Courier.** Close a bundle every 1 s, or at 4 MiB, or at a Safe-mode flush. Its end is the last FLUSH that completed locally, and a backlog may merge bundles up to 64 MiB. Coalesce at 4 KiB in list order, with range records for ZERO and TRIM. Then detect zero blocks, compress, and seal with AES-256-GCM. The nonce comes from (generation, bundle seq). The associated data is `vps_id|generation|first_seq|last_seq|prev_digest`. Use one TLS stream per host and polite pacing. Track the age of the oldest unsent write, backlog bytes, and time to empty (backlog divided by the rate of bytes receipted at the safe).

**Hub.** Reject a bundle unless `generation == max_gen[vps]` and `first_seq == applied+1`. Skip duplicates. Append to the local WAL, fsync, send receipt 1. Group-commit all VPSs into one S3 object every 1-2 s, then send receipt 2. Advance the per-VPS index only after the data is durable (index after data). Keep at least 3 good generations, plus a 7-day pre-recovery point. Lock number on a move: the control plane does a compare-and-swap on the generation in Postgres, tells the hub to fence, waits for the hub's ack, and only then starts the new machine ([Kleppmann](https://martin.kleppmann.com/2016/02/08/how-to-do-distributed-locking.html)). Fallback differences are staged and switch the index in one step.

**Recovery.** (a) Our process restarted, same boot id, list valid: resend from the safe's `applied+1`. (b) New boot id, damaged list, or overflow in Fast mode: photo P_new; blocks = FIEMAP(base→P_new) ∪ hub_touched_since(base); send them as one item covering up to seq(P_new). If any hub-touched block is missing from the FIEMAP set, raise the lying-disk alarm and let the safe win. (c) Safe mode after a new boot id: rebuild the image as the base plus the safe's bundles since the base (downloaded), keep the laptop's image as a leftover, then start. Before any restart, confirm the generation with the control plane.

**Thresholds (proposal).**

| Item | Value |
|---|---|
| Slowing writes | From 70% of the preset budget; token bucket at 0.8 × receipted rate |
| Fallback trigger | Time to empty above budget ("Keep me fast"), or bytes ≥ min(8 GiB, 10% free SSD), or oldest unsent > 6 h |
| Return to list mode | List under 50% of the ceiling after a difference is applied |
| Photo interval | 60 s |
| Safe mode allowed | Measured round trip under 100 ms; pause after 60 s without receipt 1 |

**Test matrix.**

| Layer | How | Pass |
|---|---|---|
| Format and logic, every PR | Fuzz torn tails, bit flips, duplicate and reordered bundles; property test that apply(coalesce(b)) == apply(b) with TRIM and ZERO | No divergence |
| Seeded simulation, every PR | Shipper, hub and moves behind fake clock, network and disk; drops, reorders, partitions, crashes, lock bumps; check the invariants after every step ([TigerBeetle VOPR](https://docs.tigerbeetle.com/about/vopr)) | Zero violations in ≥10⁶ steps; the failing seed is printed |
| Flush-prefix replay, every PR | Record lists from fsstress, apt, pgbench and git clone; for each FLUSH build image_i (copy forward from a zeroed base), replay the journal, `e2fsck -fn`, check the checksums of fsynced files | All clean |
| Fallback | A→X→A test; forced overflow mid-burst; new boot id; hub restored from S3 at an older seq; lying-SSD simulation that drops a durable write | Hub equals P_new, or the alarm fires |
| Laptop disk | LazyFS `torn-seq`/`clear-cache` under the image and list ([LazyFS](https://github.com/dsrhaslab/lazyfs)); dm-flakey `drop_writes`; dm-delay on flushes | Invariants hold |
| NBD server | kill -9 during writes, flushes and RECONFIGURE; SIGSTOP; stress-ng memory pressure; 1,000 attach and detach cycles | No hang longer than the timeout; e2fsck clean |
| Network | `tc netem` 5/10/30 Mbps × 60/87/310 ms × 0/1/2% loss; toxiproxy `reset_peer`, `slicer`, `timeout` | Fast lag within budget whenever upload ≥ 1.2 × write rate |
| End to end | fio `--verify=crc32c --verify_state_save=1` with a trigger, kill the host, move, verify with `--verify_state_load=1`, judged against the safe's committed seq ([fio](https://github.com/axboe/fio/blob/master/HOWTO.rst)); pgbench acked transactions present after the move | Safe: zero lost; Fast: only after the committed seq |
| Chaos | 5,000 cycles of kill, link cut, sleep and lock bump on real WSL2 laptops, including hard power-offs | Zero lost confirmed saves; every copy mounts |
| Production | Weekly hub-vs-laptop checksum spot checks at a photo seq; full resync after a resize (the VMware CBT lesson, [KB 2136854](https://kb.vmware.com/kb/2136854)) | Mismatch puts the host on probation |

GitHub runners may lack nbd and dm targets ([community #63910](https://github.com/orgs/community/discussions/63910)). Probe and skip there, and run the kernel tests on a self-hosted WSL2 machine.

## What the research could not confirm

These were not confirmed. In-flight requests after RECONFIGURE on 6.18. Flush rates of git, npm, pip and containerd. Real churn and compression of small VPSs. Round trips from ISPs other than PLAY BROADBAND, and to Pakistani data centres. ap-south-1 prices. Whether FICLONE on XFS always writes back buffered dirty pages first (we believe it does; test it). How often laptop SSDs ignore flushes. The effort figures are judgment.

## Glossary

| Term | Plain meaning |
|---|---|
| List (write log) | Every disk change, in order, waiting to be sent |
| Bitmap (here: photo difference) | Which pages changed between two photos; contents are read from the new photo |
| Photo (reflink clone) | An instant copy that shares unchanged pages with the original |
| Flush / fsync / FUA | A program's "make sure this is saved now" |
| NBD | A Linux feature that lets our program act as the disk |
| Boot id | A random number Linux picks at each start; a new one means the computer restarted |
| Safe (hub) | Meshly's central receiver in Mumbai, backed by S3 |
| Receipt 1 / 2 | "On the safe's disk" / "in S3" |
| Lock number (generation) | Rises at every move; old numbers are refused |
| RPO | How much recent work can be lost |
| RTT | Round-trip time on the network |
| Coalescing | Sending only the last version of a page |
| FIEMAP | Asking the filesystem where a file's pieces sit on disk |

## Conclusion

The real insight is that the list and the bitmap are not two systems. The list is a fast, disposable queue that nobody trusts after a restart. The photo is the durable truth that every recovery path uses. Because overflow, crashes, damaged lists and a lost safe all go through the same photo difference, the fallback that runs most often is also the one tested most. That reverses the usual pattern, where the rare path is the buggy one. Correctness rests on a few small rules, and each one closes a silent-divergence trap: ship only up to the finished flush, no byte shortcut, base on S3, add the safe's own list, and let the safe win in Safe mode.

The honest product follows from where the risk sits. Fast mode turns a minute into seconds for nearly free. Safe mode buys "no confirmed save lost" at the price of about 87 ms per save. That price is only acceptable from Mumbai, not Sydney, so the hub's location is a product decision, not just an infrastructure one.
