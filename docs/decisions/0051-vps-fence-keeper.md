# 0051. A VPS pauses even when its agent is gone: a fence keeper outside the agent, and a lease at start

Status: Accepted · 2026-12-26 · Builds on [0021](0021-vps-copies.md) (fencing on the old machine) and [0022](0022-vps-write-log.md) · Code: `internal/agent/vpsfence.go`, `internal/agent/vpsfence_linux.go`, `cmd/agent` (`-vps-fence`)

## Problem

0021 keeps a VPS from running in two places this way: a machine that hasn't heard from the control plane for 60 s pauses its VPSs, and the control plane starts a VPS elsewhere only after its machine has been offline for `move_after_min` (5 minutes by default). The pause was done by the agent itself. The VPS move test of 2026-12-25 (scenario C10) found two holes:

1. **The agent dies, the computer stays up.** After `kill -9` of the agent, the VPS's container kept running: its web app answered from memory, while anything touching its disk hung (the kernel holds a VPS's disk I/O for 10 minutes for the next agent, 0022). At +59 s the control plane started the VPS on another machine. From then on two copies were alive. The same happens when the agent hangs, crash-loops at start, or is stopped (`systemctl stop`, quitting the desktop app) with nothing to start it again.
2. **An agent that starts after a long time away.** An agent counted as fenced only after its first answer (`lastSyncOK > 0`). Right after a start, with the desired state read back from `state.json` (kept when the agent dies without `leave()`), it resumed a paused VPS and started stopped ones, for the seconds until the control plane answered and said the VPS had moved.

## Options

For the pause when the agent is gone:

1. **A small process of the agent's own that outlives it** (chosen). It needs nothing from systemd, so it works the same on servers (`meshly join`'s unit) and on the desktop app's WSL and Lima machines, which start the agent from a script with no supervisor.
2. **systemd units**: `ExecStopPost=` starting a timer, or a separate watchdog unit. Only on servers; nothing on the desktop machines; and a hung agent (no stop at all) is missed.
3. **The control plane waits longer before a move.** Doesn't help: it can't tell a dead agent on a live computer from a dead computer, and every real move would get slower.
4. **Cut the VPS's network instead of pausing it.** Leaves the VPS using CPU and memory, and needs per-VPS rules that differ by network mode. Pausing is what 0021 already does.

How the keeper knows the agent is away:

- **The modification time of a file** the agent touches on every answer from the control plane (chosen). Setting a file's times needs no room on the disk, so it works on a full one; it can't be torn; and it measures exactly what 0021's fence measures (the last answer), so the two agree. A hung agent that still answers keeps its VPSs, which is right: the control plane sees its machine online and moves nothing.
- Asking the agent's local API: missing when `-local` is off, and a hung agent may still answer.
- Watching the agent's process: a live agent that can't reach the control plane must pause too.

## Decision

- **The beat.** On every answer from the control plane the agent touches `vps-fence.beat` in its state folder (at most every 2 s). If that fails, it logs it once.
- **The fence keeper** (`agent -vps-fence -state-dir … -runtime …`), one per agent:
  - **Started by the agent from its VPS loop** while the machine has VPSs and the control plane answers. The first time after an agent starts, it starts a new keeper, which takes over from an older one: the older one is asked to stop (SIGTERM, after checking its command line) and its lock (`vps-fence.lock`, `flock`) passes to the new one. The new agent may be a newer program. After that, the agent checks once a minute and starts a keeper only when none runs (`vps-fence.pid`).
  - **Outlives the agent.** It runs in a session of its own, so a stop that kills the agent's process group (the desktop app's `stop-agent.sh`) leaves it. Under systemd it runs in a scope of its own (`systemd-run --scope`), so stopping the agent's unit leaves it whatever the unit's `KillMode`. Units written before `KillMode=process` (incident 2026-12-24) would otherwise kill it with the agent. Where `systemd-run` fails, it starts without a scope. Its log goes where the agent's does.
  - **What it does.** Every 5 s it reads the beat. Once the beat is older than 60 s, it pauses this machine's running VPS containers (`podman pause`, 30 s at most each). It reads the beat again before each pause, so it stops as soon as the agent is back.
  - **It never resumes a VPS.** The agent does, as before (0021): once the control plane answers again and the VPS is still this machine's. If the VPS moved, the agent stops it instead.
  - **It stops by itself** when the machine's `identity.json` is gone or names another machine, and when the agent is away and none of the machine's VPSs runs any more (nothing left to fence: nothing starts a VPS but the agent). The agent starts it again when it is needed.
- **The lease.** An agent that starts reads the beat its predecessor left. Before its first answer it counts as fenced when that beat is older than 60 s. So its VPSs stay paused or stopped, and a running one is paused, until the control plane answers. With no beat at all (the first start after an upgrade), the 60 s count from the agent's start, as before.

## Why

- The fence must hold whatever happens to the agent. The one program that makes sure of it can't be the agent.
- The keeper is small, starts nothing, and only pauses. Its one mistake is a pause that isn't needed, such as a beat that couldn't be written, and the agent undoes that on its next round.
- Pausing a VPS whose disk I/O hangs works. Checked on this PC (crun 1.21, Podman 5.7): with a task stuck in D state on a suspended device-mapper disk, `podman pause` returned in 1 s and Podman says `paused`. The frozen state completes the moment the I/O comes back, and `podman unpause` thaws it all.

## What it costs

- One more process per agent while the machine has VPSs. It looks at one file every 5 s and asks Podman nothing until the agent is away.
- The pause at 60 s now also happens when the agent is stopped on purpose and not started again (quitting the desktop app, `systemctl stop`, `meshly leave`): its VPSs pause instead of running on. That is what 0021 wants, since the control plane moves them after 5 minutes anyway.
- A clock that jumps forward by more than a minute pauses VPSs for a moment, until the agent's next answer.
- Not covered: a machine whose clock is wrong all the time (the beat and the check use the same clock, so only jumps matter), and a VPS frozen by hand behind the agent's back.
- Not yet tested on a real provider machine. Checked on the dev stack (WSL, 2026-12-26): after `kill -9` of the agent, the keeper paused the VPS 58 s later and stopped itself. The agent, started again, took the disk over, resumed the VPS within 21 s and started a new keeper.
