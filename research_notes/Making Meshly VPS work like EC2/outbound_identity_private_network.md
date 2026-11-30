# Outbound IP identity, private networking and firewalls for Meshly VPSs on home connections that change machines

Scope: a Meshly VPS is a rootful Podman container with its own Podman bridge (NAT), on a WSL2 laptop or Linux server behind home NAT/CGNAT in Pakistan, 5-30 Mbps upload, dynamic IPs. If a host is offline more than 5 minutes, the VPS restarts on another host from a disk copy, so **its public outbound IP changes on every move**. Today all VPS traffic leaves from the host's home IP, with no limits and port 25 open. Hosts only make outbound connections to the control plane (AWS t3.small, Sydney). Given RTTs from Lahore: Sydney about 310 ms, UAE about 60 ms, Mumbai about 85 ms.

Labels used below:
- **[read]**: I opened the page and read it in this session.
- **[search summary]**: the fact comes from a search-result summary of that page; I did not open the page.
- **[earlier notes]**: taken from `research_notes/VPS disk architecture review/` (hub_reliability_cost_networking.md §4-5, security_untrusted_provider.md §4).

All dollar figures in the Inferences sections are my own calculations from the cited prices and stated assumptions. Today's date is 2026-11-27.

---

## 1. What goes wrong when a VPS's outbound traffic leaves from a volunteer's changing home IP?

### Takeaway
A home IP that changes on every move breaks six things:
- **IP allowlists**: databases, payment APIs and partner APIs stop working after each move.
- **Email**: direct mail is rejected because home ranges are on Spamhaus PBL.
- **Volunteer liability**: abuse complaints go to the volunteer's ISP and point at the volunteer.
- **Shared addresses**: under CGNAT the IP is shared with many other customers, so it gets about 3× more rate limiting and cannot safely be allowlisted.
- **Location**: the IP's apparent location jumps between cities and ISPs.
- **National filtering**: traffic inherits Pakistan's blocks and throttling.

The worst two are allowlists, which break silently on every move, and volunteer liability. A home IP is also exactly what abusers want, because residential IPs make good proxies.

### Cited Findings

