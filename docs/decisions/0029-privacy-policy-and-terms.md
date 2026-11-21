# 0029. A privacy policy and terms in plain words, saying what really happens

Status: Accepted · 2026-11-21

## Problem

Google shows "Sign in to meshlycloud.com" instead of "Meshly" on its consent screen until it has verified the app's branding. That check needs a home page, a privacy policy and terms of service on our own domain. We had none, and strangers were already signing up, deploying apps and sharing machines.

## Options

| Option | Good | Problem |
|---|---|---|
| A template from a policy generator | Quick, sounds official | Says things that aren't true of us (analytics, payments, data sales), and leaves out what is: other members' machines run your apps |
| Our own, in plain words, describing what the code does | True, and readable by the people it is for | Every promise in it is one we must keep, and it must change when the platform does |
| Wait for a lawyer | Legally sound | No lawyer yet, and Google verification waits with it |

## Decision

- `/privacy` and `/terms` in the dashboard (`web/src/pages/legal.tsx`), public, linked from the landing page's footer and from sign-up ("By creating an account, you agree to…").
- The privacy policy states what is collected, from the account to cookies, and how long it is kept (log history 7 days, metrics 30 days, as set on the live server). It names the services we rely on. It says plainly that **the owner of a community machine could see an app's files, memory, traffic and the secrets it receives**, and that API keys with a host stay with us.
- The terms: 16 or older, what not to do (including crypto mining and looking into others' apps), the provider's duties, credits are not money, your content stays yours, no guarantees, limited liability.
- Contact: `support@meshlycloud.com`.

## Why

The disclosure that matters most here is unusual: people's code runs on strangers' laptops. A template would hide that. Writing what the code does keeps the pages honest and lets us check them against it.

## Checked

- Each claim was checked against the code or the live server on 2026-11-21:
  - the cookie lifetimes (`sessionTTL`, `signinTime`);
  - browser storage (`theme`, `cloud`, `userView`);
  - no analytics or tracking scripts in `web/`;
  - PBKDF2 password hashes, and secrets and GitHub tokens sealed;
  - VictoriaLogs `-retentionPeriod=7d` and VictoriaMetrics `30d` on the live server;
  - VPS copies in an S3 bucket;
  - the main server in Sydney (0012).
- Both pages were checked in a browser on the local stack: light, dark, and a 375-pixel phone with no sideways scrolling. So was the sign-up note.

## What it costs

- **`support@meshlycloud.com` must receive mail** before the pages go live: Cloudflare Email Routing to a team inbox. It didn't exist on 2026-11-21.
- Deleting an account or exporting data is by email, by hand, until there is a button.
- These pages must change in the same commit as anything that changes what we collect, keep or share. That includes new retention settings, a new outside service, analytics, and payments.
- No governing law or legal entity is named. A lawyer should look at both pages before Meshly takes payments or signs up people at scale.
- This is not legal advice. It is our best honest description.
