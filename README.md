# Meshly control plane

This is Meshly's control plane: the API, the database, the scheduler, the Labs API, the VPS gateway and the admin CLI. Meshly is a DevWeekends project, open source under the MIT license.

Meshly's code lives in four repositories, each with its full history:

| Repository | What is in it |
| --- | --- |
| [meshly-control-plane](https://github.com/devweekends/meshly-control-plane) (this one) | `cmd/controlplane`, `cmd/gateway`, `cmd/fyp` (admin CLI), `internal/cp`, the shared packages in `pkg/`, `contracts/`, `docs/`, research notes and operations scripts |
| [meshly-agent](https://github.com/devweekends/meshly-agent) | the agent that runs on shared machines, the `meshly` CLI, the desktop app for Windows and Macs, the lab guest agent, the installers and the lab kernel and tools |
| [meshly-frontend](https://github.com/devweekends/meshly-frontend) | the dashboard and landing page (React) |
| [meshly-sdk](https://github.com/devweekends/meshly-sdk) | the JavaScript SDK for the Labs API |

The packages the agent and the control plane share live here in `pkg/` (`proto`, `tunnel`, `labguest`, `vpsdisk`, `wgkey`, `gateway`), and the agent imports them from this module. The dashboard is embedded from `internal/cp/ui`, a committed build of meshly-frontend, so `go build` needs no Node. Paths below that start with `web/`, `sdk/`, `cmd/agent`, `cmd/meshly`, `cmd/meshly-desktop`, `internal/agent` or `packaging/` are now in those repositories.

For now the live server is still deployed from the team's earlier repository, so CI here builds and tests but releases nothing.

## The platform

One platform, one API and one database for two clouds:

- **Community cloud**: anyone shares a laptop's spare CPU and memory (desktop app) or uses capacity others share. Providers earn credits for every minute their machines run apps; consumers spend them. `org_id` is empty.
- **Organization clouds**: an organization's own Linux servers, used only by its members, at no cost (usage is still recorded). `org_id` is set.

Consumers deploy a container image and get a public URL (`https://<app>.<apps-domain>`). The owner of a shared machine always comes first.

### Signing in

People sign up and log in with an email and a password, or with **Continue with Google** or **Continue with GitHub** when the server has those set up ([0028](docs/decisions/0028-sign-in-with-google-and-github.md), [operations](docs/operations.md#sign-in-with-google)). The first time, sign-up asks only which cloud and role, with no password. If a password account already has that email, its password is asked once to join the two; after that the button signs straight in. Signing in with GitHub also connects GitHub for importing repositories. **Account** in the account menu shows the ways someone signs in: they can connect or disconnect Google and GitHub, and set or change a password, which the desktop app needs (the `meshly` command signs in in the browser instead). The last way in can't be removed. They also change their name and email there, see and sign out their other devices, download their data and delete their account ([0078](docs/decisions/0078-confirm-an-email-before-the-welcome-credits.md), [0080](docs/decisions/0080-delete-your-account.md)).

**The 1,000 welcome credits wait for the email to be confirmed** when someone signs up with a password and the server sends email: they can look around meanwhile. One network makes at most `SIGNUPS_PER_HOUR` accounts an hour (5; 0 for no limit). A platform admin can **suspend** an account on **Admin > People**, which signs it out and stops all it runs without deleting anything, and restore it ([0079](docs/decisions/0079-suspend-an-account.md)).

The [privacy policy](https://meshlycloud.com/privacy) and [terms](https://meshlycloud.com/terms) are pages of the dashboard (`web/src/pages/legal.tsx`), linked from the landing page and sign-up. They say what the platform really collects, keeps and shares ([0029](docs/decisions/0029-privacy-policy-and-terms.md)), so they change in the same commit as anything that changes that.

**A forgotten password is reset by email** ([0043](docs/decisions/0043-reset-a-forgotten-password.md)), as with Google or GitHub. **Forgot password?** on Log in (and in the desktop app) emails a link and a 6-digit code that work once, for 10 minutes; the page answers the same whether or not an account uses the address, and the email says which: a reset, "you sign in with Google" (with a way to add a password), or "no account uses this address". Saving the new password signs out every device, signs this browser in, confirms the email and sends a "password changed" email. New passwords anywhere (sign-up, Account, reset) are refused when they appear in data breaches (Have I Been Pwned, which sees only a hash prefix). After 5 wrong passwords from one address, sign-in waits, 30 seconds and doubling; the account is never locked. Email goes through Resend (`RESEND_API_KEY`); without it Forgot password is hidden, and `scripts/dev-up.sh` writes emails to `cp.log`.

**Analytics and a bot check, off until set** ([operations](docs/operations.md#analytics-and-the-bot-check)): with `GOOGLE_ANALYTICS` and `POSTHOG_KEY` the web app reports visits to Google Analytics and PostHog, and PostHog records sessions with inputs masked, and all text masked while signed in or on the dashboard. Addresses go without their query or hash. With `TURNSTILE_SITE_KEY` and `TURNSTILE_SECRET`, sign-up, a forgotten password and the front page's use case form need a Cloudflare Turnstile token, which the control plane redeems before acting; sign-in keeps its guessing limits instead. `GET /api/v1/site` tells the web app what is on, so a self-hosted server sends nothing to any of them.

**A security log keeps where people sign up and sign in from** ([0055](docs/decisions/0055-security-log.md)): sign-ups, sign-ins, failed sign-ins and changes to an account (passwords, email, Google and GitHub, admin and role changes, suspending), each with the address and the browser or app, for a year. Only platform admins see it: **Admin > People** shows each person's sign-up address and last sign-in, **Security log** opens their rows, and an address opens everything from it. The address is the one nginx vouches for (`CLIENT_IP_HEADER`, [operations](docs/operations.md#visitors-addresses-and-the-security-log)); without it the rows keep none.

**The meshly command signs in in the browser** ([0034](docs/decisions/0034-sign-in-a-terminal-in-the-browser.md)), as Claude Code does. `meshly login` and `meshly join` (without `--key`) open the browser on `/activate` with a short code, or print the address and the code for a computer with no screen; the person signs in there any way they like, checks the code and what is asking, and presses **Allow**. The terminal then gets a session (`login`) or its machine's join key (`join`), once. On Linux one line does all of it: `curl -fsSL https://meshlycloud.com/install.sh | sudo sh` checks the computer, installs Podman and `meshly`, asks how much to share and joins. `meshly join` downloads the agent and the lab tools before it opens the browser, so the agent starts as soon as the person allows the computer. On the owner's own computer (no `--key`) it then asks whether to share it with Edorax's labs too (when the computer can run them and there is a terminal), and opens the computer's page, `/provide/<machine id>`, with what it shares and earns; the page's Edorax labs card shows `sudo meshly labs on` or `off`. `--key` still works for scripts and servers nobody can sign in from. The agent keeps a share changed later with `meshly limits` or the app across restarts (its `owner.json`); running `meshly join` again replaces that with what join asks for.

**The desktop app signs in with Google and GitHub too** ([0047](docs/decisions/0047-desktop-app-signs-in-in-the-browser.md)), as Claude's desktop app does. Google won't sign in inside an app's window, so **Continue with Google** (or GitHub) opens the person's browser on `/desktop-signin`, straight at Google. Once they're signed in, the browser goes back to the app on `127.0.0.1` with a one-time code, which the app trades for a desktop session with a PKCE verifier it kept. Nothing to copy or compare. The app then goes on to share the laptop.

**Docs:** [`docs/README.md`](docs/README.md) has the roadmap, the decisions behind the system and what they cost, what went wrong and why, and how to run the live platform. Every change updates them in the same commit.

### How an organization works

1. Anyone signs up and picks **New organization**: they become its **admin**.
2. The admin invites two kinds of people, each through their own link. The **Members** page's link brings in **members** (say, a university lab's maintainer), who bring their own servers. The **Consumers** page's link brings in **consumers**, who deploy. Each link can be replaced; people who joined stay. (In the API and database, members are `maintainer` and consumers `member`.)
3. The admin and every member have **their own server key**, on their **Servers** / **My servers** page with the command that uses it; the admin also sees (and can replace) each member's key on the Members page. On a Linux server (Podman, systemd, root) they run `sudo meshly join --server URL --key sk_…`: it asks how much CPU and memory to share and installs the agent. Any number of servers join with one key, until its person replaces it (servers that joined stay). A server belongs to the person whose key it joined with.
4. A member sees their own servers. Everyone deploys, onto all of the organization's servers, and sees their apps, logs, metrics and usage. The admin sees every server (and whose it is), every person (with their servers and apps), every app and everyone's usage; they change roles or remove a person (their apps stop and their servers leave the pool).
5. Nobody else sees the organization: the platform admin (the first account) is the only one who can look at another cloud (`?org=`).

The platform admin can also pick **Switch to user view** in their account menu. The dashboard then shows what a normal account of their kind sees: their own cloud, no Platform pages and no cloud switcher, with a bar on every page to go back. It changes only the view; the server still treats them as the admin ([0025](docs/decisions/0025-admin-user-view.md)).

Words: a **deployment** (workload) is what a consumer asked for; a **copy** (instance) runs on one machine as its **primary** (serving through a Piko tunnel) or **standby** (warm, no tunnel); an app's **size** is small, medium, large or custom CPU and memory, billed in **units** of ¼ core + 256 MB (whichever resource needs more); a **capacity promise** is what a provider shares, through the statuses **promised → provisioned → usable → used → offline**; a **lease** records one copy's use of a machine and, in the community cloud, bills its units by the minute.

## What is where (matches the LLD)

| Part | Code |
|---|---|
| Contracts: dashboard/desktop/CLI API, agent protocol | `contracts/openapi.yaml`, `contracts/agent-protocol.md` |
| API: config, Agent API (enroll, long-poll sync) | `internal/cp/api.go` |
| Router auth: sign-up (community provider/consumer, new organization, invite link), sessions | `internal/cp/accounts.go` |
| Security log: sign-ups, sign-ins, failed sign-ins and account changes with addresses, kept a year | `internal/cp/securitylog.go` |
| Confirming an email, and changing it; devices; suspending; account deletion and data download | `internal/cp/emailconfirm.go`, `sessions.go`, `suspend.go`, `accountdata.go` |
| Organizations: invite links, each person's server key, members, who sees which cloud | `internal/cp/orgs.go` |
| Capacity: promises, statuses, free memory, sizes | `internal/cp/capacity.go` |
| Machine registry: join (capped at the hardware), check-in | `internal/cp/registry.go` |
| Scheduler: `Strategy` (Community, Org, Standby), standby promotion, failovers | `internal/cp/scheduler.go` |
| Desired state, versions, wake-ups | `internal/cp/desired.go` |
| Secrets: sealed storage, where each one goes, the `/egress` proxy for community API keys | `internal/cp/secrets.go`, `internal/cp/egress.go` |
| Images: the digest a tag points to, asked of its registry (HEAD, anonymous token, public addresses only) | `internal/cp/images.go` |
| Image details before a deploy: the platforms it is built for and the ports it declares (`EXPOSE`), read from its registry without its layers, kept by digest | `internal/cp/imageinspect.go` |
| Image registry gate: a build pushes only its own app, while it runs; a machine pulls only the apps it has a copy of; the registry behind listens on 127.0.0.1 and never sees a token | `internal/cp/imagegate.go` |
| Builds from source: GitHub repository → builder machine (Dockerfile, or Railpack) → registry → redeploy; builder role, history, rollback to a build | `internal/cp/builds.go`, `internal/agent/builder.go` |
| Redeploy: a new build replaces the copies one at a time, at the same address, rolled back if it fails | `internal/cp/rollout.go` |
| Health: offline 30 s, lost 2 min, Piko tunnel status (down in ~15 s), lease ends | `internal/cp/liveness.go` |
| App health checks: each copy (standbys too) checked by its agent over HTTP (a path answers 2xx/3xx) or TCP; visitors only after a pass; restarted after N failures in a row, moved after 3 restarts | `internal/agent/health.go`, `internal/cp/health.go` |
| Leases, the per-minute credit meter (community only), usage | `internal/cp/leases.go` |
| Metrics ingest: VictoriaMetrics, SQLite fallback | `internal/cp/metrics_vm.go`, `internal/cp/metrics.go` |
| Logs: each copy's latest lines (Postgres, the live view), every line (VictoriaLogs, the searchable history) | `internal/cp/logs.go` |
| Custom domains: an app's own names (`shop.example.com`), proven with a TXT record and one owner each, served over HTTPS with Let's Encrypt certificates (for verified names only) and passed to Piko with `x-piko-endpoint` | `internal/cp/domains.go`, `internal/cp/domains_serve.go` |
| VPSs: placement, moving when a machine is gone, SSH keys, power, billing | `internal/cp/vps.go` |
| VPS copies: accepting them in order (fencing), restore maps, checkpoints, cleanup | `internal/cp/vpscopies.go` |
| Disk images, the XFS reflink store, photos, changed blocks, sealed packs | `pkg/vpsdisk/` |
| Where copies are kept: a folder or S3 (SigV4) | `internal/objstore/` |
| The agents' own tunnels (WebSocket + yamux) and the VPS terminal and SSH relays | `internal/cp/tunnel.go`, `pkg/tunnel/` |
| Agent: VPS containers, their disks, terminals and the SSH server into them | `internal/agent/vps.go`, `internal/agent/sessions.go` |
| Agent: sending copies and restoring them | `internal/agent/copies.go` |
| Agent: VPS disks served through NBD, their write logs, sending batches | `internal/agent/diskserver.go`, `internal/agent/logship.go` |
| The NBD server and netlink device setup | `internal/nbd/` |
| A disk's write log, merged batches, sealing | `internal/wlog/` |
| The hub's side of the write log | `internal/cp/vpslog.go` |
| Database: PostgreSQL 16 | `internal/cp/store.go`, `internal/cp/db.go` |
| Dashboard API and the embedded dashboard | `internal/cp/web.go`, built from `web/` into `internal/cp/ui` |
| Agent: enroll, host report, owner guard, sync, reconcile, Podman (`--env-file`), tunnels (Piko's Go library), local API | `internal/agent/` |
| Desktop app for Windows laptops (WebView2) and Macs with Apple chips (a tab in the browser; the agent runs in a Lima VM) | `cmd/meshly-desktop` |
| CLI for Linux servers (`meshly join` installs the agent as a systemd service), and `meshly ssh` into a VPS from any computer. It was called `ccloud` until 2026-11-23 ([0033](docs/decisions/0033-the-cli-is-called-meshly.md)) | `cmd/meshly` |
| Admin-token CLI | `cmd/fyp` |

## Reliability modes

| Mode | Copies | When a machine is lost |
|---|---|---|
| spot | 1 | a new copy starts elsewhere (image pull + start) |
| standby | 1 primary + 1 warm standby on another provider's machine | the standby is promoted: its tunnel opens (measured ~17 s for an abrupt drop: 15 s to be sure the machine is gone, then about 1 s) |
| active | 2–5, all serving | Piko spreads requests over the others; a replacement starts |

Every failover is recorded (from, to, how, seconds back to serving) and shown in the dashboard.

## Paying for it

Credits pay for what runs on community machines; machines' owners earn them ([0052](docs/decisions/0052-real-billing.md)). Inside an organization nobody pays.

- **What things cost.** 9 credits an hour per unit (a quarter core or 256 MB, whichever is more) for apps, jobs, labs and sandboxes, billed by the minute or finer; a warm standby a quarter of that, and a VPS 2.1. A new account starts with 1,000 credits. Keeping things costs credits by the hour too: a VPS's disk per GB (on or off), snapshots per GB, a public address. What runs on your own machine costs you nothing.
- **Starting needs credits.** An app or a VPS needs an hour of its cost to start. A sandbox holds credits for its whole time limit, on top of the time left on your other sandboxes; giving it more time holds more.
- **At zero.** Nothing new starts (402 `no_credits`, with `balance`, `needed` and `add_credits_url`), and sandboxes end at once. An hour later (`BILLING_GRACE`) apps pause, VPSs power off and job runs stop; nothing is deleted. Add credits and they start again by themselves within a minute. Emails say when credits run low (a day left), run out, and when things stop and start again.
- **Buying credits.** The Credits page sells the packs in `BILLING_PACKS`. A bank transfer, Raast or wallet payment shows the account (`BILLING_BANK`) and a reference to write on it; once an admin sees the money and confirms it on **Admin, Payments**, the credits arrive with a numbered receipt by email. Admins can cancel, refund, and give or take credits with a reason. Cards are paid on [Polar](https://polar.sh)'s page once it is set up (`controlplane polar-setup`): its signed webhook adds the credits within seconds, and a refund there takes them back. Other providers plug in the same way, through `/api/v1/payments/webhook/{provider}`. Setting it up: [operations](docs/operations.md#billing-and-payments).

## What the deploy form and the dashboard tell you

The dashboard says what an app costs and whether it can start before it is created, in plain words ([0030](docs/decisions/0030-plain-words-and-prices.md)):

- **Prices on every choice.** Each size and reliability card in **New deployment** shows its credits an hour, and the cost says how it is made up ("9 an hour to serve, 2.25 for the warm standby") and how long the balance lasts with it.
- **Room, before creating.** The form reads `GET /api/v1/pool`, which lists what each machine has free without saying whose it is (`free`). Every copy needs a machine of its own, so it says when nothing has room ("It won't start yet"), and when a standby or some active copies will wait for more machines. The app can still be created: it starts when there is room.
- **How long credits last.** `/api/v1/me` and `/api/v1/credits` carry `spend_per_hour` and `earn_per_hour`, the rates of the person's open leases right now. The Credits page shows them and how long the balance lasts at that rate, net of what their machines earn. With under 2 hours left, or once it is used up, a bar on every page says so and offers **Share a machine**.
- **One way in.** **New deployment** starts both an image and a GitHub repository (its **GitHub repository** choice opens the import page).
- An address that leads nowhere shows **Page not found** instead of the home page.

An app's page ([0031](docs/decisions/0031-what-an-apps-page-shows.md)):

- **Metrics** shows visitors' requests a minute with the failed ones (5xx, or the app didn't answer), the time to answer (average, and 95 in 100 where VictoriaMetrics keeps the numbers), and CPU and memory, for all copies or one. The agent counts requests by reading each tunnel stream on the side as HTTP/1, changing nothing in it; apps that don't speak HTTP have no request numbers.
- **Logs** shows the running copies first, the serving one first of all, with a list to pick any copy, a filter, and **Download**; the history searches and downloads the same way.
- **Overview** lists the current copies first, with the old ones folded away, and counts as serving only the copies meant to serve (a standby waits).
- A failed health check names the app's own port, and an image that lists other ports than the one given has to be picked from, or the port kept on purpose.
- **The ports the app really listens on**, read by its machine once it runs ([0032](docs/decisions/0032-see-the-ports-an-app-listens-on.md)). When the app's port isn't among them, the page says so and offers each as a button: a click moves the app to that port one copy at a time (`PUT …/config` with `port`), and a copy that fails puts the old port back. An app bound to 127.0.0.1 inside its container is pointed out too, since nothing from outside reaches it.

## Secrets

An app's secrets are stored encrypted (AES-256-GCM under `SECRETS_KEY`) and never shown again; the dashboard shows each one's name and where it is. Where a secret goes depends on the cloud:

| | Organization cloud | Community cloud |
|---|---|---|
| Plain variable | in the container | in the container |
| API key (a secret with a host) | in the container | **stays in the control plane**: the container gets a stand-in key (`ccs_…`) |
| Secret the app uses itself (signing key, database password) | in the container | in the container, and the dashboard warns that the machine's owner can read it |

A community app calls its API through the control plane, with the stand-in key where the real key would go (Bearer, Basic auth, a header of its own, or the query):

```
app ──Bearer ccs_…──► https://<cp>/egress/v1/chat ──Bearer sk-…──► https://api.openai.com/v1/chat
```

The control plane checks the stand-in key (signed, and its copy still running), puts the real key in its place, calls that key's one host over HTTPS on a public address only, and streams the answer back. A key may name a variable for the API's address (`OPENAI_BASE_URL`): it is set to `/egress` in the community cloud, so SDKs that read it need no code change. Each copy may make 10 calls a second (`-egress-rate`); calls are counted per key; a key kept in the control plane can be changed in place (`PUT /api/v1/deployments/{name}/secrets/{secret}`), with no restart. Code in `internal/cp/secrets.go` and `internal/cp/egress.go`.

## Changing variables and secrets

An app's Settings tab changes them while it runs (`PUT /api/v1/deployments/{name}/config`). New copies start with the new values, the old ones stop once the new ones serve, and a copy that fails puts the old values back. A value built into the app (`VITE_…`, `NEXT_PUBLIC_…` and the like) builds the commit it already runs first, and nothing changes unless that build succeeds. See [0019](docs/decisions/0019-changing-a-running-apps-variables.md).

## Redeploy: a new build at the same address

A deploy pins the build the image's tag points to (its digest), and machines run that exact build, so every copy runs the same code. After pushing a new build to the same tag, **Redeploy** on the app's page asks the registry again. A new digest replaces the copies one at a time: a new copy starts, and an old one stops only once the new one serves (Piko spreads visitors over both meanwhile). A tunnel opens only once its app answers on its port.

| Mode | How the copies are replaced |
|---|---|
| spot | a new copy on another machine, then the old one stops; with no room elsewhere, it restarts in place (a short gap) |
| standby | the standby is replaced first, promoted beside the old primary, then the old primary stops and a fresh standby follows |
| active | one copy at a time; the others keep serving |

If a copy of the new build fails, or does not serve within 15 minutes, the app goes back to the build it ran and the page says why. A failed app runs again after a redeploy.

Measured locally (two agents, a request every 100 ms): the switch took about 6 s, and one request failed, at the moment the old copy's tunnel closed. Piko v0.10.1 learns that a tunnel is going away from the next request it sends there, and answers that one with 502 instead of trying another copy.

## Images are read before they run

Machines are x86 (`linux/amd64`) or ARM (`linux/arm64`): ARM Linux servers, and the VM a Mac shares from ([Sharing a Mac](#sharing-a-mac)). An ARM machine gets an app only when its image also has an ARM build, and no machine gets one before its first check-in, which says its CPU type. The builder is x86. Before an image is deployed, a job's image is set, or Redeploy moves an app to a new build, the control plane reads the image's manifest and config from its registry, never its layers ([0026](docs/decisions/0026-read-images-before-deploying.md)):

- **CPU type.** An image with no `linux/amd64` build is refused with a plain message, such as "This image is built only for ARM (arm64). Our machines are x86 (amd64), so it can't run here." Redeploy refuses such a build too, and the app keeps the one it runs.
- **Port.** The deploy form asks `GET /api/v1/images/inspect?image=…` as the image is typed. When the image declares exactly one TCP port, the form fills it in. While the port typed isn't one the image declares, the form offers each of the image's ports as a button (named when well known, such as "15672 · web UI") and goes on only once one is picked or "Keep port 80" is ticked ([0031](docs/decisions/0031-what-an-apps-page-shows.md)). At deploy, another port is still used (its owner may know better), and the answer carries a warning that the app's page shows. An image app gets no `PORT` variable: its traffic goes to the port given, and if nothing answers there, no tunnel opens and visitors get 502 Bad Gateway ([2026-11-18](docs/incidents/2026-11-18-image-port-mismatch-502.md)).
- **When the registry can't be asked** (a private image, an unknown tag, a registry that is down or answers oddly), the deploy goes ahead as before, and the control plane logs it. Images built here aren't read: the builder makes amd64 images.
- What was read is kept by digest (500 images), since a digest never changes and Docker Hub counts each manifest read as a pull. Each person may look up 20 images at once, then one every 2 seconds.

## Import from GitHub

It starts from **New deployment → GitHub repository**. With the [GitHub App](docs/operations.md#github-app) set up, people connect GitHub on this page and can deploy private ones. The page has one card: their repository list, then the address, the branch and **Find apps**, the one button that reads a repository. Picking from the list only fills in the address (on the default branch); a pasted address works the same, private ones they let us read included. One app found goes to the deploy form with the reliability and lease picked here and its own name; several deploy together from this page. Their access is GitHub's answer to their own token each time ([0014](docs/decisions/0014-github-app.md)). A public repository can always be pasted by address. Each app has an **Add variable** button for anything the code didn't show, one at a time or by pasting `NAME=value` lines.

`/deploy/import` reads a repository before anything is built (`GET /api/v1/repositories/inspect`) and shows the apps in it: framework, commands, port, the variables they read, what they depend on, what would go wrong, and why we think so. One app can go to the deploy form already filled in. Several can be deployed together (`POST /api/v1/imports`): all of them or none, from one commit, with each app's address in the others' variables wherever the code shows what shape it takes. The code is `internal/detect`, which only reads files. See [0013](docs/decisions/0013-detect-apps-before-building.md) and [0018](docs/decisions/0018-import-apps-together.md).

It also warns when a repository pins ARM, which our x86 machines can't run: `FROM --platform=linux/arm64` or an `arm64v8/…` / `arm32v7/…` base image in a Dockerfile, a Dockerfile or shell script that downloads only an `arm64`/`aarch64` build (a file that also names x86 is picking by machine, and isn't flagged), or `platform: linux/arm64` in a compose file.

## Deploy from source

Deploy takes a public GitHub repository instead of an image (`source: {repo, branch?, folder?, build_cmd?, start_cmd?}`). The control plane pins the branch's newest commit and queues a build; a **builder** builds it and pushes the image to the control plane's registry; the app then starts like any other, at that image's digest.

- **Builders** are added by the platform admin in Admin > Builders (`POST /api/v1/admin/builders`): a one-time join key, and the machine that joins with it (`sudo meshly join --builder --key …`) is a builder from its first sync, and again when it joins with a new key. What they build runs on every machine an app moves to, so they must be trusted like the platform; they run no apps, so no app can tamper with a build, and they are nobody's shared capacity. One build at a time each; a lost builder's build goes to another. (`PUT /api/v1/admin/machines/{id}/role` still turns a machine that joined one into the other.)
- **How it is built:** the repository's Dockerfile if it has one, otherwise [Railpack](https://railpack.com), which works out the language and framework (a comparison of seven frameworks put it ahead of Heroku's and Paketo's buildpacks: 5 of 7 apps served unchanged, and the smallest images). A builder needs Docker (or Podman), Railpack and BuildKit (`-buildkit-host`); `meshly join --builder` checks for Docker and Railpack and starts the BuildKit container.
- **A builder uploads straight to the registry**, not through a proxy that caps request bodies (Cloudflare's stops at 100 MB). On meshlycloud.com the builder sits in the main server's AWS network: its `/etc/hosts` sends the registry's name to the server's private address, and Docker trusts the server's own certificate for it (`/etc/docker/certs.d/<registry>/ca.crt`). nginx takes uploads (anything but GET) only from that network; machines download through Cloudflare.
- **What an app runs with:** `$PORT` (8080 unless set; a `PORT` of the owner's is also where its traffic goes) and `NODE_ENV`, `RAILS_ENV`, `RACK_ENV`, `APP_ENV` set to `production`, unless its owner sets them. Its plain variables also go to the build (`NEXT_PUBLIC_…` and the like are read then); its secrets never do, since a build keeps what it is given in the image.
- **Credentials:** a build's only one is its registry token (an HMAC of the build, only its hash stored), good for its own app's repository and only while it runs. Machines pull with their own machine token.
- **Redeploy** builds the branch's newest commit and rolls it out like a new image; a failed build leaves the app on the one it runs. Any finished build can be deployed again (`POST /api/v1/deployments/{name}/builds/{build}/deploy`).

## VPS

A VPS is a Linux machine with root (Ubuntu 24.04 or Debian 12, medium or larger), on one of the pool's machines: the community's, or an organization's own servers for its people ([0020](docs/decisions/0020-vps-first-version.md)). The dashboard's **VPS** pages create, start, stop, reboot and delete them, and open a terminal in the page; **SSH keys** holds the public keys that log in.

- **Its disk** is an ext4 image of 10, 20 or 40 GB (chosen at create; also its quota), kept in an XFS store on its machine that can clone files instantly (a `vps-store.xfs` file the agent makes when its folder isn't on XFS; needs `xfsprogs`).
- **Copies** ([0021](docs/decisions/0021-vps-copies.md)), when the control plane has `VPS_COPIES`: every minute its machine freezes the disk for a moment, clones it, and sends the blocks that changed, sealed with the VPS's own key, to a folder or an S3 bucket. The control plane accepts a copy only from the machine that holds the VPS now, built on the newest copy. If its machine is offline for more than 5 minutes (the owner can choose to wait instead, or press **Move now**), the VPS restarts on another machine from its newest copy, losing at most about a minute of changes; the old machine's disk is kept stopped for 7 days, then removed.
- **The write log** ([0022](docs/decisions/0022-vps-write-log.md)): where the machine has NBD (WSL2 does), the agent serves the VPS's disk itself (`/dev/nbdX`), logs every write, and every 2 seconds sends what the last completed flush covered, merged and sealed, so a move loses only the last few seconds. Photos then go every 15 minutes, and are the one fallback when the log can't go on (over its ceiling, damaged, or after a restart without a clean stop). When the machine's upload can't keep up, the VPS's disk can be slowed to stay within its lag budget (30 s, 5 minutes by default, or never). An agent restart doesn't touch running VPSs: the kernel holds their disks' I/O until the new agent takes them over. The dashboard shows *Live* or how far behind each VPS is.
- **Without copies** a VPS stays where it starts: while its machine is offline it shows *host offline* and waits, unbilled; a machine that leaves the platform for good takes its VPSs with it (*lost*) ([0020](docs/decisions/0020-vps-first-version.md)).
- **What runs it:** a Podman system container (`fyp-vps-<id>`) with the same CPU, memory and priority limits as apps, a network of its own, and its own user namespace where the host allows it. Its files survive stop, start, reboot and agent restarts. A microVM tier for machines with KVM comes next (the host report already says `kvm`).
- **It boots like a server** ([0035](docs/decisions/0035-vps-boots-like-a-server.md)): systemd is its first program where the machine runs Podman on cgroup v2, so services enabled in it (`systemctl enable`) start by themselves after a reboot or a move. New disks get systemd when they are made; older ones get it from **Turn on systemd** on the VPS's page. Elsewhere Meshly's own small init runs `/etc/rc.local`, cron and the startup command. The **startup command** on its page is kept running either way (`meshly-startup.service`, or a loop), started again 3 s after it stops. A move is still a restart: open connections and what was only in memory are gone.
- **Inside it** ([0037](docs/decisions/0037-vps-rescue-setup-metadata.md)): a **setup script** (at create or in Settings) runs once, as root, the first time it starts after the script was set or changed, before the startup command; its output is in `/var/log/meshly-setup.log`, and its page shows how it ended. **Rescue mode** restarts it with none of its own programs, to fix one that a change broke. `/run/meshly/metadata.json` tells programs inside its id, name, size, links and a planned move, read-only.
- **Resize** ([0038](docs/decisions/0038-vps-resize.md)): another size on its Settings tab changes its CPU and memory at once, without a restart (`podman update`), when its machine has room; billing follows from that minute. Its disk grows to 20 or 40 GB while it runs: the image, then its NBD (or loop) device, then `resize2fs` online through that device, so the write log and copies hold the grow. Disks never shrink.
- **Snapshots** ([0039](docs/decisions/0039-vps-snapshots.md)), where copies are on: **Take a snapshot** asks its machine for a copy at once and keeps it; **Roll back** restarts the VPS exactly as it was then (the disk it had stays aside on its machine for a day). A daily snapshot can be switched on (the last 7 kept). Free for now: 7 of one's own per VPS. Their packs are never cleaned up while they are kept.
- **Who may open a link** ([0042](docs/decisions/0042-vps-link-allow-lists.md)): a shared port can be limited to some addresses or ranges, checked against the visitor's real address as nginx says it (`CLIENT_IP_HEADER`); without that setting lists are refused, because `X-Forwarded-For` can be forged.
- **Moved away before a switch-off** ([0041](docs/decisions/0041-vps-moved-away-before-switch-off.md)): **Move its VPSs away** on a machine's page gives each VPS on it a planned move to a machine with room in 10 minutes, losing nothing. Meanwhile programs inside see `maintenance` in `/run/meshly/metadata.json`, and owners can move now or cancel.
- **Prices and waiting** ([0040](docs/decisions/0040-vps-price-per-state-and-waiting.md)): its Settings tab says what each state costs (only running is billed). A VPS waiting for a machine with room offers a smaller size, or to stop waiting.
- **The way in:** each agent keeps one WebSocket to the control plane (`/agent/v1/tunnel`, yamux), and the control plane opens a stream per session: the dashboard's terminal (`/api/v1/vps/{name}/terminal`, xterm.js) and `meshly ssh` (`/api/v1/vps/{name}/ssh`). Piko is not used for these: its tunnels are renewed every few minutes, which would cut every SSH session.
- **SSH:** `meshly login --server URL --email you@…` once (on Linux, macOS or Windows; the VPS page links each build), then `meshly ssh NAME [COMMAND]`, or `meshly ssh config NAME >> ~/.ssh/config` and plain `ssh NAME.meshly` (scp, sftp and VS Code's Remote-SSH too). ssh goes through the control plane over HTTPS as a `ProxyCommand`, so it works through Cloudflare. The SSH server is the agent, with the VPS's own host key (meshly pins it), letting in the owner's keys; sessions run inside the VPS with `podman exec`. `ssh -L` reaches ports on the VPS's own localhost (`ssh -L 5432:localhost:5432 NAME.meshly`), connected from inside its network namespace; `-R` is refused.
- **Links and domains** ([0036](docs/decisions/0036-vps-links-and-domains.md)), when the control plane has `VPS_LINK_URL` (`-vps-link-url`, e.g. `https://{port}-{name}.meshlycloud.com/`): a port its owner shares on the **Ports** tab gets a link such as `https://5173-box.meshlycloud.com/` that stays the same when the VPS moves. The control plane takes the visit and carries it down the tunnel of the machine the VPS is on now, to the port on the VPS's own localhost, so dev servers that listen on localhost answer too; "It's a dev server" sends them `Host: localhost:PORT`. No port opens on any machine, and no machine's address shows. Websites and WebSockets only. Where custom domains are on, a shared port can also answer on its owner's own domain, proven with a TXT record as an app's is.
- **Its network** ([0044](docs/decisions/0044-vps-network-through-gateways.md)), once Meshly runs a gateway (**Admin → Gateways**):
  - **Private network:** on its **Network** tab, its owner's VPSs reach each other on private addresses (100.64.x.y). Each VPS keeps its address for life, wherever it runs.
  - **Meshly's internet:** all of its traffic goes through the gateway, so websites see one fixed address, never its machine's home.
  - **A public address of its own:** one per VPS, two per person. The internet reaches it there on every port, TCP and UDP, and it keeps the address when it moves.
  - **How it works:** each VPS has a WireGuard tunnel to the gateway, made by its machine's agent with a key for that placement. A machine it moved away from can't use its address. With the tunnel down, a VPS whose traffic goes through Meshly has no internet at all: it never falls back to the home's.
  - **Forcing it:** `VPS_EGRESS` (`optin`, `community` or `all`) makes some VPSs' traffic go through a gateway whether their owners chose it or not.
  - **Inside the VPS:** `/run/meshly/metadata.json` lists its address and its owner's other VPSs.
  - **On machines:** they need `wireguard-tools`, which the installers add.
- **Billing:** per minute while it runs, like a primary copy. Its disk, snapshots and a public address cost credits by the hour while it keeps them, on or off ([0052](docs/decisions/0052-real-billing.md)).
- **Guardrails:** a VPS reaches the internet, and nothing else around it: not the machine it runs on (only DNS, from Podman's resolver), not the network around it (the volunteer's router and other computers), cloud metadata, or any private, link-local, shared or multicast address; and no mail on port 25. The agent keeps the rules in an nftables table of its own (`meshly_vps_<machine>`), keyed by each VPS network's bridge, written before a VPS starts. Installers add `nftables` and a range of user ids for Podman (`containers:2147483647:2147483648` in `/etc/subuid` and `/etc/subgid`), so each VPS gets a user namespace of its own.
- **Usage:** each machine reports a running VPS's CPU and memory under its id, so its **Usage** tab shows one line across moves, and the machine's own graphs count VPSs with apps.
- **Honest limits:** on a community machine its owner can look inside a running VPS (the dashboard asks people to confirm they understand). Copies are sealed in storage, not on the machine it runs on. Outgoing traffic leaves from the machine's address unless it goes through a gateway, and even then its DNS lookups go through the machine. `nproc` and `free` inside show the whole machine; the limits still apply.

## Agent sandboxes

Throw-away Linux computers for AI agents and scripts ([0046](docs/decisions/0046-agent-sandboxes.md), [sandbox-api.yaml](contracts/sandbox-api.yaml)). A person makes a key on the dashboard's **Sandboxes** page; their code starts a sandbox with `POST /sandbox/v1/sandboxes`, runs commands (`/exec`, its output whole or as it comes), moves files in and out (`/files`), and ends it, or it ends when its time is up (5 minutes unless told otherwise, at most 24 hours).

- **What it is:** a lab machine of its own: a jailed Firecracker microVM restored from its template's snapshot, in about half a second once the template is made. Templates: `base` (Ubuntu 24.04), `python` (numpy, pandas, matplotlib and more), `node` (Node 22, TypeScript), `browser` (Chromium with Playwright for Python, 2 GB and 2 CPUs), or a custom image with packages and a build script.
- **No network unless asked:** no internet and no other sandbox. What it needs comes with its template; a custom template's packages and build script get the internet once, when it is made, through the sandboxes' filter: public websites only, never the machine's own network ([0068](docs/decisions/0068-template-builds-behind-the-filter.md)).
- **Internet by name** ([0049](docs/decisions/0049-sandbox-internet.md)): a create's `internet.allow` names the websites it may reach (`pypi.org`, `*.github.com`, or `*` for all), and `POST /sandboxes/{id}/internet` changes them while it runs. A filter on the machine answers its DNS and passes HTTPS and HTTP to those names only: no IP addresses, no other ports, nothing on the machine's own network, with limits on connections and bytes. Only machines whose owner allows it (`meshly labs internet on`) take such sandboxes; the dashboard shows which, and the names a sandbox was turned away from.
- **Fresh after a restore:** its clock, its randomness, its machine id and its hostname are set before it is handed out, so two sandboxes from one snapshot share nothing.
- **Where:** only on lab machines the platform's admin trusts (**Sandboxes > Machines**), whose lab tools are new enough. They make the templates ahead.
- **Billing:** on a community machine, 9 credits an hour per 256 MB or quarter core, whichever is more, as for apps: the `python` template (512 MB, 1 CPU) costs 36 credits an hour. Free on an organization's own servers. At zero credits, running sandboxes end at once ([0052](docs/decisions/0052-real-billing.md)).
- **Terminal** ([0053](docs/decisions/0053-sandbox-terminal.md)): the **Terminal** button on a running sandbox opens a root shell in the page, to watch what its code does or help it. `POST /sandbox/v1/sandboxes/{id}/terminals` gives code an address for one, a `wss://` WebSocket that works once, within a minute, to open itself or hand to a browser. Closing a terminal ends its shell, not the sandbox.
- **Pause and resume** ([0061](docs/decisions/0061-pause-and-resume-sandboxes.md)): `POST /sandbox/v1/sandboxes/{id}/pause` (or **Pause** on the dashboard) saves its memory and its disk on its machine and switches it off; `/resume` carries on where it was, with its programs, on the same machine. A paused sandbox costs no CPU or memory, only its saved memory as storage, and ends after 7 days. With `"on_timeout": "pause"` its time running out pauses it instead of ending it.
- **Preview links** ([0062](docs/decisions/0062-sandbox-preview-links.md)): `POST /sandbox/v1/sandboxes/{id}/previews` with `{"port": 8000}` (or the globe button on the dashboard) gives a website or app running in the sandbox a link, such as `https://8000-sbx….meshlycloud.com/`, that anyone with it can open while the sandbox runs, WebSockets too. `dev: true` for a Vite or webpack dev server. Needs `VPS_LINK_URL`.
- **API keys** ([0063](docs/decisions/0063-sandbox-api-keys.md)): keep a key once, with the websites it is for (`PUT /sandbox/v1/secrets/OPENAI_API_KEY` with `{"value": "sk-…", "hosts": ["api.openai.com"]}`, or the **Secrets** card on the dashboard), then start sandboxes with `"secrets": ["OPENAI_API_KEY"]`. The sandbox's `OPENAI_API_KEY` holds a placeholder; its machine's filter swaps in the real key on the way out, only to those websites. Code in the sandbox can use the key but never sees it. Needs `SECRETS_KEY` and machines with the internet on.
- **The internet, through the gateway** ([0064](docs/decisions/0064-sandbox-fixed-outgoing-address.md), [0081](docs/decisions/0081-sandboxes-have-the-internet-through-the-gateway.md)): a sandbox reaches every website by default (`"internet": false` for none, or a list), on ports 80 and 443, and always from its owner's gateway, wherever it runs: websites see one address (its `outgoing_address`, the same as the owner's VPSs'), never the machine's. If the gateway can't be reached the sandbox has no internet; it never goes out from its machine instead. No machine owner has to allow it (`meshly labs internet off` opts a machine out). Each person's sandboxes may carry 50 GB a day through a gateway (`OWNER_GB_DAY`). Needs a gateway with TCP 443 open; without one, sandboxes start with no internet.
- **Templates from a Dockerfile** ([0065](docs/decisions/0065-sandbox-templates-from-a-dockerfile.md)): keep a template of your own (`PUT /sandbox/v1/templates/my-app` with `{"dockerfile": "FROM python:3.12-slim\nRUN pip install fastapi==0.115.6", "files": {...}, "start": "...", "ready": "..."}`, or **Your templates** on the dashboard), then start sandboxes with `"template": "my-app"`. A machine builds each version once, in minutes, and saves it booted, with `start`'s program running; sandboxes start from it in about a second. A version that fails leaves the one before in use. The image needs bash; its `ENV` is kept, its `CMD` is not.
- **Volumes** ([0066](docs/decisions/0066-sandbox-volumes.md)): make a disk that outlives sandboxes (`POST /sandbox/v1/volumes` with `{"name": "my-project", "size_gb": 5}`, or **Volumes** on the dashboard), then start sandboxes with `"volumes": [{"name": "my-project", "path": "/data"}]`: what one writes in `/data` is there for the next. A volume is in one sandbox at a time and stays on the machine that made it, so its sandboxes run there and still start in about a second.
- **Surviving a dead machine** ([0067](docs/decisions/0067-surviving-a-dead-machine.md)): with VPS copies on, each volume is copied off its machine about once a minute, and moves to another machine as that copy left it once its own has been offline for 5 minutes. Start a sandbox with `"on_machine_loss": "restart"` and, if its machine dies, it starts again on another one with its id, links and volumes (at most 3 times); what it had in memory is lost. Its machine stops it first, so it never runs in two places.
- **From code:** `Sandboxes` in `@community-cloud/labs` (`sdk/labs-js`), or curl as the page's quick start shows.
- **From an AI agent:** `sdk/labs-js/mcp` is an MCP server with tools to start sandboxes, run commands and code, see web pages (`sandbox_screenshot` answers a picture from a browser sandbox), give them websites, move files and end them; `claude mcp add` adds it to Claude Code ([its README](sdk/labs-js/README.md#use-sandboxes-from-an-ai-agent-mcp)).
- **From Python:** `meshly` in `sdk/python`: the same client for Python, and an async one, using only the standard library (`pip install ./sdk/python`).

## Run it locally (WSL Ubuntu as root, Podman installed)

Test databases:

```bash
podman run -d --name cc-pg -p 127.0.0.1:5433:5432 -e POSTGRES_USER=cc -e POSTGRES_PASSWORD=cc docker.io/library/postgres:16-alpine
podman run -d --name cc-vm -p 127.0.0.1:8428:8428 docker.io/victoriametrics/victoria-metrics:v1.106.1 -retentionPeriod=30d
podman run -d --name cc-vl -p 127.0.0.1:9428:9428 docker.io/victoriametrics/victoria-logs:v1.53.0 -retentionPeriod=7d
podman run -d --name cc-reg -p 127.0.0.1:5000:5000 -e REGISTRY_HTTP_RELATIVEURLS=true -e REGISTRY_STORAGE_DELETE_ENABLED=true docker.io/library/registry:3.1.1
```

The local stack (Piko, and the control plane on :9080 with an empty database: the first account to sign up becomes the admin). Machines join as real ones do: promise one in the dashboard (Provide → Add a machine → A Linux server), then start a local agent with the key from its join command:

```bash
bash scripts/dev-up.sh                         # then open http://localhost:9080
bash scripts/dev-up.sh agent lab-1 KEY         # optionally: CPU (millicores) and memory (MB) after the key
bash scripts/dev-up.sh down                    # stop; `reset` also deletes the data
```

Tests (`go test ./...`) use the same Postgres, VictoriaMetrics and VictoriaLogs, and skip those tests when they are not running. The dashboard: `cd web && npm install && npm run build` (or `npm run dev` against a running control plane).

Before any npm command in `web/`, run the worm guard: `bash scripts/ci-guard.sh` (in WSL or Linux: it needs a real `python3`, and refuses to run without one). This repository was hit twice by a worm that hid code in `.vscode/`, npm scripts and build configs ([incident](docs/incidents/2026-10-21-repository-malware.md)); the guard fails on those signs, and on lock-file packages from outside the npm registry or with new install scripts.

CI (`.github/workflows/ci.yml`) runs on pull requests and on pushes to `main`, `staging` and `production` ([0050](docs/decisions/0050-staging-and-production-branches.md)): the worm guard, `gofmt`, `go vet`, `go test -race` with Postgres, VictoriaMetrics and VictoriaLogs, and builds of the control plane, the gateway and the admin CLI. The agent, the dashboard and the SDK have their own CI in their repositories.

## Deploy

The live platform's services, update steps and recovery are in [`docs/operations.md`](docs/operations.md).

- `scripts/package-provider.sh SERVER_URL TUNNEL_URL` builds `dist/Meshly.zip` (the Windows app and the agent for WSL), `dist/download/meshly-desktop-macos` (the Mac app), the agent for each CPU (`dist/download/agent-linux-amd64`, and `agent-linux-arm64` for a Mac's VM), the lab tools for each CPU (Firecracker, the lab kernel and the guest agent: `dist/download/labs-linux-amd64.tar.gz`, also inside Meshly.zip, and `labs-linux-arm64.tar.gz`, which a Mac's VM downloads at setup; each only when `LABS_KERNEL` or `LABS_KERNEL_ARM64` names that CPU's lab kernel, which CI builds: see [operations](docs/operations.md#update-the-control-plane-and-downloads)), and the meshly CLI for each system, still under its old file names `dist/download/ccloud-*` until the live server's deploy script takes the new ones ([operations](docs/operations.md#renaming-the-clis-files)); copy them to the control plane's `-download-dir`. The control plane hands each CLI file out as `meshly-…` and as `ccloud-…`.
- The control plane reads `DATABASE_URL`, `VM_URL`, `VL_URL` (VictoriaLogs; without it, only each copy's latest lines are kept), `PIKO_SECRET`, `PIKO_ADMIN`, `PUBLIC_URL`, `DASHBOARD_URL` (where people open the dashboard when it is served from another host, such as Vercel; links in emails, invites and sign-in callbacks use it; default `PUBLIC_URL`, which machines and commands keep; when it is another host, pages opened at `PUBLIC_URL` redirect to it), `TUNNEL_URL`, `APP_URL`, `ADMIN_TOKEN`, `SECRETS_KEY` (`openssl rand -base64 32`; keep it: without it, stored secrets cannot be opened) `REGISTRY_URL` (the image registry on 127.0.0.1) and `REGISTRY_HOST` (its public name, e.g. `registry.meshlycloud.com`; without both, no builds from source) from its environment.
- The control plane stops gracefully on SIGTERM (systemd stopping or restarting it) or Ctrl-C: it stops taking connections, answers held agent syncs at once, lets each background loop finish its round, and gives requests in flight up to `-drain` (default 10 s) to finish. A second signal stops it at once. Keep systemd's `TimeoutStopSec` above `-drain`.
- Custom domains are off unless `DOMAINS_TARGET` (`-domains-target`) is set: the name people point their domain's CNAME at, such as `custom.meshlycloud.com`. `DOMAINS_HTTPS` (`-domains-https`, e.g. `:443`) is the control plane's own listener that serves verified names, each with its own Let's Encrypt certificate, and passes their requests to Piko's proxy at `PIKO_PROXY` (`-piko-proxy`, e.g. `http://127.0.0.1:8000`, required with it). `DOMAINS_HTTP` (`-domains-http`, e.g. `:80`) answers Let's Encrypt's HTTP-01 challenges and redirects everything else to HTTPS. `ACME_DIRECTORY` (`-acme-directory`) picks the certificate authority: Let's Encrypt by default, its staging server (`https://acme-staging-v02.api.letsencrypt.org/directory`) for trials. `ACME_EMAIL` (`-acme-email`) is an optional contact for the account, and `DOMAINS_RESOLVER` (`-domains-resolver`, `host:port`) the DNS server the checks ask instead of the system's. Certificates are kept in the database, encrypted with `SECRETS_KEY` when there is one.
- nginx terminates TLS: the dashboard/API, Piko's upstream port for tunnels (WebSocket, 1 h timeout), and `*.apps` to Piko's proxy port. `/egress/` needs `proxy_buffering off`, `proxy_request_buffering off`, a long `proxy_read_timeout` (answers stream) and `client_max_body_size 32m`. The registry's own name sends `/v2/` to the control plane with `client_max_body_size 0` and both bufferings off (layers are large and stream).

## How the owner of a shared laptop is protected

1. **CPU:** shared containers get the lowest CPU weight (`--cpu-shares 2`).
2. **Memory, slow path:** the agent reports only what is free beyond a reserve (512 MB or 10% of RAM); the scheduler uses the smaller of that and the owner's offer.
3. **Memory, fast path:** below the reserve, the owner guard evicts the newest shared copy at once; it moves elsewhere.
4. **Last resort:** `--oom-score-adj 1000`, so the kernel kills shared containers first.
5. **Hard caps:** every container has CPU, memory and PID limits; the offer itself is capped at what the machine has.

## Sharing a Windows laptop (Meshly.exe)

- **The first run opens on Sign up, and the person chooses what to share before anything installs** ([decision 0059](docs/decisions/0059-choose-what-to-share-and-see-setup-steps.md)). **Share this laptop** offers three presets worked out from what the agent's Linux may share (**Light**, **Balanced**, the default, and **More**), each with as many cores as GB since apps use ¼ core with every ¼ GB, and **Custom**, with what stays free for the owner and what it can earn. A choice too small for most apps, or with cores and memory out of step, says so. The same tiles are in **What you share**, which the **Change** button opens while sharing. The same holds on a Mac.
- The agent runs inside WSL (Ubuntu). **Share this laptop** runs `agent/install-agent.sh` from the folder next to Meshly.exe with the choice (`CPU`, `MEM`). It installs Podman and the agent, and joins with a one-time key for the signed-in person; then the app gives the choice to the running agent, which keeps it. **Start sharing** runs the `start-agent.sh` next to Meshly.exe when it is there, and the installed one otherwise, with this Meshly's server addresses.
- **Setting up and starting show their steps as they go**, not a spinner: a checklist with an overall bar, seconds per step, roughly how long is left, the failed step in plain words with **Try again**, and the log under **Details**. The last two steps are checked, not run: the agent reached Meshly's server, and the server lists this laptop as usable. While sharing, the card says how much and **Waiting for the first app** until one comes. What runs on the laptop is in its own tab, **Running here** (sizes and usage only), linked from the card's **Apps here** count. Opening a newer Meshly updates the agent in Ubuntu at its next start (**Update the agent**), keeping the laptop's identity and the owner's share.
- **Meshly starts sharing again by itself** when the agent has stopped on a computer that shares (Windows stopped Ubuntu, the laptop restarted, a Mac's VM stopped): it looks every 20 seconds while someone is signed in, and waits 1, 2, 5, then 15 minutes after a failed start. The window shows that start's steps. A computer whose owner paused sharing starts paused, until they resume it ([0076](docs/decisions/0076-a-pause-outlives-a-restart.md)).
- **Meshly keeps itself current** ([decision 0060](docs/decisions/0060-the-desktop-app-keeps-itself-current.md)). A minute after it opens and every 6 hours it asks the server (`GET /api/v1/desktop/latest`) for the latest release, which `Meshly/VERSION` inside Meshly.zip names (such as `v0.2.0`). A newer release is downloaded in the background and checked against the SHA-256 the server gives; the top bar and **Settings > Updates** then offer **Restart to update**, or it is put in place the next time Meshly opens. Sharing keeps running while it restarts, and the agent it brings is installed the next time sharing starts, or at once while the agent runs nothing. A development build (no release stamped) never updates itself. Meshly v0.1.1 and older have no updater: their owners download v0.2.0 once.
- **Meshly keeps Ubuntu running while the agent runs.** Windows stops a distro a few seconds after the last `wsl.exe` command ends, even with programs running in it when systemd is on. While the agent answers on `127.0.0.1:7070`, Meshly.exe holds one hidden `wsl.exe` that only sleeps, under `flock` on `/run/meshly-awake.lock`, so there's one per distro however often Meshly is opened. It isn't tied to the window: closing Meshly doesn't stop sharing (**Pause sharing** does). It ends when Ubuntu stops. After Windows restarts, opening Meshly starts sharing again (above). See [decision 0027](docs/decisions/0027-keep-wsl-awake.md).
- `start-agent.sh` counts only a process running `/opt/meshly/agent` as running, since a PID file can outlive Ubuntu. It refuses to start while another program holds `127.0.0.1:7070`, and names it. For an older `meshly-agent` service, it prints the command that turns it off. `stop-agent.sh` waits until the agent has finished leaving, up to a minute, before the installer or a change of addresses starts it again. See [the incident](docs/incidents/2026-11-18-laptop-could-not-share.md).

## Sharing a Mac

On a Mac with an Apple chip, `curl -fsSL https://meshlycloud.com/install.sh | sh` (no sudo) installs the Meshly app, which shows itself as a tab in the browser; the download page, `/download`, gives the same command. On a first run (no setup log, no VM) the app gets Lima and creates the VM while the person signs up (`prepareAhead` in `setup_darwin.go`): Lima's `create` downloads Ubuntu and makes the VM's disk but starts nothing, so no VM runs before there is an account. The sign-in screen shows how that goes. Once the person is signed in, only the agent's install is left, and it starts by itself. The app runs the agent in a Linux VM that it makes with Lima. A Mac with no Lima, or one older than 1.0, needs nothing more: at **Share this laptop** the app downloads Lima 2.3.1 itself (50 MB from Lima's GitHub releases, checked against its pinned SHA-256, `cmd/meshly-desktop/lima.go`) and keeps only `limactl`, `share/lima` and the license, in `~/Library/Application Support/Meshly/lima/2.3.1`. A Lima from Homebrew still works. The VM is named `meshly` (Ubuntu 26.04 for ARM, `vmType: vz`). Macs with an M1 or later and macOS 13 or later share apps. The VM is ARM (`linux/arm64`), so it gets only apps whose image also has an ARM build.

Edorax's labs run as Firecracker microVMs inside that VM, so they need `/dev/kvm` in it, which nested virtualization gives: an Apple M3 chip or later, macOS 15 or later and Lima 1.0 or later. On such a Mac the app makes the VM with nested virtualization. A VM made by an older Meshly app gets it when it next starts from stopped. While it runs, the app's Edorax labs card shows **Set up this Mac again**: that restarts the VM with nested virtualization, installs the lab tools (the VM's `install-agent.sh` downloads `labs-linux-arm64.tar.gz` from the server) and joins the Mac again. Apps running there move to other machines.

Labs on a Mac run two levels deep (a microVM in the VM), so they are slower. On an M5, one `docker run` inside a lab machine took about 8.5 s, a Docker lab's first template took more than 15 minutes to make, and k3s never became ready. So when several machines fit a lab session, the organization's servers go first, then machines that are not Macs, then the one with the most free memory. A Mac gets a session only when every image the session uses has an ARM build; an image whose builds can't be read may go to either, and the lab machine checks it before it makes the lab. The app reports the Mac's free disk to the agent. With less than 10 GB free, the agent removes idle lab templates, makes no new one, and takes no new lab session; sessions already running go on and can still fill the disk.

## On purpose, for now

- Which cloud a request sees is one helper (`scopeOf` in `orgs.go`): the platform admin picks with `?org=`, everyone else is pinned to their own. The final split into two projects changes that one place.
- Server keys and invite codes are kept in plain text, so their owner can see them again; replacing one is a click.
- Podman runs as root (the first laptops' WSL had no systemd, which rootless Podman leans on); rootless Podman and microVMs (Kata) are later.
- Plain variables, and a community app's secrets that it uses itself, are visible to the machine's owner (root on their machine). Database logins through a proxy (Postgres first) and a signing service are designed, not built.
- While an app runs on someone's laptop, its owner can use the app's stand-in key through `/egress` (never see the real key); the per-copy rate limit bounds it, and the key dies when the copy stops or moves.
- Redeploy needs a registry the control plane can ask: public images on public addresses (`-private-registries` lets a local registry in for development). Private registries, a deploy hook and automatic updates are later.
- ARM machines (`linux/arm64`: ARM Linux servers and a Mac's VM) get only apps whose image also has an ARM build. The builder and VPSs stay x86 (`linux/amd64`), and an image built only for ARM is refused rather than run on ARM machines alone ([roadmap](docs/roadmap.md)).
- An image app's port can't be changed once it is deployed: a wrong one means deploying it again.
