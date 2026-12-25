# 0047. A sandbox reaches the websites it lists, through a filter on its machine; and a browser template

Status: Accepted · 2026-12-25 · Builds on [0046](0046-agent-sandboxes.md) (agent sandboxes) · Code: `internal/agent/sandboxnet.go`, `internal/labguest/sandbox_net.go`, `internal/proto/internet.go`, `internal/cp/sandboxes.go`

## Problem

A sandbox (0046) has no network. That keeps people's code off everyone's networks, but an agent often needs a little of the internet: `pip install` a package its template lacks, `git clone` a repository, call an API, or open a real website in a browser. People asked for two things:

- **A browser in a sandbox**, to take screenshots, make PDFs and test pages. Chromium runs in a sandbox once it is installed; without the internet it can only open pages the sandbox serves itself.
- **Some internet**, limited to the websites the caller names, off unless asked for.

0046 turned down internet through the machine's own connection: a stranger's code would use the machine owner's address. That still matters, so the owner has to say yes, and what a sandbox can do with the connection has to be small and visible.

## Options

For the way out:

1. **Through Meshly's gateways** (0044's WireGuard egress): websites see a gateway's address, not the owner's. The right end state, but every sandbox machine would need a tunnel to a gateway, and gateways cost money per machine. Later.
2. **Through the machine's own connection, with the owner's consent and a filter** (chosen). The owner turns it on with `meshly labs internet on`; the admin already chose to trust the machine with sandboxes (0046). The filter keeps sandboxes to websites, by name, on the web's ports, never the owner's own network.
3. **A plain route out (NAT), with firewall rules.** Simple, but a sandbox could reach any address and port, and rules by address can't say "only pypi.org": a CDN's addresses serve thousands of sites.

For the filter:

- **A transparent filter that steers names** (chosen). The sandbox's only name server is the filter. It answers a listed name with its own address; any other name doesn't exist. Programs then connect to the filter on port 80 or 443 without knowing it is there, and the filter reads which website they ask for: the TLS server name (SNI) or the HTTP Host. Nothing to configure inside the sandbox, no proxy variables, and it works for curl, pip, git, npm and Chromium alike. It needs no iptables (some machines, like WSL, have none) and no route out of the sandbox's namespace at all.
- An HTTP proxy (`HTTP_PROXY`, CONNECT) would need every program set up for it, and many ignore the variables.
- Redirecting with iptables or nftables (REDIRECT, TPROXY) needs those tools on every machine, and gives the sandbox a route out that one wrong rule opens.

