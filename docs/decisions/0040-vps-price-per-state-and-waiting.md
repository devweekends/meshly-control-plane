# 0040. What a VPS costs in each state, and what its owner can do while it waits

Status: Accepted · 2026-12-01 · Builds on [0023](0023-vps-stays-put-newest-disk-wins.md), [0038](0038-vps-resize.md) and [0039](0039-vps-snapshots.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (items 34 and 35)

## Problem

A VPS waiting for a machine with room said why, but offered nothing to do about it. Its page didn't say what each state costs, so owners couldn't tell whether a stopped or waiting VPS was still billed.

## Decision

**While it waits**, the notice offers two choices:

- **Pick a smaller size.** This opens Settings, where a resize (0038) needs no room while it has no machine. A smaller size fits more machines.
- **Stop waiting.** This switches it off. Its copies and snapshots stay, and starting it later waits again.

The notice also says that waiting costs nothing.

**Prices per state**, in a "What it costs" card on its Settings tab where VPSs are billed (the community cloud):

- running: its credits a minute;
- stopped: free, with its disk and copies kept;
- waiting for a machine with room: free;
- moving: free until it runs on the new machine;
- snapshots: free for now (0039).

This is what billing already did: a lease runs only while the VPS runs.

## What isn't built

- A small reserve of always-on servers for VPSs that wait. That needs servers and a budget.
- An email when it starts waiting. That needs an email provider.
- An uptime promise or credits for downtime.
