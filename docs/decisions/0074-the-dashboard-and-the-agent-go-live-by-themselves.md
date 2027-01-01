# 0074. The dashboard and the agent go live by themselves too

Status: Proposed · 2027-01-01 · Builds on [0070](0070-the-live-site-deploys-from-devweekends.md) · Code: `.github/workflows/follow.yml`, `scripts/ops/follow.sh`, `scripts/ops/frontend-release`, `scripts/ops/meshly-deploy.sh`; in meshly-agent, CI's `release` job

## Problem

Since 2027-01-01 a merge here goes live by itself, but one in meshly-frontend or meshly-agent doesn't. Someone has to build the dashboard and commit it here, or build 14 files, publish them and change the pin. On the first day, a new theme and the legal pages were merged in meshly-frontend and nobody saw them on the site.

## Options

1. **A workflow here looks at both repositories every few minutes and commits what is new to `main`** (chosen).
2. meshly-frontend tells this repository at once. That needs a token that can write here, kept as a secret there, which expires and can leak.
3. The release job takes the newest dashboard while it builds the bundle. The same commit could then give two different bundles, and a merge in meshly-frontend alone would still start nothing.
4. The server fetches three repositories. The dashboard is inside the control plane's binary, so the server would have to build it.

## Decision

- **The dashboard:** every commit on meshly-frontend's `main` whose CI passed. npm runs in a job without any write access; another job commits the files.
- **The agent:** only a published release, never a merge. It runs on other people's machines, and laptops install a new release by themselves. A `vX.Y.Z` tag on meshly-agent's `main` makes CI build and publish it.
- **Everything still passes through a commit here,** so `main` says exactly what is live, CI tests it, and a rollback works as before.
- **The workflow starts CI itself,** because a push with its own token starts none. `meshly-deploy` therefore accepts a run on the branch that someone with write access started, as well as a push's. It still never takes a pull request's.

## What it costs

- **A merge to meshly-frontend's `main` is now a release.** It should be protected like `main` here.
- It takes up to about half an hour: GitHub's schedule, then CI here.
- The workflow pushes to `main`. When `main` gets protected, GitHub Actions must be allowed to bypass the pull request, or this stops working.
- **The server needs the new `meshly-deploy` first** (`go-live.sh` again). The old one would wait for ever for a push's run on the workflow's commits.
- GitHub turns off scheduled workflows in a public repository after 60 days without activity.
