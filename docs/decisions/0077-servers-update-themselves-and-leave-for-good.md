# 0077. Servers update themselves, a merge to the agent's main is a release, and a server can leave for good

Status: Accepted · 2027-01-01 · Changes [0074](0074-the-dashboard-and-the-agent-go-live-by-themselves.md) for the agent, builds on [0057](0057-machines-show-their-agent-version.md) and [0060](0060-the-desktop-app-keeps-itself-current.md) · Code: `internal/cp/api.go` (`POST /agent/v1/leave`); meshly-agent `internal/agent/autoupdate.go`, `cmd/meshly/update.go`, `cmd/meshly/leave.go`, `.github/workflows/ci.yml`; meshly-frontend `src/pages/provide.tsx`

## Problem

- **Laptops update themselves (0060), Linux servers don't.** A server stays on the agent it joined with until its owner types `sudo meshly update`. On 2027-01-01 the first server to run sandboxes (a Windows laptop's Ubuntu, joined with the CLI) was on an agent from 2026-12-25. It couldn't run sandboxes until someone noticed.
- **A merge to meshly-agent's `main` reached nobody** until someone tagged a release (0074). Fixes waited for a person to remember.
- **Leaving was half a job.** `meshly leave` stopped the agent and removed its service. The containers, VPS disks, lab machines, network pieces, state folder, server key and programs stayed. The server stayed listed on the platform as offline. People had to ask someone (or an AI) which commands would clean it up.
- **The dashboard told a server set up with the CLI inside WSL to "download the app again"**, because its platform says windows-wsl.

## Decision

- **A merge to meshly-agent's `main` is a release.**
  - CI publishes the next patch release (v0.2.1 after v0.2.0) once every job passes on the push. A commit that says `[skip release]` is tested but not released.
  - A minor or major release is still a tag pushed by hand.
  - The rest is 0074's path: this repository takes the release and puts it on meshlycloud.com.
- **Linux servers keep themselves current.**
  - Every hour, the agent asks its control plane which release it hands out. It uses `/api/v1/desktop/latest`, the same answer the desktop app gets, so the control plane needs no change.
  - When that release is newer, the agent runs `meshly update --auto` in a systemd unit of its own (`meshly-auto-update`), so the restart doesn't stop the update.
  - It waits while lab sessions or sandboxes run, because the restart ends them. It waits a day at most, since a sandbox lives 24 hours at most. VPSs and apps carry on across an agent's restart.
  - It takes the lab tools only when the release's differ, since new ones make each lab be prepared again.
  - If the new agent doesn't answer within a minute, the CLI puts the old one back and writes that release down, so it isn't tried every hour. The next release is.
  - The owner can say no: `sudo meshly autoupdate off`, then `on` again. `meshly status` says which.
  - Only servers that joined with the CLI do this. The desktop app's agent is the app's to update.
- **`meshly leave --everything` takes Meshly off a server.**
  - It first tells the platform, with the machine's own token: `POST /agent/v1/leave` removes the machine the way an admin's removal does. Its work goes elsewhere, it is listed nowhere, and its token stops working.
  - Then it deletes this machine's containers (apps, VPSs, lab machines), the images only they used, its VPS networks, its disks (unmounted, then their devices let go), the loop devices and the labs' namespaces, `meshly0`, its firewall table, the state folder, the settings with the server key, the service, the agent, the saved login, and last the CLI.
  - It picks things by this machine's id, so another agent's on the same computer stays.
  - It lists what it found and asks the owner to type `delete everything`. `--dry-run` only lists, and `--yes` is for scripts.
  - Podman, WireGuard and Docker stay installed, because other programs may use them.
- **Three ways to stop, each said plainly on the server's page in the dashboard:**
  - `pause`: for a while;
  - `leave`: for good, files kept;
  - `leave --everything`: nothing left.
- **The update notice gives the command to servers set up with the CLI inside WSL too,** next to the app's link.

## What it costs

- **A bad merge reaches every server within about an hour and a half:** CI, 0074's pickup, then the hourly check. Protect meshly-agent's `main` like this repository's, and review what merges there. The rollback covers an agent that doesn't start, not one that starts and misbehaves: a fix is the next merge.
- Servers update only from the first release that has this code. Each server needs one more update by hand (`sudo meshly update`).
- The restart of an update ends lab sessions or sandboxes still running after the day's wait.
- `leave --everything` can't be undone. A VPS whose disk was only on that server is lost unless it has a copy elsewhere (0054): the CLI says so before it asks.
