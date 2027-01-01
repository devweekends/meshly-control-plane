# Agent protocol

How an agent (on a provider's laptop or an organization's server) talks to the
control plane. The Go types are in `pkg/proto/proto.go`; this file is the
contract both sides keep.

The agent only ever dials out: one HTTPS long poll to the control plane, one
WebSocket per app to Piko's upstream port, and, while the machine keeps a VPS,
one WebSocket to the control plane for sessions into it (its own tunnel, below).

## Join: `POST /agent/v1/enroll`

Once per machine, with the one-time key from a capacity promise (dashboard,
desktop app or `meshly join`).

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
  health_error?, restarts?, listening}`, with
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
- `listening` (running services): `[{port, loopback?}]`, the TCP ports the app
  listens on inside its container, read by the agent from `/proc/<pid>/net/tcp`
  and `tcp6` of the container's main process (nothing runs inside it);
  `loopback` when every socket on that port is on 127.0.0.1 or ::1. `null` when
  not known (a job, no process id, an agent from before 2026-11-23), `[]` when it
  listens on nothing. The control plane keeps the last one it got
  ([0032](../docs/decisions/0032-see-the-ports-an-app-listens-on.md)).
- `host`: free CPU and memory after the owner's reserve, busy %, totals,
  `hw_cpu_milli`/`hw_mem_mb`, `kvm` (`/dev/kvm` opens: the machine could run
  a VPS as a microVM; asked once per agent start), `vps_store` (the machine
  has a VPS disk store that can clone, see VPSs below), `vps_room_mb` (what is
  left in it), `vps_store_error` (why there is none, e.g. no `mkfs.xfs`),
  `vps_set_aside` (the agent checks whose a VPS disk it finds is and sets an
  older placement's aside, [decision 0023](../docs/decisions/0023-vps-stays-put-newest-disk-wins.md):
  only then may a VPS come back to a machine that keeps an older disk of it),
  `vps_systemd` (Podman on cgroup v2: a VPS whose disk has systemd starts with
  it first, [decision 0035](../docs/decisions/0035-vps-boots-like-a-server.md)),
  `vps_can` (what the agent can do for a VPS: `rescue`, `setup`, `metadata`,
  [decision 0037](../docs/decisions/0037-vps-rescue-setup-metadata.md),
  `snapshot`, [decision 0039](../docs/decisions/0039-vps-snapshots.md),
  `grow`, [decision 0038](../docs/decisions/0038-vps-resize.md), and `net`:
  `wg` is installed and the kernel makes WireGuard interfaces, asked again
  every 10 minutes, [decision 0044](../docs/decisions/0044-vps-network-through-gateways.md);
  an agent that predates one doesn't list it, and ignores it),
  `agent_version` (the agent's release, such as `v0.1.0`, or `dev` and its
  commit for a build from no release; agents older than v0.1.0 leave it out,
  [decision 0057](../docs/decisions/0057-machines-show-their-agent-version.md)),
  and on Windows the whole computer's numbers. A machine without `vps_store`
  is given no VPSs.
- `vps[]`: `{id, generation, state, error?, host_key?}` for every VPS in the
  answer's `vps` and `vps_remove`, state one of creating, running, stopped,
  failed, removed (removed: listed in `vps_remove` and gone, disk included).
  `drained`, `drained_seq`: see `drain` in the answer's `vps`.
  `boot` (`systemd` or `basic`, while it has a container), `failed_units`
  (systemd's failed services since it last started), `note` (why it boots
  basic, such as systemd failing to install) and `doing` (`installing
  systemd`, while it does: it is reported creating meanwhile), [decision
  0035](../docs/decisions/0035-vps-boots-like-a-server.md).
  `listening`: `[{port, loopback?}]`, the TCP ports programs in a running VPS
  listen on, read from its network namespace (`loopback`: on localhost
  only), [decision 0036](../docs/decisions/0036-vps-links-and-domains.md).
  `setup` (`waiting`, `running`, `done` or `failed`; absent while not known)
  and `setup_exit`: how its setup script went, [decision 0037](../docs/decisions/0037-vps-rescue-setup-metadata.md);
  `boot` is `rescue` in rescue mode.
  `wg_key` (a VPS with `net`): the WireGuard public key of this placement's
  tunnel; `net_error`: why the tunnel couldn't be made, [decision 0044](../docs/decisions/0044-vps-network-through-gateways.md).
  `host_key` is the VPS's SSH host key (an authorized_keys-style line). A
  report about another generation is ignored, except removed. Nothing is
  reported until the agent has listed its VPS containers once.
- `offer_cpu_milli`, `offer_mem_mb`: the owner's current offer.
- `runtime_error`: set after 3 failed checks of Podman (about 9 s): the machine
  becomes unhealthy and its apps move.
- `leaving`: a goodbye (pause, `meshly leave`, the service stopped, shutdown): offline at once, apps move at once.
  An agent that only restarts doesn't send it: its apps keep running and the new
  agent takes them over (agents from before 2027-01-01 did send it).
- `samples[]`: metrics every 5 s: device, the platform's share (`*`), each app container (by instance id) and each running VPS (by VPS id).
  A copy that serves a tunnel adds `traffic` when visitors asked it anything since
  the last reading: `{requests, errors, client_errors, ms_sum, timed, buckets}`,
  where `errors` are 5xx answers plus connections the app refused, `ms_sum` adds up
  the time from each request to its answer's first line, and `buckets[i]` counts
  answers within `TrafficBucketsMs[i]` (10, 25, 50, 100, 250, 500, 1000, 2500,
  5000, 10000 ms). The agent reads both directions of each tunnel stream on the
  side, as HTTP/1, and changes nothing in them; a stream that isn't HTTP isn't
  counted ([0031](../docs/decisions/0031-what-an-apps-page-shows.md)).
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
- `vps[]`: `{id, name, image, tier, cpu_milli, mem_mb, power, restart?,
  generation, keys?, disk_mb, copy_every?, copy_seq?, copy_key?}`, the VPSs
  this machine keeps (see VPSs below). `power` is on or off; `restart` goes up
  each time the owner asks for a reboot (or to try a failed one again); `keys`
  are the owner's SSH public keys; `disk_mb` the size of its disk image. When
  the platform keeps copies: `copy_every` (seconds between copies), `copy_seq`
  (its newest copy: a machine with no disk for it restores that one instead of
  starting empty) and `copy_key` (base64, 32 bytes: the key its packs are
  sealed with). `adopt_gen` is the placement (generation) that sent the newest
  copy or log batch ([decision 0023](../docs/decisions/0023-vps-stays-put-newest-disk-wins.md)):
  a disk found here that belongs to that placement (`owner.json` in its
  folder, or `copy.json` for a disk made before it) is continued from; one of
  any other older placement is set aside (`<id>.old-g<gen>-<unix>`, kept a
  day) and the newest copy restored. Copies and log batches are sent only
  from the placement's own disk. `drain` ([decision 0024](../docs/decisions/0024-vps-planned-move.md)):
  its owner moves it to another machine. The agent stops it and keeps it
  stopped, closes its disk, sends one last copy (starting the hub's write log
  over if the disk had one), and reports it `drained` with that copy's number
  as `drained_seq`; the control plane then moves it. `startup`
  ([decision 0035](../docs/decisions/0035-vps-boots-like-a-server.md)): a
  command its owner wants kept running, put in place inside it after each start
  and whenever it changes. `systemd` goes up each time its owner asks to turn
  systemd on: the agent stops it, installs systemd into its disk and makes its
  container again with systemd first, once per increase (as for `restart`, not
  one asked before the agent started). [Decision 0037](../docs/decisions/0037-vps-rescue-setup-metadata.md):
  `rescue`, start it with none of its own programs (its container is made
  again whenever this differs from its `fyp.vpsboot` label); `setup`, a
  script run once per change before the startup command; `metadata`, JSON
  the agent writes to `<state>/vps/<id>/meta/metadata.json`, which the
  container mounts read-only at `/run/meshly`. A planned move with a warning
  ([decision 0041](../docs/decisions/0041-vps-moved-away-before-switch-off.md))
  shows in `metadata` as `maintenance` first; `drain` comes when it starts. A change of `cpu_milli` or
  `mem_mb` ([decision 0038](../docs/decisions/0038-vps-resize.md)) is
  applied to the running container in place (`podman update`); a bigger
  `disk_mb` grows its disk while it runs, through the device it is mounted
  from (`vps_can` lists `grow`). `copy_now`
  ([decision 0039](../docs/decisions/0039-vps-snapshots.md)), while a
  snapshot waits: the agent sends a copy at once, once per increase, and
  its copy record (and an unchanged one) carries `now`, the request it answers.
  `net` ([decision 0044](../docs/decisions/0044-vps-network-through-gateways.md)):
  `{address, network, gateway, gateway_key, egress?, mtu?}`, its tunnel to a
  gateway. The agent makes the tunnel once the VPS runs: a WireGuard interface
  made in the machine's own namespace with this placement's key
  (`<state>/vps/<id>/wg-<generation>.key`, made the first time, mode 0600; an
  older placement's goes), with the gateway as its one peer (`endpoint` the
  gateway, keepalive 25 s, allowed `100.64.0.0/10`, or everything with
  `egress`). Then it moves the interface into the VPS's network namespace as
  `meshly0`, with `address/32` and `mtu` (1380 when absent), and routes
  `100.64.0.0/10` through it; with `egress`, the default route too. With
  `egress`, the guardrails drop everything from the VPS's network that would
  leave the machine, except DNS to Podman's resolver, so with the tunnel down
  the VPS has no internet (fail closed). A tunnel in place is looked at every
  minute, and a failed one is tried again after 30 s. When `net` changes,
  including a new generation, the tunnel is made again. When `net` goes away,
  `meshly0` goes and the VPS's own default route comes back. `metadata` then
  carries `network`: `{private_ip, network, gateway, egress_ip?, public_ip?,
  peers: [{name, private_ip}]}`.
- `vps_remove[]`: ids of VPSs to remove for good, disk included (and any
  older disk of it set aside). Each stays listed until the agent reports it
  removed. A VPS listed in `vps` is never in it; an agent ignores one that is.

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

## VPSs

A VPS ([decision 0020](../docs/decisions/0020-vps-first-version.md)) is a
Podman system container `fyp-vps-<id>`, labelled `fyp.vps=<id>`,
`fyp.vpsmachine=<machine>`, `fyp.vpsgen=<generation>` and `fyp.vpsboot`
(`systemd` or `basic`), and never `fyp.machine`: the app reconciler, the owner
guard and leaving (which remove app containers) never see it. It is made with
the same limits as apps (CPU, memory equal to swap, `--cpu-shares 2`,
`--oom-score-adj 1000`) but without `no-new-privileges` (sudo needs setuid),
4096 processes, a network of its own (`fyp-vpsnet-<id>`, `isolate=true`) and,
where the host allows, `--userns=auto:size=65536` (root inside is nobody
outside). When the runtime refuses that, the agent drops it from then on and
logs why.

How it boots ([decision 0035](../docs/decisions/0035-vps-boots-like-a-server.md)):
with systemd first (`--systemd=always`, the disk's
`/usr/lib/systemd/systemd` as its command, `/tmp` a tmpfs of a quarter of its
memory, the disk's `/var/log/journal` bound in, and a boot id of its own from
`<state>/vps/<id>/boot_id`, new at each start) when its disk has systemd and
the machine reports `vps_systemd`; otherwise basic, under `--init`, with
Meshly's init (rc.local, `/etc/meshly/boot.d`, cron, the startup command). A
new disk gets systemd right after it is filled (`apt-get install
--no-install-recommends systemd systemd-sysv dbus libpam-systemd cron` in a
one-off container `fyp-vpsprep-<id>` on it); when that fails it boots basic.
After each start the agent puts the startup command in place with `podman
exec` (`/etc/meshly/startup.sh`, run by `meshly-startup.service` or by
`/etc/meshly/run-startup`). It stops a VPS within 30 s; a reboot is a stop and
a start.

Its disk ([decision 0021](../docs/decisions/0021-vps-copies.md)) is an ext4
image of `disk_mb` (`<store>/<id>/disk.img`), mounted at
`<state>/vps-root/<id>` and used as the container's root
(`--rootfs <mnt>[:idmap]`); a new one is filled from the image with
`podman export`. The store is the state folder's `vps-store/` when that folder
is on XFS with reflink, otherwise an XFS filesystem inside a sparse file,
`vps-store.xfs` (`-vps-store-gb`, default 200), loop-mounted there. The agent
opens the store when it starts (builders don't), and tries again every minute
while that fails, since only a machine whose host report has `vps_store` is
given VPSs. Its files live as long as the disk.

The agent keeps three rules:

1. It removes a VPS (container, files, network, host key) only when
   `vps_remove` lists it.
2. A VPS the desired state no longer lists is stopped, not removed, and only
   once the desired state has come from the control plane since the agent
   started: one read back from `state.json`, or cleared on the way out, stops
   nothing. An agent restart leaves VPSs running.
3. While the owner pauses sharing, VPSs are stopped; they start again on resume.

A VPS that failed to be made or started is tried again a minute later, or at
once when its power or `restart` changes. `restart` seen for the first time is
taken as it is, so a reboot asked while the agent was away is not repeated.

Fencing: with no successful sync for 60 s the agent pauses its VPSs (`podman
pause`), and unpauses them once a sync succeeds, so a machine cut off from the
platform stops changing a disk that may be restarting elsewhere.

### Copies (Bearer machine token, `?generation=` on every call)

Every `copy_every` seconds, one VPS at a time, while the machine is reachable,
not paused and not fenced, the agent freezes the VPS's filesystem, clones its
image (`next.img`), thaws it, and compares the clone with the last copy it sent
(`base.img`, recorded in `copy.json`) in 64 KiB blocks. The blocks that
changed go in packs of up to 512: each block's bytes in order, flate, then
AES-256-GCM with `copy_key` and the additional data `meshly-vps:<id>`, behind
the 4-byte magic `MVP1`. Blocks that became all zeros are listed instead of
sent.

| Call | |
|---|---|
| `PUT /agent/v1/vps/{id}/packs/{seq}-{n}` | one sealed pack (at most 40 MiB) → `{pack_id, copy_seq}` |
| `POST /agent/v1/vps/{id}/copies` | `{generation, seq, base, unchanged?, full?, packs: [{pack, blocks}], zeros?}` → `{copy_seq}` |
| `GET /agent/v1/vps/{id}/copy` | the newest copy as a map: `{seq, disk_mb, block_size, packs: [{pack, blocks, pos}]}` (every block that isn't zero: which pack, where in it) |
| `GET /agent/v1/vps/{id}/packs/{pack_id}` | one sealed pack, for a restore |

A copy is accepted only from the machine holding the VPS at that generation
(otherwise 409 `fenced`), and only when `base` is the control plane's newest
copy and `seq` is the one after it (otherwise 409 `base`, with its `copy_seq`).
`unchanged` says the disk still matches `base`. On `fenced` the agent stops
copying that VPS; on `base`, or when it has no base, the next copy is `full`
(every block that isn't zero), built on the control plane's `copy_seq`, which
starts a new chain. When `next.img` becomes `base.img` only after the copy was
accepted, a failure never skips a change: the next round compares with the
same base.

A machine given a VPS with `copy_seq > 0` and no disk for it restores: it reads
the map, makes a sparse image of `disk_mb`, writes every block from its pack,
keeps a clone as `base.img`, applies the map's write-log batches after it (see
below), and then copies only what changed. A restore that fails is tried
again; the VPS is not created empty.

### The write log ([decision 0022](../docs/decisions/0022-vps-write-log.md))

Where it can (root, the `nbd` module; `-vps-write-log`), the agent serves a
VPS's disk itself through NBD: a device set up over generic netlink, named
`meshly-vps:<id>` (`/sys/block/nbdX/backend`), with `dead_conn_timeout` 10
minutes and `timeout` 90 s, mounted at `<state>/vps-root/<id>` in place of the
loop device. Every write, trim and zeroing is appended to the VPS's log
(`<store>/<id>/log/`, CRC32C records) before the image changes; a flush
fsyncs the image. `disk.json` keeps the device's mode, the boot it was attached
in, whether it stopped cleanly, and where a fresh log goes on.

The spec's `log_seq` is the hub's newest record; `lag_budget` (seconds; 0 =
never) how far behind the VPS may fall before its writes are slowed to 80% of
the upload rate (from 70% of the budget). Reports carry `disk_mode` (`log` or
`photos`), `lag_ms` (the oldest flushed write the hub lacks), `backlog_bytes`,
`upload_bps` and `throttled`.

| Call | |
|---|---|
| `POST /agent/v1/vps/{id}/log?generation=&from=&to=` | one sealed batch, records `from`..`to` → `{log_seq}` (409 `fenced`, `base`: no copy yet, `gap`: it doesn't follow the hub's `log_seq`) |
| `GET /agent/v1/vps/{id}/log/{batch}` | one sealed batch, for a restore |

At most every 2 s (sooner once 4 MiB waits), the agent sends the records a
completed flush covered that the hub lacks: merged (each 4 KiB block once,
its newest bytes; trims and zeroings as zero ranges, applied first),
compressed, sealed with `copy_key` (AES-256-GCM, additional data
`meshly-vps-log:<id>:<from>-<to>`), `MWS1` in front. The hub takes a batch only
from the machine with the VPS's generation, only on top of a copy, and only if
`from <= log_seq + 1`; one it has already is answered as done.

Photos are taken between two of the server's writes (no freeze), after an
fsync, and carry the newest record they hold (`log_seq` on the copy); with
the log running they go every 15 minutes or after 1 GB of batches. When the
log can't go on (past min(8 GiB, a tenth of the store's free room) or 6 h old,
damaged, a restart without a clean stop, a `gap`, or a failed append) it
starts over, no batch goes until a photo does, and that copy has `log_reset`:
the hub sets its `log_seq` to the copy's and forgets later batches. A restore's
map has the copy's `log_seq` and the batches after it, in order; the restored
log goes on after the last one.

The agent marks itself `PR_SET_IO_FLUSHER` and caps each device's dirty pages
(`strict_limit`, `max_bytes` 256 MiB). Stopping, it leaves the devices; the
next agent takes them over (`NBD_CMD_RECONFIGURE`) while the kernel holds their
I/O. A device whose server stops on its own is taken over again; after three
failures the VPS is killed rather than left on a disk nobody serves.

## The agent's own tunnel: `GET /agent/v1/tunnel` (Bearer machine token)

While the machine keeps a VPS (and isn't paused), the agent keeps a WebSocket
to the control plane with yamux on it, and reconnects with backoff (1 s to
1 min; 5 min after a 404 from a control plane that predates it). The control
plane takes it only with no `Origin` header, so a browser can't open it with
someone's cookie; a machine taken out of the pool is cut off within a minute.
yamux pings every 20 s and gives a stuck write 30 s (its 10 s default would end
the session during a home uplink's burst).

The control plane opens a stream per session. It sends one JSON line
`{"op": "pty"|"ssh"|"port", "vps": ID, "cols"?, "rows"?, "who"?, "port"?}`;
the agent answers one line, `{"ok": true}` or `{"ok": false, "error": …}` (it
doesn't keep that VPS, the owner paused, or it isn't running), within 20 s.
An agent that predates an op answers `unknown session kind <op>`. Then:

- `pty`: terminal frames, each a 4-byte big-endian length (type byte
  included), a type byte and the payload: 0 data, 1 resize `{"cols","rows"}`,
  3 the shell's end `{"code","reason"}` (agent to control plane).
- `ssh`: an SSH connection. The agent is the SSH server, with the VPS's own
  ed25519 host key (made once, kept under the state folder, reported as
  `host_key`; with copies its seed is HMAC-SHA256 of
  `meshly-vps-ssh-host-key:<id>` keyed with `copy_key`, so every machine
  that keeps the VPS has the same key), and lets in the keys the desired state lists for it, read again
  at each login. Sessions: a shell or command (with or without a terminal),
  `env` LANG and LC_* only, and the sftp subsystem when the VPS has
  sftp-server. `direct-tcpip` channels (`ssh -L`) only to the VPS's own
  loopback (`localhost`, 127.0.0.0/8, `::1`), connected as for `port`;
  anything else is refused (`administratively prohibited`). No remote
  forwarding (`-R`).
- `port` ([decision 0036](../docs/decisions/0036-vps-links-and-domains.md)):
  a TCP connection to `port` on the VPS's own loopback, made from inside its
  network namespace (127.0.0.1, then ::1), for a visitor of one of its
  links. The agent answers `{"ok": true}` only once connected, then copies
  bytes both ways until either side ends. A refusal's error is fixed words
  (`nothing answers on port N inside NAME`), never an address. Never
  connects anywhere on the machine itself.

Every session is `podman exec` into the container, marked with
`MESHLY_SESSION`. Its program runs under a wrapper that writes its exit code
to fd 3 (`--preserve-fds 1`) the moment it ends: `podman exec` doesn't return
while its stdin is open, even after the program ended, and SSH clients and
browsers keep stdin open. The agent then closes podman's stdin (no terminal)
or hangs up its terminal and ends it (a terminal), after the last output has
passed. When a session ends, its shell inside the container is sent SIGHUP,
as sshd does on a dropped connection.

## Gateways: `POST /gateway/v1/sync` (Bearer gateway token)

A gateway ([decision 0044](../docs/decisions/0044-vps-network-through-gateways.md))
is a server Meshly rents, running `meshly-gateway` (installed by
`/install-gateway.sh` with the token from Admin → Gateways, kept in
`/etc/meshly-gateway/gateway.env`; the control plane keeps only its hash). An
unknown token gets 401, and the gateway tries again, waiting up to 30 s.

Request (`GatewaySyncRequest`): `{have_version, public_key, listen_port,
addresses?, peers?, error?, proxy_port?, proxy_pin?}`.

- `public_key`: its WireGuard key. The private half is made on the gateway
  (`<state>/private.key`, mode 0600) and never sent. The gateway takes VPSs only
  once it has reported one. Networks with no gateway go to the first gateway
  that does, and a changed key makes every machine with a VPS on it connect
  again.
- `addresses`: the IPv4 addresses on its internet-facing interface.
- `peers[]`: `{public_key, handshake, rx, tx}` from `wg show mgw0 dump`,
  with `handshake` in unix ms. A recent handshake shows the VPS as connected on
  its page, but only with the key of its current placement.
- `error`: why applying the last state failed, or which VPSs it left out (a key
  or address that isn't valid).
- `proxy_port`, `proxy_pin` ([decision 0064](../docs/decisions/0064-sandbox-fixed-outgoing-address.md)):
  where it takes sandboxes' connections over TLS (443 by default), and the
  base64 SHA-256 of its certificate's public key. The certificate is its own,
  made on its first start (`<state>/proxy.key`, 0600, and `proxy.crt`). A
  changed port or pin reaches every machine with a sandbox on its networks.

The control plane holds the request while nothing changed, as for agents, and
answers `GatewayState`: `{version, peers, addresses, translated?, sandboxes?}`.

- `peers[]`: `{vps, public_key, address, network, egress?, public_ip?, firewall?}`, every
  VPS on one of its networks whose machine reported a `wg_key` for its current
  generation. `public_ip` implies `egress`.
- `firewall` (decision 0045), only with `public_ip`: `{rules: [{proto, ports?, from?}]}`.
  Absent, everything sent to the public address reaches the VPS. Present, only
  what a rule allows: `proto` is `tcp`, `udp` or `icmp` (ping); `ports` is
  `"22"` or `"8000-8100"` (tcp and udp only); `from` an IPv4 address or CIDR
  range, absent for anywhere. No rules: nothing gets in. The gateway checks each
  rule again and leaves out one that isn't valid. Answers to the VPS's own
  connections, and VPSs on its own network, always get in.
- `addresses`: the public addresses it holds for VPSs, in the form they take
  on its interface.
- `translated`: that local form → the public address, for addresses the
  provider translates (AWS Elastic IPs).
- `sandboxes[]`: `{id, owner, token_hash}`, the live sandboxes with a fixed
  outgoing address on its networks, `token_hash` the SHA-256 of the token
  (hex). The gateway takes the list from every answer, a new version or not,
  so an ended sandbox drops off within a sync; when only the list changed, it
  applies nothing else. Its proxy carries a `CONNECT` only for a listed token,
  to ports 80 and 443, by name (never an address), to the name's public IPv4
  addresses that aren't its own or held for VPSs, from its own address, at
  most 256 connections a sandbox at once. It logs each one: `meshly-out:
  sandbox <id> of <owner> to <name>:<port> (<address>)`, at most 200 a second.

The gateway applies a state whole, in this order:

1. Its interface `mgw0` (100.64.0.1/10, MTU 1380).
2. Its nftables table `inet meshly_gw`, in one transaction.
3. Forwarding.
4. `wg syncconf`: one peer per VPS, allowed only its own /32, with no endpoint (VPSs call it).
5. The addresses: it adds those it holds, and removes those it added and holds no longer, never one it didn't add.

It applies again every 10 minutes, and at once when its interface or table is
gone. When it stops, what it did stays in place. The rules themselves are in
decision 0044.

## Lab sessions (machines with the `labs` role)

A machine runs lab sessions ([labs-api.yaml](labs-api.yaml)) when its agent
has the lab tools and `/dev/kvm` opens. The tools are the `-labs-firecracker`,
`-labs-kernel` and `-labs-guest` flags, or, without them, `firecracker`,
`vmlinux` and `labguest` in `labs-tools/` in the agent's state folder, with
Firecracker's `jailer` beside `firecracker` (or `-labs-jailer`) and Podman,
since every lab machine runs jailed; the installers put them there (`meshly join` downloads `labs-linux-ARCH.tar.gz` from
the control plane when the machine has KVM; the Meshly app's
`install-agent.sh` takes it from Meshly.zip on Windows, and downloads it from
the control plane in a Mac's VM; both check its SHA256SUMS). In a Mac's VM,
`/dev/kvm` comes from nested virtualization: Apple M3 or later, macOS 15 or
later, Lima 1.0 or later. The
agent opens its lab disk store only once the owner shares the machine with
labs, so a machine that never does sets nothing up. Its host report then says `"labs": true` (or `false` with
`labs_error`), always with `arch` (`amd64`, `arm64`; an agent too old to
report it counts as `amd64`). Lab sessions go only to
machines with the `labs` role that report `labs`, while memory is left in
the machine's offer: an organization's sessions to its own servers first
(nobody pays there), then to community machines, never to another
organization's. Next, machines that are not Macs go before Macs (`os`
`mac`): a Mac's lab machines run nested in its VM, and are slower. Among those, a machine whose agent's tunnel is up goes
first, since learners' terminals and the lab's checks reach a session
through it; one whose tunnel is down takes a session only when no machine
with its tunnel up has room. A session
goes only to lab machines whose CPU type (`amd64`, or `arm64` such as a Mac's
VM) has a build of every machine's image, read from the registry when the
session is created; an image whose builds can't be read may run on either,
and `edorax-labvm` on `vm` machines runs on both. Before it makes a lab, the
agent checks that the image is built for its own CPU, and fails the session
with that reason when it isn't.

The `labs` role is the owner's choice, not the admin's: the host report says
`"labs_share": true` while the owner shares the machine with labs (the
desktop app's Edorax labs, `meshly labs on`, or `-labs-share` until they
choose; the agent keeps the choice in `owner.json`). The control plane gives
an ordinary machine (role `""`) the `labs` role when it reads `true`, and its
apps move elsewhere at once, as a new builder's do; it gives it role `""`
back when it reads `false`, and that machine's live sessions fail ("its
machine's owner stopped sharing it with labs"). A builder stays a builder.
While paused or not sharing, the agent runs no lab machine whatever the last
answer listed; a leaving sync (pause, agent stopping) fails the machine's
live sessions at once. When available memory falls below the reserve, the
owner guard stops the newest ready session and reports it `failed` ("its
machine's owner needed the memory"). Lab machines run at nice 19 with
`oom_score_adj` 1000, like app containers.

A session earns like an app copy: from the report that makes it `ready`
until it stops, ends or fails, it holds a lease with role `lab`, billed
every minute at 9 credits an hour per 256 MB of its machines' memory. The machine's
owner earns it; the session's payer (its key's, `payer` on `POST
/v1/lab-keys`) pays, or nobody when the key has none. On an organization's
own server the lease carries the organization and nobody pays.

The sync answer lists every session the machine keeps, in `labs`:

```json
{"labs": [{"id": "lab_…", "generation": 1, "power": "on",
  "machines": [{"name": "main", "main": true, "image": "docker.io/library/ubuntu:24.04",
    "packages": ["openssh-server"], "setup": "…", "boot": "…", "shutdown": "…",
    "mem_mb": 512, "cpus": 1}]}]}
