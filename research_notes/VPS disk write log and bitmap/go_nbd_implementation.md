# Production userspace NBD server in Go (local socketpair, write-logging) — engineering notes

Status: COMPLETE for this session (about 25 tool calls). Research date: 2026-11-17. Versions/dates below come from the Go module proxy (`proxy.golang.org/<module>/@latest`), which reports the latest tag or, for untagged repos, the date of the newest commit on the default branch. The GitHub API was rate-limited from this network, so star counts come from the Exa page snapshots of the repo pages.

## Q1. Go NBD libraries vs writing our own

### Takeaway
No Go library is both maintained and complete. pojntfx/go-nbd (Apache-2.0) is the most used, but its last tag is v0.3.2 from Oct 2023 and it only claims "baseline protocol". Merovius/nbd (Apache-2.0) is the only one with a netlink package (`nbdnl`, built on mdlayher/genetlink), but it calls itself "beta" (last commit Aug 2024). abligh/gonbdserver (MIT) supports FLUSH/FUA/WRITE_ZEROES but is a 2017 demo. akmistry/go-nbd says "NOT intended for production use". The only actively maintained, production-proven Go NBD code is application code inside E2B's orchestrator (Apache-2.0 repo, last commit 2026-11-16). Loophole Labs Silo is AGPL-3.0 and archived. **Recommendation: write our own transmission loop and netlink attach.** That is small: the kernel only ever sends 6 commands with simple replies (see Q2/Q3). Use mdlayher/genetlink directly or Merovius `nbdnl` as the netlink layer.

