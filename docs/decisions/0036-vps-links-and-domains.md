# 0036. A VPS's ports get links and domains that stay the same when it moves

Status: Accepted · 2026-11-30 · Builds on [0020](0020-vps-first-version.md), [0023](0023-vps-stays-put-newest-disk-wins.md) and [0035](0035-vps-boots-like-a-server.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (items 7 and 13, section E3)

## Problem

A VPS had no address. To show a website running in one, people in the live test of 2026-11-27 started their own tunnels (trycloudflare, localhost.run) by hand. These died now and then, gave a new address every time, and had to be started again after every move. Vite refused them ("Blocked request. This host is not allowed").

The machines are volunteers' laptops on home internet. Most have no public IPv4 address of their own (carrier-grade NAT), the address changes when a VPS moves, and showing it would show a volunteer's home.

`ssh -L` (and so VS Code's Remote SSH) was refused.

## Options

| Option | Good | Problem |
|---|---|---|
| Show the machine's address and open ports on it, like EC2 | What people know | Most home machines can't be reached at all; changes on every move; shows the volunteer's home; opens their network |
| People run their own tunnels | Nothing to build | Dies, changes, and must be started again after every move; each person learns a tool |
| A Cloudflare Tunnel per machine | Visitors reach Cloudflare's nearest edge | A Cloudflare account and token on every volunteer machine; DNS changes on every move; untested from Pakistan |
| **A link per shared port, carried by the control plane through the tunnel each agent already keeps open** | The same link wherever the VPS runs; works behind any NAT; no port opens on any machine; no machine's address shows | Every visit goes through the control plane (in Sydney today); websites and WebSockets only; Cloudflare's limits |

## Decision

**Links (`internal/cp/links.go`).**

- `VPS_LINK_URL` (`-vps-link-url`) is the links' shape, with `{port}` and `{name}` in the host: `https://{port}-{name}.meshlycloud.com/`. Empty turns links off. One label under the platform's domain stays inside Cloudflare's free certificate. A VPS name starts with a letter, so `5173-box` splits one way only; while links are on, app names shaped like `8000-x` are refused.
- The owner shares a port on the VPS's Ports tab: `POST /api/v1/vps/{name}/ports {"port": 5173, "dev": false}`, at most 10 per VPS (table `vps_ports`). `DELETE .../ports/{port}` stops it at once.
- A visit reaches the control plane, which checks its host before any other route. It finds the VPS (not deleted or lost) and the shared port. A VPS that isn't running gets a plain page saying why: switched off, moving or its machine offline, can't start, or starting (503, `Retry-After: 30`). Otherwise `httputil.ReverseProxy` carries it, and each of its connections is a new stream `{"op": "port", "vps": ID, "port": 5173}` down the tunnel of the machine the VPS is on now. Connections are pooled per VPS, placement (generation) and port, so a VPS that moved is never reached through its old machine. WebSockets and streamed answers pass as they come; at most 256 connections to one port at once. `X-Forwarded-For`, `-Host` and `-Proto` are set.
- The agent (`internal/agent/vpsports.go`) connects from inside the VPS's own network namespace (`setns` on a locked thread that is thrown away afterwards), to `127.0.0.1` and then `::1`. A program that listens on localhost only, such as a dev server, answers too, and nothing on the machine itself can ever be reached. A container without a network namespace of its own is refused.
- **Dev servers:** "It's a dev server" sends `Host: localhost:PORT`, which Vite, webpack and Next.js accept, with the link's own name in `X-Forwarded-Host`.
- The agent reports the TCP ports programs listen on in each running VPS (`listening` in its report), and the page offers to share them.
- When a visit fails, the page says why in plain words: nothing answers on the port, it isn't a website, or the machine needs an update. The agent's refusals are fixed words, never addresses.

**Your own domain (`internal/cp/vpsdomains.go`).** A shared port can answer on its owner's domain too, such as `shop.example.com`: the apps' custom domains (`domains.go`), with the same TXT proof, CNAME and Let's Encrypt certificate. The claim names the VPS and its port (`domains.vps_id`, `vps_port`; `workload_id` is empty). A name serves one app or one VPS port, whichever verified it first. A verified name is served the way the port's link is. When its port stops being shared, or the VPS is deleted, its claims go too.

**`ssh -L` (`internal/agent/sessions.go`).** The agent's SSH server accepts `direct-tcpip` channels to the VPS's own loopback only (`localhost`, `127.0.0.0/8`, `::1`), connected from inside its network namespace as above: `ssh -L 5432:localhost:5432 box.meshly`. `-R` is still refused.

## Why

A link that belongs to the VPS, not to its machine, is the only kind that survives a move without the owner doing anything. The agent's tunnel already reaches every machine, behind any NAT, for terminals and SSH. Connecting from inside the VPS's network namespace is what keeps a link from ever reaching the volunteer's own machine or home network.

## What it costs, and what isn't built yet

- Every visit goes through the control plane in Sydney: from Pakistan that is about 600 ms per round trip (visitor to Sydney, Sydney to the laptop). A regional edge fixes this. It needs a server and a week of measurements first (phase 0 of the research).
- A busy site uses the volunteer's upload. Link traffic isn't shaped yet (planned: at most half the measured upload).
- Websites, web APIs and WebSockets only. Databases, game servers and plain `ssh` need the TCP relay, which needs a flat-rate server.
- Links are public: anyone with one can open it. Private links (sign in first) aren't built.
- Links share the dashboard's domain, as apps do. The dashboard's session cookie is host-only (`__Host-`), and its writes must be JSON, which other sites' pages can't send. The research recommends user content on a separate domain on the Public Suffix List; moving links there is a change of `VPS_LINK_URL` and DNS only.
- Behind Cloudflare's free plan: uploads up to 100 MB, and each request answered within 100 seconds.
- The live server's nginx needs a server block for link names (docs/operations.md). Custom domains need `DOMAINS_TARGET` and a TLS listener, which live doesn't have yet (for apps either).
- A machine whose agent predates this refuses port streams; its visitors see "This site's machine needs an update".
