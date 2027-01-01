# 0080. Delete your account, and download your data

Status: Accepted · 2027-01-01

## Problem

People could only ask for a copy of their data, or for their account to be deleted, by email, and then someone had to do it by hand in the database.

## Decision

Both are on the **Account** page (`internal/cp/accountdata.go`).

**Download your data** gives one JSON file: the account, sign-in methods, devices, security log, apps, jobs, domains, VPSs, SSH keys, machines, sandboxes with their templates, volumes and keys, payments, credits and requests. Secrets, keys and tokens are named, never included.

**Delete account** asks for the account's email, typed out, and its password if it has one. It removes apps, jobs, VPSs (a protected one too), sandboxes, templates, volumes and machines, and GitHub access, then the account. It can't be undone. Each step can run again, so if one fails the account stays and its owner tries again.

It is refused, with the reason, for:
- the platform's only admin, and an organization's only admin while others are in it;
- someone whose payment is still being checked;
- an account that pays for a learning platform's labs.

**What stays names nobody.** Credit, usage and lease rows stay under the account's random id, since other people's earnings add up with them. So do payments, for the books; the admin's list shows "Deleted account". The names of apps, jobs and VPSs stay with that history, without settings, secrets, logs or owner. A keyed hash of the email stays, so that one address gets the welcome credits once ([0078](0078-confirm-an-email-before-the-welcome-credits.md)). Everything else with the person's name, email or address is deleted, including their security log; one row says that an account was deleted.

**Backups** ([0073](0073-off-server-backups.md)) still have the account until they are replaced. They are encrypted and only opened to restore. After restoring one, delete again the accounts deleted since.

## Consequences

- What someone typed into an app's or machine's own name can stay in the history.
- Someone who is suspended can't sign in, so they can't delete their account themselves: they write to support.

## Tests

`TestDeleteAccount` puts the person's name and email in every kind of row, deletes the account, then searches **every table** of the database for them. A new table that keeps them fails it if the test fills that table: add new kinds of rows there. `TestDeleteAccountInAnOrganization` covers organizations.
