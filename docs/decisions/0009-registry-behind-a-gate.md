# 0009. Our image registry sits behind a gate in the control plane

Status: Accepted · 2026-11-06

## Problem

Images built from source need somewhere to live, and each must be readable only by the machines running that app and writable only by its own build.

## Options

- **A gate in the control plane,** in front of a registry on 127.0.0.1.
- **A DNS-only record** for the registry, to get around Cloudflare's upload limit. Tried: it broke HTTPS ([incident](../incidents/2026-11-06-cloudflare-dns-only-broke-https.md)).

## Decision

CNCF Distribution 3.1.1 on 127.0.0.1:5000, reached only through `/v2/` in the control plane (`internal/cp/imagegate.go`). One repository per app, `apps/<workload id>`.

| Who | Username | Password | May |
|---|---|---|---|
| A machine | `machine` | Its machine token | Pull the apps it has a copy of |
| A build | `build` | The build's one-time token | Push and pull its own app, while the build runs |

Nobody lists or deletes. A request to copy a layer from another repository becomes a plain upload.

Machines download through Cloudflare. The builder uploads over AWS's private network, because Cloudflare refuses request bodies over 100 MB; nginx allows every method except `GET` only from the private range, and sends `Cache-Control: private, no-store` so Cloudflare never keeps a copy.

## Why

Access follows what the control plane already knows, with no second list of accounts. Short-lived credentials limit the damage if one leaks.

## What it costs

Every image byte passes through the control plane and sits on its disk, and old images are never cleaned up ([Phase 4](../roadmap.md#phase-4-platform-scale)).