```

- A session no longer listed is stopped and thrown away, disk included (as instances are).
- `generation` goes up on a reset: the agent throws the machine away and starts a fresh one.
- `power` `off` stops the machine and keeps its disk (after its shutdown script); `on` again boots from that disk and runs the boot script.
- Each machine runs jailed (`-labs-jail`, on by default; off only for development): Firecracker's jailer starts it inside a Podman container named `cclab-…` and labelled `cc.labs=1`, `cc.lab=ID` and `cc.machine=NAME`. The container's root is read-only and holds only the jailer and Firecracker; it has no network (or the session's own namespace), only `/dev/kvm` (and `/dev/net/tun` for a network card), no capabilities but the jailer's, no new privileges, at most 64 processes, a memory limit of twice the machine's memory plus 256 MB, the lowest CPU weight and an OOM score of 1000. The jailer then gives Firecracker a chroot holding only the machine's disk (a hard link, the machine's user's alone), the kernel and the snapshot it restores (root's, readable by the jails' group), a mount namespace of its own, and a user of its own (from uid 1900000000, group 1899999999), so no two running machines share a user. A snapshot a template's machine makes is moved into the template only if it is a file of the machine's own. The containers' AppArmor and SELinux confinement is off, as the jailer's mounts need. Containers and namespaces a previous run left behind are removed when the store opens.
- Each machine is a Firecracker microVM with the guest agent (`cmd/labguest`) as its init; a `vm: true` machine boots its own systemd instead, which starts the guest agent as an early service (`labguest.service`, before any mount, kept when another target is isolated). A machine's image becomes a disk once per image, packages and build script (through Podman, with network; Docker-style short names come from Docker Hub).
- One machine: its first session makes a template once per lab version and agent tools (a boot, the setup and boot scripts, a snapshot), and every session restores that snapshot on a reflink copy of the template's disk (the VPS disk store).
- More machines (up to five): each boots from a reflink copy of its image's disk, on the session's own network: a bridge (`cclb…`) with one TAP device (`cclt…`) per machine, in a network namespace of the session's own (`cclab-…`, each TAP owned by its machine's user; not jailed, on the host, with the host's firewall off for it), and no way out. Machine N gets `10.66.0.N+2` through the kernel's `ip=` and every machine's name through `labs.hosts=`. Setup runs on the other machines first, in order, then on the main one; then the boot scripts.
- `vm: true` (Docker, systemd and storage labs): the image `edorax-labvm` becomes `-labs-vm-image` (default `ubuntu:24.04`), `-labs-vm-packages` are added (default: systemd, udev, LVM, parted, Docker's engine with compose and buildx, and the tools those labs use; systemd must be one), the images in `-labs-vm-images` (default: the six Edorax's Docker labs use) are saved into the disk, and the machine boots its systemd. The disk is booted once after it is made (a `vmdisk` template): Docker loads the saved images, and the boot's journal and machine id are cleared. Before the setup and on every start, the agent waits for the boot to finish and has systemd start Docker's engine (and loads any images still saved). Its disk gets an `/etc/fstab` line for the root disk when the image has none, as a cloud image has. A copy restored from its snapshot keeps the snapshot's machine id: its journal is kept under that id.
- Templates are kept within `-labs-store-gb` (default 20): before a template is made, the least recently used others go, never one being made or used in the last 10 minutes. When the store is an image file, the space they freed is trimmed, so the file shrinks on the machine's disk.
- The owner's own disk: when the desktop app reports its free space (`disk_free_mb`, a Mac's, where the VM grows), labs leave 10 GB of it free. Below that, idle templates go (once a minute at most), no template is made, and the host report says `labs: false` with the reason in `labs_error`, so the control plane sends no new session here; sessions already here go on. A figure more than 5 minutes old doesn't count.

The sync request reports each listed session in `labs`:
`{"id", "generation", "state": "preparing"|"ready"|"stopped"|"failed", "step"?, "percent"?, "detail"?, "error"?, "log"?}`.
While `preparing`, `step` is `image`, `boot` or `setup`. A report about another
generation is ignored.

On the agent's own tunnel (above), the control plane opens a stream with
`{"op": "lab", "lab": ID, "machine": NAME}`. After `{"ok": true}` the stream is
joined, byte for byte, to the guest agent in that machine (vsock port 10789),
and the control plane speaks the guest's protocol through it
(`pkg/labguest`): one JSON line per connection, `ping`, `exec` (answered
with one JSON line) or `pty` (answered with one line, then the terminal frames
above). The agent keeps its tunnel while it keeps a VPS or a lab session.

**Agent sandboxes** ([decision 0046](../docs/decisions/0046-agent-sandboxes.md), [sandbox-api.yaml](sandbox-api.yaml)) are lab sessions of one machine:

- **The host report** says `"sandboxes": true` when the machine runs labs and its guest agent's binary carries the sandbox calls (the mark `labguest/sandbox-ops/v1`; the guest's `ping` answers it as `"ops"`). The control plane places sandboxes only on machines that report it and that the admin trusts with them.
- **In the sync answer,** a sandbox's entry in `labs` has `"sandbox": true` and one machine. The agent restores it from its template's snapshot like any one-machine session. Before it reports it `ready`, the agent sends the guest an `init` (below); if that fails, the session fails.
- **Templates ahead:** a trusted machine's answer also lists `sandbox_templates`, machines in the form of a lab's. The agent makes each one's template in the background, one at a time, each tried at most once an hour, and not while it is paused, not sharing, or short of disk.
- **A network card** ([decision 0049](../docs/decisions/0049-sandbox-internet.md)): a sandbox's machine (and every template ahead) has `"nic": true`. Jailed, its template is made, and each sandbox restored, with a TAP device `ccsb0` (MAC `02:cc:5b:00:00:02`, owned by the machine's user) in a network namespace of its own (`cclab-…`; `cclab-t-…` while a template is made) holding nothing else: no address, no route. A machine not jailed strips `nic`. Only a template with `nic` has it in its key, so other templates keep theirs.
- **The internet:** a sandbox's entry may carry `"internet": {"allow": [names]}` (`example.com`, `*.example.com`, or `*`). The agent then puts `10.66.0.1/24` on the TAP and runs a filter there, in the sandbox's namespace: a name server on port 53 (UDP and TCP) that answers a listed name with `10.66.0.1` (A only, TTL 30) once the machine finds it has a public address, and "no such name" otherwise; and ports 80 and 443, where it reads the HTTP Host or the TLS server name, checks it again, and joins the connection to that website from the machine, byte for byte. Never to a private, shared, loopback, link-local or reserved address, nor one of the machine's own. Per sandbox: 256 connections at once, 20 new a second (bursts of 200), 100 name queries a second, 10 MB a second (bursts of 32 MB), 10 GB in all; a connection quiet both ways for 10 minutes ends. The guest gets `eth0` `10.66.0.2/24` and `/etc/resolv.conf` naming only `10.66.0.1`, with no default route: through `init`'s `net` when it starts with the internet, or the `net` op when it gets it later. A change to the list applies within two seconds; a list taken away (or the owner's choice) stops the filter, and every connection it joined ends.
- **The host report** says `"sandbox_internet": true` when the machine runs sandboxes, jailed, its guest agent carries `labguest/sandbox-net/v1` (the guest's `ping` answers it as `"net"`), and its owner allows sandboxes the internet (`meshly labs internet on`, kept in `owner.json` as `sandbox_internet`). The control plane places a sandbox with internet only on such a machine. Each listed sandbox's report may carry `"blocked"`: the last names (at most 20, newest last) its filter turned away.
- **Preview links** ([decision 0062](../docs/decisions/0062-sandbox-preview-links.md)): the host report says `"sandbox_preview": true` when the machine runs sandboxes and its guest agent's binary carries `labguest/sandbox-dial/v1` (the guest's `ping` answers it as `"dial"`). The control plane lets a sandbox's ports be shared only there (409 `not_supported` otherwise). A visit to a shared port is a lab stream (`op: "lab"`, `who: "preview"`) on which the control plane sends the guest's `dial` op; nothing else changes in the agent.
- **API keys** ([decision 0063](../docs/decisions/0063-sandbox-api-keys.md)): the host report says `"sandbox_secrets": true` when it says `sandbox_internet`, its guest agent's binary carries `labguest/sandbox-env/v1` (the guest's `ping` answers it as `"env"`), and the agent has its certificate authority for sandboxes (ECDSA P-256, made once in the labs folder: `sandbox-ca.key`, 0600, and `sandbox-ca.crt`). The control plane places a sandbox with keys only there. Its entry in `labs` then carries `"secrets": [{name, placeholder, value, hosts}]`, and its `internet.allow` lists the keys' hosts too; the agent keeps them in memory only. The guest's `init` carries the authority's certificate (`ca`) and `env`, each key's name with its placeholder. In the filter, a connection on port 443 whose TLS server name a key's `hosts` match is not joined byte for byte: the filter answers its TLS with a certificate for that name signed by the authority (a week long, made once), offering `h2` and `http/1.1`, reads each request, refuses one whose Host isn't that name (421), puts each matching key's `value` in place of its `placeholder` in the request's header values (inside a Basic `Authorization` too), path and query (escaped there), and sends it to that name over TLS checked against the machine's own trusted authorities, HTTP/2 when the website speaks it; answers stream back as they come, with each key's value replaced by its placeholder in their headers. A new value, new hosts or a key gone apply from the next request. Byte and rate limits count as for any connection. Port 80 never gets a key.
- **A fixed outgoing address** ([decision 0064](../docs/decisions/0064-sandbox-fixed-outgoing-address.md)): the host report says `"sandbox_egress": true` when it says `sandbox_internet`. The control plane places a sandbox with a fixed address only there. Its entry in `labs` then carries `"egress": {gateway, pin, token, address?}`: `gateway` is `host:port` of its gateway's proxy, empty while the gateway takes no sandboxes' connections; `pin` the base64 SHA-256 of the gateway certificate's public key. The filter then makes none of the sandbox's connections itself: for each one (after its usual checks of the name), it opens TLS 1.3 to `gateway`, accepts only a certificate whose key matches `pin`, and sends `CONNECT name:port HTTP/1.1` with `Proxy-Authorization: Bearer <token>`; after `200` the connection carries the sandbox's bytes. A refusal's `Meshly-Reason` says why: `private` (the name has only private addresses), `no-such-host`, `token`, `port`, `name`, `busy`. With `gateway` empty, the gateway out of reach or any refusal, the sandbox's connection fails; it never goes out from the machine instead. API keys' calls go through it too. The agent never logs the token.
- **Templates from a Dockerfile** ([decision 0065](../docs/decisions/0065-sandbox-templates-from-a-dockerfile.md)): the host report says `"sandbox_dockerfile": true` when it says `sandboxes`. The control plane sends builds and sandboxes from a person's template only there. Such a machine (in a sandbox's entry, a build's or a template ahead's) carries `"dockerfile"` and `"files"` (relative path to text) in place of `packages` and `build`; both count in the template's key. The agent writes the files and the Dockerfile into a folder of its own (refusing a path that is absolute, has `..`, or is `Dockerfile`), runs `podman build --platform linux/ARCH` there on the build's network (below) (at most 30 minutes; the image tagged `localhost/cc-labs-dockerfile:<sha256 of the arch, Dockerfile and files>`, so a machine builds the same one once), and makes the disk from that image as from any other. For every disk, the image's `Env` (but `HOME`, `USER` and `LOGNAME`) goes in `etc/meshly/image.env`; the guest adds it to every `exec`, `run` and `pty` after its own defaults and before `/etc/meshly/sandbox.env` (one value per name, the later winning). A **build** is a lab session whose entry has `"template_only": true` and one machine: the agent makes its template (image, boot, setup, snapshot) and starts no VM; it reports `ready` with `"log"`, the end of the build's output (at most 16 KiB, from a whole line), and on failure `failed` with its `error` and `log`. A build whose entry goes away is no longer reported, but the template it was making is finished and kept, as any template is.
- **Volumes** ([decision 0066](../docs/decisions/0066-sandbox-volumes.md)): the host report says `"sandbox_volumes": true` when it says `sandboxes` and its guest agent's binary carries `labguest/sandbox-volumes/v1` (the guest's `ping` answers it as `"vol"`). Every sandbox machine the control plane sends (in a sandbox's entry, a build's or a template ahead's) carries `"volume_slots": 2`; an agent whose guest can't mount volumes, or a VM's machine, leaves it out. With slots, the template's key counts them, and its first boot has spare disks `vol1` and `vol2` (1 MiB each, empty, read-write) after the root disk, so the guest sees them as `vdb` and `vdc` in the snapshot. A sandbox's entry may carry `"volumes": [{id, slot, path, size_mb, new}]` (`slot` 1 or 2, `path` absolute). Before it restores the sandbox, the agent takes each volume (one session at a time; it waits up to a minute for one that lets go), makes it with `new` (`<lab store>/volumes/<id>.img`, `size_mb`, ext4 by `mkfs.ext4`, replacing one there) or else needs its file to be there (failing the session with "its volume's files are gone from this machine"), and puts each slot's file in the machine's folder: the volume's (jailed: a hard link, owned by the jail's user), or a fresh spare disk. After the restore it sends Firecracker `PATCH /drives/volN` (the same file, so it opens it again at the volume's size) and then the guest's `mount`. A cold boot from the disk of a paused sandbox, or a resume from memory, does the same with the slots it had. Before a session's VM stops for good (ended, failed or evicted), the agent sends `unmount` (at most 5 s when it stops them all, or evicts one for memory); a pause writes everything out (`sync`) and keeps the volumes mounted in the saved memory. Either way the files then go back to root. The host never mounts or checks a volume: what it holds is the sandbox's. The answer's `volumes_gone` lists ids the control plane deleted (for 7 days); the agent removes those files, but never one a session has or one not listed. A volume's files count as the lab store's own, not as templates' or sessions'.
- **A build's network** ([decision 0068](../docs/decisions/0068-template-builds-behind-the-filter.md)): every bake that pulls an image or runs something (a template's packages and build script in `podman run`, a Dockerfile's `podman build`) gets a network namespace of its own, `cclab-b<hash>`, made as a sandbox's (one TAP, `10.66.0.1`, no route), with the filter in it allowing `*`, and runs with `--network ns:/run/netns/cclab-b…`, `--dns 10.66.0.1` and `--http-proxy=false`. Podman runs in the namespace too (`nsenter --net=/run/netns/cclab-b… --`) for pulls, runs and builds, with `HTTPS_PROXY` and `HTTP_PROXY` set to the filter's proxy at `10.66.0.1:3128`, which takes `CONNECT name:443` or a plain `GET http://name/…` on port 80 and joins it through the same filter (public addresses only; an address, `localhost`, another port or method is refused). Limits: 512 connections, 100 MB a second, 100 GB in all. The names the filter turned away go in the bake's error and a Dockerfile build's output. The namespace and proxy go when the bake ends; a bake whose network can't be made fails, never using the machine's.
- **Surviving a dead machine** ([decision 0067](../docs/decisions/0067-surviving-a-dead-machine.md)): the host report says `"sandbox_copies": true` when it says `sandbox_volumes`, the agent has the VPS copier (a copy store on the control plane), and its lab store can clone files (reflink, checked once). The control plane sends restart sandboxes, and volumes made from a copy, only there. The sync answer's `volume_copies` lists the volumes the machine holds that are copied: `[{id, generation, copy_seq, copy_key, size_mb}]`. Every minute, and at once when a sandbox with volumes stops, the agent copies each listed volume whose file changed since its last copy (size and time, in `<lab store>/volume-copies/<id>/copy.json`), whether a session has it or not: it clones the file (a photo as after a power cut; whole after a stop, since the guest unmounts first), and sends the blocks that changed, as a VPS's copies do (above), on `/agent/v1/volumes/{id}/packs/{seq}-{n}`, `/copies`, `/copy` and `/packs/{pack_id}`, with the additional data `meshly-volume:<id>` and no write log (409 `fenced` once the volume moved on). A volume entry in `labs` may carry `generation`, `copy_seq` and, with `"restore": true`, `copy_key`: the volume moved here, so the agent makes its file from that copy (the map, then each pack; a fresh sparse file) before the sandbox starts, keeps a clone as its base, and copies from there. Its old machine finds the volume in `volumes_gone` and removes its file and copies. A sandbox's entry may carry `"restart": true` (`on_machine_loss` "restart"): the agent stops it when its last good sync is more than 75 s old, since the control plane starts it again elsewhere after its machine is 2 minutes offline; such a sandbox reported `preparing` while it was `ready` starts again (`restarts` + 1).
- **Pause and resume** ([decision 0061](../docs/decisions/0061-pause-and-resume-sandboxes.md)): the host report says `"sandbox_pause": true` when the machine runs sandboxes and its agent can pause them; the control plane pauses only there (409 `not_supported` otherwise) and places a sandbox made with `on_timeout: "pause"` only there. A paused sandbox's entry in `labs` has `"power": "off"` and `"paused": true`. Switched off, the agent runs `sync` in the guest, pauses the VM, takes a full snapshot under new names in its folder, stops it, and moves its disk, the snapshot and the memory into `store/paused/<id>/` with `paused.json` (`key`, the template key it was made from; `snap`; `mem`; `at`), then reports the session `stopped` with `"paused_mb"`, the size of what it kept. With too little free disk for the memory it keeps the disk alone. An entry that is `paused` on again resumes from that folder: when `paused.json` names a snapshot of the same template key, the agent restores it (the memory file shared, as a template's is), sends `init` with `"wake": true`, then deletes the snapshot and memory files, and reports `ready` with `"woke": "memory"`; when that fails or there is no snapshot, it boots the kept disk with a full `init` and reports `"woke": "disk"`. A `paused` entry with no folder fails ("its saved memory and disk are gone from this machine"). The agent keeps a paused folder while its session is listed, and while it isn't sharing (stopped, paused, labs off) whatever folders there are; a folder no session lists is removed while it shares, and any older than 8 days when it starts.

