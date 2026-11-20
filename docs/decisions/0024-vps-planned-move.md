# 0024. Moving a VPS to another machine, losing nothing

Status: Accepted · 2026-11-20 · Builds on [0023](0023-vps-stays-put-newest-disk-wins.md)

## Problem

Since [0023](0023-vps-stays-put-newest-disk-wins.md) a VPS stays where it lands: it moves only when its machine has been offline long enough and another machine has room, and it never goes back by itself. So a VPS can end up on a laptop that is often offline and stay there, down every time the laptop sleeps. Its owner had no way to move it while its machine was online (**Move now** was only for a machine that is offline, and loses the last seconds its machine hadn't sent).

## Decision

1. **Its owner can move a VPS whose machine is online** (`POST /api/v1/vps/{name}/move`, `{"to": "laptop-2"}` or nothing for the best machine with room). The page's Settings lists the machines it could go to, best first, each with how much of its life it has been online.
2. **Nothing is lost**, because the old machine finishes first (a *drain*, `vpsmove.go` and the agent's `vpsdrain.go`):
   1. the control plane records the move (`vps.move_to`) and the VPS's spec says `drain`;
   2. its machine stops it (and keeps it stopped), closes its disk cleanly, and sends one last copy. A stopped disk holds every write, so that copy holds everything the VPS saved; if the disk had a write log, the copy starts the hub's log over, so no older batch is applied on top of it;
   3. its report says `drained`, with that copy's number;
   4. once that copy is still the newest, the scheduler moves the VPS to the chosen machine (or, if that one has no room any more, to the best one that has; with none, the move is called off and it starts again where it was). It is restored there from that copy. Its old machine keeps its disk, the same as that copy, as a leftover ([0023](0023-vps-stays-put-newest-disk-wins.md)).
3. **It can be cancelled** until it moves (`DELETE …/move`, **Cancel move** on the page): the VPS starts again where it was. A move not done within an hour is called off the same way. If its machine goes offline meanwhile, the usual offline move (0023) takes over.
4. **The page suggests it** when the VPS's machine has been online less than 80% of its life and another machine with room has been online at least 15 points more: "laptop-1 has been online 62% of the time; laptop-2, 99%. Moving loses nothing." **Not now** hides the suggestion for a week.

## Why a drain, not a live move

A live move (copy the disk while the VPS runs, then a short pause for the last changes) would be down for seconds instead of minutes. It needs the new machine to fetch the copy before it owns the VPS, and a second, short catch-up, which the fencing (generations, 0021) doesn't allow today. The drain reuses only what exists: stop, copy, move, restore. Its cost is downtime, which the owner chooses, and it can lose nothing.

## What it costs

- **The VPS is down while it moves**: the stop, the last copy (what changed since the last photo, up to 15 minutes of writes) and the restore on the new machine (its whole used disk). A few minutes for a small disk on a home connection, longer for a big one.
- The last copy sends again blocks that already went in log batches since the last photo.
- No email yet: the page and its activity say it moved.
