# 0050. A staging branch and a production branch in each repository that runs on a server

Status: Replaced in this repository by [0070](0070-the-live-site-deploys-from-devweekends.md) (`dev` is staging, `main` is production) · 2026-12-26 · Code: `.github/workflows/ci.yml` here, in meshly-agent and in meshly-frontend; `scripts/package-provider.sh` in meshly-agent

## Problem

These repositories have one long-lived branch, `main`. Nothing says which commits were tried on a real server, or which ones people's apps should run on. In the earlier repository every merge to its daily branch is on the live site minutes later. When releases move here, that shouldn't move with them.

## Options

1. **`main` is production,** with a new daily branch in front of it. Every open pull request targets `main` today, so all of them, and everyone's habits, would have to change.
2. **`staging` and `production` after `main`** (chosen). Daily work stays as it is.
3. **One branch, releases by tag.** The least merging, but the live server's `meshly-deploy` follows a branch, not a tag.

## Decision

`feature` → `main` → `staging` → `production`, each step a pull request.

| Branch | What it holds |
|---|---|
| `main` | Daily work, reviewed and tested by CI |
| `staging` | What the staging server runs: the next release, being tried |
| `production` | What the live server runs |

- **In meshly-control-plane, meshly-agent and meshly-frontend.** Not in meshly-sdk: it is a library, released by version, and runs on no server.
- **CI runs on a push to each of the three.** A merge can break what each side passed alone.
- **Merge commits between these branches, never squash.** A squash gives the same change a new commit, and the next merge conflicts with it.
- **meshly-control-plane is promoted first,** then the agent, whose `go.mod` names a control-plane commit, then the dashboard.
- **An urgent fix** branches from `production`, goes back there by pull request, and `production` is then merged into `main`.
- **The `meshly` command gets its server's address when it is packaged,** as the desktop app already does. It always said meshlycloud.com, so one packaged for staging would have signed in to the live platform.

## Why

A release becomes a pull request that someone chooses to merge, and what it holds has run on a real server first.

## What it costs

- Two more pull requests per repository for every release, in up to three repositories, and CI again on each branch.
- Nothing makes the three repositories' branches match: whoever releases has to promote them together.
- Nothing enforces the order until the branches are protected on GitHub, which needs an admin.

## Not done yet

The branches are only names until these exist:

- **A release from these repositories.** Built since [0070](0070-the-live-site-deploys-from-devweekends.md); the main server still has to be moved to it.
- **A staging server,** with its own database and secrets, and its own domain: apps are at `{name}.DOMAIN`, and Cloudflare's free certificate covers one level under a domain, so not `{name}.staging.meshlycloud.com`.
- **A staging dashboard that talks to staging.** `vercel.json` in meshly-frontend sends `/api/` to meshlycloud.com from every branch.
