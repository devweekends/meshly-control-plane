# Every new VPS disk was damaged when it was made: two mounts of one image

2026-12-25 · Status: Fixed in the agent (the first mount is let go of before NBD; disks are checked before they open)

## What happened

The VPS move test of 2026-12-25 made four new VPSs on lab machines (WSL, write log on). All four disks were damaged from the start:

- The NBD mount of each new disk needed journal recovery ("3 orphan inodes deleted, recovery complete"), on a filesystem that had just been unmounted.
- Disk 1: 13 package lists in `/var/lib/apt/lists` were 0 bytes, so `apt-get update` failed, and `systemd-logind` failed at boot.
- Disk 2: ext4 errors within 4 s of the start (`bad block bitmap checksum`, `iget: checksum invalid`, `deleted inode referenced`).
- Disk 3: `e2fsck` on a copy found wrong link counts, block bitmap differences, and `/etc/systemd/journald.conf.d` with the wrong file type. Meshly's own systemd drop-ins (decision 0035: the journal's size, `DefaultTimeoutStopSec=20s`) were gone.

The kernel log showed the order:

```
17:13:48 EXT4-fs (nbd3): 3 orphan inodes deleted
17:13:48 EXT4-fs (nbd3): recovery complete
17:13:48 EXT4-fs (nbd3): mounted filesystem bef44a7e-… r/w with ordered data mode
17:13:49 EXT4-fs (loop7): unmounting filesystem bef44a7e-…
17:13:50 EXT4-fs error (device nbd3): ext4_validate_block_bitmap:423: comm ext4lazyinit: bg 64: bad block bitmap checksum
```

The same filesystem was mounted twice, through two devices, at the same moment. The first mount (loop7) ended a second after the second one (nbd3) had started.

## How we found it

The move test's brief asked the tester to save `dmesg` around every step. Nobody had looked at the kernel log of a new disk before. The VPSs started and answered, so the damage didn't show until something read the broken files.

## Cause

`makeDisk` fills a new disk through a loop mount of its image. It copies the system image in, and installs systemd with a one-off container (`podman run --rm --rootfs <mount>`). Then it unmounts the loop mount with a plain `umount`, and the start serves the same image through NBD and mounts that.

We believed a `umount` that returned meant the filesystem was gone. It only takes away the mount in the agent's own mount namespace. A copy of the mount in another namespace keeps the filesystem going, until that copy goes too. Here that was the one-off container's namespace, still being torn down, or a service systemd sandboxes (`wsl-pro-service` held copies of NBD mounts in this same test). The loop device's filesystem then wrote its last journal blocks and metadata after the NBD side had read the image, replayed its journal and started writing. Two filesystems wrote one image.

The same thing happened on every stop (O-7 in the test's report). `closeDisk` unmounts, then disconnects the NBD device at once. A copy of the mount elsewhere wrote its last blocks after the device was gone ("lost async page write", "I/O error while writing superblock").

## Fix

- **Wait until the kernel has let the device go** (`diskfree.go`). After the unmount the agent waits, at most a minute, until the device is free. For a new disk that means the loop device no longer backs the image (`mount -o loop` makes it go by itself, last of all) or nobody holds it. For a stop it means the NBD device can be opened exclusively, which the kernel allows only once the filesystem has finished its last writes in every namespace. After a second, a copy of the mount in another namespace is unmounted there (`nsenter … umount -l`, as `releaseDevice` already did for old devices).
  - A new disk that isn't let go of in time fails its creation and is made again at the next try.
  - On a stop, the disk is disconnected after the minute all the same, and the agent logs what held it.
  - The repair of a read-only disk (incident 2026-12-24) waits the same way before `e2fsck`.
- **Disks are checked before they open** (`fscheck.go`). While nothing has a disk, `e2fsck -f -y` checks it in two cases:
  - once for a disk not yet checked on this machine: one made before this fix, or one restored from a copy, which carries whatever its old disk had;
  - every time the disk's superblock says the filesystem met an error.

  A disk made since the fix counts as checked at birth. What e2fsck mends changes the image past the write log, so the disk's next server sends a photo first (`mended`, as in 2026-12-24). A disk e2fsck can't mend doesn't start ("restore a copy of it"). A disk e2fsck can't look at starts as before.
- **Meshly's drop-ins come back.** At each start of a systemd VPS, `journald.conf.d/meshly.conf` and `system.conf.d/meshly.conf` are written again if they are missing. They take effect from its next boot.

What e2fsck can't bring back: the contents of files the double mount emptied. On a VPS made before this fix, `apt-get update` may keep failing on empty lists. The way out, inside the VPS: `sudo rm -rf /var/lib/apt/lists/* && sudo apt-get update`.

**Checked on the dev stack** (WSL, 2026-12-26):

- A new disk: `EXT4-fs (loop5): unmounting filesystem` now comes before `nbd3: detected capacity change`, and the NBD mount needs no recovery. The agent logged `loop5 was let go 1.1s after its unmount`.
- A VPS deleted right after writing 300 MB: its filesystem unmounted before `NBD_DISCONNECT`, with no I/O errors.
- A disk marked as having errors (`tune2fs -E force_fsck`) was checked by e2fsck before it was attached.

## What we learned

`umount` returning says nothing about the filesystem being gone. A mount can live on in any mount namespace that copied it. Before the same disk is used through another device, or the device under it goes away, ask the kernel whether the device is still held, and wait. Also: look at the kernel log of the normal path, not only of failures. This bug was in every VPS ever made with the write log on, and nothing failed loudly.
