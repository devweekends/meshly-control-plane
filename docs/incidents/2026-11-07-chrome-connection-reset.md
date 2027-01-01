# Chrome could not open meshlycloud.com

2026-11-07 · Status: Open (happened again 2027-01-01; ECH is gone from DNS since later that day, waiting for a check in Chrome on a network that failed)

## What happened

`meshlycloud.com` looked down: Chrome showed `ERR_CONNECTION_RESET` on Taimoor's network. The platform was fine; curl and Edge worked.

It happened again on 2027-01-01, about 02:02 (Pakistan time): Chrome on Taimoor's Mac showed `ERR_EMPTY_RESPONSE` for `/provide`. Safari opened the same page on the same Wi-Fi.

## How we found it

Other clients working pointed at the browser or the network rather than the server. The domain's DNS HTTPS record had an `ech=` field, so Cloudflare's Encrypted Client Hello was on.

On 2027-01-01 three checks narrowed it down:

- **The site was up.** `/provide` answered 40 of 40 requests from a server in the US within a few minutes of the error.
- **ECH was still on.** The DNS HTTPS record still had its `ech=` field, naming `cloudflare-ech.com`.
- **Another site with the same ECH name failed too.** `https://crypto.cloudflare.com/cdn-cgi/trace` also uses `cloudflare-ech.com`, and it didn't open in Chrome on that network either. So the cause isn't Meshly's server or its pages.

## Cause

With ECH, Chrome's TLS handshake shows the name `cloudflare-ech.com` instead of ours, and this network resets connections with that name. Other people on networks that do the same will see the site as down.

The error's name varies: `ERR_CONNECTION_RESET` in November, `ERR_EMPTY_RESPONSE` in January.

## Fix

**Not confirmed yet.** Later on 2027-01-01, two public resolvers (Google's and Cloudflare's) answered without the `ech=` field for `meshlycloud.com`, while `crypto.cloudflare.com` still had one. So the domain no longer offers ECH. We haven't recorded who changed it or how. What is left: open the site in Chrome on a network that failed. If it opens, close this incident.

If `ech=` comes back, the domain admin needs to turn off ECH for the zone at Cloudflare:

- **With the switch:** SSL/TLS > Edge Certificates > Encrypted ClientHello (ECH), off. [Cloudflare's docs](https://developers.cloudflare.com/ssl/edge-certificates/ech/) say ECH is on by default on Free zones, and that the other plans can turn it on or off there.
- **Without it (Free):** try the zone setting through the API, with a token that can edit zone settings. We haven't confirmed that a Free zone accepts this:

  ```bash
  curl -X PATCH "https://api.cloudflare.com/client/v4/zones/ZONE_ID/settings/ech" \
    -H "Authorization: Bearer API_TOKEN" -H "Content-Type: application/json" \
    --data '{"value":"off"}'
  ```

Keep the DNS records proxied ([why](2026-11-06-cloudflare-dns-only-broke-https.md)).

**To check it's off:** the answer from `https://dns.google/resolve?name=meshlycloud.com&type=HTTPS` no longer has `ech=`. Then open the site in Chrome on a network that failed.

**If Chrome still fails on one computer** (it may remember the old DNS answer for a few minutes):

- Use Safari, or another network.
- Or turn ECH off in Chrome with its `EncryptedClientHelloEnabled` policy. On a Mac, run this, then quit and reopen Chrome, and check that `chrome://policy` lists it. We haven't tested it yet. It applies to every site; `defaults delete com.google.Chrome EncryptedClientHelloEnabled` undoes it.

  ```bash
  defaults write com.google.Chrome EncryptedClientHelloEnabled -bool false
  ```

This page used to suggest disabling `chrome://flags/#encrypted-client-hello`. That flag is no longer in Chrome's source.

## What we learned

"The site is down" and "the site is unreachable from here" are different, and need a test from a second client before anyone touches the server.

"Can't open the site" from one network needs a second check: open another site that uses the same ECH name. If that fails too, the network is blocking ECH.
