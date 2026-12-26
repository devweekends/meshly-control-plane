# 0054. VPS moves after the move test: restores that go on, planned moves that copy first, a VPS that can't start moves

Status: Accepted · 2026-12-27 · Builds on [0021](0021-vps-copies.md) (copies), [0022](0022-vps-write-log.md) (the write log and the lag budget), [0023](0023-vps-stays-put-newest-disk-wins.md) (a VPS moves only where it loses nothing), [0024](0024-vps-planned-move.md) (planned moves) and [0041](0041-vps-moved-away-before-switch-off.md) · Code: `internal/agent/restore.go`, `internal/agent/prefetch.go`, `internal/agent/diskserver.go`, `internal/cp/vpsmove.go`, `internal/cp/vpscopies.go`, `internal/cp/vps.go`

## Problem

The VPS move test of 2026-12-25 moved VPSs between three lab machines on a home link, cut links, killed agents and counted what was lost. [0051](0051-vps-fence-keeper.md) fixed what it found about the fence. It found more:

1. **A restore that stopped started again from nothing (C9).** A restore downloads a VPS's newest copy: about 7 minutes a GB on a 20 Mbps line. A try that stopped (the link dropped, the agent restarted, or its 3 hours were up) threw the image away. A copy too big for its machine's link never came back.
2. **A planned move downloaded the whole disk while the VPS was stopped (O-9).** 431 to 454 s of downtime for a VPS with 1.09 GB used, 418 s of it the download. A 20 GB VPS would be down for over 2 hours.
3. **A VPS its machine can't start stayed there for good (O-5).** The machine was online, so nothing moved it. In the lab one waited 67 minutes, failing once a minute, while another machine had room. Its error said "restarting the machine frees it", which the owner of a VPS on someone else's machine can't do.
4. **The lag budget wasn't held (F-2).** With a 30 s budget the lag reached 74 to 119 s, while the page said the VPS was throttled. The throttle's idea of the upload speed came from each upload's own speed, 2 to 10 times what really left, and once over the budget the backlog shrank at most 20% of the upload speed.
5. **Smaller ones.** The hub kept everything a VPS wrote in the last 6 hours (O-3). A machine went on serving the disk of a VPS whose container was gone (O-4). The page's lag was one report old, so it said less than could be lost while the lag grew (O-6). After a hard cut, a paused VPS could wait up to 2 minutes after the network was back (O-10). Two lab runs lost an hour because a disk's device name was the same for every placement of a VPS, so a machine couldn't tell its own device from another's in the same kernel (LA-1, LA-2).

## Options

For restores that stopped:

1. **Keep the restore's progress beside the image** (chosen): the map of the copy the image is being made into, and how many of its packs are in. The next try fetches what is still missing, and for a newer copy, only what changed.
2. Raise the time limit. A dropped link or an agent restart still starts it over.
3. Start the VPS at once and fetch blocks as it reads them (a lazy restore). The best downtime, but a big change, and on a home link every first read of a block waits for a round trip to the hub. Maybe later.

For planned moves:

1. **The new machine restores the VPS's copy ahead, while the VPS runs on** (chosen), and catches up with the copies it sends meanwhile. The VPS stops only when the new machine holds the newest; then the move needs only what the last copy changed.
2. Live migration (CRIU), memory and all. Fragile in containers and on WSL; not now.
3. Use an older disk of the VPS that the new machine still has as the base. It only helps when there is one, and option 1 covers the case anyway.

For a VPS that can't start:

1. **The platform moves it after 10 minutes of failing with nothing gained, when its machine saved nothing of it** (chosen). That loses nothing: it restarts from the same copy it was restoring. The owner's Move also works on a failed VPS.
2. Move it after a few failures whatever its machine saved. That would throw away what it wrote there.

For the lag budget:

1. **Pace writes by what really leaves and by how far over the budget it is** (chosen), as the test report suggested.

## Decision

### Restores go on from where they stopped (C9)

- Beside `disk.img`, a restore keeps `restore-map.json` (the map of the copy it is making) and `restore.json` (its packs to write, in order, and how many are written and synced). The map is written first and the notes carry its sha256, so notes whose map isn't there are not trusted.
- What the image holds, by the notes: zeros outside the map's blocks; each block of the map as the map has it, except the blocks of the packs not written yet. Blocks about to be zeroed are in the notes first (`Dirty`), and a fresh start drops the notes before it empties the image, so a power cut at any point leaves notes that are true.
- The next try plans from the notes (`planRestore`):
  - the same copy: only the packs not written yet;
  - a newer copy: only the packs with a block whose place changed (by pack and position), and the blocks that became zeros are zeroed;
  - from the start when the size differs, the notes don't check out, or the write log was being applied and the copy is newer.
- Each pack is asked for up to 6 times, 5 s, 20 s, 45 s and then a minute apart. An answer that the VPS is fenced, or that the pack is gone, stops the try at once. Three packs are fetched at a time; they are written in order.
- No overall time limit. Each request has its own 10 minutes, and a try that stops keeps what it wrote.
- Then the write log, as before (0022). A try that stops while applying it applies the whole log again: applied in order from any point, it ends the same.
- The VPS's page says how far it is ("Restoring … 420 of 940 MB (45%)"), and the agent logs its speed and the time left every 30 s.

### Planned moves copy first (O-9)

