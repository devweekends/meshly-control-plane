# 0057. Machines show their agent's version, and ask for an update

Status: Accepted · 2026-12-28 · Code: `internal/cp/versions.go`, `pkg/proto` (`HostReport.AgentVersion`), `scripts/ops/update.sh`; meshly-agent sends it; meshly-frontend shows it · Follows: [0056](0056-versions-for-the-agent-cli-and-app.md) · Incident: [Edorax labs down](../incidents/2026-12-27-edorax-labs-down-no-lab-machine-online.md)

## Problem

Since [0056](0056-versions-for-the-agent-cli-and-app.md) every build knows its release, but only the machine itself shows it (`meshly status`, the app's Settings). On 2026-12-27 Zeeshan shared his PC and it didn't help: his app was from 18 November and had no labs switch. He asked how someone with an old app is supposed to know they need to update. Nothing told him, and nothing told the team which machines were old.

## What others do

- Tailscale's admin console lists each machine's client version and marks the ones with an update available. Its clients send their version with each check-in.
- Kubernetes shows each node's kubelet version (`kubectl get nodes`), from the node's own status report.
- Docker Desktop and VS Code check a release feed themselves and tell the person in the app.

The common part: the client says its version each time it checks in, the server knows the newest release, and the person sees both side by side.

## Options

1. **Agents send their version with each sync; the server compares it with the release of its own downloads.** The server already hands out the downloads, so it knows what "newest" means for the people who get them from it.
2. **Each app checks GitHub's releases itself.** Needs no server change, but an app on a laptop with no GitHub access never learns, admins see nothing, and a self-hosted control plane may serve a different release than GitHub's newest.
3. **A setting on the server naming the newest release.** Works, but someone has to change it on every deploy, and it can say a release the downloads don't have yet.

## Decision

Option 1.

- The agent puts its release in the host report of every sync (`agent_version`). The control plane keeps it on the machine (`machines.agent_version`), trimmed to 64 printable characters.
- The deploy writes `VERSION` (such as `v0.1.1`) next to the downloads. The control plane reads it once a minute.
- Each machine on the Capacity list shows `agent_version`, and `update_to` when the agent is older than `VERSION`:
  - an agent that says nothing is older than v0.1.0, so it's always told to update;
  - only the numbers count, so `v0.1.1-3-gabc1234` (a few commits after v0.1.1) is as new as v0.1.1;
  - a build from no release (`dev`) is never told.
- Owners see it on their own machines, platform admins on every machine.

## Consequences

- Machines that update show up as current within a sync of starting the new agent. Old ones show as old until their owner downloads the app again or runs the update.
- Without `VERSION` in the downloads folder nothing is flagged, so a server that hasn't been deployed this way says nothing rather than something wrong.
- The desktop app's self-update, still to come, can read the same `update_to` instead of guessing.
- The version is what the agent says. It isn't proof: a changed agent could say anything. It's for telling people to update, not for deciding what a machine may run.
