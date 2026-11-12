# 0006. Secrets stay on the control plane; apps get stand-in keys

Status: Accepted · 2026-10-30

## Problem

Community machines belong to strangers, and whoever runs an app can read every key it holds, through `podman inspect` or the agent's files.

## Options

- **Keep secrets on the machines.** Rejected for API keys, for the reason above.
- **A proxy on the control plane.** The real key stays with us, and the app gets a stand-in. Fly.io's open-source tokenizer works the same way.
- **Refuse secrets the code must hold itself** in the community cloud. Proposed; we chose a clear warning instead.
- **A signing service for JWT keys.** Decided against for now.
- **A database proxy,** so community machines never hold a password. Agreed but not built.

## Decision

Secrets are sealed in the control plane (AES-256-GCM, `SECRETS_KEY`) and are write-only. An organization's app gets every secret in its container. A community app gets:

- **API keys** (a secret with a host): a stand-in `ccs_…`. The app calls `/egress/…`, and the control plane swaps in the real key, calls only that host on public IPs, and streams the answer back.
- **Other secrets:** the real value, with a warning in the dashboard that the machine's owner can read it.

Secrets never go to a build, because a build keeps what it is given.

Code: `internal/cp/secrets.go`, `internal/cp/egress.go`.

## Why

A stolen stand-in is worth little: it works for one copy and one host, and only while the copy runs. The app's code doesn't change, only its base URL.

## What it costs

- It covers only keys sent in an HTTP header. An S3 or Cloudinary key, which signs requests, can't go through it.
- Database passwords and signing keys remain readable by a community machine's owner.
- While an app runs on a laptop, its owner can use the stand-in through our proxy, though they never see the real key.
- Proxied traffic uses our bandwidth.
