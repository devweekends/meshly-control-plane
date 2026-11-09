# 0019. Changing a running app's variables

Status: Accepted · 2026-11-09

## Problem

A variable couldn't be changed after deploy. The only fix for a wrong value was deleting the app. [Import](0013-detect-apps-before-building.md) makes this matter more, because it fills some values in for you.

A container keeps the values it started with, and the agent keeps an existing container whatever its spec says.

## Options

| Option | Good | Problem |
|---|---|---|
| The agent restarts containers in place | Simple to describe | A gap for visitors, nothing to go back to, and agent changes on every machine |
| New copies, through the redeploy we already have | No gap, goes back by itself, no agent change | A copy can now be out of date for a second reason besides its build |
| A full release table ([0015](0015-project-data-model.md)) | The right end state | A large migration before anyone can fix a typo |

For values built into the app, we also looked at when to change them:

| Option | Problem |
|---|---|
| Save the new values at once, then build | If the build fails, the app's values no longer match what it runs |
| Save them when the build succeeds | None: until then, nothing about the app has changed |

## Decision

- Each change has a number (`workloads.config_rev`), and each copy records the one it started with. A copy is old if its build or its number differs, and the redeploy replaces it.
- The previous variables and secrets are kept until the change is done. If a new copy fails, or doesn't serve within 15 minutes, the app goes back to them.
- A variable with a build-time name (`VITE_…`, `NEXT_PUBLIC_…` and the like) builds the commit the app already runs, so no new code goes out with it. The change is carried by the build and made only if it succeeds. A switch asks for the same for any other variable the build reads.
- An app whose first build failed has no image, so any change builds it.
- A community app's API key is held by the control plane, so changing only its value replaces no copies.
- A secret keeps its id through a change, so running copies' stand-in tokens keep working.
- A secret sent with no value keeps the one it has. Its host can't change unless the key is entered again: a secret can't be read back, so otherwise anyone able to edit the app could send the key to a server of their own.
- One change at a time: another is refused while one is being applied or a build is running.

## Checked

On real containers and a real Piko (2026-11-09), with a request every 100 ms and a copy on each of two local machines:

- Changing a variable and a secret: 87 requests, all answered, moving from the old value to the new one with no gap.
- A value that stops the app from starting: 134 requests, all answered by the old copy, and the app back on its old values with the reason on its page.

Builds for a change are covered by tests with a fake builder, not a real one.

## What it costs

- During a change, old and new copies serve side by side with different values.
- A change that needs a build waits for a builder.
- A variable the build reads without a build-time name needs the switch, because we can't tell.
- `PORT` on an app from source can't be changed yet: it decides where traffic goes, and running copies listen on the old one.
