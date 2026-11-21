# 0023. A VPS moves only when another machine has room, and the newest disk wins

Status: Accepted · 2026-11-20 · Changes [0021](0021-vps-copies.md) (moving, leftovers); builds on [0022](0022-vps-write-log.md)

## Problem

Testing VPS copies on the live server with one machine (the [incident of 2026-11-20](../incidents/2026-11-20-vps-moved-to-nowhere.md)) showed three faults in how a VPS moves:

1. **It moved to nowhere.** The machine was offline for more than 5 minutes, so the control plane "moved" the VPS: it took it off the machine and made it wait for another one. There was no other machine. The VPS's own disk, the newest copy of its data, even holding a few seconds it hadn't sent, was now a leftover.
2. **It couldn't go back.** When the machine came back with plenty of room, it was not allowed to take the VPS: a machine keeping a leftover of a VPS was excluded from placing it, because the old and the new container would share a name. The VPS waited for 7 days, until the leftover was deleted.
3. **A machine that joined again clashed with itself.** The same computer, joined as a new machine, still had the old containers (made under its old identity, so not in its listings): `podman create` failed with "the container name is already in use".

Simply letting the old machine take the VPS back would be worse than all three: if another machine ran the VPS in between and saved new work, the old machine would start from its old disk and that work would be lost, without anyone noticing.

## Decision

1. **A VPS moves only to a machine with room** (`moveVPS`, `vpsTargets`). After `move_after_min`, the control plane looks for another online machine in the VPS's cloud with room for its disk, CPU and memory, and moves the VPS there in one step (new generation, placed on that machine). With none, nothing changes: the VPS stays on its machine, waiting, and the page and its activity say so once ("no other machine has room: it waits for laptop-1, and continues there from its own disk, losing nothing"). It moves later if a machine with room comes first. **Move now** says the same instead of moving it to nowhere.
2. **Once moved, it stays** (as in 0021). A VPS doesn't go back to its old machine just because that machine returned: every move restarts it.
3. **The hub remembers which placement saved last** (`vps.written_gen`): the generation whose machine sent the newest accepted copy or log batch. The disk of that placement holds everything the copies hold, and maybe more (what it hadn't sent). Every spec carries it as `adopt_gen`.
4. **A machine that keeps the newest disk can take the VPS back, and continues from it.** When a VPS is placed or moved, a machine that keeps its leftover is allowed (if its agent says it can set older disks aside, `vps_set_aside`), and the one keeping the disk of `written_gen` comes first: the VPS continues there from its own disk and loses nothing. Its leftover row goes when it is placed there.
5. **The agent decides about every disk it finds by its placement** (`owner.json`, `diskVerdict`):
   - its own placement's disk: used, as always;
   - the disk of `adopt_gen`: **continued from** (adopted): it becomes this placement's, and its copies and log go on from where they were;
   - any other (older than the copies, or of unknown placement while copies exist): **set aside**: its folder is renamed `<id>.old-g<gen>-<time>`, kept 24 hours, and the VPS is restored from its newest copy.

   A container made for an older placement, or by this computer under an identity it had before it joined again, is stopped and removed first, so the name is free. Copies and log batches go to the hub **only from the placement's own disk**: an older disk can never be sent as the newest.
6. **A leftover is kept while it may be the newest disk.** Its time (`leftoverKeep`) starts only once a newer placement has sent a copy or a batch (`written_gen > generation`). A VPS is never listed for removal on the machine it runs on, and the agent ignores such a removal anyway.
7. **The agent checks its store** every 30 seconds: one that was unmounted or deleted under it is opened again, instead of disks being made in a plain folder that can't clone.
8. **Old disks take as little room as they can.**
   - A leftover goes **a day** (`leftoverKeep`) after a newer placement has saved, not 7 days after the move. A set-aside disk goes a day after it was set aside (`setAsideKeep`).
   - The room a machine reports for new disks keeps space for the disks of the VPSs running there to grow into, but not for old disks (leftovers, set-aside): they never grow, and what they hold is already out of the free space. So old disks are counted exactly once.
   - When a store has less than 5 GB free (`reclaimBelowMB`, checked every minute and before a disk is made), set-aside disks are deleted before their day is up, oldest first. Leftovers are never deleted by the agent on its own: one may be the newest disk its VPS has; the control plane says when it goes.
   - A deleted VPS's log batches are deleted at the next clean-up, as its packs are, instead of 6 hours later.
9. **The page says where the data is, in plain words.** While its machine is offline: "laptop-1 is offline. Your data is safe. The platform has everything it saved up to 2 minutes ago; anything newer is on laptop-1's own disk", then either where it would restart and when (`move_to`, `move_at`), or that no other machine has room so it waits and loses nothing (`held`). While it waits for a machine: where its newest disk is (`newest_on`). While it is placed: "Continuing from its own disk" (`continues`) or "Restoring". The stat is **Last saved** (`saved_at`: the newest copy or batch). After a move, its page says so for a day. There is no email yet: the page and its activity are where people find out.

## How the "newest disk" check works, with examples

`written_gen` changes only when the hub accepts a copy or a batch, and only the machine holding the VPS's current generation can send one (fencing, 0021). So:

| What happened | `written_gen` | laptop-1's disk (placement 1) | Result when it returns to laptop-1 |
|---|---|---|---|
| laptop-1 saved last, then went offline; laptop-2 restored but saved nothing | 1 | the newest, plus what it hadn't sent | continues from its own disk: **nothing lost** |
| laptop-2 ran it and saved its work | 2 | older than the copies | set aside; restored from the newest copy with laptop-2's work |

A disk is adopted only when its placement is exactly `written_gen`; anything unsure is restored instead, which can lose at most the seconds the old placement never sent, never newer work.

## What it costs

- **With no other machine, the VPS is down until its machine is back.** It loses nothing, but it isn't running. More always-on machines are the cure.
- **Disk space:** a machine may hold an old disk and a new one of the same VPS for up to a day (set aside, less when it runs short of room), and a leftover for as long as it may be the newest disk plus a day.
- **Once moved, a VPS stays,** even on a machine that is often offline. Its owner can move it somewhere better, losing nothing ([0024](0024-vps-planned-move.md)).
- An older agent (without `vps_set_aside`) never gets back a VPS it keeps a leftover of: it would take that disk for the VPS's own. Upgrade agents to let VPSs come back.
