# Operations

How the live platform is put together, and how to update and recover it. Secret values and the main server's public IP are deliberately not here: get the IP from the AWS console (the instance named `multivendor`).

Only Taimoor deploys to the live server.

## What runs where

| Machine | What | Notes |
|---|---|---|
| Main server (`multivendor`) | Everything below | AWS, Sydney (`ap-southeast-2`), t3.small, 30 GB, Amazon Linux 2023. SSH as `ec2-user` with `multivendor-key.pem` |
| `meshly-builder` | Builds apps from source | AWS, same zone, Docker + Railpack + BuildKit. **t3.micro (2 vCPU, 1 GB) and stopped since 2026-11-29**, after 22 idle days running as a c7i-flex.large (~$0.11 an hour). Builds wait in the queue while it is stopped, and big apps (Next.js, Rails) may run out of memory at this size: change the type back for those. Its public IP changes on every start |
| `meshly-amd-1`, `meshly-amd-2` | Community capacity | Oracle Cloud Always Free, 1 GB, Oracle Linux 9, Mumbai. SSH as `opc` with `meshly-oci` |

The main server's security group decides who can reach SSH. If SSH times out, check that your current IP is allowed; home ISPs change it.

Services on the main server:

| Service | Listens on | Data and config |
|---|---|---|
| `meshly-cp` (control plane) | 127.0.0.1:8080 | Binary in `/opt/meshly/bin`, downloads in `/opt/meshly/download` |
| `meshly-piko` | proxy 127.0.0.1:8100, upstream 127.0.0.1:8001, admin 127.0.0.1:8002, gossip 127.0.0.1:8003 | Timeouts in `/etc/systemd/system/meshly-piko.service.d/timeouts.conf` |
| `postgresql` | 127.0.0.1:5432 | Database and role `cc` |
| `meshly-vm` (VictoriaMetrics) | 127.0.0.1:8428 | `/var/lib/meshly-vm` |
| `meshly-vl` (VictoriaLogs) | 127.0.0.1:9428 | `/var/lib/meshly-vl`, 7 days, 2 GiB at most |
| `meshly-registry` | 127.0.0.1:5000 | `/var/lib/meshly-registry`, config `/opt/meshly/registry.yml` |
| `nginx` | 80, 443 | `conf.d/meshlycloud.conf`, `conf.d/meshlycloud-registry.conf`, `conf.d/meshly.conf` (the old vendorzone names) |

**Secrets, never to be printed or committed:** `/etc/meshly/meshly.env` (database URL, Piko secret, admin token, `SECRETS_KEY`) and `/etc/meshly/registry.env`.

**Keep a copy of `SECRETS_KEY` off the server.** Without it, stored secrets can't be opened, and neither can VPS copies: a VPS that must be made again from its copies (after a move, or on a new machine) then fails with "its copies are sealed with a key the platform can't open now", rather than start blank ([0069](decisions/0069-vps-fixes-after-move-test-round-2.md)). VPSs on their own disks run on. At start the control plane logs `VPS copies: N of the M VPSs with copies can't be made again from them` when its key doesn't open them: check for that line after changing `meshly.env`.

## GitHub token

Without a token, the control plane has 60 GitHub API requests an hour, shared by every deploy and import. The control plane logs this when it starts, and stops imports while keeping the last 20 for deploys.

Create a fine-grained personal access token on GitHub with **public repositories, read-only** and no other permissions. Don't give it access to private repositories. Then, on the main server:

```bash
sudo bash -c 'read -rsp "GitHub token: " t; echo; echo "GITHUB_TOKEN=$t" >> /etc/meshly/meshly.env'
```

```bash
sudo systemctl restart meshly-cp
```

## GitHub App

This lets people connect GitHub and deploy private repositories. Without it, public repositories work as before. It takes four values from the App's settings on GitHub: the client ID, a client secret, the private key (`.pem`) and the webhook secret. The webhook secret must be the one saved there.

On the main server, this asks for each one without showing it:

```bash
sudo bash -c 'read -rp "Client ID: " id; read -rsp "Client secret: " sec; echo; read -rsp "Webhook secret: " hook; echo; echo "Paste the whole private key, then press Enter and Ctrl-D:"; stty -echo; key=$(base64 -w0); stty echo; { echo "GITHUB_CLIENT_ID=$id"; echo "GITHUB_CLIENT_SECRET=$sec"; echo "GITHUB_WEBHOOK_SECRET=$hook"; echo "GITHUB_APP_KEY=$key"; } >> /etc/meshly/meshly.env'
```

```bash
sudo systemctl restart meshly-cp
```

If a value is wrong the rest of the platform still runs, and the log says why connecting GitHub is off:

```bash
sudo journalctl -u meshly-cp -n 50 --no-pager | grep -i "github"
```

