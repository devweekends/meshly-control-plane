# 0034. Sign in a terminal in the browser, and join Linux with one line

Status: Accepted · 2026-11-23

## Problem

Joining a Linux computer took five steps across two places:

1. install Podman;
2. download the CLI;
3. on the dashboard, promise capacity to get a one-time key;
4. copy the key;
5. run `sudo meshly join --key …`.

`meshly login`, which `meshly ssh` needs, asked for a password. An account made with Google or GitHub has none, and setting one only for the CLI is a detour. People expect the way Claude Code, GitHub's CLI and Tailscale do it: run one command, approve in the browser, done.

## Options

**How a terminal proves it may act for someone.**

| Option | Good | Problem |
|---|---|---|
| Password in the terminal (what we had) | Simple | No password for Google and GitHub accounts; a password typed on a shared server |
| A key copied from the dashboard (what we had for joining) | Works with nobody at the computer | Copy and paste, a secret in shell history, two places to visit |
| The browser opens and comes back to the CLI on `127.0.0.1` | One click, nothing typed | Fails on a server with no screen, or over SSH: the browser and the terminal must be on one computer |
| **A short code the person checks in the browser, on any device; the terminal waits for the answer** (OAuth's device flow, RFC 8628) | Works with or without a screen (a phone will do), with any way of signing in, and nothing secret is copied | A code to look at, and someone could send a stranger a link to allow *their* terminal: the page must say so plainly |

**One line to install.** `curl … | sudo sh`, the common way on Linux (Docker, k3s, Tailscale), or packages for each distribution. Packages come later, with a proper download host; a script works on every distribution now.

## Decision

- **`meshly login` and `meshly join` without `--key` sign in in the browser** (`internal/cp/device.go`, `cmd/meshly/device.go`):
  - The CLI asks `POST /api/v1/device/start` for a code: what it wants, and for a join the computer's name, its system and what it shares.
  - It opens the browser on `/activate?code=…`. Under `sudo` it uses the person's desktop session if they have one.
  - It always prints the address and the code too, then polls every 5 seconds.
- **`/activate` shows what is asking and asks the person to compare the code:**
  - what is asking: sign in as you, or join a computer named X sharing Y;
  - its system, the address it asked from, and when;
  - a warning to press **Deny** unless they ran it themselves.
  - Someone who isn't signed in comes back to the page after signing in, through Google or GitHub too.
- **What the terminal gets on Allow, handed over once:**
  - for `login`, a session (client "cli");
  - for `join` in the community, a new promise and its one-time key;
  - for `join` in an organization, the person's server key. Only its admin and the members who bring servers may add one.
- **What is kept:**
  - Only the device code's hash. Codes last 10 minutes, at most 20 wait from one address, and a used, denied or expired request goes.
  - User codes are 8 characters with no vowels and no look-alike letters, typed in any case, with or without the dash.
- **`curl -fsSL https://meshlycloud.com/install.sh | sudo sh`** (served by the control plane with its own address in it) does the rest:
  - It checks for Linux on x86-64 or 64-bit ARM (ARM since 2026-12-26) with systemd.
  - It installs Podman with apt, dnf, zypper or pacman.
  - It installs `meshly`, and runs `meshly join` with the terminal as its input, so the questions about how much to share work through the pipe.
  - Arguments after `--` go to `meshly join`.
- **Add a machine shows that one line first.** The key flow stays below it, for scripts and servers nobody can sign in from.
- **The CLI's server is `https://meshlycloud.com` unless told otherwise,** so `meshly login` needs no flags. `--email` still signs in with a password.

## Why

It is the way people already know from the tools they use, and it works for every account and every computer: a server with no screen is allowed from a phone. Nothing secret is typed or pasted. What a terminal gets is limited to what it asked for, and it gets it only once, after a person saw the code and pressed Allow.

Checked on 2026-11-23:

- `TestDeviceLoginInTheBrowser`:
  - A terminal waits, a stranger can't look or answer, and the code works typed in lower case without the dash.
  - Allowing gives a session that works as the CLI uses it, and only once. Answering twice is refused, denying gives nothing, and a made-up device code learns nothing.
- `TestDeviceJoinGivesAKey`:
  - Allowing a join promises the computer's capacity and gives a key the machine then joins with.
  - An organization's admin gets their server key.
  - An odd purpose and a join with no name are refused.
- `TestInstallScript`: the installer comes with the server's address and no Windows line endings. `sh -n` passes.
- **Locally, end to end:** `meshly login --server http://localhost:9080` printed the address and the code. The page showed the code, "Ubuntu 26.04 LTS (x86_64)" and the address. After Allow, the terminal printed "allowed as …" and saved the session.
- **Not yet tried:** `meshly join` through the browser on a fresh Linux computer, and the installer on one. This laptop's agent is live, so a join here would have replaced it.

## What it costs

- **A link can be sent to someone else,** who might allow a stranger's terminal. The page says so in a warning, and shows where the request came from.
- **`curl | sudo sh` asks people to trust our server** with root on their computer, over HTTPS. The script is short and readable at `/install.sh`. Signed packages are the better answer later.
- **The installer comes from our one server for now;** a download host on Cloudflare (`get.meshlycloud.com`) is next in the roadmap.
- **A session from `meshly login` lives as long as a desktop session** and is saved on that computer: anyone with that computer's account can use it until it is signed out.
