# 0070. The live site deploys from devweekends/meshly-control-plane: dev is staging, main is production

Status: Proposed · 2027-01-01 · Replaces [0050](0050-staging-and-production-branches.md)'s branches here. Builds on [0056](0056-versions-for-the-agent-cli-and-app.md) and [0057](0057-machines-show-their-agent-version.md) (agent releases) · Code: `.github/workflows/ci.yml`, `scripts/ops/release-bundle.sh`, `scripts/ops/agent-release`, `scripts/ops/meshly-deploy.sh`, `scripts/ops/cd-setup.sh`

## Problem

The main server's `meshly-deploy` follows the earlier repository, `Taimoo-r/meshly-atrium-mvp`. The code moved to the devweekends repositories, so automatic deploys were paused on 2026-12-28 and each update is built and uploaded by hand. A merge here reaches nobody until someone does that.

## Options

1. **CI here builds the bundle: this commit's control plane, with the files of a pinned meshly-agent release** (chosen).
2. Build the agent from its `main` in the same job. Every control-plane merge would then hand out an agent nobody released, and need the lab kernels too.
3. Take the agent's newest release. The same commit could then build two different bundles, and publishing a release would change the next deploy without a review.
4. GitHub Actions connects to the server over SSH. GitHub would hold a key to the live server.

## Decision

- **Two branches: `dev` is staging and `main` is production.** Work goes `feature` → `dev` → `main`, each by pull request and with merge commits, never a squash. Two branches mean one step per release, where 0050's three meant two. An urgent fix may go straight to `main`, and `main` is then merged into `dev`.
- **A push to either that passes CI makes the artifact `meshly-release`,** and `meshly-deploy` installs it as before: checks, a database dump, a health check, and the old version back if the new one doesn't answer.
- **`scripts/ops/agent-release` names the agent's release** and the SHA-256 of its `SHA256SUMS.txt`. A new agent goes live by a pull request that changes both.
- **Pull requests build the bundle too,** without uploading it.
- **`cd-setup.sh` moves a server that follows another repository:** it asks for a new token, and stays paused until someone resumes.

## What it costs

- **Whoever can push to `main` decides what goes live.** It should be protected (a pull request, a review and CI) before deploys are resumed. That needs an admin.
- An agent change takes two steps: a release in meshly-agent, then the pin here.
- A dashboard change still needs its build committed in `internal/cp/ui`.
- **`main` now means production.** Open pull requests that target `main` should be moved to `dev`, unless they are meant to go live at once.
- **There is no staging server yet,** so a merge into `dev` is tested and bundled but runs nowhere. It needs its own server, database, secrets and domain, then `cd-setup.sh dev`. Its downloads would still be the live site's: the agent release's apps carry meshlycloud.com's address.
