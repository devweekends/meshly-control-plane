# 0043. Reset a forgotten password, and limit password guessing

Status: Accepted · 2026-12-13

## Problem

Someone who forgot their password had no way back in: the platform admin had to help ([0028](0028-sign-in-with-google-and-github.md) said so). The control plane couldn't send email at all. Signing in also had no limit on wrong passwords, so anyone could keep guessing one account's password, or try one password on many accounts.

## Options

**How a person proves the email is theirs.**

| Option | Good | Problem |
|---|---|---|
| A link in an email (GitHub, Slack, AWS) | One click | Useless when the email is read on a phone and the reset is on a laptop |
| A code in an email (Google, Microsoft) | Works across devices | Typing; a short code must be protected from guessing |
| **Both in one email** | Either way works; the code becomes the link's token | Two ways to protect instead of one |

**What to send.**

| Option | Good | Problem |
|---|---|---|
| Email only when an account exists | Fewer emails | A person who signed up with another address hears nothing and doesn't know why |
| **Always answer the same, and email every address: a reset, "you sign in with Google", or "no account uses this address"** (Stripe, AWS) | The person always learns what to do; the page reveals nothing | Emails to addresses with no account: they need their own limit |

**Who sends the email.** Resend (chosen by the owner): an HTTP API, free for 3,000 emails a month, then paid; Amazon SES (cheapest at scale, but the AWS account's organization limits it); Postmark (best delivery, paid from the first email).

## Decision

**The flow** (`internal/cp/passwordreset.go`, pages `/forgot` and `/reset` in `web/src/pages/auth.tsx`):

1. **Log in** has **Forgot password?** when the server sends email (`/api/v1/auth/providers` says `reset`). It opens `/forgot` with the typed email. The desktop app's link opens the same page in the person's browser, and **Change password** under Account offers it when the current password is forgotten. The pages use the sign-in pages' layout and parts; new passwords are typed in one shared field with a show button (`PasswordInput`), at sign-up, in a reset and under Account.
2. **`POST /api/v1/password/forgot`** answers `{sent, resend_after}` for every valid address, as fast either way: the email goes in the background. It sends one of three emails:
   - **a password account:** a button to `/reset#token=…` and a 6-digit code;
   - **an account with no password** (Google or GitHub only): "you sign in with Google", and the same button and code to set a password, which the desktop app needs;
   - **no account:** "no Meshly account uses this address", with a link to sign up; no way in.

   Each email says when it was asked, from which browser and system, and from which address when the server knows it.
3. **The link and the code work once, for 10 minutes.** A new request ends the older ones, and so does any change of password.
4. **The code** is swapped for a link token (`POST …/code`) and the page continues as if the link was opened. A wrong code counts against the guessing limits. The fifth wrong code ends that request.
5. **`/reset`** takes the token from after the `#`, so no server log ever has it, ours or Cloudflare's. It removes the token from the address bar at once. `POST …/look` shows whose password it is without using the link up, because mail scanners open links too. `POST …/reset` sets the password:
   - every session of the account ends: browsers, the desktop app, the CLI;
   - this browser is signed in;
   - the email counts as confirmed (`email_verified`), so the person who reads the address owns the account from then on;
   - a second email says the password changed, with a button to reset again.

**New passwords** need 8 to 200 characters, aren't the current one, and aren't known from data breaches. The breach check asks Have I Been Pwned with the first 5 characters of the password's SHA-1 hash, with padded answers (`pwnedCheck`, `internal/cp/throttle.go`). If the service can't be reached, the password is allowed. The same rules apply at sign-up and under **Account**. Changing the password under Account also ends the other sessions and any reset under way, and sends the "changed" email.

**Limits on sending.** A request over a limit gets the same answer, and nothing is sent:

| Limit | Amount |
|---|---|
| Between emails to one address | 1 minute (the page's Resend button waits too) |
| Emails to one address | 3 in 15 minutes, 10 in a day |
| Requests from one visitor's address | 20 an hour |
| Emails to addresses with no account, from everyone | 30 an hour |
| Reset emails of every kind, from everyone | 300 an hour |

**Limits on guessing** (`internal/cp/throttle.go`, table `auth_failures`):
- **How waits grow:** wrong passwords at log-in, wrong current passwords under Account, and wrong codes each count. Past a key's allowance in the last hour, the next try waits 30 seconds from the last failure. Each further failure doubles the wait, up to 15 minutes.
- **The keys, with how many failures each allows:**
  - the email with the visitor's address: 5;
  - the email from anywhere: 30;
  - the visitor's address across all emails: 100.

  So guesses from elsewhere don't hold up the owner. Without a trusted visitor address there is only the email key, which allows 10.
- **What a try learns:** a try that must wait is refused (429, `Retry-After`) before the password is checked, so it learns nothing. An unknown email counts like a wrong password.
- **What the wait says:** "try again in 30 seconds", rounded up to the second (and to the minute past one minute), as is `Retry-After`, so a try made when it says is never early. Changed 2026-12-13 from rounding to the nearest second ([incident](../incidents/2026-12-13-signin-wait-test-failed-in-ci.md)).
- **Never locked:** resetting the password always works and clears the waits. Google and GitHub sign-ins aren't limited.

**What is stored** (table `password_resets`):
- a keyed hash of the email address, so rows for addresses with no account hold no address;
- the link token's SHA-256;
- the code's HMAC, keyed with a secret derived from `PIKO_SECRET`, since the plain hash of a 6-digit code is quick to reverse;
- the time, used for the limits.

Rows go after 48 hours.

**Email** (`internal/cp/mail.go`):
- Settings: `RESEND_API_KEY`, `MAIL_FROM` (default `Meshly <no-reply@meshlycloud.com>`) and `MAIL_REPLY_TO`.
- Sending: at most 4 at once. A network error, 429 or 5xx is tried again up to 4 times, honouring `Retry-After`. Each email carries an idempotency key, so a retry never sends twice.
- No key: no email, and Forgot password is hidden; `/forgot` answers 503.
- `MAIL_LOG=1` writes emails to the log, for development; `scripts/dev-up.sh` sets it.

## Why

It is what people already know from Google and GitHub, and it works on any device. Nothing on the page or in its timing tells a stranger whether an address has an account, and the emails say plainly what to do next. A stolen database gives no usable tokens or codes. A leaked link is limited: 10 minutes, once, and the owner is told. The guessing limits slow an attacker to a few tries an hour per account without letting them lock the owner out.

Checked on 2026-12-13:

- `TestPasswordResetByLink`:
  - Looking twice doesn't use the link up.
  - A short password, the current one and a leaked one are refused.
  - The reset signs this browser in and ends the old web and desktop sessions; the old password stops working.
  - The link works once, the email is confirmed, and the "changed" email goes.
- `TestPasswordResetByCode`:
  - A wrong code and one with letters are refused.
  - The code works typed with a space and in another case of the email, and once only. Using it ends the emailed link.
  - Five wrong codes end a request, and an expired code fails.
- `TestPasswordResetAnswersAlike`:
  - The answer is identical with or without an account. The no-account email has no link or code; the no-password email offers to set one, and its "changed" email says a password was added.
  - The per-minute and per-15-minute limits send nothing.
  - A newer request ends the older link, and so does a change under Account, where a leaked password is refused.
  - With no mailer the server answers 503.
- `TestSigninWaitsAfterWrongPasswords`:
  - The sixth wrong password from one address waits 30 seconds, even with the right password, while the owner from another address gets in.
  - The next wait is a minute, and a right password clears the waits.
  - Without a visitor address, ten tries on an email wait, known or not.
- `TestResendMailer`: a 429 is tried again with the same idempotency key; a 403 (domain not verified) is not.
- `TestBrowserOf`.
- **Locally, end to end in the browser:**
  - **Log in** showed **Forgot password?** and carried the email.
  - A wrong code was refused, and the code from the log opened **Set a new password** with the token gone from the address bar.
  - `iloveyou123` was refused by the real breach check, and so was `password` at sign-up.
  - A new password signed the browser in and sent the "changed" email. The used link then showed "This link doesn't work".
  - The pages were checked in light and dark mode and at phone width (no sideways scrolling), next to Log in.
- **Not yet tried:** delivery through Resend to a real inbox. That needs `meshlycloud.com` verified in Resend, below.

## What it costs

- **Email depends on Resend, and on DNS records** for `meshlycloud.com` (SPF and DKIM for Resend, and DMARC). Until the domain is verified, Resend refuses to send from it ([operations](../operations.md#email-and-password-resets)). The free plan's 100 emails a day is the real ceiling until it is upgraded.
- **The limits per visitor's address need `CLIENT_IP_HEADER`**, with nginx taking the address from Cloudflare ([0042](0042-vps-link-allow-lists.md)). The live server doesn't set it yet, so it counts per email address only. That means someone can make one account's owner wait by guessing its password, though resetting the password or using Google still works.
- **An email to any address** can be triggered by anyone. The limits cap it at 3 per 15 minutes per address, and 30 an hour to addresses with no account.
- **Someone who can read the owner's email can take the account.** That is true of every email reset; two-step sign-in, later, will be asked for after a reset too.
- **Have I Been Pwned** sees the first 5 characters of each new password's SHA-1 hash, and the address of our server.
