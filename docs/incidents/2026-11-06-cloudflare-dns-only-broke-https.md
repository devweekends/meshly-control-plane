# Turning off Cloudflare's proxy broke HTTPS

2026-11-06 · Status: Fixed

## What happened

While setting up `registry.meshlycloud.com`, the DNS record was switched to "DNS only" so that large image uploads would avoid Cloudflare's 100 MB limit on request bodies. HTTPS broke.

## Cause

The origin certificate is self-signed for Cloudflare (`CN=meshlycloud.com`, `*.meshlycloud.com`, valid to 2036). Only Cloudflare's proxy trusts it, so a client connecting directly refuses it.

## Fix

The domain admin set all 5 records back to Proxied. The upload limit was solved another way: machines download through Cloudflare, which doesn't limit answers, and the builder uploads over AWS's private network, trusting the origin certificate explicitly ([0009](../decisions/0009-registry-behind-a-gate.md)).

## What we learned

The records must stay proxied unless we get a publicly trusted certificate. Cloudflare is also controlled by someone outside the team, so anything needing a change there has to go through them.
