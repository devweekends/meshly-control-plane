# 0033. The CLI is called meshly

Status: Accepted · 2026-11-23

## Problem

The command people type was `ccloud`, from the project's working name, Community Cloud. The product is Meshly: the website, the desktop app and the dashboard say so, and the command didn't. Renaming it touches things that already run:

- the live server's automatic deploy (`meshly-deploy`) accepts a release only when its files have the names it knows, including `ccloud-linux-amd64`, and refuses any other;
- the servers that joined before (meshly-amd-1, meshly-amd-2, the builder, a laptop in WSL) run their agent as the `ccloud-agent` service, with `/etc/ccloud` and `/var/lib/ccloud-agent`;
- people have `ccloud` installed, a saved login in `~/.config/ccloud`, and links to `/download/ccloud-…`.

## Options

| Option | Good | Problem |
|---|---|---|
| Rename everything at once, files and services included | One name everywhere | The next release stops deploying, since the installed `meshly-deploy` refuses `meshly-*` files; the running servers' agents would have to be moved by hand |
| Keep `ccloud` | Nothing breaks | The command keeps a name the product doesn't use |
| **Rename the command and what people see now; keep the old names working where things already run** | Nothing running breaks; new servers and new installs get the new names | For a while two names exist side by side, and the release files switch in a later step |

## Decision

- **The command is `meshly`** (`cmd/meshly`): every help text, error and command the dashboard shows (`sudo meshly join …`, `meshly login`, `meshly ssh NAME`, the `ProxyCommand` for `~/.ssh/config`).
- **Downloads are offered as `meshly-linux-amd64` and so on.** The control plane finds each file under either name, so old `ccloud-…` links keep working and a release may carry either.
- **Releases keep the `ccloud-*` file names for now.** The repository's `meshly-deploy` accepts both names; once it is installed on the server, a later change switches the files to `meshly-*` ([operations](../operations.md#renaming-the-clis-files)).
- **New servers** get the `meshly-agent` service, `/usr/local/bin/meshly-agent`, `/etc/meshly-agent/agent.env` and `/var/lib/meshly-server`. Not `/var/lib/meshly-agent`: the desktop app's agent in WSL keeps its identity there, and two agents on one machine must not share one.
- **A server that joined with ccloud** keeps `ccloud-agent` where it is: `meshly` sees its service and manages it there.
- **A saved login** under `~/.config/ccloud` is still read; the next one is saved under `~/.config/meshly`.
- Decisions and incidents written before keep saying `ccloud`: they are what happened.

## Why

The name people type should be the product's. Doing it in steps keeps every running piece working: the automatic deploy, the servers' agents, people's installed commands and links. The only manual step left is installing the new `meshly-deploy` on the server, which is safe to do at any time.

Checked on 2026-11-23:

- `TestCLIDownloadsUnderEitherName`: `meshly-linux-amd64` and `ccloud-linux-amd64` both serve a file stored under the old name, both names serve one stored under the new name, unknown names are 404, and the dashboard is told the `meshly-*` files are there.
- The join, organization and VPS tests now expect `sudo meshly join …` and `meshly ssh …`.
- `go vet`, the control plane and agent tests, and `tsc` pass. The CLI builds for Linux, macOS and Windows.

## What it costs

- **Two names for a while,** in the release files and on the servers that joined before.
- **One manual step on the main server** (installing the new `meshly-deploy`), then a small change to switch the release files.
- **People with `ccloud` installed keep it until they download `meshly`.** Their `~/.ssh/config` blocks say `ProxyCommand ccloud ssh --stdio …` and keep working only while `ccloud` is still on their computer.
