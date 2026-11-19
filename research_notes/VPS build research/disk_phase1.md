# Phase 1 VPS disk protection: a crash-consistent copy every 30-60 s, shipped to central storage, with fencing (Go)

Scope: how to build "photo every 30-60 s" from a provider machine (WSL2 stock kernel 6.18 or a Linux server) to an S3-compatible store (AWS S3, MinIO, or the control plane's disk). It covers fencing, freezing after the lease is lost, and restarting elsewhere from the last complete photo. The context is `reports/VPS disk architecture review.md` (phase 1 row: "a checkpoint every 30-60 s shipped into a draft and promoted", index after data, lock numbers, freeze at 45 s, restart after 5 min). It also draws on the two earlier reports.

Labels used below:
- **[local measurement]**: run by this researcher on 2026-11-15 on the user's WSL2 (Ubuntu 26.04.1, kernel `6.18.33.2-microsoft-standard-WSL2`, 16 vCPU, 7.7 GiB RAM). The benchmark image file was a 2 GiB file of random data on a loop-mounted filesystem inside the distro's ext4.vhdx. The "dirtying" step wrote 64 MiB sequentially plus 20,000 random 4 KiB writes, then fsync, which is about 138 MiB of distinct changed 4 KiB blocks. Tools came from Ubuntu's `xfsprogs 6.18.0`, `btrfs-progs 6.17.1` and `thin-provisioning-tools 1.1.0` packages. They were extracted, not installed, and everything was cleaned up afterwards. The script is at `C:\Users\zain9\AppData\Local\Temp\claude\160324ccec24279d\d155dabc-d8a7-4a1a-94e6-927926dc25c4\scratchpad\snapbench.sh`, and the FIEMAP diff is in `fiemapdiff.py` next to it. Both live in the session scratchpad and may be cleaned up.
- **Inference / proposal**: this researcher's reasoning. No source tested it.

---

## Q1. How to take a crash-consistent point-in-time snapshot of a running VM's raw image or a container's filesystem, with the smallest pause and the least work

### Takeaway
Put every VPS disk in a **raw image file on an XFS (reflink=1) or btrfs filesystem**, and take each photo with a **reflink clone (`FICLONE`)** of the image. This works on the stock WSL2 kernel when that filesystem lives on a loop file or extra VHDX. It needs no VM pause, no guest agent and no new kernel modules. Writes stall for about 13-60 ms on a fresh image and for roughly 0.2-0.7 s once the image is heavily fragmented (measured). btrfs subvolume snapshots and dm-thin snapshots also work on WSL2 with stalls of roughly 30-60 ms. dm-thin has the best diff tool (`thin_delta`), but it brings far more moving parts and failure modes. VM pause and guest fsfreeze are unnecessary for crash consistency. A Go NBD dirty-tracker is the phase-2 path, not the phase-1 one.

### Cited Findings

**WSL2 host facts**
- ext4, the filesystem of every WSL distro's `ext4.vhdx`, does not support reflink. A cloning-support table lists "Ext4 | Unsupported", while btrfs and XFS support `cp --reflink=always`. — [ctrl.blog file cloning](https://www.ctrl.blog/file-cloning.html). A Wine developer says ext4 "does not support reflink" — [wine-devel](https://www.winehq.org/pipermail/wine-devel/2022-February/206926.html)
- Each WSL2 distro is stored in a virtual disk called `ext4.vhdx`. `wsl --mount` defaults to `--type ext4` and can mount other filesystems the WSL kernel supports. It "does not support mounting a disk … that is currently in use". — [Microsoft Learn: wsl2-mount-disk](https://learn.microsoft.com/windows/wsl/wsl2-mount-disk)
- [local measurement] On the stock WSL2 kernel 6.18.33, `/proc/filesystems` lists ext4, xfs and btrfs. `modprobe btrfs`, `modprobe dm_thin_pool` and `modprobe nbd nbds_max=16` all succeed, and 16 `/dev/nbd*` nodes appear. `fsfreeze` is present. `mkfs.xfs`, `mkfs.btrfs`, `thin_delta`, `nbd-client`, LVM, restic and kopia are **not** installed by default and must be shipped or installed. An earlier session found `CONFIG_DM_LOG_WRITES` and `CONFIG_DM_ERA` not set — [research_notes/VPS disk replication architecture/wan_tradeoffs_and_hosts.md](../VPS%20disk%20replication%20architecture/wan_tradeoffs_and_hosts.md)
- [local measurement] **XFS reflink works on WSL2** when an XFS filesystem (`mkfs.xfs -m reflink=1`) is created on a loop device backed by a file inside ext4.vhdx. `cp --reflink=always` succeeded. btrfs on a loop device also works.

**(a) Reflink copy (`cp --reflink` = `FICLONE` ioctl)**
- [local measurement] XFS: cloning a fresh 2 GiB image (few extents) took **28 ms**. After dirtying, the image had about 36,600 extents and the clone took **672 ms**.
- [local measurement] btrfs: cloning a fresh 2 GiB image took **13 ms**, and **233 ms** after dirtying (about 38,000 extents).
- XFS `FICLONE` holds the inode's I/O lock. A 2023 patch, motivated by a "VM cluster management product" that snapshots KVM disk images with FICLONE, demoted this to a shared lock so **reads** can run during a clone. **Writes still wait**: "While a clone is in progress, writes will take the IOLOCK_EXCL, so they block until the clone completes." — [LWN / linux-xfs patch "xfs: allow read IO and FICLONE to run concurrently"](https://lwn.net/Articles/947257/); [lore v4](https://lore.kernel.org/all/20231023154009.GU3195650@frogsfrogsfrogs/T/). It was committed as 14a537983b22 per mirrors ([commit](https://lab.nexedi.com/kirr/linux/-/commit/14a537983b228cb050ceca3a5b743d01315dc4aa)). Its final merged form was not confirmed.
- Cloud Hypervisor's `copyonwrite` restore mode relies on reflinks on XFS or btrfs — [CH docs](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/snapshot_restore.md) (via earlier notes)
- E2B's production code uses the same trick: "A deferred rootfs export reflinks the COW cache in the background" — [E2B PR #3320](https://github.com/e2b-dev/infra/pull/3320) (via earlier notes `reuse_vs_build.md`)

**(b) dm-thin snapshot on loop devices**
- Pool setup per kernel docs: zero the first 4 KiB of the metadata device, then `dmsetup create pool --table "0 <sectors> thin-pool $meta $data $data_block_size $low_water_mark"`, `dmsetup message pool 0 "create_thin 0"` and `dmsetup create thin --table "0 <sectors> thin /dev/mapper/pool 0"`. The data block size must be a multiple of 128 sectors (64 KiB), between 64 KiB and 1 GiB, and it cannot be changed later. Suggested metadata size is 48 × data size ÷ block size (2 MiB minimum, 16 GiB useful maximum). — [kernel docs: thin-provisioning](https://docs.kernel.org/admin-guide/device-mapper/thin-provisioning.html)
- Internal snapshot: suspend the origin, send `"create_snap <new> <origin>"`, then resume. The origin must be suspended "to avoid corruption", but this "is NOT enforced at the moment". — [kernel docs](https://docs.kernel.org/admin-guide/device-mapper/thin-provisioning.html)
- If metadata space runs out, the transaction is aborted and the pool errors all I/O until it is taken offline and repaired. The docs advise fsck of upper layers afterwards. — [kernel docs](https://docs.kernel.org/admin-guide/device-mapper/thin-provisioning.html)
- [local measurement] suspend + `create_snap` + resume took **38 ms** on a fresh device and **59 ms** after dirtying. Caveat: the initial `dd … oflag=direct` fill of the thin device ended with "Input/output error" partway through, cause not diagnosed. That shows how easy dm-thin on loop devices is to misconfigure.

**(c) btrfs subvolume snapshots**
- [local measurement] A read-only snapshot of a subvolume holding the 2 GiB image took **31 ms** fresh and **49 ms** after dirtying.
- Creating a snapshot "triggers a transaction commit with delalloc flush, which writes out previously or concurrently written data" (btrfs maintainer, mailing list) — [lore: Snapshots, Dirty Data, and Power Failure](https://lore.kernel.org/all/20201125042449.GE31381@hungrycats.org/T/). The docs say snapshot creation must write out the subvolume's dirty data and is otherwise "instantaneous" — [btrfs docs: Subvolumes](https://btrfs.readthedocs.io/en/latest/Subvolumes.html)
- Past bugs: snapshots of files with mixed buffered and direct writes were corrupted until a 2019 fix — [commit 609e804d](https://lab.nexedi.com/nexedi/linux/-/commit/609e804d771f59dc5d45a93e5ee0053c74bbe2bf). Steady writers could livelock a snapshot until tagged writeback was used (2018) — [commit 3cd24c69](https://lab.nexedi.cn/nexedi/linux/-/commit/3cd24c698004d2f7668e0eb9fc1f096f533c791b)

**(d) Pausing the VM**
- Firecracker: `PATCH /vm {"state":"Paused"}` and `{"state":"Resumed"}`. While paused, vCPUs and device emulation stop. Block backing files are "drained and fsync'd to the host during snapshot creation", meaning `snapshot/create`, not pause itself. The snapshot does **not** include disks: "the separate block device file components of the snapshot have to be handled by the user". No pause or resume timings are published. — [Firecracker snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- Cloud Hypervisor: `ch-remote --api-socket=… pause` / `resume`. Snapshots contain `config.json`, `memory-ranges` and `state.json`, with no disks. The docs advise "you should copy the disk images while the VM is still paused" when keeping the source VM. They do not say whether pause flushes disks. — [CH snapshot_restore.md](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/snapshot_restore.md)
- Firecracker block caching: `Unsafe` (the default) does not advertise virtio flush to the guest, so host page-cache contents can be lost on power failure. `Writeback` advertises flush, and a guest flush makes Firecracker `fsync` the backing file. — [Firecracker block-caching.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/api_requests/block-caching.md)

**(e) Own Go NBD server with a dirty bitmap** — see Q4. go-nbd does not handle FLUSH and processes requests serially. — [go-nbd source](https://github.com/pojntfx/go-nbd/blob/main/pkg/server/nbd.go)

**(f) fsfreeze / guest-agent freeze**
- [local measurement] On the host, `sync; fsfreeze -f; fsfreeze -u` on an idle XFS mount took **157 ms**.
- QEMU-style application-consistent freezing needs a guest agent. The earlier reports list it only for app consistency. Crash consistency, which is what filesystems and databases recover from, does not need it. — [QEMU bitmaps doc](https://www.qemu.org/docs/master/interop/bitmaps.html) (via review report)

### Inferences
- **Why a reflink clone of a live raw image is crash-consistent (inference).** XFS takes the exclusive I/O lock for the clone, and writes wait for it ([patch](https://lwn.net/Articles/947257/)). The clone is therefore atomic with respect to every `pwrite` on the file. Each write lands fully before or fully after the clone, so writes are never torn. Writes the VMM had not completed when the clone ran were not yet acknowledged to the guest, so the guest must tolerate either outcome, exactly as after a power cut. Writes acknowledged by the VMM but still in host page cache are included, because FICLONE writes back dirty pages before remapping (this is how `cp --reflink` behaves in practice; the source-level writeback step was not cited this session). The result is a state the disk could have had at a power cut, as long as the VMM honours guest FLUSH ordering. Guest data still in guest RAM is lost, as in any power cut.
- **Use Firecracker `cache_type: Writeback`** so guest fsyncs map to host fsyncs. This matters for the local image surviving a host crash. The photo itself is consistent in either mode, because it captures the page cache.
- **The clone stall grows with fragmentation.** At 36k extents, 2 GiB took 0.67 s on XFS. A 20 GiB image hit by scattered writes could reach several seconds (extrapolation, not measured). Mitigations to test: btrfs, which was 3× faster here; an XFS CoW extent-size hint (`xfs_io -c "cowextsize 1m"`); and a periodic offline rewrite during a maintenance pause. **This is the main phase-1 performance risk to measure.** Reads continue during the clone; only writes stall.
- **One code path for both runtimes.** A Podman system container can use an ext4 image file on the same XFS/btrfs filesystem, loop-mounted (`losetup --direct-io=on`), instead of a bare directory. A microVM uses the same raw image file. The photo mechanism (FICLONE) and the diff mechanism (FIEMAP, Q2) are then identical for both. The loop driver's acknowledged writes are in the backing file, so the clone captures a crash state of the container's ext4, recovered by its journal. Directory rootfs containers would need btrfs subvolumes and `btrfs send` instead: a second code path with a btrfs-only restore.
- **Ranking for phase 1 (least new machinery, smallest pause):** (1) reflink + FIEMAP diff: one ioctl, no daemons, no kernel modules beyond xfs/btrfs, no VM cooperation. (2) btrfs subvolume snapshot + `btrfs send -p`: also small, but the stream format ties restore to btrfs and to an unbroken chain of incrementals. (3) dm-thin + `thin_delta`: the fastest exact diff, but it needs metadata sizing, pool-full handling, `reserve_metadata_snap`, dmsetup orchestration, and fsck after pool errors. (4) VM pause + copy: needs a dirty list anyway and makes the pause scale with the copy. (5) Go NBD tracking: phase 2. (6) Guest fsfreeze: unnecessary.

### Gaps
- The source line showing FICLONE flushing dirty page cache before remapping on XFS and btrfs was not fetched. It was confirmed only behaviourally by `cp --reflink` and the FIEMAP results.
- Clone-stall time for a 20 GiB, heavily fragmented image was not measured. Neither were the effects of `cowextsize` hints or how fragmentation grows over days of 30-60 s photos.
- No Firecracker or Cloud Hypervisor pause or resume latency figures were found in official docs.
- Whether `wsl --mount --vhd <file> --type xfs` works for a dedicated VHDX was not tested. The loop-file approach was tested and works.
- The dm-thin "Input/output error" during the initial fill was not diagnosed.

---

## Q2. Incremental shipping: finding changed blocks, chunking, compressing, uploading, manifests, GC and restore

### Takeaway
Do **not** hash the whole image every 30-60 s. Instead, diff two immutable reflink snapshots by comparing their **physical extent maps (FIEMAP)**: a block that maps to the same physical address in both snapshots is guaranteed unchanged. This took 0.8 s for 2 GiB in Python and found exactly the 138 MiB that btrfs send and dm-thin reported. Track and ship at **64 KiB granularity**, packed into **one delta-pack object per photo**, not as individual 4 MiB content-addressed chunks. Scattered small writes dirtied **all 512 of the 4 MiB chunks** in the test, which is 15× amplification. Write the manifest last, with a conditional PUT. Let the hub compact deltas into content-addressed full chunks for restore and GC.

### Cited Findings
- [local measurement] **Full-scan hashing is too slow for a 30-60 s cadence.** `sha256sum` of the 2 GiB image took 12.8 s, about 160 MB/s single-threaded. At that rate a 20 GiB image needs about 2 minutes per photo.
- [local measurement] **`btrfs send -p s1 s2`** emitted 145,784,601 bytes (139 MiB) in **4.6 s** for the dirtied file. That equals the changed data at 4 KiB granularity.
- [local measurement] **FIEMAP physical-extent diff** between two reflink snapshots found **35,396 changed 4 KiB blocks (138.3 MiB)** on both XFS and btrfs. That matches the btrfs send output. The Python implementation took **0.8 s on XFS** (36k extents) and **2.4 s on btrfs** (38k extents).
- [local measurement] **The chunk size decides the bytes shipped.** The same 138 MiB of changes touched **512 of 512** 4 MiB chunks (all 2 GiB). dm-thin's 64 KiB-block `thin_delta` reported **15,560 changed 64 KiB blocks (972 MiB)**. That figure is skewed by the incomplete initial fill, so read it as "about 7× amplification at 64 KiB for uniformly random 4 KiB writes", not an exact number.
- `thin_delta` prints mapping differences between two thin devices (`--snap1/--thin1`, `--snap2/--thin2`). It cannot run on live metadata unless `--metadata-snap` (`-m`) is used. — [thin_delta(8), Debian](https://dyn.manpages.debian.org/buster/thin-provisioning-tools/thin_delta.8.en.html); [Arch man page](https://man.archlinux.org/man/core/thin-provisioning-tools/thin_delta.8.en). The pool message `reserve_metadata_snap` reserves "a copy of the data mapping btree for use by userland", and `release_metadata_snap` releases it — [kernel docs](https://docs.kernel.org/admin-guide/device-mapper/thin-provisioning.html)
- [local measurement] With `reserve_metadata_snap`, `thin_delta -m --snap1 1 --snap2 2 <metadata dev>` ran in **20 ms** and printed XML `<right_only|different begin= length=>` ranges in data-block units.
- Fly.io's JuiceFS writeback mode "records a chunk in its metadata first and uploads the bytes after", and a kill between those steps left metadata pointing at a missing chunk. Fly's own SBD restarts on any daemon death ("a clean restart is the only way back to a disk you can trust") and "checks every block it reads back from object storage against what it wrote". A checkpoint is "a block snapshot of the whole volume, with a version number". — [Fly.io: Sprites block device](https://fly.io/blog/sprites-block-device/)
- E2B gates "header publish on the seal so storage cannot get a header without a body" — [E2B PR #3320](https://github.com/e2b-dev/infra/pull/3320) (via earlier notes)
- epochnbd (MIT, hobby) advances `manifest.json` by CAS "only after every dirty chunk in the epoch succeeds" — [epochnbd](https://github.com/c789a123/epochnbd) (via earlier notes)
- The restic design shows GC ordering: only `prune` removes data, under an exclusive lock. "A pack must be dropped from the index before it is deleted", and a rewrite writes the new pack, then replaces the index, then deletes the old pack. Blob IDs are SHA-256, and repository v2 compresses with zstd. — [restic design.rst](https://github.com/restic/restic/blob/master/doc/design.rst)
- The S3 docs recommend a lifecycle rule with `AbortIncompleteMultipartUpload` to clean up abandoned multipart uploads — [AWS conditional writes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html)
- Production chunk sizes found earlier: Lambda 512 KiB, Replit 16 MiB, Viperblock 4 MB, E2B 4 MB, casync/desync CDC 16-256 KB — earlier notes [microvm_snapshots_lazy_loading.md](../VPS%20disk%20replication%20architecture/microvm_snapshots_lazy_loading.md). The review report suggests 512 KiB-4 MiB chunks after hub compaction — [review report](../../reports/VPS%20disk%20architecture%20review.md)
- S3 PUT price in the UAE is $0.0055 per 1,000 requests — [AWS price list via review report](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonS3/current/me-central-1/index.json)

### Inferences (proposal: the phase-1 shipping algorithm)
- **Why the FIEMAP diff is sound (inference).** Snapshots N-1 and N are immutable files: never opened for write, mode 0400, ideally `chattr +i`. If logical block *b* maps to the same physical block in both, both files reference one shared, refcounted block that nobody can write in place. The bytes are therefore identical. The only possible error is a false positive, where the physical address differs but the content is the same (after defrag or dedupe, for example). That merely ships extra bytes. Pitfalls:
  - Call with `FIEMAP_FLAG_SYNC`, or `fsync` the clone first, so delayed allocation does not hide extents.
  - Handle `FIEMAP_EXTENT_UNWRITTEN` (preallocated, reads as zeros) and holes. Treat both as "zero" and ship a zero-range record, not data.
  - Handle extents flagged `FIEMAP_EXTENT_ENCODED` (btrfs compression) or `FIEMAP_EXTENT_DATA_INLINE` as always changed. Better, mount btrfs without compression for image directories.
  - Never run `defrag` or `FIDEDUPERANGE` on image files. They cause a full re-ship, which is safe but expensive.
- **Go implementation notes (inference).** Clone with `unix.IoctlFileClone(dstFd, srcFd)` from `golang.org/x/sys/unix`. Implement FIEMAP with a raw `ioctl(fd, FS_IOC_FIEMAP=0xC020660B, *fiemap)` using the struct layout in `fiemapdiff.py` (a 32-byte header plus 56-byte extents). Fetch about 4,096 extents per call and loop until `FIEMAP_EXTENT_LAST`. Merge the two sorted extent lists in O(n) rather than building per-block maps; that loop should run in well under 100 ms for 40k extents. Read changed ranges from snapshot N, which is stable, with `pread`, and `posix_fadvise(POSIX_FADV_DONTNEED)` after reading to avoid evicting the VM's cache.
- **Granularity.** Round changed ranges out to 64 KiB, the same unit as the review's persistent bitmap and dm-thin's minimum block. Coalesce adjacent ranges.
- **Packing.** Per photo, write one object `packs/<vps>/<gen>/<seq>.pack`, containing a sequence of `{offset, len, sha256(plain), zstd(plain)}` records, then encrypt with AEAD per the review. Skip 64 KiB blocks that are all zero and record them as zero ranges. Skip blocks whose hash equals the base image block at that offset. One PUT per VPS per photo costs about 43,200 PUTs/month at 60 s, or about $0.24 per VPS-month at UAE prices. At 30 s it is about $0.48 (estimate). Per-chunk objects would multiply that by the number of chunks touched.
- **Manifest last.** `manifests/<vps>/<gen>/<seq>.json` lists `{base_ref, parent_seq, pack keys, block-range→(pack, offset, len, sha256)}` or a compact binary equivalent. Upload all packs, verify each PUT succeeded (check the ETag or a server-side checksum, e.g. `x-amz-checksum-sha256`), then PUT the manifest with `If-None-Match: *`, then advance HEAD (Q5). Only then delete snapshot N-1 locally. Snapshot N becomes the new diff base. If the upload fails, keep N-1 as the base and try again at the next photo; the next diff (N-1 vs N+1) covers everything. Keep at most two local snapshots, so local disk overhead is only the blocks changed since the last successful upload.
- **Hub-side compaction (proposal).** Restore from base + 1,000 deltas is slow, so the hub, which already has the data, periodically materialises a full image as 4 MiB content-addressed chunks (`chunks/<sha256>`, zstd). It writes a "full" manifest that new deltas parent onto. This is where 4 MiB CAS chunks and dedup belong: off the laptop's uplink path.
- **GC (proposal).** Mark-and-sweep from the set of retained manifests (the current HEAD chain back to the last full, plus a retention policy). Delete only packs and chunks that are unreferenced **and older than a grace period**, for example 24 h, so that a pack uploaded for a manifest not yet written is never deleted. Never delete on "unknown" (the review's Flux/Akash lesson). Combine with Object Lock retention as the review proposes.
- **Restore on another machine (phase 1, eager).** Read HEAD, take its manifest, walk to the last full and download its chunks into a sparse file, punching zero ranges with `fallocate(PUNCH_HOLE)`. Apply deltas in seq order, writing the ranges from each pack. Verify sha256 per range, `fsync`, then boot. Phase 2 can make this lazy by serving the image over NBD and fetching chunks on demand, as E2B does with 4 MB chunks.

### Gaps
- No published measurement of how many bytes an idle Ubuntu VPS writes per 30-60 s was found; the review report says the same. Expected bandwidth per photo is therefore unknown and must be measured in phase 0. Plausible small sources are the ext4 journal commit (default 5 s) and journald's periodic sync. These are inferences from memory of the defaults and were not fetched this session.
- The FIEMAP diff on files with btrfs compression or with `nodatacow` was not tested.
- No Go FIEMAP library was evaluated; `x/sys/unix` does not appear to wrap the struct (unverified).

---

## Q3. Reuse restic, kopia, desync or rclone instead?

### Takeaway
Do not run restic or kopia every 60 s over a 10-20 GB image. Both must **read and chunk the whole file** on every run: stdin has no change detection, and a VM image's mtime always changes. Single-stream chunking runs at roughly 35-150 MB/s, which is 1-10 minutes per 20 GB photo. Neither tool has generation fencing either. **desync** (Go, BSD-3, casync-compatible, S3 store, `prune`, reflink-aware extract) is worth reusing for the **full base images and hub-compacted full snapshots**, and for restore. **minio-go or aws-sdk-go-v2** plus a small custom pack and manifest format covers the per-photo deltas.

### Cited Findings
- restic `--stdin`: "data read from stdin must be read regardless of whether or not there's a parent snapshot, since there is no timestamping information" (restic forum, via search summary). Users also report `restic dump` to a raw disk as "quite slow" for restore. — [restic forum: large tar.gz](https://forum.restic.net/t/optimal-way-to-upload-large-tar-gz-files/5523); [restic forum: restoring disk image](https://forum.restic.net/t/advice-with-restoring-disk-image/6422). The exact quotes were seen only through the search tool's summary, not in fetched pages.
- restic chunking: Rabin CDC, files under 512 KiB not split, blobs 512 KiB-8 MiB with about a 1 MiB average, SHA-256 blob IDs, zstd in repository v2. Locks go stale after 30 minutes, and prune needs an exclusive lock. — [restic design.rst](https://github.com/restic/restic/blob/master/doc/design.rst)
- kopia: very large files are hashed single-threaded because splitting is sequential. Users measured about **35-47 MB/s** for a single large file, and a maintainer cited about **150 MB/s** single-threaded for the splitter on their machine. Kopia re-hashes a file whose size or mtime changed, uploading only changed chunks. — [kopia discourse: low read performance](https://kopia.discourse.group/t/low-read-performance-per-distinct-hashing-process/90); [page 2](https://kopia.discourse.group/t/low-read-performance-per-distinct-hashing-process/90?page=2); [post 5](https://kopia.discourse.group/t/low-read-performance-per-distinct-hashing-process/90/5); [large files thread](https://kopia.discourse.group/t/snapshot-of-very-large-files-is-taking-all-day-since-about-a-month-ago/1203)
- [local measurement attempt] kopia 0.23.1 and the latest restic static binaries were downloaded. Running them was blocked by this session's permission policy, so **no first-hand restic or kopia timings or memory figures exist**. The binaries were deleted.
- desync: "Alternative casync implementation" with content-defined chunks, `.caibx` indexes, and local, HTTP(S), S3/GCS, SFTP, SSH and OCI chunk stores. Only zstd or uncompressed stores are supported. It offers a Go library API, and `prune` "removes the chunks only old versions still reference". `extract` uses seeds and clones blocks "on Btrfs/XFS" with reflinks. It is BSD-3-Clause. Parallel chunking is "several times faster [than casync] given enough cores". In one example a client with a 2-day-old build downloaded 109.8 MB instead of 292.2 MB. — [folbricht/desync](https://github.com/folbricht/desync)

### Inferences
- **restic or kopia as a 60 s loop is infeasible (inference from cited rates).** 20 GB ÷ 150 MB/s ≈ 133 s, and ÷ 40 MB/s ≈ 8 min, both above 60 s, before any upload. They would also re-read 20 GB from the laptop SSD every minute (about 29 TB/day), contending with the VPS. Fixed-size chunking would not fix the read cost. The read cost goes away only with a block-level change list, which the FIEMAP diff (Q2) provides.
- **They remain fine for a nightly or weekly full** of a frozen snapshot, and as an independent "second safe" format, if wanted.
- **Where desync fits.** (1) Base images: `desync make` the Ubuntu base image once, store it in S3 or MinIO, and pre-seed hosts. (2) Hub compaction: the hub `make`s a full image from base + deltas into the same chunk store, so unchanged chunks dedup against the base. (3) Restore: `extract --seed <previous local image>` lets a host that held an older copy download only the difference, using reflinks. desync does not provide fencing, encryption or delta-per-photo shipping.
- **rclone** was not researched in depth this session. As a Go library it would only provide backend abstraction, which minio-go or aws-sdk-go-v2 already cover for S3-compatible targets (inference).

### Gaps
- No first-hand restic or kopia speed or RSS figures for incremental backups of a mostly unchanged 10-20 GB file, because execution was blocked. Forum figures are user reports on unknown hardware.
- desync's default min/avg/max chunk sizes and memory use were not read.
- kopia as a Go library (its `repo` package) was not evaluated.

---

## Q4. Go NBD server libraries, attaching /dev/nbdX, and NBD pitfalls

### Takeaway
Phase 1 does not need NBD if photos use reflink and FIEMAP. When NBD arrives in phase 2, **pojntfx/go-nbd needs real work.** Its server handles only READ, WRITE and DISC. It advertises no SEND_FLUSH, SEND_FUA or SEND_TRIM, so the kernel never sends flushes. It ignores per-request flags, uses only simple replies, and serves requests serially on each connection. Attach with **netlink** from Go (Merovius/nbd `nbdnl`, or miren's `nbdnl`) using a dead-connection timeout. Plan for fail-stop, because a dead server leaves tasks stuck in D state. Use `PR_SET_IO_FLUSHER` against reclaim deadlocks when the server runs on the same host.

### Cited Findings
- **go-nbd server capabilities** (source read): `switch requestHeader.Type` handles `TRANSMISSION_TYPE_REQUEST_READ`, `…_WRITE` and `…_DISC`, and anything else gets `TRANSMISSION_ERROR_EINVAL`. Transmission flags are only `HAS_FLAGS | CAN_MULTI_CONN`, set when `SupportsMultiConn` is true, and SEND_FLUSH, SEND_FUA and SEND_TRIM are not set. The per-request flags field is never read, so FUA is ignored. `Backend.Sync()` is called only on disconnect. Replies use the simple header only, with no structured replies. Requests are processed **serially** (read header, handle, reply, next) with no goroutines. — [go-nbd pkg/server/nbd.go](https://github.com/pojntfx/go-nbd/blob/main/pkg/server/nbd.go)
- go-nbd: "lean NBD server and client library supporting the baseline protocol", pure Go, Apache-2.0, last push 2024-07-30 — [pojntfx/go-nbd](https://github.com/pojntfx/go-nbd) (via earlier notes)
- E2B: a userspace NBD server per sandbox, attached "via NBD netlink (serialized node-wide) or, behind a flag, via ioctl". It uses an ioTimeout of 90 s and a deadconnTimeout of 30 s. — [E2B ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md); [DeepWiki summary](https://deepwiki.com/e2b-dev/infra/3.5-storage-layer-and-caching) (secondary; via earlier notes)
- **Netlink attach from Go:** Merovius/nbd provides "a Netlink API for configuring the in-kernel NBD client". It needs CAP_SYS_ADMIN and has dead-connection-timeout and read-timeout options and a Status call. miren.dev's `lsvd/pkg/nbdnl` adds Connect, Loopback and Reconnect helpers. — [Merovius/nbd nbdnl](https://pkg.go.dev/github.com/Merovius/nbd@v0.0.0-20231017152624-27b78b60d8da/nbdnl); [miren.dev nbdnl](https://pkg.go.dev/miren.dev/runtime@v0.6.1/lsvd/pkg/nbdnl). The kernel netlink header defines CONNECT, DISCONNECT, RECONFIGURE, LINK_DEAD and STATUS commands and a dead-connection-timeout attribute — [nbd-netlink.h](https://tomoyo.sourceforge.net/cgi-bin/lxr/source/include/uapi/linux/nbd-netlink.h). With that timeout, "the NBD device will pause IO for that timeout waiting to see if the connection can be re-established", and RECONFIGURE can replace dead sockets — [kernel commit 560bc4b3](https://isrc.iscas.ac.cn/gitlab/yafen/linux/-/commit/560bc4b39952ed77cdb0000992e9415b0ee89edb)
- **nbds_max:** "Number of block devices that should be initialized (default: 16)"; `max_part` defaults to 0 — [kernel docs: nbd](https://docs.kernel.org/admin-guide/blockdev/nbd.html). [local measurement] On WSL2, `modprobe nbd nbds_max=16` produced 16 devices. More can be requested at load time. Netlink CONNECT with index -1 can also allocate a new device (from the kernel netlink API; not separately verified this session).
- **Hangs when the server dies:** reports include qemu-nbd stuck in D state for hundreds of seconds during disconnect; md on NBD hanging until the server restarted; and syzbot traces of tasks stuck in `wait_for_reconnect` in `nbd_queue_rq`. A udev rule disabling inotify on nbd devices avoids systemd-udevd entering D state. — [debian nbd list 2021-09](https://lists.debian.org/nbd/2021/09/msg00153.html); [nbd list 2014](https://lists.debian.org/nbd/2014/02/msg00001.html); [syzbot nbd_queue_rq](https://lkml.iu.edu/hypermail/linux/kernel/2409.2/01430.html)
- **Fly's rule:** "If SBD itself dies, the whole Sprite restarts, because a clean restart is the only way back to a disk you can trust." The blog does not describe kernel hangs or the attach method. — [Fly.io](https://fly.io/blog/sprites-block-device/)
- **Same-host writeback deadlock:** to execute I/O the userspace daemon must allocate memory, and reclaim wants to write back to that device. The fix is `prctl(PR_SET_IO_FLUSHER)`, which sets `PF_MEMALLOC_NOIO | PF_LESS_THROTTLE` on the calling thread and needs CAP_SYS_RESOURCE. Ming Lei notes it covers only the thread that sets it. — [Mike Christie patch 2019](https://lore.kernel.org/20191112001900.9206-1-mchristi@redhat.com/); [Ming Lei](https://lore.kernel.org/all/Yz7vvNKSNRyBVObo@T590/). An older note by Wouter Verhelst says a filesystem on a local NBD device can also deadlock through the shared cache, separately from swap — [nbd list 2011](https://lists.debian.org/nbd/2011/09/msg00115.html)

### Inferences
- **For phase 2, go-nbd needs these changes (inference):**
  - Advertise `NBD_FLAG_SEND_FLUSH | SEND_FUA | SEND_TRIM | SEND_WRITE_ZEROES`.
  - Handle `NBD_CMD_FLUSH` (cut an epoch, then fsync the overlay and journal) and FUA on WRITE.
  - Handle TRIM and WRITE_ZEROES (record a discard or zero range).
  - Process requests concurrently with ordered replies by handle, and one goroutine per connection for multi-conn.
  - Advertise CAN_MULTI_CONN only when a FLUSH on one connection covers all of them. ZeroFS states this rule explicitly ([ZeroFS](https://github.com/Barre/ZeroFS)).

  That is a few hundred lines, or lift E2B's code instead.
- **Operating rules for phase 2 (inference):**
  - Call `PR_SET_IO_FLUSHER` on every server thread, which in Go means `runtime.LockOSThread` on the I/O goroutines.
  - Preallocate buffers and use `mlockall` to avoid allocations in the I/O path.
  - Set the dead-connection timeout (E2B uses 30 s), and pause or kill the VM if the server dies rather than letting the guest see I/O errors.
  - Run the server in its own cgroup with a memory floor (`memory.min`).
  - Add a udev rule so udev ignores nbd devices.
- **The `nbd-client` binary is unnecessary** when using netlink from Go. It is not installed on WSL2 Ubuntu by default either [local measurement].

### Gaps
- E2B's NBD source (device pool and netlink code) was not re-read this session.
- No source quantified how often NBD D-state hangs occur on modern kernels with netlink and dead-connection timeouts.
- The default netlink timeout values on 6.18 were not checked.

---

## Q5. Fencing with conditional writes, so an old machine cannot overwrite a newer manifest

### Takeaway
Use **create-only objects (`If-None-Match: *`)** for every manifest, plus a single per-VPS **HEAD object advanced by compare-and-swap (`If-Match: <etag>`)**. Ownership is carried by the generation number from the control plane's Postgres CAS. A host that gets `412 Precondition Failed` on HEAD has been fenced: it must freeze the VPS and stop uploading. AWS S3 supports `If-None-Match` (since August 2024) and `If-Match` (since 25 November 2024). MinIO has supported both since its February 2023 merge.

### Cited Findings
- AWS S3: `If-None-Match` (value `*` only) and `If-Match` (ETag) are supported on **PutObject, CompleteMultipartUpload and CopyObject**. A failed condition returns `412 Precondition Failed`. With concurrent conditional writes, "the first write operation to finish succeeds" and later ones get 412. A `409 Conflict` can occur with a concurrent delete: PutObject may be retried, but CompleteMultipartUpload must restart from CreateMultipartUpload. For versioned buckets, If-None-Match succeeds if the current version is a delete marker. If-Match returns 404 if no current version exists. Conditional writes ignore in-progress multipart uploads, and the later CompleteMultipartUpload fails with 412. `If-Match` requires `s3:PutObject` and `s3:GetObject`. Requests must be signed with SigV4. — [AWS S3 User Guide: conditional writes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html)
- Dates: If-Match conditional writes were announced on 2024-11-25. Bucket policies can enforce conditional writes (condition keys `s3:if-none-match` and `s3:if-match`). If-None-Match arrived in August 2024. — [AWS What's New Nov 2024](https://aws.amazon.com/about-aws/whats-new/2024/11/amazon-s3-functionality-conditional-writes); [enforcement announcement](https://aws.amazon.com/about-aws/whats-new/2024/11/amazon-s3-enforcement-conditional-write-operations-general-purpose-buckets); [Aug 2024 announcement](https://aws.amazon.com/about-aws/whats-new/2024/08/amazon-s3-conditional-writes)
- Conditional deletes (If-Match on DELETE) were added in September 2025 (search summary) — [AWS China What's New](https://www.amazonaws.cn/en/new/2025/amazon-s3-supports-conditional-deletes-in-s3-general-purpose-buckets/)
- MinIO "supports both If-None-Match and If-Match" on PutObject and returns 412 on mismatch. It "initially merged support for conditional writes back in February 2023" ([PR #16551](https://github.com/minio/minio/pull/16551)). The blog was published 2024-09-17 and updated 2025-02-05. — [MinIO blog](https://www.min.io/blog/leading-the-way-minios-conditional-write-feature-for-modern-data-workloads). MinIO AIStor's compatibility table lists both headers — [MinIO AIStor S3 compatibility](https://docs.min.io/aistor/developers/s3-api-compatibility/)
- minio-go: `PutObjectOptions.SetMatchETag(etag)` sets If-Match, and `SetMatchETagExcept(etag)` sets If-None-Match — [minio-go api-put-object.go](https://github.com/minio/minio-go/blob/master/api-put-object.go) (via search summary of the source)
- aws-sdk-go-v2: `PutObjectInput` has `IfNoneMatch *string` and `IfMatch *string`. A Go example sets `IfNoneMatch: aws.String("*")` for create and `IfMatch` for update, and tells a 412 apart via smithy API errors. — [Akshay Shah: Conditional S3 writes in Go (2025)](https://akshayshah.pages.dev/s3-conditional-writes-go-sdk-v2); [tessl SDK reference](https://tessl.io/registry/tessl/golang-github-com-aws-aws-sdk-go-v2--service-s3/files/docs/object-operations.md)
- SlateDB fences its WAL by writing an empty "fencing" file at the next WAL ID with `If-None-Match`, so older writers fail on their next write. It replays the older epoch's tail before serving. — [SlateDB RFC-0030](https://slatedb.io/rfcs/0030-pluggable-wal/) (via earlier notes)
- epochnbd keeps a `lease_holder` in a manifest advanced by GCS `ifGenerationMatch` CAS — [epochnbd](https://github.com/c789a123/epochnbd) (via earlier notes)
- A user reports that presigned PUT URLs with If-Match did not work for non-SigV4 requests — [AWS re:Post](https://repost.aws/questions/QU0NMXJve9QMS-p7eQQcnBNg/s3-conditional-writes-putobject-presigned-url-with-if-match-etag-does-not-work-for-non-sigv4-requests)

### Inferences (proposal: the fencing protocol)
- **Object layout:**
  - `vps/<id>/HEAD` = `{gen, seq, manifest_key, host_id}`, updated only with `If-Match: <last ETag this writer saw>`.
  - `vps/<id>/g<gen>/m<seq:020>.manifest` is create-only (`If-None-Match: *`).
  - `vps/<id>/g<gen>/p<seq>-<sha>.pack` is create-only.

  Because the generation is part of every key, an old host can never collide with a new host's keys.
- **Normal photo:** upload packs, then PUT the manifest create-only, then PUT HEAD with If-Match. A 412 on HEAD means someone else (the new owner or the control plane) moved HEAD, so the host is fenced. It stops, freezes the VPS (Firecracker `PATCH /vm Paused`, or `podman pause`, which uses the cgroup freezer), and reports. A 412 on the manifest means a bug or replay: also stop.
- **Takeover (control plane):**
  1. `UPDATE vps SET gen = gen + 1 WHERE id = $1 AND gen = $old` (Postgres CAS).
  2. GET HEAD and its ETag, then PUT HEAD `{gen: new, seq: same, …}` with `If-Match`. This single write fences the old host's next HEAD update.
  3. Restore on the new host from the manifest HEAD names.

  Manifests the old host wrote under `g<old>` after step 2 are orphans. Keep them read-only as the "unsent pages" copy for 7 days, matching the review.
- **If the laptop must not hold bucket credentials** (the review prefers the hub to write S3), apply the same CAS at the hub. The hub holds the S3 credentials and checks `gen` before writing, and the laptop gets presigned create-only URLs for packs, scoped to `g<gen>/`. Presigned URLs must still be SigV4 for conditional headers, per the re:Post report.
- **Freeze timing:** the lease is renewed with HEAD/heartbeat. Freeze at last renewal + 45 s, or immediately on a 412, as the review specifies. Measure lease time with a monotonic clock (`CLOCK_BOOTTIME`, so suspend time counts as elapsed) and freeze on resume-from-sleep, per the earlier report.
- **Enforce with a bucket policy** so writes to `vps/*/g*/m*` must carry `s3:if-none-match`. This turns a missing header (a bug) into a denied write.
- **Do not rely on conditional writes for local MinIO or the control-plane-disk store being linearizable under multi-node MinIO failure** without testing. Run the fencing tests (Q6) against each store backend.

### Gaps
- MinIO open-source version numbers that include conditional writes were not pinned beyond the Feb 2023 merge. MinIO community-edition packaging changes in 2025 were not researched.
- The exact smithy error code string for 412 in aws-sdk-go-v2 was not verified.
- The "control plane's disk" store would need its own CAS (for example, Postgres or a `rename`-with-`O_EXCL` file protocol); not researched.

---

## Q6. Recommendation, step-by-step algorithm, pause times, bandwidth and test plan

### Takeaway
**One mechanism for both runtimes:** each VPS disk is a raw image file (an ext4 filesystem inside) on a dedicated XFS (reflink=1) or btrfs filesystem. On WSL2 that filesystem is a loop file or an extra VHDX; on servers it is a partition. A microVM uses the file directly. A Podman system container loop-mounts it. Every 30-60 s, the Go agent `FICLONE`s the image, diffs the clone against the previous one with FIEMAP, and ships changed 64 KiB blocks as one zstd-compressed, encrypted pack. It then writes a create-only manifest and CAS-advances HEAD. Expected write stall is about 15-60 ms on fresh images, rising to about 0.2-0.7 s per 2 GiB on heavily fragmented ones (measured). Reads never stall. Bandwidth per photo is "changed 64 KiB blocks after zstd" and must be measured. dm-thin + `thin_delta` is the fallback if fragmentation makes clones too slow. Go NBD is deferred to phase 2.

### Cited Findings
- Measured stalls [local measurement, 2 GiB image]:

| Mechanism | Fresh image | After 138 MiB scattered changes | What stalls |
|---|---|---|---|
| XFS reflink clone (`FICLONE`) | 28 ms | 672 ms | Writes to that image only ([XFS patch](https://lwn.net/Articles/947257/)) |
| btrfs reflink clone | 13 ms | 233 ms | Writes to that file (inference) |
| btrfs RO subvolume snapshot | 31 ms | 49 ms | Subvolume commit and delalloc flush ([lore](https://lore.kernel.org/all/20201125042449.GE31381@hungrycats.org/T/)) |
| dm-thin suspend + create_snap + resume | 38 ms | 59 ms | All I/O to the thin device |
| host `sync`+`fsfreeze -f/-u` (idle XFS) | 157 ms | n/a | All writes to that filesystem |
| Diff: FIEMAP compare (Python) | n/a | 0.8 s XFS / 2.4 s btrfs | Nothing (reads metadata of immutable snapshots) |
| Diff: `btrfs send -p` | n/a | 4.6 s, 139 MiB stream | Nothing |
| Diff: `thin_delta -m` | n/a | 20 ms | Nothing |
| Diff: full SHA-256 scan | 12.8 s per 2 GiB | same | Nothing, but heavy disk reads |

- Fail-stop on daemon death and verification of blocks read back from storage are Fly's production rules — [Fly.io](https://fly.io/blog/sprites-block-device/)
- Fly ran a chaos harness of about 5,000 cycles over 400 machines (against JuiceFS) that found machines which "permanently lost the ability to checkpoint" — [Fly.io](https://fly.io/blog/sprites-block-device/). Replit's chaos tests corrupted filesystems "within seconds" until its consistency rules were fixed — [Replit](https://frontier.replit.com/replit-storage-the-next-generation/) (via review report)
- `dm-log-writes` (for exact replay of power-cut states) is not compiled into the WSL2 kernel — earlier notes [wan_tradeoffs_and_hosts.md](../VPS%20disk%20replication%20architecture/wan_tradeoffs_and_hosts.md)

### Inferences (proposal)

**Host layout (once per host)**
1. Linux server: a dedicated partition with `mkfs.xfs -m reflink=1` (the default in recent xfsprogs; verify) mounted at `/var/lib/meshly/disks`. WSL2: create a sparse file (or a separate VHDX) inside the distro, `losetup`, `mkfs.xfs -m reflink=1`, and mount at the same path. Keep the loop file sparse, and run `fstrim` periodically so space returns to the vhdx. That space is not returned to Windows unless the vhdx is compacted, a separate known WSL issue that was not researched here.
2. Ship `mkfs.xfs` or `mkfs.btrfs` with the agent, or require `xfsprogs`. They are not installed by default in WSL Ubuntu [local measurement].

**Per VPS**
- `disk.raw`: an ext4 image created from the base image (desync-extracted).
- `snap/N.raw`: at most two immutable clones.
- `state.json`: `{gen, last_shipped_seq, last_head_etag}`, fsync'd.
- microVM: Firecracker drive `path_on_host=disk.raw`, `cache_type=Writeback`.
- Container: `losetup --direct-io=on -f --show disk.raw`, mount the device, and hand the mount to `podman run --rootfs`.

**Photo loop (every 30-60 s, plus on demand before planned moves)**
1. Check the lease. If expired (monotonic boot clock, 45 s), freeze and stop.
2. `fd2 = open("snap/N.tmp", O_CREAT|O_EXCL|O_WRONLY)`, then `IoctlFileClone(fd2, fdDisk)`, `fsync(fd2)`, rename to `snap/N.raw`, fsync the directory, `chmod 0400`. Record the clone duration as a metric; it is the VPS's write stall.
3. FIEMAP-diff `snap/N-1.raw` against `snap/N.raw`, producing changed ranges rounded to 64 KiB plus zero ranges. The first photo diffs against the base image's mapping, or ships all non-zero blocks that differ from the base.
4. Stream the changed ranges: read, check for all-zero, compare against the base-image hash, zstd (level 1-3), AEAD, append to the pack. Upload the pack (multipart for large packs, with a lifecycle rule to abort incomplete uploads). Throttle with the polite pacer.
5. PUT the manifest with `If-None-Match: *`. PUT HEAD with `If-Match`. On 412, run the fenced path: freeze and stop.
6. On success, record `last_shipped_seq=N` and delete `snap/N-1.raw`. On failure, delete `snap/N.raw`, keep N-1 as the base, and retry at the next tick. Back off, but **never** delete N-1 until a later photo is durable.
7. Heartbeat reports: the age of the last durable photo (this is the RPO the user sees), the clone stall in ms, the pack bytes, and the extent count of `disk.raw` (fragmentation alarm).

**Restore elsewhere (after the 5 min rule, gen+1)**
1. The control plane CASes the generation in Postgres, fences HEAD, and picks a target host.
2. The target fetches HEAD and its manifest chain, rebuilds `disk.raw` (base via desync extract with a seed, then packs in order, verifying SHA-256), fsyncs, and boots.
3. The first photo of gen+1 parents onto the restored seq.

**Expected bandwidth per photo (inference, unmeasured)**
- Bytes ≈ (number of distinct 64 KiB blocks touched) × 64 KiB × zstd ratio. For metadata-heavy idle writes (journal commits, logs, atime-free), likely tens of KiB to a few MiB per 60 s. At 5 Mbps (0.6 MB/s), 1 MiB takes about 2 s, so idle VPSs fit easily. A package upgrade writing 500 MiB takes about 14 min at 5 Mbps. That photo then spans many ticks, and the RPO grows to the upload time. The time-to-empty limit and throttling from the review handle this.
- Random 4 KiB writes at 64 KiB granularity amplify by up to 16×. If phase-0 data shows that hurts, track at 4 KiB from FIEMAP (it is free) and pack at 4 KiB granularity. The manifest gets bigger, but upload bytes are minimal.

**When to choose the alternatives**
- Clone stall above about 1 s on real 20 GiB images after a week: switch the image filesystem to btrfs (2-3× faster clones here), or move to dm-thin (constant ~50 ms suspend, exact 64 KiB `thin_delta`, but pool-full and metadata management).
- Directory-rootfs containers that cannot use an image file: btrfs subvolume per container, `btrfs subvolume snapshot -r` every tick, and `btrfs send -p` streams as packs. Restore needs `btrfs receive` and an unbroken chain, so the hub must periodically produce a full stream.

**Test plan (gates before promising "about a minute")**
1. **Consistency under load:** inside the VPS run fio with `verify=crc32c` and sequence-tagged writes, pgbench with fsync on, and a "write N then fsync then log N" workload. After each restore, run `fsck -n` on the ext4, start Postgres (it must recover), and check that every logged-as-fsync'd N up to the photo instant is present.
2. **kill -9 the agent** at random points: during the clone, during the diff, mid-pack upload, between the pack and the manifest, and between the manifest and HEAD. Each time, HEAD must point at a complete manifest whose packs all exist and verify, and the next run must resume correctly. Also kill the MinIO or S3 proxy mid-PUT, including a toxiproxy that drops the response after the server committed it, to test the retry idempotency of create-only keys.
3. **Power-cut simulation:** on WSL, `wsl --terminate` or `wsl --shutdown` during write load. On Linux servers, use a QEMU/KVM test host with `echo b > /proc/sysrq-trigger` or a hard VM reset, plus `dm-log-writes` replay (not available on WSL2) or dm-flakey on a server kernel. After the reboot, the local `disk.raw` must fsck clean (with cache_type Writeback) and the remote copy must restore.
4. **Fencing:** two agents with the same VPS, an old gen and a new gen. Bump gen mid-upload. Add network-partition and sleep/resume of the laptop. Assert that the old host gets a 412 and freezes within one tick or 45 s, that it never advances HEAD, and that its orphan manifests stay readable. Run against AWS S3 and MinIO separately.
5. **Clone-stall soak:** a 20 GiB image under a week of synthetic write load with 30 s photos. Plot clone ms against extent count on XFS and btrfs, and decide whether a `cowextsize` hint is needed or whether to switch to btrfs or dm-thin.
6. **Chaos at scale:** at least 5,000 cycles mixing the above, as the review specifies.

### Gaps
- No real write-rate data for idle or typical Ubuntu VPSs. Bandwidth per photo and the amplification at 64 KiB granularity need phase-0 measurement.
- No measured clone stall at 10-20 GiB or after long fragmentation.
- No measured restore throughput (S3 → sparse image) or desync extract speed.
- Firecracker/CH interaction with FICLONE while using an io_uring async block engine (whether the clone waits for in-flight io_uring writes the same way) was not verified.
