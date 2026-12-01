# 0041. A machine's owner moves its VPSs away before switching it off, with a warning

Status: Accepted · 2026-12-01 · Builds on [0024](0024-vps-planned-move.md) and [0037](0037-vps-rescue-setup-metadata.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (items 3 and 4)

## Problem

When a volunteer switched their laptop off, its VPSs moved only after the machine had been offline for their `move_after_min`, from their newest copy (0021, 0022). Their programs restarted, and anything not yet sent stayed behind on the old disk. A planned move (0024) loses nothing, but only a VPS's owner could ask for one, and it started at once. Programs inside had no warning: EC2 announces scheduled events ahead of time.

## Decision

**Move its VPSs away** is a button on a machine's page, for its owner, and anyone who manages its organization's machines (`POST /api/v1/machines/{id}/move-vps`). Every VPS on the machine that can move gets a planned move to the best machine with room, starting in 10 minutes (`moveWarning`). The answer says what moves where, and what can't and why: no other machine has room, it has no copy yet, it is moving already.

**The warning.** `vps.move_at` holds when the move starts. Until then:

- its spec doesn't say `drain`, so the VPS runs on;
- its metadata file says `"maintenance": {"kind": "planned_move", "at": <move_at>}` (0037), so programs inside can get ready;
- its page says when it moves, and why, with **Move now** and **Cancel move**;
- its activity says the machine's owner asked. VPS owners see that the machine's owner asked, not who they are.

When `move_at` passes, the scheduler starts the move (`finishMoves` → `startMoveNow`). From then on it is a planned move as in 0024: drained, its last copy sent, restored on the other machine, nothing lost. The hour a planned move has to finish counts from when it starts. Cancelling leaves the VPS where it is; once that machine is off, it moves from its newest copy as before.

## Why

Most switch-offs are known ahead: the end of a day, an update, taking the laptop away. A warning and a planned move turn a crash move, where programs restart and the last writes may stay behind, into one that loses nothing. Ten minutes gives programs time to finish a job or close connections, and still fits before a laptop is closed.

## What isn't built

- The desktop app doesn't yet notice Windows going to sleep, shutting down or updating, and ask for this by itself. Windows gives an app about 2 seconds before sleep, far less than a move needs; an update or shutdown can be delayed only a little. That needs testing on real laptops first.
- No email to VPS owners: their page and their programs are told.
- Stopping sharing (removing the machine) still moves VPSs from their newest copy. Move them away first.
