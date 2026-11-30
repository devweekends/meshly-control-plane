# Inbound access to a Meshly VPS behind home NAT/CGNAT: stable addresses and open ports that follow the VPS

Researched 2026-11-27. Scope:
- HTTP(S) hostnames for a VPS's ports;
- raw TCP/UDP ports on a shared relay;
- a dedicated public IPv4 ("Elastic IP") routed to the VPS over WireGuard;
- IPv6;
- where to put relays for Pakistan;
- SSH;
- security;
- a ranked design.

How things were checked:
- **Verified** means fetched today from the primary page, price list or dataset:
  - AWS price-list JSON, published 2026-11-19;
  - Oracle price API, `lastUpdated` 2026-11-02;
  - APNIC Labs Pakistan page, data to 2026-11-25;
  - WonderNetwork ping tables, last checked 2026-11-27;
  - the Public Suffix List, downloaded 2026-11-27;
  - the AWS EC2 instance-types guide.
- **(secondary)** means the claim came from a search-engine summary or a third-party page.
- **Inferences** are my own calculations or design.
- Meshly facts come from `docs/operations.md`, `docs/decisions/0020-vps-first-version.md`, `internal/tunnel/tunnel.go` and the task context (the live test on 2026-11-27).
- Earlier notes are reused, not redone: `VPS disk architecture review/hub_reliability_cost_networking.md` §4–5 and `VPS build research/access_ssh_terminal.md`.

---

## 1. HTTP(S) per VPS: a hostname for a chosen port, through the agent's outbound tunnel, that follows the VPS

### Takeaway
Platforms that reach machines without public IPs all build HTTP the same way:
- An edge proxy owns a stable hostname and handles TLS.
- It opens a stream back over a connection the machine dialed out.
- The hostname maps to a *workload*, not a machine, so it survives moves.

Meshly already has both halves: Cloudflare plus nginx at the edge, and the agent's own yamux tunnel, which has no token that expires. The missing piece is a Host-based router: `5173-mybox.<domain>` → "open a stream to VPS mybox, port 5173".

The biggest problem is the *path*, not features. Today a Pakistani visitor's request to a Pakistani VPS goes Pakistan → Cloudflare → Sydney → back to Pakistan. That is roughly 600 ms per round trip. The Sydney t3.small also has only a 128 Mbps baseline.

### Cited Findings

**Fly.io (its own anycast edge)**
- "We announce global IP blocks from all of our datacenters over BGP, otherwise known as Anycast." It "connects clients to the 'nearest' server advertising a block of IPs."
- On shared IPv4, routing is "based on your app's domain". Shared IPs serve HTTP on 80 and TLS/HTTP on 443.
- Handlers:
  - `tls` "terminates TLS using Fly.io-managed application certificates, then forwards a plaintext connection to the application process";
  - `http` sends HTTP/1.1; `h2_backend` sends direct HTTP/2 (h2c); there is no HTTP/3 or QUIC;
  - `proxy_proto` adds the client address (v1 by default, v2 configurable).
