# Roadmap

Community Cloud is a long-term product for real users, so this plan puts foundations first, even where a shortcut would demo sooner. It replaces [`next-work-items.md`](next-work-items.md) as the plan; that file stays for its detailed hand-in lists.

We aim to match the Vercel import and deploy experience for web apps, go beyond it where our platform differs, and also offer what AWS-style clouds do: VPSs, databases, buckets and volumes.

Last reviewed: 2026-11-08.

## Where we are

Working today: accounts (email and password, Google, GitHub), organizations and credits; machines joining from the desktop app or `meshly`; spot, standby and active modes with failover; secrets with stand-in keys; log history and metrics; deploying an image or a public GitHub repository; one-at-a-time rollout with automatic rollback.

The October brief, item by item:

| Item | State |
|---|---|
| 1. Logs and metrics | Done |
| 2. Secrets, variables and storage | Secrets done. Storage not started (Phase 5) |
| 3. Templates | Not started (step 26) |
| 4. Update and rollback | Partly. Redeploy rolls out one copy at a time and rolls back by itself; a source app can go back to an older build; variables and secrets can be changed while it runs. The command, port and size cannot be changed after deploy (step 12) |
| 5. Health checks | Partly. A tunnel opens only once the app accepts connections. There is no HTTP health path (step 18) |
| 6. Terminal access | **Built for VPSs 2026-11-15** ([0020](decisions/0020-vps-first-version.md)): a terminal in the dashboard and `meshly ssh`, over the agent's own tunnel. **For sandboxes 2026-12-26** ([0053](decisions/0053-sandbox-terminal.md)): in the dashboard, and an address their code asks for. Not yet into apps' containers (step 24) |
| 7. Custom domains | Not started (step 17) |
| 8. Cron jobs | **Built 2026-11-12**: jobs in the dashboard and API, cron schedules with a time zone, retries, a time limit, an overlap rule and an on/off switch, run history with output, billing per run-minute (step 19) |

## Now: deploys like Vercel's

Agreed on 2026-11-09. This order comes first. The phases below stay the full list, and each step here points to its detail there.

| # | Step | Detail | Needs |
|---|---|---|---|
| 1 | Put the import screen live | Steps 4 to 8 | A GitHub token on the server |
| 2 | Edit variables after deploy. **Built 2026-11-09** ([0019](decisions/0019-changing-a-running-apps-variables.md)) | Step 12 | |
| 3 | Connect GitHub: repository list and private repositories. **Built 2026-11-09, not yet tried against the real GitHub** ([0014](decisions/0014-github-app.md)) | Step 3 | The App's four values on the server |
| 4 | The builder starts by itself and stops when idle | Step 9 | Permission for the main server to start and stop that one machine |
| 5 | Deploy on push, rebuilding only the apps whose folder changed | Step 13 | |
| 6 | Follow a deploy, and a page for the whole project | Step 11 | |
| 7 | One address per project (`/` and `/api`) | Step 16 | A change on the live server |
| 8 | Previews for pull requests | Step 15 | One more GitHub permission, which each installation approves |
| 9 | Custom domains, and rolling back a whole project | Steps 17 and 12 | |

The GitHub App was made public on 2026-11-21, so strangers can connect private repositories before the Phase 0 fixes are done.

**Logging in with Google or GitHub: built 2026-11-21** ([0028](decisions/0028-sign-in-with-google-and-github.md)), live once the server has the Google client and the App's email permission ([operations](operations.md#sign-in-with-google)). Sign-up still doesn't prove an email address, so a provider joins an account made with a password only once that password is given; that stops someone who registered a Gmail address with their own password from sharing the account of the person who later signs in with Google. Email codes would remove that extra step and are still worth adding, with a password reset. Live since 2026-11-21. Google names the domain rather than "Meshly" on its screen until it verifies the branding: the privacy policy and terms it needs are written ([0029](decisions/0029-privacy-policy-and-terms.md)); a `support@meshlycloud.com` mailbox, the domain check and Google's review are still to do ([operations](operations.md#sign-in-with-google)).

