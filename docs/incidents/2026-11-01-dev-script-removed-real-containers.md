# The dev script could remove real containers

2026-11-01 · Status: Fixed

## What happened

`scripts/dev-up.sh` removed every container whose name started with `fyp-`. On a PC that also runs the real desktop agent, those containers are real apps belonging to other people, and they carry the same prefix.

## Cause

The script matched on the name prefix, which every agent uses, instead of on which machine owned the container.

## Fix

The script now removes only the local test machines' containers.

## What we learned

**`dev-up.sh` must never remove containers other than the local machines'.** Local tooling shares a Podman with real agents, so cleanup has to be scoped by owner, not by name.
