# 0072. A page for each sandbox in the dashboard, with a countdown, its files and its internet

Status: Accepted · 2027-01-01 · Builds on [0046](0046-agent-sandboxes.md), [0049](0049-sandbox-internet.md) (internet by name), [0053](0053-sandbox-terminal.md) (terminal) and [0062](0062-sandbox-preview-links.md) (preview links) · Code: `internal/cp/sandboxes.go`, `internal/cp/web.go`; meshly-frontend `src/pages/sandbox.tsx`, `src/pages/sandboxes.tsx`, `src/pages/sandbox-parts.tsx`

## Problem

Before launch we looked at how eleven sandbox products show sandboxes to their users (E2B, Daytona, Modal, Vercel Sandbox, Runloop, Morph, Cloudflare, Blaxel, CodeSandbox, Northflank, Fly.io). Our Sandboxes page did a lot, but in one long page, and some things people expect were missing:

1. **No page for one sandbox.** E2B, Daytona, Modal, Vercel, Runloop and Blaxel all have one: what the sandbox is, its terminal, its files, its network. Ours opened the terminal under the list and had nowhere to look at files.
2. **No sense of time running out.** A sandbox's end showed as a clock time. The biggest fear in this market is a forgotten sandbox that keeps billing, or one that ends in the middle of work. Nobody could add time from the dashboard: only code could.
3. **The internet list could only change from code.** The list showed the names a sandbox's filter turned away, but to let one in, its owner had to write a call.
4. **Hard to find one sandbox** among many: no search, no filter.
5. **An empty page for a new user**, with the steps far below it.
6. **Buttons that came and went** (Pause, Share) without saying why they weren't there.

## Decision

- **A page for each sandbox, `/sandboxes/:id`**, with tabs in the address (`?tab=files`): Overview (everything about it, its id to copy, its metadata), Terminal, Files, Network and Ports. At the top: its state, template, size, a live countdown and its credits so far, with Add time, Pause or Resume, and End.
- **A countdown everywhere a running sandbox's end shows**: "Ends in 4 min 12 s", or "Pauses in…" for one made with `on_timeout: "pause"`. It turns amber in its last minute, and the sandbox's page then says so in a banner.
- **Add time**: +5 minutes, +15 minutes, +1 hour or +4 hours on top of what it has left, up to the longest a sandbox may run. It is the same call as the API's `POST /sandboxes/{id}/timeout`, so it holds the same credits for the time added on community machines.
- **Files**: the sandbox's folders from `/work`, to open and download from. A text file or a picture (a browser sandbox's screenshot) shows on the page. Uploading stays with the API: the dashboard's signed-in routes take only JSON (so another website can't make a signed-in browser send to them), and a file's bytes aren't JSON.
- **Network**: the list of websites, edited and saved while the sandbox runs, and each name turned away with an **Allow** button next to it. The same call as `POST /sandboxes/{id}/internet`, with its rules: a machine that doesn't give sandboxes the internet refuses it.
- **The list**: search (by id, template, key or metadata) and filters by state with their counts, both in the address. Each sandbox's id opens its page. Its buttons stay in place, greyed, with a tooltip saying why, as E2B does.
- **The page in tabs**: Sandboxes, Templates, Volumes, Secrets, API keys, Get started, and Machines for the platform's admin. Each has its own address (`/sandboxes?tab=keys`).
- **A first-sandbox guide** when someone has none: make a key, see the examples, and "Waiting for your first sandbox…" (it shows up by itself).

The control plane's part is small: the handlers behind the API's timeout, internet, file and folder calls now take the sandbox, and new signed-in routes call them for the person whose key made it:

- `POST /api/v1/sandboxes/{id}/timeout`
- `POST /api/v1/sandboxes/{id}/internet`
- `GET /api/v1/sandboxes/{id}/files/list?path=`
- `GET /api/v1/sandboxes/{id}/files?path=`

## Tested

On real Firecracker (a dev control plane and one jailed lab machine in WSL, built from these branches): signed in as a person, listing `/work` and a folder in it, downloading a file, adding time, seeing a turned-away name and allowing it (the next call to it worked at once), a 404 for another person's sandbox, no upload route, and the three pages served. The same run checked every sandbox feature through the API: start, run, files, timeout, pause and resume, preview links (also while paused and after resume), timeouts that end or pause, internet by name, pip from PyPI, secrets added on the way out, volumes kept across sandboxes, a Dockerfile template, and the browser template with Playwright.

## Left for later

From the same research, not in this change: a live CPU and memory chart (Vercel), a log of the commands a sandbox ran (Modal, Vercel), a forecast of its credits, a monthly spending limit, key scopes and expiry (Runloop, Daytona), starting a sandbox from the dashboard, and a live view of the browser template's screen (Daytona).
