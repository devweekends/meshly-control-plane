# 0042. Who may open a VPS link: addresses the platform knows for sure

Status: Accepted · 2026-12-01 · Builds on [0036](0036-vps-links-and-domains.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (item 19; section E5)

## Problem

On EC2, a security group says who may reach a port: only an office's address, say. A Meshly VPS has no open ports. Its programs are reached only through links and custom domains (0036), and anyone with a link could open it.

A list of allowed addresses is only as good as the visitor's address it checks. The control plane read visitors' addresses from the first `X-Forwarded-For` entry (`clientIP`), and anyone can write that header themselves. Cloudflare and nginx append the real address after it. A list checked against that would let anyone in who knew an allowed address.

## Decision

**A trusted address, or none.** `CLIENT_IP_HEADER` (`-client-ip-header`) names a header the proxy in front sets to the visitor's address, replacing any the visitor sent. On the live server that is `X-Real-IP`:

- nginx takes the real address from Cloudflare's `CF-Connecting-IP`, believing it only from Cloudflare's own addresses (`set_real_ip_from`, `real_ip_header`);
- it sets `X-Real-IP` to that address.

A direct connection that skips Cloudflare shows its own address, never one it claims. Without the setting, lists are refused (409), and the page offers none.

**Who may open it.** Each shared port has an optional list of addresses and ranges: `POST /api/v1/vps/{name}/ports {"port": 5173, "allow": ["203.0.113.7", "198.51.100.0/24"]}`.

- Up to 20 entries; addresses are kept as ranges (`/32`, `/128`).
- `"allow": []` means anyone again; leaving the field out keeps the list as it was.
- A visit from outside the list, or from an address not known for sure, gets a "This site is private" page (403).
- The visitor's address goes to the program as `X-Forwarded-For`.

Custom domains of the port obey the same list. They come to the control plane's own listener, so the address there is whoever connected.

**Outbound rules** are not offered: the guardrails (README, "Guardrails") already keep a VPS from the volunteer's home network, the machine and port 25.

## What isn't built

- Private links that need signing in: a session on the links' domain, set by a one-time-token redirect from the dashboard.
- Rules for ports other than links: there are no raw TCP ports yet.
- A custom domain behind its owner's own proxy (Cloudflare in front of it) shows that proxy's addresses, so a list would block everyone there.
