# 0031. What an app's page and the admin pages show: requests, logs, copies and failovers

Status: Accepted · 2026-11-22

## Problem

On 2026-11-22 we read the live site as the platform admin ([0030](0030-plain-words-and-prices.md) came from the same review). An app's page, and the pages the admin watches, said things that were wrong or hard to use:

1. **Live logs hid the copy that serves.** They showed an app's five newest copies. `roastanas`'s standby had been replaced more than four times since its primary started, so the logs showed the standby and four removed copies, and not the primary on meshly-amd-2 that served every visitor.
2. **A failed health check named a port nobody set.** `rmq` was set to port 80; its error said "port 44497 refuses connections". That was the host port its container was published on, different after every restart.
3. **One error said its first words twice:** "the container runtime is not working: the container runtime is not working: podman ps: …". The agent wrote them, and the control plane added them again; the machine page added them a third time as its title.
4. **The serving copy was hard to find.** `roastanas`'s Copies table had 17 rows; 2 were current.
5. **"Serving visitors: 1 of 2" looked like a fault** when all was well: the 2 counted the standby, which never serves.
6. **Metrics had only CPU and memory, for all copies together.** For a web app, people want to know how many requests it gets, how many fail, and how long answers take.
7. **Logs had no search, no download, and no way to pick a copy** (the history had a search, the live view nothing).
8. **The port warning was easy to ignore.** `rabbitmq:management` lists 8 ports; the form warned and kept port 80, which is how `rmq` failed.
9. **"49 failovers are waiting for room"** with 4 apps on the platform. The count took every failover not yet back, including those of deleted apps (named like `rabbitmq~1795173271691`) and failed ones that will never come back, counted every lost copy of an app separately, and, as we found while testing locally, kept failovers open for ever when the copy that replaced a lost one ended before it served: the app served again through a later copy, and the failover still said "not yet".
10. **"Average time back to serving: 4751.6 s"** instead of 1 h 19 min.
11. **A full card for every organization** on the platform overview, empty test ones included. With many organizations the page becomes a long scroll.
12. **A machine with no name showed its id twice** ("m-e7dfd533 m-e7dfd533").

## Options

Only request numbers (6) needed a real choice; the rest are fixes.

**Where to count requests.** Visitors reach an app through Cloudflare, nginx, Piko's proxy, a Piko tunnel to the agent, and the agent's forward to the container. The agent copies the stream's bytes and doesn't look at them.

