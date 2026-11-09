# 0005. Postgres, VictoriaMetrics and VictoriaLogs

Status: Accepted · 2026-10-28, logs added 2026-11-01

## Problem

The platform keeps three different kinds of data: records (accounts, apps, what happened), numbers over time (CPU, memory), and text lines (app logs). The server is small.

## Options

- **Managed Postgres (RDS),** against Postgres on the server.
- **SQLite,** which the MVP used.
- **One store for everything,** against one store per kind of data.

## Decision

| Data | Store | Why |
|---|---|---|
| Records and events | PostgreSQL 16 on the main server | Few rows, joined with apps and users |
| Metrics | VictoriaMetrics, with SQLite as the local fallback | Compact, fast graphs over a time range, little memory |
| Logs | VictoriaLogs (7 days, 2 GiB at most) | VictoriaMetrics stores only numbers; this is the same team's small binary, with full-text search |

Each copy's latest 200 lines also stay in Postgres (`instances.output`), so the dashboard still works without VictoriaLogs.

## Why

Postgres on the server, from the team's design, keeps the running cost down while the platform is small, and the API only needs `DATABASE_URL`, so moving it later is a configuration change. Separate stores keep each kind of data cheap to query.

## What it costs

Everything lives on one disk on one machine, and there are no automatic backups yet ([Phase 0](../roadmap.md#phase-0-safe-for-strangers)).
