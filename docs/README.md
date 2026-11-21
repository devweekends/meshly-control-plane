# Community Cloud docs

| Where | What it answers |
|---|---|
| [`../README.md`](../README.md) | What the platform is and how to run it locally |
| [`../contracts/`](../contracts/) | How the parts talk to each other now: `agent-protocol.md`, `openapi.yaml` |
| [`roadmap.md`](roadmap.md) | What we build next, in what order, and why |
| [`decisions/`](decisions/) | Why the system is the way it is, and what we turned down |
| [`incidents/`](incidents/) | What went wrong, what caused it, and what we learned |
| [`operations.md`](operations.md) | How to deploy, update and recover the live platform |
| [`next-work-items.md`](next-work-items.md) | The October task brief, kept for its detailed hand-in lists |

## The rule

1. **Every change updates the docs in the same commit.** New behaviour goes in the README or `contracts/`, and a step that changes how we run the platform goes in `operations.md`. Move the item in `roadmap.md` when it is done.
2. **Every decision gets a file in `decisions/`,** with the options we turned down and what the choice costs us. A later change of mind gets a new file, and the old one is marked as replaced.
3. **Anything that broke and taught us something gets a file in `incidents/`,** wrong turns included. Say what we believed and why it was wrong: that is the part worth keeping.
4. **Write down what was checked.** Separate what a test or a measurement showed from what we only think. If something is unknown, say so.
5. **Never write secrets:** no tokens, keys, passwords, `DATABASE_URL`, or the contents of `meshly.env` and `registry.env`. Leave out the main server's public IP too, since Cloudflare is in front of it.

## Templates

A decision, `decisions/NNNN-short-name.md`:

```markdown
# NNNN. Title in plain words

Status: Accepted | Proposed | Replaced by NNNN · YYYY-MM-DD

## Problem
## Options
## Decision
## Why
## What it costs
```

An incident, `incidents/YYYY-MM-DD-short-name.md`:

```markdown
# Title in plain words

Date · Status: Fixed | Open

## What happened
## How we found it
## Cause
## Fix
## What we learned
```

## Decisions

| # | Decision | Status |
|---|---|---|
| [0001](decisions/0001-one-platform-one-api.md) | One platform, one API, for the community and for organizations | Accepted |
| [0002](decisions/0002-agents-pull-with-long-poll.md) | Agents pull their work with a long poll | Accepted |
| [0003](decisions/0003-piko-for-tunnels.md) | Piko carries visitors to apps | Accepted |
| [0004](decisions/0004-podman-for-containers.md) | Podman runs apps; builders use Docker | Accepted |
| [0005](decisions/0005-data-stores.md) | Postgres, VictoriaMetrics and VictoriaLogs | Accepted |
| [0006](decisions/0006-secrets-stand-in-keys.md) | Secrets stay on the control plane; apps get stand-in keys | Accepted |
| [0007](decisions/0007-build-on-trusted-builders.md) | Apps are built on trusted builders, not where they run | Accepted |
| [0008](decisions/0008-railpack-by-default.md) | Railpack builds repositories with no Dockerfile | Accepted |
| [0009](decisions/0009-registry-behind-a-gate.md) | Our image registry sits behind a gate in the control plane | Accepted |
| [0010](decisions/0010-tunnel-renewal.md) | Tunnels are renewed make-before-break | Accepted |
| [0011](decisions/0011-piko-timeouts.md) | App requests get 10 minutes to arrive and an hour to answer | Accepted |
| [0012](decisions/0012-hosting.md) | One server in Sydney, behind Cloudflare, for now | Accepted |
| [0013](decisions/0013-detect-apps-before-building.md) | Detect apps from the repository before building | Accepted |
| [0014](decisions/0014-github-app.md) | Connect to GitHub through a GitHub App | Accepted |
| [0015](decisions/0015-project-data-model.md) | Projects, environments, typed resources | Proposed |
| [0016](decisions/0016-plan-and-apply.md) | Everything that creates a project goes through one plan | Proposed |
| [0017](decisions/0017-vps.md) | How a VPS works here | Proposed |
| [0018](decisions/0018-import-apps-together.md) | Apps imported together are created together | Accepted |
| [0019](decisions/0019-changing-a-running-apps-variables.md) | Changing a running app's variables | Accepted |
| [0020](decisions/0020-admin-user-view.md) | The platform admin can see the dashboard as a normal account does | Accepted |
| [0021](decisions/0021-read-images-before-deploying.md) | Read an image's details before deploying it: its CPU type and its port | Accepted |
| [0022](decisions/0022-keep-wsl-awake.md) | Keeping Ubuntu running on a shared Windows laptop | Accepted |
| [0023](decisions/0023-sign-in-with-google-and-github.md) | Sign in with Google and GitHub | Accepted |

## Incidents

| Date | What | Status |
|---|---|---|
| 2026-10-21 | [Malware pushed to the repository](incidents/2026-10-21-repository-malware.md) | Fixed |
| 2026-11-01 | [The dev script could remove real containers](incidents/2026-11-01-dev-script-removed-real-containers.md) | Fixed |
| 2026-11-06 | [Turning off Cloudflare's proxy broke HTTPS](incidents/2026-11-06-cloudflare-dns-only-broke-https.md) | Fixed |
| 2026-11-07 | [A 1 GB server hung on first boot](incidents/2026-11-07-amd-2-hung-on-first-boot.md) | Fixed |
| 2026-11-07 | [Following an app's logs closed its tunnels](incidents/2026-11-07-following-logs-closed-tunnels.md) | Fixed |
| 2026-11-07 | [An app listened on one port and was sent to another](incidents/2026-11-07-app-port-mismatch.md) | Fixed |
| 2026-11-07 | [A failed request every tunnel renewal](incidents/2026-11-07-tunnel-renewal-502s.md) | Fixed |
| 2026-11-07 | [Restarting an agent moved its apps](incidents/2026-11-07-agent-restart-counted-as-leaving.md) | Open |
| 2026-11-07 | [Chrome could not open meshlycloud.com](incidents/2026-11-07-chrome-connection-reset.md) | Open |
| 2026-11-18 | [An image app was sent to a port it doesn't listen on](incidents/2026-11-18-image-port-mismatch-502.md) | Fixed |
