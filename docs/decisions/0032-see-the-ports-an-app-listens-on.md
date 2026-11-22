# 0032. See the ports an app really listens on, and move it to one

Status: Accepted · 2026-11-23

## Problem

An image app gets visitors on one port inside its container: the one its owner gave at deploy. Before deploying, the form only knows what the image declares with `EXPOSE` ([0026](0026-read-images-before-deploying.md), [0031](0031-what-an-apps-page-shows.md)). That is a declaration, not proof:

- an image may declare ports it doesn't serve the web on (`rabbitmq:management` declares 8, one of them its web UI);
- an app may listen on a port it never declared, or read `PORT`;
- many images declare nothing.

`rmq` on the live site was deployed on port 80 and failed: RabbitMQ listened on 15672 and four other ports. Nothing told its owner which, and a running app's port couldn't be changed: the only way out was to delete it and deploy again.

A second fault looks the same from outside: an app that listens on the right port but on 127.0.0.1 inside its container. The port mapping can't reach it, and visitors get 502.

## Options

**Where to learn the truth.** Once a copy runs, its machine can see every listening socket of the container's network.

| Option | Good | Problem |
|---|---|---|
| `podman exec <c> ss -ltn` or `cat /proc/net/tcp` | Simple | Needs a shell and those tools inside the image: distroless and scratch images have none. Runs a process in someone's app |
| `nsenter -t <pid> -n ss -ltn` | Works for any image | Needs `ss` and `nsenter` on the machine, and starts two processes every check |
| **Read `/proc/<pid>/net/tcp` and `tcp6` of the container's main process, from the machine** | Any image, nothing started, two small files. The kernel shows a process's own network there. Podman's `ps` already gives the process id | Linux only (every machine here is), and the agent must be able to read another process's `/proc` (it runs as root) |
| Probe each port from outside | No access needed | Can't tell 127.0.0.1-only from nothing at all, and knocks on every port of someone's app |

**What to do about it.** Say so on the app's page; or also change the port for the owner automatically; or offer the change as a button. Changing it by itself would guess which port is the web one (RabbitMQ listens on five), so a person picks.

**Changing a running app's port.** Make it a setting that rolls out like the variables ([0019](0019-changing-a-running-apps-variables.md)): new copies start on the new port, the old ones stop once the new ones serve, and a failing copy puts the old port back. Or require deploying again, losing the address's history and the app's settings.

## Decision

- The agent reads each running service copy's listening ports from `/proc/<pid>/net/tcp{,6}` (`internal/agent/listening.go`) and sends them with the copy's report as `listening`: each port once, `loopback` when every socket on it is on 127.0.0.1 or ::1. The control plane keeps the last list per copy (`instances.listening`).
- An app's page compares the app's port with what a running copy (or, if none runs, the newest that did) listens on:
  - not among them: "The app listens on ports 4369, 5672, 15672, 15692, 25672, not on 80", each port a button with its well-known name ("15672 · web UI");
  - only on 127.0.0.1: a warning to make it listen on 0.0.0.0.
- A port is part of an app's settings: `PUT /api/v1/deployments/{name}/config` with only `port` changes it and keeps the variables and secrets. It rolls out one copy at a time and back on failure, like new variables. An app built from source gets its port from `PORT`, so it is refused there.

## Why

The image says what its author meant; the machine says what is true. Reading the kernel's table needs nothing from the image, starts nothing, and can't disturb the app. A button keeps the person in charge of which port is the web one, and the rollout makes trying it safe: a wrong pick fails its health check and the old port comes back.

Checked on 2026-11-23:

- `TestListeningReadsTheKernelsTables`: IPv4 and IPv6 listeners, `::ffff:127.0.0.1`, `::1`, a port bound on both 127.0.0.1 and 0.0.0.0 (not loopback), an established connection (ignored), and a process with no tables (unknown, not "nothing").
- `TestListeningPortsReachTheAppsPage`: a report's ports reach the copy on the app's page, and a report without them (an older agent) leaves them as they were.
- `TestPortChangeReplacesCopiesAndKeepsTheRest`: a port-only change starts a new copy on the new port with the same variables and secret, keeps the old copy until the new one serves, and puts port 8080 back when the new copy fails. A port out of range is refused.
- The other settings tests pass unchanged.
- **Locally, end to end:**
  - `rabbitmq:management` deployed on port 80. Its machine read it listening on 4369, 5672, 15672, 15692 and 25672 (the same as `awk` on its `/proc` showed), and the page showed the warning with those five buttons.
  - **Use 15672** started a new copy on 15672. Twenty seconds later the app's address answered with "RabbitMQ Management", and the warning was gone.

## What it costs

- The agent reads two small files per running service copy at each report.
- **Older agents send nothing,** so the page stays quiet for apps on machines that haven't been updated.
- **What is listening can change after the check:** an app that opens its port late shows nothing until it has. The page uses the newest copy that reported.
- **A port change replaces every copy,** like new variables: a few seconds of the old copies serving while the new ones start.
- **Apps from source still change their port through `PORT`,** which can't change on a running app yet.
