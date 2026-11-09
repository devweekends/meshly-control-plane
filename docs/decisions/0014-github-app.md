# 0014. Connect to GitHub through a GitHub App

Status: Accepted · 2026-11-09

## Problem

We only support public repositories, pasted by URL, and someone has to click Redeploy after every push. Our calls to GitHub are anonymous, so all users share 60 requests an hour from the control plane's one IP.

## Options

| | Personal token | OAuth app | GitHub App |
|---|---|---|---|
| Acts as | One person | The signed-in user | Itself, per installation |
| Repositories | Whatever the token is set to | With the `repo` scope, all of that user's private ones | Only the ones the user picked |
| Token lasts | Until it expires or is revoked | Usually until revoked | 1 hour |
| Requests | 5,000 an hour for that person | Per user | At least 5,000 an hour per installation |
| Push events | Set up per repository | Set up per repository | Built in |

An OAuth app can't be read-only: reading private repositories needs the `repo` scope, which also allows changing them. A shared read-only token on its own doesn't last either: 5,000 requests an hour shared by everyone, tied to one person's account.

## Decision

One GitHub App, registered on the `Taimoo-r` account on 2026-11-09, with read-only access to repository contents and Push events. Its callback is `https://meshlycloud.com/api/v1/github/callback` and its webhook `https://meshlycloud.com/api/v1/github/webhook`.

What matters is whether someone has connected GitHub, not how they logged in. A login only says who they are; we can't read their code until they pick repositories.

| | Not connected | Connected |
|---|---|---|
| We read with | The server's token (`GITHUB_TOKEN`), public repositories only | Their installation of the App |
| Allowance | 5,000 requests an hour, shared | At least 5,000 an hour each |
| They get | Public repositories, by pasting the URL | Their repository list, private repositories, deploy on push |

"Connect GitHub" is on the import page and works for email accounts. The App asks for the user's authorization during installation, so GitHub confirms who installed it before the installation is linked to their account. The server's token also keeps redeploys working for apps deployed before their owners connected.

For a build, the control plane exchanges the App's private key for a 1-hour token narrowed to that one repository, read-only. Only the builder gets it, never a community machine.

It can be installed only on our own account until the [Phase 0](../roadmap.md#phase-0-safe-for-strangers) fixes are done, then made public under Advanced in its settings. Previews will need permission to comment on pull requests and set commit statuses, which every installation has to approve.

## Why

Least privilege, short-lived tokens, a limit that grows with users, a repository picker, private repositories, and push events without any setup per repository.

## What it costs

- The App's private key can mint tokens for every installation, so it needs the same care as `SECRETS_KEY`.
- Every webhook's signature must be checked (`X-Hub-Signature-256`).
- The `installation_id` in the redirect can be forged, so GitHub must confirm who the user is before an installation is linked to their account.
- Results of looking at a repository are saved by commit and shown to whoever asks. For private code, access has to be checked first.
- An app on the community cloud runs on someone else's machine, and its owner can read the code in the image. Private repositories deployed there need the same warning as secrets.
- The App has to be registered by a person, and needs a public webhook address.