- Source: [Fly public network services](https://docs.fly.io/networking/services)
- IPv6 and shared IPv4 anycast addresses are free. A dedicated IPv4 is $2.00/month. Egress costs $0.02/GB in North America and Europe, $0.04/GB in Asia-Pacific, Oceania and South America, and $0.12/GB in Africa and India. — [Fly pricing](https://fly.io/pricing.md); [Fly services](https://docs.fly.io/networking/services)

**Render**
- Only one port of a web service gets public HTTP traffic, and it must match `PORT`. Other ports are private only.
- Private services can have up to 75 ports and "aren't reachable via the public internet".
- A staff member wrote that Render "only supports connections with the public Internet over HTTPS" and UDP is "not currently on our roadmap". This is an old thread.
- Sources (secondary): [Render private network](https://render.com/docs/private-network); [Render private services](https://render.com/docs/private-services); [Render community thread](https://community.render.com/t/opening-up-a-udp-port-for-incoming-traffic/821)

**Railway**
- HTTP domains and a TCP proxy can coexist on one service. — [Railway TCP proxy](https://docs.railway.com/networking/tcp-proxy)

**Cloudflare Tunnel (named tunnels and connectors)**
- `cloudflared` in its default `auto` mode prefers QUIC over UDP port 7844 and falls back to HTTP/2.
- A tunnel can have up to 25 replicas and 100 connections. Cloudflare recommends at least two replicas.
- Sources (secondary): [Tunnel availability and failover](https://developers.cloudflare.com/cloudflare-one/connections/connect-apps/run-tunnel/deploy-cloudflared-replicas/); [Tunnel configuration](https://developers.cloudflare.com/tunnel/configuration)
- "Tunnels for Platforms" (page modified 2026-10-16):
  - Every account includes 1,000 tunnels; more cost **$4.50 per tunnel per month**.
  - Limits: 25 replicas per tunnel, 50,000 routes per account.
  - It is aimed at providers that create "one tunnel per device, end customer, or environment".
  - Source: [Tunnels for Platforms](https://developers.cloudflare.com/tunnel/features/tunnels-for-platforms/index.md)
- I found no official per-tunnel bandwidth cap (secondary).
- `trycloudflare.com` (quick tunnels) is on the Public Suffix List. — [PSL](https://publicsuffix.org/list/public_suffix_list.dat)

**ngrok**
- The free plan has 1 active endpoint and 1 GB of outgoing data per month. — [ngrok free plan limits](https://ngrok.com/docs/pricing-limits/free-plan-limits) (secondary)
- Free accounts get an interstitial page in front of all HTML browser traffic. Once accepted, it sets a cookie for 7 days. ngrok also fuzzy-matches HTML for phishing and auto-bans accounts. — [ngrok: fighting abuse](https://ngrok.com/blog/fighting-abuse-on-the-ngrok-platform); [ngrok: combating phishing](https://ngrok.com/blog/how-ngrok-actively-combats-phishing-attacks) (secondary)

**Tailscale Funnel**
- How it works:
  - DNS answers with "the IP address of a Funnel relay server, not your device's IP address".
  - The relay opens a TCP proxy to the device.
  - TLS terminates on the device, and relays "do not decrypt the traffic".
- Limits:
  - "Funnel can only listen on ports 443, 8443, and 10000."
  - It can only use names under `tailnet-name.ts.net`.
  - Traffic "is subject to non-configurable bandwidth limits" (no figures given).
  - It is in beta.
- Source: [Tailscale Funnel](https://tailscale.com/docs/features/tailscale-funnel)

**Piko**
- HTTP requests pick their endpoint from the `x-piko-endpoint` header or from `Host`. TCP needs `piko forward` or the Go SDK. — [Piko README](https://raw.githubusercontent.com/andydunstall/piko/main/README.md); [pkg.go.dev piko/server/proxy](https://pkg.go.dev/github.com/andydunstall/piko/server/proxy)
- From the earlier note (verified in the v0.10.1 source):
  - Host routing uses the bottom-level label.
  - Each listener is its own upstream connection.
  - Piko closes the upstream's yamux session when its JWT expires.
  - So with Meshly's 10-minute tokens, any long stream (WebSocket, SSH) is cut about every 6 minutes.
  - Source: `research_notes/VPS build research/access_ssh_terminal.md` Q1

**Cloudflare Free in front of the edge**
- Maximum request body: 100 MB on Free, Pro and Business; 500+ MB on Enterprise. — [Cloudflare connection limits](https://developers.cloudflare.com/fundamentals/reference/connection-limits/) (secondary)
- Timeout:
  - The Error 524 page gives a 100 s Proxy Read Timeout.
  - The connection-limits page gives 120 s, configurable only on Enterprise.
  - The Proxy Write Timeout is 30 s.
  - **The two pages conflict.**
  - Sources: [Error 524](https://developers.cloudflare.com/support/troubleshooting/http-status-codes/cloudflare-5xx-errors/error-524); [Connection limits](https://developers.cloudflare.com/fundamentals/reference/connection-limits/) (secondary)
- Meshly's own ops doc says: "Cloudflare Free caps request bodies at 100 MB and proxied requests at 100 s". The origin certificate is self-signed for Cloudflare, so records must stay proxied. — `docs/operations.md`
- WebSockets work on all plans. Cloudflare closes idle WebSockets and restarts servers on releases, which ends open WebSockets. — [Cloudflare WebSockets](https://developers.cloudflare.com/network/websockets/) (via earlier note)
- Universal SSL covers only the root and first-level subdomains. Names like `dev.www.example.com` need Advanced Certificate Manager (ACM) or a Business/Enterprise custom certificate. — [Universal SSL limitations](https://developers.cloudflare.com/ssl/edge-certificates/universal-ssl/limitations)
- ACM is listed at +$10/month by a third party. — [BlazingCDN blog](https://blog.blazingcdn.com/en-us/decoding-cloudflares-ssl-tls-pricing-options) (secondary; Cloudflare's price page was not fetched)
- Cloudflare for SaaS (customer custom hostnames): 100 included on Free/Pro/Business, then $0.10 each. Non-Enterprise plans are capped at 50,000. — [Cloudflare for SaaS plans](https://developers.cloudflare.com/cloudflare-for-platforms/cloudflare-for-saas/plans/)
- Service-Specific Terms (updated 2025-08-11): "Unless you are an Enterprise customer, Cloudflare offers specific Paid Services (e.g., the Developer Platform, Images, and Stream) that you must use in order to serve video and other large files via the CDN." — [Cloudflare Service-Specific Terms](https://www.cloudflare.com/service-specific-terms-application-services); [Delivering videos with Cloudflare](https://developers.cloudflare.com/fundamentals/reference/policies-compliances/delivering-videos-with-cloudflare/) (secondary)
- Cloudflare has data centers in Karachi, Lahore and Islamabad. They opened in Dec 2018 and were still listed in 2021 (older). — [Cloudflare blog](https://blog.cloudflare.com/ten-new-data-centers/); [Cloudflare 2021 press release](https://www.cloudflare.com/en-ca/press/press-releases/2021/cloudflare-grows-its-network-to-speed-up-and-secure-the-internet/)

**TLS if Meshly terminates it itself (Let's Encrypt)**
- Limits:
  - 50 certificates per registered domain per 7 days;
  - 300 new orders per account per 3 hours;
  - 5 duplicate certificates per exact name set per 7 days;
  - 5 failed authorizations per name per hour.
- ARI-coordinated renewals are exempt from all limits.
- Source: [Let's Encrypt rate limits](https://letsencrypt.org/docs/rate-limits/)

**Throughput and cost of one control-plane server**
- t3.small:
  - baseline/burst bandwidth 0.128 / 5.0 Gbps;
  - 3 network interfaces, 4 IP addresses per interface.
  - Source: [AWS EC2 general-purpose specs](https://docs.aws.amazon.com/ec2/latest/instancetypes/gp.html)
- Burstable instances use burst bandwidth "for a limited time, typically from 5 to 60 minutes", then fall back to baseline. — [AWS EC2 network bandwidth](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/ec2-instance-network-bandwidth.html) (secondary)
- Sydney (ap-southeast-2) egress to the internet: $0.114/GB for the first 10 TB, $0.098/GB for the next 40 TB. — [AWS price list, ap-southeast-2](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AWSDataTransfer/current/ap-southeast-2/index.json)

**Dev servers check the Host header**
- Vite (since 5.4.12; commit of 2025-01-20) checks `Host` against `server.allowedHosts` to block DNS rebinding.
  - Allowed by default: "localhost and domains under .localhost and all IP addresses".
  - The check is skipped when the dev server uses HTTPS.
  - The env var `__VITE_ADDITIONAL_SERVER_ALLOWED_HOSTS` adds hosts.
  - Setting `true` is discouraged.
- Sources (secondary): [Vite server options](https://vite.dev/config/server-options.html); [GHSA-vg6x-rcgg-rjx6](https://osv.dev/vulnerability/GHSA-vg6x-rcgg-rjx6)

**Meshly today**
- Apps are served at `{name}.meshlycloud.com`, with DNS on Cloudflare (proxied). — `docs/operations.md`
- The agent's tunnel is one WebSocket to `/agent/v1/tunnel` carrying yamux, with keepalive every 20 s and "no token that expires while it is open". — `internal/tunnel/tunnel.go`
- Port 25 is not blocked, and traffic leaves from the provider's IP. — `docs/decisions/0020-vps-first-version.md`
- The agent already reads which ports a workload listens on. — `internal/agent/listening.go`; `docs/decisions/0032-see-the-ports-an-app-listens-on.md`

### Inferences
**How to route**
- Map hostname → VPS ID → current machine → stream. The lookup happens per request in the control plane's database, so a moved VPS keeps its link.
- **Carry VPS ports on the agent's own tunnel, not Piko.**
  - One connection per machine serves any number of ports.
  - Ports can be opened and closed without new upstream registrations.
  - With no token renewal, WebSockets such as Vite HMR are not cut every ~6 minutes, as they would be on Piko.
  - Keep Piko for apps.

**Names and TLS**
- Keep names one level deep, so Cloudflare's free Universal SSL wildcard covers them: `5173-mybox.<domain>`. `mybox.vps.meshlycloud.com` would need ACM.
- Put user content on a **separate registrable domain** and submit it to the Public Suffix List, as fly.dev, up.railway.app, onrender.com, vercel.app, ngrok-free.app and ts.net have done (all verified on the list, §7). This keeps phishing and cookie problems off `meshlycloud.com`.

**Latency (estimate)**
- Today, for a Pakistani visitor and a Pakistani host, one request round trip ≈ (visitor→Cloudflare PoP, a few ms) + (Cloudflare→Sydney, about 300 ms) + (Sydney→agent, about 300 ms) ≈ 600 ms.
- A Vite dev page loads hundreds of modules through a chain of imports, so it needs many round trips in sequence: seconds to tens of seconds. With localhost.run's ~1 request/s throttle it never finished (task context).
- An edge in the Gulf cuts each leg to roughly 20–140 ms (see §5).
- Running Cloudflare Tunnel from the host would end both legs at Pakistani PoPs, if Cloudflare routes them there. That is likely tens of ms, with $0 of bandwidth billed to Meshly.

**Throughput**
- 20 VPSs each sending 10 Mbps already exceed the t3.small's 128 Mbps baseline.
- So split the data plane (an edge relay) from the control plane before about 100 active VPSs.

**Cloudflare limits apply to any HTTP option behind it**
- Uploads over 100 MB fail with 413.
- Responses that wait more than 100 s for the first byte fail with 524.
- WebSockets are fine with keepalives.
- Heavy video or large downloads may break the CDN terms. Point those users to a TCP port (option B) or a dedicated IP (C).

**Make dev servers work out of the box**
- Either the edge rewrites `Host` to the container's IP (Vite allows IPs) and sends `X-Forwarded-Host`, as a per-port toggle;
- or Meshly sets `__VITE_ADDITIONAL_SERVER_ALLOWED_HOSTS` in the VPS's environment to its public names.

**Rate limits**
- Do not throttle by requests per second; the localhost.run experience shows that breaks dev servers. Limit bandwidth and concurrent streams instead.

### Gaps
- No throughput benchmark for Piko or yamux was found. The practical cap per host is its 5–30 Mbps uplink.
- I did not verify whether named Cloudflare tunnels connect reliably from PTCL, StormFiber, Nayatel, Jazz or Zong (QUIC on UDP 7844, or HTTP/2 on 443). The user's failure was the quick-tunnel *API* timing out, which is a different thing.
- I did not check whether the dashboard's session cookie on `meshlycloud.com` is host-only. If it is scoped to `.meshlycloud.com`, app subdomains could read it.
- The ACM price comes only from a third-party page.

---

## 2. Raw TCP and UDP ports on a shared relay

### Takeaway
Shared-IP TCP is a solved, cheap pattern:
- one public IP and a pool of high ports;
- one port per (service, internal port), chosen by the platform. Examples are Railway's `shuttle.proxy.rlwy.net:15140`, ngrok TCP addresses and playit.

Users can't pick the port. Cloudflare can't sit in front, because Spectrum for arbitrary ports is Enterprise-only, so the relay takes DDoS and abuse itself.

UDP needs a datagram path. Products carry it over their own UDP-based tunnels (WireGuard, QUIC, KCP), not over a TCP WebSocket like Meshly's tunnel.

### Cited Findings

**Railway**
- "Railway then generates a domain and proxy port, and all traffic sent to `domain:port` will be proxied to the service", for example `shuttle.proxy.rlwy.net:15140`.
- The internal port is the user's choice; the public port is generated by Railway.
- Custom domains use a CNAME without the port, and Cloudflare proxying must be off.
- Traffic is spread "using a random load balancing algorithm" across replicas in the closest region.
- UDP is not mentioned.
- Source: [Railway TCP proxy](https://docs.railway.com/networking/tcp-proxy)
- "Only one TCP proxy is allowed per service instance." — [Railway CLI tcp-proxy](https://docs.railway.com/cli/tcp-proxy) (secondary)
- Users ask for fixed external ports, and no documented way exists. — [Railway Station thread](https://station.railway.com/questions/request-for-a-fixed-four-digit-public-tc-bf9527a6) (secondary)

**ngrok TCP**
- On the free plan, TCP endpoints work only after "adding a valid payment method", which isn't charged.
- Connection limits:
  - 5,000 TCP/TLS connections per month on Free;
  - pay-as-you-go: $2 per 100k connections after 5,000;
  - new TCP connections per minute: 100 (Free), 150 (Hobbyist), 600 (pay-as-you-go).
- Sources (secondary): [ngrok TCP](https://ngrok.com/docs/gateway/tcp); [ngrok pricing and limits](https://ngrok.com/docs/pricing-limits)
- Blog "TCP endpoints require verification", 2024-06-13. — [ngrok blog](https://ngrok.com/blog/tcp-endpoints-require-verification) (title and date only)

**playit.gg (game servers, UDP)**
- Free tunnels use "Global Anycast", whose routing "is not always optimal". "The only way to influence which datacenter your players route through is with regional tunnels" (Premium).
- Premium raises port allocations "from 4 to 16".
- Source: [playit Premium](https://playit.gg/support/playit-premium/)
- Premium starts at $3/month. TCP+UDP tunnels are marked Premium; plain UDP is free. — [playit.gg](https://playit.gg/) (secondary)
- Dedicated IP prices (post of 2023-11-06, older): North America and Europe $6.00/month; South America $3.25; **India $3.00/month ($30/year)**. — [playit forum: Dedicated IPs, new prices](https://discuss.playit.gg/t/dedicated-ips-new-prices/2139)

**frp**
- Proxy types: `tcp`, `udp`, `http`, `https`, `stcp`, `xtcp` (P2P), `tcpmux`.
- Transports between `frpc` and `frps`: `tcp` (default), `kcp`, `quic`, `wss`.
- `allowPorts` limits remote ports. `subDomainHost`/`subdomain` provide HTTP vhosts.
- Auth: token or OIDC.
- `transport.bandwidthLimit` sets a per-proxy cap. `transport.proxyProtocolVersion` supports PROXY protocol v1/v2.
- Source: [frp README](https://github.com/fatedier/frp)

**rathole**
- Supports TCP and UDP, service tokens, and optional Noise or TLS. It is leaner than frp.
- The last tag is v0.5.0 (Oct 2023). Only old benchmarks exist.
- Sources (secondary): [rathole](https://github.com/rapiz1/rathole); [dev.to comparison](https://dev.to/instatunnel/rathole-vs-frp-vs-ngrok-what-the-benchmarks-actually-show-244o)

**inlets**
- Pricing:
  - PRO "from 25 USD / mo per tunnel";
  - Uplink for SaaS "$250 /mo" with 10 tunnels included, then $25 per tunnel;
  - an older store page says $500/month (**conflict**).
- Uplink makes an outbound "TLS encrypted websocket" connection.
- Sources: [inlets pricing](https://inlets.dev/pricing); [inlets Uplink](https://docs.inlets.dev/uplink/); [OpenFaaS store](https://store.openfaas.com/l/inlets-uplink)

**Cloudflare Spectrum**
- "Spectrum for all TCP and UDP ports is only available on the Enterprise plan." — [Cloudflare network ports](https://developers.cloudflare.com/fundamentals/reference/network-ports/) (via earlier note)
- Lower plans:
  - Pro: SSH and Minecraft, 5 GB/month free, then $1/GB, 10 concurrent connections.
  - Business: adds RDP, 10 GB, 100 concurrent connections.
  - One app per protocol per domain; Minecraft Java only.
  - Source: [Spectrum billing (pages.dev mirror of Cloudflare docs)](https://cloudflare-docs-2tg.pages.dev/support/account-management-billing/billing-cloudflare-add-on-services/billing-for-spectrum) (secondary: a mirror, not the official domain)

**Fly**
- UDP needs a dedicated IPv4: "we don't support UDP over shared IPv4 or dedicated IPv6".
- Non-80/443 TCP on a shared IPv4 works only through the `tls` handler.
- Source: [Fly services](https://docs.fly.io/networking/services)

**Meshly's carrier**
- yamux over a WebSocket over TCP. — `internal/tunnel/tunnel.go`

### Inferences
**Port allocation**
- One relay IPv4 has about 64k ports. Reserve, say, 20000–39999 (20,000 ports).
- At 1,000 VPSs × 5 ports = 5,000 ports, one IP is enough. Add IPs only to isolate abuse.
- Keep a port bound to (VPS, internal port) for life, so it survives moves. Don't reuse a released port for 30+ days, so stale client configs don't reach someone else.

**TCP**
- TCP over the agent's yamux tunnel works well: it is a plain stream splice, as SSH already is.

**UDP**
- UDP inside a TCP WebSocket has head-of-line blocking: one lost packet on a lossy home link stalls every later datagram until it is retransmitted. That is bad for games and voice.
- Good UDP needs a UDP tunnel from host to relay: WireGuard (which option C needs anyway) or QUIC datagrams. frp's QUIC/KCP transports and cloudflared's QUIC show the pattern.

**Client IP**
- Offer PROXY protocol v2 as an opt-in per port, as frp and Fly do. Default it off, because most servers can't parse it.

**Abuse (modelled on ngrok)**
- Verified accounts only (card or organization).
- A per-port new-connection limit, for example 100/min to start.
- Monthly connection and bandwidth caps on free plans.
- Never hand out port 25.

**DDoS**
- With no Cloudflare in front, pick a relay host with anti-DDoS included (§5, §7).

### Gaps
- playit.gg does not document how it carries UDP between agent and relay.
- No public detail on how Railway or ngrok spread ports across IPs.
- No recent, independent frp vs rathole benchmark was found.

---

## 3. A dedicated public IPv4 per VPS that follows it across machines ("Elastic IP" over WireGuard)

### Takeaway
This is how Hoppy Network, playit's dedicated IPs and "IP over tunnel" sellers work:
1. The public IP lives on a relay in a datacenter.
2. The home machine dials a WireGuard tunnel out to it.
3. The relay forwards that IP's traffic down the tunnel, by 1:1 NAT or routing.

Because the IP stays on the relay, moving a VPS only means repointing one WireGuard route.

IP prices in 2026:
- $2–3.65 per IP per month at the big providers (OVH $2, Fly $2, Vultr $3, AWS $3.65);
- €1.70 on Hetzner dedicated servers;
- about $0.40 leased, which needs your own BGP.

On AWS, bandwidth costs more than the IP. AWS also limits IPs per instance (each EIP takes a private-IP slot on a network interface), so it is a poor relay for hundreds of IPs.

### Cited Findings

**IP prices**

| Provider | Price per IPv4 | Notes | Source |
|---|---|---|---|
| AWS | $0.005/hour (≈ $3.65/month) | Since 2024-02-01 (announced 2023-07-28), in use or idle; covers EC2, Global Accelerator and VPN; BYOIP not charged; Free Tier gets 750 hours/month for 12 months | [AWS News Blog](https://aws.amazon.com/blogs/aws/new-aws-public-ipv4-address-charge-public-ip-insights/); [AWS What's New](https://aws.amazon.com/about-aws/whats-new/2024/02/aws-free-tier-750-hours-free-public-ipv4-addresses/) (secondary) |
| Hetzner Cloud | Primary IPv4 €0.50/month; Floating IPv4 €3.00/month | Page last changed 2023-04-13, excl. VAT; Cloud Primary IPv6 free | [Hetzner IP pricing](https://docs.hetzner.com/general/infrastructure-and-availability/ipv4-pricing) |
| Hetzner dedicated | Additional single IP €1.70/month + €4.90 setup | /29 (6 usable) €13.60 + €34.90; /24 (254 usable) €435.20 + €659; failover IP €4.20 + €4.90; extra /56 IPv6 €15 one-time | [Hetzner IP pricing](https://docs.hetzner.com/general/infrastructure-and-availability/ipv4-pricing) |
| OVHcloud | $2.00/month per /32, no setup | Since 2022-10-06, for bare metal, Public Cloud and VPS; a /24 is $512/month | [OVHcloud IPv4 pricing](https://us.ovhcloud.com/resources/blog/internet-protocol-version-4-ipv4-pricing-adjustments/) |
| Vultr | Reserved IP $0.004/hour = $3/month | Overage $0.01/GB; 2 TB of free egress per account per month (pooled) | [Vultr: reserved IPs](https://docs.vultr.com/support/products/network/are-reserved-ips-free); [Vultr overage](https://docs.vultr.com/support/platform/billing/what-is-the-bandwidth-overage-rate); [Vultr blog](https://blogs.vultr.com/vultr-announces-reduced-bandwidth-pricing-2-tb-of-free-monthly-egress-free-ingress-and-global-pooling) (secondary) |
| Fly.io | Dedicated IPv4 $2/month | | [Fly pricing](https://fly.io/pricing.md) |
| Leasing (IPXO) | About $0.40/IP/month | 90-day average in 2025; $0.50 in 2024; the /16 purchase price fell below $20/IP in June 2025; a forecast puts 2026 at $0.38–0.45. IPXO is a marketplace, so it has an interest | [IPXO 2025 trends](https://www.ipxo.com/blog/ipv4-lease-price-trends-2025/); [IPXO 2024 overview](https://www.ipxo.com/blog/ipv4-lease-price-overview-2024-and-insights/); [IntelligentHQ](https://www.intelligenthq.com/2025-ipv4-price-trends-predictions-for-2026/) (secondary) |

**AWS limits**
- The default quota is 5 Elastic IPs per Region (adjustable). — [AWS EC2 quotas](https://docs.aws.amazon.com/general/latest/gr/ec2-service.html); [AWS re:Post](https://www.repost.aws/knowledge-center/ec2-increase-elastic-address-quota) (secondary)
- IP slots per instance:
  - t3.small: 3 network interfaces × 4 IPs.
  - c8i.large: 3 interfaces × 20 IPs.
  - Sources: [AWS gp specs](https://docs.aws.amazon.com/ec2/latest/instancetypes/gp.html); [AWS max IPs per interface](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/AvailableIpPerENI.html)

**Products that already sell "a public IP that follows your box"**
- Hoppy Network (page © 2026):
  - Standard $8/month: 1 IPv4, a /56 of IPv6, 1 TB, 100/100 Mbps.
  - Plus $16/month: 3 TB, 750/750 Mbps.
  - Access continues past the data limit. PoP locations are not listed.
  - Source: [Hoppy pricing](https://hoppy.network/pricing)
- In 2021 Hoppy described using WireGuard "to provide static addresses for your devices, even if they move". — [Reddit r/AltTech, Nov 2021](https://axebps-redlib.hf.space/r/AltTech/comments/qygo8c/hoppy_endtoend_connectivity_using_wireguard) (older, secondary)
- Tunnel-delivered IPv4 sellers:
  - HYEHOST: $1.50 per IP per month, /32 to /25, over WireGuard (search summary only);
  - Tritan: $3.00/month for an IPv4 /32 tunnel.
  - Source: [Tritan IPs](https://hosting.tritan.gg/ips) (secondary)
- playit.gg dedicated IP: India $3/month (§2). inlets PRO: $25 per tunnel per month (§2).

**How the plumbing looks in a published guide**
- The Hetzner community tutorial (2026-05-28) uses:
  - a VPS hub `wg0` at 10.0.0.1/24 on UDP 51820, with one `AllowedIPs` /32 per peer;
  - `PersistentKeepalive = 25` on the home server, so "the VPS can route return traffic to it" behind CGNAT;
  - `net.ipv4.ip_forward=1`, and MTU 1420 (the default).
- It uses no NAT or policy routing.
- Its example latency rises from 54 ms (client→VPS) to 108 ms (client→home server).
- Source: [Hetzner: bypass CGNAT with a WireGuard VPS relay](https://community.hetzner.com/tutorials/bypass-cgnat-with-a-wireguard-vps-relay/)

**Relay bandwidth prices**
- AWS egress, first 10 TB → next 40 TB (price list 2026-11-19):
  - UAE (me-central-1): $0.11 → $0.085;
  - Mumbai: $0.1093 → $0.085;
  - Bahrain: $0.117 → $0.1105;
  - Sydney: $0.114 → $0.098.
  - Sources: [AWS price list, me-central-1](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AWSDataTransfer/current/me-central-1/index.json); [ap-south-1](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AWSDataTransfer/current/ap-south-1/index.json); [me-south-1](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AWSDataTransfer/current/me-south-1/index.json)
- Oracle (price API 2026-11-02): the first 10,240 GB per month are free. After that:
  - North America, Europe and UK: $0.0085/GB;
  - APAC, Japan and South America: $0.025/GB;
  - **Middle East and Africa: $0.05/GB**.
  - Sources: [Oracle B88327](https://apexapps.oracle.com/pls/apex/cetools/api/v1/products/?partNumber=B88327&currencyCode=USD); [B93455](https://apexapps.oracle.com/pls/apex/cetools/api/v1/products/?partNumber=B93455&currencyCode=USD); [B93456](https://apexapps.oracle.com/pls/apex/cetools/api/v1/products/?partNumber=B93456&currencyCode=USD)
- Hetzner Cloud:
  - EU plans include 20 TB. Singapore CPX plans include 0.5–5 TB.
  - Overage is €1/TB per the wiki, but €1.19/TB per the German Robot docs (**conflict**).
  - Sources (secondary): [Hetzner traffic](https://docs.hetzner.com/robot/general/traffic/); [Hetzner wiki](https://wiki.hetzner.de/index.php/Traffic/en); [Hetzner cloud billing FAQ](https://docs.hetzner.com/cloud/billing/faq/)
- OVH VPS in Asia-Pacific, Mumbai included:
  - monthly quota of 1 TB (VPS-1/2), 3 TB (VPS-3/4) or 4 TB (VPS-5/6), "beyond this, the bandwidth is capped at 10 Mbps";
  - anti-DDoS included.
  - Sources (secondary): [OVH unmetered VPS](https://www.ovhcloud.com/en-ie/vps/unmetered-vps/); [OVH VPS India](https://www.ovhcloud.com/en-in/vps/vps-india/)

### Inferences
**Two ways to wire it (standard Linux routing; my design)**
1. **1:1 NAT, as EC2 does.** I recommend this one.
   - The relay owns public IP P and DNATs P → the VPS's inner address (say 10.77.0.42) down WireGuard.
   - It does not SNAT inbound traffic, so the VPS sees real client IPs.
   - On the host, connections that arrive from `wg0` get a connmark. Replies carrying that mark are policy-routed back into `wg0`. Without this, replies leave through the home ISP with the wrong source and are dropped.
   - The VPS's own outbound traffic uses the home ISP by default, which is cheap.
   - Optionally, outbound can go into `wg0` and be SNATed to P. That gives EC2-like clean egress, but every download is then billed at the relay.
2. **Routed IP.**
   - P is configured inside the container's network namespace, with a default route through the tunnel.
   - Simpler to explain ("the box has the IP"). But it forces all traffic through the relay and needs an extra interface in a rootful Podman container.

**Following a move**
- The control plane removes `10.77.0.42/32` from the old host peer's `AllowedIPs` on the relay and adds it to the new host's peer (`wg set … allowed-ips …`).
- WireGuard learns new endpoints by itself. The only downtime is the VPS restart, which happens anyway.

**AWS does not scale for this**
- Each EIP needs a private-IP slot. A c8i.large has 60.
- So 1,000 IPs need about 17 such instances, plus a quota raise from 5.
- Hetzner and OVH sell routed blocks (/29–/24), which suit one relay. That this avoids a per-instance cap is my inference.

**Effort**
- About 4–8 weeks: WireGuard on every host (including WSL2: a kernel module or userspace wireguard-go), NAT and connmark rules per VPS, an IP pool with billing, and a standby relay.

**Price to the user**
- About IP cost plus bandwidth: roughly $2–3/month at OVH or Hetzner; on AWS, $3.65 plus $0.11/GB.

### Gaps
- Not checked: Hetzner's and OVH's limits on extra IPs per server (justification rules), and whether OVH Mumbai sells additional IPs.
- The leasing path needs an ASN, RIR membership and a host that accepts BGP announcements. Those costs were not researched.
- Hoppy's PoP locations are unknown. Whether WSL2's kernel ships WireGuard was not verified.
- **Not researched: whether Pakistani ISPs throttle or block WireGuard (UDP), or how PTA VPN-registration rules affect it.** This could break the host link for options C and D, and for UDP in B.

---

## 4. IPv6 per VPS, and who in Pakistan can reach it

### Takeaway
A routed IPv6 address per VPS is nearly free (Hetzner Cloud primary IPv6 is free, a /56 costs €15 once, and Hoppy includes a /56). It reuses option C's WireGuard plumbing.

But only about **24% of Pakistani users can reach IPv6** (APNIC, 2026-11-25). **PTCL, the largest fixed-line network in APNIC's sample, is at 0.27%.**

Some networks are well ahead:
- mobile: Ufone 76%, Jazz 71%, Telenor 59%, Zong 39%;
- fixed: Nayatel 59%, StormFiber 24%.

So IPv6 can be a free extra address, never the only one.

### Cited Findings
- **APNIC Labs, Pakistan:**
  - 23.97% IPv6-capable and 22.54% IPv6-preferred on 2026-11-25;
  - 22.80% on 2025-11-21 and 24.78% on 2024-11-26.
  - Source: [APNIC Labs PK](https://stats.labs.apnic.net/ipv6/PK) (downloaded 2026-11-27)
- **APNIC per network, 30-day window:**

| Network | AS | IPv6-capable | IPv6-preferred | Samples |
|---|---|---|---|---|
| Cybernet / StormFiber | AS9541 | 23.62% | 23.09% | 1,886,449 |
| PTCL | AS17557 | **0.27%** | 0.10% | 1,649,714 |
| Mobilink / Jazz | AS45669 | 71.14% | 64.38% | 1,201,346 |
| CMPak / Zong | AS59257 | 39.45% | 38.26% | 1,173,101 |
| PTML / Ufone | AS56167 | 76.44% | 75.81% | 545,305 |
| Telenor Pakistan | AS24499 | 58.64% | 57.78% | 526,798 |
| Nayatel | AS23674 | 59.27% | 55.64% | 351,536 |
| Connect Communications | AS132165 | 15.21% | 8.22% | 320,065 |
| Wancom | AS136525 | 3.01% | 2.93% | not recorded |
| Wateen | AS38264 | 2.09% | 1.79% | not recorded |
| SCO | AS18053 | 7.86% | 7.47% | not recorded |
| Ebone | AS58895 | 0.12% | 0.07% | not recorded |

  Source: [APNIC Labs PK](https://stats.labs.apnic.net/ipv6/PK)
- Internet Society Pulse: about 20% of Pakistani users can use IPv6, against a 40% Asia average (chart Jul 2022–Jul 2025). — [ISOC Pulse PK](https://pulse.internetsociety.org/reports/PK) (secondary)
- ISP rollouts (older):
  - StormFiber deployed IPv6 for fiber customers in 13 cities (2021-07). — [ProPakistani 2021](https://propakistani.pk/2021/07/16/stormfiber-deploys-ipv6-across-its-network/)
  - Nayatel rolled out IPv6 to all customers (2023-02). — [ProPakistani 2023](https://propakistani.pk/2023/02/25/nayatel-rolls-out-ipv6/)
  - No PTCL, Jazz or Zong announcement was found.
- Worldwide (secondary):
  - Google first passed 50% on 2026-03-28 (50.10%) and showed 48.68% in mid-June 2026.
  - APNIC measures 42% worldwide capability.
  - Cloudflare sees 40.1% of HTTP requests over IPv6.
  - ISOC Pulse averages 43%.
  - Sources: [APNIC blog: Google hits 50%](https://blog.apnic.net/2026/04/28/google-hits-50-ipv6); [ISOC Pulse blog](https://pulse.internetsociety.org/blog/18-years-later-ipv6-reaches-majority); [The Register](https://theregister.com/on-prem/2026/04/17/google-ipv6-carried-half-of-internet-traffic-for-one-day/5227544); [WebProNews](https://www.webpronews.com/googles-ipv6-milestone-exposes-a-split-internet/)
- Fly gives each app a free anycast IPv6 address, but there is no UDP on IPv6. — [Fly services](https://docs.fly.io/networking/services)
- Hetzner IPv6 prices: Cloud Primary IPv6 free; Floating IPv6 €1/month; /64 failover subnet €1/month; extra /56 for dedicated servers €15 one-time. — [Hetzner IP pricing](https://docs.hetzner.com/general/infrastructure-and-availability/ipv4-pricing)

### Inferences
- An IPv6-only VPS address would be unreachable for about 3 in 4 Pakistani users, including nearly all PTCL fixed-line users.
- For HTTP, IPv6 adds little: option A (Cloudflare + edge) already reaches everyone.
- Best use: give each VPS a /64 (or /128) from a routed /56 on the relay, for free.
  - Publish an AAAA record.
  - Let users on Jazz, Ufone, Telenor or Nayatel `ssh root@<v6>` and open any port, with no port mapping.
- The relay needs a *routed* prefix, or NDP proxying if the provider's /64 is on-link.
- The volunteers' own IPv6 doesn't help. It changes when the VPS moves, and home or mobile routers usually block inbound traffic (unverified).

### Gaps
- Not verified for each provider (Hetzner Cloud vs dedicated, OVH): whether the /64 is routed to the server or on-link.
- APNIC's per-network numbers come from ad-based measurement, not subscriber counts. No PTA IPv6 statistics were found.
- Not verified: Cloudflare proxying IPv4 visitors to an IPv6-only origin.

---

## 5. Where to place relays for hosts and users in Pakistan

### Takeaway
Pings measured today from Pakistani datacenters (WonderNetwork):
- Gulf sites are closest: Karachi→Dubai 20 ms, Karachi→Doha 35 ms, Lahore→Doha 56 ms.
- Mumbai is far: 198–213 ms.
- Frankfurt is 145–157 ms, Singapore 169–192 ms, Sydney 283–302 ms.

The user's own numbers (UAE about 60 ms, Mumbai about 85 ms) disagree on Mumbai, and Lahore→Dubai is 142 ms on WonderNetwork. So the path depends on the ISP: **measure from real home ISPs before choosing.**

Bandwidth price matters more than the instance:
- AWS UAE charges $0.11/GB.
- Oracle gives 10 TB/month free, then $0.05/GB in the Middle East.
- Hetzner EU includes 20 TB but adds about 150 ms.

Start with one relay in the region the measurements favor, a cold standby, and Cloudflare in front for HTTP. Anycast needs your own ASN and is out of reach for now.

### Cited Findings
- **WonderNetwork average ping, last checked 2026-11-27 (ms).** There is no Islamabad page (404). — [WonderNetwork Karachi](https://wondernetwork.com/pings/Karachi); [WonderNetwork Lahore](https://wondernetwork.com/pings/Lahore)

| To | From Karachi | From Lahore |
|---|---|---|
| Dubai | 19.93 | 141.61 |
| Doha | 34.98 | 56.36 |
| Riyadh | 88.83 | 108.61 |
| Bahrain (Manama) | 102.78 | 124.73 |
| Frankfurt | 144.72 | 156.63 |
| Muscat | 166.39 | 185.63 |
| Singapore | 169.39 | 191.95 |
| Mumbai | 197.69 | 213.13 |
| Sydney | 301.92 | 282.50 |

- APNIC (2020, older) asked "Why is so much Internet traffic leaving Pakistan?" about domestic traffic that detours abroad. — [APNIC blog](https://blog.apnic.net/2020/03/10/why-is-so-much-internet-traffic-leaving-pakistan/) (title only)
- Cloudflare PoPs in Karachi, Lahore and Islamabad: §1.
- Bandwidth prices (AWS, Oracle, Vultr, Hetzner, OVH Mumbai): §3. Fly egress: India $0.12/GB, APAC $0.04/GB (§1).
- Fly anycast uses BGP announcements from all of Fly's datacenters (§1).
- Earlier note: a Pakistani VDS with 1 TB/month costs about $21/month (LightNode, secondary). — `hub_reliability_cost_networking.md` §5

### Inferences
**Latency budget**
- Pakistani visitor → Pakistani VPS through a relay ≈ 2 × (Pakistan↔relay).
  - Karachi hosts with a Dubai relay: about 40 ms.
  - Lahore hosts: WonderNetwork suggests 110–280 ms. The user's 60 ms to UAE suggests about 120 ms.
- Doha is low from both cities (35/56 ms). AWS has no Doha region; Google Cloud and Azure do (their prices were not checked).
- With Cloudflare in front, the visitor's leg ends at a Pakistani PoP. What matters then is Cloudflare→relay and relay→host.

**Bandwidth cost at 1,000 VPSs × 20 GB = 20 TB/month (calc)**

| Relay placement | Cost per month |
|---|---|
| Sydney (today) | ≈ $2,124 |
| AWS UAE | ≈ $1,956 |
| AWS Bahrain | ≈ $2,277 |
| Oracle Middle East | ≈ $488 |
| Vultr | ≈ $180 |
| Hetzner EU | ≈ €0–20 (but about 150 ms) |

**What to do first**
- Run a one-week measurement: ping, loss and iperf every 5 minutes from one volunteer each on PTCL, StormFiber, Nayatel, Jazz and Zong.
- Targets: AWS me-central-1, AWS ap-south-1, Oracle Dubai or Abu Dhabi, a Doha VM and a Karachi datacenter.
- Choose the relay site with the best median for hosts.

**Failover**
- Run one active relay and one cold standby per region.
- HTTP: behind proxied Cloudflare DNS, changing the origin is near-instant, because visitors resolve to Cloudflare's IPs either way.
- TCP ports: a DNS name with a 60 s TTL.
- Dedicated IPs (C): the IP belongs to the relay, so use a provider IP that can be moved by API (OVH Additional IP, Hetzner failover IP). How fast they move was not verified.
- Several regions later: an agent dials the edge the control plane assigns (nearest by measured RTT).

**Anycast**
- Needs your own ASN, an IP block and BGP at several PoPs, as Fly has. Not worth it below thousands of VPSs.

### Gaps
- No measurements from residential ISPs. WonderNetwork's servers sit in datacenters with specific upstreams: Karachi→Dubai 20 ms vs Lahore→Dubai 142 ms shows how much the path matters.
- Not verified: Oracle Dubai/Abu Dhabi compute prices and latency; the reliability of Oracle's free tier.
- Unknown: how Cloudflare routes from its Pakistani PoPs to origins in the Gulf or India.

---

## 6. SSH like a normal VPS

### Takeaway
Keep `meshly ssh`. It works everywhere, through Cloudflare, with key checks. Add plain-`ssh` paths in order of effort:
1. **A TCP port on the relay** (`ssh -p 21437 root@tcp.<domain>`). This comes free with option B and needs no new auth.
2. **A jump host on the relay's port 22** (`ssh -J jump.<domain> root@mybox`). One well-known port, routed by the target name. Works with stock OpenSSH, VS Code and most clients.
3. **`ssh root@IP` on port 22** with a dedicated IP (C).

On port forwarding:
- Allow `-L` only if the dial happens *inside the VPS's network namespace* and only to the VPS itself.
- Refuse `-R` binds outside the container.
- Never let the agent dial from the host's network: that would open the volunteer's home LAN.

### Cited Findings
- OpenSSH `sshd_config` semantics. — [sshd_config(5)](https://man.openbsd.org/sshd_config)
  - `AllowTcpForwarding` defaults to `yes` (options `all`/`no`/`local`/`remote`).
  - `GatewayPorts` defaults to `no`: "sshd(8) binds remote port forwardings to the loopback address. This prevents other remote hosts from connecting to forwarded ports."
  - `PermitOpen` "Specifies the destinations to which TCP port forwarding is permitted" (default: all).
  - `PermitListen` restricts where remote forwards may listen.
  - `DisableForwarding` "overrides all other forwarding-related options".
  - `PermitTunnel` defaults to `no`.
- Cloudflare proxies HTTPS only on 443, 2053, 2083, 2087, 2096 and 8443. Spectrum SSH on Pro: 5 GB, then $1/GB, with 10 concurrent connections. — earlier note; Spectrum mirror (§2)
- The sish pattern: `ssh -J tuns.sh mylaptop` with TCP aliases. — [sish](https://github.com/antoniomika/sish) (via earlier note)
- Meshly today:
  - an SSH server in the agent (`golang.org/x/crypto/ssh`) runs `podman exec` in the container;
  - `meshly ssh NAME` connects with a ProxyCommand over `/api/v1/vps/{name}/ssh`;
  - port forwarding is refused.
  - Sources: `docs/decisions/0020-vps-first-version.md`; task context
- Railway shows the "domain:port" pattern that SSH on a relay port would follow. — [Railway TCP proxy](https://docs.railway.com/networking/tcp-proxy)

### Inferences
**`-L` (direct-tcpip)**
- The SSH server dials the target. Meshly's agent runs in the host's network namespace (WSL2 or Linux).
- A naive dial could reach:
  - the host's 127.0.0.1 (the agent's local API, WSL services);
  - the home router (192.168.x.1), NAS and other LAN devices;
  - CGNAT addresses.
- Safe version:
  - Dial from inside the container's network namespace, using `setns` on a locked OS thread or a tiny helper run with `podman exec`.
  - Allow only 127.0.0.1/::1 and the container's own IP as targets (like `PermitOpen`).
  - Reject RFC1918, link-local and 100.64.0.0/10.
- This gives VS Code Remote-SSH its port forwarding, the most common need, without risk to the volunteer.

**`-R` (tcpip-forward)**
- Bind only on loopback inside the container (`GatewayPorts=no` semantics), never on the host; or keep refusing it.
- Public exposure should go through Meshly ports (A/B), where security groups and abuse controls live.

**With a dedicated IP**
- Users expect port 22 to reach *their own* sshd.
- DNAT P:22 to the container's port 22 if the image runs sshd. Otherwise send it to the agent's SSH server for that VPS.

**Jump host**
- It authenticates the same member keys as today.
- It turns `direct-tcpip mybox:22` into a stream on the agent tunnel to the agent's SSH server.
- No new secrets are needed.

**Brute force**
- Any public SSH port will be brute-forced (inference).
- Keep key-only login (already the case) and limit new connections per source IP at the relay.

### Gaps
- No data on how many Meshly users need plain `ssh` rather than the CLI.
- Not verified: how mobile SSH clients and JetBrains Gateway support jump hosts.

---

## 7. Security and abuse: volunteers' home networks, the relay, port 25, open proxies, security groups, rate limits

### Takeaway
Six rules:
1. The volunteer's home IP is never published. Every public address belongs to Meshly's relay or to Cloudflare.
2. A VPS can never reach the volunteer's LAN or host.
3. Everything is closed until the owner opens it: per-VPS security groups, enforced at the relay or edge.
4. Outbound port 25 is blocked by default, as AWS does.
5. User content lives on a separate domain listed in the Public Suffix List, with ngrok-style abuse controls (verified accounts, phishing checks).
6. Per-VPS bandwidth and connection caps protect the volunteer's 5–30 Mbps uplink.

### Cited Findings
- AWS: "Amazon EC2 restricts traffic on port 25 of all EC2 instances by default". Lifting it takes a request with reverse DNS, and requests can be refused. SES on 465/587 is not throttled. — [AWS Knowledge Center](https://repost.aws/knowledge-center/ec2-port-25-throttle); [cPanel](https://support.cpanel.net/hc/en-us/articles/1500001267681) (secondary)
- Meshly today: "port 25 is not blocked and traffic leaves from the provider's IP". — `docs/decisions/0020-vps-first-version.md`
- ngrok anti-abuse: §1 (interstitial, phishing checks, bans) and §2 (TCP needs a card, 100 new connections/min on Free).
- **Platform domains on the Public Suffix List** (grep of the list downloaded 2026-11-27): `fly.dev`, `up.railway.app`, `onrender.com`, `vercel.app`, `ngrok-free.app`, `ngrok.app`, `ts.net`, `trycloudflare.com`, `pages.dev`, `workers.dev`, `herokuapp.com`. — [PSL](https://publicsuffix.org/list/public_suffix_list.dat)
- The PSL lets browsers stop "cookies set on one domain from being reachable by other domains under the same public suffix". — [ngrok blog on the PSL](https://ngrok.com/blog/public-suffix-list) (secondary); [Heroku: cookies and herokuapp.com](https://devcenter.heroku.com/articles/cookies-and-herokuapp-com)
- Fly: ports appear open, but nothing is exposed unless configured as a service (default deny). — [Fly services](https://docs.fly.io/networking/services) (summary)
- Tailscale Funnel is "disabled by default" and needs a `funnel` attribute in the policy. — [Tailscale Funnel](https://tailscale.com/docs/features/tailscale-funnel)
- frp: per-proxy `bandwidthLimit` and `allowPorts`. — [frp](https://github.com/fatedier/frp)
- OVH includes anti-DDoS on VPS (except Local Zones). — [OVH VPS India](https://www.ovhcloud.com/en-in/vps/vps-india/) (secondary)
- Hetzner's tutorial firewall allows only 51820/udp and SSH and denies other inbound traffic. — [Hetzner tutorial](https://community.hetzner.com/tutorials/bypass-cgnat-with-a-wireguard-vps-relay/)
- Cloudflare's CDN terms on video and large files: §1.

### Inferences
**Protect the volunteer's network (on every host, nftables on the VPS bridge)**
- Drop traffic from VPSs to:
  - 10/8, 172.16/12, 192.168/16;
  - 169.254/16, 100.64/10;
  - the host's own addresses;
  - fc00::/7 and fe80::/10.
- Only the relay/tunnel address is excepted.
- Inbound from the relay or agent may reach only the container's IP on allowed ports.

**Protect the relay**
- Use provider anti-DDoS (OVH, Hetzner) and SYN cookies, and cap connections per source IP.
- Keep the HTTP edge behind Cloudflare (accept 443 only from Cloudflare's IP ranges, which hides the origin). Keep it separate from the public TCP/IP relay, so a flood on game ports doesn't take down web links.

**Security groups**
- Each VPS has a rule list: {protocol, port, source CIDR, visibility: private / org / public}. The default is deny.
- The relay enforces it (nftables sets per public IP:port), and so does the HTTP edge (IP allow-list, "Meshly login required").
- The rules live in the control plane and the relay, so they follow the VPS when it moves.

**Port 25**
- Block outbound 25 for every VPS by default. This protects volunteers' home IPs from blocklists and ISP complaints, and it is what AWS does.
- Allow inbound 25 only on dedicated IPs (C), for verified accounts.

**Open proxies and other abuse**
- Rate-limit new outbound connections per VPS, keep flow logs and publish an abuse contact.
- Give the control plane a per-VPS kill switch: exposures go through Meshly's edge, so they can be closed instantly.

**Phishing**
- Allow public HTTP exposure only for verified accounts (Google/GitHub sign-in exists).
- Optionally show an ngrok-style first-visit warning for new accounts, skipped for non-browser clients so APIs and webhooks keep working.

**Who gets the complaints**
- The relay's IP is the public face, so complaints go to Meshly and the relay's host, not to the volunteer. That is good for volunteers, but Meshly must answer them within the provider's AUP time limits.

### Gaps
- Not researched: PTA rules on serving from home connections, and VPN/WireGuard registration.
- No data on abuse rates for platforms of Meshly's size.

---

## 8. Ranking for Meshly: (A) HTTP per port, (B) TCP/UDP ports, (C) dedicated IPv4, (D) IPv6, with effort, cost and a concrete design

### Takeaway
1. **A — HTTP(S) per port through the agent's own tunnel.**
   - Fixes the 2026-11-27 failure (the white Vite page) for every visitor on every network.
   - Costs little and reuses parts that already exist.
   - The biggest gain inside A is moving the data path out of Sydney to a regional edge.
   - Run a Cloudflare-named-tunnel spike alongside, as a possible zero-bandwidth data path.
2. **B — TCP ports on a relay**, with UDP later over WireGuard. For databases, SSH and game servers.
3. **C — "Elastic IP" over WireGuard**, as a paid add-on. EC2-like, but costly and the most work.
4. **D — IPv6**, only as a free extra on C's plumbing. About 76% of Pakistani users can't reach it.

### Cited Findings
Unit prices and limits used below (all cited above):
- AWS egress per GB (first 10 TB → next 40 TB): Sydney $0.114 → $0.098; UAE $0.11 → $0.085.
- Oracle Middle East: 10 TB/month free, then $0.05/GB.
- Vultr: $0.01/GB after 2 TB free; reserved IP $3/month.
- Hetzner: EU servers include 20 TB; extra IP €1.70/month (+€4.90 setup); /24 €435.20 (+€659).
- Per-IP prices: OVH $2/month; AWS $0.005/hour; Fly dedicated IPv4 $2; IPXO lease about $0.40/IP.
- Cloudflare: Tunnels for Platforms $4.50 per tunnel beyond 1,000; Cloudflare for SaaS $0.10 per hostname beyond 100; Free plan limits 100 MB and 100 s.
- AWS instances: t3.small baseline 0.128 Gbps; c8i.large has 60 IP slots.
- APNIC Pakistan IPv6: 23.97%.
- Retail benchmarks: Hoppy $8/month; playit India dedicated IP $3/month.
- Meshly parts that exist: the agent tunnel (`internal/tunnel/tunnel.go`), listening-port detection (`internal/agent/listening.go`, decision 0032), and custom domains with Let's Encrypt for apps (task context).

### Inferences
**Assumptions for costs (calc)**
- Each VPS sends 20 GB/month through the relay (pages served to visitors, plus uploads relayed to it), and every VPS uses its exposure. This is likely an upper bound for dev boxes.
- Relay compute is not included. Rough figures: $5–20/month for a flat-rate VM; $50–100 for a large AWS instance (the earlier note priced an m7gd.large in UAE at $96).
- Option C's figures count inbound traffic only. Routing all VPS outbound through the relay as well (EC2-style egress) adds about 50 GB per VPS per month. That is about $4,500/month at 1,000 VPSs on AWS (earlier note §5), and mostly within included terabytes on flat-rate hosts.

**Monthly cost (calc)**

| Option and placement | 10 VPSs | 100 VPSs | 1,000 VPSs |
|---|---|---|---|
| A, on today's Sydney control plane | $23 | $228 | $2,124, plus a bigger instance (128 Mbps baseline) |
| A or B, edge on AWS UAE | $22 + VM | $220 + VM | $1,956 + VM |
| A or B, edge on Oracle Middle East | $0 + VM | $0 + VM | $488 + VM |
| A or B, edge on Vultr | $0 + VM | $0 + VM | ≈ $180 + VM |
| A or B, edge on Hetzner EU (+~150 ms) | ≈ €0 + VM | ≈ €0 + VM | ≈ €0–20 + VM |
| A2, Cloudflare Tunnel per machine | $0 | $0 | $0 (≤1,000 tunnels; $4.50 each beyond) |
| C, OVH IPs ($2) + flat-rate relay | $20 + VM | $200 + VM | $2,000 + VMs (+ traffic over OVH quota) |
| C, Hetzner IPs | €17/month (+€49 setup) | €170, or €217.60 for a /25 | €1,741 for 4 × /24 (+€2,636 setup) |
| C, Vultr reserved IPs ($3) | $30 | $300 | $3,000 + ≈ $180 traffic |
| C, AWS UAE ($3.65/IP + $0.11/GB) | $58.50 | $585 | $5,606 + ~17 instances for IP slots |
| C, leased /24s (~$0.40/IP, BGP host needed) | ≈ $102 (minimum /24) | ≈ $102 | ≈ $410 + ASN/BGP costs (unknown) |
| C, retail benchmark (Hoppy $8/VPS) | $80 | $800 | $8,000 |
| D, IPv6 on C's relay | ≈ $0 (/56 €15 one-time) | ≈ $0 | ≈ $0 (bandwidth shared with C) |

Custom domains add $0.10 per hostname beyond 100 if Cloudflare for SaaS is used. They cost $0 with Meshly's own ACME.

**Effort (estimate for one engineer who knows the code)**

| Option | Effort | Main work |
|---|---|---|
| A | 1–2 weeks | A new agent stream kind `port` that dials the container IP:port; a Host router in the control plane (`httputil.ReverseProxy` whose dialer opens a yamux stream; WebSocket pass-through; streaming); exposure records and visibility; a "Ports" list in the dashboard fed by `listening.go`; a wildcard name on a new user-content domain; metering. **+1 week** to run the edge on a regional server that agents also dial. |
| A2 (spike) | 3–5 days spike; 1–2 weeks to ship | A remote-managed tunnel per machine, ingress rules set by API, `cloudflared` lifecycle in the agent. |
| B | TCP 2–3 weeks; UDP +2–4 weeks | Port allocator, relay listeners, PROXY v2, rate limits, UI. UDP needs a WireGuard or QUIC datagram path. |
| C | 4–8 weeks | WireGuard on all hosts (WSL2 too), IP pool and billing, NAT/connmark rules, standby relay, abuse handling. |
| D | +1–2 weeks after C | Routed /56, per-VPS /64, AAAA records. |

**What users get**

| Option | What the user sees | Limits |
|---|---|---|
| A | "Open port 5173" gives `https://5173-mybox.<domain>`. The link appears in the dashboard and works for anyone (or only org members). **It stays the same after moves.** Custom domains by CNAME. | HTTP only; 100 MB uploads; 100 s to first byte |
| B | `tcp.<domain>:21437` for `psql`, `ssh -p`, game clients. The port stays after moves. | Port chosen by Meshly; TCP first |
| C | `ssh root@203.0.113.7`, any port, "like EC2". Outbound can optionally use the same IP. | Paid; relay is a single point of failure until a standby exists |
| D | An AAAA address with no port mapping, free. | Reachable by only about 24% of Pakistani users (PTCL ≈ 0%) |

**Concrete design**

*Phase 1: A, "Ports" for every VPS (ship first)*
1. **Domain.** Register a separate user-content domain (placeholder: `meshly.run`) on Cloudflare, proxied. The free Universal SSL covers `*.meshly.run`. Submit the domain to the PSL.
2. **Names.**
   - `mybox.meshly.run` → the VPS's main port.
   - `5173-mybox.meshly.run` → port 5173. Parse the first label with `^(\d{1,5})-(.+)$`.
   - Avoid a second level such as `*.vps.…`.
3. **Records.**
   - Store an exposure record: `(vps_id, port, protocol=http, visibility=private|org|public, host_rewrite, created_by)`.
   - CLI: `meshly vps port open mybox 5173 [--public]`.
   - Dashboard: list the ports the agent sees listening, with a one-click "open".
4. **Request path.**
   1. Cloudflare → nginx, accepting 443 only from Cloudflare's IP ranges.
   2. → the `edge` handler (inside the control-plane binary at first).
   3. Look up the VPS and its current machine.
   4. Check visibility. Private uses a Meshly session cookie for `.meshly.run`, set by a one-time-token redirect from `meshlycloud.com`.
   5. Open a yamux stream with the header `{"kind":"port","vps":"…","port":5173}`.
   6. The agent checks its own exposure list, dials the container's bridge IP:5173 (never a host address) and splices bytes.

   Use `httputil.ReverseProxy` with `FlushInterval: -1`. WebSocket upgrades pass through.
5. **Dev-server friendliness.**
   - A per-port Host rewrite to the container IP, sending `X-Forwarded-Host`.
   - Set `__VITE_ADDITIONAL_SERVER_ALLOWED_HOSTS` in the VPS's environment to its names.
6. **Limits.**
   - No per-request throttle.
   - Per-VPS concurrent streams (for example 256).
   - Upload shaping in the agent (for example at most 50% of the measured uplink).
   - Publish the Cloudflare limits (100 MB, 100 s).
7. **Custom domains.** A CNAME to `mybox.meshly.run`, with a certificate from the apps' existing Let's Encrypt flow (300 new orders per 3 hours is plenty), or Cloudflare for SaaS (100 free).
8. **Placement.**
   - Ship 1a in Sydney.
   - 1b: run the same `edge` on a regional server chosen by the §5 measurement.
   - The control plane tells each agent which edge to dial (a second tunnel) and keeps a machine→edge map.
   - Cloudflare's origin for `*.meshly.run` becomes the edge. Failover is a DNS update to the standby.
9. **Spike A2 in parallel.** Run `cloudflared` from volunteers on PTCL, StormFiber and Jazz. If it connects reliably, use it as the HTTP data path: zero Meshly bandwidth and local Pakistani PoPs. Keep the agent tunnel as the fallback.

*Phase 2: B, TCP ports (then UDP)*
- `meshly-relay` runs on a flat-rate VM with anti-DDoS, in the same region as the edge, as `tcp.meshly.run`.
- Port pool 20000–39999. `meshly vps port open mybox 5432/tcp` → `tcp.meshly.run:2xxxx`, bound to the VPS for life.
- Data rides the agent tunnel (stream kind `tcp`). PROXY v2 is opt-in.
- Verified accounts only. 100 new connections/min per port by default. Port 25 is never allocated.
- A jump host on the relay's port 22 (`ssh -J`).
- UDP comes with the WireGuard link from Phase 3, or a QUIC datagram path.

*Phase 3: C, Elastic IP add-on (paid)*
- **Relay.** A routed IPv4 block from OVH or Hetzner; leased /24s later.
- **WireGuard.** A hub on UDP 51820 with one peer per host (`PersistentKeepalive = 25`).
- **Per VPS.** An inner /32 (`10.77.x.y`) and a public IP P.
  - The relay DNATs P → inner address, with no SNAT.
  - The host uses connmark policy routing so replies go back into the tunnel.
- **Moves.** The control plane rewrites `AllowedIPs` (old host peer → new host peer).
- **Rules and egress.**
  - Security groups are nftables sets on the relay.
  - EC2-style egress (SNAT to P) is optional and billed for bandwidth.
- **Standby.** A second relay, plus a movable provider IP.
- **Price.** Cost plus margin, about $3–5/month per IP plus traffic over the quota.

*Phase 4: D, IPv6*
- From the C relay's routed /56, give each VPS a /64 and an AAAA record. Free.
- Shown as an extra address, never the only one.

### Gaps
- Real traffic per VPS is unknown; the 20 GB/month assumption drives every bandwidth figure. Measure with the agent's existing traffic counters.
- Relay compute prices for Oracle, Vultr, OVH and Hetzner were not verified this session.
- The choice between A on Meshly's edge and A2 (Cloudflare Tunnel) depends on two things not yet tested: whether `cloudflared` connects from Pakistani ISPs, and what latency it gives.
- Whether WireGuard (UDP) works on Pakistani home ISPs, and what PTA's VPN rules mean for it, is the biggest unknown for C, D and UDP in B.
