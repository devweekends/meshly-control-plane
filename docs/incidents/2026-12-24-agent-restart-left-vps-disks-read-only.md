# An agent restart left a laptop's VPS disks read-only

2026-12-24 · Status: Fixed in the agent (takeover first, a time limit on the listing, read-only disks mended) and in `meshly join` (`KillMode=process`)

## What happened

On a laptop (WSL) with three VPSs, `sudo meshly join` was run again. Join restarts the agent. About ten minutes later all three VPSs showed **Failed: Read-only file system**, and stayed that way. Restarting the agent again didn't help.

The agent's log:

```
23:15:03 leaving (agent stopped): telling the control plane, stopping tunnels and containers
23:16:35 meshly-agent.service: State 'final-sigterm' timed out. Killing.
23:16:35 meshly-agent.service: Killing process 1124 (conmon) with signal SIGKILL.
23:16:36 agent for m-d4019735 starting; desired version 38
23:16:36 desired state version 39: 0 instance(s), 3 VPS
23:16:36 vps: VPS disks are served through NBD, every write logged and sent within seconds
         (nothing about the VPSs until 23:25)
23:42    vps v-bc23450c: disk taken over on /dev/nbd0 ...   (after another restart: too late)
```

Each disk's line in `/proc/self/mountinfo` ended in `rw,noinit_itable,emergency_ro`.

## Why

1. **The agent serves each VPS's disk itself, through NBD** (decision 0022). When it stops, the kernel holds the VPSs' disk I/O for 10 minutes (`nbdDeadConn`), waiting for the next agent to take the devices over. After that it fails the I/O, ext4 stops its journal, and the filesystem turns read-only.
2. **The stop took 90 s more than it needed.** The unit had no `KillMode`, so systemd also stopped everything else in the agent's group. Podman's `conmon` (one per container) is in that group. It didn't stop on SIGTERM, so systemd waited 90 s and then killed it. That cost part of the 10 minutes, and it left the containers without their monitor (`conmon exited prematurely` later).
3. **The new agent got stuck before the takeover.** Each VPS round did these steps in order: tidy old disks, list the containers (`podman ps`), write the network rules, write each VPS's metadata, and only then take the disks over. The round got stuck on a runtime call, most likely `podman ps` waiting behind a container whose disk nobody served. So the takeover never ran, and at about 23:25 the kernel failed the disks.
4. **Nothing fixed a read-only disk.** `MountDevice` sees the disk is already mounted and keeps it. Every start then failed with "Read-only file system", forever.
5. Also: an agent that stops forgets its desired state (`leave`). So the takeover also had to wait for the control plane's first answer.

## Fix

- **Takeover first** (`takeOverOrphans`, `vpsrecover.go`). Each round takes over the orphan disks before it asks the runtime anything. An orphan disk is one served through NBD, mounted, and with no server. It no longer waits for the desired state: a VPS not listed yet is taken over with the placement its disk records. Taking a disk over starts nothing. It only answers the I/O its VPS is waiting on.
- **A time limit on the listing.** `podman ps` gives up after 2 minutes (`listWait`), so one stuck call can't hold up every later round.
- **Read-only disks are mended** (`repairDisk`). A disk whose filesystem is read-only (`ro` or `emergency_ro` in mountinfo, `vpsdisk.ReadOnly`) gets this treatment: its VPS is stopped, the disk is unmounted and let go, and `e2fsck -f -y` mends the image. e2fsck writes to the image directly, so the write log never sees those changes. The disk is marked `mended`, and its next server sends a photo first. The VPS then starts like any stopped one. This happens at most once every 10 minutes per VPS. If e2fsck can't mend the disk, the VPS shows Failed with "restore a copy of it".
- **`KillMode=process`** in the unit `meshly join` writes (not for builders). Stopping the agent stops only the agent. conmon and the containers stay, and the next agent starts within seconds. Existing machines get the new unit the next time `meshly join` runs.

## Lesson

When the kernel is waiting on a deadline for this program, that work must come first. Nothing that can block should run before it, and a call to another program needs a time limit. Also check what systemd does to a service's children when it stops it. The default kills them all.
