# 0013. Detect apps from the repository before building

Status: Accepted · 2026-11-09

## Problem

Our deploy form asked for the folder, commands and port by hand. The control plane only checked the URL's format and asked GitHub for the commit. The first thing to read the code was the builder, after Deploy was clicked, and only in one folder. On a repository with apps in subfolders and Folder left empty, the build failed only once it had run.

Vercel's import screen shows the apps in a repository before anything is built.

## What Vercel actually does

We read its open-source detection code (`vercel/vercel`, `packages/fs-detectors` and `packages/frameworks`) on 2026-11-08. It isn't prediction; it is fixed rules run before the build:

- About 75 frameworks, each with simple rules. Express is `express` in `package.json` plus an entry file; Vite is the `vite` package.
- `getProjectPaths` walks the folders 3 levels deep and runs the rules in each.
- Grouping into services relies on fixed folder names: `frontend/`, `apps/web`, `backend/`, `services/*`.
- `assignMountPaths` gives the one frontend `/` and a single backend `/api`.
- It reads existing config in order: `vercel.json`, Railway's, `render.yaml`, `Procfile`, then folder layout.

## Options for reading the repository

| | API, no token | API, with a token | Tarball |
|---|---|---|---|
| Limit | 60 requests an hour per IP, shared by all our users | 5,000 an hour or more | Outside the 60, but GitHub tightened anonymous limits in 2025 without giving numbers |
| Listing a repository | 1 call | 1 call | The whole repository, every time |

## Decision

- A package of its own (`internal/detect`), behind two operations: list the files, read one. The same code works on GitHub and in tests. It only reads: nothing in a repository is built or run to find out what it is.
- One API call lists a commit's files. Files come from `raw.githubusercontent.com`, outside the API's allowance. Manifests are read first, then each app's source, up to 60 files an app and 400 a repository, config-like names first. If the source can't all be read in time, the apps are still shown and the result is marked incomplete.
- Results are kept by commit and rules version, because a commit never changes. Two people asking about one commit share one look.
- The rules follow Railpack's own code, in Railpack's order of languages, because Railpack still does the real build. Group by framework, not folder name, so `client/` and `server/` work too.
- Commands shown are predictions, and are sent to the build only if the owner rewrites them. Railpack stays the one that decides.
- A variable's value never leaves the package, only its name. From an example file we keep only the path of an address, to work out what shape the value takes. From a real committed `.env` we keep only names, and warn.
- An address between apps is filled in only when the code or the example file shows what shape it takes. Otherwise it is left for the owner, because a wrong value is baked in by the build.
- Limits: 12 looks a minute per person after a burst of 10, 4 repositories being read at once, 25 seconds a look.
- A private repository is refused even if the server's token could reach it, so one token can't let everyone on the platform look inside.
- `-github-token` / `GITHUB_TOKEN` gives 5,000 requests an hour. Without it, the last 20 of the 60 are kept for deploys, which ask GitHub for a commit from the same allowance.

## Checked

- `TestMatchesRailpack` holds what Railpack 0.43 actually chose for six generated apps in the 2026-11-06 builder comparison: Express, NestJS, Next.js, Vite, Django and Rails. Laravel's build failed in that comparison, so it has no result to compare with. The test compares against those recorded results, and doesn't run Railpack itself.
- On the real `Taimoo-r/Multivendor-ecommerce-application` through the local stack (2026-11-09): both apps found on its `Main` branch, the right frameworks, secret and plain variables, MongoDB and Redis, the disk uploads, and `VITE_API_BASE` filled in without `/api/v1`, because the code adds that itself.

## Not done yet

Reading `meshly.yaml`, `vercel.json`, Railway's config, `render.yaml`, `Procfile` and `docker-compose.yml`. Building a workspace app from the repository root: for now it gets a warning. Having the builder report what Railpack did, and recording when owners override a prediction.

## What it costs

A second source of truth beside Railpack, which can disagree with it. A rule set to maintain, and to re-check when Railpack changes.
