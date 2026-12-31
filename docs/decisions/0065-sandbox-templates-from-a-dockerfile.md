# 0065. Sandbox templates from a Dockerfile: built once on a machine, started in a second

Status: Accepted · 2026-12-30 · Builds on [0046](0046-agent-sandboxes.md) (agent sandboxes and their templates), [0049](0049-sandbox-internet.md) (a sandbox's internet) and [0061](0061-pause-and-resume-sandboxes.md) (snapshots) · Research: `reports/Sandbox billing and missing features.md` · Code: `internal/cp/sandboxtemplates.go`, `sandboxes.go`, `labs.go`, `store.go`; `internal/agent/sandboxdockerfile.go`, `labs.go`; `internal/labguest/sandbox_env.go`, `server.go`; `web/src/pages/sandboxes.tsx`; `sdk/labs-js/src/sandbox.ts`, `sdk/labs-js/mcp/server.ts`; `sdk/python/meshly/_sandboxes.py`, `_aio.py`

## Problem

A sandbox starts from a template (0046): a built-in one (base, python, node, browser), or a custom one made from an image, a list of packages and a build script. That covers small jobs. It doesn't cover a real project.

1. **A project's setup is a Dockerfile.** Teams already describe their tools that way: a base image, `RUN` lines, files copied in, `ENV` lines. Rewriting that as one shell script is slow and gets things wrong.
2. **A custom template has no name.** Code has to send the same image, packages and script on every create, and a typo makes a new template that builds for minutes.
3. **A sandbox can't start with a program already running.** An agent that needs a database or a dev server waits for it on every sandbox, though the template's snapshot (0046) could hold it running.
4. **A broken change breaks every sandbox.** A custom template that fails to build fails the sandboxes that asked for it. There is no version that worked before to fall back to.

Every seller of agent sandboxes we looked at takes a Dockerfile (E2B, Daytona, Modal, Runloop and others). Several let a template start a program before its snapshot, so sandboxes start with it running (E2B's start and ready commands).

## Options

**Where the image is built:**

1. **On the control plane**, then pushed to a registry that machines pull from. We have no registry, the control plane is a small server, and every build would run strangers' `RUN` lines next to the database.
2. **On a machine that runs sandboxes** (chosen). It has Podman already (0046 makes every template's disk with it). It builds once and keeps the image, its disk and its snapshot. Other machines build it again on their first sandbox from it, as they do any custom template today.
3. **In a throwaway VM.** Safest, and the right place in the end (see "What it doesn't do"). It needs a builder image with Podman inside a microVM, which we haven't made.

**How a build runs:** as a session of its own (chosen), a lab session of kind `build` that makes the template and starts no VM. Its progress, failure and machine come for free from what sessions already do. The other way, building on the first sandbox, would make the person's first sandbox wait minutes and fail when the Dockerfile is wrong.

**Versions:** each change is a new version, kept beside the old ones (chosen). Sandboxes get the newest one that built. A version that fails leaves the one before in use.

## Decision

**Keeping one:** `PUT /sandbox/v1/templates/{name}` with `{"dockerfile", "files"?, "description"?, "memory_mb"?, "cpus"?, "start"?, "ready"?}`. It answers 202 with the template, its new version building.

- `name`: lower-case letters, digits and `-`, starting with a letter, at most 40. Not a built-in one's.
- `dockerfile`: at most 64 KiB. Each `FROM` names an image pinned by tag or digest (not `latest`), or an earlier stage; no build arguments in a `FROM`; the last stage not `scratch`. `COPY` and `ADD` with no files to copy are refused with a hint.
- `files`: text files beside the Dockerfile, by relative path, for its `COPY` and `ADD` lines. At most 100, 1 MiB in all; no `..`, no absolute path, not `Dockerfile`.
- `start`: a command started in the background in `/work` (its output in `/var/log/meshly-start.log`) before the snapshot. `ready`: a command tried each second, for up to 2 minutes, until it succeeds. Each at most 4 KiB. The build fails if `ready` never succeeds.
- At most 20 templates a person, 30 builds a day, one build at a time per template (409 `conflict`). The 10 newest versions are kept, and the one in use. Builds cost nothing.
- With no machine that can build (`machines.sandbox_dockerfile`): 503 `no_capacity`.

**Seeing them:** `GET /sandbox/v1/templates` lists the built-in templates (`kind: "built-in"`), then the person's (`kind: "yours"`) with their `state`, `version` (the one sandboxes get) and `latest` (the newest, which may be building or have failed). `GET /templates/{name}` adds the Dockerfile, the files, start and ready, the end of the newest build's output (`log`, 16 KiB) and every version kept. `DELETE /templates/{name}` deletes it and ends a build that runs. The dashboard has the same at `/api/v1/sandbox-templates`.

**Using one:** `POST /sandboxes` with `"template": "my-app"` (the newest version that built) or `"my-app:3"`. A template with no version built yet, or a pinned one that isn't, answers 409 `not_ready`, field `template`. The sandbox's view says `"template": "my-app:3"` and its base image.

**A version's state** comes from its build session: `building` while it starts, `ready` once the control plane got its ready report (`built_at`), `failed` when it failed or ended first (with its error). A build that takes more than 40 minutes fails.

**Where it runs:** the build goes to a machine that runs sandboxes and says `sandbox_dockerfile` (the agent says it once it is up to date). Each version remembers the last 8 machines that built it or ran a sandbox from it, newest first, and placement tries those first: they have its image and snapshot. Another machine builds it on its first sandbox there, so that sandbox may wait minutes (its start may take up to 40 minutes).

**On the machine** (`internal/agent/sandboxdockerfile.go`):

- The build's spec carries `template_only` and one machine with `dockerfile` and `files`. The agent makes the template as a sandbox's first start would (image, boot, setup with start and ready, snapshot), reports `ready` with the build's output, and starts no VM.
- It writes the files and the Dockerfile into a folder of its own and runs `podman build --network host --platform linux/ARCH`, for at most 30 minutes. The image is tagged by the SHA-256 of the CPU type, the Dockerfile and the files, so the same build is done once per machine. The Dockerfile and files count in the template's key.
- The image's `ENV` lines go in the disk at `etc/meshly/image.env` (but `HOME`, `USER` and `LOGNAME`). This happens for every disk, a built-in template's too.

**In the guest** (`internal/labguest`): every command and terminal gets its environment in this order, one value per name, the later winning: the guest's defaults (`PATH`, `HOME`...), the image's `ENV`, then the sandbox's own (API keys' placeholders, 0063), then the command's own `env`.

**In the SDKs and the MCP server:**

- JavaScript: `sandboxes.buildTemplate(name, {dockerfile, files, start, ready, memoryMb, cpus})` waits for the build and throws `TemplateBuildError` (with the template and its log) when it fails. `getTemplate(name)` and `deleteTemplate(name)`; `templates()` lists both kinds.
- Python: `build_template(name, dockerfile, ...)`, `template(name)`, `delete_template(name)` and `TemplateBuildError`, sync and async.
- MCP: `sandbox_build_template` (waits up to 10 minutes by default, and answers the error and the end of the output when the build fails); `sandbox_templates` lists the person's templates too, and with a name shows one and waits for its build; `sandbox_create` takes one by name.
- The dashboard's Sandboxes page has "Your templates": the list, a new template or version (name, Dockerfile, files, start, ready, memory), each build's output, and delete. Ready ones show in the quick start's picker.

## What it doesn't do

- **The build uses the machine's network.** `podman build --network host` runs the `RUN` lines on the machine itself, as a custom template's build script does (0046). The web filter (0049) doesn't check it, so a `RUN` line could reach the machine's home or office network. Only machines the admin trusts run sandboxes, so the risk is small today. It must be fixed before strangers can make templates: build in a network namespace behind the filter, or in a throwaway VM. (Fixed by [0068](0068-template-builds-behind-the-filter.md): builds and their image pulls now go through the filter.)
- **The image needs bash.** The guest runs commands with `bash -c`. An Alpine or distroless image fails at its setup.
- **`CMD`, `ENTRYPOINT`, `USER`, `WORKDIR`, `EXPOSE` and `VOLUME` are ignored.** The guest agent is the VM's first program, and commands run as root in `/work`. `start` is how to have a program running.
- **Text files only, and no build arguments.** A binary file goes in through a `RUN` line that downloads it.
- **No registry.** Each machine builds the image itself, from the same Dockerfile. A `RUN` line that gets something different each time (the newest of a package) can give two machines two different templates.
- **Builds aren't billed,** and the 30 a day are the only limit on them.
- **Templates are a person's own.** An organization can't share one among its members yet.

## Measured

Unit tests, run by CI: `internal/cp/sandboxtemplates_test.go`, `internal/agent/sandboxdockerfile_test.go`, `internal/labguest/sandbox_env_test.go`; the SDKs' fakes and tests. The pure parts of the control plane's and the agent's tests were also run on Windows, outside their packages' Linux-only parts.

- **Control plane:** Dockerfiles that pass and fail (pinned bases, stages, scratch, build arguments, continued lines, `COPY` with no files); file paths and names refused; start and ready quoted into the setup; then with Postgres: no machine that can build (503), a built-in's name and an unpinned base (400), version 1 building and a second build at once (409), a sandbox before its build (409 `not_ready`), the build's spec sent to the machine (`template_only`, the Dockerfile and files), its ready report marking the version built and ending its session, a sandbox from it going to that machine, a failed version 2 with the one before still in use, a pinned version that failed, another person neither reading nor starting it, the dashboard's list, and delete.
- **Agent:** the build folder holding the Dockerfile and the files, paths that leave it refused; the image named by its content; the template key counting the Dockerfile; the image's `ENV` written down; a build's output kept from its end, from a whole line.
- **Guest:** a run getting the image's `ENV`, the sandbox's own winning; one value per name.

Not yet tried on a real Firecracker machine.

## Not yet

- **Building behind the filter, or in a throwaway VM** (the risk above).
- **Sharing a template** with an organization, or making one public.
- **Binary files and build arguments.**
- **A registry**, so a machine pulls a built image instead of building it again.
- **A template from a sandbox:** saving a running sandbox as a new template.
