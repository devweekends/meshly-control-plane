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
| We read with | The server's token (`GITHUB_TOKEN`), public repositories only | Private repositories: their installation of the App. Public ones: the server's token, since a look takes about three requests |
| Allowance | 5,000 requests an hour, shared | At least 5,000 an hour each, for private repositories |
| They get | Public repositories, by pasting the URL | Their repository list, private repositories, deploy on push |

"Connect GitHub" is on the import page and works for email accounts. The server's token also keeps redeploys working for apps deployed before their owners connected.

### How it works (built 2026-11-09)

- **Connecting** is GitHub's sign-in flow with a signed `state` tied to the signed-in person, and PKCE. Someone can't send you a link that connects their GitHub to your account.
- **The end of an install** brings a `code` with no `state` of ours, because GitHub adds that step itself. That code could be anyone's, so we drop it and run the checked flow, which GitHub answers without asking again.
- **We store only their token**, sealed like a secret, and renew it when it ends (8 hours). A refresh token works once, so the row stays locked while it is spent.
- **Someone connects once.** A refresh token lasts six months and spending one brings a new one, so a background job replaces any within 30 days of ending. A connection ends only if they disconnect or take back the permission on GitHub. The App's own access to a repository doesn't depend on any of this: it lasts until the App is uninstalled.
- **We never store who can read what.** Their repositories, and whether they can read one, are GitHub's answer to their own token at that moment (`/user/installations`, `/user/installations/{id}/repositories`, `/repos/{owner}/{repo}`). The `installation_id` in the redirect is never used, so forging it does nothing.
- **Their token, not the App's, decides what they see,** because an installation can have collaborators and organization members who may read only some of its repositories. The App's own token would show them all.
- **Reading a private repository** uses a token made with the App's private key for that one repository, read-only, for an hour, held only in memory.
- **A builder gets no token at all**, only a link to one commit's archive that lasts 5 minutes. No agent change was needed.
- **A request can't claim a repository is private.** A source marked private is read with the App, which reaches everything it is installed on, so the server sets that mark itself after asking GitHub.
- **Building new code from a private repository needs someone who can still read it.** Rebuilding the commit an app already runs, for a change of variables, doesn't: it exposes nothing new.

The App's client ID identifies it when signing, so its numeric App ID isn't needed. See [operations](../operations.md#github-app) for its four values.

Checked with Go tests against a fake GitHub, including forged links, someone else's sign-in, a claimed private repository, a revoked permission and an uninstalled App. Not yet checked against the real GitHub.

It can be installed only on our own account until the [Phase 0](../roadmap.md#phase-0-safe-for-strangers) fixes are done, then made public under Advanced in its settings. Previews will need permission to comment on pull requests and set commit statuses, which every installation has to approve.

## Why

Least privilege, short-lived tokens, a limit that grows with users, a repository picker, private repositories, and push events without any setup per repository.

## What it costs

- The App's private key can mint tokens for every installation, so it needs the same care as `SECRETS_KEY`.
- Every webhook's signature must be checked (`X-Hub-Signature-256`).
- Results of looking at a repository are saved by commit and shown to whoever asks. For private code, access is checked first, on every look.
- Reading a private repository takes one API request per file, because the public file host doesn't serve them.
- People's GitHub tokens are stored, sealed. They can do no more than the App can, which is read code in the repositories it was given.
- Public repositories still use the server's shared token, even for people who have connected.
- An app on the community cloud runs on someone else's machine, and its owner can read the code in the image. Private repositories deployed there need the same warning as secrets.
- The App has to be registered by a person, and needs a public webhook address.
