# A VPS paused a minute after its write log started: its own lag figures stopped every sync

2026-11-19 · Status: Fixed (before release)

## What happened

Trying the write log (decision 0022) end to end on the local stack, a VPS whose disk was served through NBD was paused about 57 seconds after its disk was attached, twice in a row: the agent logged `paused: no word from the control plane for 1m0s`, though the control plane was up and answering. Its saves stopped until the agent was restarted.

The same run showed a second fault: no batch reached the hub, and the VPS's copy number climbed by one every 5 seconds.

## How we found it

The unit tests passed: they call the shipper and the photos directly, without the agent's sync loop, and they refresh the spec from the fake hub before each step. Only the dev stack ran the sync loop, the watch loop and the shipper together.

The pause came at the same distance from the disk's attach every time, which pointed at something the disk server started. The watch loop compares a key of the agent's report with the last one sent and, when it differs, ends the held sync early so the control plane hears at once. The VPS reports now carry how far behind the disk is (`lag_ms`, `backlog_bytes`, `upload_bps`), which change several times a second: every held sync was cut short and none ever finished, so after 60 s the VPS was paused (fencing, 0021). It had happened before with log lines ([2026-11-07](2026-11-07-following-logs-closed-tunnels.md)).

The copies came from the shipper and the copy loop deciding whether the hub had a copy from the spec's `copy_seq`. A copy doesn't change the desired state's version, so the spec says so only at a later sync: until then the agent believed there was none, sent no batch, and took a new "first" copy every round.

## Fix

- `reportKeyOf` leaves the moving figures out of the report's key; they still go with every sync, at most `-hold` apart. A change of disk mode or of slowing still ends the held sync. `TestReportKeyIgnoresMovingFigures`.
- The disk server knows itself whether the hub has a copy (`hasCopy`: from `copy.json` when it is attached, set when a copy is committed), and doesn't wait for the spec. `TestWriteLogDoesntWaitForTheSpec` keeps the spec's `copy_seq` at 0 after the first copy and checks batches go and no other copy is taken; the old code fails it with 6 copies.

## Lesson

Anything that changes on its own (rates, lags, counters) must never be part of what makes the agent report early. A dev-stack run with the real loops together finds what tests of one piece at a time can't.
