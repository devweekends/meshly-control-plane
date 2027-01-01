# 0075. A staging server from one command, at staging.meshlycloud.com

Status: Proposed · 2027-01-01 · Builds on [0070](0070-the-live-site-deploys-from-devweekends.md) (`dev` is staging) · Code: `scripts/ops/staging.sh`

## Problem

CI has bundled `dev` since 0070, but there is nowhere to run it. `cd-setup.sh` needs a server that already runs Meshly, and the live one was put together by hand, so nobody could make a second one from the repository.

## Options for the address

Apps are at `{name}.DOMAIN`, and Cloudflare's free certificate covers one level under `meshlycloud.com`.

1. **`staging.meshlycloud.com`, past Cloudflare's proxy, with certificates from Let's Encrypt** (chosen). Free, and the name says what it is.
2. The same name behind Cloudflare, with its Advanced Certificate Manager: about $10 a month.
3. A domain of its own, set up like the live one: a few dollars a year, and the closest copy. It also keeps staging's cookies apart from the live site's. The script takes any domain, so this stays open.

## Decision

- **`staging.sh` turns an empty Amazon Linux 2023 server into staging,** with the live server's services, versions and limits, then runs `go-live.sh` for `dev`.
- **Caddy is in front instead of nginx,** because it gets and renews certificates by itself. Its routes are the live nginx's.
- **A certificate only for an app or link that runs.** Let's Encrypt gives 50 new ones a week for all of `meshlycloud.com`, and strangers could use them up with made-up names.
- **New secrets, never the live server's,** and its own empty database. No copy of people's data.
- **It refuses** the live site's name, a server that runs something else, and DNS that isn't ready.

## What it costs

- A second server: roughly $20 to $25 a month for a t3.small with its disk and address (an estimate: check AWS's prices for the region).
- Staging doesn't test Cloudflare or nginx, so a change that depends on them still needs care.
- Its address is known, as it isn't behind Cloudflare.
- Builds from source, sign-in with Google and GitHub, and email are off until set up.

## Still open

**Dashboard changes don't pass through staging.** meshly-frontend has only `main`, which goes live ([0074](0074-the-dashboard-and-the-agent-go-live-by-themselves.md)). Giving it a `dev` too would put its builds on both branches here, and each release from `dev` to `main` could conflict in `internal/cp/ui`. Decide when the server exists.
