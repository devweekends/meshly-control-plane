# 0038. A VPS changes size without a restart, and its disk grows while it runs

Status: Accepted · 2026-12-01 · Builds on [0020](0020-vps-first-version.md), [0022](0022-vps-write-log.md) and [0037](0037-vps-rescue-setup-metadata.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (item 30; section E6)

## Problem

A VPS kept the size and the disk it was made with. To get more CPU, memory or room, its owner had to make a new VPS and copy everything across. On EC2 you change an instance's type, and grow its volume while it runs.

## Decision

**CPU and memory.** The owner picks another size on the VPS's Settings tab (`POST /api/v1/vps/{name}/resize {"size": "large"}`, or `"custom"` with `cpu_milli` and `mem_mb`), within the same limits as at create.

- **Room.** A bigger size needs room on its machine: the difference for a VPS that is switched on (it holds its size there already), the whole size for one that is off. Where there is none, the request says how much there is, and the owner can move it first. A smaller size needs no room.
- **Billing.** A running VPS's lease ends and a new one starts at the new size, so the bill follows from that minute.
- **The agent.** It changes the container's limits in place, without a restart: `podman update --no-healthcheck --cpus … --memory … --memory-swap …`. The limits stay across later restarts.
  - Podman 5 refuses to update a container made with `--rootfs` (as a VPS is) unless told it has no health check; a runtime that doesn't know that flag takes the update without it.
  - A runtime that can't update at all gets the container made again: a restart.
  - An agent that just started applies each VPS's size once, which changes nothing when it is already so.
- **Inside.** The new memory limit shows at once (`/sys/fs/cgroup/memory.max`). With less memory, the system stops programs that use more than the new size.

**The disk grows** (`POST /api/v1/vps/{name}/disk {"disk_gb": 20}`: 10, 20 or 40 GB, never smaller). It needs room in its machine's VPS store for the difference, and an agent that lists `grow` in `vps_can`. The control plane changes `disk_mb` at once. The agent grows the disk while it runs (`vpsgrow.go`), each step doing nothing when it is already done:

1. The image file grows. That adds only zeros, which a restore gets from the copy map's size.
2. The device it is mounted from grows:
   - an NBD device: its server takes requests up to the new size first, then the kernel is told with a netlink reconfigure carrying the size (`nbd.Device.Resize`);
   - a loop device, on machines without NBD: `losetup -c`.
3. `resize2fs` grows the file system online, through that device.

Every write the grow makes goes through the device. With the write log that means into the log; without it, into the next copy. A restore on another machine, even from a copy made before the grow, replays the grow with everything written after it. A VPS that is off grows when it next starts. An agent that just started runs `resize2fs` once for each running VPS, which says "nothing to do" when the disk is already grown.

Tested on WSL2's kernel (6.18): a mounted 64 MB ext4 disk grew to 160 MB through NBD and took 72 MB more data. A restore from the copy made before the grow plus three log batches gave a 160 MB disk that checked clean (`e2fsck -fn`) with every file intact. The loop-device path, restored from its next copy, did the same.

## Why

`podman update` changes cgroup limits while programs run. Growing through the device the file system is mounted from is the only way that keeps the write log and the copies whole: the same rule as every other write (0022).

## What it costs, and what isn't built

- With less memory, programs can be stopped by the system.
- No automatic move to a machine with room: the owner moves it first (0024), then resizes.
- A disk can't shrink.
- A systemd VPS's `/tmp` keeps the size it was made with until its container is made again.
