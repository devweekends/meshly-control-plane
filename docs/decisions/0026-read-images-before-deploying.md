# 0026. Read an image's details before deploying it

Status: Accepted · 2026-11-18

## Problem

Two image deploys were accepted and then broke in ways their owners couldn't see:

- **2026-11-11:** `docker.io/arm64v8/nginx:alpine` was accepted and failed after 23 s on two machines with `no image found in image index for architecture "amd64"`. Every machine we have, and the builder, is x86 (`linux/amd64`).
- **2026-11-18:** `roastanas` (`minorsoft/roasted-api:latest`) was deployed with port 80. The image declares `EXPOSE 47300` and its app listens there. Image apps get no `PORT` variable, so nothing ever answered on port 80, no tunnel opened, and visitors got 502 Bad Gateway ([incident](../incidents/2026-11-18-image-port-mismatch-502.md)).

Both facts were in the registry all along: an image's index lists the platforms it is built for, and its config lists the ports it declares.

## Options

Where to find out:

| Option | Good | Problem |
|---|---|---|
| Read the manifest and config from the registry at deploy (chosen) | A few KB, a second or two, no machine involved, and the answer comes before anything is saved | Docker Hub counts the manifest reads as a pull |
| Pull the image on a machine and run `podman inspect` | Exactly what a machine would see | Downloads hundreds of MB to learn one number, takes minutes, and needs a free machine |
| Let the machine report the failure | Nothing new to build | What we had: the owner learns afterwards, from a log line or a 502 |
| Leave it to the owner | Nothing to build | The owner of `roastanas` typed 80 because the form said 80 |

What to do with a port the image doesn't declare:

| Option | Problem |
|---|---|
| Refuse the deploy | `EXPOSE` is a note, not a rule: an app may listen somewhere else (from a variable, say), and its owner may know that |
| Use the image's port instead, quietly | Changes what the owner asked for behind their back |
| Fill the form in from the image, and deploy what was asked with a warning (chosen) | A warning can be ignored |

What to do with an image that has no `linux/amd64` build: refuse it. It cannot start on any machine we have, so a warning would only delay the same failure. A Windows-only image is the same case.

Also turned down:

- **Setting `PORT` for image apps**, the way apps from source get it. Many images ignore it, and an image that does read it might change in ways its owner doesn't expect. The source-app rule stays as it is ([2026-11-07](../incidents/2026-11-07-app-port-mismatch.md)).
- **Arm machines now.** Postponed on 2026-11-07 (Oracle's free Arm machines had no capacity); see the roadmap's "Later".
- **Keeping image details in the database.** What was read at a digest never changes, so memory is enough: after a restart an image is read once more.

## Decision

- `internal/cp/imageinspect.go` builds on the registry client in `images.go` (anonymous Bearer token, public addresses only, 10 s a request). After the tag's digest (a HEAD request, which Docker Hub doesn't count), it GETs the manifest at that digest. For a multi-platform index it lists the platforms, skipping build attestations (`unknown/unknown`), and GETs the `linux/amd64` manifest. Then it GETs that build's config blob, following the redirect to Docker Hub's CDN. Every body is checked against its digest, so a registry can't answer for another image. All of it has 8 s.
- What was read is kept in memory by registry, repository and digest (500 images).
- **No `linux/amd64` build:** refused with a plain message (400) on deploy, on creating a job or changing its image, and on Redeploy, where the app keeps the build it runs.
- **A port the image doesn't declare:** deployed as asked, and the answer carries `warnings`, which the app's page shows until dismissed. Redeploy warns the same way when a new build declares another port.
- **The deploy form** asks `GET /api/v1/images/inspect` as the image is typed: it fills in the port when the image declares exactly one TCP port, and warns while the typed port isn't one the image declares. Each person may look up 20 images at once, then one every 2 seconds.
- **A registry that can't be asked or answers oddly** (a private image, an unknown tag, a registry that is down): the deploy goes ahead as before, and the control plane logs it.
- **Images in our own registry** are not read: the builder makes amd64 images, and the registry gate wants a token.
- **Import** (`internal/detect/platform.go`) warns when a repository pins ARM: `FROM --platform=linux/arm64`, an `arm64v8/` or `arm32v7/` base image, a Dockerfile or shell script that downloads only an `arm64`/`aarch64` build (unless the same file also names x86, as a script that picks by machine does), or `platform: linux/arm…` in a compose file. `RulesVersion` went to 2, so repositories looked at under the old rules are read again.

## Why

The facts are small, public, and already in the registry. Reading them costs a few requests once per build, and saves a failed deploy or a silent 502.

## What it costs

- **Docker Hub's anonymous pull limit.** Each new build read costs one pull for the control plane's address (manifest GETs count; HEADs and blobs don't). Keeping results by digest makes that once per build, and the form's look-ups are rate-limited, but a busy day could still reach the limit. Then the check is skipped, never the deploy. A Docker Hub account for the control plane would raise the limit.
- A deploy can take up to 8 s longer when a registry is slow.
- Private images aren't read, so they get no port help and no CPU check until we support registry logins.
- `EXPOSE` can be wrong or missing. With none, we say nothing and the owner's port stands.
- We read labels, not code: an index that says amd64 for an ARM program gets through.
- The port of a running image app still can't be changed from the dashboard. A wrong one means deploying again, or a fix in the database as on 2026-11-18.

## Checked

- Tests with fake registries (`httptest`): an ARM-only index, a multi-platform index, a single manifest, Windows only, no ports, several ports, bytes that don't match their digest, a registry that is down, and a second look that costs no pull. API tests cover look-ups, deploys (refused, warned, allowed when the registry can't be asked), jobs, and Redeploy. Import tests cover each ARM pattern, and files that must not be flagged.
- Against the real registries on the local stack, in the browser (2026-11-18):
  - `minorsoft/roasted-api:latest`: the form filled in port 47300. Typing 80 showed the warning with a "Use 47300" button, and the review step showed it again. Deploying with 80 anyway worked, and the app's page showed the warning until dismissed.
  - `docker.io/arm64v8/nginx:alpine`: the form said "This image is built only for ARM (arm64). Our machines are x86 (amd64), so it can't run here." and wouldn't continue. A direct `POST /api/v1/deployments` got 400 with the same words, and the control plane logged the refusal.
  - `nginx:alpine` (8 platforms) and `traefik/whoami:v1.10` gave port 80; `ghcr.io/home-assistant/home-assistant:stable` was read through GitHub's own token service (no `EXPOSE`, so no port); an unknown tag gave a note and no error.
  - A first read took 3 to 4 s from here. A second look at the same build took about 1.5 s: only the tag's HEAD, with the details from memory.
- Not checked: the import page's ARM warnings against a real repository (only the tests), and Redeploy against a real registry.
