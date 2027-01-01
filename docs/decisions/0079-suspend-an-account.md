# 0079. Suspend an account

Status: Accepted · 2027-01-01

## Problem

The terms say we may suspend accounts that break them, but there was no way to. An admin could delete someone's apps one by one while that person made new ones.

## Decision

A platform admin suspends an account on **Admin > People**, with a reason (`internal/cp/suspend.go`). At once:
- **signed out everywhere**, and every way in is refused: password, Google and GitHub, resets, the desktop app, the CLI, API keys and SSH. Only someone with the right password or provider account learns that it is suspended, and why;
- **stopped:** apps pause, VPSs power off, job runs end and schedules skip, running sandboxes and the lab sessions they pay for end. In an organization too.

**Nothing is deleted**, except what a running sandbox hadn't saved. Paused sandboxes and volumes stay as they are. **Restore** starts the apps and VPSs again, but not those their owner had stopped. What was stopped is marked `held = suspended`, next to `credits` for the stop at zero ([0052](0052-real-billing.md)), so buying or getting credits doesn't undo it. Each billing round, once a minute, stops anything that came back meanwhile, such as an app whose build was under way.

An admin can't suspend themselves or another platform admin, so two admins can't lock each other out. Both actions are in the security log with the reason and who did it.

**Their machines stay in the pool.** Other people's apps run on them, and the machine may not be the problem. An admin can remove a machine on the Capacity page.

## Consequences

- Keeping a suspended person's disks costs them nothing and us a little: billing leaves them out.
- The person isn't emailed. They read the reason when they next sign in, with the address to write to (`MAIL_REPLY_TO`).

## Tests

`TestSuspend` and `TestSuspendedJobsSkip` in `internal/cp/accountsafety_test.go`.
