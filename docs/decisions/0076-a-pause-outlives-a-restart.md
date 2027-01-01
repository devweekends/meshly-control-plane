# 0076. A pause outlives a restart

Status: Proposed · 2027-01-01 · Builds on [0059](0059-choose-what-to-share-and-see-setup-steps.md) (Meshly starts sharing again by itself) · Code: in meshly-agent, `internal/agent/localapi.go`, `agent.go`, `enroller.go`; `cmd/meshly/main.go`; `cmd/meshly-desktop/progress.go`, `ui/index.html`

## Problem

An owner pressed **Pause sharing**, and after a restart their computer shared again without asking. The agent kept the pause in memory only. Whatever started it next (the computer, an update, or the app, which starts a stopped agent within 20 seconds) started it sharing.

## Options

1. **The agent keeps the pause in `owner.json`,** with the owner's other choices (chosen). Every platform runs the same agent, so one change covers them all.
2. The app remembers it and doesn't start the agent. A Linux server has no app, and an update restarts the agent itself.
3. The control plane remembers it. The agent would have to reach it before knowing, and the owner's word must hold without a network.
4. A pause that ends by itself after some hours. Nobody asked for it, and it would share again without asking, which is the problem.

## Decision

- `POST /local/pause` and `resume` save the choice. The agent reads it before its first sync, so a paused machine is given no work in between.
- **Paused lasts until the owner resumes,** in the app or with `meshly resume`. Meshly still starts the agent of a paused computer, so its window can show **Paused** and **Resume sharing**.
- **Joining ends a pause.** `meshly leave` pauses before it removes the service, so without this a machine that joined again would do nothing. `meshly join` drops the pause, and an agent that has just enrolled ignores one.
- If the pause can't be saved (a full disk), sharing still stops, and the answer says that a restart would share again.
- The window's start steps "Connect to Meshly" and "Ready for apps" are skipped while paused. They would have failed after two minutes, since a paused agent doesn't sync.

## What was checked

On Linux, with this repository's control plane, PostgreSQL, Podman and a deployed app, and the agent started by `start-agent.sh`, the script the Windows app runs in Ubuntu:

| Step | Agent before | Agent now |
|---|---|---|
| Pause | the app goes, machine offline | the same |
| Agent killed and started, as in a restart | **shares again, the app is back** | paused, offline, no app |
| Agent stopped and started, as in an update | not run | paused |
| Resume | shares | shares, the app is back |
| Paused, then joined again | not run | shares |

The window was checked in Chromium with made-up answers from the agent. The Windows and Mac apps build. **Not checked:** a real Windows computer or Mac, a VPS or a lab through the restart, and `meshly leave` and `join` under systemd (only the function that drops the pause).

## What it costs

- It reaches owners with the next agent release. Older agents still forget a pause.
- An owner who forgets that they paused shares nothing until they look. The window says so; nothing reminds them.
- A `meshly` command older than this, used to `leave` and `join` again with a new agent, leaves the machine paused. `meshly resume` starts it.
- Pausing still leaves Ubuntu (WSL) or the Mac's VM running, so their memory may not all go back to the computer.
