# 0053. A terminal into a sandbox: from the dashboard, or an address its code asks for

Status: Accepted · 2026-12-26 · Builds on [0046](0046-agent-sandboxes.md) (agent sandboxes) and the VPS terminal ([0020](0020-vps-first-version.md)) · Research: `reports/Sandbox billing and missing features.md` · Code: `internal/cp/sandboxterminal.go`, `labs.go`; `web/src/pages/sandboxes.tsx`, `web/src/components/terminal.tsx`; `sdk/labs-js/src/sandbox.ts`, `sdk/python/meshly/_sandboxes.py`

## Problem

While a sandbox (0046) runs, only its code can see in. The code sends commands and reads what they print; a person can't look:

- **Watching an agent at work.** People want to see what their agent does in its computer, as it does it, and step in. Most sandbox sellers give a terminal or SSH for this.
- **Helping it when it is stuck:** a prompt a program waits on, a file to look at by hand, a command to try before the agent does.
- **Programs that need a terminal.** `/exec` runs a command with pipes, not a terminal, so programs that draw a screen (`top`, `vim`, a REPL) don't work there.

VPSs and labs have a terminal in the page. Sandboxes had none.

## Options

**How to get in:**

1. **SSH.** Every tool knows it, but every template would need an SSH server and keys, and a way in from outside: sandbox machines are behind people's routers. Later, if people ask.
2. **A WebSocket the control plane carries to a shell in the sandbox** (chosen), as for a lab: the agent's tunnel already reaches the sandbox's guest, and the guest already opens a terminal for labs (`labguest.OpenPTY`). Nothing changes on the machines.

**How the caller proves who it is:** a browser can't put a key in a WebSocket's headers, and a key in the address ends up in logs and browser history.

- **A ticket** (chosen): code with its key asks for an address and gets a `wss://` one with a ticket in it, which opens one WebSocket, once, within a minute. It works from any page, so the code can hand it to its own user's browser without handing over the key. The dashboard asks for one for its signed-in person the same way. Labs work like this already.
- The dashboard's cookie, as the VPS terminal once used, works only on the dashboard's own site, and not for code.

## Decision

**Asking for a terminal:** `POST /sandbox/v1/sandboxes/{id}/terminals` (with a sandbox key) and `POST /api/v1/sandboxes/{id}/terminals` (the dashboard) answer `{url, expires_at}`.

- The body `{cols, rows}` is optional: 80×24 unless both are given, kept to 10–1000 columns and 2–500 rows.
- A sandbox still starting answers 409 `not_ready`, an ended one 410 `gone`, someone else's 404.
- The ticket is kept only as its hash (`sandbox_tickets`) and works for 60 seconds. Old ones are deleted every hour.

**Opening it:** `GET /sandbox/v1/terminal?ticket=...`, a WebSocket, with no key and from any site.

- A used, late or made-up ticket answers 403; a ticket whose sandbox ended since, 410.
- The shell is `bash -l` as root, in `/root`; the sandbox's files are in `/work`.
- Messages are binary, as for VPS and lab terminals: one type byte, then the payload. 0 is data (typed, or printed), 1 a resize as JSON `{"cols", "rows"}`, 3 the shell's end as JSON `{"code", "reason"}`.
- The sandbox's machine logs who opened it: the key's prefix, or the dashboard person's email.

**What a terminal changes about its sandbox:** nothing.

- Closing a terminal ends its shell, not the sandbox. Several can be open at once.
- A terminal costs nothing more and doesn't keep its sandbox alive. The sandbox still ends at its time limit, at zero credits, or when its code ends it.
- When it ends, an open terminal gets an end message with code -1 and why: "The sandbox ended: its time was up.", "The sandbox ended: its account ran out of credits.", "The sandbox was ended.", or "The sandbox failed: ...".

**In the dashboard:** a **Terminal** button on each running sandbox opens one under the table (xterm.js, as for a VPS). The terminal is now one component for both. The VPS terminal asks for a ticket first too, as the dashboard in the split repositories already did.

**In the SDKs:** `sandbox.terminal({ cols, rows })` in `@community-cloud/labs`, and `sandbox.terminal(cols=..., rows=...)` in Python (sync and async), answer the address and when it stops working.

## Measured

`internal/cp/sandboxterminal_test.go`, with a real shell behind a test machine: 409 while starting; 401 without a key, 404 with someone else's key and from someone else's dashboard; 400 for a bad body; a `wss://` address that works for a minute; a page on another site gets in; the size asked for (`stty size` says `40 120`), and a resize (`30 90`); a ticket works once; `exit 3` ends with code 3; the dashboard's address; the reason when the sandbox is ended under an open terminal; 410 for a ticket spent after the sandbox ended, and for asking then. The SDKs' tests check the request, the 409 while starting and the 410 after.

## Not yet

- **Starting in `/work`,** where the sandbox's files are. The shell starts in the home folder; changing that is a change to the lab tools on every machine.
- **A link to a sandbox's terminal** that a person can open from an agent's chat, and a tool for it in the MCP server.
- **SSH** (`meshly ssh` into a sandbox), for tools that only speak SSH: VS Code's remote editing, `scp`.
- **A record of what was typed and printed,** for checking later what a person or an agent did.
- **A limit on how many terminals one sandbox can have open.**

## Consequences

- Whoever holds a terminal's address, within its minute, can type in the sandbox as root. Code should hand it only to someone who may use the sandbox.
- No change on the machines: their lab tools work as they are.
- The dashboard's VPS terminal needs the ticket route (`POST /api/v1/vps/{name}/terminal/ticket`), which the control plane already has.