### Cited Findings
- **pojntfx/go-nbd**: "lean NBD server and client library supporting the baseline protocol"; pure Go, no cgo; Apache-2.0; ~409 stars, 6 open issues; created 2023-02-20 — [GitHub README](https://github.com/pojntfx/go-nbd). Latest tag **v0.3.2, 2023-10-05** — [Go proxy](https://proxy.golang.org/github.com/pojntfx/go-nbd/@latest).
  - Backend interface is only `ReadAt`, `WriteAt`, `Size`, `Sync`. There is no TRIM, WRITE_ZEROES or FUA hook in the interface — [README](https://github.com/pojntfx/go-nbd).
  - The README's example `FileBackend` takes an exclusive `sync.RWMutex` lock around every `WriteAt`, which serializes all writes — [README](https://github.com/pojntfx/go-nbd).
  - It credits abligh/gonbdserver as "initial inspiration" — [README](https://github.com/pojntfx/go-nbd).
- **pojntfx/r3map** (built on go-nbd): latest tag **v0.1.1, 2024-07-30** — [Go proxy](https://proxy.golang.org/github.com/pojntfx/r3map/@latest).
- **abligh/gonbdserver**: MIT; ~83 stars. "Its purpose is not to be especially performant, but rather to act as a simple demonstration of the implementation of the NBD protocol." It supports FLUSH and FUA, `NBD_CMD_WRITE_ZEROES`, and `NBD_OPT_INFO/GO/BLOCK_SIZE`. It defaults to 5 worker threads per connection, has experimental Linux AIO, and only does newstyle negotiation — [GitHub README](https://github.com/abligh/gonbdserver). Last commit **2017-04-25** — [Go proxy](https://proxy.golang.org/github.com/abligh/gonbdserver/@latest).
- **akmistry/go-nbd**: BSD-3; 3 stars. It is a client library that drives the kernel NBD driver, with a raw-file sample like loop. "This library is NOT intended for production use." — [GitHub README](https://github.com/akmistry/go-nbd). Last commit **2024-01-23** — [Go proxy](https://proxy.golang.org/github.com/akmistry/go-nbd/@latest).
- **Merovius/nbd**: Apache-2.0; ~140 stars, 12 open issues. It has client and server for the NBD network protocol, plus `nbdnl`, "an implementation of the NBD generic netlink family, based on Matt Layher's genetlink package". It is "currently in beta and thus there are a bunch of known (and unknown) issues". Its main use is fuzzing filesystem durability: a fake device fails writes after a point, so you can simulate crashes. Configuring the kernel client needs `CAP_SYS_ADMIN` — [GitHub README](https://github.com/Merovius/nbd). Last commit **2024-08-12** — [Go proxy](https://proxy.golang.org/github.com/!merovius/nbd/@latest).
- **Netlink building blocks are actively maintained**: mdlayher/genetlink **v1.4.0 (2026-03-31)** — [Go proxy](https://proxy.golang.org/github.com/mdlayher/genetlink/@latest). mdlayher/netlink **v1.11.2 (2026-05-16)** — [Go proxy](https://proxy.golang.org/github.com/mdlayher/netlink/@latest).
- **Other Go NBD code that is actively maintained**:
  - loopholelabs/silo **v0.2.21 (2025-08-07)** — [Go proxy](https://proxy.golang.org/github.com/loopholelabs/silo/@latest).
  - e2b-dev/infra `packages/orchestrator`, newest commit **2026-11-16** — [Go proxy](https://proxy.golang.org/github.com/e2b-dev/infra/packages/orchestrator/@latest). See Q6 for how they use NBD.
  - libnbd Go bindings **v1.25.4 (2026-03-03)** — [Go proxy](https://proxy.golang.org/libguestfs.org/libnbd/@latest).

### Inferences
- The kernel side only speaks the NBD **transmission phase** to a socket we hand it. Handshake and option negotiation are never used when we set the device up ourselves via ioctl or netlink. So a library's main value (negotiation, TLS, export names) is dead weight for us. The parts we need are small: a 28-byte request header, a 16-byte simple reply, and about 6 commands. Our prototype already beats loop. Writing our own transmission loop plus a thin netlink layer looks like the better choice. Libraries are useful as references: Merovius `nbdnl` for netlink, and silo/E2B for production patterns (see Q6).
- libnbd is, as far as I know, a userspace NBD *client* library. That makes it useful for testing our server from userspace, not as a server base. This is not checked against the libnbd docs in this session.

### Gaps
- Not checked in source this session: whether go-nbd's server pipelines requests (goroutine per request) or handles them one at a time per connection, and whether its client uses netlink. Its README shows only `client.Connect(conn, f, opts)`, and the Backend interface has no TRIM, so likely ioctl and baseline-only. Treat as unverified.

## Q2. Attaching the device: legacy ioctl vs generic netlink

### Takeaway
The netlink family "nbd" (v1) has CONNECT, DISCONNECT, RECONFIGURE, LINK_DEAD (a multicast event) and STATUS. CONNECT takes a *list* of socket fds plus SIZE, BLOCK_SIZE, TIMEOUT, DEAD_CONN_TIMEOUT, SERVER_FLAGS and CLIENT_FLAGS. Only netlink can swap in a new socket after a server restart (RECONFIGURE) without tearing the device down.

### Cited Findings
- **`include/uapi/linux/nbd-netlink.h`** (Copyright 2017 Facebook) — [kernel header](https://github.com/torvalds/linux/blob/master/include/uapi/linux/nbd-netlink.h):
  - Family name `"nbd"`, version `0x1`, multicast group `"nbd_mc_group"`.
  - Attributes: `NBD_ATTR_INDEX`, `SIZE_BYTES`, `BLOCK_SIZE_BYTES`, `TIMEOUT`, `SERVER_FLAGS`, `CLIENT_FLAGS`, `SOCKETS`, `DEAD_CONN_TIMEOUT`, `DEVICE_LIST`, `BACKEND_IDENTIFIER`.
  - Commands: `NBD_CMD_CONNECT`, `NBD_CMD_DISCONNECT`, `NBD_CMD_RECONFIGURE`, `NBD_CMD_LINK_DEAD`, `NBD_CMD_STATUS`.
  - Sockets are nested: `[NBD_ATTR_SOCKETS] → [NBD_SOCK_ITEM] → [NBD_SOCK_FD]`, repeated once per connection. `NBD_CMD_STATUS` returns `[NBD_ATTR_DEVICE_LIST] → [NBD_DEVICE_ITEM] → [NBD_DEVICE_INDEX, NBD_DEVICE_CONNECTED]`.
- A ready Go implementation of this family exists in Merovius/nbd `nbdnl` on top of mdlayher/genetlink — [README](https://github.com/Merovius/nbd).
- **Why netlink exists.** The netlink interface (Josef Bacik, Facebook, Feb 2017) is "for adding and disconnecting nbd devices ... easily extendable without breaking older userspace applications". It allows running an nbd device "without leaving a userspace app sitting" in the kernel. With ioctl, a thread must block inside `NBD_DO_IT` for the whole life of the device — [nbd list: "[PATCH 6/6] nbd: add a basic netlink interface"](https://lists.debian.org/nbd/2017/02/msg00036.html).
- **RECONFIGURE** ("nbd: add a reconfigure netlink command", commit b7aa3d3, April 2017) — [commit](https://github.com/josefbacik/linux/commit/b7aa3d39385dc2d95899f9e379623fef446a2acd); [nbd-general post](https://www.mail-archive.com/nbd-general@lists.sourceforge.net/msg05160.html):
  - Author's words: "We want to be able to reconnect dead connections to existing block devices ... We will also allow users to change their timeout on the fly, but everything else will require a disconnect and reconnect. You won't be able to add more connections either, simply replace dead connections with new more lively connections."
  - In the code, `nbd_reconnect_socket()` walks `config->socks[]` and replaces the first one marked `dead`. It calls `sk_set_memalloc()` on the new socket and starts a new `recv_work`. If no socket is dead it returns `-ENOSPC`, which `nbd_genl_reconfigure` turns into 0. So reconfiguring a healthy device is a silent no-op.
  - It requires `CAP_SYS_ADMIN` (`netlink_capable`). It fails with "not configured, cannot reconfigure" unless the device is bound and has a receive task. RECONFIGURE also accepts `NBD_ATTR_TIMEOUT` and (from the next patch) `NBD_ATTR_DEAD_CONN_TIMEOUT`.
- **DEAD_CONN_TIMEOUT** ("nbd: handle dead connections", commit 560bc4b, April 2017) — [nbd-general post](https://www.mail-archive.com/nbd-general@lists.sourceforge.net/msg05159.html); [commit](https://github.com/google/ktsan/commit/560bc4b39952ed77cdb0000992e9415b0ee89edb):
  - Author's words: "Sometimes we like to upgrade our server without making all of our clients freak out and reconnect. This patch provides a way to specify a dead connection timeout to allow us to pause all requests and wait for new connections to be opened. With this in place I can take down the nbd server for less than the dead connection timeout time and bring it back up and everything resumes gracefully."
  - Mechanism: when every socket is dead, `nbd_handle_cmd` calls `wait_for_reconnect()`. That waits on `conn_wait` until `live_connections > 0` or the timeout passes. If no connection returns in time, the request fails with `-EIO` and the device shuts its sockets.
  - Units: the attribute is u64 *seconds*, multiplied by HZ.
- Follow-up fix "nbd: wait uninterruptible for the dead timeout" (Nov 2017, `Cc: stable`): "If we have a pending signal or the user kills their application then it'll bring down the whole device ... Instead wait uninterruptible for the dead timeout" — [commit mirror](https://github.com/openpvrsgx-devgroup/linux_openpvrsgx/commit/ff57dc94faec023abc267cdc45766fccff497557).
- **`include/uapi/linux/nbd.h`** (current mainline) — [kernel.org](https://git.kernel.org/pub/scm/linux/kernel/git/torvalds/linux.git/plain/include/uapi/linux/nbd.h):
  - ioctls: `NBD_SET_SOCK`=0xab00, `SET_BLKSIZE`=1, `SET_SIZE`=2, `DO_IT`=3, `CLEAR_SOCK`=4, `CLEAR_QUE`=5, `PRINT_DEBUG`=6, `SET_SIZE_BLOCKS`=7, `DISCONNECT`=8, `SET_TIMEOUT`=9, `SET_FLAGS`=10.
  - Commands the kernel knows: `READ`=0, `WRITE`=1, `DISC`=2, `FLUSH`=3, `TRIM`=4, `WRITE_ZEROES`=6. There is no CACHE (5) or BLOCK_STATUS.
  - Server flags defined: `HAS_FLAGS`, `READ_ONLY`, `SEND_FLUSH`, `SEND_FUA`, `ROTATIONAL`, `SEND_TRIM`, `SEND_WRITE_ZEROES`, `CAN_MULTI_CONN` (bit 8).
  - Command flags sit in the high half of the 32-bit `type` word: `NBD_CMD_FLAG_FUA` = 1<<16, `NBD_CMD_FLAG_NO_HOLE` = 1<<17. `struct nbd_request` has `__be32 magic; __be32 type;` followed by the `__be64 cookie` ("older spelling": `handle`).
  - Client flags: `NBD_CFLAG_DESTROY_ON_DISCONNECT` = 1<<0 ("delete the nbd device on disconnect") and `NBD_CFLAG_DISCONNECT_ON_CLOSE` = 1<<1. The second one's comment was cut off in my extract; it begins "disconnect the nbd device on ...".
  - Magics: request `0x25609513`, reply `0x67446698`. "magic 0x668e33ef for structured reply not supported by kernel yet".
- Module parameters: `nbds_max` = number of devices created (default 16); `max_part` = partitions per device (default 0) — [kernel nbd.rst](https://git.kernel.org/pub/scm/linux/kernel/git/torvalds/linux.git/plain/Documentation/admin-guide/blockdev/nbd.rst).
- **Requests already sent on a socket that died** are not resent by the receive path. They are recovered by the block-layer request timeout. Josef Bacik in 2019: "this is what the timeout stuff is supposed to handle. The commands will timeout and we'll resubmit them if we have alive sockets" — [LKML](https://lkml.iu.edu/1905.3/00548.html). A related 2017 patch, "handle single path failures gracefully", says outstanding requests on a dead socket "will timeout and be re-submitted properly" — [commit mirror](https://github.com/Villemoes/linux/commit/f3733247ae7c5fc0fa4c7303438f9e18a6ebb5ec).

### Inferences
- For an agent restart that keeps ext4 mounted, the sequence is:
  1. CONNECT over netlink with `DEAD_CONN_TIMEOUT` set to a value longer than our worst-case restart, for example 60–120 s.
  2. When the old server dies, its socket end closes. The kernel marks the socket dead, new I/O waits in `wait_for_reconnect`, and a `NBD_CMD_LINK_DEAD` multicast event fires.
  3. The new process creates a fresh socketpair and sends `NBD_CMD_RECONFIGURE` with `INDEX` plus the new `SOCK_FD`.
  4. I/O resumes.
- Requests the dead server had *received but not answered* come back only after the request `TIMEOUT` fires and they are requeued. Two consequences:
  - We need a non-zero `NBD_ATTR_TIMEOUT` so those requests get resubmitted. This is my reading of the code paths above. Confirm on 6.18 with a test that kills the server mid-write.
  - The new server must accept replays. Re-applying a WRITE is idempotent, but the write log will contain duplicates.
- The ioctl path cannot do any of this: RECONFIGURE is netlink-only. Our observed "NBD_DO_IT never returns until the server closes its end" is the expected ioctl design.

### Gaps
- nbd.h was fetched from kernel.org (see findings). Runtime behaviour of the two CFLAGs on 6.18 was not tested. For our design: do NOT set `DISCONNECT_ON_CLOSE`, because an agent restart closes fds. Prefer a fixed pool of devices (`nbds_max` large) over `DESTROY_ON_DISCONNECT`. This is inference.
- Not checked against 6.x source: exactly what `nbd_xmit_timeout` does when TIMEOUT=0 (no timeout) on a single-connection device whose socket died. If it only resets the timer, requests in flight at the crash would hang forever even after RECONFIGURE. This must be tested.

## Q3. Command handling rules (FLUSH, FUA, TRIM, WRITE_ZEROES, ordering, limits, flags)

### Takeaway
The protocol lets the server run requests in parallel and reply out of order. FLUSH only has to cover writes **already replied to**. FUA means "durable before the reply". TRIM may be ignored. WRITE_ZEROES must read back as zeroes. DISC requires finishing all outstanding requests and then closing. The protocol says nothing about overlapping in-flight requests, so ordering between overlapping writes is the client's job (the kernel/filesystem). A careful server still serializes overlapping ranges so its *log order* matches its *image order*.

### Cited Findings
All from the NBD protocol spec — [proto.md](https://github.com/NetworkBlockDevice/nbd/blob/master/doc/proto.md):
- **Wire format**:
  - Request: magic `0x25609513`, 16-bit command flags, 16-bit type, 64-bit cookie (formerly "handle"), 64-bit offset, 32-bit length, then the payload (WRITE only). That is 28 bytes.
  - Simple reply: magic `0x67446698`, 32-bit error, 64-bit cookie (16 bytes), then data for a successful READ only.
  - "the server MUST use the same value for cookie as was sent by the client".
- **Ordering**: the server "MAY process commands out of order, and MAY reply out of order". The spec has no rules about overlapping or conflicting in-flight requests, or about a WRITE followed by a READ of the same range. Clients "MUST NOT send a FLUSH until they have replies for all writes it should cover".
- **WRITE**: "The server MUST write the data to disk, and then send the reply message. The server MAY send the reply message before the data has reached permanent storage, unless NBD_CMD_FLAG_FUA is in use." On error, the server "MUST set the appropriate error code".
- **FLUSH**: "The server MUST NOT send a successful reply header for this request before all write requests for which a reply has already been sent to the client have reached permanent storage." Requires `NBD_FLAG_SEND_FLUSH`. Writes, WRITE_ZEROES and TRIM all count as writes for flush/FUA ordering.
- **FUA**: do not reply until the data is on non-volatile storage. A server advertising `NBD_FLAG_SEND_FUA` "MUST accept all commands with this bit set (even by ignoring the bit)" on commands that do not write.
- **TRIM**: "A server MAY discard length bytes starting at offset, but is not required to." Afterwards "a client MUST NOT make any assumptions about the contents" until the range is rewritten.
- **WRITE_ZEROES**: the server "MUST ensure that the data reads back as zero" and "MAY use trimming to zero out the area" unless `NBD_CMD_FLAG_NO_HOLE` is set, in which case "the area MUST be fully provisioned". Advertising `SEND_WRITE_ZEROES` means NO_HOLE "MUST" be supported. With FAST_ZERO the server "MUST fail quickly with NBD_ENOTSUP unless the request can be serviced in less time than a corresponding NBD_CMD_WRITE".
- **DISC**: "The server MUST handle all outstanding requests, shut down the TLS session (if one is running), and close the TCP session." "A client MUST NOT send anything to the server after sending an NBD_CMD_DISC". There is no reply to DISC.
- **Transmission flag bits**:

  | Bit | Flag |
  |---|---|
  | 0 | HAS_FLAGS (must be 1) |
  | 1 | READ_ONLY |
  | 2 | SEND_FLUSH |
  | 3 | SEND_FUA |
  | 4 | ROTATIONAL |
  | 5 | SEND_TRIM |
  | 6 | SEND_WRITE_ZEROES |
  | 7 | SEND_DF |
  | 8 | CAN_MULTI_CONN |
  | 9 | SEND_RESIZE |
  | 10 | SEND_CACHE |
  | 11 | SEND_FAST_ZERO |
  | 12 | BLOCK_STATUS_PAYLOAD |

- **CAN_MULTI_CONN**: the server has no cache, or a cache shared by all connections. If set, FLUSH and FUA effects "MUST be visible across all connections when the server sends its reply". Without it, clients "SHOULD NOT multiplex their commands over more than one connection".
- **Size limits**:
  - Defaults when nothing is advertised: minimum block 1, preferred 4096, maximum payload at least 2^25 = 32 MiB. Clients should cap READ/WRITE at that size.
  - Offset and length must be multiples of the minimum block. Misaligned or out-of-range requests "SHOULD" get `NBD_EINVAL`. Writes beyond the end get `NBD_ENOSPC`.
- **Error values**:

  | Error | Value | Use |
  |---|---|---|
  | EPERM | 1 | write to a read-only export |
  | EIO | 5 | |
  | ENOMEM | 12 | "SHOULD NOT" be returned |
  | EINVAL | 22 | |
  | ENOSPC | 28 | |
  | EOVERFLOW | 75 | |
  | ENOTSUP | 95 | FAST_ZERO only |
  | ESHUTDOWN | 108 | server shutting down |

  The client "SHOULD treat an unexpected error value as if it had been NBD_EINVAL". If a simple-reply READ has already started sending data and then hits an error, a hard disconnect is required.
- **Extended headers**: an EXTENDED_HEADERS extension (request magic `0x21e41c71`, reply magic `0x6e8a278c`, `NBD_OPT_EXTENDED_HEADERS`) adds 64-bit lengths. The base request length is 32-bit.

### Inferences
- **Flags to advertise** to the kernel: `HAS_FLAGS | SEND_FLUSH | SEND_FUA | SEND_TRIM | SEND_WRITE_ZEROES`. Add `CAN_MULTI_CONN` only if we open several sockets and every socket's FLUSH covers all writes; that is easy for us because we have one shared image fd and one log.
  - Do not set `ROTATIONAL`.
  - `SEND_CACHE`, `SEND_DF` and `SEND_FAST_ZERO` are not useful for a local image. The kernel's uapi header defines only READ, WRITE, DISC, FLUSH, TRIM and WRITE_ZEROES (no CACHE, BLOCK_STATUS or DF), and says structured replies are "not supported by kernel yet". So in practice the server needs exactly those six commands and simple replies only — [nbd.h](https://git.kernel.org/pub/scm/linux/kernel/git/torvalds/linux.git/plain/include/uapi/linux/nbd.h).
- **FLUSH = barrier for already-acked writes.** Because FLUSH only covers writes we have already acked, a FLUSH can be answered with `fdatasync(image)` + `fdatasync(log)`, or one group-commit fsync, issued *after* those writes reached the page cache. Writes still in flight at FLUSH time are not covered by the rule. That is why a "goroutine per request" design is legal.
- **FUA = write, then sync that range/log before replying.** Cheapest form: append to log, then `fdatasync` the log (group-committed), then reply. Or use `sync_file_range` / `pwritev2(RWF_DSYNC)` on the image.
- **TRIM**: since the server MAY ignore it, the simplest correct choice for a log-structured design is to log it as a "discard" record and `fallocate(PUNCH_HOLE|KEEP_SIZE)` the image, or simply ack it. ext4 with `discard` or fstrim will send these.
- **WRITE_ZEROES**: must read back zero. Use `fallocate(FALLOC_FL_ZERO_RANGE)`, or PUNCH_HOLE when NO_HOLE is not set, and log a compact "zero range" record rather than megabytes of zeroes.
- **Overlapping writes**: the protocol gives no ordering guarantee between two in-flight overlapping writes; the filesystem must not depend on it. But our *log* must replay to the same bytes as the image. So either:
  - (a) serialize log-append and image-pwrite under one sequence number per request, applying the image write in log order; or
  - (b) keep a small range-lock table so overlapping requests apply in arrival order.
- Max request size for the kernel client is set by the device's queue limits, not by NBD negotiation. Upper bound to plan for: 32 MiB payloads. Pre-allocate buffers sized to max_sectors_kb; I did not confirm the default value for nbd devices.

### Gaps
- The kernel nbd driver's queue limits (max_hw_sectors, max_segments, discard granularity) were not verified against 6.x source this session. Measure them on the device with `/sys/block/nbdX/queue/*`.
- The spec text says nothing about overlapping requests. Absence confirmed for the two excerpts read; not proven for the whole document.

## Q4. Robustness: server death, reconnect, upgrade handoff, IO_FLUSHER, mlock, kernel bugs

### Takeaway
The kernel's NBD driver has had a steady run of disconnect/teardown hang bugs since 2016, several found by syzkaller. One of them, CVE-2022-50314, uses exactly our setup: socketpair + NBD_SET_SOCK + NBD_DO_IT interrupted by a signal. Netlink + DEAD_CONN_TIMEOUT + RECONFIGURE is the upstream-intended way to survive server restarts and upgrades.

### Cited Findings
- **CVE-2022-50314, "nbd: Fix hung when signal interrupts nbd_start_device_ioctl()"** (Shigeru Yoshida, Sept 2022; in 6.0 stable). The syzbot reproducer is literally `socketpair()` → open `/dev/nbd0` → `NBD_SET_SIZE_BLOCKS` → `NBD_SET_SOCK` → `NBD_DO_IT`. "When signal interrupt nbd_start_device_ioctl() waiting the condition atomic_read(&config->recv_threads) == 0, the task can hung because it waits the completion of the inflight IOs." The fix clears the queue, not just shuts the socket — [LKML post](https://lists.openwall.net/linux-kernel/2022/09/07/1163); [6.0 stable backport](https://lkml.iu.edu/hypermail/linux/kernel/2210.2/05163.html). Red Hat rates it a local DoS: "stuck I/O and an unresponsive NBD device" — [Red Hat CVE page](https://access.redhat.com/security/cve/cve-2022-50314).
- **"nbd: fix io hung while disconnecting device"** (Yu Kuai, Huawei, May 2022, commit 09dadb5) — [commit](https://github.com/torvalds/linux/commit/09dadb5985023e27d4740ebd17e6fea4640110e5):
  - qemu-nbd hung in D state in `blk_mq_freeze_queue` → `nbd_add_socket` after `NBD_DISCONNECT` failed with "Send disconnect failed -32" (EPIPE: the server side was already gone).
  - `NBD_CLEAR_SOCK` could not clear requests after commit 2516ab1543fd ("only clear the queue on device teardown"). "request can't complete through timeout because nbd_xmit_timeout() will always return 'BLK_EH_RESET_TIMER', which means such request will never be completed in this situation."
  - The fix makes `NBD_CLEAR_SOCK` clear in-flight requests again.
- **"nbd: fix potential NULL pointer fault in connect and disconnect process"** (Sun Ke, Jan 2020). Connecting and disconnecting the same device quickly could fail with EBUSY in `nbd_start_device`, and a racing open+disconnect could dereference a NULL `recv_workq`. Mike Christie's review discusses guarding `nbd_genl_disconnect` and `nbd_genl_reconfigure` — [LKML thread](https://lists.openwall.net/linux-kernel/2020/01/17/848).
- **"nbd: Disallow ioctls on disconnected block device"** (Markus Pargmann, 2016). After a disconnect is requested, ioctls other than `NBD_CLEAR_SOCK` return `-EBUSY` ("Device is still busy after instructing a disconnect") until reset — [LKML](https://lists.openwall.net/linux-kernel/2016/06/24/291).
- Older: "nbd: fix I/O hang on disconnected nbds" (2009). I/O to a disconnected or half-set-up nbd device hung forever — [commit mirror](https://git.b0tt0m.xyz/mirror/linux/commit/4d48a542b42747c36a5937447d9c3de7c897ea50).
- Dead-connection handling, RECONFIGURE and the uninterruptible dead-timeout fix: see Q2 findings.
- **ioctl vs netlink trade-off, from a production Go user (E2B)**. The rootfs NBD device "is attached through the NBD driver's netlink interface, which the kernel serializes node-wide for the whole attach, or, behind `nbd-attach-via-ioctl`, through its ioctl interface, which locks per device at the cost of one parked thread per attached device (and so of every session on the node if the process is traced, stopped or frozen)" — [e2b-dev/infra docs/ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md).
- **E2B timeouts**: `DirectPathMount` sets `ioTimeout` 90 s and `deadconnTimeout` 30 s "to ensure the guest doesn't hang indefinitely on backend failures" — [DeepWiki summary of e2b-dev/infra path_direct.go](https://deepwiki.com/e2b-dev/infra/3.5-storage-layer-and-caching). This is a secondary, auto-generated source. An independent code read at commit dc9ac94 (Jan 2026) says a "30-second timeout" — [backendbyte](https://backendbyte.com/posts/systems/block-level-copy-on-write-sandboxes/). Both are consistent if 30 s is the dead-connection timeout.
- **E2B after a VM crash**: `BLKFLSBUF` + `fsync` on `/dev/nbdX` returns `EIO` ("device is in error state (broken NBD connection)") or `ENXIO` ("already disconnected/cleared"). They now suppress these on cleanup but still treat EIO as a hard error on normal shutdown — [e2b-dev/infra PR #3276](https://github.com/e2b-dev/infra/pull/3276).
- **E2B host setup**: `modprobe nbd nbds_max=4096`, plus a udev rule `ACTION=="add|change", KERNEL=="nbd*", OPTIONS:="nowatch"` to "Disable inotify watching of change events for NBD devices" — [orchestrator README](https://github.com/e2b-dev/infra/blob/cf8f15bd/packages/orchestrator/README.md). An open issue shows their device pool misbehaving with only 16 devices (kernel 6.8). A maintainer replied: "Our current setup counts with basically infinite number of NBD devices to make our life easier" — [issue #1516](https://github.com/e2b-dev/infra/issues/1516).
- **Device index reuse is flaky**: "An index that was just released can stay busy for a moment, so `nbdnl.Connect` retries for a few seconds before giving up" — [Seiji's Eng Blog, CSI driver built on E2B block storage, Jul 2026](https://schew2381.github.io/posts/sandbox-blockstore-csi-driver/).
- **Blast radius when the server is in the host kernel's I/O path** (same blog):
  - "A dead DaemonSet Pod means every /dev/nbdN on the node stops answering at once and every ext4 mount above them starts throwing I/O errors."
  - "if we tear down while pages are still dirty, writeback's next flush hits a closed socket, ext4 remounts itself read-only, and those blocks quietly go missing".
  - Source: [Seiji's Eng Blog](https://schew2381.github.io/posts/sandbox-blockstore-csi-driver/).
- **PR_SET_IO_FLUSHER** (Linux 5.6+) — [man7 PR_SET_IO_FLUSHER(2const)](https://man7.org/linux/man-pages/man2/PR_SET_IO_FLUSHER.2const.html):
  - "If a user process is involved in the block layer or filesystem I/O path, and can allocate memory while processing I/O requests it must set state to 1 ... allows it special treatment to make progress when allocating memory."
  - Requires `CAP_SYS_RESOURCE`.
  - "The IO_FLUSHER state is inherited by a child process created via fork(2) and is preserved across execve(2)."
  - Examples given: FUSE daemons, SCSI emulation daemons, multipath recovery daemons.
- The kernel already marks the NBD socket itself with `sk_set_memalloc()` when it is (re)attached — [RECONFIGURE commit](https://github.com/josefbacik/linux/commit/b7aa3d39385dc2d95899f9e379623fef446a2acd).

### Inferences
- **Our "NBD_DISCONNECT hung after an earlier SIGKILL" fits a known bug class.** Teardown after an abnormal exit leaves requests in flight that nobody completes. Kernel 6.18 has the 2022 fixes (CVE-2022-50314, the Yu Kuai clear-sock fix). But E2B, Fly.io and Replit all report stuck devices in production (Q6), so assume more such cases exist. Mitigations:
  - Never reuse an index that is not in a clean state. Check `NBD_CMD_STATUS` (connected=0) and/or `/sys/block/nbdX/size == 0` and `/sys/block/nbdX/pid` absent.
  - Retry CONNECT for a few seconds on EBUSY.
  - Keep a quarantine list of indices that misbehaved, and load the module with plenty of devices (`nbds_max`).
  - Prefer netlink so no thread sits in `NBD_DO_IT`. Signals or freezing of that thread is what the CVE reproducer and E2B's note are about.
- **IO_FLUSHER in Go**: prctl applies to the calling thread, and Go has many OS threads. Because the state survives `execve` and is inherited by new threads/children, the simplest robust pattern is to set it, then re-exec:
  1. At start, `prctl(PR_GET_IO_FLUSHER)`.
  2. If it is 0, set it on the current thread and `syscall.Exec` self. Every runtime thread is then cloned from a flagged thread.
  - Alternative: Go's `syscall.AllThreadsSyscall` (Linux, no cgo) can apply prctl to all current threads.
  - This is my design inference. The Go API and its cgo restriction were not verified this session.
  - The agent needs `CAP_SYS_RESOURCE`. In WSL2 it runs as root, so that is fine.
- **Memory**: with a local socketpair, the deadlock risk is our process needing memory (page faults, Go heap growth) while the kernel is trying to write back dirty pages through *our* device. Mitigations:
  - IO_FLUSHER.
  - `mlockall(MCL_CURRENT|MCL_FUTURE)` or a bounded, pre-allocated buffer pool.
  - A Go `GOMEMLIMIT` / fixed-size arenas, so the write path does not allocate.
  - E2B measured that per-request `make([]byte, len)` was 47% of cumulative allocations (Q6). That is evidence the write path must reuse buffers.
- **Agent upgrades without unmounting**:
  - (a) Old agent hands the socket fd and image fds to the new agent over a unix socket with `SCM_RIGHTS` (seamless, zero I/O errors).
  - (b) Old agent exits; new agent creates a new socketpair and sends `NBD_CMD_RECONFIGURE` within `DEAD_CONN_TIMEOUT`. In-flight requests come back via TIMEOUT requeue (Q2).
  - Option (b) also covers crashes, so build (b) first and add (a) as an optimization. Either way the server must drain and fsync its log before handing over.

### Gaps
- Not verified: the exact 6.18 behaviour of `nbd_xmit_timeout` with TIMEOUT=0 vs >0 on a single dead connection, i.e. whether requests that were in flight at the crash get requeued after RECONFIGURE. Needs a kill-mid-write test on WSL2 6.18.
- No source found on mlockall specifically for NBD servers. Recommendation above is inference.
- The CFLAG bit values are now confirmed from nbd.h (Q2), but their runtime behaviour around crashes was not tested.

## Q5. Write log inside the server (segments, group commit, CRC32C, reference projects)

### Takeaway
Copy etcd's proven layout: segmented, pre-allocated files about 64 MB each; 8-byte-aligned records with a length word that cannot be torn; a CRC per record; a "cut" to a new segment when the size limit is hit. Add group commit so one `fdatasync` covers every write acked since the last FLUSH. tidwall/wal (MIT) is a simple indexed-entry WAL with batch writes and front/back truncation. It does not provide group commit or CRC32C by itself (not verified in code this session).

### Cited Findings
- **etcd WAL** (package `go.etcd.io/etcd/server/v3/storage/wal`, published Oct 22 2026, Apache-2.0) — [pkg.go.dev](https://pkg.go.dev/go.etcd.io/etcd/server/v3/storage/wal):
  - "made up of a number of segmented WAL files".
  - "Each WAL file is a stream of WAL records. A WAL record is a length field and a wal record protobuf. The record protobuf contains a CRC, a type, and a data payload."
  - "The length field is a 64-bit packed structure holding the length of the remaining logical record data in its lower 56 bits and its physical padding in the first three bits of the most significant byte. Each record is 8-byte aligned so that the length field is never torn."
  - "The CRC contains the CRC32 value of all record protobufs preceding the current record" (a rolling CRC).
  - Files are named `$seq-$index.wal`. "WAL will cut its current tail wal file if its size exceeds 64 MB."
  - API includes `Repair`, `Verify`, `NewDecoderAdvanced(continueOnCrcError ...)` and `SetUnsafeNoFsync`.
  - Latest server module v3.7.3 (2026-10-22) — [Go proxy](https://proxy.golang.org/go.etcd.io/etcd/server/v3/@latest).
- **tidwall/wal** (MIT, ~733 stars, 21 open issues): "A simple and fast write ahead log for Go". Features: "High durability, Fast operations, Monotonic indexes, Batch writes, Log truncation from front or back." API: `Write(index, data)`, `WriteBatch`, `Read(index)`, `TruncateFront/Back` — [GitHub README](https://github.com/tidwall/wal). Latest tag v1.2.1 (2025-08-31) — [Go proxy](https://proxy.golang.org/github.com/tidwall/wal/@latest).

### Inferences
- **Record format for an NBD write log**: `[u64 len|pad][u32 crc32c][u8 type][u64 seq][u64 offset][u32 length][payload]`. Use CRC32C (Castagnoli; hardware-accelerated in Go's `hash/crc32` on amd64/arm64) per record, rather than etcd's rolling CRC. A per-record CRC lets a reader resync after a torn tail.
  - Types: WRITE, ZERO(range), DISCARD(range), FLUSH-marker, SEGMENT-HEADER.
  - Writes are already sector-aligned, so keep records 8- or 512-byte aligned. Aligned records even allow O_DIRECT appends.
- **Segment size**: 64 MB (etcd) is a good default. Pre-allocate with `fallocate` and keep one spare segment ready so a cut never stalls the I/O path. etcd's file pipeline does this; noted from knowledge, not re-verified this session.
- **Group commit**: one log-writer goroutine owns the tail. Requests enqueue (seq, payload ref). On FLUSH or FUA, the writer issues a single `fdatasync(log)` covering everything appended so far, then completes all waiters whose seq ≤ synced seq. This exactly matches NBD FLUSH semantics, which only cover already-acked writes (Q3).
- **Image vs log**: if the log is the durability source, the image `pwrite` can stay buffered and be `fdatasync`'d lazily or at checkpoint. The log can then be truncated (`TruncateFront`-style) up to the checkpoint seq. This is the classic WAL+checkpoint split that etcd (snapshot + `ReleaseLockTo`) uses.

### Gaps
- Did not fetch NATS JetStream filestore, Litestream or LiteFS docs this session (tool-call budget). Their block sizes and checksum choices are not cited here.
- tidwall/wal default segment size and checksum behaviour not verified in code.

## Q6. Production users of NBD (Go or otherwise) for VM/container disks

### Takeaway
NBD from Go is in real production at **E2B**: an in-process userspace server per Firecracker sandbox over AF_UNIX socketpairs, attached via netlink. **Fly.io's Sprites** use NBD for their newer "Sprites Block Device". But two big operators moved *away* from host-kernel NBD because of hangs: **Fly.io** (stuck nbd kernel threads on network disruption → iSCSI for migrations) and **Replit** ("unexpected deadlocks and node failures" with hundreds of NBD devices → vhost-user virtio-blk with Cloud Hypervisor).

### Cited Findings
- **E2B (e2b-dev/infra, Go)** — [docs/ARCHITECTURE.md](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md):
  - "writes go to a per-sandbox COW cache exposed to Firecracker as an NBD block device served by an in-process userspace NBD server. On pause, the dirty blocks are exported as a diff."
  - The repo is active: newest orchestrator commit 2026-11-16 — [Go proxy](https://proxy.golang.org/github.com/e2b-dev/infra/packages/orchestrator/@latest).
- **E2B details from a code read at commit dc9ac94 (16 Jan 2026)** — [backendbyte](https://backendbyte.com/posts/systems/block-level-copy-on-write-sandboxes/):
  - `DirectPathMount.Open` takes a slot from a device pool, creates `AF_UNIX` socketpairs ("how many per device is a feature flag"), and attaches with `nbdnl.Connect` over netlink.
  - The server advertises only `FlagHasFlags | FlagCanMulticonn`. TRIM is answered with success and does nothing. FLUSH returns "not supported" and is not advertised.
  - The cache is a sparse file, mmapped, with a `sync.Map` dirty set per 4 KiB block. Pause exports dirty blocks; all-zero blocks become one bit.
- **E2B allocation profile**: a (closed, unmerged) PR "perf(nbd): zero-alloc, zero-copy synchronous dispatch" (Apr 2026) — [PR #2395](https://github.com/e2b-dev/infra/pull/2395):
  - Profiling on n2-highmem-80 nodes found `make([]byte, request.Length)` per write = 57 TB cumulative allocs (47%), and per-read buffers = 20 TB (16%).
  - It proposed replacing "async goroutine-per-request NBD dispatch with a synchronous loop", reading socket data straight into the mmap and replying to reads with `writev`. Parallelism would come from `FlagCanMulticonn` (multiple sockets) instead of goroutines.
  - Closed by the author: "Closing for now as this is a more invasive change."
- **Fly.io (migrations)**: "We started out using nbd. But we kept getting stuck nbd kernel threads when there was any kind of network disruption ... it was simpler just to spike out an iSCSI implementation". They also call nbd "a sort of dm-user userland block device; to prototype a new block device ... just write an nbd server" — [Fly.io blog, "Making Machines Move"](https://fly.io/blog/machine-migrations/).
- **Fly.io (Sprites Block Device)**: SBD "takes a bucket and presents it to the Linux kernel as a block device, over NBD". A daemon `sbd serve` answers reads and writes from a local cache, uploads dirty blocks in the background, and "flushes on demand". "If SBD itself dies, the whole Sprite restarts, because a clean restart is the only way back to a disk you can trust." It replaced JuiceFS after a 400-Sprite × ~5,000-cycle harness showed checkpoint loss — [Fly.io blog, "SBD: We Have a Filesystem at Home"](https://fly.io/blog/sprites-block-device/) (publication date not shown in fetched text).
- **Fly.io (images)**: an experimental 2024 feature ran overlaybd "as a userspace daemon, exposing a virtual block device via TCMU" for lazy image pulls — [Fly community, Mar 2024](https://community.fly.io/t/experimental-speedy-machine-creation-with-overlaybd/18958). A community project on Fly uses ublk instead of nbd ("No nbd client-server to deal with"), suggesting Fly kernels gained ublk — [Fly community, Jul 2026](https://community.fly.io/t/elide-userspace-block-devices-lsvd-ublk-tigris/28256).
- **Replit (Nov 2026)** — [Replit, "Inside Replit's New Sandbox Engine, Part 1"](https://frontier.replit.com/sandbox-engine-microvms-part-1/):
  - "we wrote a vhost-user virtio-blk backend ... runs alongside Cloud Hypervisor ... It also moves away from managing hundreds of network block devices in one host kernel, which caused us lots of pain in the past due to unexpected deadlocks and node failures."
  - "We also implemented graceful storage reconnection, so that rollouts can drain outstanding I/O, persist the disk, and reconnect without restarting the guest."
- **Koyeb**: the search found only their move away from virtio-fs (it broke Cloud Hypervisor snapshot restore), nothing on NBD — [Koyeb blog, Aug 2025](https://www.koyeb.com/blog/scale-to-zero-wake-vms-in-200-ms-with-light-sleep-ebpf-and-snapshots).
- **CodeSandbox**: the search found only their memory-decompression post (150,000+ microVMs/month), nothing on NBD disks — [CodeSandbox blog, May 2024](https://codesandbox.io/blog/how-we-scale-our-microvm-infrastructure-using-low-latency-memory-decompression).
- **Loophole Labs Silo** (Go; NBD exposure via `pkg/expose`): **AGPL-3.0 and ARCHIVED**, ~38 stars, created 2024-01 — [GitHub](https://github.com/loopholelabs/silo); last tag v0.2.21 (2025-08-07) — [Go proxy](https://proxy.golang.org/github.com/loopholelabs/silo/@latest). r3map's README points to Silo as "an even higher-performance, production-ready library" — [r3map README](https://github.com/pojntfx/r3map).
- **A CSI driver built on E2B's block storage** uses 4 sockets per device. On blk-mq: "NBD registers the sockets as blk-mq hardware queues and dispatches on the CPU that submitted the request, so reads from one CPU stay on one socket" — [Seiji's Eng Blog, Jul 2026](https://schew2381.github.io/posts/sandbox-blockstore-csi-driver/). The same post claims "Four is the kernel's own default for nbd". That is unverified. The kernel docs say the module parameter `nbds_max` defaults to 16 *devices* (`max_part` to 0) — [kernel nbd.rst](https://git.kernel.org/pub/scm/linux/kernel/git/torvalds/linux.git/plain/Documentation/admin-guide/blockdev/nbd.rst). I found no kernel default of four connections; connections per device are chosen by whoever sends CONNECT.

### Inferences
- Our setup is closest to E2B (Go, in-process, socketpair, netlink) and to the CSI-driver blog: a host-kernel ext4 on nbd. The CSI case is the riskier one, because our process sits in the host's own writeback path. Our ext4 is mounted in the *host* kernel (Podman), not in a guest, which matches the CSI case.
- Lessons to copy:
  - netlink attach with a dead-connection timeout;
  - multiple sockets with CAN_MULTI_CONN for parallelism;
  - zero-alloc buffers;
  - large `nbds_max` and the udev `nowatch` rule;
  - retry on busy index;
  - treat EIO/ENXIO at teardown as expected after a crash.
- Lesson from Fly/Replit: NBD hangs are a real operational cost. Design for "restart the VPS" as the recovery of last resort, and make the write log the source of truth so a restart loses nothing that was acked as flushed.

### Gaps
- No public NBD material found for Koyeb, CodeSandbox disks, or Modal in this session.
- No date for Fly's SBD post in the fetched text.

## Q7. Later microVM tier: vhost-user-blk backends

### Takeaway
Production practice in 2025-26 is Rust or C. Replit wrote a vhost-user virtio-blk backend for Cloud Hypervisor. Ubicloud's `ubiblk` (Rust, AGPL-3.0) ships a vhost-user-blk backend plus an experimental ublk backend. I found no maintained Go vhost-user-blk backend.

### Cited Findings
- **Replit**: custom vhost-user virtio-blk backend alongside Cloud Hypervisor, in production "for a few months" as of Nov 2026. It was described as a "sync/async hybrid model" after "five to seven iterations" — [Replit](https://frontier.replit.com/sandbox-engine-microvms-part-1/).
- **ubicloud/ubiblk**: Rust (+C); AGPL-3.0; created 2025-04-28; ~580 commits by the main author. "The `vhost-backend` binary launches a vhost-user-blk backend based on a TOML configuration file". `ublk-backend` is "experimental" and "Requires a Linux kernel with CONFIG_BLK_DEV_UBLK". Features include lazy "stripe" fetching from a source image with a metadata file, and a JSON RPC socket. Needs Intel `isa-l_crypto` — [GitHub README](https://github.com/ubicloud/ubiblk).
- **rust-vmm `vhost-user-backend` crate**: v0.24.1, updated 2026-11-13, Apache-2.0, ~2.59M downloads, 18 dependents. "A framework to build vhost-user backend service daemon" (`VhostUserDaemon`, `VhostUserBackendMut`, `VringT`; worker threads per virtqueue) — [crates.io](https://crates.io/crates/vhost-user-backend). The old standalone repo is archived; the code lives in rust-vmm/vhost — [GitHub](https://github.com/rust-vmm/vhost-user-backend/). Stefan Hajnoczi's FOSDEM 2023 vhost-user-blk talk points Rust implementers at this crate — [slides](https://vmsplice.net/~stefan/stefanha-fosdem-2023.pdf).
- **Firecracker** merged a vhost-user-blk *frontend* in Nov 2023 — [PR #4170](https://github.com/firecracker-microvm/firecracker/pull/4170). Its docs still label it "developer preview" — [Firecracker docs](https://github.com/firecracker-microvm/firecracker/blob/main/docs/api_requests/block-vhost-user.md):
  - "Firecracker only implements a vhost-user frontend".
  - Guest memory must be memfd `MAP_SHARED`, and "page faults to a shared memory mapping take significantly longer (up to 24% in our testing)".
  - There is no host page-cache benefit.
  - Re-`PUT` of a drive closes the backend connection ("Users may need to restart their backend").
  - Reference backends: QEMU, Cloud Hypervisor, crosvm, SPDK.

### Inferences
- If the microVM tier uses Cloud Hypervisor or QEMU, a vhost-user-blk backend avoids the host nbd driver entirely. That removes the shared-kernel deadlock class Replit describes, and it is all userspace: no extra kernel modules, so it works on WSL2 too. The write-log and bitmap logic should live behind an interface so it can sit behind NBD now and vhost-user-blk later.

### Gaps
- No Go vhost-user-blk backend turned up in one targeted search. Only Rust (rust-vmm crate, ubiblk, Cloud Hypervisor, crosvm) and C (QEMU, SPDK) appeared. A Go backend would have to implement the vhost-user control protocol and virtqueue processing over shared guest memory itself. The search was not exhaustive.
- VDUSE (kernel vDPA-device-in-userspace) was not researched. Like ublk, it needs a kernel module that WSL2's kernel likely lacks.
