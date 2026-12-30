# 0055. The security log: where people sign up and sign in from

Status: Accepted · 2026-12-27 · Builds on [0042](0042-vps-link-allow-lists.md) (visitors' real addresses) and [0043](0043-reset-a-forgotten-password.md) (limits on guessing passwords) · Code: `internal/cp/securitylog.go`, `internal/cp/throttle.go` (`trustedIP`), `internal/cp/registry.go` (`clientIP`), meshly-frontend's `src/pages/admin.tsx` (People)

## Problem

On 2026-12-27 the platform admin needed the address an account signed up from (2026-11-13) and Meshly had none:

- The `users` table has no address, and the control plane's log line for a sign-up names only the email.
- nginx's access log has every request's address, but logrotate keeps it about 14 days, so the sign-up was gone.
- The account had no machine, so there was no `machines.public_ip` either.

Looking into it showed two more holes:

- The live server never set `CLIENT_IP_HEADER` (step 4 of "Email and password resets" in [operations](../operations.md)). So `limitIP` (now `trustedIP`) returned nothing behind nginx, and the limits on guessing passwords counted per email only, never per address.
- `clientIP` believed the first `X-Forwarded-For` entry, which the sender writes, so a machine's `public_ip` could be anything its agent claimed.

## What others do

- OWASP's Logging Cheat Sheet: always log sign-in successes and failures, with the user's IP. Don't log what was typed as a username on a failure, because people type passwords there.
- Mastodon keeps `sign_up_ip` on each account and the addresses of sessions, cleared after `IP_RETENTION_PERIOD` (1 year by default). Discourse shows an account's registration and last address on its admin page.
- GitHub shows each person a security log of the last 90 days (enterprise audit logs: 180). Google shows 28 days of security activity and the last 10 addresses.
- Law: IP addresses are personal data under the GDPR (CJEU, Breyer, 2016), and security and fraud prevention are lawful reasons to keep them, for a period the service has to choose and justify. Pakistan's PECA 2016, section 32, has service providers keep traffic data for at least a year.
- Which address to believe: only one written by a proxy you run. Cloudflare's `CF-Connecting-IP` reaches nginx, nginx's `real_ip` module turns it into `$remote_addr`, and nginx passes that on in a header the visitor can't set. The leftmost `X-Forwarded-For` entry is the visitor's own text.

## Options

What to keep (the platform admin chose):

1. Only the sign-up address, as a column on `users`. Least data, but nothing when an existing account is taken over.
2. Sign-ups and every sign-in.
3. **As 2, plus failed sign-ins and changes to how an account is protected** (chosen): passwords set, changed and reset, reset requests, Google and GitHub connected and disconnected, admin and role changes.

How long: 90 days, **1 year** (chosen, Mastodon's default and PECA's minimum), or the sign-up address for the account's life.

Who sees it: **platform admins only** (chosen). Not each person their own (a later "Recent sign-ins" under Account could add it), and not organization admins, who are customers, not Meshly staff.

Where the address comes from: **nginx sets `X-Real-IP $remote_addr` and `CLIENT_IP_HEADER=X-Real-IP`** (chosen). Not believing `CF-Connecting-IP` in the control plane itself (anyone reaching the server around Cloudflare could write it), and not "the rightmost `X-Forwarded-For` entry", which breaks quietly when another proxy is put in front.

## Decision

- **One table, `security_events`:** when, the account (`user_id`), what (`kind`), how (`method`: password, google, github, desktop, cli), the app (`client`: web, desktop, cli), the address, the browser's user agent (at most 300 bytes) and a detail (such as "wrong password" or "by admin@…").
- **Failed sign-ins to an email with no account** keep only `emailKey(email)` (an HMAC), never the address someone typed.
- **Only an address the server is sure of:** `trustedIP`, which is the header the proxy vouches for (`CLIENT_IP_HEADER`), or the connection's own when nothing is in front. Behind a proxy that vouches for nothing, a row has no address rather than one the visitor made up.
- **The CLI's device sign-in** records the CLI's address from when it asked, with the browser that allowed it in the detail.
- **Rows older than a year are deleted.** Writing a row checks at most once an hour.
- **A row that can't be written never fails the request**; it is reported in the server's own log.
- **`clientIP`** (machines' `public_ip`, the device sign-in, the links' `X-Forwarded-For`) now prefers the trusted header too.
- **Platform admins read it** at `GET /api/v1/admin/security?user=&ip=&before=&limit=`. On the People page each person shows the address they signed up from and their last sign-in; Security log opens their rows, and an address opens everything from it (several accounts from one address).
- The privacy policy says what is kept, who sees it and for how long.

## Consequences

- **Accounts made before this have no sign-up row.** Their first sign-in after the update is the first row.
- **Until the server sets `CLIENT_IP_HEADER`, rows have no address.** Setting it also turns on the per-address guessing limits and the VPS link allow-lists ([0042](0042-vps-link-allow-lists.md)). Steps: [operations](../operations.md#visitors-addresses-and-the-security-log).
- **A sign-up also signs in, but writes only the sign-up row.** "Last sign-in" stays empty until the person signs in again.
- **Not in it yet:**
  - Throttled tries: the limits already bound them, and writing each would let a flood fill the table.
  - Sign-outs and API tokens.
  - A person's own view of their sign-ins.
  - Alerts, such as many accounts from one address or a sign-in from a new country.
  - Where an address is (GeoIP).