- An agent that can says so (`vps_can` has `precopy`). A planned move to such a machine is marked `move_precopy`. A failed VPS is down already, so it isn't: its machine sends what it saved at once.
- **The new machine fetches ahead.** The control plane lists the VPS to it (`SyncResponse.VPSPrefetch`: the VPS, its placement, its copy key, its size, its newest copy). The machine restores the packs into a folder of its own, `<store>/<id>.pre`, reading the copies at the VPS's current placement: the control plane lets it (`copyReaderOf`), but it can't write them. It reports the newest copy it holds in full, how far it is with the next, and why a try stopped (`VPSPrefetchReport`). At most 2 at once; it tries again 30 s after a try that stopped or to catch up with a newer copy.
- **When the VPS stops.** The control plane keeps what the machine said (`move_ready_seq`, `move_doing`). Its old machine drains the VPS (stops it, sends a last copy) once the new machine holds the newest copy; or one copy behind, after an hour (a VPS that changes a lot sends copies about as fast as a slow link catches up); or after 6 hours, however far it got. The hour in which a planned move must finish (`plannedMoveMax`) counts from then. A move with a warning first (0041) copies during the warning and stops at its time.
- **The move.** When the VPS is placed on the new machine, the folder becomes its disk's folder, and the restore goes on from it: only what the last copy changed.
- **Room.** From the moment the move is planned, the control plane counts the whole disk against the new machine's room. The agent adds back what the folder holds in its room report, so it isn't counted twice.
- A move called off, finished elsewhere, or no longer listed stops the fetching. The folder goes in the 10-minute sweep. A machine that goes offline during the copy is moved as any offline machine is, to the planned machine if it has room.
- Agents without `precopy` move as before: stop, send, download.

### A VPS that can't start moves (O-5)

- The agent reports since when its tries to make or start a VPS have failed with nothing gained (`failing_since`). A restore that wrote something counts as a gain, so a slow restore isn't "failing".
- The control plane moves a VPS from its copy when it has been failed for 10 minutes, its machine is online, that machine saved nothing of it at this placement (`written_gen < generation`), and it hasn't moved this way 3 times in a row (counted in `fail_moves`, reset when it runs). It goes to the planned target of a move if there is one, or to the best machine with room.
- The owner's **Move** works on a failed VPS: at once from its copy when its machine saved nothing of it; otherwise as a planned move, its machine sending what it saved first. The agent drains such a VPS from its own disk with no container.

### The lag budget is held (F-2)

- What leaves is measured over the wall clock: the bytes the last uploads cleared over the last 30 s (or a quarter of the budget, if longer), counted from the start of the first of them. Waits between uploads and a link shared with a copy count. It is known once a big upload (sent because much waited) is among them; small ones go at the VPS's pace, not the link's.
- The pressure is how far into the budget the VPS is: by its lag, or by how long its backlog takes to leave, whichever is more. Past 70% of the budget, writes get 80% of what leaves, less the further over they are, down to 64 KB/s at the budget. So once slowed, the backlog always shrinks.
- A write is never held more than 20 s (the kernel gives up on a request after its timeout).
- Batches are small enough that one upload takes at most a quarter of the budget, so the lag doesn't grow by a whole big upload before the hub has any of it.
- A copy that is due waits, up to an hour, while the log is behind, so the two don't fight for the link.

### Smaller ones

- **O-3:** a log batch that a newer copy holds is deleted 30 minutes later, not 6 hours. A restore lists the batches after the copy it restores, and only the machine restoring can send a newer copy, so none it needs is marked unused while it runs. Packs keep their 6 hours: a planned move's new machine reads them while the VPS sends newer copies.
- **O-4:** the agent closes the disk of a VPS it no longer has: not listed for it, and no container.
- **O-6:** while the hub is behind (a lag of 5 s or more), the page adds the time since the report to the lag, so it never says less than could be lost.
- **O-10:** while the machine has VPSs, the agent tries the control plane and its tunnels again at most 8 s apart: a wait of 4 s, plus a random part of up to 4 s.
- **LA-1, LA-2:** a VPS disk's device is named by the VPS and its folder (`meshly-vps:<id>@<8 hex digits of the folder>`), so an agent tells its own device from another agent's in the same kernel, and an old placement's from a new one's. Devices named the old way are still found.
- The agent logs more of what it does: a VPS resumed after a fence, each step of a drain, and a restore's progress.

## Why

- A download of hours must survive what happens in hours: dropped links, restarts, a newer copy. Keeping the notes beside the image costs two small files.
- Most of a disk doesn't change between a copy and the next. A planned move that fetches it first is down for about what changed in the last minutes, not for the whole disk.
- A VPS whose machine can't start it, and saved nothing of it, is the same as one whose machine is gone: moving it loses nothing. The 10 minutes leave room for a machine that is only slow, and the limit of 3 stops a VPS from moving round machines that all fail.
- The owner set the budget as "at most this much lost". The throttle has to work from what really leaves, or it doesn't hold.

## What it costs

- A planned move takes space on the new machine for the whole disk from the start, and the new machine downloads the disk once ahead and then what changed. Copies the VPS sends during the copy are downloaded as they come.
- More for the control plane to keep: five columns on `vps` (`move_precopy`, `move_ready_seq`, `move_doing`, `failing_since`, `fail_moves`).
- Only new agents copy first. Machines with older agents keep the old, longer moves until they update.
- A failing VPS can move to a machine that fails too, at most 3 times in a row; then it waits for its owner.
- A slowed VPS writes slowly. With a tight budget on a slow link, programs that write a lot slow to the link's pace. That is what the budget says.
- Not done here:
  - starting a VPS before its disk is all there (a lazy restore);
  - live migration;
  - mounting VPS disks with `errors=remount-ro` and a shorter wait for a dead disk server;
  - checking whether a VPS's WireGuard tunnels stay up after its agent dies;
  - the write stalls of O-1 and O-2 (cause not found);
  - in a lab where agents share one Podman, setting aside an older disk still removes another agent's container of the VPS (it is how a machine cleans up its own container from before it joined again).
