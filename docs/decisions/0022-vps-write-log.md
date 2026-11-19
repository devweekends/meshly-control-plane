# 0022. VPS write log: every saved write to the hub within seconds, photos as the fallback

Status: Accepted · 2026-11-19 · Builds on [0021](0021-vps-copies.md) · Research: `reports/VPS disk write log and bitmap.md`

## Problem

With [0021](0021-vps-copies.md), a VPS's disk is photographed every minute and what changed goes to the hub. A laptop that dies loses everything since its last photo reached the hub: about a minute, plus however long the upload of that photo took. People asked for "no data loss". The research found what that can honestly mean: on home internet (5-30 Mbps up, 60-310 ms to a hub), a VPS can lose only the last seconds of writes while its upload keeps up, at no cost to its disk speed ("Fast"); losing nothing a program confirmed needs every fsync to wait for a nearby hub ("Safe", which needs a hub in Mumbai: not this decision).

## Options

| Option | Good | Problem |
|---|---|---|
| Photos every few seconds | Code we have | A freeze forces the whole ext4 journal out; seconds-old copies of a busy disk resend the same blocks over and over |
| **A userspace NBD server in the agent logging every write** | Works on WSL2's kernel (the only way that does: no ublk, DRBD, dm-era or dm-log-writes there); measured as fast as or faster than the loop device | Our process is in the disk's path: it must survive agent restarts and memory pressure |
| md RAID1, loop leg plus NBD write-behind leg | The VPS keeps running if our logger dies | Limited to the loop device's speed; its bitmap adds synchronous writes; write order on the slow leg not shown anywhere |
| ublk, dm-era, blksnap, dattobd | Faster or kernel-native | Missing from WSL2, out of tree, or archived |

## Decision

1. **A VPS's disk is served through NBD by the agent** (`internal/nbd`) wherever the machine can (root, the nbd module; `-vps-write-log`, on by default). The device is attached over generic netlink and named after the VPS (`/sys/block/nbdX/backend` = `meshly-vps:<id>`). The kernel holds its I/O for 10 minutes when the agent goes away (`dead_conn_timeout`) and resends unanswered requests after 90 s (`timeout`), so a restarted agent takes the device over (`NBD_CMD_RECONFIGURE`) and the VPS never notices. A server that stops on its own is taken over again; if that keeps failing, the VPS is stopped rather than left on a disk nobody serves. The agent is marked `PR_SET_IO_FLUSHER` and the device's dirty pages are capped (256 MB, strict), against the deadlock of a disk served from the same machine. Machines without NBD keep 0021's loop device and photos.
2. **Every write, trim and zeroing is appended to the VPS's write log** (`internal/wlog`) before the image changes, in the order the device got them. Segments of 64 MiB; records 8-byte aligned with a CRC32C. The log is not fsynced: a flush fsyncs the image, which is what makes an acknowledged write safe on the laptop, and the log is synced only when the VPS stops cleanly. A log record the file ends inside is a torn tail and is cut; a damaged whole record is never skipped.
3. **Every 2 seconds (or once 4 MiB waits) the agent sends a batch**: the records a completed flush covered that the hub lacks (never later ones, so the hub never holds a write the laptop could still lose), merged so each 4 KiB block goes once with its newest bytes, and trims and zeroings as zero ranges. It is sealed with the VPS's key (AES-256-GCM, flate first) and bound to the VPS and its place in the log. The control plane takes a batch only from the machine with the VPS's current generation, only on top of a copy, and only if it follows its newest record with nothing missing; a retry is harmless.
4. **Photos are taken between two writes**, with no filesystem freeze, and know which log record they hold. With the log running they go to the hub as copies every 15 minutes, or after 1 GB of batches, to keep restores short. A restore is the newest copy, then the batches after it, in order.
5. **When the log can't go on, one fallback**: the log passed its ceiling (8 GiB or a tenth of the store's free room; or its oldest record is 6 hours old), it is damaged, the computer restarted without stopping the VPS cleanly (a new boot id), the hub misses part of it, or a log write failed. The log starts over and a photo goes as a copy marked `log_reset`: the hub then forgets any batch past the photo in the same transaction, since the new log may reuse their numbers. The laptop's disk wins (Fast mode). The hub's copy is never half-updated: a copy or a batch counts only once whole.
6. **When the upload can't keep up, the disk can be slowed**: a VPS's lag budget (30 s "protect my data", 300 s by default, or 0 "keep me fast") slows its writes to 80% of what the upload carries once the backlog would take more than 70% of the budget to send. With 0 it is never slowed and falls back to photos at the ceiling.
7. **The dashboard shows how far behind each VPS is**: live (every write within seconds), seconds behind, bytes waiting, upload rate, and whether its disk is slowed (reported by the agent at each sync).

## How this differs from the research report

- **The hub is the control plane, in Sydney, for now.** The report recommends a separate hub in Mumbai; for Fast mode Sydney only adds about 0.3 s. Safe mode and the Mumbai hub come later.
- **The hub never merges batches into copies.** Copies (photos every 15 minutes) do that job, so the chain of copies stands alone and batches only ever apply after the newest one. That is why the report's "change 2" (never skip a block whose bytes didn't change) is not needed here: copies are compared with the last copy the hub has, exactly what the restore starts from.
- **One object per batch.** At 1,000 busy VPSs that is about 1.3 billion requests a month (≈ $6,500 at S3 prices). Before the fleet grows past a few hundred VPSs, the hub must write one object for all VPSs every 1-2 s (the report's group commit, ≈ $13 a month).

## What it costs

- Up to a few seconds of saved writes can be lost when a laptop dies while its upload keeps up (a flush, the 2 s cadence, the upload); more when it can't, shown live and bounded by the lag budget. Writes no flush covered are lost, as on any disk.
- A laptop SSD that ignores flushes can lose writes it confirmed; after such a crash its disk still wins.
- Our process is in the disk's path. If the agent is gone for more than 10 minutes, the VPS's disk fails (its filesystem goes read-only) until it is restarted.
- The image is written twice (image and log); measured cost about 8% of random-write IOPS; the log's own fsync is avoided because it measured 2.4 → 8.8 ms per fsync.
- Batches and copies both carry changed data: about twice the upload of photos alone for data changed between copies.

## Tests

- `internal/nbd`: the protocol against an in-test client (order, flush sharing, FUA, errors, stop, lost connection, races), and on a real kernel: ext4 on the device, its server stopped while mounted, a synced write that waits, a new server taking over, e2fsck clean; 20 attach/detach cycles.
- `internal/wlog`: random histories replayed batch by batch, equal to the disk at every cut; torn tails vs damage; a fuzzer for the batch decoder; sealing.
- `internal/agent`: ship and restore byte-for-byte (including a block written and written back between copies, and unflushed writes not sent); every fallback (ceiling, a restart whose log numbers fall below the hub's, a hub that lost batches); slowing and lag; on a real kernel, ext4 through an agent restart and a move with every fsynced file intact; and the log replayed to dozens of flush points, each mounting with every fsynced file whole and e2fsck clean. Deliberately broken versions of the code (no `log_reset`, a restore that skips batches, a server that drops 1 write in 50) fail these tests.
- `internal/cp`: batches in order, gaps, retries, fencing, restore maps, clean-up, `log_reset`.
