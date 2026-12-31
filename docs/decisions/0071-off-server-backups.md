# 0071. Off-server backups: encrypted on the server, opened only elsewhere, and tested by restoring

Status: Proposed · 2027-01-01 · Code: `scripts/ops/meshly-backup.sh`, `scripts/ops/backup-setup.sh`, `scripts/ops/restore.sh`

## Problem

The main server has no automatic backups. The dumps made before each deploy sit on the same disk. Losing the server, or that disk, would lose every account, app and credit, and `SECRETS_KEY`, without which stored secrets and VPS copies can't be opened.

## Options

1. **EBS snapshots.** Simple, and they hold everything. But they stay in the same AWS account, hold the secrets readable to whoever can use that account, and don't show that the database restores.
2. **Continuous archiving** (WAL-G, pgBackRest). Loses seconds instead of hours. More to run and understand on a 2 GB server. A good next step once payments grow.
3. **A dump every 6 hours, encrypted and sent to an S3-style bucket** (chosen).

## Decision

- **What:** the database, `/etc/meshly`, and nginx's and Let's Encrypt's files. Not the app images (they can be built again), nor metrics and logs (history only).
- **Encrypted to a certificate.** The server holds only the public half. The private key stays with people, off the server, so a stolen server or bucket opens no backup.
- **A login that can only upload.** Whoever takes the server can't read or delete backups. The bucket itself removes old ones, by a lifecycle rule. With versioning on, an overwritten backup keeps its earlier version.
- **A backup counts only when it restores.** `restore.sh test` restores one into a throw-away PostgreSQL on a person's own computer and checks it.
- **Silence is noticed.** After each success it asks a monitor's address, if one is set, so a server that is gone raises an alert too.

## What it costs

- **Up to 6 hours of changes are lost** with the server, payments included.
- **Losing the private key or its passphrase makes every backup useless.** Two people should each keep a copy.
- The restore test is run by a person, so it has to be on someone's list (monthly).
- For the moments a backup takes, its unencrypted files are in a root-only folder on the server's disk.