**IP allowlists break on every move**
- Fly.io describes its own default outbound IPs as unstable: "IPv4 is NAT'd, so the source address depends on where a Machine runs or restarts". Static egress is a paid extra. This is the same problem Meshly has, at a platform that owns its data centers. — [Fly.io egress IPs](https://docs.fly.io/networking/egress-ips) [read]
- Vercel lists the services that need a fixed outbound IP: "Amazon RDS, Google Cloud SQL, Azure SQL, and MongoDB Atlas", "Auth0, PayPal, Stripe, internal corporate APIs", and "on-premises databases and services behind firewalls". It also warns: "An IP allowlist confirms where a request came from, but not who sent it". — [Vercel Static IPs](https://vercel.com/docs/networking/static-ips) [read; page last updated 2026-06-30]
- MongoDB Atlas allows **200 IP access-list entries per project** (100 for some legacy sharded projects). Each entry is a single IP or a CIDR block. An AWS security group can be an entry only after VPC peering. — [Atlas limits](https://mongodb.com/docs/atlas/reference/atlas-limits); [Atlas IP access list](https://mongodb.com/docs/atlas/security/ip-access-list/) [search summary]
- Payment API example: Cashfree (an Indian payment gateway)
  - "IP whitelisting is required for both the sandbox (test) and production environments".
  - It caps the list at "no more than 25 IP addresses", single IPv4 addresses only, no CIDR ranges.
  - It says that for services with "dynamic or range-based outbound IP addresses", for example Render, "IP whitelisting may not be feasible". It then recommends a request-signing method instead.
  - — [Cashfree IP whitelisting](https://www.cashfree.com/docs/secure-id/get-started/integration/ip-whitelisting-verification) [read]
- Railway's static IPs change when a service changes region ("If you wish to move your service to a different region, the IP addresses will change"). Even managed platforms tie outbound IPs to a location. — [Railway static outbound IPs](https://docs.railway.com/networking/static-outbound-ips) [read]

**Email**
- Spamhaus PBL lists end-user IP ranges, dynamic and static, that "should not be sending mail directly to third-party MX servers".
  - A PBL listing is a policy statement, not a spam judgment.
  - Only IPs that are static, run a real outbound mail server, and have matching forward and reverse DNS can be removed.
  - Dynamic users should send through the ISP's relay (smarthost) or SMTP AUTH on port 587.
  - — [Spamhaus PBL](https://www.spamhaus.org/blocklists/policy-blocklist); [PBL FAQ](https://www.spamhaus.org/faq/section/Spamhaus-PBL) [search summary]
- M3AAWG best practice is to block outbound port 25 from residential or dynamic IP space. A few infected hosts can get an operator's whole range blocklisted. — [MAAWG port 25 paper](https://www.internetsociety.org/wp-content/uploads/2018/01/MAAWG-Managing-Port-25-for-Residential-or-Dynamic-IP-Space-Benefits-of-Adoption-and-Risks-of-Inaction-0511.pdf) [earlier notes]
- Clouds block port 25 by default:
  - **AWS EC2** blocks port 25 to public IPv4 and IPv6 addresses. Removal is by request form, "might take up to 48 hours", and requests are sometimes denied. AWS points users to SES on 465 or 587. — [AWS re:Post: remove port 25 restriction](https://repost.aws/knowledge-center/ec2-port-25-throttle) [search summary]
  - **Google Cloud** blocks TCP 25 to any destination outside the VPC, with no exceptions. — [GCP sending mail](https://docs.cloud.google.com/compute/docs/tutorials/sending-mail) [search summary]
  - **Hetzner** reportedly blocks 25 and 465 on all Cloud Servers by default (forum quotes and a third-party test; not Hetzner's own page). — [findstack port-25 test](https://findstack.com/resources/port-25-blocked-vps) [search summary, secondary]
  - DigitalOcean also blocks outbound SMTP — [Discourse meta thread](https://meta.discourse.org/t/proposed-changes-to-discourse-setup-because-digital-ocean-blocks-outbound-smtp/66778/10?tl=de) [earlier notes]
- No source said whether PTCL, StormFiber, Nayatel or Pakistani mobile ISPs block port 25. A search returned only generic material. — [search result set](https://www.spamhaus.org/restrict-port-25) [search summary]

**Abuse liability and the "residential proxy" magnet**
- Google and partners (Spur, Lumen Black Lotus Labs, Cloudflare) disrupted the IPIDEA residential proxy network in late January 2026, "reducing the available pool of devices for the proxy operators by millions".
  - Devices were enrolled through SDKs hidden in apps.
  - Reported brand counts differ: 13 in one source, 19 in BleepingComputer.
  - — [The Register, 2026-01-29](https://www.theregister.com/2026/01/29/google_ipidea_crime_network/); [The Hacker News](https://thehackernews.com/2026/01/google-disrupts-ipidea-one-of-worlds.html) [search summary]
- Golem (a volunteer compute network) defaults providers to outbound access only "towards domains that's included in the default whitelist". — [Golem outbound config](https://docs.golem.network/docs/providers/configuration/outbound) [earlier notes]

**CGNAT, CAPTCHAs and rate limits**
- Cloudflare, "One IP address, many users", published 2025-10-29:
  - "a single IPv4 address may represent hundreds or even thousands of users".
  - "CGNAT IPs are subject to rate limiting three times more often than non-CGNAT IPs".
  - Median bot rates are about the same: CGNAT 4.8% vs non-CGNAT 4.7%.
  - "South Asia and much of Africa" have the highest user-to-IP ratios. Pakistan is not named.
  - — [Cloudflare blog](https://blog.cloudflare.com/detecting-cgn-to-reduce-collateral-damage/) [read]
- A common CGNAT check: the router's WAN address is in 100.64.0.0/10 or differs from the public IP. — [CGNAT overview](https://wikipedia.com/wiki/Carrier-grade_NAT) [search summary]
- I found no source on CGNAT share by Pakistani ISP. — [search result set](https://bgp.he.net/country/PK) [search summary]
- IPv6 reach in Pakistan is about 20-23% of users — [ISOC Pulse PK](https://pulse.internetsociety.org/en/reports/PK/) [earlier notes]

**Pakistan network conditions that come with home egress**
- X/Twitter was blocked in Pakistan from 17 February 2024 to 7 May 2025 — [OONI finding](https://explorer.ooni.org/findings/255040833200) [search summary]
- NetBlocks reported a "nation-scale disruption" starting about 31 July 2024. Officials denied building a national firewall. — [ABC News / AP](https://abcnews.go.com/Technology/wireStory/pakistan-suffers-snail-speed-internet-accusing-government-setting-112945993) [search summary]
- On 10 November 2024, Dawn reported "restricted access" to VPNs nationwide (VPN Unlimited, Tunnelbear, Cloudflare WARP, Orbot). No protocols or ISPs were named. PTA's only stated position, as relayed by an activist, was that it was "in the process of registering" VPNs. — [Dawn, 2024-11-10](https://www.dawn.com/news/1871473/reports-emerge-of-nationwide-vpn-access-restrictions-throttling) [read]
- A PTA press release on "IP whitelisting" for VPN users exists in search results, but the page returned 404 — [PTA URL (404)](https://www.pta.gov.pk/en/media-center/single-media/pta-simplifies-ip-whitelisting-process-240320) [read: 404]

### Inferences
- **Allowlists break invisibly on every move.** A move happens after 5 minutes offline, often at night, with no user present. The new home IP is not on the Atlas, RDS or payment allowlist, so the app fails until a human updates it.
  - Under CGNAT, the IP cannot be safely allowlisted at all, because it lets in every other subscriber behind that address.
  - In practice users fall back to 0.0.0.0/0 (allow everyone), which defeats the allowlist.
  - Only a platform-owned, fixed egress IP fixes this properly.
- **Email:** direct-to-MX mail from a home IP will mostly be rejected (PBL), and moves make reputation impossible to build. Leaving port 25 open adds risk and gives almost nothing back.
  - Meshly should block 25 like AWS, GCP and Hetzner.
  - Users should send mail through SES, Postmark, Mailgun and similar services on 587 or 465.
- **Volunteer liability:** spam, scanning or attacks from a VPS show up as the volunteer's home IP. The complaint goes to the volunteer's ISP, which can map it to the subscriber; under CGNAT this needs the ISP's port logs (inferred, not cited). Meshly never sees the complaint.
  - Residential IPs are the raw material of the residential-proxy business (IPIDEA had millions of devices). A platform that hands out shells on Pakistani home IPs will attract scrapers, ad-fraud and credential-stuffing tenants unless egress is rate-limited or routed through datacenter IPs.
- **Rate limits and CAPTCHAs:** on CGNAT hosts, the VPS shares rate-limit buckets with the ISP's other customers (3× more rate limiting per Cloudflare). On a moved VPS, sites that tie sessions to location may ask for logins or 2FA again (inferred; not sourced).
- **Location:** each move can change the city and ISP the VPS appears to come from. Services that score risk by location may treat it as "impossible travel" (inferred).
  - Through a UAE or Singapore gateway the VPS looks non-Pakistani. That is good for global services but may break Pakistani services that expect PK IPs (inferred).
- **National filtering:** direct egress inherits PTA blocks and throttling. A WireGuard tunnel to a foreign exit can itself be throttled as a "VPN" (Nov 2024 precedent). It may also raise a VPN-registration question for volunteers (regulatory gap below).

### Gaps
- No public data on CGNAT share or NAT type per Pakistani ISP (PTCL, StormFiber, Nayatel, Jazz, Zong). Recommended: have the agent report WAN vs public IP, whether the WAN is in 100.64/10, and a STUN NAT-type test from each host.
- No source on whether Pakistani ISPs block outbound 25. Recommended: the agent runs `nc -vz` to port 25 on a test MX from each host.
- JazzCash and Easypaisa developer docs on IP allowlisting were not found.
  - A search hit for "EasyPay Direct IP restriction" is a US gateway, not Easypaisa, and is excluded.
- Current PTA rules on VPN/IP registration: the press-release page was 404, so the current obligations for businesses or volunteers running tunnels are unknown. This needs a legal check.
- No data on abuse-complaint rates for volunteer-compute networks, or on PECA/FIA exposure for volunteers whose IP is used. Not researched.

---

## 2. Static egress: how others sell it, how Meshly could build it, and what it costs

### Takeaway
Every major platform sells fixed outbound IPs as a **paid, opt-in add-on**:
- Fly.io: $3.60 per IPv4 per month.
- Render: $100 per month per set of 3 dedicated IPs.
- Vercel: $100 per project per month, shared IPs.
- Railway: included in the Pro plan, shared.
- QuotaGuard: $19-219 per month.
- Cloudflare: Enterprise contracts only.

Meshly can build the same thing:
- The agent creates a WireGuard interface for each VPS in the host's network namespace, moves it into the VPS's namespace, and sends the VPS's default route to a Meshly gateway with fixed IPs.
- WireGuard's built-in roaming means the gateway follows the VPS to its new home IP after a move, with no config change.
- **Cost depends on where the gateway runs.** On AWS UAE, 50 GB/VPS/month costs about **$4,600/month at 1,000 VPSs**. On flat-rate hosts (Akamai $0.005/GB, DigitalOcean/Vultr $0.01/GB, Hetzner Singapore about $8.49/TB) the same traffic costs about **$230-530/month**, or **$0.25-0.50 per VPS**.
- Latency: UAE (about 60 ms from Lahore) is the best region near Pakistan. Mumbai is closer on a map but often routed through other countries.

### Cited Findings

**How other platforms offer static egress**

| Platform | What you get | Price | Shared or dedicated | Notes |
|---|---|---|---|---|
| **Fly.io** app-scoped egress IPs | 1 IPv4 + 1 IPv6 per allocation, per app, per region | **$3.60/mo per IPv4**, billed hourly; IPv6 not billed; billing started 1 Jan 2026 | Dedicated to the app | Up to **64 Machines per IP**. A Machine can make up to **1,024 concurrent connections to each destination IP**. IPs survive Machine destruction and deploys. Machines pick randomly among pairs. Static egress "costs more and limits how many Machines you can run at once". — [Fly egress IPs](https://docs.fly.io/networking/egress-ips) [read]; [Fly billing notice, 2025-12-22](https://community.fly.io/t/billing-for-app-scoped-egress-ips-starts-jan-1-2026/26686) [read] |
| **Railway** Static Outbound IPs | 3 IPv4 per service, load-balanced | Included with the **Pro plan** (Pro price not verified; a forum post says $20/mo) | "no guarantee that the IPv4 addresses ... are dedicated" | Tied to the region; change if the service moves region; outbound only, cannot receive inbound. — [Railway docs](https://docs.railway.com/networking/static-outbound-ips) [read]; [Railway Station forum](https://station.railway.com/questions/inquiry-about-static-outbound-ip-on-pro-00cf2526) [search summary] |
| **Render** default outbound | Shared ranges per region | Free | Shared with all services in the region | — [Render outbound IPs](https://render.com/docs/outbound-ip-addresses) [search summary] |
| **Render** Dedicated IPs | Set of **3 IPv4**, one region fixed at creation; up to 4 sets per workspace by default | **$100/month per IP set**; the docs page itself only says "an additional monthly fee" | Dedicated | Pro workspace or higher; scope is the whole workspace or chosen environments; changelog dated 19 May 2026. — [Render dedicated IPs](https://render.com/docs/dedicated-ips) [read; price from search summary]; [Render changelog](https://render.com/changelog/add-dedicated-outbound-ips-to-your-workspace) [search summary] |
| **Vercel** Static IPs | **2 IPs per region**, up to 3 regions, through a managed NAT gateway | **$100/month per project** (Pro) + Private Data Transfer at regional rates | **Shared** with "a small group of customers" | Not used for Routing Middleware; builds opt-in; outbound only. — [Vercel Static IPs](https://vercel.com/docs/networking/static-ips) [read] |
| **Vercel** Secure Compute | Dedicated VPC + dedicated IP pair | Enterprise, custom pricing | Dedicated | Static IPs are ignored if Secure Compute is used. — [Vercel Static IPs](https://vercel.com/docs/networking/static-ips) [read] |
| **QuotaGuard Static** (proxy) | Load-balanced pair of IPs | Starter $19 (20k requests, 10 GB); Production $49 (100k, 50 GB); Business $89 (250k, 200 GB); Enterprise $219 (1M, 1 TB, dedicated pair) | Shared, except Enterprise | Shield line $29/$59/$109/$269. Proxies in 12 AWS regions including **ap-south-1 Mumbai, ap-southeast-1 Singapore, ap-southeast-2 Sydney**. No published overage rate ("Soft limits are a courtesy..."). — [QuotaGuard pricing](https://www.quotaguard.com/pricing) [read] |
| **Fixie** (Heroku add-on) | Static IPs for HTTP/HTTPS; **Fixie Socks** for TCP (e.g. databases) | Free default plan; paid tiers not captured | Not captured | Dev Center page updated July 2026. — [Fixie on Heroku](https://elements.heroku.com/addons/fixie); [Fixie Socks](https://devcenter.heroku.com/articles/fixie-socks) [search summary] |
| **Cloudflare** Zero Trust dedicated egress IPs | At least **2 IPs in 2 cities** | Enterprise add-on, through the account team | Dedicated | BYOIP possible, but BYOIP addresses get no IP geolocation. — [Cloudflare dedicated egress IPs](https://developers.cloudflare.com/cloudflare-one/traffic-policies/egress-policies/dedicated-egress-ips/) [search summary] |

**Building blocks and raw costs**
- **WireGuard and namespaces:** a WireGuard interface "remembers the namespace in which it was created". If it is created in namespace A and moved into a container, the UDP socket "always lives in namespace A". If wg0 is the container's only interface, "the only way of accessing the network possible is through wg0". — [WireGuard netns](https://www.wireguard.com/netns/) [read]
- **WireGuard roaming:** "the server discovers the endpoint of its peers by examining from where correctly authenticated data originates", and both sides send to "the most recent IP endpoint for which they authentically decrypted data". AllowedIPs acts "as a sort of routing table". — [WireGuard](https://www.wireguard.com/) [read]
- **AWS public IPv4:** $0.005 per IP per hour, about $3.65/month, since 1 February 2024 — [AWS News Blog](https://aws.amazon.com/blogs/aws/new-aws-public-ipv4-address-charge-public-ip-insights) [search summary]
- **AWS data transfer to the internet:** $0.11/GB in me-central-1 and $0.1093/GB in ap-south-1 for the first 10 TB, then $0.085/GB; ingress is free — [AWS EC2 pricing](https://aws.amazon.com/ec2/pricing/on-demand/) [earlier notes]
- **Akamai/Linode:** transfer overage $0.005/GB at core sites, except Jakarta ($0.015) and São Paulo ($0.007). Mumbai and Chennai are core sites and not listed as exceptions, so $0.005/GB is likely but not confirmed for them. Transfer is pooled. — [Akamai network transfer](https://techdocs.akamai.com/cloud-computing/docs/network-transfer-usage-and-costs) [search summary]
- **Vultr** overage $0.01/GB — [Vultr docs](https://docs.vultr.com/support/platform/billing/what-is-the-bandwidth-overage-rate). **DigitalOcean** $0.01/GiB, pooled across the team — [DigitalOcean bandwidth billing](https://docs.digitalocean.com/products/billing/bandwidth). Entry plans include 2 TB (Vultr) and 1 TB (DigitalOcean) — [InfraTally 2026](https://infratally.com/articles/vultr-vs-digitalocean-vps-true-cost-2026/) [search summary]
- **Hetzner Singapore:** included outbound traffic "varies from 0.5 TB to 5 TB" by plan; extra traffic **$8.49/TB** (official page). Third-party sites say €7.40/TB, which conflicts. — [Hetzner Cloud Singapore](https://www.hetzner.com/cloud-singapore/) [search summary]
  - Hetzner raised cloud prices for new orders from 15 June 2026 — [Hetzner price adjustment](https://docs.hetzner.com/general/infrastructure-and-availability/price-adjustment/)
  - Hetzner Cloud primary IPv4 costs **€0.50 ($0.60)/month** — [Hetzner IPv4 pricing](https://docs.hetzner.com/general/infrastructure-and-availability/ipv4-pricing) [search summary]
- **OVHcloud Asia-Pacific VPS** (Mumbai, Singapore, Sydney): one footnote gives a 1 TB / 3 TB / 4 TB monthly quota by plan, after which speed drops to 10 Mbps. Other OVH pages say "unlimited" traffic. Additional IPv4 price not found. — [OVH unmetered VPS (en-ca)](https://www.ovhcloud.com/en-ca/vps/unmetered-vps/); [OVH VPS Singapore](https://www.ovhcloud.com/en/vps/vps-singapore/) [search summary]
- **Pakistani VDS:** about $21/month for 1 TB — [LightNode](https://go.lightnode.com/pakistan-vds) [earlier notes, secondary]
- **Abuse handling at a gateway host (Hetzner):** Hetzner tells the customer about a report and asks for "a reasonable deadline" response. After the deadline and a manual check, it may "lock the customer's IP address". Tor operators describe IPs locked when they did not answer in time, including about 10 hours on Christmas Day (anecdotes). — [Hetzner DSA page](https://hetzner.com/legal/digital-services-act); [Hetzner locked products guide](https://docs.hetzner.com/robot/dedicated-server/troubleshooting/guideline-in-case-of-server-locking); [Tor relays thread](https://forum.torproject.org/t/alleged-netscan-hetzner/21017) [search summary]

**Latency near Pakistan**
- Measured RTTs from Lahore (given in the assignment, not re-measured): UAE about 60 ms, Mumbai about 85 ms, Sydney about 310 ms.
- Vendor and gaming-tool claims (low quality, often in conflict):
  - Zenlayer says its Karachi site is "under 30 ms to Dubai" — [Zenlayer Karachi](https://cloud.zenlayer.com/datacenters/karachi)
  - NoPing says PTCL often routes Mumbai-bound traffic through Singapore or Europe, giving 100-160 ms observed (Nayatel 60-80 ms) — [NoPing Overwatch](https://noping.com/blog/overwatch-2-high-ping-in-pakistan-its-a-routing-problem); [NoPing CS2](https://noping.com/blog/cs2-ping-in-pakistan-its-a-routing-problem-heres-the-fix)
  - NoPing claims 45-60 ms Karachi to Singapore "with its routing tool" — [NoPing Dota 2](https://noping.com/blog/dota-2-pakistan-fix-ptcl-routing-honor-sumails-legacy-noping-optimization-guide-2026)
  - All [search summary]. No neutral WonderNetwork series for these pairs was found.

### Inferences

**Proposed data path (per VPS, managed by the agent)**
1. The control plane gives each VPS that opts in a WireGuard keypair and a tunnel address, plus a gateway pool (e.g. `gw-uae`).
2. On VPS start, on any host:
   - `ip link add wg-<vps> type wireguard` in the **host** namespace, so the UDP socket uses the host's internet connection.
   - Configure the key and peer: `AllowedIPs = 0.0.0.0/0`, endpoint `gw-uae.meshly…:51820`, keepalive 25 s for NAT/CGNAT.
   - `ip link set wg-<vps> netns <vps-netns>`.
   - Inside the VPS namespace: add the tunnel address and set the default route to `wg-<vps>`.
   - Inbound Piko and SSH traffic still arrives on the Podman bridge interface (eth0). The agent's bridge IP is on-link, so replies still go back the right way.
3. The VPS has no NET_ADMIN capability by default in rootful Podman, so its root user cannot change the tunnel. The tunnel config lives in the host namespace (inferred; check the container capability set).
4. **After a move**, the new host builds the same interface with the same key. WireGuard roaming moves the peer's endpoint to the new home IP on the first authenticated packet. **The public egress IP does not change.**
   - Optionally rotate the key on each placement, so a former host cannot reuse the old key to impersonate the VPS.
5. **Gateway side:** a WireGuard peer per VPS, plus nftables SNAT rules:
   - **Shared pool:** all opted-in VPSs share a few IPv4 addresses per region.
   - **Per-org IP:** `ip saddr @org_X snat to <org IP>`.
   - **Per-VPS IP:** 1:1 NAT, which can also carry **inbound** traffic. That makes it a real Elastic-IP equivalent for SMTP-in, game servers and UDP.
6. **Failure behaviour:** a static-IP VPS should fail closed if the tunnel is down, so it never leaks out from the home IP. Use two gateways per region with a floating or reserved IP, and move the IP on failure.
7. **MTU:** PPPoE links (common on DSL/fiber) have a 1492 MTU, and WireGuard adds about 60-80 bytes. Set the tunnel MTU to 1412 or lower, and clamp TCP MSS (inferred from general WireGuard practice; not cited this session).
8. **Fallback when UDP is blocked:** tunnel WireGuard over TCP/WebSocket on 443 (for example wstunnel), given the November 2024 VPN throttling. TCP-over-TCP costs performance, so use it only as a fallback.

**Sizing a shared pool from Fly's limits**
- Fly allows 64 Machines per IP × 1,024 connections per destination per Machine. That is exactly 65,536, the full source-port space of one IPv4 address toward one destination. It looks like Fly splits ports evenly (my inference; Fly does not say so).
- Meshly can use the same rule: at most about 64 VPSs per shared IPv4, so 1,000 opted-in VPSs need at least 16 IPv4 addresses. That is about $58/month on AWS and about $10 at Hetzner prices.

**Cost per month: gateway transfer only**

Assumptions:
- 50 GB of internet traffic per VPS per month (upload plus download), as in the earlier notes.
- Each byte leaves the gateway once: uploads go to the internet, downloads go down the tunnel.
- "Flat-rate" is $5-10/TB, the Akamai and DigitalOcean/Vultr overage range, before any included allowance (so a worst case).

| Gateway traffic | Akamai ($5/TB) | DO/Vultr ($10/TB) | Hetzner SG ($8.49/TB) | AWS UAE ($0.11 then $0.085/GB) |
|---|---|---|---|---|
| 10 VPS × 50 GB = 0.5 TB | $2.50 | $5 | $4 | $55 |
| 100 VPS = 5 TB | $25 | $50 | $42 | $550 |
| 1,000 VPS = 50 TB | $250 | $500 | $425 | ~$4,600 |

- Add **gateway VMs**: assume 2 for HA at small scale and 4-6 at 1,000 VPSs, at about $10-25 each. That VM price is my assumption, not verified; the included 1-4 TB per VM offsets part of the transfer cost.
  - **Flat-rate totals: 10 VPS about $20-50; 100 VPS about $25-60; 1,000 VPS about $230-530.**
- At **20% opt-in**, divide transfer by 5. At 1,000 VPSs that is 10 TB: about $50-115 flat-rate, or about $1,126 on AWS.
- The average load at 1,000 VPSs × 50 GB is about 155 Mbps; peaks are likely 1-2 Gbps. A few 1-3 Gbps VMs handle it.
- Hosts' 5-30 Mbps upload is the real limit, and it is used the same way with or without a gateway (plus about 4-6% tunnel overhead, inferred).
- QuotaGuard's effective price is $0.22-0.45/GB (Enterprise $219/1 TB; Business $89/200 GB). A Meshly gateway at $0.005-0.01/GB is about 20-80× cheaper per GB. Reselling QuotaGuard to Meshly users only makes sense for tiny volumes.

**IP costs**

| Option | 10 VPS | 100 VPS | 1,000 VPS |
|---|---|---|---|
| Per-org dedicated IPv4 (assume 3 / 20 / 150 orgs, half of them buying) | ~2 IPs: $1-7 | ~10 IPs: $6-37 | ~75 IPs: $45-275 |
| Per-VPS IPv4 (Elastic-IP-like) | $6-37 | $60-365 | $600-3,650 |

- Ranges use $0.60/IP (Hetzner primary IPv4) to $3.65/IP (AWS).
- At Hetzner, one primary IPv4 comes per server, so many IPs per gateway needs other products or BYOIP (not verified).
- Per-VPS IPs: 1,000 IPv4 on AWS is $3,650/month before transfer.
- For comparison, customers already pay Fly $3.60/IP, Render $100 for 3 IPs, and Vercel $100 per project. A Meshly price of **$4-6 per IP per month** sits between Fly and Render and covers the cost.

**Latency added**
- Through UAE: every round trip gains about 60 ms (Lahore↔UAE).
- For US or EU destinations the penalty is probably small. Pakistan's international routes often go west through the Gulf anyway (inferred; not measured).
- For destinations inside Pakistan the penalty is large. Lahore→UAE→Lahore is about 120 ms or more, against perhaps 10-30 ms direct.
- Great-circle physical floors (my calculation, fiber at about 200 km/ms):
  - Lahore to Dubai is about 1,990 km, so about 20 ms RTT minimum.
  - Lahore to Mumbai is about 1,400 km, so about 14 ms. The measured 85 ms shows indirect routing (no direct Pakistan-India path).
  - Lahore to Singapore is about 4,600 km, so about 46 ms minimum; real paths are likely much higher.
- **UAE is the natural default gateway region.** A **Karachi** gateway (Pakistani datacenter IP) would keep a PK location and low latency for users who need PK-local services. Its prices are not researched.

**Opt-in or default?**
- **Default for everyone:** costs about $0.25-0.50 per VPS per month on flat-rate hosts at 50 GB, adds latency and a dependency on the gateway, and is exposed to VPN throttling in Pakistan.
- **Opt-in only:** leaves volunteers exposed for every VPS that doesn't opt in.
- **Middle path:**
  - Opt-in paid static IP for users who need allowlists.
  - **Forced gateway egress for free or unverified accounts and flagged VPSs.** These are the tenants most likely to abuse a residential IP, and a datacenter exit removes the "residential proxy" value.
  - Direct egress with guardrails for verified paying orgs that don't need a static IP.

**Abuse handling for gateway IPs**
- Complaints now go to Meshly's gateway host (for example Hetzner, with deadlines and IP locks), not to volunteers.
- Meshly needs:
  - A published abuse contact.
  - Automated intake of complaint emails (ARF/X-ARF formats).
  - Gateway NAT logs mapping (public IP, port, time) to a VPS, kept for about 90 days (my assumption).
  - A one-click "cut egress" for a VPS.
  - Answers within hours, not days.
- Choose gateway hosts that tolerate VPN-like egress, and spread gateways across two providers.

### Gaps
- No flat-rate providers with **UAE** locations, or their prices, were researched. The cheap options found are in Mumbai, Chennai, Bangalore and Singapore (Akamai, DO, Vultr, OVH, Hetzner SG). An AWS UAE gateway is the only UAE option priced here.
- VM base prices for Akamai, DO and Vultr in India and Singapore were not verified this session. The $10-25 per gateway is an assumption.
- Railway Pro price, Fixie paid tiers, Cloudflare dedicated-egress price (Enterprise only), and OVH/Vultr/DO extra-IPv4 prices were not found.
- IPv4 lease market prices for a Meshly-owned or leased /24 (for per-VPS IPs) were not researched.
- No neutral latency measurements Pakistan → Dubai / Mumbai / Singapore by ISP. Recommended: the agent pings candidate gateways from every host and stores the results.
- Whether PTA treats a VPS's WireGuard tunnel to a foreign gateway as a VPN that must be registered is unknown.

---

## 3. Private networking between a user's VPSs and apps across machines behind NAT

### Takeaway
Give each VPS and app an **overlay identity that belongs to the VPS, not the host**: a keypair (or Nebula certificate), a fixed overlay IPv4/IPv6, and a DNS name, all stored in the control plane. Whichever host runs the VPS rebuilds the WireGuard interface inside the VPS's namespace. So **the private IP and name follow the VPS across moves**. Fly.io's design does not do this: its 6PN addresses change when a Machine moves host.

Two ways to carry the traffic:
- **(A) Hub-and-spoke**: plain kernel WireGuard to 2 Meshly relays. It is simple, works behind any NAT, and can share machines with the static-egress gateways. Every packet goes through the relay.
- **(B) Mesh**: Headscale + tailscaled, NetBird or Nebula per VPS, with NAT traversal. Direct paths succeed for roughly 70-90% of attempts; CGNAT on both sides usually needs a relay.

Relays should run on flat-rate hosts. Ideally one relay sits inside Pakistan for latency.

### Cited Findings

**Fly.io 6PN and `.internal` DNS (the main precedent)**
- Address layout: each Machine gets a `/112` within the organization's 6PN. The address is "a 16-bit ULA prefix, then 32-bit network, host, and machine identifiers".
- "6PN addresses are **not** static and will change over time". They change when an app moves to a new organization or a Machine moves to a new host. "a 6PN address change can only happen on a reboot".
- For a stable handle, Fly recommends `<machine_id>.vm.<appname>.internal`.
- DNS names: `<app>.internal`, `top<N>.nearest.of.<app>.internal`, `<region>.<app>.internal`, `<process_group>.process.<app>.internal`, metadata names, `_apps.internal`, `_instances.internal`, `<peer>._peer.internal`.
- "All AAAA queries ... only return 6PN information for started (running) Machines."
- Each organization has its own 6PN, and "The Fly.io platform won't forward packets between different 6PNs, unless you explicitly allow it". Custom private networks can isolate tenants inside one organization.
- — [Fly private networking](https://docs.fly.io/networking/private-networking) [read]
- The DNS server is at `fdaa::3` inside Machines. Direct 6PN traffic bypasses Fly Proxy (no autostop), and Flycast fills that gap. Forum users report `.internal` DNS failing over user WireGuard tunnels. — [Fly private network reference](https://fly.io/docs/reference/privatenetwork); [community thread](https://community.fly.io/t/wireguard-tunnel-cant-resolve-app-internal-etc/13294) [search summary]

**NAT traversal success and relays**
- Tailscale (blog, 15 Oct 2025):
  - Direct NAT traversal succeeds "well north of 90% in typical conditions".
  - Hard (symmetric) NAT on both sides "will almost always need a relay".
  - With CGNAT on both ends "there's a good chance they'll have to use DERP" (Tailscale's relay servers).
  - Networks that block UDP are relay-only.
  - — [Tailscale NAT traversal improvements pt. 1](https://tailscale.com/blog/nat-traversal-improvements-pt-1) [earlier notes]
- An independent measurement of libp2p's hole punching (called DCUtR) found **70% ± 7.1%** success, given that relay reservation and address discovery had already worked.
  - TCP and QUIC success rates were "statistically indistinguishable".
  - The authors warn the volunteer sample may *overestimate* success.
  - A follow-up honeypot study found 82.9% for the most common NAT type (port-restricted cone).
  - Published at IMC '26.
  - — [arXiv 2510.27500](https://arxiv.org/html/2510.27500v1); [ProbeLab](https://probelab.io/blog/can-libp2p-punch-through-nats/) [search summary]
- Tailscale **Peer Relays** (a customer's own node acting as relay) became generally available on **18 February 2026** on all plans, including the free one. The October 2025 beta said "all customers can use two peer relays, for free, forever". DERP throughput is limited by fair use. — [Peer Relays GA](https://tailscale.com/blog/peer-relays-ga); [Peer Relays beta](https://tailscale.com/blog/peer-relays-beta) [search summary]; [Tailscale connection types](https://tailscale.com/docs/reference/connection-types) [earlier notes]

**Headscale, Nebula, NetBird**
- **Headscale** assigns node IPs from `prefixes.v4` / `prefixes.v6`, with an example of 100.64.0.0/10 and fd7a:115c:a1e0::/48.
  - `prefixes.allocation` can be `sequential` (the default) or `random`; it was added in v0.23.
  - IPs are kept in per-node database columns.
  - — [Headscale config example v0.25.0](https://git.laurivan.com/Mirrors/juanfont.headscale/raw/tag/v0.25.0/config-example.yaml); [Headscale releases](https://www.github.com/juanfont/headscale/releases) [search summary]
  - Headscale uses DERP relays, embedded or external — [serverside.com comparison](https://serverside.com/blog/wireguard-vs-tailscale-vs-headscale-vs-netbird) [earlier notes]
- **Nebula** puts each host's name, overlay IP and groups inside a CA-signed certificate. Hosts only talk to peers with valid certificates from the trusted CA.
  - Lighthouses (discovery servers) are not in the trust path.
  - Relays forward end-to-end encrypted traffic; a relay can see who talks to whom but cannot read or change the content.
  - Setup: `nebula-cert sign -name <name> -ip <overlay-ip/cidr>`; relays via `relay.am_relay` and `relay.relays`.
  - — [Defined Networking architecture](https://docs.defined.net/architecture/); [Arch wiki Nebula](https://wiki.archlinux.org/title/Nebula) [search summary]
- **NetBird** uses ICE/STUN plus its own relay. Self-hosting needs about 5-7 containers; client and server are open source. — [selfhosting.sh](https://selfhosting-sh.pages.dev/compare/headscale-vs-netbird/) [earlier notes]
- **WireGuard** interface-in-namespace behaviour and roaming: see §2 — [WireGuard netns](https://www.wireguard.com/netns/); [WireGuard](https://www.wireguard.com/) [read]

### Inferences

**Identity and addressing (works for A and B)**
- The control plane runs IP management (IPAM). Each VPS or app gets, for its whole life:
  - One overlay IPv4 from a Meshly range, e.g. a /22 per org inside 100.64.0.0/10, matching Headscale and Tailscale defaults.
  - One IPv6 from a Meshly ULA /48.
  - A keypair or Nebula certificate.
  - A name, e.g. `db.<project>.<org>.meshly.internal` or a Meshly-owned private zone.
- On every start, the agent fetches the keys and IP and rebuilds the interface in the VPS's namespace. **Same IP, same name, on any host.** Because routing is per peer (WireGuard AllowedIPs), not per host as in Fly's 6PN, nothing is renumbered.
- DNS: a small resolver at a fixed overlay address, like Fly's `fdaa::3`. Names never change after a move, so TTLs can be long.
  - Decide whether a stopped VPS still resolves. Fly drops stopped Machines; Meshly could keep the record so clients get "connection refused" instead of "name not found".
- **Key rotation per placement:** keep the IP and name, but issue a new key or short-lived certificate each time the VPS lands on a host, and revoke the old one. This stops a former, possibly malicious, host from impersonating the VPS later. It fits the untrusted-provider model in security_untrusted_provider.md.
- **Address clash:** 100.64.0.0/10 is also ISPs' CGNAT space.
  - Inside the VPS's namespace this is harmless.
  - But the host firewall's "block 100.64/10" rule (§4) must exempt overlay interfaces.
  - Detect overlaps between Podman bridge subnets (10.88-10.89.x by default) and the volunteer's LAN at agent start.

**(A) Hub-and-spoke WireGuard, recommended first**
- Each VPS's WireGuard interface (made in the host namespace and moved into the VPS) peers with **2 Meshly relay/gateway nodes**.
- The relays route between VPSs of the same org and enforce isolation between orgs and ACLs with nftables.
- The same tunnel can carry static egress (§2) by widening AllowedIPs to 0.0.0.0/0. One tunnel, one system.
- There is no NAT-traversal code. It works wherever outbound UDP works, CGNAT included. Roaming handles moves.
- Cost: all private traffic goes through the relay.
  - Assume 10 GB of private traffic per VPS per month: 100 GB at 10 VPS, 1 TB at 100, 10 TB at 1,000.
  - Flat-rate ($5-10/TB): about **$0.50 / $5-10 / $50-100** transfer, plus 2-4 VMs, so **about $20-50, $20-50 and $50-160 per month**.
  - On AWS the transfer alone would be about $11 / $110 / $1,100.
- Latency: Lahore↔relay↔Karachi through UAE is about 110-120 ms RTT. That is too slow for a web app doing many database queries per request.
  - Put one relay in Karachi or Lahore (a Pakistani VDS at about $21 for 1 TB per the earlier notes, or Zenlayer Karachi).
  - Add placement affinity: schedule VPSs that talk to each other on the same host or city, where they share a local bridge.

**(B) Mesh with NAT traversal, upgrade later**
- The agent runs one `tailscaled` per VPS (Headscale as control) inside the VPS's namespace. The node state (`tailscaled.state`) is kept in the control plane or the VPS's disk copy, so the node, its IP and its MagicDNS name survive moves.
- Or use Nebula: the IP is inside the certificate, so copying the certificate and key gives the same IP on any host. Lighthouses and relays are self-hosted, and groups such as `org:acme` drive firewall rules.
- Expect about 70% direct paths (libp2p, conditional), up to ">90% typical" (Tailscale). Expect worse where both ends are Pakistani CGNAT or mobile.
- Planning figure: 10-50% of private bytes relayed. At 1,000 VPS × 10 GB that is 1-5 TB/month relayed: about $5-50 flat-rate, or $110-550 on AWS, plus 2 DERP/relay VMs.
- Costs:
  - Tailscale's DERP is free only for Tailscale's own customers. With Headscale, Meshly runs its own DERP.
  - Peer Relays on volunteer hosts would put relay traffic on volunteers' scarce upload, which is a bad fit.
  - One daemon per VPS uses memory (not measured).
  - Headscale is a community project and its capacity at 1,000+ nodes is unverified.
- Same-host VPSs find a local direct path automatically, so their traffic costs nothing.

**Apps**
- Meshly apps (Piko-exposed containers) join the org's overlay the same way: the agent gives the app container's namespace an overlay interface and name.
- Then an app can reach a database VPS at `pg.<project>.<org>.meshly.internal`, and the database needs no public exposure at all.

### Gaps
- No NAT-type or CGNAT data for Pakistani ISPs, so the direct-path rate for Meshly hosts is unknown. Measure it with STUN from the agent.
- Headscale: not verified whether an admin can set or pin a specific node IP, or what happens to IPs when nodes are re-registered. Headscale's scale limits at 1,000-10,000 nodes and support for Tailscale Peer Relays are also unknown.
- innernet was not researched. NetBird's per-peer IP pinning and DNS naming were not checked.
- Memory and CPU cost of one tailscaled or Nebula process per VPS on 8-16 GB laptops was not measured.
- No measured private-traffic volume per VPS. The 10 GB/month figure is an assumption.

---

## 4. Per-VPS firewalls, sensible defaults, and protecting the volunteer's network

### Takeaway
Split rules into two layers:
- **Platform guardrails** that users cannot change: block egress to the volunteer's LAN, the host itself, link-local and cloud-metadata addresses, CGNAT and multicast ranges, and SMTP 25; cap connection rates and bandwidth; log flows.
- **User "security groups"** kept in the control plane and re-applied by the agent on whichever host runs the VPS.

Enforce both with nftables in the **host** namespace, in Meshly's own table. In nftables a drop is final even if Podman's own (netavark) chains accept the packet. Apply inbound user rules at the Meshly edge (Piko and SSH gateway), where the real client IP is visible.

On Windows hosts, add Hyper-V firewall rules as a second wall that root inside WSL cannot remove.

### Cited Findings
- **nftables evaluation:**
  - Base chains at the same hook run in priority order ("priorities -12, -1, 0, 10 would be consulted exactly in that order").
  - An accept "isn't necessarily final", because later chains at the same hook still run.
  - "drops take immediate effect, with no further rules or chains being evaluated".
  - inet hooks: ingress (Linux 5.10+), prerouting, input, forward, output, postrouting. netdev: ingress.
  - — [nftables wiki: Configuring chains](https://wiki.nftables.org/wiki-nftables/index.php/Configuring_chains) [read]
- **Podman bridge options:**
  - `isolate=true` blocks traffic between networks that also have isolation on.
  - `isolate=strict` blocks traffic "to and from all other bridge networks". The summary I read described strict as the default when the option is given; check this against `podman network create` on the hosts.
  - `--internal` gives no default route and disables forwarding on the bridge.
  - `mode=unmanaged` means "no NAT or port forwarding".
  - `--ipv6` enables dual stack. Networks are IPv4-only unless it is set.
  - — [podman-network-create](https://docs.podman.io/en/latest/markdown/podman-network-create.1.html) [read]
- **Netavark firewall driver:** chosen with `firewall_driver` in containers.conf ("nftables", "none", "firewalld") or the `NETAVARK_FW` variable. If empty, netavark picks one. Fedora 41+ builds default to nftables. There is a known bug where leftover netavark nftables rules break published ports after restarts. — [Fedora change: Netavark nftables default](https://www.fedoraproject.org/wiki/Changes/NetavarkNftablesDefault); [RH bug 2322021](https://bugzilla.redhat.com/show_bug.cgi?id=2322021) [search summary]
- **WSL2:**
  - In the default **NAT mode**, Linux reaches the Windows host at the default-gateway IP (e.g. `172.30.96.1`). Windows apps bound to 0.0.0.0 are reachable from WSL.
  - In **mirrored mode** (Windows 11 22H2+): Windows interfaces are mirrored into Linux, Linux can "Connect to Windows servers ... using the localhost address 127.0.0.1", and the LAN can connect to WSL directly.
  - **Hyper-V firewall** is on by default (Windows 11 22H2+, WSL 2.0.9+). Its rules are managed with `Set-NetFirewallHyperVVMSetting` and `New-NetFirewallHyperVRule` using the WSL VMCreatorId `{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}`.
  - DNS tunneling is on by default, so DNS from WSL is answered through Windows.
  - — [Microsoft Learn: WSL networking](https://learn.microsoft.com/en-us/windows/wsl/networking) [read; updated 2026-06-02]
- **Cloud metadata addresses:**
  - 169.254.169.254 is used by AWS, GCP, Azure, DigitalOcean, OpenStack and Oracle.
  - AWS IPv6 is `fd00:ec2::254`; a SANS diary lists `fd20:ce::254` (conflict, so verify).
  - Alibaba is 100.100.100.200; Tencent is 100.88.222.5; AWS ECS task metadata is 169.254.170.2.
  - Attackers also use IPv4-mapped IPv6 (`::ffff:169.254.169.254`) and decimal/hex encodings.
  - Elastic recommends blocking link-local and metadata destinations with outbound allowlists.
  - — [Elastic SSRF rule](https://www.elastic.co/guide/en/security/current/web-server-cloud-metadata-ssrf-request.html); [SANS ISC diary](https://isc.sans.edu/forums/diary/28070/); [metadata payload gist](https://gist.github.com/jhaddix/78cece26c91c6263653f31ba453e273b) [search summary]
- **Precedents for egress defaults:** Golem is default-deny with an allowlist — [Golem](https://docs.golem.network/docs/providers/configuration/outbound) [earlier notes]. Vercel tells users to keep authentication even behind static IPs — [Vercel](https://vercel.com/docs/networking/static-ips) [read]

### Inferences

**Where to enforce**
- **Host namespace, Meshly's own nftables table** (`table inet meshly`, base chains at priority about -10 on `forward` and `input`):
  - The VPS cannot change it: the rules are outside its namespace, and it has no NET_ADMIN.
  - Because drop is final, Podman/netavark accept rules cannot override it.
  - The agent writes rules atomically (`nft -f`) whenever a VPS starts on a host, from control-plane state. So the firewall "moves" with the VPS just like its disk.
- **Edge (Piko HTTP/TCP, SSH gateway):** apply inbound source-IP rules there. The VPS only sees the agent's bridge IP as the source of proxied connections, so it cannot filter on the real client IP.
- **Overlay:** apply private-network ACLs on the relays in design A, or via Headscale policy or Nebula groups in design B.
- **Windows hosts:** at install time, add Hyper-V firewall outbound rules for the WSL VM that block the volunteer's LAN ranges. This is the backstop if a VPS escapes to WSL root. That outbound Hyper-V rules filter by remote address is assumed here and must be tested.

**Guardrails (all VPSs, users cannot change them)**
- **Drop new outbound connections to:**
  - IPv4: 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10 (CGNAT, and covers Alibaba/Tencent metadata), 127.0.0.0/8, 169.254.0.0/16 (link-local and most metadata), 172.16.0.0/12, 192.0.0.0/24, 192.168.0.0/16 (home routers' admin pages), 198.18.0.0/15, 224.0.0.0/4 (multicast, incl. SSDP/UPnP 239.255.255.250 and mDNS), 240.0.0.0/4.
  - **168.63.129.16** (Azure WireServer, not covered by any range above; not re-verified this session).
  - IPv6: fc00::/7 (covers fd00:ec2::254), fe80::/10, ff00::/8, ::ffff:0:0/96.
  - Exempt the VPS's own overlay prefix on the overlay interface.
- **Drop VPS → host** in the `input` chain:
  - First accept established and related replies; Piko and SSH replies need this.
  - Accept udp/tcp 53 to the bridge gateway (aardvark-dns, Podman's DNS).
  - Drop everything else. That covers the agent's local API, WSL services, and in mirrored mode the Windows host's own addresses.
- **Drop VPS → other VPS bridges** on the same host (Podman `isolate`). Same-org traffic uses the overlay.
- **Block TCP 25** on the direct path. Leave 465 and 587 open; they are authenticated submission. Allow 25 only on a static-egress IP after review, with reverse DNS (PTR) set, like AWS's form.
- **Rate and size limits** (values are starting guesses):
  - New connections per VPS (nftables meter), e.g. 50/s, burst 200.
  - Concurrent connections (`ct count`), e.g. 4,000.
  - Distinct destination IPs per minute, to catch scanning.
  - Per-VPS bandwidth shaping on the veth (tc), e.g. at most 50% of the host's measured upload, to protect the volunteer's own internet.
- **Flow accounting** from conntrack per VPS, to detect scans, SYN floods and UDP floods, with a kill switch that cuts egress.
  - In direct mode the logs also let Meshly show which tenant, not the volunteer, did something.
- **IPv6:** keep VPS bridges IPv4-only (Podman's default without `--ipv6`). This keeps the volunteer's IPv6 /64 out of the VPS's identity and avoids a second set of rules. Carry IPv6 in the tunnel if needed.

**User "security groups" (like EC2)**
- **Model:** rule sets attached to VPSs.
  - **Inbound:** protocol, port, source CIDR or "same group / same org", enforced at the edge and on the overlay.
  - **Outbound:** destination CIDR or port, allow or deny, enforced in host nftables and on the gateway.
- **Defaults**, modelled on EC2's default security group (allow inbound from the same group, allow all outbound; recalled, not re-verified this session):
  - **Inbound public:** nothing, except services the user explicitly exposes through Piko or SSH.
  - **Inbound private:** allow from VPSs and apps in the same project or org.
  - **Outbound:** allow all internet, minus the guardrails.
  - Offer an "egress allowlist mode" (Golem-style) for compliance-minded or free tiers.
- Store rules as data. The agent turns them into one nftables set per VPS, keyed by the VPS's bridge IP or veth name, and reloads them atomically. Nothing depends on the host, so the rules follow the VPS.

### Gaps
- Not verified: whether Hyper-V firewall *outbound* rules with remote-address filters work for WSL in both NAT and mirrored modes; how mirrored mode handles a container's traffic to the host's own LAN IP. Both need a lab test on a Meshly laptop.
- Not checked: the exact default capability set of Meshly's VPS containers (assumed: no NET_ADMIN) and whether any VPS images need NET_ADMIN, for example users running their own WireGuard.
- Podman `isolate` default behaviour and any problems with netavark's nftables tables running next to a separate `meshly` table on kernel 6.18 under WSL are not verified.
- The Azure WireServer address and EC2 default security-group behaviour are from memory, not re-fetched.

---

## 5. Ranked recommendations for Meshly, with monthly costs at 10, 100 and 1,000 VPSs

### Takeaway
1. **Now:** ship the guardrail firewall and volunteer-LAN protection. Cost $0, about 1-2 weeks.
2. **Next:** user security groups.
3. **Then:** a hub-and-spoke WireGuard private network with fixed IPs and names. Its relays double as **opt-in static-egress gateways**, sold at about $4-6 per IP, with forced gateway egress for free or unverified tenants.
4. Run gateways and relays on **flat-rate hosts, not AWS**. The same traffic costs about 10× less: about $230-530 vs about $4,600/month at 1,000 VPSs if everything went through a gateway.
5. Per-VPS public IPs (inbound and outbound) and a NAT-traversing mesh come last.

### Cited Findings
- Market prices that anchor what Meshly can charge:
  - Fly.io $3.60/IPv4/month — [Fly](https://docs.fly.io/networking/egress-ips) [read]
  - Render $100/month per set of 3 dedicated IPs — [Render](https://render.com/docs/dedicated-ips) [read; price from search summary]
  - Vercel $100/month per project, shared — [Vercel](https://vercel.com/docs/networking/static-ips) [read]
  - QuotaGuard $19-219/month for 10 GB-1 TB — [QuotaGuard](https://www.quotaguard.com/pricing) [read]
- Unit costs used:
  - AWS IPv4 $3.65/month — [AWS](https://aws.amazon.com/blogs/aws/new-aws-public-ipv4-address-charge-public-ip-insights)
  - AWS egress $0.11/GB (UAE) — [AWS](https://aws.amazon.com/ec2/pricing/on-demand/) [earlier notes]
  - Akamai $0.005/GB — [Akamai](https://techdocs.akamai.com/cloud-computing/docs/network-transfer-usage-and-costs)
  - DigitalOcean/Vultr $0.01/GB — [DO](https://docs.digitalocean.com/products/billing/bandwidth); [Vultr](https://docs.vultr.com/support/platform/billing/what-is-the-bandwidth-overage-rate)
  - Hetzner Singapore $8.49/TB; Hetzner IPv4 €0.50 — [Hetzner SG](https://www.hetzner.com/cloud-singapore/); [Hetzner IPv4](https://docs.hetzner.com/general/infrastructure-and-availability/ipv4-pricing) [search summaries]
- Design facts the plan depends on: nftables drop is final — [nftables wiki](https://wiki.nftables.org/wiki-nftables/index.php/Configuring_chains) [read]; WireGuard interface moves between namespaces and roams — [WireGuard netns](https://www.wireguard.com/netns/); [WireGuard](https://www.wireguard.com/) [read]

### Inferences

**Assumptions**
- 50 GB internet traffic and 10 GB private traffic per VPS per month.
- 2 gateway/relay VMs at small scale, 4-6 at 1,000 VPSs, at $10-25 each (unverified).
- Flat-rate transfer $5-10/TB.
- Org counts 3 / 20 / 150.
- Costs are infrastructure only. Engineering effort is in brackets: S about 1-2 weeks, M about 3-5 weeks, L about 6+ weeks.

| Rank | Recommendation | Value | Effort | 10 VPS | 100 VPS | 1,000 VPS |
|---|---|---|---|---|---|---|
| 1 | **Guardrails** (see below) | Very high: protects volunteers legally and technically; stops spam/scan abuse | S | $0 | $0 | $0 |
| 2 | **User security groups**: inbound at Piko/SSH edge, outbound in host nftables; rules stored centrally and follow the VPS | High (EC2 parity) | M | $0 | $0 | $0 |
| 3 | **Private network v1**: hub-and-spoke WireGuard; interface built in host namespace and moved into the VPS; fixed overlay IPv4/IPv6 + `*.meshly.internal` names; key rotated per placement; 2 relays (1 in Pakistan or UAE) | High (VPS↔VPS/app without public exposure; IPs that never change) | M | ~$20-50 | ~$20-50 | ~$50-160 (on AWS the transfer alone would be ~$1,100) |
| 4 | **Opt-in static egress** on the same gateways: shared pool (≤64 VPS per IPv4), per-org dedicated IPv4 add-on at ~$4-6/IP, fail-closed, 2 gateways per region with a floating IP | High for allowlist users (Atlas, RDS, payment APIs); stable identity across moves | M (on top of 3) | +$0-10 | +$0-25 | +$50-115 at 20% opt-in (10 TB); +$230-530 if all VPSs use it (50 TB). AWS: ~$1,126 / ~$4,600. Per-org IPs: +$1-7 / +$6-37 / +$45-275 |
| 5 | **Forced gateway egress for free/unverified tenants and flagged VPSs**, plus an abuse desk (complaint-email intake, NAT logs about 90 days, cut-egress button) | High: takes abuse off volunteers' home IPs and makes Meshly useless as a residential proxy | S once 4 exists | ~$0.25-0.50 per routed VPS-month at 50 GB | same | same |
| 6 | **Email policy**: 25 blocked everywhere by default; 465/587 to SES, Postmark etc.; 25 only on reviewed static IPs with PTR | Medium-high | S | $0 | $0 | $0 |
| 7 | **Per-VPS public IPv4, inbound and outbound** ("Elastic IP" via 1:1 NAT on gateway), KYC required | Medium: non-HTTP inbound such as SMTP-in, UDP, games | M-L | ~$6-37 IPs + transfer | ~$60-365 + transfer | ~$600-3,650 IPs + ~$230-530 transfer (AWS: ~$8,250 total) |
| 8 | **Mesh v2**: Headscale + tailscaled, or Nebula, per VPS, with NAT traversal and self-hosted DERP/relays | Medium: lower VPS↔VPS latency when direct paths work | L | ~$10-25 | ~$10-25 | ~$20-60 (1-5 TB relayed; AWS $110-550) |

**Rank 1 guardrails in full:** host-namespace nftables `meshly` table that drops VPS traffic to RFC 1918, CGNAT, link-local, metadata, multicast and the host; blocks TCP 25; per-VPS connection-rate and bandwidth caps; conntrack flow logs and a kill switch; Hyper-V firewall LAN block on Windows hosts; VPS bridges kept IPv4-only.

**Sequencing notes**
- Items 3 and 4 share one tunnel and one gateway fleet. Build the agent's "WireGuard interface into the VPS namespace" path once, with two AllowedIPs profiles: private-only, or private plus default route.
- First gateway region: **UAE**, given the 60 ms RTT, the shortest measured path. Use a flat-rate provider there if one is found (gap); otherwise AWS me-central-1 only for low-volume per-org IPs.
- Add a **Karachi/Lahore relay** for private traffic and for users who need a Pakistani IP.
- Keep Mumbai and Singapore as cheap flat-rate options (Akamai, DO, Vultr, OVH, Hetzner SG) once measured RTTs from hosts justify them.
- Don't do the "IP-change webhook that updates Atlas/RDS allowlists automatically" workaround. It is fragile, and under CGNAT it opens the allowlist to strangers.
- Price static IPs above cost but far below Render and Vercel. Pricing like Fly ($3.60) to $6 is competitive. The bigger selling point is an IP that survives machine moves, which home hosting otherwise can't offer.
- Before rank 4-5 goes live:
  - Get legal advice on PTA VPN/IP registration for tunnels from Pakistani homes to foreign gateways.
  - Add a UDP-blocked fallback (WireGuard over WebSocket on 443).

### Gaps
- All gateway and relay VM prices, flat-rate UAE options, IPv4 lease prices, Headscale scale limits, and Pakistani ISP NAT, CGNAT and port-25 behaviour are unverified (see §1-§4 gaps). The cost table is an order-of-magnitude guide and needs real quotes.
- Traffic per VPS (50 GB internet, 10 GB private) is assumed. Agent flow accounting (rank 1) will give real numbers to redo the table.
- Regulatory exposure (PTA VPN rules, PECA liability for volunteers) was not researched and could change the ranking: forced gateway egress may be legally safer or riskier for volunteers.
