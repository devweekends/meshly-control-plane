# 0058. An alert when learners' labs can't start

Status: Accepted · 2026-12-28 · Code: `internal/cp/labsalert.go` · Incident: [Edorax labs down](../incidents/2026-12-27-edorax-labs-down-no-lab-machine-online.md)

## Problem

On 2026-12-27 Edorax's labs failed for learners for hours with "no lab machine has room for it right now". No community lab machine was online. Nobody on the team knew until Zeeshan tried a lab himself. Labs run on volunteers' laptops, which sleep, restart and go offline, so this will happen again. The team has to hear about it before learners do.

## What others do

- **Prometheus alerting rules** have a `for` duration: a condition must hold that long before the alert fires, so a blip doesn't page anyone. **Alertmanager** then repeats a firing alert every `repeat_interval` (4 hours by default) and, with `send_resolved`, says when it's over.
- **Grafana alerting** has the same shape: a pending period, a repeat interval, and a resolved message.
- **PagerDuty** and **Opsgenie** de-duplicate: one incident per problem, however often it's seen, until it resolves.
- **Uptime Kuma**, **Better Stack** and others send to Slack through an incoming webhook, and to email.

## Options

1. **An alert in the control plane,** which already knows every lab machine, posting to Slack and emailing platform admins.
2. **An outside monitor** (Uptime Kuma, Better Stack) checking a health address. More to run, and it sees only what the address says.
3. **The admin Labs page alone** (already says "bad" when no machine is online). Nobody looks at a page when nothing tells them to.

## Decision

Option 1, with these choices (decided 2026-12-28):

- **What counts:** community lab machines, the ones Edorax's sessions can use: labs on, online, checked in, in no organization. The same rule as `labMachineWithRoom` places sessions by.
- **Down:** none for **5 minutes** in a row. **Low on room:** some online, but none with **1.5 GB** free (the kubernetes labs need 1536 MB).
- **Where:** a Slack channel through an incoming webhook (`LABS_ALERT_SLACK_WEBHOOK`), and an email to every platform admin through Resend.
- **How often:** once when it starts, **every hour** while it lasts, once when it changes (down to low, or back), and once when labs are back. A problem shorter than 5 minutes is never told, and neither is its end.
- **Kept in the database** (`alerts`): its state, since when, and what it last told, so a deploy or restart doesn't send an alert again or forget one that fired.
- Off on a server with no lab service key, or nowhere to send to.

## Consequences

- The team hears within about 6 minutes of the last lab machine going, and every hour until someone brings one back.
- Overnight that's a message an hour. If that's too noisy, the repeat is one constant (`labsAlertRepeat`).
- The webhook's address is a secret. It lives in `/etc/meshly/meshly.env` and is never logged.
- It tells; it doesn't fix. Keeping two lab machines online stays the team's job. The alert only makes sure someone knows when there are none.

## Changed on 2026-12-28: Slack only, 30 minutes, no "back"

The first day on meshlycloud.com sent 7 emails in about 3 hours (12:22 to 15:37 UTC): down, back, down, back, down, still down, back. Nothing was wrong with the check. Lab laptops dropped off and came back (sleep, restarts, Wi-Fi), each drop past 5 minutes was told, and each return was told at once. No Slack webhook was set, so all of it went to every admin's inbox.

What changed, as the team chose:

- **No email.** Alerts go only to a Slack channel for Meshly issues, through `LABS_ALERT_SLACK_WEBHOOK`. With no webhook the alert is off, which is how meshlycloud.com runs until the channel exists.
- **30 minutes**, not 5, before a problem is posted, so a laptop sleeping or restarting stays quiet.
- **No "back" message.** Labs coming back end the problem quietly (the log says `labs are back (not told)`), and the next problem is posted afresh, not as "Still". Hourly reminders while a problem lasts stay.

`TestLabsAlert` checks the 29- and 30-minute edges, the hourly reminder, low on room, that nothing is posted when labs are back, that a laptop dropping off for 25 minutes three times is never posted, and that a new outage after one is over is posted afresh.
