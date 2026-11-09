# Following an app's logs closed its tunnels

2026-11-07 · Status: Fixed

## What happened

Apps went offline whenever someone kept an app's Logs page open.

## Cause

While logs are followed, the agent "kicked" its sync loop every 2 s, ending the held request and sending a new one. The control plane holds a sync for 10 s, so no sync ever completed. After 60 s with no successful sync, the agent fenced itself: it closed its tunnels, as it should when it has lost contact.

On a slow machine, a kick buffered while Podman was being read also cancelled the next request at once.

## Fix

Commit `9d7b5a7`:

- The control plane holds a sync for only 1 s while the machine has a followed app (`holdFor`, tested by `TestFollowingLogsShortensTheHold`).
- The agent no longer kicks for following, and `syncOnce` drains a stale kick.

## What we learned

The timers in the sync protocol depend on each other. Cancelling a request is not the same as completing one, and a safety mechanism (fencing) turned a logging feature into an outage. The timers are listed together in `contracts/agent-protocol.md` so they can be reasoned about as a set.
