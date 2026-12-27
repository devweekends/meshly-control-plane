# 0056. Semantic versions for the agent, the meshly CLI and the desktop app

Status: Accepted · 2026-12-27 · Code: meshly-agent's `internal/version`, `scripts/package-provider.sh`, `scripts/build-desktop.sh` · Incident: [the desktop app piled up status checks](../incidents/2026-12-27-desktop-app-piled-up-status-checks.md)

## Problem

Nothing Meshly ships carried a version. The builds stamped only the server's addresses, meshly-agent had no tags or GitHub releases, and the downloads on meshlycloud.com were simply replaced. So nobody could tell one build from another except by when they downloaded it.

On 2026-12-27 that hurt twice. Zeeshan's desktop app was from 18 November and had no labs switch, and nothing told him it was old. And a fix for the app slowing laptops down had no way to say "you have it" or "you don't".

## What others do

- Most tools people install use semantic versions ([semver.org](https://semver.org)): Docker, Kubernetes, Tailscale, Go modules. `vMAJOR.MINOR.PATCH`. The patch number goes up for fixes, the minor one for features that keep compatibility, the major one for breaking changes. Under 1.0.0, anything may change.
- Some apps use calendar versions (Ubuntu's 24.04, pip's 25.1), which show age at a glance.
- Go stamps a version at build time with `-ldflags "-X pkg.Var=value"`. Since Go 1.18 it also records the git commit in every build (`debug.ReadBuildInfo`, `vcs.revision`), so an unstamped build can still say which commit it is.
- A release is a git tag, with a GitHub release that says what changed.

## Options

1. **Semantic versions.** Go tooling, contributors and people reading a changelog all know what the numbers mean, and "is this a breaking change?" has a place in the number.
2. **Calendar versions.** They show age, but they say nothing about compatibility, which agents and the control plane need when they talk to each other.
3. **Commit hashes only.** Exact, but nobody can tell which of two hashes is newer.

## Decision

Option 1. One version covers the agent, the meshly CLI and the desktop app, because they're released together from meshly-agent. It starts at **v0.1.0**: nothing had a version before, and under 1.0 says the protocol may still change.

- `internal/version.Version` is stamped at build time. The build scripts take it from `VERSION`, or from `git describe` on a release tag.
- An unstamped build says `dev` and the commit Go recorded, with "changed" if the checkout had changes.
- A release is a tag `vX.Y.Z` on meshly-agent's `main`, built from the tag, with a GitHub release.
- **Where it shows:**
  - `meshly version`
  - a `version` line in `meshly status` (the agent's and the CLI's)
  - `meshly-agent -version`, and the agent's start-up log
  - `version` in the agent's `GET /local/status`
  - Settings, About in the desktop app (its own version and the agent's)

## Consequences

- An agent from before this sends no version. The CLI and the app call it "older than v0.1.0".
- The control plane doesn't know agents' versions yet. The next step is for the agent to send its version with each sync, so the dashboard can flag machines on an old release. That's a protocol change in `pkg/proto` and needs its own PR.
- The desktop app's self-update, still to come, can compare versions instead of dates.
- Each release needs someone to tag it. Until the downloads are built from meshly-agent, the person who builds them sets `VERSION`.
