# Edorax labs were down: no lab machine online

2026-12-27 · Status: Fixed (a lab machine back the same night; an alert and update notices added the next day)

## What happened

Edorax's learners couldn't start any lab that needs a lab machine. Each create failed with "no lab machine has room for it right now". The machines weren't full: no community lab machine was online at all.

Zeeshan found it himself by trying a lab, and told the team in Slack at 2:14 PM (Pakistan time). Nothing had told anyone before that.

## Timeline

Times are as each source gave them.

- **2026-12-27, about 11:00:** m-amjad-HP, the last lab machine Edorax could use, went offline (Zeeshan's report).
- **2:14 PM:** Zeeshan reports labs down and asks each of us why our machines aren't helping:
  - Taimoor's HP EliteBook was online with 15 GB free, but shared only apps: labs had never been turned on there.
  - A machine called "Zain" had labs on, but was in the zainorgg organization, which Edorax's sessions don't use.
  - Zeeshan shared his own PC, but its Meshly app was from 18 November and had no labs switch.
- **Later that day:** Zeeshan's PC ran lab sessions, until it went offline at 18:45 UTC.
- **2026-12-28, 01:11 (Pakistan time):** labs on on the EliteBook; Edorax's sessions start there. Two failed on the first try (see below), the rest ran.
- **02:19:** after updating the EliteBook to v0.1.0, a lab from Edorax was ready on it in about 2 seconds.

## Cause

- **Labs run only on volunteers' machines,** and only on the ones whose owners turned labs on. There were few, and the last one went offline.
- **Nothing watched for that.** The admin Labs page said "bad", but nobody looks at a page when nothing tells them to.
- **Machines that could help didn't:** labs were off on one, one was in an organization, and one had an app too old to offer labs.
- **An old app had no way to know it was old.** Nothing Meshly shipped had a version before v0.1.0.

## Fix

- The EliteBook shares with labs, on v0.1.0, with 30 GB of disk for prepared labs.
- **The labs alert** ([0058](../decisions/0058-labs-alert.md)): Slack and email when no community lab machine is online for 5 minutes, or none has room for the larger labs; hourly while it lasts; and when labs are back.
- **Versions** ([0056](../decisions/0056-versions-for-the-agent-cli-and-app.md), [0057](../decisions/0057-machines-show-their-agent-version.md)): every build says its release, agents send it with each sync, and machines on an older release show "update to" for their owner and the admins.
- The team aims to keep two lab machines online, the EliteBook plugged in and set not to sleep, and a second as a backup.

## The two failures on the EliteBook

- **connection-check-dl:** building its image downloads about 77 MB and 56 MB, and the lab's own build script gives each download 40 seconds. On the EliteBook's home connection (0.6 to 0.9 MB/s) each needed about 90. That limit is in the lab's script on Edorax's side.
- **kubernetes-services-and-selectors:** the kernel killed Firecracker while it saved the lab's snapshot, because the template's container reached its own memory limit (3,328 MiB for a 1,536 MiB lab; the laptop had 25 GB free). Writing the snapshot fills the page cache, which counts against that limit. The retry worked. meshly-agent v0.1.1 gives the template more room while it snapshots.

## What we learned

- **Anything learners use needs an alert,** not only a page.
- **A pool of volunteers' laptops needs more than one member online,** and its members need telling when they're the last.
- **Every build needs a version,** and the server needs to know who runs an old one.
