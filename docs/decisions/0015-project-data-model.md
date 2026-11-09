# 0015. Projects, environments, typed resources

Status: Proposed · 2026-11-08

## Problem

One `workloads` row holds an app's identity, image, variables and current state, and its name is unique across the platform. There is nowhere to put several apps that belong together, a preview beside production, or a record of what exactly a past release ran.

We are also not only an app host. The plan includes VPSs, databases, buckets and volumes, and none of those are deployed from Git. The model has to hold them too.

## Options

| Shape | Who | Problem for us |
|---|---|---|
| Project > Deployment | Vercel, where all services in a project [share the same deployment](https://vercel.com/docs/services) | Only describes code. No place for a VPS or a database |
| Project > Service > Environment > Deployment | What we proposed first | Environments sit under one service, so a preview can't hold a frontend and backend together, and they can't be wired to each other. "Service" also doesn't describe a VPS or a bucket |
| Flat typed resources, with tags | AWS | Any kind fits, but nothing groups them for previews or wiring, so the user assembles everything |
| Project > Environment > typed resources | Render, where [each environment holds its own set of services](https://render.com/docs/projects), including databases | Chosen, extended with kinds Render doesn't have |

## Decision (proposed)

```
Account or organization
└─ Project            grouping, owner, address
   └─ Environment     production, staging, preview-<branch>
      └─ Resource     web, worker, cron, vps, database, cache, bucket, volume
         ├─ Release   immutable: commit, image digest, variables (web, worker, cron only)
         ├─ Copy      a running container or VM on a machine
         └─ Binding   this resource uses that one: a volume on a VPS, a database for a backend
```

**Resources come in three families,** because they change and fail differently:

| Family | Kinds | How it changes | If its machine dies |
|---|---|---|---|
| Replaceable | web, worker, cron | A new release, rolled out | Moves to another machine |
| Pinned compute | vps | In place: start, stop, resize, snapshot | Waits, or restores from a snapshot |
| Data | database, cache, bucket, volume | In place, with backups | Promotes a replica, or restores |

**Where something runs is placement, not a level in the tree.** A resource names a pool: the community, an organization's servers, or machines the platform owns. An EC2 instance running our agent is already a machine, as the builder shows, so AWS fits as a pool. The scheduler's `Strategy` interface is where this goes.

**A push is one batch.** One push creates one release for each resource that changed, sharing a batch id, so a project can be rolled back as a whole or one resource at a time.

**Words.** "Deployment" already means a whole app in the API and dashboard, so the immutable version is a **release**. Dashboard labels stay friendly: Service, Database, VPS.

**Migration is additive.** `workloads` becomes the resource-in-an-environment row, gaining `project_id`, `environment_id` and a `spec` column for what differs by kind. `instances` stays as copies, and `builds` stays. New tables: `projects`, `environments`, `releases`, `bindings`. Each existing app becomes a one-resource project with the same name, so its address doesn't change, and `/api/v1/deployments/{name}` keeps working.

## Why

Previews, one address per project, wiring apps together and project-wide rollback all need the environment above the resource. Typed resources with families let a VPS or a database join a project without pretending to be a Git deployment. Detection can then propose databases and buckets as well as apps ([0016](0016-plan-and-apply.md)).

## What it costs

A migration touching 14 files in the control plane, plus the dashboard. Each new kind needs its own lifecycle and billing meter, since today's leases only bill running copies. A project's address needs its own uniqueness rule, which ties in with the apps domain in [Phase 0](../roadmap.md#phase-0-safe-for-strangers).
