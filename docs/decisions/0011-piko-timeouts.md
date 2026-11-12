# 0011. App requests get 10 minutes to arrive and an hour to answer

Status: Accepted · 2026-11-07

## Problem

Piko's proxy defaults allow 10 s to read a whole request, 10 s to write its answer, and 30 s overall. A large upload or a slow answer through a tunnel is cut, and a laptop on a home connection makes both more likely.

## Decision

`--proxy.http.read-timeout 10m`, `--proxy.http.write-timeout 1h`, `--proxy.timeout 1h`.

On the live server they are a systemd drop-in ([`scripts/ops/piko-timeouts.sh`](../../scripts/ops/piko-timeouts.sh)), and locally they are in `scripts/dev-up.sh`.

## Why

These match what nginx in front already allows, so Piko is no longer the tightest limit.

## What it costs

A slow client can hold a connection for longer. Cloudflare still caps proxied requests at 100 s on the Free plan, so long answers through it are cut there regardless.
