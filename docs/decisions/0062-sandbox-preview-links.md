# 0062. Preview links: a sandbox's port gets a link anyone can open

Status: Accepted · 2026-12-30 · Builds on [0046](0046-agent-sandboxes.md) (agent sandboxes), [0036](0036-vps-links-and-domains.md) (VPS links) and [0042](0042-vps-link-allow-lists.md) (allow lists) · Research: `reports/Sandbox billing and missing features.md` · Code: `internal/cp/sandboxpreview.go`, `links.go`, `sandboxes.go`; `internal/labguest/sandbox_dial.go`; `internal/agent/sandboxes.go`; `web/src/pages/sandboxes.tsx`; `sdk/labs-js/src/sandbox.ts`, `sdk/labs-js/mcp/server.ts`; `sdk/python/meshly/_sandboxes.py`, `_aio.py`

## Problem

An agent builds a website or an app in its sandbox and starts it: `npm run dev`, `python -m http.server`, a Streamlit app. Then it wants to show it to its person. Today it can't: the sandbox has no address anyone can reach, and the person can only see a screenshot. Every sandbox seller we compared gives a link instead: E2B's `getHost(port)`, Daytona's and Vercel Sandbox's preview URLs, Modal's tunnels, Cloudflare's `exposePort`.

A sandbox is harder to reach than a VPS. A VPS has its own network namespace on its machine, and a VPS link (0036) dials the port inside it. A sandbox without internet has no network at all: its network card is down, with no address.

## Options

**How a visit reaches the port:**

1. **Through the network card.** Give every sandbox an address on its machine and route visits to it. That changes what "no internet" means (0049), and needs the card even for sandboxes that never share a port.
2. **Through the guest agent** (chosen). The control plane already reaches every sandbox's guest agent: runs and files go over vsock through the machine's agent tunnel (0046). A new guest op, `dial`, joins that stream to a port on the sandbox's own loopback. Nothing about the sandbox's network changes, and the agent on the machine needs no new code: it pipes the stream as it does for runs.

**Where the links live:**

1. **A new address setting** just for previews. The operator would need another nginx rule and maybe another certificate.
2. **VPS links' shape** (chosen): `https://{port}-{name}.meshlycloud.com/`, from `VPS_LINK_URL`. The same nginx rule and certificate carry both. A preview's name in the link is `sbx` and 29 random letters and digits: 32 characters, longer than any VPS name may be (30), so the two never blur.

**Who may open one:**

1. **Only with a token** in a header or cookie. Safer, but a person can't just click the link.
2. **Anyone with the link** (chosen), as E2B and Vercel do. The link has about 150 random bits, so it can't be guessed, and each port has its own. Closing a preview takes its link away; shared again, the port gets a new one. An owner who wants more can limit it to some addresses (0042's allow lists), where the platform knows its visitors' addresses.

## Decision

**Sharing a port:** `POST /sandbox/v1/sandboxes/{id}/previews` with `{"port": 5173}`, or the globe button on the dashboard's Sandboxes page.

- It answers `{"port", "url", "dev"?, "allow"?}`. Sharing a shared port again keeps its link and changes `dev` (and `allow`, when given).
- `dev: true` is for a dev server (Vite, webpack) that answers only `localhost`: it is asked for with `localhost:PORT` as the host, as with VPS links.
- A running or paused sandbox may share ports; one still starting answers 409 `not_ready`, an ended one 410 `gone`. At most 10 ports per sandbox (409 `conflict`).
- A platform without `VPS_LINK_URL`, a machine whose lab tools are too old, or an allow list where visitors' addresses aren't known: 409 `not_supported`.
- `GET .../previews` lists them; `DELETE .../previews/{port}` closes one, and its link stops working at once. A sandbox's view carries `previews` while it is starting, running or paused.

**A visit:** the control plane matches the host to a preview, checks its sandbox and its allow list, and carries the visit like a VPS link's (a reverse proxy: HTTP, WebSockets, server-sent events). Each connection is a lab stream to the sandbox's guest agent (`who: "preview"`) on which the control plane sends `{"op": "dial", "port": N}`. The guest connects to `127.0.0.1:N`, or `[::1]:N` for a program that listens only there (Node may), answers `{"ok": true}`, and then the stream carries that connection's bytes both ways. The guest dials only its own loopback, never another address.

Pages in plain words, as for VPS links:

- Paused or starting: 503 "This preview's sandbox is paused" (or "starting"), with `Retry-After`. The link works again, at the same address, once the sandbox runs.
- Nothing listening: 502 "Nothing answers on port N of this sandbox".
- Not HTTP: 502 "Port N of this sandbox isn't a website".
- A sandbox started before its machine could dial: "This sandbox can't show previews".
- Ended, closed, or no such link: 404 "No preview here". The control plane deletes an ended sandbox's previews on its next labs round.

**On the machine:** the agent says `"sandbox_preview": true` in its host report when its guest agent's program carries the mark `labguest/sandbox-dial/v1`. Templates are keyed by the guest agent's program, so updated lab tools remake them with the new guest agent.

**In the SDKs and the MCP server:**

- JavaScript: `sandbox.preview(port, { dev, allow })`, `previews()` and `closePreview(port)`.
- Python: `preview(port, dev=..., allow=...)`, `list_previews()`, `close_preview(port)` and the `previews` property, sync and async.
- MCP: `sandbox_preview` and `sandbox_close_preview`. The server's instructions tell the agent to start its server in the background, then share its port and give the link to its person.
- Closing a port that isn't shared is fine in each.

**For the operator** ([operations](../operations.md)): nothing new beyond VPS links. The nginx rule `~^[0-9]+-[a-z][a-z0-9-]*\.meshlycloud\.com$` already matches preview names.

## Measured

Unit tests, run by CI: `internal/labguest/sandbox_dial_test.go`, `internal/cp/sandboxpreview_test.go`; the SDKs' fakes and tests (`sdk/labs-js/test`, `sdk/python/tests`).

- **Guest agent:** bytes both ways; a program only on `::1`; bytes sent right behind the request line; "nothing answers"; bad ports; the mark in `ping`.
- **Control plane:** the link shape (preview names and VPS names never pass for each other; name before port too); `not_ready`, `not_supported` (machine and platform), bad input; a visit through the real guest agent behind a fake tunnel, with the visitor's host, a dev server's `localhost`, and a WebSocket; previews in the sandbox's view, the list and the dashboard; another person's key can't share or close; "nothing answers"; the wrong port or a made-up name; ten at most; closing, and a new link when shared again; the paused page; ended: 404, 410, and the names deleted.

Not yet tried on a real Firecracker machine.

## Not yet

- **A token instead of an open link**, for previews that must stay private without an address list.
- **Custom domains** for a preview, as VPS ports have.
- **Counting visits and bytes**, and billing them if previews are used to host sites.
