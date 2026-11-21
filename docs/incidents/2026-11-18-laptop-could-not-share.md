# A Windows laptop could not be shared

2026-11-18 · Status: Fixed. The new Meshly.zip went into the downloads by hand on 2026-11-18 11:51 UTC. The fix wasn't on GitHub's `dev` yet, so the first automatic deploys (2026-11-21) put back a Meshly.zip without it, until the fix reached `dev` later that day

## What happened

A provider pressed **Share this laptop** in Meshly.exe, and the laptop never stayed in the pool. The setup log said "Done. This laptop is sharing.", yet the app kept asking to **Join Meshly again**. Pressing it again changed nothing.

The agent log in Ubuntu (WSL) showed one join, with an app placed on the laptop at once, and then the agent leaving 11 seconds later:

```
16:21:09 enrolled as machine m-ca497b15 (meshly mode)
16:21:10 local API: listen tcp 127.0.0.1:7070: bind: address already in use
16:21:13 starting i-63bab993 (roastanasv2 attempt 1) …
16:21:20 leaving (agent stopped): telling the control plane, stopping tunnels and containers
```

## Cause

Three things, each enough to stop sharing:

1. **An old agent held the window's address.** The laptop had once been joined with `ccloud join`, which installs the agent as the `ccloud-agent` systemd service. The server had removed that machine on 2026-10-30. Systemd had since been turned on in this WSL, as new Ubuntu installs do, so the old service started with Ubuntu and took `127.0.0.1:7070`. Meshly's window reads its agent there, so it saw the old one, with its `401 unknown machine token`, and offered **Join again**. The new agent couldn't open its local address, so the window never saw it.
2. **Joining again stopped the agent and started nothing.** `install-agent.sh` sent the running agent SIGTERM and waited 3 seconds. The agent was still leaving: it tells the server and stops its apps first. `start-agent.sh` then found its PID alive, said "The agent is already running.", and exited. The agent finished leaving, and no agent was left. The log still said "Done".
3. **Windows stopped Ubuntu.** WSL stops a distro a few seconds after the last `wsl.exe` command ends. `journalctl --list-boots` showed Ubuntu running for 80 seconds and then 46 seconds at a time, while Meshly.exe was open and the old agent's service was running in it. A running program inside doesn't keep it on. Nothing in Meshly kept it on, so even a good start lasted only until Ubuntu stopped.

A smaller fault found on the way: the PID file lives on disk, so after Ubuntu restarts it names a number that may now belong to another program. `kill -0` on it says "running", and the agent is never started.

## What we believed, and why it was wrong

- **"Closing the app changes nothing about what the laptop shares."** That was written when nothing stopped WSL while a program ran in it. It holds only while something keeps Ubuntu running.
- **"WSL has no systemd."** The README said so as the reason Podman runs as root. It was true of the first laptops, not of new installs, and the leftover systemd service is what took the address.
- **"Done" meant sharing.** The installer reported the start script's exit code, and "already running" exited 0 whether or not the agent was really there.

## Fix

- Meshly.exe keeps Ubuntu running while its agent answers. It holds one `wsl.exe` that only sleeps, under `flock`, so there is one per distro however often Meshly is opened. It survives the window closing and ends when Ubuntu stops. [Decision 0027](../decisions/0027-keep-wsl-awake.md) has the options.
- `stop-agent.sh` (new) stops the agent and waits until it has gone, up to a minute, then kills it. The installer and `update-agent.sh` use it.
- `start-agent.sh` counts only a process running `/opt/meshly/agent` as running, so a stale PID file can't fool it. If another program holds `127.0.0.1:7070`, it refuses and names that program. For `ccloud-agent`, it prints the command that turns it off. If the holder is the agent itself, it rewrites the PID file.
- **Start sharing** runs the start script that came with Meshly.exe, so laptops installed by an older Meshly get the fixed script without joining again.

## Checked

On the laptop where it happened (WSL 2.7.10, systemd on):

- With only the new Meshly.exe open and the agent running, Ubuntu stayed up for more than a minute, and after the window was closed. A second Meshly.exe added no second holder: still one, checked every 3 seconds for 24 seconds.
- A holder started by hand kept Ubuntu running for 43 seconds. A second one exited at once with code 1, because the lock was taken.
- The scripts were run against stand-ins, never the real agent. A stale PID file plus a free address starts the agent. A stale PID file plus the agent on the address says "already running" and fixes the file. Another program on the address is refused and named. A fake agent that takes 5 seconds to leave made `stop-agent.sh` wait 5.2 seconds. A stale PID file let it return at once, without touching the other program.

The new Meshly.zip carries the same agent binary as the one it replaced (same SHA-256), so laptops get no agent change with it. Only Meshly.exe, the scripts and the README changed. The control plane was left alone. The public download served the new file at once, checked by its hash.

Not checked: the full **Share this laptop** flow with the new installer on a fresh laptop. The provider had already turned the old service off by hand and joined again, so their agent was running and we left it alone.

## What we learned

- Anything Meshly runs inside WSL lives only as long as WSL does, and Windows decides that, not the program.
- A setup step that says "already running" must check the thing it names, not a number in a file.
- An old install on the same laptop is a real case: providers try `ccloud` before Meshly.exe.
