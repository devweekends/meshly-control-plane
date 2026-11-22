# 0030. The dashboard says what things cost and whether they can start, in plain words

Status: Accepted · 2026-11-22

## Problem

On 2026-11-22 we signed up as a new person on a local copy, and read the live site as the platform admin. What we found:

1. **A first deploy could fail without warning.** With no machine online, the form let you deploy, the pop-up said "hello is deploying", and only the app's page then said no machine was online. The Deployments page showed **Room for now: —** with no reason.
2. **Words from inside the system.** "Consumer" under every name. "Copy-hours", "Memory GB-hours", "The scheduler is looking…". The cost note read "1 unit a copy. A copy pays 1 credit a minute for every ¼ core or 256 MB it reserves, whichever needs more; a warm standby a quarter of that."
3. **The landing page promised more than people got.** "500 credits: enough for a small app to run for about 8 hours." The form picks Standby by default, which costs 75 credits an hour, so it is about 6 h 40 min. 8 hours holds only for Spot.
4. **Prices only after choosing.** The size and reliability cards showed no price.
5. **Two buttons for one thing.** **Import from GitHub** on the Deployments page, and **GitHub repository** inside **New deployment**, which opens the same import page.
6. **A wrong address showed the home page,** so a mistyped or old link looked as if it worked.
7. **Small faults.** A vertical scrollbar beside the tabs on an app's page (we measured it: the list was 41 px of content in a 40 px box). Stat hints cut off ("copies with an open tun…", "3 fails → res…"). The review step repeated the summary beside it line for line.
8. **Nothing said how long credits last.** The Credits page showed a balance and totals, but not what is spent now, nor when it runs out.

## Options

**Saying whether an app can start.**

| Option | Good | Problem |
|---|---|---|
| Say it on the app's page after creating it (what we had) | Nothing to build | The person learns after the fact, and the pop-up says the opposite |
| Refuse to create an app with no room | Never a waiting app | Machines join and leave all the time: the app would start a minute later. People would have to come back and try again |
| Say it in the form, before creating, and still allow it | The person decides, knowing | Needs each machine's free CPU and memory in the form |

For the last one, the form needs more than `fits` (how many of each named size fit in total), because every copy needs a machine of its own (the scheduler skips a machine that already runs one) and a custom size has no entry there. We added `free` to `GET /api/v1/pool`: each machine's free CPU and memory, with no name or owner.

**How long credits last.**

| Option | Good | Problem |
|---|---|---|
| Work it out in the browser from the apps' sizes and modes | No server change | Misses VPSs, and guesses: a standby that hasn't started yet costs nothing |
| Ask the server for the rates of the person's open leases | Exactly what the meter bills now, VPSs included | One more query per balance |

**When to warn.**

| Option | Good | Problem |
|---|---|---|
| Below a fixed balance (say 50 credits) | Simple | 50 credits is 50 minutes for one app, or 12 minutes for a large app with a standby |
| Under a time left at the current rate | Means the same for everyone | Changes as apps start and stop |

**Where to warn.** On the Credits page only, or on every page. Someone low on credits is rarely on the Credits page.

**One way into GitHub.** Keep **Import from GitHub** and drop the choice in the form, or the other way round. The form's choice must stay: the import page sends one app back to the form, already filled in, under that choice.

**The line under a person's name.** Their role, their email, or nothing. In the community cloud everyone both deploys and shares, so "Consumer" or "Provider" says nothing. The role still matters inside an organization.

## Decision

- **The form says whether the app can start**, on the size step and the review step, and still lets you create it. "It won't start yet" when no machine has room for one copy; a plain note when a standby or some active copies will wait for more machines. The pop-up says "is waiting for a machine with room" when nothing has room. The Deployments page says **None** and why.
- **Every size and reliability card shows its price** for the current choice ("75 credits / h"), and the cost is said in words: "60 an hour to serve, 15 for the warm standby. Your 500 credits last about 6 h 40 min."
- **`spend_per_hour` and `earn_per_hour`** in the balance (`/api/v1/me`, `/api/v1/credits`), from the open leases in the community cloud. The Credits page shows both, and how long the balance lasts at that rate, net of what the person's machines earn.
- **A bar on every page** when under **2 hours** are left at the current rate, or the balance is used up, with **Share a machine**. The sidebar balance turns amber.
- **One way in:** **New deployment**. The **Import from GitHub** button is gone; the form's **GitHub repository** choice opens the import page, as before.
- **The email under the name.** The Account page shows a role only inside an organization, and says when someone is the platform admin.
- **Usage in words:** Running time, CPU used (core-hours), Memory used (GB-hours).
- **Page not found** for an unknown address, signed in or not.
- The landing page says **about 6½ hours** with a warm standby.
- The tab list keeps its underline inside each tab and hides vertical overflow; stat hints wrap; the review step drops the summary beside it.

## Why

Each change answers what a new person asked themselves on the way through: will it start, what will it cost, how long will my credits last, where do I go for GitHub, what does this word mean. The numbers come from the platform itself, so they stay true when prices change: the cards use the same `perHour` the form already had, and the balance uses the meter's own rates.

Checked on 2026-11-22, locally, with one machine joined by a second test account:

- With no machine, the form said "It won't start yet" on both steps, and the Deployments page said "None · No machine is sharing right now".
- With the machine, a running small app with Standby (no second machine, so no standby yet) gave `spend_per_hour` 60, and the Credits page said "about 8 h 20 min left" for 500 credits.
- After lowering the test balance to 79.84, the bar said "Your credits run out in about 1 h 20 min", and the form said a second app would leave "about 35 min" (79.84 at 135 an hour).
- The tab list measured 40 px of content in 40 px. At phone width the bar, the tabs and the stats fit.
- `TestCommunityAndOrgClouds` checks the rates: 120 an hour spent by the consumer of a medium app, earned by its provider, and nothing inside an organization.

## What it costs

- One more query for every balance read: `/api/v1/me` every 15 seconds for each open dashboard, and once per person on the admin's People page.
- `GET /api/v1/pool` now shows each machine's free CPU and memory to everyone who can deploy in that cloud. No names or owners, but someone could watch one machine's numbers change.
- The time left is a guess at today's rate. It jumps when an app starts or stops, or when someone else's app lands on your machine.
- **Nothing happens at zero.** The warning says credits run out; apps keep running and the balance goes below zero. What should happen then (stop apps, pause them, give a grace period) is a separate decision, in the roadmap.
- An organization's people are still called "Consumers" on its pages: changing that word there is a larger rename, left for later.
