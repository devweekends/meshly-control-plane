# 0038. A VPS changes size without a restart; its disk doesn't grow yet

Status: Accepted · 2026-12-01 · Builds on [0020](0020-vps-first-version.md) and [0037](0037-vps-rescue-setup-metadata.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (item 30; section E6)

## Problem

A VPS kept the size it was made with. To get more CPU or memory, its owner had to make a new VPS and copy everything across. On EC2, you stop an instance, change its type and start it.

## Decision

**CPU and memory.** The owner picks another size on the VPS's Settings tab (`POST /api/v1/vps/{name}/resize {"size": "large"}`, or `"custom"` with `cpu_milli` and `mem_mb`), within the same limits as at create.

- **Room.** A bigger size needs room on its machine: the difference for a VPS that is switched on (it holds its size there already), the whole size for one that is off. Where there is no room, the request says how much there is, and the owner can move it first. A smaller size needs no room.
- **Billing.** A running VPS's lease ends and a new one starts at the new size, so the bill follows from that minute.
- **The agent.** It changes the container's limits in place with `podman update --no-healthcheck --cpus … --memory … --memory-swap …`, without a restart. The limits stay across later restarts.
  - Podman 5 refuses to update a container made with `--rootfs` (as a VPS is) unless told it has no health check; a runtime that doesn't know that flag takes the update without it.
  - A runtime that can't update at all gets the container made again: a restart.
  - An agent that just started applies each VPS's size once, which changes nothing when it is already so.
- **Inside.** The new memory limit shows at once (`/sys/fs/cgroup/memory.max`). With less memory, the system stops programs that use more than the new size. A systemd VPS's `/tmp` keeps the size it was made with until its container is made again.

**The disk doesn't grow yet.** Growing means `resize2fs` writing the file system's new structure. Done on the image directly, those writes bypass the write log (0022). Later writes into the new space would then be replayed, on another machine, onto a copy without that structure, and break the file system there. Growing safely means growing the NBD device and running `resize2fs` online, through the device, so every write is logged. That needs the device's size changed while it runs, and a test that a restore after it is whole. Until then the page says disks can't grow.

## Why

`podman update` changes cgroup limits while programs run, as a cloud VM's resize would after a reboot, but without one. Checking room for the difference matches what the scheduler counts (`vpsHolds`).

## What it costs, and what isn't built

- With less memory, programs can be stopped by the system.
- No automatic move to a machine with room: the owner moves it first (0024), then resizes.
- Disks keep the size they were made with.
