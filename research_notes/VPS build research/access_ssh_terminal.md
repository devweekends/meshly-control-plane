# VPS access for machines behind NAT: SSH and a browser terminal (and is Piko the right carrier?)

Scope: how a Meshly user reaches a VPS (container "shell" tier or microVM "full" tier, per `docs/decisions/0017-vps.md`) that runs on a machine which only dials out, both with `ssh` from a terminal and with a terminal in the dashboard. Researched 2026-11-15.

How things were checked:
- **Piko**: verified by reading the v0.10.1 source, cloned at tag `v0.10.1` (commit `4ac095ae`). File paths below are relative to https://github.com/andydunstall/piko/tree/v0.10.1.
- **Meshly**: verified by reading the repo (`internal/agent/tunnel.go`, decisions 0003/0010/0011/0017, the 2026-11-07 incident, `scripts/ops/piko-timeouts.sh`, `scripts/dev-up.sh`).
- **gorilla/websocket, hashicorp/yamux, Kubernetes constants and the Coder `config-ssh` source**: verified by fetching the raw source.
- **Cloudflare, Coder networking, Teleport, Fly and x/crypto/ssh**: taken from their docs pages.
- **Package versions**: taken from registry.npmjs.org and proxy.golang.org on 2026-11-15.
- Any claim marked "(not fetched this session)" comes from general knowledge and must be checked before anyone relies on it.

---

## Q1. Can Piko v0.10.1 carry raw TCP (SSH), and does a long SSH session survive Meshly's tunnel renewal?

### Takeaway
Piko v0.10.1 does carry raw TCP. A client opens a WebSocket to the proxy port at `/_piko/v1/tcp/<endpointID>`, either with `client.Dialer.Dial(ctx, endpointID)` or with `piko forward tcp`. Piko then opens a yamux stream on the upstream's connection. So the control plane could dial a VPS's sshd through Piko today, with about 20 lines of code.

**A long SSH session cannot survive Meshly's current tunnel design.** Every TCP stream rides one upstream yamux session, and that session is destroyed in either of two ways:
- Piko closes it when the upstream's JWT expires: the handler sets `context.WithDeadline(ctx, token.Expiry)` and then runs `defer sess.Close()`.
- Meshly's make-before-break renewal ends with `ln.Shutdown()` (= `sess.Close()`) after a drain of at most 30 s.

With 10-minute tokens renewed when 4 minutes remain, any SSH or terminal session over Piko is cut within about 6 minutes, and often within 30 s of a renewal. Piko has no way to move a live stream to a new connection. Removing token expiry for the VPS endpoint would fix renewal, but it gives up the revocation property that 0010 relies on. Even then, any network blip on the upstream still kills every session (the listener reconnects with a new yamux session).

### Cited Findings (verified in Piko v0.10.1 source)

