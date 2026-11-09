# A 1 GB server hung on first boot

2026-11-07 · Status: Fixed

## What happened

`meshly-amd-2`, a 1 GB Oracle Cloud Always Free machine, became unreachable during first boot and stayed that way for hours. An identical machine, `meshly-amd-1`, had been fine.

## How we found it

SSH hung, so we rebooted it through the OCI CLI and captured its console history. The console showed the kernel's out-of-memory killer repeatedly ending `dnf-makecache`.

Comparing the two machines explained the difference: the kernel's `crashkernel` reservation had failed on amd-1 and succeeded on amd-2.

## Cause

Two defaults in the Oracle Linux 9 image, together:

1. `crashkernel=1G-64G:448M` set aside 448 MB for kdump, leaving 498 MB usable.
2. `dnf-makecache` needs about 3 GB with swap, so it thrashed the machine, over and over, on a timer.

## Fix

Disable kdump and `dnf-makecache.timer`, and remove `crashkernel` from the boot arguments, which gave back 945 MB. A plain `dnf install podman` still froze SSH, so Podman was installed from only the two repositories it needs, in a `systemd-run` unit with capped memory and idle IO, with Oracle's agent stopped. The commands are in [`operations.md`](../operations.md#prepare-a-1-gb-oracle-linux-9-machine).

A related problem appeared afterwards: `multivendor-api` (256 MB) couldn't be placed on an apparently empty machine. Oracle's agent (about 200 MB) and PCP (about 100 MB) were using the memory, so they were disabled on amd-2.

## What we learned

"Identical" cloud machines can differ in what the kernel managed to reserve. On a 1 GB machine, the image's defaults matter more than our software does. The default 512 MB reserve for the owner also left nothing for apps on 1 GB, hence `-reserve-mem 200`.
