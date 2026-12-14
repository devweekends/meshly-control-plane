# VPSs failed to start on machines with user ids for containers

2026-12-11 · Status: Fixed in the agent (`prepDisk` and `usernsRefused`, `internal/agent/vpsboot.go`)

## What happened

A provider laptop (Windows, agent in WSL, Podman 5.7.0, crun 1.21, kernel 6.18) was set up again with the `containers:2147483647:2147483648` line in `/etc/subuid` and `/etc/subgid`, as `meshly join` and the laptop installer add it. From then on, no VPS on it could start, and each one stayed Failed:

- A new VPS (an `ubuntu:24.04` disk):

  ```
  crun: creating `/etc/mtab` symlink: value too large for defined data type
  ```

  The container that installs systemd in a new disk failed the same way, so systemd wasn't installed either.

- A VPS restored from its copy:

  ```
  crun: open `/var/lib/meshly-server/vps-root/<id>`: Permission denied
  ```

Dev machines never hit it: they ran without the `containers:` line, so their VPSs had no user namespace.

## Why

With the line, the agent gives each VPS user ids of its own (`--userns=auto`), and mounts its disk with those ids (`--rootfs <folder>:idmap`). Root in the VPS is a high user id on the machine (2147483647 and up), not root.

1. **No `/etc/mtab` in the disk.** Ubuntu's image has none. crun makes it when the container starts, as the machine's root, through the disk's id-mapped mount. The machine's root has no id in the VPS's range, so the kernel can't write an owner for the new file and returns `EOVERFLOW` ("value too large").
2. **Folders the VPS's root can't pass.** The agent's folder (`/var/lib/meshly-server`) and `vps-root` were `0700`, so only the machine's root could go through them. crun opens the disk's folder as the VPS's root, which isn't the machine's root, and is refused.
3. **No fallback.** When the runtime refuses user namespaces, the agent is meant to drop them and start the VPS without one (`usernsRefused`). It didn't know these two messages, and it only checked `podman create`, while both failed at `podman start`. So it gave up, and the VPS stayed Failed.

Busybox containers on the same machine showed each step: as the agent ran them, `EOVERFLOW`; with `/etc/mtab` made first, `Permission denied`; with `/etc/mtab` and the folders at `0711`, the container started and its files were owned by its own root.

## Fix

- **`/etc/mtab` is made in each disk before its VPS starts** (`diskMtab`): a link to `../proc/self/mounts`, as systemd expects. It is made inside the disk only (`openat2` with `RESOLVE_BENEATH`, no symlinks), and a disk's own `/etc/mtab` is kept.
- **The agent's folder and `vps-root` are `0711`** (`passable`): anyone may pass through to a folder they know the name of, but no one else can list them. So that nothing else in the agent's folder opens up, the VPSs' folder (`vps`: their metadata and SSH host keys, which was `0755`) and the store of their disks (`vps-store`: an XFS image mounted there starts as `0755`) are made `0700`. Podman reads what it bind-mounts into a VPS as the machine's root, so those don't need to be passable.
- **Both messages count as the runtime refusing user namespaces, at `podman start` too.** The agent then removes the container, makes it again without a user namespace, and logs `vps: no user namespaces for containers here (...)`. This holds for a container made earlier and only started now (`startMade`), as for a new one. A VPS doesn't stay Failed for this again.
- Tests: `TestDiskMtab`, `TestPassable`, `TestUsernsRefused`, `TestVPSUsernsRefusedAtStart` (a start that fails with each message falls back) and `TestVPSUsernsRefusedMadeEarlier` (so does a container made earlier). `TestVPSBootReal` (`MESHLY_VPS_REAL=1`, as root) now checks that a real VPS keeps its own user ids when the machine has the `containers:` line.

## On a machine that hit it

Update the agent. VPSs left Failed start on the agent's next try. Removing the `containers:` line also works around it, but then VPSs run without user ids of their own.
