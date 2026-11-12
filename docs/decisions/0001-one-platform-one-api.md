# 0001. One platform, one API, for the community and for organizations

Status: Accepted · 2026-10-25

## Problem

Meshly (a shared pool of anyone's machines) and Atrium (an organization's own servers) started as two final-year projects. They run the same kind of thing and differ in whose hardware it is and who may use it.

## Options

- **Two separate products.** We tried this: Atrium moved to its own repository on 2026-10-23.
- **Microservices.** Raised by the mentor only to explain domain mapping and why contracts come first.
- **One control plane, one API, one database,** with `org_id` empty for the community and set for an organization.

## Decision

One platform, called Community Cloud. One control plane, API and database. `org_id` empty means the community. One dashboard, with roles deciding what each person sees.

## Why

The mentor's direction after the demo on 2026-10-23: "everything is common", and the API stays one. Two codebases would have meant building scheduling, tunnels, billing and the agent twice, for a difference that comes down to a query. The team confirmed it on 2026-10-25.

## What it costs

Every query must be scoped correctly, or one organization sees another's data. `scopeOf` pins everyone to their own cloud, and only the platform admin can switch. The API is also one deployable unit, so its scaling limits are the ones in [Phase 4](../roadmap.md#phase-4-platform-scale).
