# Restarting an agent moved its apps

2026-11-07 · Status: Open

## What happened

Installing a new agent on the community machines caused failovers. A copy of `multivendor-api` was marked lost, and new copies started elsewhere. Anything the old container had written was lost with it.

## Cause

When systemd restarts the agent, it stops cleanly and sends `leaving` on its way out. The control plane treats that as the machine going away for good: offline at once, apps move at once. It can't tell an upgrade from someone leaving.

## Fix

Not fixed yet ([Phase 0](../roadmap.md#phase-0-safe-for-strangers)). Only `ccloud leave` and a real shutdown should say goodbye. A restart should leave the containers running and reconnect.

## What we learned

Every agent upgrade currently costs each app on that machine a failover. Until this is fixed, upgrade machines one at a time, and expect the failovers.