| Option | Good | Problem |
|---|---|---|
| nginx's access log on the main server | Already there | One server's log file to parse and ship; misses nothing only while every app goes through that one nginx. Doesn't scale past one front server, and custom domains enter elsewhere |
| Piko's own metrics | No code of ours | Piko v0.10's proxy metrics have no endpoint label: one number for every app together |
| An HTTP reverse proxy in the agent (Go's `httputil.ReverseProxy`) | Exact, and could add things later (retries, headers) | It changes what reaches the app: it rewrites hop-by-hop headers and `X-Forwarded-For`, re-chunks bodies, and needs care with WebSockets and streaming. Every app's traffic would depend on it being right |
| **Read a copy of each direction on the side, as HTTP/1, and change nothing** | The bytes reach the app exactly as before. Works on every machine, whatever is in front | Only HTTP/1 is understood; HTTP/2 without TLS (rare here) and non-HTTP apps aren't counted. A side reader that falls behind gives up on that stream rather than slowing it |

**What to keep.** Counts per 5 s reading (requests, 5xx plus refused connections, 4xx), the time from a request reaching the machine to the first line of its answer as a sum and a count (for the average), and a histogram of those times (10 ms to 10 s), so VictoriaMetrics can work out the 95th percentile across copies and steps. A percentile computed on the machine can't be combined across copies.

**The port (8).** Refuse a port the image doesn't list; allow it with only a warning (what we had); or allow it once its owner ticks that they know the app listens there. An image's list isn't always right (an app may read `PORT`), so refusing would block real apps.

**Many clouds (11).** A searchable table, the busiest first, with empty clouds folded away and each row opening that cloud's full card; or paging through cards. The table shows all clouds at a glance; the card is still there for one.

## Decision

- **Request numbers** are counted on the side in the agent (`internal/agent/traffic.go`) and sent with each copy's reading as `traffic` ([agent protocol](../../contracts/agent-protocol.md)). The control plane keeps them as `cc_http_*` series (`internal/cp/traffic.go`; the SQLite store for development keeps them too, without the percentile). An app's Metrics tab shows requests a minute with the failed ones, the time to answer (average and 95 in 100), and totals for the window; CPU and memory stay below. It and the logs can show one copy or all of them.
- **Live logs** list running copies first, the primary first, then the newest that stopped (up to 10 copies). The view shows the running ones, with a list to pick any copy, a filter for lines, and **Download**. The history takes `?instance=` and has **Download** too.
- **The health check** names the app's own port: "port 80 refuses connections: nothing in the container listens on it". The message no longer changes with every restart.
- **Runtime errors** say "the container runtime is not working" once; the machine page shows podman's own words under that title and says what to do.
- **The Copies table** lists current copies first and folds the old ones under "Show 15 earlier copies" (unless nothing runs). **Serving visitors** counts the copies meant to serve, and says whether the warm standby is ready.
- **The port:** each port the image lists is a button, named when it is a well-known one ("15672 · web UI", "5672 · AMQP, not web"); a port the image doesn't list goes on only after "Keep port 80: I know the app listens there" is ticked.
- **Failovers:** the overview counts apps waiting for room, once each, only while the app can still run. A failover follows the next copy when the one that replaced the lost copy ends before it serves, and one left tied to a copy that is gone is complete once another copy serves, as of when that copy started. The list names deleted apps by their own name with a **Deleted** tag, and says "Never: the app failed" or "Never: deleted" instead of "Not yet". Durations read as "1 h 19 min".
- **The platform overview** is a table of clouds with a search, community first, then the busiest; clouds with no machine and no app are folded away; a row opens that cloud. An organization's admin, with one cloud, still sees its card.
- **A machine with no name** shows "No name" above its id.

## Why

Each fix makes the page say what is true, in the words its reader uses. Request numbers are the one figure people look at first for a web app, and reading on the side is the only option that can't break an app's traffic: if the reader is wrong, a number is wrong, never a request. Counting at the agent also works the same for the community's laptops, an organization's servers and custom domains.

Checked on 2026-11-22:

- **Tests:**
  - `go test ./internal/cp/` and `./internal/agent/` pass (the NBD tests, which hang on WSL, were skipped locally). The race detector couldn't run locally (no C headers); CI runs it.
  - In the agent, through `forward`: requests counted by class and timed over keep-alive, a body, HEAD, 404 and 500, with the bytes unchanged. A database-like stream where the server speaks first, then echoes binary, passes untouched and isn't counted. A refused connection counts as a failed request. A tap nobody reads shuts instead of blocking.
  - In the control plane: the serving copy comes first of 7 in live logs. The overview counts 1 app when 3 have open failovers (one active, one failed, one deleted), two each. A failover follows the next copy after its first replacement dies, and closes when that one serves; an old one tied to a dead copy closes at the serving copy's start, not now. The health check names port 80.
  - Both metric stores return requests, failures, the average, and (VictoriaMetrics) a 95th percentile between 50 and 250 ms for a known histogram.
- **Locally, end to end,** with one machine and the `traefik/whoami` image through Piko, about a minute of requests:
  - The Metrics tab showed about 230 requests a minute, the 500s as failures, an average near 45 ms and 95 in 100 within about 210 ms.
  - The log filter and Download worked.
  - The port buttons for `rabbitmq:management` appeared, and Continue was refused until a port was picked.
  - The clouds table searched and opened a cloud.
  - The failovers left open by restarts closed, and read in minutes.
- **We found** that VictoriaMetrics fills the newest point of a range query from the one before it (it may be incomplete). That's harmless for an average, but it counted a step's requests twice. The step still under way is left out of request graphs.

## What it costs

- **Every visitor's byte is copied once more on its machine,** and each HTTP stream has two small goroutines. Each side reader buffers at most 32 writes per direction, then gives up on that stream.
- **HTTP/2 without TLS and non-HTTP apps get no request numbers,** and nor do machines whose agent predates this change. The time measured is on the machine: it leaves out the visitor's network, Cloudflare and Piko.
- **More series in VictoriaMetrics:** 16 per copy and reading with traffic, nothing for quiet ones.
- **A failover closed late is an upper bound.** One whose new copy ended unseen is complete as of when the copy serving now started: the app may have served earlier through a copy that left no trace.
- **One more query on each sync of a serving copy** (the open failovers of its app, indexed).
- **The port labels are a fixed list:** right for common images, silent for the rest.
