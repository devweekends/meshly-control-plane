# Chrome could not open meshlycloud.com

2026-11-07 · Status: Open

## What happened

`meshlycloud.com` looked down: Chrome showed `ERR_CONNECTION_RESET` on Taimoor's network. The platform was fine; curl and Edge worked.

## How we found it

Other clients working pointed at the browser or the network rather than the server. The domain's DNS HTTPS record has an `ech=` field, so Cloudflare's Encrypted Client Hello is on.

## Cause

With ECH, Chrome's TLS handshake shows the name `cloudflare-ech.com` instead of ours, and this network resets connections with that name. Other people on networks that do the same will see the site as down.

## Fix

Not fixed yet. The domain admin needs to turn off the `ech` zone setting at Cloudflare. As a workaround on one browser, disable `chrome://flags/#encrypted-client-hello`.

## What we learned

"The site is down" and "the site is unreachable from here" are different, and need a test from a second client before anyone touches the server.
