# The desktop app piled up status checks and slowed laptops down

2026-12-27 · Status: Fixed in meshly-agent (one check at a time in the app; the agent shares one status between callers)

## What happened

Zeeshan found the Meshly desktop app slowing down the PCs that share. On his PC, 69 `podman ps` processes were running at once.

## Cause

Two things together:

- **The app asked without waiting.** The window called `setInterval(() => refresh(false), 2000)`, so it asked the agent for its status every 2 seconds, whether or not the last answer had come back.
- **Every answer ran `podman ps`.** The agent built `GET /local/status` from scratch each time, and `report()` lists the containers with `podman ps`.

On a busy laptop `podman ps` takes more than 2 seconds. Each new check then started before the last one ended, and they piled up. The more there were, the slower each one got.

## Fix

In meshly-agent:

- **The app** (`cmd/meshly-desktop/ui/index.html`) runs one refresh at a time. The next timed one starts 2 seconds after the last answer, or 10 seconds while the window is hidden. A refresh asked for while one runs, such as a click, runs once, after it.
  - The 10 seconds only applies on a Mac. Windows' webview library doesn't tell the page when the window is minimized.
- **The agent** (`internal/agent/statuscache.go`) shares one status between everyone who asks. Callers that arrive while one is being built wait for it, and a request within a second of the last answer gets that answer. A change, such as pause or limits, answers with a status built after it.
  - So `podman ps` runs at most once at a time for the status, however many apps, terminals or scripts ask.
- **The test** `TestLocalStatusIsShared` sends 20 requests at once to a slow fake `podman ps` and expects exactly one run.

## What we learned

- **A timed poll must wait for its last answer.** `setInterval` around a request that can take longer than its interval is a pile-up waiting for a slow machine.
- **A shared, expensive answer needs one source on the serving side too.** The app was one caller of several, along with `meshly status` and scripts.
- **Nothing told us.** Zeeshan found it by looking at his process list. The app had no version either, so there was no way to say which builds had the bug (decision [0056](../decisions/0056-versions-for-the-agent-cli-and-app.md)).
