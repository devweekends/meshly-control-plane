# 0048. The desktop app's server addresses are built in, and never saved

Status: Accepted · 2026-12-25

## Problem

The desktop app showed "Server … · Change" under Log in, and two address boxes (**Meshly server**, **Tunnel address**) in Settings. They come from the first months, when the control plane ran behind Cloudflare quick tunnels whose address changed on every restart, and testers pointed the app at each new one.

That reason is gone: Meshly lives at `meshlycloud.com`, and the addresses are built into Meshly.exe. What was left did harm:

- A provider doesn't know what "the server" is, and has no reason to change it.
- A wrong or planted address would sign them in to someone else's server, with their password.
- **The app saved the addresses in its own file (`%LOCALAPPDATA%\Meshly\meshly.json`), and the saved ones beat the built-in ones.** A laptop set up while Meshly was at `meshly.vendorzone.tech` stayed there after the move to `meshlycloud.com`, whatever a new Meshly.exe had built in. Found on 2026-12-25: the newest Meshly.exe showed "Server meshly.vendorzone.tech". The old name still reaches the same server, so nothing broke yet, but every such laptop would stop the day it goes.

## Decision

- **No address in the app's screens.** The line under Log in and the Settings card are gone, and so are the routes behind them (`GET` and `POST /api/config`).
- **The addresses come from the build** (`-X main.defaultCoordinator`, `defaultPikoUpstream`). A developer points a copy elsewhere with `MESHLY_CP` and `MESHLY_PIKO`, or with a `meshly.json` next to the exe.
- **The app's file keeps the account and the laptop's state, never the addresses.** Addresses an older Meshly saved there are ignored and dropped at the next save. The session keeps the server it belongs to (`session_server`), and a session from another server is not sent: the person logs in again.
- **`meshly.vendorzone.tech` counts as the same server as `meshlycloud.com`**, so a laptop that moves stays signed in. When the app finds the old name in its file, it points the agent it installed at the new addresses once (`update-agent.sh`, as the Settings card used to), in the background, and saves the file without them.

## Why

Nobody but a developer has a reason to change the server. A developer already has environment variables. Saving a built-in value is what kept laptops on the old name, so the fix is to stop saving it, not to save it better.

## Checked

On 2026-12-25 (`cmd/meshly-desktop`, `TestOldSavedServerIsNotUsed`):

- A file from an older Meshly naming `meshly.vendorzone.tech`, with a session: the app uses `meshlycloud.com`, keeps the session, email and laptop promise, and says the agent must follow. After saving, the file names no address, and a second start does nothing more.
- A session from `http://localhost:9080` isn't used against `meshlycloud.com`: the person logs in again, and the app still opens on Log in, not Sign up.
- `MESHLY_CP` and `MESHLY_PIKO` point a copy elsewhere, and its own session works there.

`go vet` passes for Windows and the Mac. Not checked: the agent update itself, on a laptop whose agent the app installed with the old address and that is still running it.

## What it costs

- A tester can't switch a packaged Meshly.exe to another server from its window any more. They start it with `MESHLY_CP` and `MESHLY_PIKO`, or put a `meshly.json` next to it.
- The old-name rule lists `meshly.vendorzone.tech` by name in `config.go`. Moving again means adding the new pair there.
