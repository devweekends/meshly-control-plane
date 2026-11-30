# 0037. Inside a VPS: rescue mode, a setup script, and a file that says what it is

Status: Accepted · 2026-12-01 · Builds on [0035](0035-vps-boots-like-a-server.md) and [0036](0036-vps-links-and-domains.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (items 31, 32, 33; section E6)

## Problem

Three things every cloud server has were missing:

- **A way back in.** A startup command that eats all the memory, or a service that breaks the boot, left a VPS that couldn't be fixed. EC2 users detach the disk or use a rescue system.
- **Setup at create.** On EC2, "user data" installs what a server needs the first time it boots. On Meshly, people had to log in and do it by hand, then set the startup command.
- **Knowing about itself.** A program inside couldn't find its own name, size or public link, and had no warning of a move. EC2 has its metadata service.

## Decision

**Rescue mode.** The owner presses **Start in rescue mode** (`POST /api/v1/vps/{name}/rescue {"on": true}`); a VPS that is off is switched on. The spec says `rescue`, and the agent makes the container again with a first program that starts nothing (`rescueInit`, under catatonit): no systemd, rc.local, cron, setup script or startup command. Its files, network, links, terminal and SSH stay. **Leave rescue mode** makes it again as usual. The container's `fyp.vpsboot` label says `rescue`, so a change either way is a remake: stop, remove the container (the disk stays open), create, start.

**The setup script** (`setup`, at create or in Settings, up to 16 KB) runs once, as root: the first time the VPS starts after the script was set or changed, before its startup command. The agent writes it into the disk as `/etc/meshly/setup.sh`, exactly as given, with nothing added: whether it changed is told by its checksum. `/etc/meshly/run-setup` runs it unless `/var/lib/meshly/setup` says that checksum already ran to the end, and records `<sum> running`, then `<sum> done <code>`. A script with its own `#!` line runs as itself; any other runs with `bash -l`. Its output goes to `/var/log/meshly-setup.log`.

- With systemd, `meshly-setup.service` (oneshot, enabled) runs it at boot, and `meshly-startup.service` is ordered after it.
- Without systemd, the agent runs it after the start, then the startup command.
- A run cut short (the VPS stopped) runs again at the next start. A failed one isn't retried: its page shows the exit code, and changing the script runs the new one.
- A move or a reboot doesn't run it again: the record is on the disk.

The agent reads its state after each start, and again every 15 s while it waits or runs. Reports carry `setup` (`waiting`, `running`, `done`, `failed`) and `setup_exit`. The page shows it; its activity notes when it finished or failed.

**The metadata file**, `/run/meshly/metadata.json`: what the control plane says about the VPS, which a program can read without asking anyone.

```json
{"id": "v-…", "name": "box", "image": "docker.io/library/ubuntu:24.04", "size": "medium",
 "cpu_milli": 2000, "mem_mb": 4096, "disk_mb": 10240, "generation": 3,
 "links": [{"port": 5173, "url": "https://5173-box.meshlycloud.com/"}],
 "maintenance": null}
```

- `generation` goes up by one each time it starts on a machine anew (a move).
- `maintenance` is `{"kind": "planned_move", "at": …}` during a planned move.

The control plane sends it in the spec (`metadata`). The agent keeps it in a folder of its own (`<state>/<id>/meta`), replaced whole on each change. Every container mounts that folder read-only at `/run/meshly`, so the VPS sees changes at once and can't alter them. A container made before this gets the mount when it is next made (a move, rescue mode, turning systemd on).

**Old agents.** Agents now list what they can do in the host report (`vps_can`: `rescue`, `setup`, `metadata`). Rescue mode is refused for a VPS on an online machine whose agent doesn't list it. The page says when a setup script waits for its machine to update.

## Why

- **Rescue mode** is the container's version of booting from a rescue disk. Nothing of the owner's runs, but the files and every way in stay.
- **The setup script** follows cloud-init's "once per instance". The instance is the VPS, and the record lives on its disk, so moves and reboots don't repeat it. It writes nothing of Meshly's into the script, so a newer agent can never make every VPS run its setup again.
- **The metadata file** is a file, not a web address. A file has no request forgery to defend against (the reason for EC2's IMDSv2), and needs no server in the VPS.

## What it costs, and what isn't built

- Rescue mode and leaving it restart the VPS.
- No cloud-init. Images don't ship it, because it fights Podman over the network. A VPS whose disk has cloud-init can still be given a NoCloud seed by hand.
- The metadata file has no web address. Nothing in it changes by itself: no clock or uptime.
- Planned moves start at once (0024), so `maintenance` gives no time ahead yet. A warning at least 10 minutes ahead needs moves the platform plans itself, such as before a laptop sleeps: that is phase 3's last item.
