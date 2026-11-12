# 0007. Apps are built on trusted builders, not where they run

Status: Accepted · 2026-11-06

## Problem

To deploy from a repository, something has to turn the code into an image. Many of our machines are small, on slow home connections, and belong to strangers.

## Options

- **Build on the machines that run the app.**
- **Ask users to build and push images themselves.** Still supported, but it isn't one-click.
- **Dedicated builder machines** the platform admin trusts.

## Decision

Dedicated builders. The control plane queues a build, a builder downloads the commit, builds it, and pushes the image to our registry; the copies then move to the new digest one at a time. Builders run no apps.

## Why

Heroku, Render and Vercel all work this way. Building where the app runs fails for reasons specific to our machines:

- **Downloads.** A build fetches far more than it produces: toolchains, every dependency, base images. A machine on a slow line would pass our 15-minute limit. It downloads only the finished image instead, and only changed layers on a redeploy.
- **Memory.** Builds need gigabytes. A 1 GB machine ran out of memory from `dnf` alone ([incident](../incidents/2026-11-07-amd-2-hung-on-first-boot.md)).
- **One result.** Every copy runs the same digest. Builds on each machine could resolve different dependency versions.
- **Failover.** A replacement machine pulls and starts; a rebuild would add minutes of downtime.
- **Trust.** A machine building its own image could build anything and claim it was the app. A build's only credential is a registry token that works for its own app, and only while it runs.
- **Cache.** One builder keeps BuildKit's cache warm.
- **A small agent.** Runtime machines need only Podman.

A cheating builder could plant code in other people's apps, so builders are as trusted as the platform itself.

## What it costs

No builder running means no new deploys from source (running apps are unaffected). It costs about $0.11 an hour while on, and images use space on the control plane's disk. A slow machine still has to download the image once.
