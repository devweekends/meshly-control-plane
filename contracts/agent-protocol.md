# Agent protocol

How an agent (on a provider's laptop or an organization's server) talks to the
control plane. The Go types are in `internal/proto/proto.go`; this file is the
contract both sides keep.

The agent only ever dials out: one HTTPS long poll to the control plane, and one
WebSocket per app to Piko's upstream port.

## Join: `POST /agent/v1/enroll`

Once per machine, with the one-time key from a capacity promise (dashboard,
desktop app or `ccloud join`).

```json
{"key": "ek_…", "name": "lab-server-1", "cpu_milli": 2000, "mem_mb": 2048,
 "os": "linux", "hw_cpu_milli": 8000, "hw_mem_mb": 16000}
```

- The key: 1 use, 1 hour, tied to a provider, their organization (or the community) and the promise.
- The offer is capped at the hardware: CPU less a tenth, memory less the larger of 512 MB and a tenth.
- Joining again with a new key for the same promise retires the old machine.

Answer: `{"machine_id": "m-…", "token": "…", "mode": "meshly"}`. The agent keeps
it in `identity.json` (0600); the server keeps only the token's SHA-256.

## Sync: `POST /agent/v1/sync` (Bearer machine token)

A long poll: the server answers at once if what the machine should run changed
since `have_version`, otherwise holds the request up to `-hold` (10 s) and
answers early when it changes. Every request is also the machine's heartbeat.

| Timer | Value |
|---|---|
| server hold | 10 s |
| agent request timeout | 35 s |
| nginx proxy timeout | 90 s |
| Piko: reading an app request / answering it | 10 min / 1 h (its defaults, 10 s each, cut uploads) |
| offline after no sync | 30 s |
| down at once if no sync for 15 s and its Piko tunnels are gone | 15 s |
| instances lost after | 2 min |

Request (`SyncRequest`):

- `have_version`: the desired-state version the agent runs.
- `instances[]`: `{id, state, exit_code?, output?, error?, tunnel, lines?, health?,
  health_error?, restarts?}`, with
  state one of starting, running, exited, failed, evicted; `tunnel` says its Piko
  tunnel is connected; `output` is the last 200 lines (16 KB) of a copy that
  ended (agents built before `lines` also sent it for running services every 30 s).
- `lines[]`: `{at, text}`, what the copy wrote (stdout and stderr) since the last
  sync that got an answer, oldest first; `at` is Unix nanoseconds, from
  `podman logs --timestamps`. At most 1000 lines and 128 KB a copy per sync (the
  newest kept, with a note line when older ones were skipped); lines over 4 KB
  are cut. The agent moves its cursor only when an answer comes, and starts from
  the container's last lines after a restart: the control plane drops every line
  at or before the newest it has for that copy (`instances.log_at`), so each
  line counts once. While someone follows the app's logs, the agent syncs every 2 s.
- `health`, `health_error`, `restarts` (services with a `health` check, see
  Health checks below): starting, healthy or unhealthy; the last failed check
  (kept after it recovers); restarts for failing them. Both are forgotten once
  the copy has been healthy for 10 minutes. A copy the agent gave up on is reported `failed`
  with `error` "unhealthy: … (after 3 restarts)".
- `host`: free CPU and memory after the owner's reserve, busy %, totals,
  `hw_cpu_milli`/`hw_mem_mb`, and on Windows the whole computer's numbers.
- `offer_cpu_milli`, `offer_mem_mb`: the owner's current offer.
- `runtime_error`: set after 3 failed checks of Podman (about 9 s): the machine
  becomes unhealthy and its apps move.
- `leaving`: a goodbye (pause, shutdown): offline at once, apps move at once.
- `samples[]`: metrics every 5 s: device, the platform's share (`*`), each container.
- `builds[]` (builder machines): `{id, state, digest?, size_mb?, error?, lines?}`,
  state one of building, done, failed; `lines` as for copies, the build's output
  since the last answered sync (the agent stamps each line later than the one
  before). `done` carries the digest the registry gave the pushed image.

The agent ends a held request early (and sends a fresh one) whenever an app's
state, the runtime's health or (at most every 10 s) the free capacity changes.

Answer (`SyncResponse`), always the full desired state:

- `version`
- `instances[]`: `{id, workload, kind, image, cmd, port, cpu_milli, mem_mb, attempt,
  endpoint, owner, role, env, follow_logs, health}`
  - `image`: pinned to a build when the control plane could ask its registry,
    as the full name at a digest (`docker.io/alice/api@sha256:…`), so every
    copy runs the same build and an old one on disk is never reused; otherwise
    the name as deployed. During a redeploy a machine's old and new copies of
    one app carry different digests.
  - `role`: `primary` serves (tunnel open) or `standby` (running warm, no tunnel).
  - `health` (services): `{type, path?, interval_s, timeout_s, failures, grace_s}`,
    always complete. Absent from control planes before health checks: the agent
    then checks the port once, before the tunnel opens.
  - `env`: written to a 0600 file, passed with `--env-file`, and deleted once the
    container is created. It holds the app's plain variables and its secrets as its
    cloud allows: an organization's server gets every real value; a community
    machine gets stand-in keys (`ccs_…`) for API keys, and real values only for
    secrets the app uses itself.
