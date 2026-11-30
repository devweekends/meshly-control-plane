# Three VPSs couldn't start again: a sandboxed service kept their old disks' devices

2026-11-30 · Status: Fixed in the agent (`releaseDevice`, `internal/agent/logship.go`)

## What happened

A provider laptop (Windows, agent in WSL) couldn't reach the control plane from 07:58 to 11:28 ("connection reset by peer"). The control plane saw it offline and its three VPSs waiting. When the laptop answered again, the control plane placed the VPSs back on it with a new placement. The agent stopped their containers, set their older disks aside and restored each from its newest copy, which worked (the largest, 374 MB, in 1 min 56 s).

Then none of them could start. Every minute, for hours:

```
vps: v-1c1c7e39 creating failed: nbd: reconfigure: invalid argument
```

No data was lost: the restored disks and the copies held everything.

## Why

1. Stopping the old containers, the agent disconnected their NBD devices (`nbd0`–`nbd2`), and they stayed set up: `nbd0 is still set up 5 s after the disconnect`.
2. `polkitd` held them. Like many services, it runs in a mount namespace of its own, a copy of the machine's mounts taken when it starts. It had started while the VPS disks were mounted, so its copy kept mounting them after the machine unmounted them. The kernel doesn't remove a disconnected device while any namespace mounts it. `/proc/<pid>/mountinfo` showed the three devices mounted only in polkitd's namespace.
3. To serve each restored disk, the agent looked for a device by the VPS's id alone. It found the old, half-removed device and tried to take it over, which is meant only for an agent that restarted while the VPS ran. The kernel refused (`EINVAL`), and the agent tried the same thing again every minute.

## Fix

- **A device is taken over only by the disk it belongs to:** a disk this agent served and never stopped cleanly (it restarted while the VPS ran). A device found for any other disk (a cleanly stopped one, or one just restored) is an older disk's: it is let go of, and the disk gets a new device.
- **A takeover the kernel refuses falls back to a new device**, and a photo goes first, since what the old device held in flight is lost.
- **Letting a device go** (`releaseDevice`) asks the kernel to disconnect it. If it is still set up a second later, the agent finds the namespaces that still mount it (`nbd.MountedElsewhere`) and unmounts it there with `nsenter … umount -l`. Setting a disk aside and a clean stop both use it.
- `TestReleaseDeviceHeldElsewhere` makes a device that a private mount namespace (`unshare -m --propagation private`) keeps, as polkitd did, and checks that it goes.

## On the laptop

Restarting polkit (`systemctl restart polkit`) drops its copy of the mounts. The kernel then removes the devices, and the agent's next try gives each VPS a new one.
