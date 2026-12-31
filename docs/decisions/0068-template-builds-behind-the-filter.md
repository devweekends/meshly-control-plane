# 0068. Template builds behind the filter: their own network, never the machine's

Status: Accepted · 2026-12-30 · Fixes what [0065](0065-sandbox-templates-from-a-dockerfile.md) and [0046](0046-agent-sandboxes.md) left open; builds on [0049](0049-sandbox-internet.md) (the sandboxes' filter) · Code: `internal/agent/buildnet.go`, `labs.go` (`bake`), `sandboxdockerfile.go` (`bakeDockerfile`); tests in `buildnet_test.go`, `labs_test.go`

## Problem

A sandbox has no network, or only the websites its filter allows (0049). But the template it starts from is made on the machine, and the person who makes a template writes what runs there:

1. **A custom template's packages and build script** (0046) ran in `podman run --network host`: on the machine's own network.
2. **A Dockerfile's `RUN` lines** (0065) ran in `podman build --network host`: the same.
3. **The images both start from** are pulled by Podman on the machine. The image's name says which registry: `192.168.1.10:5000/tools:1` makes the machine fetch from a computer on its owner's network.

So a template's maker could reach the machine owner's home or office network: a router's admin page, a printer, a NAS, a company's internal registry with no password, the machine's own services, or a cloud's metadata address (`169.254.169.254`, which hands out the server's keys). The filter that guards sandboxes didn't see any of it. Only machines the admin trusts run sandboxes, so the risk was small, but it had to be fixed before strangers make templates.

## Options

- *Build in a network namespace of its own, behind the sandboxes' filter* (chosen). The filter is already written, tested and in use: public websites by name on ports 80 and 443, never a private address. A build's containers join a namespace where the filter is the only thing they can reach.
- *Only admins may make templates.* Simple, but it takes away a feature people use, and an admin's typo is just as bad.
- *Build inside a throwaway Firecracker VM.* The strongest wall (a build could not touch the machine's kernel either), but it needs Podman inside a VM image, a disk for its layers, and minutes more per build. It can come later; the network is the hole that matters now.

**Podman's own downloads** (images, a Dockerfile's `ADD` URLs, `COPY --from` images) are made by Podman itself, not by the build's containers. Three ways to check them:

- *Run Podman in the build's namespace too, with a proxy there* (chosen). `nsenter --net` puts Podman's pulls and builds in the namespace, where the only thing it can reach is the filter. Podman gets `HTTPS_PROXY` and `HTTP_PROXY` on the filter's address; the filter looks each name up and dials only a public address. Go programs skip a proxy for `localhost` and `127.0.0.1` on purpose, but there that is the namespace's own loopback, where nothing listens. The check and the connection use the same address, so a name that answers public once and private the next time (DNS rebinding) can't slip through.
- *A proxy on the machine's loopback.* Podman would still connect directly to `localhost:7070/x:1` (the agent's own API, say), since Go skips proxies for loopback.
- *Look each image's registry up before the pull.* Podman looks it up again, so a rebinding name passes, and `ADD` URLs and `COPY --from` images are easy to miss.

## Decision

**Every bake** (a custom template's packages and script, a Dockerfile's build, and a built-in template's packages) gets, the first time it pulls or runs something:

- **A network namespace** `cclab-b<hash>`, made as a sandbox's is: one TAP device, the filter's address `10.66.0.1` on it, and nothing else. No default route, no other address.
- **The filter** in it, allowing every website (`*`): a name server on port 53, and ports 80 and 443 joined by name to public addresses only. The build's containers run with `--network ns:/run/netns/cclab-b…`, `--dns 10.66.0.1` and `--http-proxy=false`.
- **Podman in it too:** its pulls, runs and builds start with `nsenter --net=/run/netns/cclab-b… --`, and get `HTTPS_PROXY` and `HTTP_PROXY` set to the filter's proxy, `10.66.0.1:3128` (any proxy the machine had is replaced). The proxy takes `CONNECT` to a name on port 443, or a plain `GET` of `http://name/…` on port 80 (sent on with `Connection: close` and no proxy headers). An address, another port, `localhost`, another method, or a name with only private addresses is refused.
- **Wider limits than a sandbox's,** since an image or a model's packages can be gigabytes: 512 connections at once, 100 MB a second, 100 GB in all.

Image checks, `create`, `commit` and `export` don't use the network and run as before. When the bake ends, the proxy, the filter and the namespace go. A crash's leftovers start with `cclab-`, so the agent removes them when it starts, as it does its labs'. If the network can't be made, nothing is pulled or run: the bake fails, it never falls back to the machine's network.

**What a build's maker sees:** the names the filter turned away go in the build's failure ("its filter turned away: …; a build reaches only public websites, by name, on ports 80 and 443"), and in a Dockerfile build's output.

## What it doesn't do

- **The build still runs on the machine's kernel**, in a Podman container. A kernel bug could still let it out. A throwaway VM would stop that (later).
- **Only ports 80 and 443, by name.** A build can't use `git` over SSH, a registry on another port, or a website by its address. Package managers, `pip`, `npm`, `go` and `git` over HTTPS work.
- **Local images still work by name:** a template can start `FROM localhost/…`, an image already on the machine (another template's, if its name is known; those names are hashes of what they were built from).
- **A registry mirror on the owner's network** (in the machine's `registries.conf`) is refused like any private address.
- **A machine's owner doesn't choose whether builds get the internet,** as they do for sandboxes (`meshly labs internet on`): a template needs its packages. Builds only ever reach public websites.

## Measured

Unit tests, run by CI: `internal/agent/buildnet_test.go` (also run natively on Windows in a copy of the filter's files): the proxy joins a public website end to end over CONNECT, sends a plain GET on as the website's own request without proxy headers, and refuses a name with only private addresses, an address, `localhost`, other ports and other methods; it dials only public addresses; the turned-away names go in the error; the run arguments and Podman's environment. `internal/agent/labs_test.go`: a bake's script runs with the build's namespace, name server and no proxy variables, its pull goes through the proxy, a failed network stops it before anything is pulled or run, nothing runs with `--network host`, and a Dockerfile's build does the same.

Not yet tried on a real machine. The parts to try first: Podman under `nsenter --net` with `--network ns:…` and `--dns` on the machines' Podman (4.9 on Ubuntu 24.04), and pulls from Docker Hub, GHCR and Quay through the proxy.
