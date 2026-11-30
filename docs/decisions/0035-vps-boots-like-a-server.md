# 0035. A VPS boots like a server: systemd first, a startup command, Meshly's own init where systemd can't run

Status: Accepted · 2026-11-30 · Builds on [0020](0020-vps-first-version.md) and [0021](0021-vps-copies.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md)

## Problem

A VPS's first program was a shell loop that only slept. Nothing its owner started came back after a reboot, or after the VPS restarted on another machine from its newest copy. In a live test on 2026-11-27 the owner had to log in and start their web app, their tunnel and their scripts again by hand after every move.

`systemctl` didn't work at all ("System has not been booted with systemd as init system"). Nor did `@reboot` cron jobs, `pm2 startup`, or Docker's restart policies: they all rely on an init system.

EC2 treats a failed host as "an unplanned reboot on a different host", and what was enabled at boot comes back. Every VPS host works this way, and every tutorial assumes it.

## Options

| Option | Good | Problem |
|---|---|---|
| Keep the sleep loop, and say "start things again" | Nothing to build | Every move needs a person; no tutorial works |
| A "startup command" box only, with Meshly's own init | Works on every machine | `systemctl`, `pm2 startup` and Docker's restart policies still don't work; no server works this way |
| **systemd as the first program where the machine can, Meshly's own init elsewhere, and a startup command that works in both** | What every Linux server does, so tutorials work. Tested on Meshly's exact setup: boots in about 0.6 s, and enabled services come back after a restart and after a move | Needs cgroup v2 and a disk that has systemd; costs 20–40 MB of the VPS's memory |
| Keep programs running through a move (CRIU checkpoint, live migration) | Nothing restarts | Failed in 4 places on Meshly's container in a local test. Impossible when a machine dies. Over home upload the VPS would freeze for minutes |

## Decision

**How a VPS boots** is decided per disk and machine, by the agent (`internal/agent/vpsboot.go`):

- **systemd mode:** the disk has `/usr/lib/systemd/systemd`, and the machine runs Podman on cgroup v2 (`host.vps_systemd`). The path is looked up inside the disk, never following its links onto the machine (`indisk_linux.go`): the agent runs as root there, and the disk is the VPS's own.
- **basic mode** otherwise. catatonit runs first, then Meshly's own init (`meshlyInit`). It clears stale PID files and runs `/etc/rc.local`, `/etc/meshly/boot.d/*`, cron if installed, and the startup command.
- The container's label `fyp.vpsboot` records which mode it uses. A disk with systemd on a machine that can't start it boots basic, and its page says why.

**The systemd-mode container:**

- `--systemd=always -e container=podman`, with systemd itself as the command; no catatonit.
- `/tmp` is a tmpfs of a quarter of the VPS's memory (64 MB to 1 GB), so it can't take all of it.
- The journal is bound from the disk's `/var/log/journal`, so logs outlive a reboot. The agent makes that folder, refusing any symlink on the way.
- A boot id of its own, new at each start, so the journal tells boots apart (they would all share the machine's).

**No "no new privileges" for VPSs.** Apps keep it. `sudo` and people's crontabs need setuid programs, as on any server.

**Stopping and rebooting:**

- A VPS gets 30 s to stop (was 10), because systemd stops services one by one. The disk gets a systemd drop-in, `DefaultTimeoutStopSec=20s`.
- A reboot is a stop followed by a start, so each boot gets its own boot id and runs the steps below.

**New disks get systemd when they are made.** Right after the image's files, a one-off container on the disk runs `apt-get install --no-install-recommends systemd systemd-sysv dbus libpam-systemd cron`.

- It uses the system's own mirror, on the VPS's own network, with at most 10 minutes.
- Each VPS gets its own machine-id this way.
- If the install fails, the VPS is made anyway, boots basic, and its page says why.

**Older disks: "Turn on systemd" on the VPS's page** (`POST /api/v1/vps/{name}/systemd`, which raises `systemd_seq`, sent as `Spec.Systemd`).

- Its machine stops it, installs the same packages, makes its container again with systemd first, and starts it, once per request.
- If the install fails (no mirror, not Ubuntu or Debian), it runs as before and its page says why.
- Nothing is rolled back by swapping disk files: every write goes through the disk as usual, so the copies (0021, 0022) stay consistent.

**The startup command** (`startup`, at most 4 KB, sent as `Spec.Startup`) is for people who don't know systemd, and for machines that can't run it.

- After each start, the agent writes it through `podman exec` as `/etc/meshly/startup.sh`. Working inside the VPS means its own view of its files applies.
- Under systemd it runs as `meshly-startup.service`, with `Restart=always` after 3 s.
- Under basic mode, `/etc/meshly/run-startup` runs it in a loop in its own session.
- A change while the VPS runs replaces the running command. The same command, put in place again after an agent restart, restarts nothing.

**What the VPS's page shows:**

- the boot mode, and "Turn on systemd";
- the startup command;
- systemd's failed services after a start (`failed_units`, also noted once in its activity);
- why it boots basic (`boot_note`);
- "Installing systemd" while it does (`doing`);
- what a move keeps.

## Why

A move is a reboot on another machine, as on EC2. With systemd first, everything that brings a server's programs back after a reboot works: `systemctl enable`, `@reboot`, `pm2 startup`, Docker's restart policies. The startup command covers people who don't know systemd, and machines that can't run it.

Keeping programs alive through a move isn't possible with today's containers, and never when a machine dies (the research report, section E2).

## What it costs

- systemd uses 20–40 MB of the VPS's memory.
- systemd mode needs cgroup v2. WSL2 and current distributions have it; older hosts boot basic.
- Disks made before this boot basic until their owner turns systemd on. That takes a minute or two and an apt download.
- A move still restarts programs: open connections and whatever was only in memory are gone. The page says so.
- Not yet tested on SELinux or AppArmor-restricted hosts, or with Debian 12 (the same packages are expected to work).
- `/run` stays a tmpfs with no size limit in systemd mode.