**How a client dials raw TCP**
- `client/dialer.go` documents `Dialer` as follows: "You only need to use [Dialer] when using 'raw' TCP so the client can specify which endpoint to connect to." `Dial(ctx, endpointID)` "is simply opening a WebSocket connection to the target endpoint, then wrapping the WebSocket in a net.Conn". The URL is the **proxy** port plus `"/_piko/v1/tcp/" + endpointID`, with http→ws and https→wss. The token is sent with `websocket.WithToken(d.Token)`. — [client/dialer.go](https://github.com/andydunstall/piko/blob/v0.10.1/client/dialer.go)
- `server/proxy/server.go` `registerRoutes` reserves `/_piko` and registers `v1.GET("/tcp/:endpointID", s.proxyTCPRoute)`. Every other path goes to the HTTP proxy (`router.NoRoute(s.proxyHTTPRoute)`). — [server/proxy/server.go](https://github.com/andydunstall/piko/blob/v0.10.1/server/proxy/server.go)
- `proxyTCPRoute` checks endpoint permission **only if** a proxy-side token is present (`token, ok := c.Get(middleware.TokenContextKey); if ok {...}`). The auth middleware is installed only when `verifier != nil`, that is, when proxy auth is configured. — [server/proxy/server.go](https://github.com/andydunstall/piko/blob/v0.10.1/server/proxy/server.go)
- `EndpointIDFromRequest` takes the endpoint from the `x-piko-endpoint` header first, then from the bottom-level Host label. This applies to the HTTP path only; the TCP route takes the endpoint from the URL path. — [server/proxy/server.go](https://github.com/andydunstall/piko/blob/v0.10.1/server/proxy/server.go)

**How the proxy forwards a TCP stream**
- `server/proxy/tcpproxy.go` `ServeHTTP` takes these steps:
  1. Selects an upstream (`p.upstreams.Select(endpointID, !forwarded)`).
  2. If no upstream is available, answers 502 "no available upstreams".
  3. If the upstream lives on another cluster node, forwards via the HTTP reverse proxy.
  4. Otherwise opens a stream with `u.Dial()`. On `upstream.ErrGone` it removes the conn and answers 502 "upstream unreachable".
  5. Upgrades the client request to a WebSocket and runs two `io.Copy` goroutines between the WebSocket and the yamux stream.

  There is no timeout, keepalive or idle handling on this path. — [server/proxy/tcpproxy.go](https://github.com/andydunstall/piko/blob/v0.10.1/server/proxy/tcpproxy.go)
- The proxy's `http.Server` has `ReadTimeout`/`WriteTimeout`. These do **not** persist on the TCP route, because gorilla/websocket v1.5.3 `Upgrade` runs `// Clear deadlines set by HTTP server. netConn.SetDeadline(time.Time{})` after hijacking. Piko pins `github.com/gorilla/websocket v1.5.3` in go.mod. As a result, Meshly's `--proxy.timeout 1h` (decision 0011) does not limit a TCP stream. — [gorilla server.go v1.5.3](https://raw.githubusercontent.com/gorilla/websocket/v1.5.3/server.go); [piko go.mod](https://github.com/andydunstall/piko/blob/v0.10.1/go.mod)

**Piko's documented TCP tools**
- The README says: "Piko supports proxying TCP traffic, though unlike HTTP it requires using either Piko forward or the Go SDK…" It explains that `piko forward` exists because "the endpoint ID can't be specified when connecting with raw TCP". The CLI forms are `piko forward tcp 3000 my-endpoint` (cli/forward) and, on the upstream side, `piko agent tcp my-endpoint 3000`. — [README.md](https://github.com/andydunstall/piko/blob/v0.10.1/README.md); [cli/forward/command.go](https://github.com/andydunstall/piko/blob/v0.10.1/cli/forward/command.go)

**Token expiry kills the whole upstream session**
- In `server/upstream/server.go`, the handler for an upstream connection runs: "If the token has an expiry, then we ensure we close the connection to the endpoint once the token expires: `ctx, cancel = context.WithDeadline(ctx, endpointToken.Expiry)`". It then loops on `sess.AcceptStreamWithContext(ctx)`. On `context.DeadlineExceeded` it logs "upstream token expired" and returns, and the earlier `defer sess.Close()` closes the yamux session, which resets every stream on it. — [server/upstream/server.go](https://github.com/andydunstall/piko/blob/v0.10.1/server/upstream/server.go)

**What the client-side listener does on Close, Shutdown and network errors**
- `client/listener.go` documents the difference: "Calling Close stops accepting new connections, without closing the underlying outbound connection, meaning established multiplexed connections are kept open. You can close the underlying connection with Shutdown." In code, `Close` is `l.sess.GoAway()` and `Shutdown` is `l.sess.Close()`. — [client/listener.go](https://github.com/andydunstall/piko/blob/v0.10.1/client/listener.go)
- `AcceptWithContext` handles a non-shutdown error by logging "disconnected; reconnecting" and calling `l.connect(...)`, which builds a **new** yamux session (`client/upstream.go` → `yamux.Client(conn, muxConfig)`). Streams on the old session are gone. — [client/listener.go](https://github.com/andydunstall/piko/blob/v0.10.1/client/listener.go); [client/upstream.go](https://github.com/andydunstall/piko/blob/v0.10.1/client/upstream.go)

**Keepalive and window settings**
- Both ends use `yamux.DefaultConfig()` with only `MaxStreamWindowSize` overridden (`client/upstream.go` line ~151; `server/upstream/server.go` line ~226). — Piko source as above
- `DefaultConfig()` sets `EnableKeepAlive: true`, `KeepAliveInterval: 30 * time.Second`, `ConnectionWriteTimeout: 10 * time.Second`, `StreamOpenTimeout: 75 * time.Second`, `StreamCloseTimeout: 5 * time.Minute`, `AcceptBacklog: 256`. The upstream WebSocket therefore carries a ping every 30 s, which is under Cloudflare's idle cutoff. — [yamux v0.1.2 mux.go](https://raw.githubusercontent.com/hashicorp/yamux/v0.1.2/mux.go)

**Meshly's side (verified in the repo)**
- Tokens last 10 minutes. `renewBefore = 4m`, `renewDrain = 30s`, `goneDrain = 1.5s`. `retire` waits for `active == 0` or the drain limit, then calls `stop()` → `ln.Shutdown()`. Decision 0010 states: "`Shutdown` resets anything still on the connection". — `internal/agent/tunnel.go`; `docs/decisions/0010-tunnel-renewal.md`
- The live Piko runs with **upstream** auth only (`--upstream.auth.hmac-secret-key`). The proxy is bound to `127.0.0.1:8100` with no `--proxy.auth.*`, so `/_piko/v1/tcp/<ep>` on the proxy port is unauthenticated. — `scripts/ops/piko-timeouts.sh`, `scripts/dev-up.sh`

### Inferences

**How long an SSH stream over Piko can live with today's tunnel code.** It lives at most until the end of its upstream connection's life:
- about 6 minutes for a connection that gets renewed: opened with a 10-minute token, renewal starts at 4 minutes remaining, then a drain of at most 30 s;
- 10 minutes if renewal is off.

Because an SSH stream never becomes idle (`active` stays above 0), `retire` always waits the full 30 s and then calls `Shutdown`. **Every SSH session is therefore cut at every renewal.** The answer to "does a long SSH session survive a tunnel renewal?" is **no**.

**Long-lived (no-`exp`) tokens.** These would let a VPS endpoint's SSH survive renewals, because there would be no renewals. Two problems remain:
1. Revocation would rely on the agent obeying, or on restarting Piko. I did not check whether Piko's admin API can kick a single upstream (see Gaps).
2. Any reconnect still drops every session, including a Cloudflare edge restart if the agent reaches Piko's upstream port through Cloudflare, or a laptop Wi-Fi blip.

**The control plane could dial sshd itself.** Because Piko runs on the same host (proxy at 127.0.0.1:8100), the control plane can call `(&client.Dialer{URL: "http://127.0.0.1:8100"}).Dial(ctx, "vps-<id>-ssh")` and get a `net.Conn` to the guest's sshd. That never touches Cloudflare. The agent would need a second listener per VPS whose `forward` targets the guest's port 22.

**Possible public exposure of `/_piko/v1/tcp/`.** If the public nginx vhost sends all paths, with Upgrade headers, to 127.0.0.1:8100, then anyone could open a raw TCP stream to any endpoint, including a VPS's sshd, as `https://<anything>/_piko/v1/tcp/<endpointID>`. That would happen today for app endpoints too. nginx should `deny` `/_piko/`. I could not confirm this because the nginx vhost for the proxy is not in the repo (see Gaps).

**Conclusion.** Piko works as a carrier for short, stateless HTTP requests. It is the wrong carrier for long interactive sessions under Meshly's 10-minute-token model, and every attempt to bend it means more of the Close/Shutdown/expiry handling the team already had trouble with.

### Gaps
- I did not check whether Piko v0.10.1's admin API can disconnect a single upstream, which would allow revocation without token expiry.
- I did not test empirically with a real SSH session across a renewal. The conclusion comes from source reading. A test similar to `TestTunnelRenewalLosesNoRequest`, holding a TCP stream open across `Sync`, would confirm it.
- The nginx vhost that fronts Piko's proxy port is not in the repo (only `scripts/ops/meshlycloud-registry.conf` contains `proxy_pass`), so I could not verify whether `/_piko/` is publicly reachable.

---

## Q2. Alternative carriers: own reverse tunnel (WebSocket + yamux/smux), WireGuard/tailnet, SSH reverse tunnels

### Takeaway
The best fit for Meshly is its **own agent↔control-plane reverse tunnel**: one outbound WebSocket per agent, multiplexed with hashicorp/yamux.
- It reuses the machine's existing long-lived identity, so no 10-minute JWT is needed. Revocation is the control plane closing the session it owns.
- It goes through Cloudflare and nginx on port 443, kept alive by yamux's 30 s pings.
- It needs about 300–500 lines of Go.

Its one weakness, which Piko shares, is that a carrier reconnect (for example a Cloudflare edge restart) kills the sessions on it. Reattachable PTYs fix that for the browser, and `ssh` users reconnect.

A WireGuard overlay (tsnet/Headscale, or Coder's tailnet with DERP over WebSocket) is the only option where the user's SSH TCP connection survives a relay reconnect. It costs much more (coordination server, DERP, a large dependency), and Meshly already moved away from Headscale (0003). Reverse-SSH tunnels (sish, `ssh -R`) need a public TCP port, which Cloudflare Free cannot proxy.

### Cited Findings

**Coder (tailnet over DERP)**
- Clients and agents "establish a WireGuard tunnel and send UDP traffic on ephemeral (high) ports" when direct paths work.
- "When NAT traversal fails, connections are relayed through the control plane." The control plane "runs a built-in DERP relay", and "Tailscale's open source backs our websocket/HTTPS networking logic". A reverse proxy in front "must support WebSockets".
- Coder says: "The control plane relays dashboard-initiated connections between the user and the workspace" and "Direct connections via the web browser are not supported."

Source: [Coder networking docs](https://coder.com/docs/admin/networking)

**Coder `config-ssh`**
- It writes `ProxyCommand <coder-binary> --global-config <dir> ssh --stdio --hostname-suffix <suffix> %h` into `~/.ssh/config`.
- It also sets `ConnectTimeout=0`, `StrictHostKeyChecking=no`, `UserKnownHostsFile=/dev/null` and `LogLevel ERROR`.

Source: [coder/coder cli/configssh.go](https://raw.githubusercontent.com/coder/coder/main/cli/configssh.go)

**Teleport (reverse tunnels and single-port routing)**
- Agents "open a TLS tunnel to the cluster's Proxy Service with the `teleport-reversetunnel` ALPN protocol", and "then dial SSH over the tunnel".
- `tsh` "first dials Teleport proxy over TLS and requests `teleport-proxy-ssh` ALPN protocol".
- Behind a TLS-terminating load balancer, "the client initiates a connection upgrade and then sends the TLS routing request through the upgraded connection". This is the WebSocket-upgrade fallback for proxies like Cloudflare.

Source: [Teleport TLS routing](https://goteleport.com/docs/reference/architecture/tls-routing/)

**hashicorp/yamux**
- Latest version is v0.1.2 (2024-09-06). Default keepalive is 30 s and default stream window is used. — [proxy.golang.org yamux @latest](https://proxy.golang.org/github.com/hashicorp/yamux/@latest); [yamux mux.go](https://raw.githubusercontent.com/hashicorp/yamux/v0.1.2/mux.go)
- xtaci/smux is v1.5.60 (2026-11-12) and actively released. — [proxy.golang.org smux](https://proxy.golang.org/github.com/xtaci/smux/@latest)

**Cloudflare WebSocket behaviour**
- "WebSockets are supported on all Cloudflare plans."
- "Cloudflare will close a WebSocket connection when no data is transmitted in either direction for a period of time". Only Enterprise can set a custom idle timeout, and Cloudflare recommends heartbeats.
- "When Cloudflare releases new code to its global network, we may restart servers, which terminates WebSockets connections."

Source: [Cloudflare WebSockets docs](https://developers.cloudflare.com/network/websockets/)

**Cloudflare's idle timeout value**
- The official page gives no number. Third-party guides consistently report **100 s** for non-Enterprise plans, and some disagree on which plans can change it. — [websocket.org Cloudflare guide](https://websocket.org/guides/infrastructure/cloudflare/); [Cloudflare community thread](https://community.cloudflare.com/t/cloudflare-websocket-timeout/5865)

**Non-HTTP ports through Cloudflare**
- Cloudflare proxies HTTPS only on ports 443, 2053, 2083, 2087, 2096 and 8443. Other ports, such as 22, need DNS-only (grey cloud) or Spectrum, and "Spectrum for all TCP and UDP ports is only available on the Enterprise plan." — [Cloudflare network ports](https://developers.cloudflare.com/fundamentals/reference/network-ports/)

**Go WebSocket library**
- `github.com/coder/websocket` (formerly nhooyr) is v1.8.15 (2026-06-15). Meshly already depends on gorilla/websocket v1.5.3 indirectly, through Piko. — [proxy.golang.org coder/websocket](https://proxy.golang.org/github.com/coder/websocket/@latest); repo `go.mod`
- `websocket.NetConn` in coder/websocket wraps a WebSocket as a `net.Conn` for yamux (not fetched this session). — [pkg.go.dev coder/websocket](https://pkg.go.dev/github.com/coder/websocket#NetConn)

### Inferences

**(a) Own reverse tunnel (recommended).**

How it works:
- The agent dials `wss://<cp>/v1/agent/tunnel`, authenticated with the machine's existing credential.
- `ws := websocket.Dial(...)`, then `conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)`, then `sess := yamux.Server(conn, cfg)`. The agent **accepts** streams; the control plane holds `yamux.Client` and **opens** them.
- Each stream starts with a small JSON header, for example `{"kind":"ssh","vps":"..."}` or `{"kind":"pty","vps":"...","cols":120,"rows":40,"session":"..."}`. The agent then splices the stream to the guest's port 22, or to a PTY.

Reliability:
- There is no token expiry on the carrier. The control plane checks the machine at connect time, and to revoke it simply calls `sess.Close()`. That removes the whole renewal and Shutdown problem.
- Keepalive: yamux pings every 30 s, which is under the ~100 s Cloudflare idle cutoff. Set nginx `proxy_read_timeout`/`proxy_send_timeout` well above 30 s (e.g. 1h). nginx's 60 s default would be just enough, but marginal (nginx doc, not fetched).

Reconnect:
- Use exponential backoff with jitter, as Piko does (`client/upstream.go` uses a backoff up to `MaxReconnectBackoff`).
- On reconnect, every in-flight session is lost. That is unavoidable for L4 muxing, so design the browser PTY to be reattachable.

Failure modes:
- Cloudflare edge restarts and laptop network changes kill sessions.
- The single control-plane host is a single point of failure.
- One slow consumer can stall a stream; yamux has per-stream windows, so it does not stall the whole session. Raise `MaxStreamWindowSize` for throughput.
- yamux `ConnectionWriteTimeout` of 10 s can kill the session on a stalled link.

This is the pattern the brief lists for Coder's older agent design, Teleport and Cloudflare Tunnel. The Teleport mechanism is verified above.

**Effort and scope.** Expect about 1 file on the agent side and 1 on the control plane, plus a session registry keyed by machine ID. It could later replace Piko for HTTP as well, but that is not required now: keep Piko for HTTP apps.

**(b) WireGuard / tailnet (tsnet + Headscale + DERP, or Coder's tailnet).**
- Strength: the user's inner TCP (SSH) runs over L3 packets. A relay WebSocket reconnect only drops packets, which TCP retransmits, so sessions survive short carrier outages and roaming. No other option has this property.
- Costs: a coordination server, DERP relays (with WebSocket support behind Cloudflare), per-user node keys, and `tailscale.com` as a dependency (large).
- Browsers cannot join directly. Coder notes "Direct connections via the web browser are not supported", so the browser terminal still needs a control-plane relay.
- Effort is high. It is better treated as a Phase 4 / peer-to-peer idea than as the first VPS access path.

**(c) SSH reverse tunnels (sish, `ssh -R`, frp/chisel-style).**
- With `ssh -R`, each agent keeps an SSH connection to a gateway.
- The user's `ssh` then needs either a public TCP port on the gateway, which Cloudflare Free cannot proxy (port 22 needs DNS-only, which exposes the server's IP, or Enterprise Spectrum), or a WebSocket wrapper, which is option (a) again.
- chisel already does SSH-over-WebSocket (not fetched this session).
- None of these give anything that (a) with yamux does not, and they add a second auth system.

---

## Q3. The SSH entry point: how platforms let `ssh` reach a box with no public IP, and what Meshly should do behind Cloudflare

### Takeaway
Use a **CLI ProxyCommand over WebSocket on port 443**: `ssh` → `ccloud ssh --stdio <vps>` → `wss://<cp>/v1/vps/<id>/ssh` → control plane → the agent's yamux stream → guest sshd. This is the Coder pattern (`coder ssh --stdio` as ProxyCommand) and close to Teleport's WebSocket-upgrade fallback.
- It works through Cloudflare Free, because WebSockets on 443 are allowed.
- It needs no TCP gateway port and does not expose the origin IP.
- Users can still use plain `ssh <vps>.meshly`, scp, rsync and VS Code Remote-SSH, after `ccloud ssh config` writes `~/.ssh/config`.

An SSH gateway on a raw TCP port would need DNS-only (grey cloud) for that hostname, revealing the server's IP, or Spectrum, which is Enterprise-only for arbitrary ports. `ssh -J` through a bastion needs that same public TCP port.

### Cited Findings

**Coder**
- `coder config-ssh` writes `ProxyCommand … ssh --stdio --hostname-suffix <suffix> %h`, so plain `ssh coder.<workspace>` works. — [cli/configssh.go](https://raw.githubusercontent.com/coder/coder/main/cli/configssh.go); [Coder workspace access](https://coder.com/docs/user-guides/workspace-access)
- `coder config-ssh` "generates per-user SSH keys". The web terminal "uses xterm.js and WebSocket technology". — [Coder workspace access](https://coder.com/docs/user-guides/workspace-access)

**Teleport**
- `tsh ssh` reaches agents through the proxy's reverse tunnels on a single TLS port, with a WebSocket upgrade when a TLS-terminating load balancer sits in front. — [Teleport TLS routing](https://goteleport.com/docs/reference/architecture/tls-routing/)

**Fly**
- `fly ssh console` connects to "a running instance of the current app". Its `-q` flag suppresses "progress indicators for WireGuard", so it rides Fly's WireGuard. It has `--pty` ("Allocate a pseudo-terminal (default: on when no command is provided)"), `-u` (default root) and `--no-container`.
- The page does not describe the certificate mechanism. — [Fly ssh console docs](https://docs.fly.io/flyctl/ssh-console)

**Cloudflare**
- Cloudflare proxies only ports 443/2053/2083/2087/2096/8443 for HTTPS, and Spectrum for arbitrary TCP is Enterprise-only. — [Cloudflare network ports](https://developers.cloudflare.com/fundamentals/reference/network-ports/)

### Inferences

**Recommended user-facing commands**
- `ccloud ssh <vps>` opens an interactive session. It runs the system `ssh` with `-o ProxyCommand="ccloud ssh --stdio %h"`, or embeds an x/crypto/ssh client.
- `ccloud ssh config` writes a `Host *.meshly` block with that ProxyCommand.

**Do not copy Coder's `StrictHostKeyChecking=no`.** Instead, either publish each VPS's host key, or better, sign host keys with a Meshly host CA. Then write `@cert-authority *.meshly <CA pubkey>` into a Meshly-managed known_hosts and point `UserKnownHostsFile` at it. This is an inference based on standard OpenSSH host-certificate features (not fetched this session).

**The `--stdio` command in Go**
1. Dial the WebSocket with a user bearer token: `websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: {"Authorization": ...}})`.
2. Get `nc := websocket.NetConn(...)`.
3. Run `io.Copy(nc, os.Stdin)` and `io.Copy(os.Stdout, nc)`.
4. Exit when either copy ends.

The CLI's WebSocket also needs keepalive. `ssh -o ServerAliveInterval=30` sends encrypted traffic, which is enough for Cloudflare idle, and/or the CLI can send WebSocket pings every 30 s.

**The control-plane endpoint**
1. Authenticate the user and authorize them for that VPS.
2. Look up the VPS's machine, then its yamux session.
3. Call `sess.Open()` and write the header `{"kind":"ssh","vps":id}`.
4. Splice the user's WebSocket and the yamux stream. The control plane sees only SSH ciphertext.

**Other platforms in the brief (not verified).** Railway, Render, GitHub Codespaces (`gh cs ssh`), DevPod and Gitpod were not fetched this session (see Gaps).

### Gaps
- Not verified this session: the mechanisms of Railway SSH, Render SSH, `gh codespace ssh`, DevPod and Gitpod. My recollection is that Railway's SSH is a WebSocket-based shell rather than real SSH, but I did not confirm it.
- Not verified: Fly's SSH certificate details (`fly ssh issue`, hallpass).

---

## Q4. Authentication and where sshd runs; how the browser terminal connects

### Takeaway
**Phase 1 (simplest that is still sound):**
- Users upload SSH public keys to their Meshly account, like GitHub. The agent injects them into the guest's `authorized_keys`.
- For the container tier, the agent can run its own SSH server (x/crypto/ssh or gliderlabs/ssh) that execs into the container with a PTY, so no sshd is needed in user images. For the microVM tier, real sshd runs in the guest.
- The **browser terminal does not use SSH.** The control plane opens a `{"kind":"pty"}` stream to the agent, and the agent runs `podman exec -it` or a guest-agent shell, attached to a PTY (creack/pty). Resize messages are sent as structured frames.

**Phase 2:** short-lived **user certificates**, signed by a Meshly user CA with `ssh.Certificate.SignCert` and accepted by guests through `TrustedUserCAKeys`, or by the agent's SSH server through `ssh.CertChecker`. The CLI fetches one per session, as Teleport and Fly do. This removes key management and makes revocation instant (short TTL).

### Cited Findings

**golang.org/x/crypto/ssh (v0.59.0, 2026-11-11)** — [pkg.go.dev x/crypto/ssh](https://pkg.go.dev/golang.org/x/crypto/ssh); [proxy.golang.org x/crypto](https://proxy.golang.org/golang.org/x/crypto/@latest)
- `CertChecker.Authenticate` "checks a user certificate" and "can be used as a value for ServerConfig.PublicKeyCallback".
- `IsUserAuthority` "must be set if this CertChecker will be checking user certificates".
- The "source-address critical option is allowed, as it will be enforced by the server".
- Certificate types are `UserCert = 1` and `HostCert = 2`.
- `SignCert` "signs the certificate with an authority, setting the Nonce, SignatureKey, and Signature fields".
- `NewClientConn` "establishes an authenticated SSH connection using c as the underlying transport", so the control plane can run an SSH client over a yamux stream.

**Other Go building blocks** (versions from proxy.golang.org)
- gliderlabs/ssh v0.3.8 (2024-12-12): a higher-level SSH server on top of x/crypto/ssh. — [proxy.golang.org gliderlabs/ssh](https://proxy.golang.org/github.com/gliderlabs/ssh/@latest)
- creack/pty v1.1.24 (2024-10-31). — [proxy.golang.org creack/pty](https://proxy.golang.org/github.com/creack/pty/@latest)

**Kubernetes exec/attach WebSocket subprotocols**
- `channel.k8s.io` was the original. `v2.channel.k8s.io` "resolves the issues present in the first version". `v3` "adds support for resizing container terminals", `v4` "adds support for exit codes", and `v5` "adds support for a CLOSE signal". — [apimachinery remotecommand/constants.go](https://raw.githubusercontent.com/kubernetes/apimachinery/master/pkg/util/remotecommand/constants.go)
- From recollection, not verified: frames carry a one-byte channel prefix (0 stdin, 1 stdout, 2 stderr, 3 error, 4 resize, and 255 close in v5). — [Kubernetes blog, WebSockets transition](https://kubernetes.io/blog/2024/08/20/websockets-transition/) (fetched but truncated before the details)

**ttyd** — [ttyd src/protocol.c](https://github.com/tsl0922/ttyd/blob/main/src/protocol.c)
- The first byte of each client message is the command: `INPUT`, `RESIZE_TERMINAL` (JSON `columns`/`rows`), `PAUSE`, `RESUME`, `JSON_DATA`.
- The first message (`JSON_DATA`) carries the initial size and an optional `AuthToken`, and spawns the process.
- The server sends `OUTPUT`-prefixed binary frames.
- Flow control: the client sends `PAUSE`/`RESUME`, which call `pty_pause`/`pty_resume`. The server holds one PTY chunk at a time and resumes reading only after it is written to the WebSocket.
- The exact byte values ('0','1',…) are in a header I did not fetch.

**Coder**
- Coder's web terminal uses xterm.js over WebSocket, relayed by the control plane. — [Coder workspace access](https://coder.com/docs/user-guides/workspace-access); [Coder networking](https://coder.com/docs/admin/networking)

### Inferences

**Browser protocol for Meshly** (modelled on k8s v5 and ttyd)

| Direction | Frame | Meaning |
|---|---|---|
| browser → control plane | binary, first byte 0x00 | stdin bytes |
| browser → control plane | 0x01 + JSON `{cols,rows}` | resize |
| control plane → browser | 0x00 | stdout |
| control plane → browser | 0x03 + JSON | exit status or error |

- Send a ping (WebSocket ping, or 0x02) every 25–30 s so Cloudflare does not cut an idle shell.
- The control plane relays bytes between the browser WebSocket and the yamux stream. Use the same framing on the yamux stream, so the agent calls `pty.Setsize` on resize.

**Reattachable sessions (worth doing)**
- The agent keeps the PTY process and a ring buffer of the last ~64 KiB of output, keyed by a session ID, for N minutes after the stream drops.
- When the browser reconnects with `?session=<id>`, the agent replays the buffer and continues.
- This hides Cloudflare edge restarts and agent-tunnel reconnects from dashboard users. It is Coder's "reconnecting PTY" concept, which I know from memory and did not verify this session.

**Security, limits and recording**
- Authorize per VPS on the control plane at stream open.
- Cap concurrent sessions per VPS and per user. Add an idle timeout (e.g. 1 h without input) and a maximum session length.
- Optional recording: write stdout frames with timestamps (asciicast-style) on the agent or control plane. Recording happens at the PTY layer for the browser terminal; for SSH via the CLI the control plane sees only ciphertext, so recording there needs termination at the agent's SSH server.

**Backpressure**
- Use blocking writes with a bounded per-session queue on the control plane. If the browser cannot keep up, stop reading from the yamux stream; yamux's per-stream window then pushes back to the agent, which stops reading the PTY (like ttyd).
- Never use unbounded channels.
- On the client, xterm.js `write(data, callback)` lets the page apply watermarks. This comes from xterm.js's flow-control guide, which I did not fetch.

**Where sshd runs, per tier**
- *Shell tier (container):* an SSH server in the agent, which avoids requiring sshd in arbitrary images. It runs `podman exec -it -u <user> <ctr> /bin/sh -l` attached to a PTY and handles `pty-req`, `window-change`, `exec`, `subsystem sftp` (sftp can exec `sftp-server` in the container, if present). Authentication is the user's keys, or a cert via `CertChecker`.
- *Full tier (microVM):* real OpenSSH in the guest, with keys or `TrustedUserCAKeys` injected at boot. The agent only dials `<guest-ip>:22` (or vsock) for `{"kind":"ssh"}` streams. The browser terminal for the full tier can be a guest agent over vsock or a serial console. Alternatively, the control plane can act as an SSH client (`ssh.NewClientConn` over the yamux stream, with a 60-second cert minted for the user), request a PTY, and relay to xterm.js. One auth path then covers both, at the cost of the control plane holding a CA key.

### Gaps
- The details of Coder's reconnecting-PTY protocol were not verified.
- The xterm.js flow-control guide was not fetched.
- The full text of x/crypto/ssh `ServerConfig` and `NewServerConn` was truncated in the fetch.

---

## Q5. Browser terminal libraries: xterm.js

### Takeaway
Use `@xterm/xterm` 6.0.0 (MIT, released 2025-12-22) with `@xterm/addon-fit` 0.11.0. You probably do not need `@xterm/addon-attach` 0.12.0: it pipes raw WebSocket data straight into the terminal, while Meshly wants typed frames (resize, exit). Write a small custom attach of about 40 lines.

### Cited Findings
- From the npm registry: `@xterm/xterm` latest is 6.0.0, licence MIT, unpackedSize 5,921,599 bytes, published 2025-12-22T13:50:12Z. `@xterm/addon-fit` is 0.11.0 (MIT, ~20.7 kB unpacked). `@xterm/addon-attach` is 0.12.0 (MIT, ~19.7 kB unpacked). — [registry.npmjs.org/@xterm/xterm](https://registry.npmjs.org/@xterm/xterm); [registry.npmjs.org/@xterm/addon-fit/latest](https://registry.npmjs.org/@xterm/addon-fit/latest); [registry.npmjs.org/@xterm/addon-attach/latest](https://registry.npmjs.org/@xterm/addon-attach/latest)
- Coder's web terminal "uses xterm.js and WebSocket technology". — [Coder workspace access](https://coder.com/docs/user-guides/workspace-access)

### Inferences
- The unpacked size includes sources, typings and maps. The minified bundle is far smaller, but I did not measure gzip size (see Gaps).
- Wire-up:
  - `term.onData(d => ws.send(concat([0x00], utf8(d))))`
  - `fit.fit()` on `ResizeObserver`, then `term.onResize(({cols,rows}) => ws.send([0x01, JSON]))`
  - `ws.binaryType = "arraybuffer"`, and `term.write(new Uint8Array(buf, 1))` for 0x00 frames.
- The dashboard WebSocket goes to the control plane at `/v1/vps/<id>/terminal`. Authenticate with the session cookie, and check `Origin` to prevent cross-site WebSocket hijacking.

### Gaps
- I did not measure the minified and gzip bundle size of `@xterm/xterm` 6.0.0.
- I did not check whether 6.0.0 has breaking API changes from 5.x that matter here.

---

## Q6. Recommendation for Meshly now: design, Go packages, pitfalls

### Takeaway
1. **Do not carry VPS sessions over Piko.** With 10-minute tokens and make-before-break `Shutdown`, every SSH or terminal session dies within about 6 minutes (verified in the source). Keep Piko for HTTP apps.
2. Add one **agent reverse tunnel**: a WebSocket from the agent to the control plane, multiplexed with yamux, authenticated with the machine credential, revoked by the control plane closing it.
3. On top of it, build two stream kinds:
   - `ssh`: raw bytes to guest sshd, or to the agent's embedded SSH server for the container tier.
   - `pty`: framed PTY for the browser, reattachable.
4. Entry points:
   - `ccloud ssh` / `ProxyCommand ccloud ssh --stdio %h`, over `wss://` on 443 through Cloudflare;
   - the xterm.js dashboard terminal, over `wss://` to the control plane.
5. Auth: user SSH public keys first, short-lived user certificates later. Use host certs so users never need `StrictHostKeyChecking=no`.

### Cited Findings (supporting facts, already cited above)
- WebSockets are allowed on all Cloudflare plans. Idle connections are closed, with a ~100 s figure reported by third parties, and edge code releases restart servers and terminate WebSockets. — [Cloudflare WebSockets](https://developers.cloudflare.com/network/websockets/); [websocket.org](https://websocket.org/guides/infrastructure/cloudflare/)
- Raw TCP or SSH ports are not proxied on Free (Spectrum for arbitrary TCP is Enterprise-only). — [Cloudflare network ports](https://developers.cloudflare.com/fundamentals/reference/network-ports/)
- yamux defaults are a 30 s keepalive and a 10 s connection write timeout. — [yamux mux.go](https://raw.githubusercontent.com/hashicorp/yamux/v0.1.2/mux.go)
- Piko's token-expiry close and Shutdown behaviour. — [server/upstream/server.go](https://github.com/andydunstall/piko/blob/v0.10.1/server/upstream/server.go); [client/listener.go](https://github.com/andydunstall/piko/blob/v0.10.1/client/listener.go)

### Inferences

**Go packages**

| Package | Version | Use |
|---|---|---|
| `github.com/hashicorp/yamux` | v0.1.2 | Already proven inside Piko; same failure semantics the team now understands |
| `github.com/coder/websocket` | v1.8.15 | Has `NetConn`. Alternatively gorilla v1.5.3, already in the module graph, with a small `net.Conn` adapter like Piko's `pkg/websocket` |
| `golang.org/x/crypto/ssh` | v0.59.0 | Server for the container tier, CertChecker, SignCert, and an optional control-plane client |
| `github.com/creack/pty` | v1.1.24 | PTY |
| `github.com/gliderlabs/ssh` | v0.3.8 | Optional sugar over x/crypto/ssh |

**Code to write**
1. `internal/agent/revtunnel.go`
   - A dial loop with backoff and jitter.
   - `yamux.Server` over the WebSocket, with `EnableKeepAlive`, a 30 s interval and a raised `MaxStreamWindowSize`.
   - An Accept loop that reads a length-prefixed JSON header and dispatches `ssh` (dial guest:22 and splice, as `forward()` in tunnel.go does today) or `pty` (spawn or reattach).
2. `internal/cp/revtunnel.go`
   - A WebSocket handler that authenticates the machine and keeps a `map[machineID]*yamux.Session`. The newest session wins, and the old one is closed.
   - `OpenStream(machineID, header)`.
3. `internal/cp/vps_access.go`
   - `/v1/vps/{id}/ssh`: a user-authenticated WebSocket spliced to `OpenStream(...{"kind":"ssh"})`.
   - `/v1/vps/{id}/terminal`: a WebSocket with typed frames relayed to `{"kind":"pty"}`.
   - Per-user and per-VPS session caps.
4. The CLI: `ccloud ssh [--stdio]` and `ccloud ssh config`.
5. The dashboard: an xterm.js component.

**Pitfalls**

*Keepalive on every hop*
- The agent↔control-plane leg is covered by yamux's 30 s pings.
- The browser↔control-plane and CLI↔control-plane legs need their own WebSocket pings (≤30 s), or Cloudflare cuts idle shells. The SSH-level `ServerAliveInterval` helps only on the CLI path.

*nginx in front of the control plane*
- Needs `proxy_http_version 1.1`, `Upgrade`/`Connection` headers, and `proxy_read_timeout`/`proxy_send_timeout` ≥ 1h on the tunnel and terminal locations.
- Turn off `proxy_buffering`. This is general nginx WebSocket practice, not fetched this session.

*Long-poll interplay*
- Keep the existing sync long-poll separate, or move the sync onto a yamux stream later. Do not let a stalled long-poll and the tunnel share a single HTTP/1.1 connection.
- Under 100 s, the Cloudflare request cap applies to the long-poll but not to WebSockets (beyond the idle limit).

*Reconnect semantics*
- Every agent-tunnel reconnect kills open `ssh` sessions. Users see "connection closed" and rerun the command. Browser terminals reattach through the PTY buffer.
- Document the behaviour, and suggest `tmux` in the guest for durability.
- Only a WireGuard overlay would preserve inner TCP across carrier reconnects; that is a later option.

*Backpressure*
- yamux stream windows propagate backpressure end to end only if every relay uses blocking `io.Copy`, with no unbounded buffering in between.
- yamux `ConnectionWriteTimeout` (10 s) closes the **whole** agent session if one write stalls that long. Consider raising it for slow home uplinks.

*Session teardown*
- When the user's WebSocket closes, close the yamux stream, and vice versa (the `forward()` pattern in tunnel.go).
- The agent must kill the exec'd shell, or detach it for reattach, when the stream ends.

*Security*
- Authorize on every stream open.
- Rate-limit stream opens per user.
- Check `Origin` on dashboard WebSockets.
- Never route `/_piko/` publicly if Piko stays (see Q1).
- For the shell tier, run exec as an unprivileged user inside the container namespace. The decision 0017 caveat stands: root in a shared-kernel container is not safe for strangers.

*Auditing*
- Log stream opens with user, VPS, kind and duration. Recording is optional and only possible at the PTY layer, or when SSH terminates at the agent.

### Gaps
- I found no first-party Cloudflare statement of the exact WebSocket idle timeout value. The 100 s figure comes from third-party guides.
- I did not test yamux over a Cloudflare-proxied WebSocket for long sessions; it should be validated with a soak test, for example a 2-hour idle `ssh` session through the real path.
- I did not compare yamux and smux under the stall and backpressure conditions specific to home uplinks.