**The dashboard in plain words: built 2026-11-22** ([0030](decisions/0030-plain-words-and-prices.md)): prices on every choice in the deploy form, a warning before creating an app that can't start yet, how long credits last and a bar when they run low, one way into GitHub, and a page-not-found. Found in the same review: **built 2026-11-22** ([0031](decisions/0031-what-an-apps-page-shows.md)): request numbers on an app's Metrics tab, live logs with the serving copy first, a copy picker, a filter and a download, the app's own port in health-check errors, runtime errors said once, current copies first and "serving" counting only the copies meant to serve, a port picker that won't go on with an unlisted port unless told to, and on the admin pages: apps waiting for room counted once and only while they can come back, failovers that follow the next copy, durations in minutes, a searchable table of clouds, and "No name" for unnamed machines. Still to do:

- A standby removed because the owner needed memory is placed on the same machine again (12 times in 4 days for one app): the scheduler skips a machine where a copy failed, not one where it was removed.
- Request numbers for HTTP/2 without TLS, and for apps on machines whose agent is older than 2026-11-22.

**Resetting a forgotten password, and limits on guessing passwords: built 2026-12-13** ([0043](decisions/0043-reset-a-forgotten-password.md)): a link and a code by email (Resend), the same answer whether or not an account exists, every session ended and the email confirmed after a reset, passwords from data breaches refused, and growing waits after wrong passwords and codes. Live once `meshlycloud.com` is verified in Resend and the key is on the server ([operations](operations.md#email-and-password-resets)); the per-address limits need `CLIENT_IP_HEADER` there too. Next: confirm the email at sign-up with the same codes (then Google can join a password account without the password step), and two-step sign-in, which a reset will also ask for.

**The meshly command signs in in the browser, and Linux joins with one line: built 2026-11-23** ([0034](decisions/0034-sign-in-a-terminal-in-the-browser.md)). Next: serve the CLI and the installer from `get.meshlycloud.com` (Cloudflare R2), with versions, checksums and `meshly update`; Homebrew, Scoop and an apt repository after.

**The desktop app signs in with Google and GitHub, in the browser: built 2026-12-25** ([0047](decisions/0047-desktop-app-signs-in-in-the-browser.md)). The browser hands the sign-in back to the app on `127.0.0.1` (PKCE), as Claude's desktop app does. Next: try it with the live Google client once deployed.

**Sharing a laptop: choose first, see each step, start again by itself: built 2026-12-26** ([0059](decisions/0059-choose-what-to-share-and-see-setup-steps.md)). Presets before installing, a checklist with an overall bar and Try again, "Waiting for the first app", and the agent started again when Windows stops Ubuntu. Next: run a first install from nothing on Windows and on a Mac; an "only when I'm not using it" switch, as BOINC and Folding@home have.

**The desktop app keeps itself current: built 2026-12-26, ported for v0.2.0 on 2026-12-28** ([0060](decisions/0060-the-desktop-app-keeps-itself-current.md)). Meshly checks the server a minute after opening and every 6 hours, downloads a newer release in the background, checks its SHA-256, and offers Restart to update, or applies it at the next start; the agent follows. Still to do: sign Meshly.exe and the Mac app with a code-signing certificate.

**Agent sandboxes: built 2026-12-25** ([0046](decisions/0046-agent-sandboxes.md), [0049](decisions/0049-sandbox-internet.md)): throw-away microVMs for AI agents, with the websites they may reach, a browser template and an MCP server. **The Python SDK: built 2026-12-26** (`sdk/python`, with an async client). **A terminal into a sandbox: built 2026-12-26** ([0053](decisions/0053-sandbox-terminal.md)), in the dashboard and as an address its code asks for. **Pausing a sandbox and resuming it where it was: built 2026-12-30** ([0061](decisions/0061-pause-and-resume-sandboxes.md)), with its memory and disk kept on its machine for 7 days, and sandboxes that run up to 24 hours. **Preview links: built 2026-12-30** ([0062](decisions/0062-sandbox-preview-links.md)): a sandbox's port gets a link anyone can open, carried through its guest agent, so an agent can show its person the site it built. **API keys added on the way out: built 2026-12-30** ([0063](decisions/0063-sandbox-api-keys.md)): a sandbox holds a placeholder, and its machine's filter puts the key in the requests to the key's own websites, so code in the sandbox can use a key it can't leak. **A fixed outgoing address: built 2026-12-30** ([0064](decisions/0064-sandbox-fixed-outgoing-address.md)): a sandbox's connections leave from its owner's gateway, the same address as their VPSs', wherever it runs, and never from its machine if the gateway can't be reached. **Templates from a Dockerfile: built 2026-12-30** ([0065](decisions/0065-sandbox-templates-from-a-dockerfile.md)): a person keeps named templates made from a Dockerfile and its files, each change a new version that a machine builds once, with a program started before its snapshot, so sandboxes start in a second with it running; a version that fails leaves the one before in use. **Template builds behind the filter: built 2026-12-30** ([0068](decisions/0068-template-builds-behind-the-filter.md)): a template's build script, a Dockerfile's `RUN` lines and the pulls of their images reach only public websites, through the sandboxes' filter, never the machine's own network. **Volumes: built 2026-12-30** ([0066](decisions/0066-sandbox-volumes.md)): a person keeps named disks that outlive sandboxes, and a sandbox made with one has it at a folder, so an agent's project, packages and data are there for its next sandbox; the volume stays on the machine that made it, swapped in for a spare disk of the template's snapshot, so sandboxes with it still start in a second. **Surviving a dead machine: built 2026-12-30** ([0067](decisions/0067-surviving-a-dead-machine.md)): each volume is copied off its machine, encrypted, about once a minute, the way VPS disks are, and moves to another machine as its newest copy left it once its own has been offline for 5 minutes; a sandbox made with `on_machine_loss: "restart"` starts again elsewhere when its machine dies, from its template, with its id, links and volumes, and its machine stops it first so it never runs twice. Its memory is lost. **A page for each sandbox in the dashboard: built 2027-01-01** ([0072](decisions/0072-a-page-for-each-sandbox.md)): a live countdown with Add time, its files to open and download, its internet list with an Allow button for each name turned away, its terminal and its shared ports, and a list with search and filters. Next for sandboxes: paused sandboxes elsewhere (their memory copied off the machine), and plug-ins for agent frameworks.

**The ports an app really listens on: built 2026-11-23** ([0032](decisions/0032-see-the-ports-an-app-listens-on.md)): read by its machine once it runs, shown on its page when its port is wrong, with a button that moves it (image apps; one copy at a time, back on failure). Needs the new agent on each machine.

## Phase 0: Safe for strangers

These protect the people already on the platform. The first group was verified on 2026-11-03 against the real control plane and a real browser. A re-read of the code on 2026-11-08 found the cookie, header, rate-limit, `/v1/*`, reserved-name and network items still open (the header and reserved-name ones are built since); the others were not re-checked.

| Problem | Fix |
|---|---|
| Apps share `meshlycloud.com` with the dashboard, so an app can plant cookies that take over a dashboard session | Serve apps from a separate domain (needs a decision, see below). Tested and working |
| The session cookie can be overwritten from a sibling name | Name it `__Host-…`. Tested and working |
| A sibling app can frame the signed-in dashboard: no `X-Frame-Options`, CSP or HSTS | `frame-ancestors` and the other headers. **Built 2027-01-01** (`internal/cp/pages.go`): the dashboard and its API send them, people's apps don't |
| Cross-site requests from sibling apps reach the API | Go's `http.NewCrossOriginProtection`. Tested and working: dashboard, CLI and agents are unaffected |
| A machine can claim `running` with no tunnel and earn credits | Credit only copies whose tunnel Piko confirms |
| A machine can write metric samples for another machine's copy | Check that the copy belongs to the machine |
| A forged first `X-Forwarded-For` entry is recorded as the machine's IP | Take the real client IP from the trusted proxy only |
| A leaked organization server key gets real secrets with no approval | Admin approval for new servers; token rotation with reuse detection |
| No rate limits outside `/egress` | Rate limits on sign-in, keys and deploys. **Sign-in, reset codes and reset emails built 2026-12-13** ([0043](decisions/0043-reset-a-forgotten-password.md)); **sign-ups built 2027-01-01** ([0078](decisions/0078-confirm-an-email-before-the-welcome-credits.md)); keys and deploys still to do |
| `/v1/*` is public behind one fixed token | Close it |
| Names like `login` and `dashboard` are not reserved | Add them to `reservedNames` |
| All containers on a machine share the `podman` network: a neighbour reaches every port of another app directly, and can fake `X-Forwarded-For` to it. Re-confirmed on 2026-11-08. VPSs get a network of their own (`isolate=true`) since 2026-11-15; apps don't yet. Since 2027-01-01 (meshly-agent, waiting for a release) apps and jobs can't reach the owner's home network or the machine itself, but neighbours can still reach each other | One isolated network per customer |


Found since:

| Problem | Fix |
|---|---|
| Nothing caps an app's writable layer, so it can fill a provider's disk | A disk limit per container |

| An agent restart counts as leaving the pool ([incident](incidents/2026-11-07-agent-restart-counted-as-leaving.md)) | Only `meshly leave` and a real shutdown say goodbye |
| The main server has no database backups: no `pg_dump` in cron and no backup timer (checked 2026-11-08; AWS-level snapshot schedules not checked) | Scheduled, off-server backups of Postgres and the secrets key, with a tested restore. **Scripts written 2027-01-01** ([0073](decisions/0073-off-server-backups.md)) and rehearsed on a test machine; not yet turned on |
| `main` on GitHub has no branch protection (checked 2026-11-08), so one compromised account can rewrite it again ([incident](incidents/2026-10-21-repository-malware.md)) | Require pull requests and disable force-pushes |
| The main server's SSH rule was seen open to any address on 2026-11-06 (not re-checked since) | Restrict it to known addresses |
| ~~A sandbox template's build ran on the machine's own network, so its maker could reach the owner's home or office network~~ | **Built 2026-12-30** ([0068](decisions/0068-template-builds-behind-the-filter.md)): builds and their image pulls go through the sandboxes' filter. A build in a throwaway VM would also keep it off the machine's kernel (later) |
| ~~Nothing happens when a community balance reaches zero~~ **Built 2026-12-26** ([0052](decisions/0052-real-billing.md)): at zero new things are refused and sandboxes end; an hour later apps pause and VPSs power off; credits bring them back by themselves. People buy credits by bank transfer or Raast, confirmed by an admin | Card and wallet payments (Safepay; Creem or Polar abroad), limits that grow with money paid, deleting after 30 days at zero |

Also worth doing: run containers with a read-only root and a small temporary disk, so someone who breaks into an app can't rewrite its code. Railpack images write to `/root/.npm` and mise's state, so those need temporary space.

**Decision needed:** the separate apps domain. `meshlycloud.app` had no registration on 2026-11-06. A Public Suffix List entry needs at least two years of registration left and a `_psl` TXT record.

## Phase 1: Foundations

Everything later sits on these, and they only get harder to change once real users are on the platform.

**1. Resource model** ([0015](decisions/0015-project-data-model.md)). Project, environment, typed resource, release, binding. Placement pools in the scheduler's `Strategy`. Each existing app becomes a one-resource project with the same name.
*Done when:* existing apps keep running through the migration; failover, rollout and billing tests pass; a test shows nobody can see another account's projects.

**2. Plan and apply** ([0016](decisions/0016-plan-and-apply.md)). A plan format, validation, a preview of what would change, one apply step, and `meshly.yaml`.
*Done when:* applying the same plan twice changes nothing, and a plan from a file and one from the dashboard produce the same project.

## Phase 2: Import

The screen that knows what is in a repository. Steps 3–6 can start while Phase 1 is under way: they only produce plans.

**3. GitHub App. Built 2026-11-09, checked against a fake GitHub only** ([0014](decisions/0014-github-app.md)). Connect GitHub, choose repositories, link the installation to the right account, receive signed webhooks, issue short-lived tokens.
*Done when:* a user connects GitHub and sees their repositories, private ones included; a forged installation id is refused.

**4. Repository reader. Done for public repositories (2026-11-09).** One tree call and small file reads, kept by commit.
*Done when:* scanning the same commit twice makes no GitHub calls the second time. (One call remains: asking which commit the branch is on.)

**5. Detection engine** ([0013](decisions/0013-detect-apps-before-building.md)). **Partly done (2026-11-09):** `internal/detect` finds apps 3 levels deep, by framework, and warns about workspace dependencies. Still to do: reading existing config, and building workspaces.
- Read existing config first, in order: `meshly.yaml`, `vercel.json`, Railway's config, `render.yaml`, `Procfile`, `docker-compose.yml`, then the folders.
- Walk folders 3 levels deep, skipping `node_modules`, `dist` and `vendor`.
- Group by framework, not folder name.
- Recognize workspaces (npm, pnpm, Turborepo, Nx).

*Done when:* a corpus of real repositories gives the expected apps, and a test fails if our rules and Railpack disagree on the sample apps.

**6. Predictions. Done (2026-11-09), apart from install commands, "how sure" beyond sure or not, and size from real memory use.** Each comes with its reason ("found `express` in `backend/package.json`") and how sure we are.

| We predict | From |
|---|---|
| Apps and their folders | Manifests in each folder |
| Framework, frontend or backend | Dependency and file rules |
| Package manager and language version | Lockfiles, `.nvmrc`, `engines`, `.python-version`, `go.mod` |
| Install, build and start commands, output folder | Framework defaults and `package.json` scripts |
| Port | `process.env.PORT`, `listen(…)`, framework defaults |
| Routes | The one frontend at `/`, backends under `/api` |
| Variable names | `.env.example`, `process.env.X`, `import.meta.env.VITE_X`, and the like |
| Plain or secret, build-time or runtime | Names and prefixes. `VITE_*` and `NEXT_PUBLIC_*` are build-time and public |
| Resources it needs | `mongoose` or `pg` means a database, `ioredis` a cache, `multer.diskStorage` a bucket |
| Size | Framework defaults first, then real memory use from earlier runs |

*Done when:* on `Multivendor-ecommerce-application`, the result needs no manual changes other than filling in secret values.

**7. Import screen. Partly done (2026-11-09):** `/deploy/import` takes a public repository's address and shows the tree, cards, variables and pasted `.env`. The repository picker waits for the GitHub App (step 3). The preset is shown, not changed, because Railpack decides the real build. A repository picker with framework badges, then the tree of apps found, a card for each, a preset and root folder that can be changed, a variables editor that accepts a pasted `.env`, and a review of the plan.
*Done when:* someone who has never seen the platform deploys a two-app repository without typing a folder, port or command.

**8. Checks before building. Partly done (2026-11-09):** binding to `127.0.0.1` is not checked yet. Uploads written to disk, SQLite, a hard-coded port, binding to `127.0.0.1`, `localhost` URLs in the code, a secret marked as build-time, a required variable left empty.
*Done when:* each check has a test repository that triggers it.

## Phase 3: Deploy loop

**9. Builder upgrades.** A per-build GitHub token, building from the repository root for workspaces, reporting Railpack's plan as data, a kept BuildKit cache, starting a stopped builder on demand, and a per-user build limit.
*Done when:* a private workspace repository builds, and one user's queue can't block another's.

**10. Deploy a whole plan. Partly done (2026-11-09):** Import all creates every app or none ([0018](decisions/0018-import-apps-together.md)) from one commit, with addresses filled in before building. Not released as one batch yet. Build every app, fill in the addresses (`VITE_API_BASE`, `FRONTEND_URL`) before building, and release them as one batch.
*Done when:* the two multivendor apps deploy together and talk to each other with nothing set by hand.

**11. Follow a deploy.** Steps instead of a wall of logs (queued, downloading, installing, building, pushing, starting), with known build errors and runtime faults explained and a suggested fix.
*Done when:* the failures we have actually hit (a wrong port, a trailing slash, a missing start command) each get the right explanation.

**12. Edit and roll back. Variables and secrets are done (2026-11-09, [0019](decisions/0019-changing-a-running-apps-variables.md)).** Still to do: command, port and size, and rolling back a whole batch. Changing variables, command, port or size makes a new release. Roll back one resource or a whole batch, for image apps as well as source apps, with a rule for how long images are kept.
*Done when:* a change is rolled out with no failed requests, and a rollback restores the old variables too.

**13. Deploy on push** for the production branch. Rebuild only the resources whose folder changed, and post the status on the commit.
*Done when:* a push to one app's folder rebuilds only that app.

**14. Environments.** Production and staging, with variables per environment.
*Done when:* staging and production run different variables from the same repository.

**15. Previews.** One environment per pull request: a temporary address, one copy of each app, first to be evicted, the link posted on the pull request, no secrets for forks, removed when the pull request closes.
*Done when:* a pull request gets a working frontend talking to its own preview backend.

**16. One address per project,** with `/` and `/api` going to different resources. The front proxy looks up host and path and sets `x-piko-endpoint`. CORS problems disappear.
*Done when:* the multivendor shop runs with an empty `VITE_API_BASE`.

**17. Custom domains** with certificates.
*Done when:* a domain you own serves an app over HTTPS, and a second account can't claim it.

**18. HTTP health checks:** restart first, then move.
*Done when:* an app that starts answering 500 gets restarted and then moved.

**18a. Measure running apps.** Reading the code can't cover every language and library, so also watch what an app does. Each machine reports how much each copy has written to its own disk, and how much memory it really uses. The app's page warns when files are being written that will be lost when it moves, and suggests a size from real use. This also gives the numbers for the disk limit in Phase 0.
*Done when:* an app that saves uploads with a library we don't recognize gets the warning, and an app that runs out of memory is told which size to pick.

## Phase 4: Platform scale

This runs alongside Phases 2 and 3. Each row starts when its limit gets close, in the order they will run out:

| Today | Why it won't scale | Long-term |
|---|---|---|
| Every image byte passes through the control plane (`internal/cp/imagegate.go`) and sits on its disk | Pulls compete with the API for bandwidth, and old images are never cleaned up | Registry on S3 or R2: we check permission, storage serves the bytes, and a cleanup rule removes old images |
| One builder, oldest build first | A slow build holds up everyone else | A pool of builders |
| One control plane. Wakeups are in-process (`internal/cp/desired.go`) and the scheduler, liveness and metering loops have no leader lock (`internal/cp/api.go`) | A second copy can't safely run, and the one copy is a single point of failure | Postgres `LISTEN/NOTIFY` for wakeups and a leader lock for the loops |
| One Piko server | All visitor traffic, and a single point of failure | A Piko cluster |
| Static files come from one machine through a tunnel | Slow for distant visitors | A CDN for built static files |

## Phase 5: Beyond web apps

Each kind plugs into the resource model. In order, because each depends on the ones before:

**19. Workers and cron jobs.** A worker is a service with no address; a cron job is the existing job with a schedule. **Cron jobs built 2026-11-12** (`internal/cp/jobs.go`, `cron.go`); workers not started. Not yet in jobs: secrets, images built from source.

**20. Private networks inside a project.** On one machine first, then between machines, which needs an overlay network. Secrets that are database passwords stop crossing the public internet.

**21. Volumes** on organizations' servers and platform machines, with the resource pinned and backed up. Community machines get a temporary disk that is wiped when the app moves. Billing gains a meter for storage.

**22. Managed databases and caches,** with generated passwords and backups, bound to apps through the plan. Database logins go through a proxy, so community machines never hold the password.

**23. Buckets,** reached through the `/egress` proxy, so an app's uploads survive moves.

**24. Terminal access,** in the browser and through `meshly ssh`, carried over the agent's outgoing connection. **Built for VPSs 2026-11-15** (`internal/cp/tunnel.go`, `internal/agent/sessions.go`), **and for sandboxes 2026-12-26** (`internal/cp/sandboxterminal.go`, [0053](decisions/0053-sandbox-terminal.md)); the same streams can carry a shell into an app's container.

**25. VPS** ([0017](decisions/0017-vps.md), [0020](decisions/0020-vps-first-version.md), [0021](decisions/0021-vps-copies.md), [0022](decisions/0022-vps-write-log.md)). **First version built 2026-11-15:** a system container placed once and kept on its machine, SSH keys, start, stop, reboot, delete, billing, the dashboard's VPS pages. **Copies built 2026-11-16:** each VPS has its own ext4 disk image (10/20/40 GB, which is also its quota) in an XFS reflink store; every minute its machine sends the changed blocks, sealed, to `VPS_COPIES` (a folder or S3); the control plane applies them in order with generation fencing in Postgres; a VPS whose machine is offline past its `move_after_min` (or on **Move now**) restarts elsewhere from its newest copy. **Write log built 2026-11-19** ([0022](decisions/0022-vps-write-log.md)): VPS disks served through NBD by the agent, every write logged and sent to the hub within seconds (Fast mode), photos every 15 minutes and as the one fallback, the disk slowed when its upload falls behind its budget, lag on the dashboard. **Network built 2026-12-11** ([0044](decisions/0044-vps-network-through-gateways.md)): WireGuard tunnels from each VPS to gateways Meshly rents. This gives a private network per owner with addresses kept for life, one fixed outgoing address, and public addresses of their own. Tunnels fail closed. `VPS_EGRESS` forces strangers' VPSs through a gateway, and an address history answers abuse reports. It is waiting for a real gateway, the week of measurements from Pakistani internet companies, and the PTA question. Next, in order:
1. Turn copies on for the live server: an S3 bucket, xfsprogs on providers (`meshly join`, the desktop app's WSL image), the nginx upload rule.
2. Measure real flush and write rates and round trips from several ISPs (the research's step 0).
3. The hub's group commit: all VPSs' batches as one object every 1-2 s, before the fleet passes a few hundred VPSs.
4. Safe mode (fsync waits for the hub) with a hub in Mumbai, for machines under 100 ms from it, with an install pause.
5. The microVM tier (Cloud Hypervisor, the Ubuntu cloud image, cloud-init) on machines that report `kvm`; its write log behind vhost-user-blk.
6. Outgoing limits (port 25, the host's own network), and an exit for flagged VPSs. The exit exists since 0044, as a gateway that a whole cloud's VPSs can be sent through (`VPS_EGRESS`). Still to come: sending one flagged VPS through it, and a second gateway per region that takes over when one is down.
7. Machines without NBD: idle VPSs copied less often (ext4's freeze rewrites its superblock, so every interval sends a tiny pack).

**26. Compose import and templates.** Both produce plans. Compose translates only the allowed fields and never runs the user's file as it is: `privileged`, `network_mode: host` and host folders would break out of our limits.

**Later:** Arm machines (multi-architecture images), postponed on 2026-11-07. Since the Mac port (2026-12-11), Macs with Apple chips share from an ARM VM (`linux/arm64`), and the scheduler places a copy there only when its image also has an ARM build (read from its registry). Since 2026-12-26 ARM Linux servers join the same way, with `install.sh`. The builder and VPSs are still x86 (`linux/amd64`): an image with no amd64 build is refused at deploy, and import warns about repositories that pin ARM ([0026](decisions/0026-read-images-before-deploying.md)). Since 2027-01-01 a builder that can run ARM programs (QEMU, set up by `meshly join --builder`) builds each app from source for ARM too and pushes one image with both builds; the control plane reads it from its own registry when the build ends, so apps built from source can run on Macs. If the ARM build fails, the app keeps its x86 build and stays on x86 machines.

**Later, for laptop owners:** Meshly starts at Windows sign-in, so a shared laptop shares again after a restart without opening the app ([0027](decisions/0027-keep-wsl-awake.md) keeps Ubuntu running only once Meshly has been opened).

## Limits we can't engineer away

On a machine we don't control, the owner has root. They can read an app's files and environment, change them, and read its traffic on that machine, and we can't reliably detect it, since the owner also controls the agent that reports to us. The only real fix is confidential computing (AMD SEV-SNP, Intel TDX), which volunteers' laptops don't have.

So a machine receives a built image, not the repository, and never gets secrets inside the image. It is not true that machines can't see the code: for Node, Python, PHP and Ruby, the image holds the source files. Code and data that must stay private belong on an organization's own servers.

Machines behind NAT can't offer a public IP themselves. A VPS gets one only through Meshly's gateways ([0044](decisions/0044-vps-network-through-gateways.md)), so its traffic takes the trip to the gateway. A global network of edge locations is out of reach until we run our own in several regions.
