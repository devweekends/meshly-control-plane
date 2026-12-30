# 0028. Sign in with Google and GitHub

Status: Accepted · 2026-11-21

## Problem

Signing up meant a name, an email and a new password, and logging in meant remembering it. Most people who deploy code already have a Google or GitHub account, and expect a "Continue with" button. Adding one raises four questions:

1. What happens when the email Google or GitHub gives us already has a Meshly account?
2. Which GitHub registration do we use: the GitHub App we have for repositories (0014), or a second one?
3. How do we trust what Google tells us?
4. The desktop app and the `ccloud` CLI log in with an email and a password. What does someone who signed up with Google use there?

## Options

**An email that already has an account.** Accounts made with a password never proved their email: anyone can sign up with someone else's address.

| Option | Good | Problem |
|---|---|---|
| Join the provider to that account at once | One click for everyone | Pre-hijacking: someone signs up first with your address and a password they know. When you later sign in with Google you land in their account, and they still get in with their password and see your apps and secrets |
| Ask that account's password once, then join | Only the person who knows the password can join a provider to it. Safe | One extra step, once, for people who made a password account first |
| Never join: a provider always makes its own account | Simple | Two accounts for one person, with apps split between them |
| Verify every email by sending a link | The usual fix: no unproved accounts at all | We send no email yet. It needs a mail provider, and it is still worth doing later |

**GitHub.**

| Option | Good | Problem |
|---|---|---|
| The GitHub App we have, and its callback | One registration. Signing in also connects GitHub for repositories. No new settings on GitHub | Its callback serves two flows, told apart by the state |
| A separate GitHub OAuth App for sign-in | Each does one thing | A second set of secrets. People authorize two apps, and connect GitHub twice |

**Google's ID token.** We can check its signature against Google's published keys (JWKS), or rely on getting it straight from Google's token endpoint over HTTPS in answer to our client secret. OpenID Connect allows the second (Core 3.1.3.7), and Google's own guide says the same. We still check what the token says.

**Desktop app and CLI.** Let people set a password under Account, or add a browser-based log-in to both (open the browser, approve, come back with a token).

## Decision

- **A button for each:** "Continue with Google" and "Continue with GitHub" on the log-in and sign-up pages. Each shows only when the server has that provider's settings (`GET /api/v1/auth/providers`). Google needs `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET`. GitHub uses the GitHub App's four values.
- **What happens after the provider** (`internal/cp/signin.go`):
  - That Google or GitHub account already signs in to a Meshly account: signed in.
  - An account has the email and a provider has vouched for it before (`users.email_verified`): the new provider joins it, signed in.
  - An account has the email but only a password made it: `/login?link=google` asks that account's password once, then joins.
  - No account has it: `/signup?with=google` asks only the cloud and role, with the name filled in and editable. No password.
- **One of each provider per account,** kept in `sign_ins` by the provider's own id for the person (`sub` at Google, the numeric id at GitHub), which never changes when they rename. Google must say the email is verified. GitHub gives its verified addresses (primary first) with the App's **Email addresses** permission. Without it, only a public profile email works.
- **Signing in with GitHub keeps the token as the GitHub connection,** as Connect GitHub does, unless the person is connected as a different GitHub account. Their repositories show on the import page at once.
- **Two short-lived signed cookies, not database rows.** `__Host-meshly_signin` holds the provider, the nonce that is also in the state, and for linking whose account. Only the browser that started a sign-in can finish it, and only once. `__Host-meshly_pending` holds whom the provider vouched for while sign-up or the password step finishes. Both last 10 minutes, are `HttpOnly` and `SameSite=Lax`, and are signed with a key made from `PIKO_SECRET`. Neither holds a token. Both flows use PKCE, and Google's also uses a nonce.
- **Google's ID token is trusted from the token endpoint over HTTPS,** with its issuer, audience, expiry and nonce checked.
- **Account page** (`/account`, from the account menu): name and email, plus sign-in methods. Set or change the password; connect or disconnect Google and GitHub. The last way in can't be removed. Changing a password ends the account's other sessions.
- **Desktop app and CLI:** an account made with Google or GitHub sets a password under Account first. Their log-in answer says so.

## Why

Asking for the password once is the only option that is safe today without sending email, and it costs one step, once, only for people who already had a password account. The GitHub App already does everything a sign-in needs, and reusing it saves people from authorizing a second app and connecting twice. Cookies keep the flow free of new tables and clean-up jobs. A tampered cookie fails its signature, and a cookie from another kind (flow for pending) fails because the kind is part of what is signed.

## Checked

Go tests on 2026-11-21 (`internal/cp/signin_test.go`), against a fake Google token endpoint and the fake GitHub from the GitHub App tests:

- A new person through Google goes to sign-up, is not signed in until they choose, and gets an account with a proved email, no password and one sign-in. A second browser later signs straight in.
- Google with the email of a password account sends them to the password step. A wrong password joins nothing. Signing up instead with that address is refused. The right password joins Google and marks the email proved, then Google signs straight in, and the password still works.
- Refused, with no account or sign-in made:
  - a callback opened in a browser that did not start the sign-in (the attacker's code in the victim's browser);
  - a changed state, or the same callback used twice;
  - cancelling at Google;
  - an unverified email, another client's audience, another sign-in's nonce, an ended token, another issuer, or no email.
- A `"true"` string for `email_verified` and an audience list that includes us are accepted. A provider the server doesn't offer, and an unknown one, go back with `signin=off`.
- GitHub: the primary verified address is used, not a `noreply` or unverified one. The invite survives the round trip. Signing in again connects GitHub for repositories. Google then joins the account GitHub proved. With no email permission and no public email, it stops with `signin=email`.
- Account page:
  - Removing the only way in is refused (409).
  - A first password lets the desktop app log in. Changing it needs the current one, signs the desktop app out and keeps the browser.
  - Linking GitHub while signed in works.
  - Linking a GitHub account that already signs in to another account is refused.
  - Linking while signed out goes to log in.
- In a browser on the local stack:
  - The log-in page with the Google button.
  - Sign-up from a pending Google sign-in: name filled in, then cloud and role, then signed in.
  - The Account page and Set a password.
  - The password step linking Google to a password account.
  - The sign-up page with a note on a 375-pixel phone, in light.

  The pending cookie for these was made by hand with the local stack's secret. The real Google and GitHub pages were not used.

Not checked yet: the real Google and GitHub consent screens, which need the live server's settings (see operations.md).

## What it costs

- Someone who made a password account and forgot the password can't join Google to it, and there is no password reset yet. The platform admin has to help.
- Someone whose address another person took first with a password can't use it here until that account is removed. That is a nuisance, but it is not a takeover.
- An account made with Google or GitHub needs a password for the desktop app and the CLI until those get a browser-based log-in. (The CLI got one in [0034](0034-sign-in-a-terminal-in-the-browser.md), the desktop app in [0047](0047-desktop-app-signs-in-in-the-browser.md).)
- Disconnecting GitHub as a sign-in leaves the GitHub connection for repositories in place. The import page removes that one. They are two things, and the page says so.
- The GitHub App's callback serves both connecting and signing in. A sign-in's state starts with `in.`, and a connection's with a user id.
- Changing `PIKO_SECRET` breaks sign-ins that are under way. They are 10 minutes long, so people just try again.
