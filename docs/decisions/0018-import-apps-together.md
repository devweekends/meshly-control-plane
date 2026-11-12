# 0018. Apps imported together are created together

Status: Accepted · 2026-11-09

## Problem

A repository can hold a backend and a frontend. Importing both makes two deployments, and the second can fail: its name may be taken, or a value may be wrong. Half a project still costs credits and still has to be cleaned up.

The two also need to stay known as one project. Without that, the dashboard shows two unrelated apps, and a later move to real projects ([0015](0015-project-data-model.md)) has to guess which belong together.

## Options

| Option | Good | Problem |
|---|---|---|
| The browser creates them one at a time | No server work | A closed tab or a taken name leaves half a project |
| The server creates them, and deletes the first if the second fails | Simple to add | A crash between the two leaves it behind; for a moment the first is real and can be scheduled |
| One database transaction for all of them | Both or neither, including across a crash | The create path had to be split into checking and saving |
| Build the full project model first | The right end state | Holds up the import screen for a large migration |

## Decision

- `POST /api/v1/imports` checks every app first, then saves them all in one transaction. Any problem means nothing is created: no workload, secret or build.
- Apps from one branch are pinned to the same commit, even if someone pushes while they are being created.
- Each gets a `project` label on its `workloads` row. It is one column, not the data model in 0015, and it's what that migration will read.
- Addresses come from names, so the order the apps are created in doesn't matter. Each app's variables are set before anything is built.

## What it costs

`createWorkload` is now `prepareWorkload` plus `saveWorkload`. A taken name is only found when saving, so the whole import is rolled back rather than reported one app at a time.

Credits are not checked at import, the same as a single deploy: nothing on the platform stops an app for lack of credits yet.
