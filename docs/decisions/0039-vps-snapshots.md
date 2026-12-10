# 0039. Snapshots: a VPS goes back to a moment it was saved at

Status: Accepted · 2026-12-01 · Builds on [0021](0021-vps-copies.md), [0022](0022-vps-write-log.md) and [0023](0023-vps-stays-put-newest-disk-wins.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (item 29; section E6)

## Problem

A VPS had no way back. A bad upgrade, a deleted folder or a broken config stayed broken. The copies (0021, 0022) kept only the newest state, for moves, never an older one. EC2 has snapshots: keep the disk as it is now, and go back to it later.

## Options

| Option | Good | Problem |
|---|---|---|
| Pin the newest copy as it is | Nothing new on the machine | With the write log the newest full copy can be 15 minutes old: "now" wouldn't mean now |
| **Ask its machine for a copy at once, and pin that** | Exactly now: the photo is taken after the request | A new request in the spec, and agents that understand it |
| Restore a snapshot into a new VPS | The original stays as it is | Copies are sealed with each VPS's own key, and packs belong to one VPS: keys and packs would need sharing, and clean-up reference counts |
| **Roll the same VPS back** | Reuses the move-and-restore path; its links, name and settings stay | The VPS restarts |

The owner chose: exactly now, rolling back the same VPS, free for now with limits, and a daily schedule they can switch on.

## Decision

**Taking one** (`POST /api/v1/vps/{name}/snapshots {"name": …}`, name optional, up to 60 characters):

- It needs a VPS that is running or stopped, not moving, with its machine online and an agent that lists `snapshot` in `vps_can`.
- `vps.copy_now` goes up, and a `pending` row goes into `vps_snapshots`. While one is pending, the spec carries `copy_now`. The agent then sends a copy at once (`copyIfDue`), not at its usual time. The copy says which request it answers (`VPSCopy.now`), unchanged copies too.
- When that copy is recorded, the snapshot is pinned: the copy's full map (every block's pack) is kept in its row, with `taken_at`, and it is `ready`.
- A snapshot whose copy hasn't come within 10 minutes is `failed`.

**Keeping its packs.** One rule decides which packs go: `markUnused` marks the packs that neither the newest copy nor any snapshot holds. Checkpoints, full copies, deleting a snapshot and rolling back all use it. Before this, a full copy marked every older pack unused, which would have deleted a snapshot's data. A deleted VPS's snapshots go with it.

**Rolling back** (`POST /api/v1/vps/{name}/snapshots/{id}/restore`) needs a VPS that is running, stopped or failed, with its machine online. In one transaction:

- the snapshot's map becomes the newest copy (`copy_seq + 1`). Its `log_seq` is the hub's newest record, so no log batch is replayed on top, and the new placement's log goes on after it;
- the VPS gets a new placement on the same machine, which wrote that copy (`generation`, `written_gen`). Its state is `creating`, or `stopped` if it is off;
- its open lease ends, and packs only the abandoned timeline held are marked unused.

Its machine sees a newer placement. It stops the old container, sets the disk it has aside (kept a day, decision 0023), restores the newest copy (the snapshot) and starts it. Nothing new on the agent: this is the move path. Rescue mode and settings stay as they were.

**Daily snapshots** (`daily_snapshots` in Settings, off by default): one about every 24 hours for a VPS that is running or stopped with its machine online. A failed one is tried again after an hour. The newest 7 ready ones are kept.

**Limits, free for now:** 7 snapshots of one's own per VPS (failed ones don't count), plus the 7 daily ones. Their storage shows on the page with the VPS's copies.

## Why

The copies already hold every block's newest pack. A snapshot is the same map kept on purpose, so taking one costs only the blocks that change afterwards. Rolling back through a new placement reuses the safest path there is: the one every move takes, which never trusts a disk that isn't the newest.

## What it costs, and what isn't built

- Storage: a snapshot keeps the blocks that change after it, sealed. Not billed yet.
- Rolling back restarts the VPS. The old disk stays aside on its machine for a day, but there is no button to go back to it.
- No new VPS from a snapshot: copies' keys and packs belong to one VPS.
- No snapshot while its machine is offline: it needs a fresh copy from it.
- Snapshots of a VPS on an agent that predates this are refused.
