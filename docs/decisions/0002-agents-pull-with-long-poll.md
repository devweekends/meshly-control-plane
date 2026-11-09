# 0002. Agents pull their work with a long poll

Status: Accepted · 2026-10-16

## Problem

The control plane has to tell every machine what to run. Laptops sit behind home NAT and can't accept incoming connections.

## Options

- **The control plane connects to machines.** Impossible behind NAT.
- **Poll every minute or so.** The mentor's first model; fine for 500–600 machines, but a deploy waits for the next poll.
- **A long poll.** The machine asks; the server answers at once if something changed, or holds the request and answers when it does.

## Decision

One long-polled request, `POST /agent/v1/sync`, held up to 10 s. The agent only ever dials out. The request carries the machine's state; the answer is always the full desired state with a version.

## Why

Changes reach a machine almost immediately. Every request doubles as the heartbeat. Sending the full state each time means a machine that missed something corrects itself on the next answer, and a reboot needs no special recovery. The mentor agreed a delay of 10–20 s is acceptable.

## What it costs

One open request per machine on the control plane. The wakeups that end a held request are in-process, so today only one copy of the control plane can run ([Phase 4](../roadmap.md#phase-4-platform-scale)). The timers interact in ways that have already caused a bug ([incident](../incidents/2026-11-07-following-logs-closed-tunnels.md)); they are listed in `contracts/agent-protocol.md`.
