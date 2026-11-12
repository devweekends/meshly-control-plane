# 0003. Piko carries visitors to apps

Status: Accepted · 2026-10-16, refined 2026-10-27

## Problem

Visitors need a public URL for an app running on a laptop behind NAT, and device addresses must never be exposed. Machines come and go, so the route has to change without visitors noticing.

## Options

- **An overlay network** (Headscale/tsnet, Tailscale). Meshly's first design.
- **frp or an ngrok-style service.**
- **Piko,** an open-source reverse proxy built for this: upstreams dial out and register an endpoint.

## Decision

Piko, for the community and for organizations alike. Each serving copy opens one outbound WebSocket to Piko's upstream port, per app.

On 2026-10-27 we replaced the per-app `piko agent` processes with Piko's Go library inside our agent (`github.com/andydunstall/piko/client`, v0.10.1), so there are no extra processes, and one token covers all of a machine's apps.

## Why

One gateway works for laptops and servers, which removes the difference between the two original projects. Agents only dial out, which fits [0002](0002-agents-pull-with-long-poll.md). Tokens are short JWTs listing the apps a machine may serve, so a machine that has left stops being able to serve soon afterwards.

## What it costs

- An extra hop through one server, which is a bottleneck and a single point of failure until we run a Piko cluster ([Phase 4](../roadmap.md#phase-4-platform-scale)). Peer-to-peer routes to cut the hop remain a research idea.
- The public way in is HTTP only, so a database can't be reached as an app.
- Piko's behaviour around closing connections cost us a failed request every renewal ([0010](0010-tunnel-renewal.md)).