For the browser: **a fourth built-in template** (chosen), `browser`: Ubuntu 24.04 with Playwright for Python and its Chromium, installed when the template is made. People could make it themselves as a custom template, but it takes minutes to make and has known traps (fonts, system libraries, Chromium's own sandbox as root); a built-in one is made ahead on trusted machines.

## Decision

**What a caller asks for** (`contracts/sandbox-api.yaml` 0.2.0): `POST /sandboxes` takes `internet: {"allow": [...]}`:

- `example.com`: that name only. `*.example.com`: any name under it, not `example.com` itself. `*`: any public website.
- At most 100. No addresses, ports, paths or URLs (`proto.CleanInternetAllow`). Lower case, each once, in the order given.
- An empty list, or none, is no network at all, as before.
- `POST /sandboxes/{id}/internet` changes the list while it runs (an empty one takes it away); its machine applies it within two seconds, and connections already open stay.
- The sandbox shows `internet: {allow, blocked}`: `blocked` is the last 20 names its filter turned away, newest last, so a caller sees what to add; a name drops off once a change to the list allows it.

**Where it runs:** only on a machine whose host report says `sandbox_internet` (`machines.sandbox_internet`): it runs sandboxes, jailed, its guest agent has the `net` call (`labguest/sandbox-net/v1`), and its owner said yes (`meshly labs internet on`, kept in `owner.json`). With none, a create answers 503 `no_capacity` saying so. If the owner turns it off, running sandboxes lose the internet within seconds and the machine gets no new ones with internet; one placed there can't be given it (409).

**Every sandbox has a network card**, connected only when it has the internet. A Firecracker snapshot keeps its devices, so a card can't be added to a sandbox restored from a snapshot without one: every sandbox template (`nic: true`) is made with a card whose TAP device, `ccsb0`, is in a network namespace of its own with nothing else in it, and every sandbox is restored with a TAP of the same name (the snapshot opens it by name) in a namespace of its own (`cclab-…`). Unconnected, the namespace has no address and no route: the card reaches nothing. Only templates with a card have it in their key; labs' templates keep theirs. Machines not jailed have no card (the TAP belongs in the jail's namespace) and no internet.

**The filter** (`internal/agent/sandboxnet.go`), one per sandbox with the internet, inside the agent:

- `10.66.0.1/24` on the sandbox's TAP; the guest's card gets `10.66.0.2/24` and `/etc/resolv.conf` naming only `10.66.0.1`, with no default route (the guest agent's `net` call, or `init`'s `net` when it starts with the internet).
- The filter's sockets are made in the sandbox's namespace (a thread switched into it, `inNetns`) and used from the agent's goroutines; its own connections out are made in the machine's namespace.
- **Names:** a listed name is answered with `10.66.0.1` (A records, TTL 30) once the machine looks it up and finds a public address. Other query types for it get an empty answer, so programs use IPv4. An unlisted name, or one with only private addresses, gets "no such name" and is noted as turned away.
- **Websites:** on 443 it reads the TLS client hello for the server name, on 80 the HTTP request's Host; it checks the name against the list again (a program may skip the name server), looks it up from the machine, dials its public addresses (IPv4 first, four at most), sends what it read, then copies bytes both ways. TLS stays end to end: the filter never decrypts. A plain HTTP request it won't join gets a short answer saying why (403 not on the list, 403 an address instead of a name, 405 a proxy's CONNECT, 429 out of bytes, 502 unreachable).
- **Never** a private, shared (100.64.0.0/10, also Meshly's private network), loopback, link-local (a cloud's metadata at 169.254.169.254), multicast, reserved or documentation address, the IPv6 forms that carry an IPv4 address inside (NAT64, 6to4, Teredo), nor one of the machine's own addresses (read again each minute).
- **Limits per sandbox:** 256 connections open at once; 20 new connections a second (bursts of 200); 100 name queries a second (bursts of 400); 10 MB a second both ways together (bursts of 32 MB); 10 GB over its life. A connection quiet both ways for 10 minutes ends. Lookups are kept a minute ("no such name" 30 seconds).
- **What it logs:** each website a sandbox reaches, once; each name turned away, once (at most 200 lines a sandbox); and when it stops, how many connections, websites, megabytes and names turned away.

**What the list does not stop:** it keeps a sandbox to the names it shows, not to what a website's servers do with them. A CDN that serves a connection for one name as another site's (domain fronting, or an encrypted client hello made with keys the program brought along; the name server never hands those keys out) is a way around it. So is plain HTTP's keep-alive: the filter reads a connection's first request only, so later requests on it go to the same server whatever Host they name. The filter lets a client hello's encrypted client hello extension through: Chromium puts a decoy one (GREASE) in every hello, and turning those away would break the browser. What no program in a sandbox can do, whatever it sends, is reach a private address, the machine's own services, or a port other than 80 and 443.

**The browser template:** `browser`, Ubuntu 24.04 with `pip install playwright==1.66.1` and `playwright install --with-deps chromium` into `/ms-playwright` (root's Playwright finds it there too), and a `chromium` command for quick screenshots, PDFs and a page's HTML (`--no-sandbox`: the sandbox is its own VM, and Playwright turns Chromium's sandbox off as root itself). That command is Playwright's headless shell, the build Playwright runs without a window: full Chromium, run by itself, kept asking Google's services for updates and the time, which the filter only turned away (they filled the names a sandbox shows as turned away), and its first screenshot in a sandbox took 14 to 31 s, the shell's 3 to 6. It defaults to 2048 MB and 2 CPUs, and refuses less than 1024 MB. Before its snapshot it opens a page once, so Chromium's files are in the snapshot's memory and the first launch is quick. The version is pinned so every machine makes the same template; a new version changes its key. Templates now say their `memory_mb`, `min_memory_mb` and `cpus`.

**The dashboard and SDK:** the quick start has an internet choice (none, these websites, every website) and the browser template; a sandbox's row shows its websites and what was turned away; the admin's machine list shows which machines give the internet. The SDK's `create` takes `internet`, and `sandbox.setInternet(allow)` changes it; the MCP server's `sandbox_create` takes `internet`, with `sandbox_set_internet` and `sandbox_screenshot` tools (the latter answers the page's picture, so an agent sees it).

## Measured

On the dev machine (WSL2, x86-64, jailed Firecracker 1.18, a control plane and one lab machine), 2026-12-25. A test drove the API end to end and 58 checks passed: the owner's consent, names steered and refused, TLS end to end, no reach to addresses, private names, other ports or UDP, a Host or SNI swapped, changes while running, the owner's off, and the browser. Then, with the templates made:

| What | Time |
|---|---|
| A sandbox from a made template, network card and all, without or with the internet (API call to running) | 0.5 s |
| The internet given to a running sandbox that had none: works after | 1.2 s |
| A website added to a sandbox with the internet: works after | 0.4–1.0 s |
| Taken away; the owner's off: connections fail after | 0.04 s; 0.09 s |
| The owner's choice reaches the control plane | 0.2 s |
| One HTTPS request to pypi.org from a sandbox, through the filter, against the machine itself (median of 5) | 630 ms against 559 ms |
| `pip install humanize`, pypi.org and files.pythonhosted.org listed | 4.4 s |
| The browser template, first made on a machine (Chromium, its libraries and fonts downloaded) | 11–18 min |
| Playwright in a browser sandbox: launch Chromium, open example.com, screenshot | 5.2 s the first time, then 1.7 s |
| The `chromium` command's screenshot of example.com | 3–6 s the first time, then 1–2 s |
| The MCP server's `sandbox_screenshot`, from Windows: example.com; then Wikipedia's whole page | about 6 s; 3–5 s |

- The browser template's first build failed: Playwright's own Node.js needs `libatomic1`, which Ubuntu's image lacks. Its packages have it now, and a test says so.
- One start in about 30 took 4.4 s, waiting for the agent's next sync on the busy test machine (other agents run there too); it did not happen again in the next 9 tries.

## Consequences

- A machine needs the new agent and lab tools (`labguest` with `labguest/sandbox-net/v1`) to give sandboxes the internet. With older tools it runs sandboxes without it, as before.
- Every sandbox template is made again once after the update (its key now has the card). Labs' templates are not.
- Websites see the machine's address. An owner who allows sandboxes the internet takes on what they do with it, within the filter's limits: it is their choice to make, off by default, and `meshly status` shows it.
- The allow list is a seat belt, not a vault: it stops mistakes and casual reach, not a determined program on a CDN that fronts domains. Private networks stay out of reach either way.
- No UDP but the name server: QUIC (HTTP/3) falls back to TCP; no other ports (SSH, databases, mail).

## Later

The internet through Meshly's gateways (0044), so websites see a gateway's address and community machines can give it safely; per-organization defaults and lists the admin sets; HTTP/3; a log of every connection for the caller, not only the names turned away.