The private key can make tokens for every installation, so it needs the same care as `SECRETS_KEY`. The App was made public on 2026-11-21, so anyone can connect, before the [Phase 0](roadmap.md#phase-0-safe-for-strangers) fixes are done.

The same App signs people in with GitHub ([0028](decisions/0028-sign-in-with-google-and-github.md)), through the same callback. For that it needs one more permission: in the App's settings, **Permissions & events > Account permissions > Email addresses: Read-only**, then **Save**. GitHub asks each person to accept it the next time they authorize. Without it, only people with a public email on their GitHub profile can sign in with GitHub; the rest see "We did not get a verified email address".

nginx allows request bodies of 2 MB on the dashboard's address, and the control plane reads webhooks up to that size. Deploy on push will need more for very large pushes.

## Sign in with Google

This adds "Continue with Google" to the log-in and sign-up pages ([0028](decisions/0028-sign-in-with-google-and-github.md)). Without it the button is hidden and nothing else changes. It takes two values from an OAuth client in Google Cloud.

1. In the [Google Cloud console](https://console.cloud.google.com/), pick or create a project for Meshly.
2. Open **Google Auth Platform**. Under **Branding**, set the app name (Meshly), a support email and a developer contact email. Under **Audience**, choose **External**.
3. Under **Clients**, click **Create client**:
   - Application type: **Web application**.
   - **Authorized redirect URIs:** `https://meshlycloud.com/api/v1/auth/google/callback`. This must match `PUBLIC_URL` plus that path exactly, or `DASHBOARD_URL` plus it when that is set ([below](#a-dashboard-served-from-vercel)).
   - **Authorized JavaScript origins:** none needed.
4. Copy the **client ID** and **client secret**. Google may show the secret only once.
5. Under **Audience**, click **Publish app**. While it is in **Testing**, only the test users listed there can sign in. We ask only for `openid`, `email` and `profile`, so Google needs no review. Uploading a logo starts a brand check, so leave it out unless you want that.
6. **Show "Meshly" on Google's screen.** Until Google verifies the branding, its sign-in screen names the domain ("Sign in to meshlycloud.com") instead of the app. Under **Branding**, set the app home page `https://meshlycloud.com`, the privacy policy `https://meshlycloud.com/privacy`, the terms `https://meshlycloud.com/terms` and the authorized domain `meshlycloud.com`. Prove the domain is ours in Google Search Console, with the same Google account: it gives a TXT record for Cloudflare's DNS. Then submit it in **Verification Center**. `support@meshlycloud.com`, the contact on both pages, must receive mail first ([0029](decisions/0029-privacy-policy-and-terms.md)).

On the main server, this asks for both without showing the secret:

```bash
sudo bash -c 'read -rp "Google client ID: " id; read -rsp "Google client secret: " sec; echo; { echo "GOOGLE_CLIENT_ID=$id"; echo "GOOGLE_CLIENT_SECRET=$sec"; } >> /etc/meshly/meshly.env'
```

```bash
sudo systemctl restart meshly-cp
```

If only one of the two is set, the rest of the platform still runs and the log says why Google is off:

```bash
sudo journalctl -u meshly-cp -n 50 --no-pager | grep -i "google"
```

Sign-ins under way use a key made from `PIKO_SECRET`. Changing that secret only makes people who are halfway through a sign-in start again.

## Email and password resets

The control plane emails people who forgot their password or must confirm an address, through Resend ([0043](decisions/0043-reset-a-forgotten-password.md), [0078](decisions/0078-confirm-an-email-before-the-welcome-credits.md)). Without a key, **Forgot password?** is hidden, new accounts get their welcome credits without confirming, and nobody can change their email.

1. **Verify the domain in Resend.** Under **Domains**, add `meshlycloud.com`. Resend lists the DNS records it needs: SPF (TXT and MX on a `send` name) and DKIM (TXT `resend._domainkey`). The Cloudflare admin adds them exactly as listed; TXT and MX records are never proxied. Also add DMARC, which Gmail and Yahoo expect: TXT `_dmarc` = `v=DMARC1; p=none;`, tightened to `p=quarantine` once mail flows well. Then press **Verify** in Resend. Until it says Verified, Resend refuses to send from the domain, and the log says so.
2. **Make a key that can only send.** Under **API Keys**, create one with **Sending access**, limited to `meshlycloud.com`. Revoke any key that was ever pasted into a chat, a ticket or a file.
3. **Put it on the main server** without showing it:

   ```bash
   sudo bash -c 'read -rsp "Resend API key: " k; echo; { echo "RESEND_API_KEY=$k"; echo "MAIL_FROM=Meshly <no-reply@meshlycloud.com>"; } >> /etc/meshly/meshly.env'
   ```

   ```bash
   sudo systemctl restart meshly-cp
   ```

   `MAIL_REPLY_TO=support@meshlycloud.com` sends replies there once that mailbox exists.
4. **Give the control plane visitors' real addresses** ([below](#visitors-addresses-and-the-security-log)), or the limits per address are off and only the limits per email count.
5. **Check it.** The log says how email is sent, and each email's kind and masked address:

   ```bash
   sudo journalctl -u meshly-cp -n 200 --no-pager | grep -i "email"
   ```

   Then use **Forgot password?** with your own address. If a reset never arrives, the log has Resend's reason, for example a domain that isn't verified.

Resend's free plan sends 100 emails a day and 3,000 a month, and every password sign-up sends one; past that the emails fail until the plan is upgraded. The server's own limits are in the decision. Reset codes and the email keys of the limits use a key made from `PIKO_SECRET`: changing it only voids resets under way. **Never set `MAIL_LOG` in production**: it writes reset links to the log, and whoever reads them can take the accounts.

## Analytics and the bot check

The web app can report visits to Google Analytics and PostHog, record sessions in PostHog, and check for bots with Cloudflare Turnstile on sign-up, password resets and the front page's use case form. **All of it is off until the values below are set**, so a self-hosted control plane sends nothing to Google, PostHog or Cloudflare. The web app asks `GET /api/v1/site` what is on, so the same build serves every server. The code is `internal/cp/site.go` and, in the web app, `src/lib/analytics.ts` and `src/components/bot-check.tsx`.

What the web app sends:
- **Page addresses without their hash or query**, except `utm_` tags. Device codes, sign-in state and reset tokens ride in queries and hashes.
- **Session recordings with every input masked.** While someone is signed in, and on every page but `/`, `/login`, `/signup`, `/forgot`, `/privacy`, `/terms` and `/download`, all text is masked too. A recording of the dashboard shows the layout and the clicks, not apps, variables, keys or commands.

The privacy page (`src/pages/legal.tsx` in the web app) names all three services. Change it if you turn any of them off for good.

**Google Analytics**
1. Make a GA4 property and a **web** data stream for `meshlycloud.com`. Its measurement ID starts with `G-`.
2. In the stream, open **Enhanced measurement**, then **Page views**, **Show advanced settings**, and turn off **Page changes based on browser history events**. The web app sends each page view itself, with the cleaned address. Left on, Google counts every page twice, the second time with its query.
3. Under **Admin > Data collection and modification**, set **Data retention** to 14 months, as the privacy page says. Leave **Google signals** off, and don't link the property to Google Ads.

**PostHog**
1. Make a project in the US or EU cloud. Its **project API key** starts with `phc_`. It is public: browsers send it with every event.
2. In the project's settings: turn **Session replay** on, list `meshlycloud.com` under **Authorized domains** (and any other name the dashboard is served from), and consider **Discard client IP data**. The privacy page says recordings are kept 30 days at most. Check the plan's retention matches (UNVERIFIED as of 2027-01-01: PostHog's free plan keeps recordings 30 days).

**Cloudflare Turnstile**
1. In the Cloudflare dashboard, **Turnstile > Add widget**: hostnames `meshlycloud.com` and any other name the dashboard is served from, mode **Managed**. It gives a site key, which is public, and a secret key.
2. The widget is invisible unless Cloudflare wants a click. A token works once, for 5 minutes, and the control plane redeems it with Cloudflare before it makes the account, sends the reset or stores the request.

**Put them on the main server.** The IDs and the site key aren't secret; the Turnstile secret is, so type it without showing it:

```bash
sudo bash -c 'read -rp "GA measurement ID (G-..., empty = none): " ga; read -rp "PostHog project key (phc_..., empty = none): " ph; read -rp "PostHog host (empty = https://us.i.posthog.com): " phh; read -rp "Turnstile site key (empty = none): " tk; read -rsp "Turnstile secret key: " ts; echo; { [ -n "$ga" ] && echo "GOOGLE_ANALYTICS=$ga"; [ -n "$ph" ] && echo "POSTHOG_KEY=$ph"; [ -n "$phh" ] && echo "POSTHOG_HOST=$phh"; [ -n "$tk" ] && echo "TURNSTILE_SITE_KEY=$tk"; [ -n "$ts" ] && echo "TURNSTILE_SECRET=$ts"; } >> /etc/meshly/meshly.env'
```

```bash
sudo systemctl restart meshly-cp
```

**Check it.**
- `curl -s https://meshlycloud.com/api/v1/site` lists what is on. It never holds the secret. Browsers keep the answer 5 minutes.
- The log names any value it left out because it looked wrong, and every refused form, never the secret or the token:

  ```bash
  sudo journalctl -u meshly-cp -n 500 --no-pager | grep "site:"
  ```

- Sign up with a new address in a private window. The account appears in **Admin > People**, the visit in GA's **Realtime** report and in PostHog's **Activity**.

**When it goes wrong.**
- A token Cloudflare refuses: the form says to reload the page and try again (400). A request with no token at all, from a script, a page opened before the check was on, or the desktop app's own sign-up form, is told to reload or use the website's page (400). The desktop app's **Forgot password** already opens the website.
- Cloudflare unreachable, or a wrong secret: forms answer 503 and nobody can sign up, because a check that lets everything through when it fails protects nothing. The log says `couldn't check for a bot`. To turn the check off, remove `TURNSTILE_SECRET` and `TURNSTILE_SITE_KEY` from the env file and restart.
- Sign-in asks for no token. It keeps its own limits on guessing ([0043](decisions/0043-reset-a-forgotten-password.md)).
- **Don't turn on Cloudflare's Bot Fight Mode** for the zone. It challenges every client that isn't a browser, which includes agents, the CLI, the desktop app and API callers. Turnstile is aimed at the forms only.
- The site sends no Content-Security-Policy today. If one is added, it must allow `www.googletagmanager.com`, `*.google-analytics.com`, the PostHog host and its `-assets` host, and `challenges.cloudflare.com` (scripts and frames).

## Visitors' addresses and the security log

The control plane believes a visitor's address only from a header nginx writes ([0055](decisions/0055-security-log.md)). Without it:
- the limits on guessing passwords count per email only, never per address ([0043](decisions/0043-reset-a-forgotten-password.md));
- nothing limits how many accounts one network makes (`SIGNUPS_PER_HOUR`, default 5; raise it for a day when a class or an office signs up together);
- the security log keeps rows with no address;
- VPS links can't be limited to some addresses ([0042](decisions/0042-vps-link-allow-lists.md)).

`X-Forwarded-For` won't do, because its first entry is whatever the visitor sent.

**Set it up:**

1. **nginx resolves Cloudflare's address.** `/etc/nginx/meshlycloud-realip.conf` lists Cloudflare's ranges (`set_real_ip_from`, from https://www.cloudflare.com/ips) and `real_ip_header CF-Connecting-IP;`. Every `meshlycloud.com` server block includes it, so `$remote_addr` is the visitor. Keep the ranges current: a range missing from the list makes those visitors show up as Cloudflare.
2. **Pass it on in every `location` that goes to the control plane** (`proxy_pass http://127.0.0.1:8080`) in `meshlycloud.conf`, `meshlycloud-links.conf`, `meshlycloud-registry.conf` and the old `meshly.conf`:

   ```nginx
   proxy_set_header X-Real-IP $remote_addr;
   ```

   It replaces any `X-Real-IP` the visitor sent. A location without it lets a visitor write their own, so check them all:

   ```bash
   sudo grep -c "127.0.0.1:8080" /etc/nginx/conf.d/*.conf; sudo grep -c "X-Real-IP" /etc/nginx/conf.d/*.conf
   ```

   Then `sudo nginx -t && sudo systemctl reload nginx`.
3. **Tell the control plane:** `CLIENT_IP_HEADER=X-Real-IP` in `/etc/meshly/meshly.env`, then `sudo systemctl restart meshly-cp`.
4. **Check it:** sign in, then open **Admin > People**. Your row's **Last sign-in** shows your own public address, not `127.0.0.1` and not a Cloudflare one.

**Look someone up.**
- In the dashboard: **Admin > People** shows where each person signed up from and their last sign-in. **Security log** opens their sign-ins, failed sign-ins and account changes. Clicking an address shows everything from it, which reveals several accounts made from one place.
- On the server:

  ```bash
  sudo -u postgres psql -d cc -c "SELECT to_timestamp(e.at/1000) AS at, e.kind, e.method, e.ip, e.detail FROM security_events e JOIN users u ON u.id = e.user_id WHERE u.email = 'someone@example.com' ORDER BY e.at"
  ```

**Stop someone.** **Admin > People**, open the person, **Suspend** ([0079](decisions/0079-suspend-an-account.md)). It stops all they run and deletes nothing; **Restore** starts it again. Their machines stay in the pool: remove those on **Machines**.

**How long things are kept:**
- The security log keeps a year.
- nginx's own access log keeps `rotate` days (`/etc/logrotate.d/nginx`; 10 on the live server as of 2026-12-27). It has every request with its address and time, but not which account made it.

## The labs alert

When learners' labs can't start, the control plane posts in the team's Slack channel for Meshly issues ([0058](decisions/0058-labs-alert.md)). **It is off on meshlycloud.com since 2026-12-28:** it sends no email any more, and nothing at all until `LABS_ALERT_SLACK_WEBHOOK` is set. Emailing every admin, with a 5-minute wait and a "back" message, made 7 emails in 3 hours while lab laptops came and went.

- **Down:** no community lab machine (labs on, online, in no organization) for 30 minutes in a row.
- **Low on room:** lab machines are online, but none has 1.5 GB free, which the larger labs need, for 30 minutes.
- It reminds every hour while the problem lasts. Labs coming back are not posted: the reminders stop, and the next problem is posted afresh. It stays quiet on a server with no lab service key.

To turn it on, make an incoming webhook for the channel (Slack > Apps > Incoming Webhooks, or a Slack app with incoming webhooks on). The webhook's address is a secret, so type it in on the main server rather than pasting it into a chat or a file:

```bash
sudo bash -c 'read -rsp "Slack webhook: " h; echo; echo "LABS_ALERT_SLACK_WEBHOOK=$h" >> /etc/meshly/meshly.env' && sudo systemctl restart meshly-cp
```

The control plane logs `labs alert: …` with each message's subject, and `labs alert: Slack: …` when Slack refuses one, never the webhook's address.

## Addresses

| Name | What |
|---|---|
| `meshlycloud.com` | Dashboard and API |
| `tunnel.meshlycloud.com` | Piko upstream, for agents |
| `registry.meshlycloud.com` | Image registry |
| `{name}.meshlycloud.com` | Apps |
| `{port}-{name}.meshlycloud.com` | VPS links, once turned on ([0036](decisions/0036-vps-links-and-domains.md)) |

### A dashboard served from Vercel

The dashboard can also be served from Vercel (the `meshly-frontend` repository and its `vercel.json`). Vercel passes `/api/` on to the control plane and redirects downloads and install scripts to it. WebSockets can't go through Vercel, so the terminal asks the API for a single-use pass first and connects to the control plane's own address. To switch:

1. Keep `PUBLIC_URL` on the control plane's host. Agents, the CLI, the desktop app, install scripts and Edorax's Labs API all use it, and they need WebSockets.
2. Import `meshly-frontend` in Vercel and add the dashboard's name to the project, such as `app.meshlycloud.com` (`app` is a reserved app name, so no app can take it). In Cloudflare, add a CNAME for that name to the target Vercel shows (`cname.vercel-dns.com`, or a value of the project's own). It points at Vercel, which has its own certificate, so DNS only works; the rule below about proxied records is for records that point at this server. Wait until Vercel shows the domain as valid, then check that signing in with a password works there.
3. Set `DASHBOARD_URL` to that address and restart. Sign-in callbacks, password reset and invite links, and the device page then point there, and the terminal accepts its Origin. Pages opened at `PUBLIC_URL` redirect there (307, keeping the path and query). The dashboard's files, the API, downloads and install scripts stay at `PUBLIC_URL`. People sign in once more, as their session cookie belongs to the old host.
4. At the same time, add `DASHBOARD_URL` plus `/api/v1/auth/google/callback` to the Google client's redirect URIs, and change the GitHub App's callback URL to `DASHBOARD_URL` plus `/api/v1/github/callback`.
5. To go back, unset `DASHBOARD_URL` and restart: the control plane serves its own copy of the dashboard again. Keep that copy (`internal/cp/ui`) until the move has settled.

DNS is at Cloudflare, proxied, and a domain admin controls it. The origin certificate (`/etc/nginx/meshlycloud/origin.pem`) is self-signed for Cloudflare, so the records must stay proxied ([incident](incidents/2026-11-06-cloudflare-dns-only-broke-https.md)). Cloudflare Free caps request bodies at 100 MB and proxied requests at 100 s.

## Automatic deploys

**On since 2027-01-01.** Every push to `main` that passes CI goes live within a few minutes, and nobody builds or uploads anything. `dev` is the staging branch: a staging server, once there is one, is set up the same way with `sudo bash cd-setup.sh dev`.

How it works:

1. CI ([`ci.yml`](../.github/workflows/ci.yml)) runs on the push. When every job passes, its `release` job runs [`release-bundle.sh`](../scripts/ops/release-bundle.sh): the control plane from this commit, and the downloads from the meshly-agent release named in [`agent-release`](../scripts/ops/agent-release), with `VERSION`, their checksums and the commit. It keeps them for 7 days as the artifact `meshly-release`.
2. On the main server, a timer runs [`meshly-deploy`](../scripts/ops/meshly-deploy.sh) every minute. It asks GitHub for the tip of `main` and CI's newest run on it, and deploys only when that run passed, is for the tip, and the tip isn't live yet.
3. It checks the download against GitHub's digest and the files against their checksums. It dumps the database to `/var/backups/meshly` (the last 5 are kept), keeps the live control plane and downloads as `controlplane.prev` and `download.prev`, installs the new control plane and restarts `meshly-cp`.
4. If the new control plane doesn't answer `/login` within 30 seconds, or systemd has to restart it in the 5 seconds after, the old one goes back and that commit is never deployed by itself again. Otherwise the new downloads go in too.

GitHub holds nothing that reaches the server: the server fetches, with a read-only token. So the security group needs no change, and nobody with write access to the repository can take the server through a workflow. Whoever can push to `main` decides what goes live, so protect it (a pull request, a review and CI) before turning deploys on.

### The dashboard and the agent

Both reach the live site through a commit on `main` here, made by the workflow [`follow.yml`](../.github/workflows/follow.yml) ([0074](decisions/0074-the-dashboard-and-the-agent-go-live-by-themselves.md)). It looks every few minutes; GitHub may start it some minutes late. Then CI runs here and the server deploys as above, so allow about half an hour. To look at once: Actions > Follow meshly-frontend and meshly-agent > Run workflow.

| Repository | What goes live |
|---|---|
| meshly-frontend | Every commit on `main`, once its CI passed. Don't commit a build to `internal/cp/ui` by hand any more: the next one replaces it |
| meshly-agent | A published release: tag `main` there with `vX.Y.Z` and CI builds and publishes it. A merge alone reaches nobody, because laptops install a new release by themselves |

**To undo a dashboard change,** revert it in meshly-frontend. **To undo an agent release,** publish a newer one with the fix. To hand out the older one meanwhile, first mark the bad release as a pre-release on GitHub, or the workflow brings it back; then put the older name and the output of `curl -fsSL https://github.com/devweekends/meshly-agent/releases/download/vX.Y.Z/SHA256SUMS.txt | sha256sum` in `scripts/ops/agent-release` by pull request. Machines that already updated stay on the newer one.

**To stop it,** disable the workflow on its page under Actions.

### Set it up

**In one command,** from your own computer, by anyone who can SSH in and use `sudo` there (add `-i KEY.pem` if your key needs naming):

```bash
bash scripts/ops/go-live.sh ec2-user@SERVER
```

It does steps 2 to 4 below, and turns deploys on only when the newest bundle checks out and you type `yes`. You need the token of step 1 the first time. It is needed once per server: deploys then run from a systemd timer, which also starts after a reboot.

By hand:

1. **A token,** made by a member of devweekends: GitHub > Settings > Developer settings > Fine-grained tokens. Resource owner: `devweekends` (an organization owner may have to approve it). Repository access: only `meshly-control-plane`. Permissions: **Actions: read** and **Contents: read**, nothing else. Deploys stop when it expires, so note the date.
2. Upload `scripts/ops/cd-setup.sh` and `scripts/ops/meshly-deploy.sh` to `~/cc-upload` on the main server, then:

   ```bash
   cd ~/cc-upload && sudo bash cd-setup.sh
   ```

   It asks for the token without showing it, writes `/etc/meshly/deploy.env` (root only), installs `/opt/meshly/bin/meshly-deploy` with its timer, links it into a folder sudo searches so `sudo meshly-deploy` works (`/usr/local/sbin` on Amazon Linux 2023; sudo doesn't look in `/opt/meshly/bin`), and starts **paused**. On a server that follows another repository, it says so and moves it here, paused too. Run it again to update `meshly-deploy`; it keeps the token and what is live.
3. Check that the newest bundle can be fetched and checked, without installing it:

   ```bash
   sudo meshly-deploy check --dry-run
   ```

4. Turn deploys on. The newest tested commit on `main` goes live within a minute:

   ```bash
   sudo meshly-deploy resume
   ```

### Day to day

| Command | What it does |
|---|---|
| `sudo meshly-deploy status` | What is live, what a rollback would put back, whether deploys are paused, what the last check found, the last 5 events |
| `journalctl -u meshly-deploy` | Each deploy and each finding, said once |
| `sudo meshly-deploy pause` / `resume` | Stop and start automatic deploys, e.g. during an incident or for a deploy by hand |
| `sudo meshly-deploy rollback` | Put back the control plane and downloads from before the last deploy. That commit isn't deployed again; the next commit on `main` is |
| `sudo meshly-deploy check` | Look now instead of waiting for the timer |

`status` lists the commits that failed to start or were rolled back. To let one deploy again: `sudo rm /var/lib/meshly-deploy/skip/<full commit>`.

**If the earlier control plane doesn't start either,** the deploy probably changed the tables in a way it can't read (a dropped column, say). Restore the dump taken before that deploy, then start the earlier binary:

```bash
sudo meshly-deploy pause
sudo systemctl stop meshly-cp
sudo cat /var/backups/meshly/before-<commit>-<time>.dump | sudo -u postgres pg_restore --clean --if-exists -d cc
sudo install -m 755 /opt/meshly/bin/controlplane.prev /opt/meshly/bin/controlplane
sudo systemctl start meshly-cp
```

## Update the control plane and downloads

Only when [automatic deploys](#automatic-deploys) can't do it. Run `sudo meshly-deploy pause` first: otherwise its next deploy replaces yours.

- **The control plane** comes from meshly-control-plane's `main`, after its CI passed. It serves the dashboard from `internal/cp/ui`, which must be meshly-frontend's build: when the frontend changed, build it (`npx vite build --outDir ../meshly-control-plane/internal/cp/ui --emptyOutDir`) and commit the result to meshly-control-plane first.
- **The downloads** come from a meshly-agent release: its GitHub release has every file below and a `SHA256SUMS.txt`, or build them from the tag with `package-provider.sh` as below. Add a file `VERSION` holding the release's name (such as `v0.1.1`), so the control plane can tell machines on an older release to update ([0057](decisions/0057-machines-show-their-agent-version.md)).

Before 2026-12-28 both came from the earlier repository's `dev`. Build in WSL from a clean checkout:

```bash
export CGO_ENABLED=0
bash scripts/package-provider.sh https://meshlycloud.com https://tunnel.meshlycloud.com
mkdir -p dist/server
GOOS=linux GOARCH=amd64 go build -ldflags "-s -w" -o dist/server/controlplane ./cmd/controlplane
```

`scripts/package-provider.sh` is meshly-agent's. Run it from a release tag there, or set `VERSION=v0.1.0`, so the agent, the CLI and the apps say which release they are (decision [0056](decisions/0056-versions-for-the-agent-cli-and-app.md)). Without either, they say `dev` and their commit.

Upload these to `~/cc-upload` on the main server: `dist/server/controlplane`, `dist/Meshly.zip`, `VERSION`, every file in `dist/download/` (the agent for each CPU, `agent-linux-amd64` and `agent-linux-arm64`; the Mac app, `meshly-desktop-macos`; the lab tools `labs-linux-amd64.tar.gz` and `labs-linux-arm64.tar.gz` when the build had them; and the meshly CLI for Linux, macOS and Windows, still under its old file names: `ccloud-linux-amd64`, `ccloud-linux-arm64` (ARM servers), `ccloud-macos-arm64`, `ccloud-macos-amd64`, `ccloud-windows-amd64.exe`) and `scripts/ops/update.sh`.

The lab tools need a lab kernel for each CPU: x86-64 for Linux servers and Windows laptops, ARM for Macs. Build them once with `ARCH=x86_64 scripts/labs-kernel/build.sh CONFIG vmlinux` and `ARCH=arm64 scripts/labs-kernel/build.sh CONFIG_ARM Image`. CONFIG and CONFIG_ARM are Firecracker's `microvm-kernel-ci-x86_64-6.1.config` and `microvm-kernel-ci-aarch64-6.1.config` at v1.18.0. On an x86 machine the ARM build needs `gcc-aarch64-linux-gnu`. CI's `labs-kernel` job builds both and keeps each in its cache. Then run `package-provider.sh` with `LABS_KERNEL=vmlinux LABS_KERNEL_ARM64=Image` (`labs-tools.sh` refuses a kernel built for the other CPU). Without one, the package has no lab tools for that CPU and says so: without the x86-64 kernel, Linux servers and Windows laptops can't share with Edorax's labs; without the ARM one, Macs can't. A ccloud file the server doesn't have simply isn't offered on the VPS page.

Then, on the main server:

```bash
cd ~/cc-upload && sudo bash update.sh
```

[`update.sh`](../scripts/ops/update.sh) keeps the old binary as `controlplane.old-<time>`, restarts the service, and puts the old one back if the new one doesn't answer within 15 seconds. It then copies the downloads and deletes `~/cc-upload`, so a leftover `~/cc-upload` means an update hasn't been applied.

**Only the desktop apps.** When only `cmd/meshly-desktop` or `packaging/` changed, replace just the desktop apps, `Meshly.zip` for Windows and `meshly-desktop-macos` for Macs (the Mac app carries `packaging/agent`'s scripts inside it), and leave the control plane alone. Build them from a clean commit, as above. If the agent didn't change, put the live zip's `agent/meshly-agent` in the new zip, so laptops get exactly the agent they already run. Upload both to `~` on the main server, then:

```bash
sudo install -m 644 -b -S .old-$(date +%Y%m%d-%H%M%S) ~/Meshly.zip /opt/meshly/download/Meshly.zip && rm ~/Meshly.zip
sudo install -m 644 -b -S .old-$(date +%Y%m%d-%H%M%S) ~/meshly-desktop-macos /opt/meshly/download/meshly-desktop-macos && rm ~/meshly-desktop-macos
```

The old ones stay next to them as `Meshly.zip.old-<time>` and `meshly-desktop-macos.old-<time>`. Cloudflare checks the file with the server again (`cf-cache-status` REVALIDATED or EXPIRED), so the new zip was served at once on 2026-11-18. A browser that fetched it in the last 4 hours may still hand out its own copy.

Running desktop apps from v0.2.0 on learn of a new Meshly.zip by themselves ([decision 0060](decisions/0060-the-desktop-app-keeps-itself-current.md)): `GET /api/v1/desktop/latest` reads `Meshly/VERSION` inside the zip (the release, such as `v0.2.0`, written by meshly-agent's `package-provider.sh` for a clean release tag only) and gives each app the file's SHA-256. A zip without it, or one from a build that isn't a release (`-dirty`, `-3-gabc1234`), isn't offered. The Mac app is offered only while the folder's `VERSION` names the same release as the zip, so install `VERSION` last. Check what apps see with `curl -s https://meshlycloud.com/api/v1/desktop/latest?os=windows` and `?os=mac`. If Cloudflare serves an old copy of the file, its hash doesn't match, the apps throw the download away and try again at their next check, 6 hours later. Apps v0.1.1 and older have no updater, and their owners download the new one once.

New columns go in `internal/cp/store.go` as `ALTER TABLE … ADD COLUMN IF NOT EXISTS`: the live database already holds data.

**Before the first control plane with VPSs** (2026-11-15, [0020](decisions/0020-vps-first-version.md)): nginx must pass WebSocket upgrades to the control plane for the agents' tunnels (`/agent/v1/tunnel`) and for VPS sessions (`/api/v1/vps/{name}/terminal`, `/api/v1/vps/{name}/ssh`), with timeouts long enough for a session. In the dashboard's `server` block of `conf.d/meshlycloud.conf`, ahead of the catch-all `location /`:

```nginx
# The agents' own tunnels, VPS sessions and lab terminals: WebSockets to the
# control plane, kept open as long as a session lasts (both ends ping every 20-25 s).
location ~ ^/(agent/v1/tunnel|api/v1/vps/[a-z0-9-]+/(terminal|ssh)|labs/v1/terminal)$ {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_read_timeout 1h;
    proxy_send_timeout 1h;
    proxy_buffering off;
}
```

`sudo nginx -t && sudo systemctl reload nginx`. Without it the dashboard's terminal says it can't connect and `meshly ssh` gets a 400, but nothing else breaks. Cloudflare passes WebSockets on its Free plan. Not yet tried on the live server.

**Lab terminals** (2026-12-15). The same rule carries learners' lab terminals (`/labs/v1/terminal`, which the browser opens with a one-time ticket). It was added on the live server on 2026-12-15, when the first lab ran there: before that, lab sessions started and their checks ran, but every terminal got a 400, because nginx sent the request on without its upgrade headers. A client that sends no `Origin` header gets a 403 from the control plane when the service key lists origins: that is by design. Any new WebSocket path needs adding to this rule.

**Before turning on VPS copies** (2026-11-16, [0021](decisions/0021-vps-copies.md)). Copies are off until the control plane has `VPS_COPIES`; VPSs then stay on their machines as in 0020. To turn them on:

1. **A bucket** in an S3-compatible store (AWS S3 in the region nearest the providers, or Cloudflare R2, Backblaze B2, Wasabi), private, with versioning off. A key that may only `GetObject`, `PutObject` and `DeleteObject` under the prefix. Packs are sealed by the agents before they leave, so the store never sees a disk's contents.
2. **In `meshly.env`** (typed in, never pasted into chat or a file in the repository):

   ```bash
   sudo bash -c 'read -rp "Bucket/prefix: " b; read -rp "Endpoint (empty for AWS): " e; read -rp "Region: " r; read -rp "Access key: " a; read -rsp "Secret key: " s; echo; { echo "VPS_COPIES=s3://$b"; [ -n "$e" ] && echo "VPS_COPIES_ENDPOINT=$e"; echo "VPS_COPIES_REGION=$r"; echo "VPS_COPIES_ACCESS_KEY=$a"; echo "VPS_COPIES_SECRET_KEY=$s"; } >> /etc/meshly/meshly.env'
   ```

   `VPS_COPIES_PATH_STYLE=1` for stores that need path-style URLs (MinIO, versitygw, some others); R2 takes region `auto`. `SECRETS_KEY` must be set too: it seals each VPS's copy key, and without it copies stay off. When it starts, the control plane logs `VPS copies are kept in …`, or why they are off.
3. **nginx** must let the agents send packs and write-log batches of up to 48 MB (its default is 1 MB), in the same `server` block:

   ```nginx
   # VPS copies and write logs: sealed packs of a VPS's changed disk blocks,
   # and batches of its writes (decisions 0021, 0022), from the agents.
   location ~ ^/agent/v1/vps/[A-Za-z0-9-]+/(packs/|log$) {
       proxy_pass http://127.0.0.1:8080;
       proxy_set_header Host $host;
       proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
       proxy_set_header X-Forwarded-Proto $scheme;
       client_max_body_size 48m;
       proxy_request_buffering off;
       proxy_read_timeout 10m;
       proxy_send_timeout 10m;
   }
   ```

   Cloudflare's Free plan takes bodies up to 100 MB.
4. **Providers need xfsprogs** (`apt install xfsprogs` / `dnf install xfsprogs`) for their VPS disk store; a machine without it reports `vps_store_error` and gets no VPSs. The agent makes `vps-store.xfs` (sparse, `-vps-store-gb`, default 200) in its state folder when that folder isn't on XFS.
   They also need `nftables` for the guardrails around VPS networks: without `nft`, VPSs still run, and the agent logs `the guardrails around VPS networks aren't in place`. To see them: `sudo nft list table inet meshly_vps_<machine id, with _ for ->`. Agents from 2027-01-01 put the same kind of guardrail around the apps and jobs of a community machine (`meshly_apps_<machine id>`): they reach the internet, but not the owner's home network, the machine itself or mail servers on port 25. An app that was running gets it at its next start. Organizations' own servers don't have it, since their apps may need the office network. And a range of user ids for VPSs' own user namespaces: `meshly join` and the laptop installer add `containers:2147483647:2147483648` to `/etc/subuid` and `/etc/subgid`; on a machine that joined before 2026-11-30, add the line to both files by hand, then restart the agent. VPSs made after that get a user namespace; running ones keep theirs until they are made again. Agents from before 2026-12-11 couldn't start VPSs with the line (`creating /etc/mtab symlink: value too large for defined data type`, or `Permission denied` on `vps-root`): update the agent first ([incident](incidents/2026-12-11-vps-userns-mtab-eoverflow.md)). Where the runtime still refuses user namespaces, the agent logs `vps: no user namespaces for containers here` and runs VPSs without one.

5. **The write log** ([0022](decisions/0022-vps-write-log.md)) needs nothing on the server beyond 3. On providers the agent serves VPS disks through NBD where it can (root and the `nbd` module, which it loads; WSL2's kernel has it); `-vps-write-log=false` keeps the photos-only way. Its log says `VPS disks are served through NBD` or why not.

What it costs: with the write log, one PUT per batch (at most one every 2 s per VPS while it writes) and a copy every 15 minutes; photos only, about one PUT per VPS per minute (an idle VPS still sends a tiny pack, see 0021). Plus the stored bytes, about the used part of each disk. At 1,000 busy VPSs, batches as separate objects cost about $6,500 a month: before the fleet grows past a few hundred, the hub must write all VPSs' batches as one object every 1-2 s (0022).

An agent restart or upgrade doesn't touch running VPSs: the kernel holds their disks' I/O for up to 10 minutes and the new agent takes the devices over. To see them: `cat /sys/block/nbd*/backend`. An agent away for more than a minute finds its VPSs paused, until the control plane answers it ([0051](decisions/0051-vps-fence-keeper.md)). A machine rebooted without stopping its VPSs sends each VPS's disk as a photo before its log goes on.

6. **Moving** ([0023](decisions/0023-vps-stays-put-newest-disk-wins.md)). A VPS whose machine is offline past its `move_after_min` moves only when another machine has room; otherwise it stays, and its activity says `no other machine has room: it waits for …`. A machine that keeps a VPS's older disk can take it back only with an agent from 2026-11-20 or later (`vps_set_aside` in its host report): upgrade providers' agents so VPSs can come back to them. On a provider, set-aside disks are folders `<id>.old-g<gen>-<unix>` in the store (`vps-store/`), deleted after a day, or sooner, oldest first, when the store has less than 5 GB free; `owner.json` in a VPS's folder says which placement its disk belongs to. A leftover (the disk of a VPS that moved away) goes a day after the VPS is saved on its new machine.

**Before turning on VPS links** (2026-11-30, [0036](decisions/0036-vps-links-and-domains.md)). Links are off until the control plane has `VPS_LINK_URL`. To turn them on:

1. **nginx** must send link names to the control plane, not to Piko. nginx tries regular-expression names in the order it reads them, so put this in a file read before the one with the apps' `*.meshlycloud.com` block: `conf.d/meshlycloud-links.conf` sorts before `conf.d/meshlycloud.conf`. Copy the `listen` and `ssl_certificate` lines from the apps' block (the origin certificate covers these names too):

   ```nginx
   # VPS links (decision 0036): {port}-{name}.meshlycloud.com, such as
   # 5173-box.meshlycloud.com, goes to the control plane, which carries each
   # visit to that port inside the VPS through its machine's tunnel.
   server {
       # listen ... and ssl_certificate ... as in the apps' block
       # [0-9]+, not [0-9]{1,5}: nginx reads an unquoted { as the start of a
       # block ("server_name is not terminated by ;"), seen on 2026-12-11.
       server_name ~^[0-9]+-[a-z][a-z0-9-]*\.meshlycloud\.com$;
       client_max_body_size 100m;
       location / {
           proxy_pass http://127.0.0.1:8080;
           proxy_http_version 1.1;
           proxy_set_header Upgrade $http_upgrade;
           proxy_set_header Connection "upgrade";
           proxy_set_header Host $host;
           proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
           proxy_set_header X-Forwarded-Proto $scheme;
           proxy_buffering off;
           proxy_request_buffering off;
           proxy_read_timeout 1h;
           proxy_send_timeout 1h;
       }
   }
   ```

   `sudo nginx -t && sudo systemctl reload nginx`. After step 2, to check that it wins over the apps' block: `curl -sk --resolve 1-nothing.meshlycloud.com:443:127.0.0.1 https://1-nothing.meshlycloud.com/ | grep -o 'No link here'` prints `No link here` (the control plane's page, not Piko's).
2. **In `meshly.env`:** `VPS_LINK_URL=https://{port}-{name}.meshlycloud.com/`, then `sudo systemctl restart meshly-cp`. A VPS's **Ports** tab then lets its owner share ports.
3. **Agents** from 2026-11-30 on carry the visits; an older one refuses them, and its visitors see "This site's machine needs an update".
4. **Optional: let owners limit who opens a link** ([0042](decisions/0042-vps-link-allow-lists.md)). The control plane must know visitors' real addresses, which only nginx can tell it. Believe `CF-Connecting-IP` only from Cloudflare's addresses, listed at https://www.cloudflare.com/ips/ (in the `http {}` block):

   ```nginx
   # One line per range from https://www.cloudflare.com/ips-v4 and /ips-v6.
   set_real_ip_from 173.245.48.0/20;
   # ...
   real_ip_header CF-Connecting-IP;
   ```

   In the links' `location /`, also `proxy_set_header X-Real-IP $remote_addr;` (it replaces any the visitor sent). Then `CLIENT_IP_HEADER=X-Real-IP` in `meshly.env` and restart meshly-cp. Without both, the Ports tab offers no lists, and the API refuses them. Keep the ranges current: a range missing from the list makes those visitors show as Cloudflare.

A wildcard DNS record (`*.meshlycloud.com`, proxied) and Cloudflare's free certificate already cover these names, because each is one label under the domain. Every visit goes through this server: watch its bandwidth.

To try S3 locally, [versitygw](https://github.com/versity/versitygw) over a folder is enough: `podman run -d --name cc-s3 -p 127.0.0.1:9600:7070 -e ROOT_ACCESS_KEY=devkey -e ROOT_SECRET_KEY=devsecret123456 -v /var/lib/cc-s3:/data docker.io/versity/versitygw:latest posix /data`, then `VPS_COPIES=s3://meshly-copies/dev`, `VPS_COPIES_ENDPOINT=http://127.0.0.1:9600` and `VPS_COPIES_PATH_STYLE=1` (with `posix` a bucket is a folder: `mkdir -p /var/lib/cc-s3/meshly-copies` first). Or skip S3: `VPS_COPIES=/root/cc-copies`, a folder.

**Before Macs share labs** (2026-12-14). After the deploy, `curl -sI https://meshlycloud.com/download/labs-linux-arm64.tar.gz | head -1` should show 200: without the file, a Mac's VM sets up with no lab tools. Mac owners get the new app by running the install command again, `curl -fsSL https://meshlycloud.com/install.sh | sh` (no sudo on a Mac). A Mac that already shares then gets nested virtualization and the lab tools from **Set up this Mac again** in the app's Edorax labs card; apps running there move to other machines. Macs with an M1 or M2, macOS 13 or 14, or Lima older than 1.0 keep sharing apps only.

**The Labs page** (2026-12-28). Platform admins see the labs under **Platform > Labs** (`/admin/labs`): sessions running and starting, learners now, today, this week and in all, the lab machines with their owner, memory and whether the control plane reaches them, the service keys with their last call, five health checks, and the labs log. The log (the `lab_events` table) keeps two weeks of what happened to sessions, lab machines and terminals, and what the Labs API refused, with the same refusal at most once a minute. To give someone access, turn on **Platform admin** for them under **People**: that also gives them the rest of the platform. The deploy adds the table; nothing else to set up.

**Labs downloaded ahead** (2026-12-31). A machine shared with labs now downloads what the labs need before it takes lab sessions: the images, packages and build tools of every lab run in the last 30 days, each once, the most used first. The control plane sends the list with each sync and sends a lab session only to a machine that has tried each download, first to one that holds that lab's. One that holds it starts the lab without downloading anything. The agent's builds share a cache of package lists, packages, versioned release files (such as kubectl) and kwok's cluster binaries, so what several labs need comes down once: for Edorax's labs, about 0.8 GB instead of 6 GB on one machine. The machine's owner sees the progress in the app's Edorax labs card and in `meshly status`; admins see it per machine on the Labs page. Agents from before this take sessions as before, after the machines that have downloaded. The deploy adds the columns; nothing else to set up. When no lab has run yet, there is nothing to download and machines take sessions at once.

**Before turning on agent sandboxes** (2026-12-25, [0046](decisions/0046-agent-sandboxes.md)). Nothing runs until the admin trusts a machine, so the deploy itself changes nothing for people. Then:

1. **nginx:** file uploads go up to 100 MiB, and a command's output streams. In the dashboard's `server` block, ahead of the catch-all `location /`:

   ```nginx
   # The sandbox API: uploads up to 100 MiB, output as it comes, long commands.
   location /sandbox/v1/ {
       proxy_pass http://127.0.0.1:8080;
       proxy_http_version 1.1;
       proxy_set_header Host $host;
       proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
       proxy_set_header X-Forwarded-Proto $scheme;
       client_max_body_size 101m;
       proxy_request_buffering off;
       proxy_buffering off;
       proxy_read_timeout 1h;
       proxy_send_timeout 1h;
   }
   ```

   Without it, uploads over 1 MB get nginx's 413 and streamed output comes all at the end; everything else works. The control plane also sends `X-Accel-Buffering: no` on streams, and a keepalive every 10 seconds, so a long command keeps its connection through Cloudflare (which closes one idle for 100 seconds).
2. **A lab machine with new tools:** the agent from this deploy on, and lab tools whose `labguest` has the sandbox calls (the `labs-linux-*.tar.gz` built with it). A machine reports `sandboxes` only then: until it does, **Sandboxes > Machines** says "Update its agent and lab tools first" beside it, and its agent's log says why ("labs: this machine's guest agent (…) has no sandbox ops").
3. **Trust it:** as the platform's admin, **Sandboxes > Machines**, the switch on the machine (or `PUT /api/v1/admin/machines/{id}/sandboxes {"trusted": true}`). Trust only servers you control: people's code runs there as root in a microVM, and the machine's owner can read what it holds. The machine then makes the three templates in the background, one at a time (a few minutes each, mostly downloads).
4. **Try it:** make a key on the Sandboxes page, then follow its quick start.

**Before giving sandboxes the internet** (2026-12-25, [0049](decisions/0049-sandbox-internet.md)). It is off on every machine until its owner turns it on, so the deploy changes nothing for people, and nginx needs nothing new. Then, on a lab machine trusted with sandboxes:

1. **New agent and lab tools,** as for sandboxes: the `labguest` built with this deploy has the network calls (`labguest/sandbox-net/v1`), and labs must run jailed (the default). Every sandbox template is made again once, in the background, because its key now has the network card. The new `browser` template takes 10 to 20 minutes the first time, mostly downloading Chromium, its libraries and fonts.
2. **The owner says yes:** `sudo meshly labs internet on` on the machine (`off` to stop: running sandboxes lose it within seconds). `meshly status` then shows `internet  on`, and **Sandboxes > Machines** shows which machines give the internet. Websites see the machine's address, so only on machines whose owner accepts that.
3. **Try it:** in the Sandboxes quick start choose **These websites** with `example.com`, then run `curl -sI https://example.com` in the sandbox; `curl https://github.com` fails with "Could not resolve host". The agent's log says `labs: sandbox … has the internet: example.com`.

**Before sandbox preview links** (2026-12-30, [0062](decisions/0062-sandbox-preview-links.md)). Preview links ride on VPS links: they need `VPS_LINK_URL` and its nginx rule (above), which already matches their names (`5173-sbx….meshlycloud.com`). Without it, sharing a sandbox's port answers 409 and the dashboard shows no globe button. Then:

1. **New lab tools:** the `labguest` built with this deploy has the dial call (`labguest/sandbox-dial/v1`). A machine reports `sandbox_preview` only then; its templates are made again once, in the background.
2. **Try it:** in a sandbox run `nohup python3 -m http.server 8000 > /tmp/web.log 2>&1 &`, then the globe button on its row, port 8000. The link opens the folder listing; with the server stopped it says "Nothing answers on port 8000 of this sandbox". Every visit goes through this server, as for VPS links.

**Before sandbox API keys** (2026-12-30, [0063](decisions/0063-sandbox-api-keys.md)). Keys are sealed with `SECRETS_KEY`: without it, keeping one answers 409 and the dashboard shows no Secrets card. nginx needs nothing new. Then, on a lab machine trusted with sandboxes:

1. **New agent and lab tools:** the `labguest` built with this deploy takes the machine's authority and the placeholders in its `init` (`labguest/sandbox-env/v1`); templates are made again once, in the background. A machine reports `sandbox_secrets` only with the new tools and the internet on (`sudo meshly labs internet on`), since keys travel through its filter.
2. **The machine's authority** is made by the agent the first time it checks: `sandbox-ca.key` (0600) and `sandbox-ca.crt` in its labs folder. Only that machine's sandboxes trust it. Keep the key as private as the agent's other files; deleting both makes a new one, which new sandboxes get (running ones keep the old until they start again).
3. **Try it:** on the Sandboxes page, **Secrets**: variable `TEST_KEY`, key `hello-from-the-filter`, websites `httpbin.org`. Start a sandbox with it, then run `echo $TEST_KEY` (a `meshly-secret-…` placeholder) and `curl -s https://httpbin.org/headers -H "Authorization: Bearer $TEST_KEY"`: the answer's body shows `Bearer hello-from-the-filter`, because httpbin writes what it got back, which is why a key should only go to the API it belongs to. The agent's log says `labs: sandbox …: added its key TEST_KEY to a call to httpbin.org`.

**Sandboxes have the internet by default, through the gateway** (2027-01-01, [0081](decisions/0081-sandboxes-have-the-internet-through-the-gateway.md)). `SANDBOX_EGRESS` is gone: delete it from `meshly.env` (it is ignored). Every sandbox's internet now leaves from a gateway, so without one running, sandboxes start with no internet and asking for it answers 409. Check in **Admin → Gateways** that one runs and that **TCP 443** is open in its AWS security group. Update each gateway ([Update one](#update-one)) for the daily limit per person: `OWNER_GB_DAY` in its environment (default 50 GB; `-1` for none); past it, that person's sandboxes get 429 `data` until the next UTC day. Lab machines need nothing from their owners: their agents update themselves (0077) and then give sandboxes the internet unless the owner ran `sudo meshly labs internet off`.

**Before a fixed outgoing address for sandboxes** (2026-12-30, [0064](decisions/0064-sandbox-fixed-outgoing-address.md)); since 0081 every sandbox's internet goes this way, and step 3 below no longer applies. It needs a gateway ([Gateways](#gateways)); without one, nothing changes and asking for it answers 409.

1. **Update each gateway** ([Update one](#update-one)). The new `meshly-gateway` also listens on **TCP 443**, where machines' filters ask it to make sandboxes' connections. The installer opens 443 in ufw; open **TCP 443 from anywhere** in the provider's firewall too (the AWS security group). Its card in **Admin → Gateways** is fine either way: an older gateway, or 443 closed, just means sandboxes asking for a fixed address get no internet. It makes its own certificate the first time (`proxy.key`, 0600, and `proxy.crt` in `/var/lib/meshly-gateway`); keep them, or machines pick up the new one at their next sync.
2. **New agents on lab machines:** a machine reports `sandbox_egress` with the internet on (`sudo meshly labs internet on`) and the new agent. Until one does, asking for a fixed address answers 503.
3. **Choose whose sandboxes must use it:** `SANDBOX_EGRESS` in `meshly.env` (restart `meshly-cp`): `optin` (the default: only sandboxes made with `"fixed_address": true`), `community` (every sandbox with the internet on community machines, so a stranger's code never uses a volunteer's home address) or `all`. It applies only once a gateway runs.
4. **Every byte goes in and out of the gateway**, as for VPSs: on AWS, both are billed.
5. **Try it:** make a sandbox with `{"template": "base", "internet": {"allow": ["api.ipify.org"]}, "fixed_address": true}`, then run `curl -s https://api.ipify.org`: it prints the gateway's address, the same as the sandbox's `outgoing_address`. One made without it prints the machine's. The agent's log says `labs: sandbox …: goes out through the gateway at …`, and the gateway's (`sudo journalctl -u meshly-gateway -g meshly-out`) says `meshly-out: sandbox sbx_… of … to api.ipify.org:443 (…)`. Stop `meshly-gateway` for a moment: the curl fails, and doesn't fall back to the machine's address.

**Before sandbox templates from a Dockerfile** (2026-12-30, [0065](decisions/0065-sandbox-templates-from-a-dockerfile.md)). The control plane makes its new tables itself; nginx needs nothing new. Then, on each lab machine trusted with sandboxes:

1. **New agent and lab tools:** a machine reports `sandbox_dockerfile` with the agent from this deploy on. The `labguest` built with it adds each image's `ENV` to commands, and every template is made again once, in the background. Until a machine reports it, making a template answers 503 and the dashboard's **Your templates** card says so.
2. **Podman builds the images:** `podman build` on the machine (Podman 4 or newer, which every lab machine has for its templates). Each build may use up to 30 minutes and the machine's disk under Podman's storage (`podman system df`; `podman image prune` clears old ones; their tags start `localhost/cc-labs-dockerfile:`).
3. **The build's network:** since [0068](decisions/0068-template-builds-behind-the-filter.md), its `RUN` lines and its image pulls reach only public websites, through the sandboxes' filter (see **Before template builds behind the filter**).
4. **Try it:** on the dashboard's Sandboxes page, **Your templates > New template**, keep the example, set **Start** to `cd /srv && python3 -m http.server 8000` and **Ready when** to `python3 -c "import urllib.request; urllib.request.urlopen('http://localhost:8000')"`, and build. It shows **Building v1**, then **Ready · v1** after a few minutes; the file button shows its output. Then start a sandbox with `{"template": "my-app"}` and run `cat /srv/app.py` and `python3 -c "import urllib.request as u; print(u.urlopen('http://localhost:8000').status)"`: the file is there and the server answers 200 at once. The agent's log says `labs: built a template's Dockerfile as localhost/cc-labs-dockerfile:… (…)`. A Dockerfile with `RUN false` shows **Failed** with its output, and the version before stays in use.

**Before template builds behind the filter** (2026-12-30, [0068](decisions/0068-template-builds-behind-the-filter.md)). Nothing to set on the control plane. With the agent from this deploy on, every template build (built-in, custom and Dockerfile) runs in a network namespace of its own (`cclab-b…`, gone when the build ends) with the sandboxes' filter, and Podman runs in it too (`nsenter`, from util-linux, which every Linux has) and downloads through the filter's proxy there. What that changes on a lab machine:

1. **Builds reach only public websites,** by name, on ports 80 and 443. A build script that uses `git` over SSH, a registry on another port, or a server by its address fails, with the names it tried in its error.
2. **Image pulls go through the proxy:** a registry mirror or cache on the owner's network (in `/etc/containers/registries.conf`) is refused like any private address. Public registries (Docker Hub, GHCR, Quay) work. Any `HTTPS_PROXY` the agent had is not used for builds.
3. **Try it:** start a custom sandbox with `{"image": "python:3.12-slim", "packages": ["curl"], "build": "curl -m 5 -s http://192.168.1.1/ && echo REACHED || echo blocked; pip install requests"}`. The template is made: `curl` can't reach the private address (it has no route there), and `pip` installs from pypi.org through the filter. The agent's log has `labs: sandbox build fyp-labbake-… reached pypi.org`. A custom sandbox with `"image": "192.168.1.10:5000/x:1"` fails, and its error says "its filter turned away: 192.168.1.10:5000".

**Before surviving a dead machine** (2026-12-30, [0067](decisions/0067-surviving-a-dead-machine.md)). It needs VPS copies turned on (`VPS_COPIES` and `SECRETS_KEY`, see **Before turning on VPS copies** above): volumes' copies go to the same store, under `volumes/<id>/`. Without them nothing changes: volumes stay on their machines and a sandbox with `on_machine_loss: "restart"` answers 503. The control plane makes its new table and columns itself, and gives every volume its copy key within a minute; nginx needs nothing new. Then, on each lab machine trusted with sandboxes:

1. **New agent:** a machine reports `sandbox_copies` with the agent from this deploy on, when it keeps volumes and its lab store can clone files (it is made so: an XFS image when the disk itself can't clone; the agent's log says so if it can't). The dashboard's **Volumes** card says each volume's last copy.
2. **The store grows:** each volume's copies take about its written size there once, then what changes. They are cleaned up as VPS copies are; a deleted volume's within the hour.
3. **Try it:** start a sandbox with a volume and `"on_machine_loss": "restart"`, write a file into the volume, and wait a minute: the volume's row says **Copied** just now. Switch the machine off (or stop its agent with `sudo systemctl stop meshly-agent`). About 2 minutes after the machine goes offline the sandbox shows **Starting** again, and about 5 minutes after, it runs on another machine with the volume, the file in it, and its `restarts` at 1. Start the first machine again: its agent removes its old copy of the volume.

**Before sandbox volumes** (2026-12-30, [0066](decisions/0066-sandbox-volumes.md)). The control plane makes its new table and columns itself; nginx needs nothing new. Then, on each lab machine trusted with sandboxes:

1. **New agent and lab tools:** a machine reports `sandbox_volumes` with the agent and the `labguest` from this deploy on. Every template is made again once, in the background, with its two spare disks. Until a machine reports it, a sandbox with a volume answers 503 and the dashboard's **Volumes** card says so. Nothing new to install: volumes are made with `mkfs.ext4`, which lab machines already use for their disks.
2. **Disk:** each volume is one sparse file in the agent's lab store, `labs/vps-store/volumes/<id>.img` under the agent's state folder. Making one needs free room for its whole size (plus the store's reserve); it then takes only what has been written (`du -h` shows it). A volume stays on its machine: removing the machine from the platform loses its volumes, so tell their owners first. Its files are removed within a minute of their owner deleting it.
3. **Try it:** on the dashboard's Sandboxes page, **Volumes**, make `my-project` of 1 GB. Start a sandbox with it, with your sandbox key in `KEY`:
   ```bash
   curl -s https://meshlycloud.com/sandbox/v1/sandboxes -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
     -d '{"template": "base", "volumes": [{"name": "my-project", "path": "/data"}]}'
   ```
   Once it runs, its terminal (or `POST .../exec`) runs `df -h /data && echo kept > /data/a.txt`: `/data` is a disk of about 1 GB. The card shows **In use** with the sandbox's id, and a second sandbox with `my-project` answers 409. End it, start another the same way, and `cat /data/a.txt` says `kept`. The volume's file is on the machine of the first sandbox, and the second ran there too. Pause and resume one: `/data` is still there. Delete the volume once no sandbox has it, and its file goes from the machine.

**Roll back by hand:**

```bash
sudo install -m 755 /opt/meshly/bin/controlplane.old-<time> /opt/meshly/bin/controlplane
sudo systemctl restart meshly-cp
```

## Update an agent

**Labs need an agent of v0.1.1 or later** (`minLabAgent` in `internal/cp/versions.go`). Before v0.1.1, a lab's first start on a machine could kill its Firecracker while it saved the lab's snapshot, and the learner saw `Put "http://firecracker/snapshot/create": EOF` (live, 2026-12-28 and 2027-01-01). The control plane sends no lab sessions to an older agent, or to one that says no version (older than v0.1.0), and the Labs page shows the machine with the reason and what to do. Raise `minLabAgent` when a release fixes another fault that breaks labs. Builds from no release (dev) are never held back.

On a server that joined with `ccloud` (all of ours, before 2026-11-23). One that joined with `meshly join` uses `/usr/local/bin/meshly-agent` and `meshly-agent` instead:

```bash
sudo install -m 755 agent-linux-amd64 /usr/local/bin/ccloud-agent
sudo systemctl restart ccloud-agent
```

**This moves the machine's apps** until the [open incident](incidents/2026-11-07-agent-restart-counted-as-leaving.md) is fixed: the restart counts as leaving the pool, and any files the app wrote are lost with the container.

VPSs on the machine keep running through an agent restart (checked on the local stack: the container's uptime didn't change); open terminal and SSH sessions end, and people reconnect. A VPS is removed only when its owner deletes it. To see them: `podman ps -a --filter label=fyp.vps`.

**From the agent of 2026-11-30 on** ([0035](decisions/0035-vps-boots-like-a-server.md)): new VPSs get systemd when their disk is made (an apt download from Ubuntu's or Debian's mirror, a minute or two), and boot with it on machines with cgroup v2. A VPS made before keeps its container, and boots basic, until it is made again (a move) or its owner presses **Turn on systemd**. Its startup command runs either way. To see how each boots: `podman ps -a --filter label=fyp.vps --format '{{.Names}} {{index .Labels "fyp.vpsboot"}}'` (empty: made before, basic). The same agent carries VPS links and `ssh -L` ([0036](decisions/0036-vps-links-and-domains.md)), and reports which ports programs in each VPS listen on.

**From the agent of 2026-12-01 on** ([0037](decisions/0037-vps-rescue-setup-metadata.md)): setup scripts, rescue mode and `/run/meshly/metadata.json`. The control plane refuses rescue mode on a machine whose agent doesn't list it (`vps_can`). A container made by an older agent gets the metadata mount when it is next made. The same agent resizes a VPS in place ([0038](decisions/0038-vps-resize.md)); an older one applies a new size only when it next makes the container. It also grows a VPS's disk while it runs; that needs `resize2fs` and `losetup` on the provider (e2fsprogs and util-linux, in every distribution's base), and an older agent is refused. It also sends a copy at once when a snapshot asks ([0039](decisions/0039-vps-snapshots.md)); snapshots of a VPS on an older agent are refused. Snapshots live with the copies (`VPS_COPIES`): their packs stay in the bucket while they are kept, so the bucket grows with them.

**From the agent of 2026-12-11 on** ([0044](decisions/0044-vps-network-through-gateways.md)): VPSs' tunnels to Meshly's gateways.

- **It needs `wireguard-tools`** on the machine: `apt install wireguard-tools`, or `dnf install wireguard-tools`.
- **Where it comes from:** `meshly join` and the desktop app's installer add it. A laptop that was set up before gets it in the background the next time its agent starts, and the agent notices within 10 minutes, with no restart.
- **Until then:** the machine doesn't list `net` in `vps_can`, its VPSs can't join the network, and their **Network** tab says why.

**From the agent of 2026-12-25 on** ([0046](decisions/0046-agent-sandboxes.md)): agent sandboxes. The machine also needs the lab tools built with it (their `labguest`): `meshly join` fetches them when it sets up a lab machine; on a machine set up before, replace `labs-tools/` in the agent's state folder from the new `labs-linux-ARCH.tar.gz` (check its SHA256SUMS), then restart the agent. Lab sessions keep working with the old tools; only sandboxes need the new ones. The same agent and tools give sandboxes the internet once the machine's owner allows it ([0049](decisions/0049-sandbox-internet.md)): `sudo meshly labs internet on`.

**From the agent of 2026-12-26 on** ([0051](decisions/0051-vps-fence-keeper.md), [incident](incidents/2026-12-25-new-vps-disks-damaged-at-birth.md)):

- **A second process, the fence keeper** (`agent -vps-fence`). Under systemd, as root, it runs in its own scope, `Meshly VPS fence keeper`, so stopping the agent doesn't stop it. It runs while the machine has VPSs. Once the agent hasn't heard from the control plane for 60 s (it stopped, hung, or lost its connection), the keeper pauses the machine's VPSs, then stops itself. The agent resumes them, and starts the keeper again, once the control plane answers. So a VPS now pauses a minute after its agent is stopped on purpose (`systemctl stop`, quitting the desktop app), where it used to run on. To see it: `pgrep -fa -- -vps-fence`. The agent touches `vps-fence.beat` in its state folder after each answer.
- **Disks are checked before they open.** `e2fsck` runs on a VPS's disk at its start when its filesystem recorded an error, and once for each disk an older agent made (no `checked` file in its folder in the store). A VPS running through the upgrade is checked at its next start, not before. Most checks take seconds. A disk e2fsck can't mend doesn't start: restore a copy.
- **The VPS store gives its free room back** to the machine's disk, when the store is an XFS file (as on WSL): `fstrim` a minute after a disk is deleted, 15 minutes after the agent starts, then every day. Its log says `the VPS store gave … MB back`.

**From the agent of 2026-12-27 on** ([0054](decisions/0054-vps-moves-after-the-move-test.md)). The control plane and the agents can be updated in either order.

- **Planned moves copy first** to a machine whose agent lists `precopy` in `vps_can`. While it copies, that machine's VPS store holds a folder `<id>.pre` the size of the VPS's disk, counted against its room. Its log says `copy N is here ahead of its move`, and the VPS's page says how far it is. A folder whose move is off goes within 10 minutes (`…, fetched ahead of a move that is off, is deleted`). Moves to machines with older agents work as before.
- **A restore keeps its progress** beside the disk it makes: `restore.json` and `restore-map.json` in the VPS's folder in the store. A restore that stops (a dropped link, a restart) goes on from them; they go once the disk is whole. To make one start from nothing, delete the two files.
- **A VPS that can't start moves.** One that has failed for 10 minutes on an online machine, which saved nothing of it, is moved from its copy (at most 3 times in a row). Its activity says `couldn't start it`.
- **The hub keeps less.** A write-log batch a newer copy holds is deleted 30 minutes later, not 6 hours, so the copies bucket (`VPS_COPIES`) shrinks for VPSs that write a lot. Packs keep their 6 hours.
- **Disk devices have new names**, `meshly-vps:<id>@<8 hex digits>` in `/sys/block/nbdN/backend`. Disks attached by an older agent keep the old name, `meshly-vps:<id>`, until they are next attached; both are found.

## Set up from scratch

The scripts are in [`scripts/ops/`](../scripts/ops/). Upload what each needs to `~/cc-upload`, then run it with `sudo`. They are safe to run again.

| Script | What it does |
|---|---|
| `vl-setup.sh` | VictoriaLogs, its service, and `VL_URL` |
| `registry-setup.sh` (with `registry.yml`, `meshlycloud-registry.conf`) | The registry, its nginx block, `REGISTRY_URL` and `REGISTRY_HOST` |
| `piko-timeouts.sh` | Piko's request timeouts ([why](decisions/0011-piko-timeouts.md)) |
| `builder-setup.sh` (with `origin.pem`, `agent-linux-amd64`, `join-builder.sh`) | Prepares the builder: private route to the registry, certificate trust, agent |
| `join-builder.sh` | Joins the builder with a key from Admin > Builders. Reads the key without showing it |
| `cd-setup.sh` (with `meshly-deploy.sh`) | [Automatic deploys](#automatic-deploys): `meshly-deploy`, its timer, and the GitHub token |
| `backup-setup.sh` (with `meshly-backup.sh`) | [Backups](#backups): `meshly-backup`, its timer, and the bucket's login |

The builder also needs Docker, Railpack and a `buildkit` container; `meshly join --builder` checks for them. It also registers QEMU (`tonistiigi/binfmt`, pinned by digest), and the agent's service registers it again at each start, since the kernel forgets it at boot: with it, every app is built for x86 and ARM, so apps built from source can run on Macs too. An ARM build takes longer (QEMU runs it) and gets until 20 minutes after the build started; if it fails, the app gets its x86 build alone. Generate `SECRETS_KEY` once with `openssl rand -base64 32` and add it to `meshly.env`.

## The builder

Start it for a build or a test, and stop it afterwards:

```bash
ID=$(aws ec2 describe-instances --filters Name=tag:Name,Values=meshly-builder --query 'Reservations[].Instances[].InstanceId' --output text)
aws ec2 start-instances --instance-ids "$ID"
```

```bash
ID=$(aws ec2 describe-instances --filters Name=tag:Name,Values=meshly-builder --query 'Reservations[].Instances[].InstanceId' --output text)
aws ec2 stop-instances --instance-ids "$ID"
```

While it is stopped, builds wait in the queue. Its agent only dials out, so the changing IP doesn't matter. In Git Bash, set `MSYS_NO_PATHCONV=1` if an AWS CLI argument contains `/dev/`.

## Gateways

Gateways ([0044](decisions/0044-vps-network-through-gateways.md)) carry VPSs' private network, their fixed outgoing address and their own public addresses. Until one runs, each VPS's **Network** tab says the private network isn't set up, and nothing changes for anyone. Add each gateway to [What runs where](#what-runs-where) once it exists.

### Before strangers use one

1. **Measure:** a week of ping, loss and speed tests from volunteers on several internet companies (PTCL, StormFiber, Nayatel, Jazz, Zong) to the candidate sites. Check that UDP gets out of their homes: WireGuard uses UDP port 51820.
2. **The PTA question:** whether Pakistan's regulator treats a tunnel from a home to a foreign gateway as a VPN that must be registered. Ask a lawyer.
3. **Choose a host with flat-rate traffic.** Every byte of a VPS that sends its traffic through Meshly crosses the gateway twice. On AWS each of those bytes is billed, about ten times the flat-rate price (the research's estimate). A gateway on AWS is fine for a test.

### Add one

1. **Rent a small Linux server** with a fixed public IPv4 address and nothing else on it: the gateway keeps its own firewall.
   - **System:** Ubuntu 24.04 or Debian 12, x86-64 or ARM.
   - **Size:** 1 vCPU and 1 GB are plenty to start.
2. **Open its ports** in the provider's firewall (on AWS, the security group):
   - UDP 51820 from anywhere, for the tunnels;
   - TCP 443 from anywhere, for sandboxes' connections through it ([0064](decisions/0064-sandbox-fixed-outgoing-address.md));
   - SSH from your own address;
   - if it will give VPSs public addresses: **all TCP, all UDP and all ICMP from anywhere**. Visits to a VPS's address can come on any port, and the provider's firewall sees them before the gateway does. Leave this out and those visits never arrive.
3. **Name it, if you want to.** The address VPSs reach is its IP, or a name that points at it. A name must be **DNS only**: Cloudflare's proxy doesn't carry UDP.
4. **Add it in the dashboard:** **Admin → Gateways → Add a gateway**. Give its name, where it is, and its address. Copy the install command it shows. The command holds the gateway's token, and the token is shown only then (**New token** makes another).
5. **Run the command on the server.** It needs sudo, and works from any folder (it saves the installer in `/tmp`). It:
   - installs `wireguard-tools` and `nftables`, and checks that the kernel has WireGuard;
   - downloads `meshly-gateway` from the control plane (`/download/meshly-gateway-amd64` or `-arm64`);
   - saves the token in `/etc/meshly-gateway/gateway.env` (root only);
   - makes `/etc/wireguard/meshly`, where the gateway writes the file `wg` reads. Ubuntu's AppArmor lets `wg` read files only under `/etc/wireguard`;
   - turns on forwarding;
   - keeps the journal for 90 days (at most 2 GB) for abuse reports;
   - lets UDP 51820 through ufw if ufw is on;
   - starts `meshly-gateway.service`.
6. **Check it is online.** Within a minute it shows **Online** in **Admin → Gateways**.

### Ports of its address, and the SSH door

Since [0071](decisions/0071-shared-doors-instead-of-an-address-each.md), VPSs need no address of their own. The internet reaches them through shared doors:

- **Ports of the gateway's address.** An owner opens one of their VPS's ports on its **Networking** tab, and Meshly gives it a port of the gateway's own address, from 20000 to 32767. It is **off until you turn it on**, so nobody opens a port that can't work yet. To turn it on:
  1. Open that range to the gateway in the provider's firewall (on AWS, its security group): **TCP and UDP 20000-32767 from anywhere**.
  2. Update the gateway's binary to one that knows forwards (the install command downloads the newest from the control plane), and check it is **Online**.
  3. Add `VPS_FORWARDS=on` to `/etc/meshly/meshly.env` and restart `meshly-cp`. The **Ports from the internet** card then shows on each VPS's Networking tab.
- **The SSH door** on the main server: `ssh -J ssh.meshlycloud.com:2222 root@myvps`. To turn it on:
  1. Add `SSH_DOOR=:2222` and `SSH_DOOR_HOST=ssh.meshlycloud.com:2222` to `/etc/meshly/meshly.env`.
  2. Point `ssh.meshlycloud.com` at the main server, **DNS only** (Cloudflare's proxy doesn't carry SSH).
  3. Open **TCP 2222** in the main server's security group.
  4. Restart `meshly-cp`. Its log says `ssh door listening on :2222`.

  The door's host key comes from `SECRETS_KEY`: it stays the same across restarts, and changes only if that key does.
- **No new public addresses.** `VPS_PUBLIC_IPS` is how many one person may hold; it is 0 unless set. Addresses already given stay until their owners give them back. To offer them again, as a paid extra say, set it (2 was the old number) and restart `meshly-cp`.

### Public addresses for VPSs

- **Buy them from the gateway's own provider,** and add each one under its gateway in **Admin → Gateways**. Each person can give two of their VPSs one each, and move one between their VPSs. Every port of a VPS with its own address is open to the internet until its owner turns on its firewall (its **Security** tab, [0045](decisions/0045-vps-console-and-firewall.md)); the gateway then lets in only what its rules allow. Mail out on port 25 is never allowed.
- **Addresses the provider routes to the server** (for example Hetzner's Floating IPs): leave **Its address on the server** empty. The gateway puts the address on its interface.
- **Addresses the provider translates**, which is how AWS's Elastic IPs work:
  1. Give the gateway's network interface a second private IP.
  2. Associate the Elastic IP with that private IP.
  3. In Meshly, enter the private IP as **Its address on the server**. The gateway puts that one on its interface.
- **AWS's limits:**
  - **Private IPs per network interface** depend on the instance type. A t3.micro has 2 (its own and one more), so it can give only **one** VPS an address. A t3.medium gives 5, a t3.large 11. Change the type while the instance is stopped; its Elastic IPs stay.
  - **Elastic IPs:** 5 per region at first. Ask for more in **Service Quotas → Amazon EC2 → EC2-VPC Elastic IPs**.
- **The gateway's own address** can't be given to a VPS: every VPS whose traffic goes through the gateway shares it.
- **Removing an address** takes it back from its VPS at once.

### Whose traffic must go through one

`VPS_EGRESS` in the main server's `meshly.env` (restart `meshly-cp` after changing it):

- `optin` (the default): only VPSs whose owner chose **Meshly's internet** on their **Network** tab, and VPSs with an address of their own.
- `community`: every community VPS, so a stranger's VPS never uses a volunteer's home address. Organizations' VPSs still choose.
- `all`: every VPS.

It applies only once a gateway runs. A forced VPS joins the network by itself.

### An abuse report

A complaint names an address, a time and often a port.

- **A VPS's own public address:** use **Admin → Gateways → Who had an address**, with the address and the time. It gives the VPS and its owner.
- **The gateway's own address** (shared): on the gateway, find the connection in the log. Match the complaint's destination (`DST=`) and port (`DPT=`); `SRC=` is the VPS's private address. Then look that address up in **Who had an address**.

  ```bash
  sudo journalctl -k -g 'meshly-out' --since '2026-12-11 14:00' --until '2026-12-11 14:10'
  ```

- **A sandbox** with a fixed address ([0064](decisions/0064-sandbox-fixed-outgoing-address.md)) also leaves from the gateway's own address. Its connections are in the gateway's own log, with the sandbox and its owner:

  ```bash
  sudo journalctl -u meshly-gateway -g 'meshly-out: sandbox' --since '2026-12-30 14:00' --until '2026-12-30 14:10'
  ```

- **To stop it:** take its public address back, and tell its owner. A cut-off button isn't built yet. A sandbox: its owner ends it, or taking its machine's trust away (the machines card on the **Sandboxes** page) ends the sandboxes there. An ended sandbox's token stops working within a sync. A button that ends one sandbox for the admin isn't built yet.

### Update one

Run the installer again without a token. It keeps the saved token and installs the newest build:

```bash
curl -fsSL https://meshlycloud.com/install-gateway.sh -o /tmp/install-gateway.sh && sudo bash /tmp/install-gateway.sh
```

Tunnels stay up while it restarts: what it did stays in place.

A gateway installed before 2026-12-17 wrote `wg.conf` in `/var/lib/meshly-gateway`, where Ubuntu's AppArmor stops `wg` reading it (`fopen: Permission denied` on its card). Updating fixes it, and you can take away the rule added by hand for it: `sudo rm /etc/apparmor.d/local/wg && sudo apparmor_parser -r /etc/apparmor.d/wg`.

### When something is wrong

| Look at | With |
|---|---|
| Its log: each state it applied, and how many VPSs | `sudo journalctl -u meshly-gateway -f` |
| Its tunnels, and when each VPS was last heard | `sudo wg show mgw0` |
| Its rules, each VPS's firewall a `wall_…` chain | `sudo nft list table inet meshly_gw` |
| The public addresses in place | `ip -4 addr show` |

A VPS that doesn't connect: its **Network** tab says why (its machine lacks `wireguard-tools`, or the tunnel's error). On its machine, `sudo nsenter --net=/proc/$(sudo podman inspect -f '{{.State.Pid}}' fyp-vps-ID)/ns/net wg show meshly0` shows its side. A handshake that never comes means UDP to port 51820 doesn't get out of that home.

### Remove one

**Admin → Gateways**, then the bin icon.

- **Its networks** move to another gateway, if there is one. Their VPSs keep their private addresses and connect again within a minute.
- **Its public addresses** are taken back from their VPSs.
- **Then switch the server off:** its token no longer works.

## Prepare a 1 GB Oracle Linux 9 machine

The image's defaults can hang a 1 GB machine ([incident](incidents/2026-11-07-amd-2-hung-on-first-boot.md)). Before anything else:

```bash
sudo systemctl stop dnf-makecache.timer dnf-makecache.service
sudo systemctl disable --now kdump dnf-makecache.timer
sudo grubby --update-kernel=ALL --remove-args=crashkernel
sudo sed -i "s/ *crashkernel=[^ \"]*//" /etc/default/grub
sudo systemctl reboot
```

Install Podman with its memory capped, and only the two repositories it needs:

```bash
sudo systemctl stop oracle-cloud-agent
sudo systemd-run --unit=podman-install -p MemoryMax=650M -p MemorySwapMax=2G -p Nice=10 -p IOSchedulingClass=idle dnf install -y --disablerepo="*" --enablerepo=ol9_baseos_latest,ol9_appstream --setopt=install_weak_deps=False podman
```

Join with `meshly join`, then add `-reserve-mem 200` to the agent's service: the default 512 MB reserve leaves nothing for apps on 1 GB. Oracle's agent (about 200 MB) and PCP (about 100 MB) are disabled on `meshly-amd-2` to make room; `meshly-amd-1` still runs them.

## Billing and payments

Credits, the stop at zero, storage and payments ([0052](decisions/0052-real-billing.md)). Set these in `/etc/meshly/meshly.env` and restart the control plane:

| Setting | What it does | Default |
|---|---|---|
| `BILLING_PACKS` | What people can buy: `USD 5=5000,USD 10=10000` (a price, and the credits it buys) | empty: nobody can buy |
| `POLAR_ACCESS_TOKEN`, `POLAR_WEBHOOK_SECRET`, `POLAR_PRODUCTS` | Paying by card, through [Polar](https://polar.sh): written by `polar-setup` (below). The first two are secrets | empty: no cards |
| `BILLING_BANK` | The account for bank transfers, Raast and wallets, as people should see it, lines between `\|`: `Meezan Bank\|Title: Meshly\|IBAN: PK00 MEZN 0000 0000 0000 0000\|Raast ID: 0300 0000000` | empty: no bank transfers |
| `BILLING_SELLER` | Who sells, on receipts | Meshly |
| `BILLING_GRACE` | How long a person may stay at zero before apps pause and VPSs power off; sandboxes end at once | `1h` |
| `BILLING_DISK_RATE` | Credits an hour per GB of a VPS's disk, on or off | `0.088` |
| `BILLING_SNAPSHOT_RATE` | Credits an hour per GB a snapshot holds | `0.055` |
| `BILLING_IP_RATE` | Credits an hour for a public address given to a VPS | `4` |

**A credit is worth what a pack sells it for.** The rates are set for 1,000 credits to the dollar, so price packs near that: `USD 10=10000`. At that price an app unit costs about 0.9 cents an hour, and a VPS unit 0.2. An address at 4 credits an hour brings in about $2.90 a month; raise `BILLING_IP_RATE` when one costs you more. A rate or a pack set in `meshly.env` wins over the default, so when the defaults change, check that file too.

**Confirming a payment.** Someone picks a pack and pays by transfer with its `MSH-…` reference; when they press **I've sent it**, every platform admin gets an email. Find the money in the bank account, then open **Admin, Payments** and press **Confirm** on the payment with that reference. They get the credits and an emailed receipt (`R-000001` onwards), and anything stopped for want of credits starts again within a minute. Money that came after the payment expired (14 days) or was cancelled can still be confirmed. **Refund** takes the credits back with a note they see; send the money back yourself.

**Paying by card.** Polar is the seller of record: people pay on its page, and it adds the tax, sends its own receipt and pays you out. To switch it on:

1. In Polar, **Settings, Access Tokens**, create a token with the scopes `products:write`, `webhooks:write` and `checkouts:write`. Never paste it into a chat or a file in a repository.
2. On the main server, run this and paste the token when it asks (it doesn't show):

   ```bash
   sudo bash -c 'read -rsp "Polar access token: " t; echo; printf "%s\n" "$t" | /opt/meshly/bin/controlplane polar-setup' && sudo systemctl restart meshly-cp
   ```

   It makes a product for each pack ($5, $10, $25 and $50, at 1,000 credits to the dollar) and the webhook at `PUBLIC_URL/api/v1/payments/webhook/polar`, opens a payment page for each pack to check its price, and writes the settings with `BILLING_PACKS` into `meshly.env` (the old file stays beside it). If something fails it says what, and changes no setting.
3. In Polar, **Finance, Account**, finish the checklist (identity, payout account, website, support email) and press **Submit for review**. Nobody can pay until it is approved; the first answer usually takes minutes, and a refusal can be appealed.
4. Open a pack from the Credits page to see Polar's page, and stop there: Polar forbids test purchases with a real card, and may block the account for one. Try a whole purchase in its sandbox instead (below). When the first real one comes, its credits should arrive within seconds. If they don't, look at the webhook's deliveries in Polar, **Settings, Webhooks**: a `403` comes from Cloudflare (its Bot Fight Mode blocks webhooks), a `401` means the secret is an old one, so run the command again. Then press **Redeliver** there.
5. The server itself only needs `checkouts:write` from then on, so you can take the other two scopes off the token.

To sell other packs, run it again with `-packs "USD 5=5000,USD 100=100000"`, with the other scopes back on. Don't change a product's price in Polar: the page then refuses to open, so nobody pays a price they weren't shown.

**What counts as paid** is only Polar's signed webhook for the whole price. The credits come once, however often it is told. An order for less or in another currency gives none and emails the admins. **Refund in Polar**, not here: when the whole order is refunded, by you or by Polar ahead of a chargeback, the credits go back by themselves. A part refund takes none back. A chargeback someone wins against you without a refund doesn't either: take those back under **Giving credits**.

**Trying it without money.** `-api https://sandbox-api.polar.sh` with a token made in Polar's sandbox takes test cards. Use it on a development server only: the credits it gives are real there.

**Giving credits.** **Admin, People, Credits** gives a person credits or takes some back (a negative number), with a reason they see.

**What to watch.** The control plane logs `billing:` lines when someone runs out, when things stop and start again, and `billing: …kept balance was … mended from the ledger` if the balance table and the ledger ever disagree (nothing stops that round). `meter: N lease(s) not billed this round` means some leases' bills failed; they are billed in a later round.

**Test it by hand** on a dev stack: set `BILLING_PACKS` and `BILLING_BANK`, sign up a second account, buy a pack, confirm it as the admin, then take its credits back (**Credits**, a negative number) while it runs an app: the bar says credits are out, an hour later (or `BILLING_GRACE=2m`) the app shows **paused**, and giving credits back starts it again.

## What must survive

| On the main server | If lost |
|---|---|
| Postgres: accounts, organizations, apps, sealed secrets | Everything is gone |
| `/etc/meshly/meshly.env` | Secrets unreadable, agents can't connect |
| `/var/lib/meshly-registry` | Apps built from source can't be pulled on new machines until rebuilt |
| Certificates in `/etc/nginx/meshlycloud/` and `/etc/letsencrypt` | HTTPS down until replaced |
| VictoriaMetrics and VictoriaLogs data | History only |

**Automatic backups are off until someone runs the setup below** (none ran on 2026-11-08). Until then, take an EBS snapshot before any risky change. Automatic deploys dump the database before each deploy, but those dumps sit on the same disk, so they don't protect against losing the server.

## Backups

Every 6 hours, [`meshly-backup`](../scripts/ops/meshly-backup.sh) sends one encrypted file to an S3-style bucket: the database, `/etc/meshly`, and nginx's and Let's Encrypt's files ([0073](decisions/0073-off-server-backups.md)). App images aren't in it: build the apps again.

### Turn them on

1. **A key, on your own computer,** never on the server. It asks for a passphrase. Two people should each keep `backup-key.pem` and the passphrase:

   ```bash
   bash scripts/ops/restore.sh keygen ~/meshly-backup-key
   ```

2. **A bucket,** private and used for nothing else, outside the main server's AWS account. **Cloudflare R2** is free up to 10 GB for the whole Cloudflare account, and bills what is over rather than stopping. Set, on the bucket:
   - **a lock rule** of 7 days on the prefix `live/`: until then nobody holding the server's login can delete or overwrite a backup. R2 has no login that can only upload, so without this rule someone who takes the server can delete them all;
   - **a lifecycle rule** that deletes objects under `live/` after 15 days;
   - a token with **Object Read & Write** on this bucket only.

   On AWS S3 instead: an IAM user allowed only `s3:PutObject` on `arn:aws:s3:::BUCKET/live/*`, versioning, the same lifecycle rule for files and old versions, and `BACKUP_MAX_MB=0`, as that login can't delete.
3. **On the main server,** with `meshly-backup.sh`, `backup-setup.sh` and `backup-cert.pem` in one folder:

   ```bash
   sudo bash backup-setup.sh
   ```

   It asks for the bucket and the login, makes a first backup, and turns the timer on only if that worked. The monitor's address is optional: a service that alerts when it isn't asked for 7 hours, such as healthchecks.io.
4. **Test that first backup** (below). Until one has restored, there are no backups.

**It stays inside R2's free plan** (10 GB stored, 1 million writes and 10 million reads a month; deletes and downloads are free). R2 bills what is over instead of refusing it, so the script keeps to it:

| Limit | How |
|---|---|
| Storage | At most 9 GB (`BACKUP_MAX_MB=9000` in `/etc/meshly/backup.env`). When a new backup wouldn't fit, the oldest are deleted first. The last 7 days are locked and never deleted |
| Writes | At most 250 uploads in 31 days, failed ones included: under 1 million writes even at the biggest size. Usual: 124 |
| Reads | None: it never lists or reads the bucket |

At 6 hours apart, the locked 7 days leave room for about 320 MB a backup. Bigger ones are uploaded less often, and the log says so. Once they are more than 13 hours apart, `status` fails: then raise the limit and pay for the rest, or accept fewer. The limits count only this script: anything else in the same Cloudflare account shares the free plan.

`sudo meshly-backup status` says when the last one worked, and fails if that is over 13 hours ago. `journalctl -u meshly-backup` has each run.

### Test one, every month

On your own computer, with OpenSSL 3 or later and PostgreSQL 16 or later installed. Download a file from the bucket with a login that can read it, then:

```bash
bash scripts/ops/restore.sh test meshly-….tar.cms ~/meshly-backup-key/backup-key.pem
```

On a Mac, `openssl` is often LibreSSL, which can't open a backup, and PostgreSQL's programs aren't there. Install both and put them first, in the same terminal:

```bash
brew install openssl@3 postgresql@17
export PATH="$(brew --prefix openssl@3)/bin:$(brew --prefix postgresql@17)/bin:$PATH"
```

It restores into a PostgreSQL of its own, prints how many users, organizations, machines and apps came back, and deletes it all. Compare the numbers with the admin pages.

### After losing the server

Rehearsed on 2027-01-01 on a test machine, with PostgreSQL 17 and a stand-in bucket: the scripts made a key, uploaded a backup and turned the timer on; then the database and the settings were deleted, the steps below put them back, and a person could log in again. Not yet rehearsed with the real bucket, a new AWS server, nginx and DNS.

1. Set up a new one ([Set up from scratch](#set-up-from-scratch)), and leave `meshly-cp` stopped.
2. On your own computer: `bash scripts/ops/restore.sh open FILE KEY opened`. That folder holds the live secrets: copy it to the new server over SSH, and delete it in both places afterwards.
3. On the new server, from that folder, put the files back, then the database into an empty `cc` owned by the role `cc`:

   ```bash
   sudo tar -C / -xpf files.tar
   sudo cat db.dump | sudo -u postgres pg_restore --exit-on-error -d cc
   sudo systemctl restart nginx && sudo systemctl start meshly-cp
   ```

4. Point the DNS records at the new server.

## Local development

See the README's "Run it locally". `scripts/dev-up.sh` must only ever remove the local machines' containers ([incident](incidents/2026-11-01-dev-script-removed-real-containers.md)). Never commit `dist/`.

## Before ARM Linux servers join

`install.sh` downloads `meshly-linux-arm64` on an ARM server, so release a bundle that holds it (`ccloud-linux-arm64`, from meshly-agent's `scripts/package-provider.sh`) before, or together with, the control plane that serves this `install.sh`. Then `curl -sI https://meshlycloud.com/download/meshly-linux-arm64 | head -1` should show 200. Until it does, an ARM server's install stops at that download with a 404; x86-64 servers are not affected.

## Renaming the CLI's files

The CLI is `meshly` since 2026-11-23 ([0033](decisions/0033-the-cli-is-called-meshly.md)). Its release files are still called `ccloud-linux-amd64` and so on, because the `meshly-deploy` installed on the main server (`/opt/meshly/bin/meshly-deploy`) refuses a bundle with any other name. The control plane hands each file out under both names, so `meshly-linux-amd64` already works. To finish the rename:

1. Install the new `scripts/ops/meshly-deploy.sh` on the main server, which takes either name: `sudo install -m 755 meshly-deploy.sh /opt/meshly/bin/meshly-deploy`, then `sudo meshly-deploy check --dry-run`.
2. Then, in a later change, let `scripts/package-provider.sh` write `meshly-*` instead of `ccloud-*`.
3. Once that is live, remove the old `ccloud-*` files from `/opt/meshly/download`: a request for an old name then finds the new file. (While both are there, each name gets its own file, so an old one would be handed out stale.)

Servers that joined before the rename keep their agent as `ccloud-agent` (`/etc/ccloud`, `/var/lib/ccloud-agent`), and `meshly status`, `limits`, `pause`, `leave` and `logs` manage it there. Moving one to the new names means `meshly leave` and joining again, which makes it a new machine. Not worth it for the servers we run now.
