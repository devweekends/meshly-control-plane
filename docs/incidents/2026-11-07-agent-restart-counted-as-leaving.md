# Restarting an agent moved its apps

2026-11-07 · Status: Fixed in the agent, not yet released

## What happened

Installing a new agent on the community machines caused failovers. A copy of `multivendor-api` was marked lost, and new copies started elsewhere. Anything the old container had written was lost with it.

## Cause

When systemd restarts the agent, it stops cleanly and sends `leaving` on its way out. The control plane treats that as the machine going away for good: offline at once, apps move at once. It can't tell an upgrade from someone leaving.

## Fix

Fixed in meshly-agent on 2027-01-01 (`internal/agent/stopping.go`), from the first release that has it. When the agent stops, it asks systemd why. Only a stop of the service (`meshly leave`, `systemctl stop`) and the computer shutting down say `leaving`. On a restart or an update it says nothing, leaves the apps' containers running, and the new agent takes them over. Lab sessions still end with the agent: their VMs are its children.

**The first update to that release still moves apps once**, because the old agent is the one that stops.

## What we learned

An agent from before the fix costs each app on its machine a failover at every upgrade: upgrade those one at a time, and expect the failovers.