The control plane speaks these calls to the guest through the lab stream above (one JSON request line, one JSON answer line `{"ok", "error"?, "code"?, …}`, then frames as the terminal's, a 4-byte length and a type byte):

| `op` | Request | Then |
|---|---|---|
| `run` | `script` (bash -c) or `args`; `dir`, `env`, `user`, `stdin` (true: input frames follow), `timeout_seconds` | Frames `o` (stdout) and `e` (stderr) from the guest; `i` (stdin), `c` (end of stdin) and `s` (a signal's number) from the host; last `x` from the guest, `{"exit_code", "timed_out", "duration_ms"}`. The host hanging up kills the process group. |
| `write` | `path`, `mode`, `user`, `size` | The host sends `size` bytes; the guest answers a second line, `{"ok"}` or the error. |
| `read` | `path` | The answer carries `size` and `mode`, then that many bytes. |
| `list` | `path` | The answer carries `entries` (`name`, `type`, `size`, `mode`, `modified_ms`) and `truncated`, sorted by name. |
| `init` | `unix_ms`, `hostname`, `seed` (bytes, base64), `tmp_mb`, `net`?, `wake`?, `ca`?, `env`? | Sets the clock, adds the seed to the kernel's random pool and reseeds it, sets the hostname, `/etc/hostname`, `/etc/hosts`, a new `/etc/machine-id` (kept with `wake`, a paused sandbox resumed), makes `/work` and sizes `/tmp`; with `net`, as the `net` op. With `ca` (PEM), writes it to `/usr/local/share/ca-certificates/meshly-sandbox.crt` and adds it, between marker lines that a later `init` replaces, to each of the distribution's bundles that is there (`/etc/ssl/certs/ca-certificates.crt`, `/etc/pki/tls/certs/ca-bundle.crt`, `/etc/ssl/cert.pem`); `env` and, with `ca`, `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE` and `CURL_CA_BUNDLE` (the first bundle, when there is one), `NODE_EXTRA_CA_CERTS` and `DENO_CERT` go in `/etc/meshly/sandbox.env`, which every later `exec`, `run` and `pty` adds to its environment (a run's own `env` wins). |
| `net` | `net`: `{iface, address, dns}` (`eth0`, `10.66.0.2/24`, `10.66.0.1`) | Sets the card's address and brings it up (no `ip` needed in the image), and writes `/etc/resolv.conf` naming only `dns`, as a file of its own (a link an image left is replaced). Again: no change. |
| `mount` | `volumes`: `[{slot, path, size_bytes}]` (the agent's; decision 0066) | For each: waits up to 15 s for the disk `vd` + the slot's letter (slot 1 is `vdb`) to show `size_bytes`, makes `path` (0755) and mounts the disk there as ext4 (`noatime`); one mounted there already is left. No such disk: `failed`, "no spare disks"; another size: `failed`, "not the volume's". |
| `unmount` | `volumes` | For each folder: writes its filesystem out (syncfs) and unmounts it; one a program still uses stays mounted, written out all the same. |
| `dial` | `port` | Connects to `port` on the sandbox's own loopback (127.0.0.1, else ::1); after `{"ok": true}` the stream carries that connection's bytes both ways, as they are, until either side ends. Nothing listening: `code` `refused`, `"nothing answers on port N"`. |

`code` on a refusal is `not_found`, `is_dir`, `not_dir`, `too_large`, `invalid`, `refused` (`dial`) or `failed`. An older guest answers `unknown op`.

## Local API (127.0.0.1:7070, the desktop app and `meshly`)

| Call | |
|---|---|
| `GET /local/status` | machine, offer, the largest allowed offer, measurements, what runs here (VPSs as `kind: vps`, lab sessions as `kind: lab`), and `labs`: `{share, possible, problem?, running, mem_mb, internet?, internet_problem?}` |
| `POST /local/limits` | `{cpu_milli, mem_mb}`; refused above what the machine has |
| `POST /local/pause` / `resume` | stop and start sharing. A pause lasts until a resume, restarts included: the agent keeps it in `owner.json` and then starts without syncing ([decision 0076](../docs/decisions/0076-a-pause-outlives-a-restart.md)). Joining again ends it |
| `POST /local/labs` | `{share}`: run lab sessions here and no apps, or stop; `share: true` is refused (409, with why) when the machine can't run labs |
| `POST /local/labs/internet` | `{internet}`: let agent sandboxes here reach the websites they list, through the filter, or not (`meshly labs internet on\|off`); `internet: true` is refused (409, with why) when the machine can't give it |
| `POST /local/device` | the whole computer's CPU and memory (Windows, Macs), and the free space on its own disk (`disk_free_mb`, Macs) |
