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
| [0020](decisions/0020-vps-first-version.md) | The first VPS: a system container that stays on its machine, reached over the agent's own tunnel | Accepted |
| [0021](decisions/0021-vps-copies.md) | VPS copies: a sealed copy of each disk every minute, and a restart elsewhere when its machine is gone | Accepted |
| [0022](decisions/0022-vps-write-log.md) | VPS write log: every saved write to the hub within seconds, photos as the fallback | Accepted |
| [0023](decisions/0023-vps-stays-put-newest-disk-wins.md) | A VPS moves only when another machine has room, and the newest disk wins | Accepted |
| [0024](decisions/0024-vps-planned-move.md) | Moving a VPS to another machine, losing nothing | Accepted |
| [0025](decisions/0025-admin-user-view.md) | The platform admin can see the dashboard as a normal account does | Accepted |
| [0026](decisions/0026-read-images-before-deploying.md) | Read an image's details before deploying it: its CPU type and its port | Accepted |
| [0027](decisions/0027-keep-wsl-awake.md) | Keeping Ubuntu running on a shared Windows laptop | Accepted |
| [0028](decisions/0028-sign-in-with-google-and-github.md) | Sign in with Google and GitHub | Accepted |
| [0029](decisions/0029-privacy-policy-and-terms.md) | A privacy policy and terms in plain words, saying what really happens | Accepted |
| [0030](decisions/0030-plain-words-and-prices.md) | The dashboard says what things cost and whether they can start, in plain words | Accepted |
| [0031](decisions/0031-what-an-apps-page-shows.md) | What an app's page and the admin pages show: requests, logs, copies and failovers | Accepted |
| [0032](decisions/0032-see-the-ports-an-app-listens-on.md) | See the ports an app really listens on, and move it to one | Accepted |
| [0033](decisions/0033-the-cli-is-called-meshly.md) | The CLI is called meshly | Accepted |
| [0034](decisions/0034-sign-in-a-terminal-in-the-browser.md) | Sign in a terminal in the browser, and join Linux with one line | Accepted |
| [0035](decisions/0035-vps-boots-like-a-server.md) | A VPS boots like a server: systemd first, a startup command, Meshly's own init where systemd can't run | Accepted |
| [0036](decisions/0036-vps-links-and-domains.md) | A VPS's ports get links and domains that stay the same when it moves | Accepted |
| [0037](decisions/0037-vps-rescue-setup-metadata.md) | Inside a VPS: rescue mode, a setup script, and a file that says what it is | Accepted |
| [0038](decisions/0038-vps-resize.md) | A VPS changes size without a restart, and its disk grows while it runs | Accepted |
| [0039](decisions/0039-vps-snapshots.md) | Snapshots: a VPS goes back to a moment it was saved at | Accepted |
| [0040](decisions/0040-vps-price-per-state-and-waiting.md) | What a VPS costs in each state, and what its owner can do while it waits | Accepted |
| [0041](decisions/0041-vps-moved-away-before-switch-off.md) | A machine's owner moves its VPSs away before switching it off, with a warning | Accepted |
| [0042](decisions/0042-vps-link-allow-lists.md) | Who may open a VPS link: addresses the platform knows for sure | Accepted |
| [0043](decisions/0043-reset-a-forgotten-password.md) | Reset a forgotten password, and limit password guessing | Accepted |
| [0044](decisions/0044-vps-network-through-gateways.md) | A VPS's own place on the network: a private address, a fixed way out and a public address, through Meshly's gateways | Accepted |
| [0045](decisions/0045-vps-console-and-firewall.md) | A VPS console like a cloud's: one place for everything, a firewall, delete protection and moving an address | Accepted |
| [0046](decisions/0046-agent-sandboxes.md) | Agent sandboxes: throw-away microVMs from labs, through an API of their own | Accepted |
| [0047](decisions/0047-desktop-app-signs-in-in-the-browser.md) | The desktop app signs in with Google and GitHub in the browser | Accepted |
| [0048](decisions/0048-desktop-app-addresses-are-built-in.md) | The desktop app's server addresses are built in, and never saved | Accepted |
| [0049](decisions/0049-sandbox-internet.md) | A sandbox reaches the websites it lists, through a filter on its machine; and a browser template | Accepted |
| [0050](decisions/0050-staging-and-production-branches.md) | A staging branch and a production branch in each repository that runs on a server | Replaced by 0070 |
| [0051](decisions/0051-vps-fence-keeper.md) | A VPS pauses even when its agent is gone: a fence keeper outside the agent, and a lease at start | Accepted |
| [0052](decisions/0052-real-billing.md) | Real billing: credits people buy, a stop at zero, sandboxes that hold their time, and storage | Accepted |
| [0053](decisions/0053-sandbox-terminal.md) | A terminal into a sandbox: from the dashboard, or an address its code asks for | Accepted |
| [0054](decisions/0054-vps-moves-after-the-move-test.md) | VPS moves after the move test: restores that go on, planned moves that copy first, a VPS that can't start moves | Accepted |
| [0055](decisions/0055-security-log.md) | The security log: where people sign up and sign in from, kept a year, for platform admins | Accepted |
| [0056](decisions/0056-versions-for-the-agent-cli-and-app.md) | Semantic versions for the agent, the meshly CLI and the desktop app | Accepted |
| [0057](decisions/0057-machines-show-their-agent-version.md) | Machines show their agent's version, and ask for an update | Accepted |
| [0058](decisions/0058-labs-alert.md) | An alert in Slack when learners' labs can't start (off without a webhook; no email since 2026-12-28) | Accepted |
| [0059](decisions/0059-choose-what-to-share-and-see-setup-steps.md) | Choose what to share first, and see setup's steps as they go | Accepted |
| [0060](decisions/0060-the-desktop-app-keeps-itself-current.md) | The desktop app keeps itself current, by release version | Accepted |
| [0061](decisions/0061-pause-and-resume-sandboxes.md) | Pause a sandbox and resume it where it was, on the machine that keeps it | Accepted |
| [0062](decisions/0062-sandbox-preview-links.md) | Preview links: a sandbox's port gets a link anyone can open | Accepted |
| [0063](decisions/0063-sandbox-api-keys.md) | API keys for sandboxes: the machine adds them on the way out, the sandbox holds a placeholder | Accepted |
| [0064](decisions/0064-sandbox-fixed-outgoing-address.md) | A fixed outgoing address for sandboxes: the machine's filter asks the owner's gateway to make each connection | Accepted |
| [0065](decisions/0065-sandbox-templates-from-a-dockerfile.md) | Sandbox templates from a Dockerfile: versions a machine builds once, with a program left running, started in a second | Accepted |
| [0066](decisions/0066-sandbox-volumes.md) | Sandbox volumes: disks that outlive sandboxes, kept on one machine, swapped in for spare disks after a restore | Accepted |
| [0067](decisions/0067-surviving-a-dead-machine.md) | Surviving a dead machine: volumes copied off their machines each minute, and sandboxes that start again elsewhere, fenced so they never run twice | Accepted |
| [0068](decisions/0068-template-builds-behind-the-filter.md) | Template builds behind the filter: a network namespace of their own and a proxy for Podman's pulls, never the machine's network | Accepted |
| [0069](decisions/0069-vps-fixes-after-move-test-round-2.md) | VPS fixes after round 2 of the move test: no blank disk without the copy key, a dead disk let go, syncs that finish | Accepted |
| [0070](decisions/0070-the-live-site-deploys-from-devweekends.md) | The live site deploys from devweekends/meshly-control-plane, `dev` for staging and `main` for production: CI bundles the control plane with a pinned agent release | Proposed |
| [0071](decisions/0071-shared-doors-instead-of-an-address-each.md) | Shared doors instead of an address each: ports of the gateway's address, an SSH door (`ssh -J`), and no new public addresses by default | Proposed |
| [0072](decisions/0072-a-page-for-each-sandbox.md) | A page for each sandbox in the dashboard, with a countdown, its files and its internet | Accepted |
| [0073](decisions/0073-off-server-backups.md) | Off-server backups: encrypted on the server, opened only elsewhere, and tested by restoring | Proposed |
| [0074](decisions/0074-the-dashboard-and-the-agent-go-live-by-themselves.md) | The dashboard and the agent go live by themselves too: a workflow commits meshly-frontend's `main` and meshly-agent's newest release here | Proposed |
| [0076](decisions/0076-a-pause-outlives-a-restart.md) | A pause outlives a restart: the agent keeps it in `owner.json` until the owner resumes or joins again | Proposed |
| [0077](decisions/0077-servers-update-themselves-and-leave-for-good.md) | Servers update themselves within an hour of a release, a merge to the agent's `main` is a release, and `meshly leave --everything` takes Meshly off a server and off the platform's lists | Accepted |
| [0078](decisions/0078-confirm-an-email-before-the-welcome-credits.md) | Confirm an email before the welcome credits, a limit on sign-ups, and changing your name, email and devices | Accepted |
| [0079](decisions/0079-suspend-an-account.md) | Suspend an account: signed out, everything it runs stopped, nothing deleted | Accepted |
| [0080](decisions/0080-delete-your-account.md) | Delete your account, and download your data | Accepted |
| [0081](decisions/0081-sandboxes-have-the-internet-through-the-gateway.md) | Sandboxes have the internet by default, only through Meshly's gateway: no owner "yes", and a daily limit per person | Accepted |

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
| 2026-11-15 | [VPS sessions never ended: podman exec waits for stdin](incidents/2026-11-15-podman-exec-waits-for-stdin.md) | Fixed |
| 2026-11-15 | [The worm guard passed on Windows without its checks](incidents/2026-11-15-worm-guard-skipped-on-windows.md) | Fixed |
| 2026-11-18 | [An image app was sent to a port it doesn't listen on](incidents/2026-11-18-image-port-mismatch-502.md) | Fixed |
| 2026-11-18 | [A Windows laptop could not be shared](incidents/2026-11-18-laptop-could-not-share.md) | Fixed |
| 2026-11-19 | [A VPS paused a minute after its write log started: its own lag figures stopped every sync](incidents/2026-11-19-write-log-figures-stopped-every-sync.md) | Fixed |
| 2026-11-20 | [A VPS moved to nowhere and couldn't go back](incidents/2026-11-20-vps-moved-to-nowhere.md) | Fixed |
| 2026-11-30 | [Three VPSs couldn't start again: a sandboxed service kept their old disks' devices](incidents/2026-11-30-vps-device-kept-by-polkitd.md) | Fixed |
| 2026-12-11 | [VPSs failed to start on machines with user ids for containers](incidents/2026-12-11-vps-userns-mtab-eoverflow.md) | Fixed |
| 2026-12-13 | [The password reset didn't deploy: a sign-in test was too strict about time](incidents/2026-12-13-signin-wait-test-failed-in-ci.md) | Fixed |
| 2026-12-14 | [A VPS link test failed in CI: an SSH greeting raced the visit](incidents/2026-12-14-link-test-ssh-greeting-raced-the-visit.md) | Fixed |
| 2026-12-15 | [The first real gateway: Ubuntu's AppArmor stopped wg, and the installer failed in /home](incidents/2026-12-15-first-gateway-on-ubuntu-aws.md) | Fixed |
| 2026-12-24 | [An agent restart left a laptop's VPS disks read-only](incidents/2026-12-24-agent-restart-left-vps-disks-read-only.md) | Fixed |
| 2026-12-25 | [Every new VPS disk was damaged when it was made: two mounts of one image](incidents/2026-12-25-new-vps-disks-damaged-at-birth.md) | Fixed |
| 2026-12-27 | [The desktop app piled up status checks and slowed laptops down](incidents/2026-12-27-desktop-app-piled-up-status-checks.md) | Fixed |
| 2026-12-27 | [Edorax labs were down: no lab machine online](incidents/2026-12-27-edorax-labs-down-no-lab-machine-online.md) | Fixed |
