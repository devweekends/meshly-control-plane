# 0078. Confirm an email before the welcome credits, and limit sign-ups

Status: Accepted · 2027-01-01

## Problem

Anyone could sign up with any address, even one that doesn't exist, and got 500 credits at once. Nothing limited how many accounts one person made: on a local copy, 12 sign-ups in a row from one address all worked. That is free compute on other people's machines, without end. An account's name and email also couldn't be changed, and nobody could see where they were signed in.

## Options

| Option | Good | Problem |
|---|---|---|
| Nothing works until the email is confirmed | Strictest | A slow or lost email stops a real person at the door |
| **Signing in works; the credits wait for the email** | The person can look around at once, and a made-up address gets nothing | They see a balance of 0 first, so the dashboard must say why |
| A CAPTCHA | Stops simple scripts | Another company sees every visitor, and it tells nothing about the address |

## Decision

**The welcome credits wait** (`internal/cp/emailconfirm.go`). A community account made with a password starts with `welcome_held` and no credits, and gets an email with a link to `/confirm`. The link works once, for 24 hours, and the newest one only. Starting something that costs credits answers `402` and says to confirm the email. Credits come at once, as before, when:
- Google or GitHub vouched for the address;
- the server has no way to send email;
- the account existed before this change.

Resetting the password by email, or connecting Google or GitHub with the same address, gives them too. An address whose account was deleted doesn't get them again ([0080](0080-delete-your-account.md)).

**The token stays after the `#`**, and the page needs a press of its button: no server log has the token, and a mail scanner that opens the link uses nothing up.

**A confirmed link doesn't set `email_verified`.** That column lets a Google or GitHub account with the same address join by itself ([0028](0028-sign-in-with-google-and-github.md)). Someone could sign up with another person's address and a password of their own, and the owner might press the button by mistake. Their later Google sign-in must not land in an account whose password a stranger knows. A password reset does set it, because the reset replaces the password and ends every session.

**Sign-ups are limited** (`takeSignup`, `throttle.go`): `SIGNUPS_PER_HOUR` accounts an hour from one network, 5 by default, 0 for no limit. A network is an IPv4 address, or an IPv6 `/64`, since one home has all of a `/64`. A place is taken before the account is made, under a lock, so sign-ups sent at the same moment don't all get through, and is given back when no account comes of it. Over the limit answers `429` with how long to wait. It needs `CLIENT_IP_HEADER`, like the other limits per address.

**An email address is changed from Account**, with the password. The new address gets a link and nothing changes until it is used. The old address is told when it is asked and again when it happens. A change or reset of the password stops a change under way, and a changed address ends resets under way. An account without a password sets one first.

**Account also changes the name, and lists the devices signed in** (`sessions.go`): app or browser, address and last use, kept to the nearest 10 minutes, with a way to sign out one or all the others. Older sessions show what is known from their next use.

## Consequences

- Many people signing up from one campus or office within an hour can hit the limit. Raise `SIGNUPS_PER_HOUR` for that day.
- Someone with many real addresses and networks still gets past both. Suspending ([0079](0079-suspend-an-account.md)) is for that.
- Confirmation emails count toward Resend's plan (100 a day on the free one).

## Tests

`internal/cp/accountsafety_test.go`: credits held, resent, confirmed once by six presses at once, dead and expired links, looking changes nothing, resets and servers without email; nine sign-ups at once against a limit of three, IPv6 networks, places given back; changing name and email with its notices; devices.
