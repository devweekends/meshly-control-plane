# 0027. Keeping Ubuntu running on a shared Windows laptop

Status: Accepted · 2026-11-18

## Problem

On a Windows laptop, the agent runs inside WSL (Ubuntu). Windows stops a WSL distro a few seconds after the last `wsl.exe` command ends, and with systemd on (the default for new Ubuntu installs), programs running inside don't keep it on. The agent stops with it, so a shared laptop dropped out of the pool seconds after joining ([incident](../incidents/2026-11-18-laptop-could-not-share.md)).

Meshly.exe is the only part of Meshly that runs on Windows, so the fix has to start there.

## Options

| Option | Good | Problem |
|---|---|---|
| Meshly.exe holds one `wsl.exe` that only sleeps, while the agent answers | An open `wsl.exe` is how Windows itself decides a distro is in use, so it works with or without systemd; nothing outside Meshly changes | A hidden `wsl.exe` keeps running after the window closes |
| Set an idle timeout in the person's `%USERPROFILE%\.wslconfig` | Nothing to keep running | Changes a file that holds the person's own WSL settings and applies to every distro; which settings exist depends on the WSL version |
| Run the agent as a systemd service inside Ubuntu | Starts with Ubuntu, restarts on a crash | Doesn't stop Windows from shutting Ubuntu down, which is the problem; and not every WSL has systemd |
| A Windows service or scheduled task that starts at sign-in | Sharing comes back after a restart without opening Meshly | Needs administrator rights at install, and a second program to keep up to date |
| Tie the holder to the window (a Windows job object), so sharing stops when Meshly closes | Nothing runs that the person can't see | Breaks what the app promises: closing it doesn't change what the laptop shares. Every close would move the laptop's apps |

## Decision

- While the agent answers on `127.0.0.1:7070`, Meshly.exe runs `wsl.exe -d <distro> -u root --exec flock -n /run/meshly-awake.lock sleep infinity`, hidden. It checks every 10 seconds, and at once after **Share this laptop** or **Start sharing**.
- `flock -n` keeps it to one holder per distro. A second Meshly gets the lock refused, its `wsl.exe` ends at once, and it tries again in 10 seconds, in case the first holder has gone.
- The holder is not tied to the window. It ends when Ubuntu stops: `wsl --shutdown`, signing out, or restarting Windows.
- Asking the agent never starts Ubuntu: when it's stopped, nothing answers. So Meshly never starts WSL just to keep it on.

## Why

It's the only option that fixes the shutdown itself without administrator rights or changing the person's own WSL settings. It also keeps the app's promise that closing the window doesn't stop sharing. **Pause sharing** is how a person stops apps running on their laptop.

## What it costs

- After the window closes, a hidden `wsl.exe` keeps running, and Ubuntu's memory stays in use while the agent runs, paused or not.
- After Windows restarts, nothing shares until the person opens Meshly and presses **Start sharing**. Starting at sign-in is later.
- While another Meshly's holder runs, an open Meshly starts a `wsl.exe` every 10 seconds that ends at once.
- It depends on how WSL behaves today: an open `wsl.exe` keeps its distro running. Checked on WSL 2.7.10.