- `piko_token`, `piko_token_exp`: a JWT (HS256, the secret shared with Piko)
  listing the endpoints this machine may serve, valid 10 minutes, fresh on every sync.

Also in the answer, when the control plane builds from source:

- `registry`: its image registry (`host[:port]`). The agent writes a login for it
  (`machine` and its token, 0600) and Podman uses it (`--authfile`; Docker
  `--config`) for images there.
- `builds[]` (builder machines only): `{id, source, commit, folder?, image, token,
  build_cmd?, start_cmd?, env?}`. The agent downloads `source` (a .tar.gz of the
  repository at `commit`) into a folder of its own, builds `folder` with its
  Dockerfile if it has one (`build --pull`, `env` as build args) or else with
  Railpack (`railpack build --name image`, `env` as `--env`, the commands if
  given, on the BuildKit at `-buildkit-host`), pushes `image` logged in as
  `build` with `token`, and deletes the folder and the local image. A build that
  leaves the list is stopped. Builds time out after 15 minutes.

## Health checks

The agent checks every running service copy that has a `health` check, primary
and standby alike, on the host port its container publishes (127.0.0.1), each
copy in its own goroutine so a slow app delays no other:

- `http`: `GET path`, no redirects followed, no keep-alive; 2xx or 3xx passes;
  another status, no answer within `timeout_s`, or a refused connection fails.
- `tcp`: the port accepts a connection **and keeps it open** for 300 ms (or
  sends something). Connecting alone is not enough: Docker's port proxy accepts
  every connection on the host and closes it at once when nothing listens in
  the container.

| Status | Means | Tunnel |
|---|---|---|
| starting | no check passed since it started or restarted | closed |
| healthy | the last check passed | open (primary) |
| unhealthy | `failures` checks in a row failed | closed |

Before a copy's first pass, failures inside `grace_s` don't count (it is still
loading; it is checked every second then, so its tunnel opens soon after it is
ready). Unhealthy: the agent restarts its container (`restart -t 2`: same
container, port and environment) and the checks start over; after 3 restarts,
still unhealthy, it reports the copy `failed`, and the control plane treats it
like any failed copy: another machine (not this one for 10 minutes), a standby
promoted first, the app given up after failing on 2 machines or 3 times. A copy
healthy for 10 minutes has its restarts forgotten. A redeploy's new copy that
never passes keeps its tunnel closed, so the redeploy rolls back.

## Image registry: `/v2/` (HTTP Basic)

Images built from source live in the control plane's registry, one repository
per app: `apps/<workload id>`. The control plane checks every request and
passes the allowed ones to the registry behind it, without the credentials:

| Who | Username | Password | May |
|---|---|---|---|
| a machine | `machine` | its machine token | pull the apps it has a copy of (assigned, starting or running) |
| a build | `build` | the build's one-time token | push and pull its own app, while the build runs |

Nobody lists the registry (`/v2/_catalog`) or deletes from it, and a push's
request to copy a layer from another repository (`?mount=…&from=…`) becomes a
plain upload.

## Tunnels

The agent opens one tunnel per primary copy with Piko's Go library
(`github.com/andydunstall/piko/client`, v0.10.1): a WebSocket to
`<tunnel_url>/piko/v1/upstream/<app>` carrying visitors' requests, forwarded to
the container's port on 127.0.0.1. A tunnel opens only once the app accepts
connections on that port, or, with a health check, once the check passes (see
Health checks), so visitors are never sent to a copy still starting or
failing; `tunnel: true` in the report therefore means the copy serves.

Piko checks a tunnel's token only when it connects, and closes the connection
when the token expires, so a tunnel is renewed before then: when its token has
less than 4 minutes left (about every 6 minutes with the 10-minute tokens). The
renewal is make-before-break: the new tunnel connects, the old one serves on
until it has no request in flight (30 s at most), then its connection is shut.

The agent forwards the tunnel's streams itself (`Upstream.Listen`, not
`ListenAndForward`) so that it can shut the connection with the listener's
`Shutdown`. Piko's forwarder only offers `Close`, a yamux GoAway that leaves
the connection open and on the Piko server's list: the next request the server
sent to it failed with a 502 ("gone"), once per app per renewal. `Shutdown`
resets the requests still on the connection, hence the drain first. A copy no
longer wanted gets the same, shorter (1.5 s), before its container is removed.

Fencing: with no successful sync for 60 s, the agent closes its tunnels until the
control plane confirms its work again, so a machine that slept through a failover
never serves a stale copy.

## Local API (127.0.0.1:7070, the desktop app and `ccloud`)

| Call | |
|---|---|
| `GET /local/status` | machine, offer, the largest allowed offer, measurements, what runs here |
| `POST /local/limits` | `{cpu_milli, mem_mb}`; refused above what the machine has |
| `POST /local/pause` / `resume` | stop and start sharing |
| `POST /local/device` | the whole computer's CPU and memory (Windows) |
