# 0043. A VPS's own place on the network: a private address, a fixed way out and a public address, through Meshly's gateways

Status: Accepted · 2026-12-11 · Builds on [0020](0020-vps-first-version.md), [0036](0036-vps-links-and-domains.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (phase 4: items 18, 16, 17 and 10)

## Problem

A VPS runs on someone's laptop or server, behind that home's router. So:

- **Its traffic leaves from the home's address.** The address changes when the VPS moves, so it can't go on a bank's or a database's allow-list. Websites see a home address, and some block those. A complaint about what a stranger's VPS did goes to the volunteer's internet company, with the volunteer's name on the line.
- **Two VPSs of one owner can't talk to each other.** Each is behind a different router, with no open ports. A website on one can't reach its database on the other.
- **Nothing can reach a VPS from the internet** except through its links ([0036](0036-vps-links-and-domains.md)), which carry websites only. There is no UDP, no raw TCP port and no address of its own.

EC2 has a private network (a VPC), fixed public addresses (Elastic IPs) and a NAT gateway with one fixed outgoing address. People expect the same.

## Options

1. **Keep each VPS on its machine's network** (what we had). Nothing to build, and every problem above stays.
2. **A mesh between machines** (Tailscale-style: WireGuard between machines, holes punched through routers). No traffic through Meshly, but punching fails behind carrier-grade NAT, which many Pakistani homes have, so relays are needed anyway. A mesh still gives no fixed outgoing address and no public address. Turned down for now; it stays on the later list.
3. **A hosted network** (Tailscale, NetBird, ZeroTier). Another company's accounts and prices for every VPS, and the exits for a fixed address would still be our own servers. Turned down.
4. **Hub and spoke: WireGuard tunnels from each VPS to servers Meshly rents (gateways)** (chosen). Each VPS makes one outgoing UDP connection, which gets through any router. The gateway joins a network's VPSs, sends their internet traffic out from its own address, and holds public addresses that it maps one-to-one to VPSs.

Kernel WireGuard with `wg` (wireguard-tools), or WireGuard in Go inside the agent? Linux has had WireGuard since 5.6, and WSL2's kernel has it as a module (checked: `CONFIG_WIREGUARD=m`, and `ip link add type wireguard` works). The tools are one small package. WireGuard in Go would avoid the package, but costs CPU on laptops and a network stack to look after. We chose the kernel.

## Decision

**Gateways.** A gateway is a Linux server that Meshly rents, running `meshly-gateway` (`cmd/gateway`, `internal/gateway`).

- **Install:** the platform admin adds it in **Admin → Gateways**, which gives a one-line install command with its token: `install-gateway.sh`, served by the control plane.
- **Sync:** it asks the control plane what to do with a long poll, `POST /gateway/v1/sync` with its token. The token is stored hashed. The poll reports its WireGuard public key, the addresses on its internet-facing interface, and the last handshake and bytes of each tunnel.
- **What it applies:**
  - a WireGuard interface `mgw0`: 100.64.0.1/10, MTU 1380, UDP 51820;
  - one peer per VPS, allowed only its own /32, so a VPS can't send from another's address;
  - an nftables table `inet meshly_gw`, written whole each time;
  - the public addresses it holds, on its internet-facing interface.
- **Its key and state:** its private key is made on it and never leaves it. Everything else comes from the control plane, so a new gateway is ready in minutes.
- **Self-repair:** if its interface or its table disappears, it applies everything again at once. It applies again every 10 minutes regardless.

**Addresses.** Private addresses come from 100.64.0.0/10, the shared address space of RFC 6598, which home networks don't use.

- **Networks:** each network is a /22, about a thousand VPSs. There is one network per organization, and one per person in the community cloud: 4,096 networks in all. The first /22 belongs to the gateways.
- **For life:** a VPS keeps its address for life. That holds across moves, stops, and turning its network off and on.
- **History:** `vps_address_history` records who had each private or public address, and when.

**The tunnel on the machine** (`internal/agent/vpsnet.go`):

- **Key:** each placement (generation) of a VPS gets its own WireGuard key. It is made on the machine and kept in `<state>/vps/<id>/wg-<gen>.key` (mode 0600), and only its public half is reported (`wg_key`).
- **Fencing:** the gateway lists a VPS only with the key of its current generation. A machine the VPS has moved away from can't use its address, even while it still runs an old copy.
- **Setting it up:** the interface is made in the machine's own network namespace, so its UDP socket uses the machine's internet. It is then moved into the VPS's namespace as `meshly0`, with the VPS's address. 100.64.0.0/10 goes through it. With egress, the default route goes through it too.
- **Keepalive:** a keepalive every 25 s holds the home router's mapping.
- **Capability:** a machine lists `net` in `vps_can` when `wg` is installed and its kernel makes WireGuard interfaces (checked every 10 minutes). VPSs on the network are placed on such machines first.

**Fail closed.** The agent's guardrails put the bridge of every egress VPS in an `egress` set. Nothing from it leaves the machine except DNS to Podman's resolver and the tunnel itself; the tunnel's UDP is sent by the machine, not from the bridge. With the tunnel down, an egress VPS has no internet. It never falls back to the home's address.

**What the gateway lets through:**

- VPSs of one network reach each other. Nothing crosses between networks.
- An egress VPS reaches the internet, but never a private, shared, link-local or multicast address, and never port 25.
- Each new outgoing connection is logged (prefix `meshly-out:`, at most 200 a second). The installer keeps the journal for 90 days, up to 2 GB.
- Traffic leaves from the gateway's own address, or from the VPS's public address when it has one. That mapping is one-to-one: every port, TCP, UDP and ping, both ways. It also works from one VPS to another's public address.
- VPSs can't reach the gateway itself, except to ping it. Nothing on the gateway answers on the public addresses it holds for VPSs.
- TCP segment sizes are clamped to the path's MTU.

**What owners choose**, on the VPS's **Network** tab:

- *Off*.
- *Private network*: it reaches its owner's other VPSs.
- *Private network and Meshly's internet* (egress): websites see one fixed address, wherever it runs.
- **A public address of its own:** at most one per VPS and two per person. Taking one turns on egress. The VPS keeps it when it moves, until its owner gives it back or the admin takes it back.
- **Inside the VPS:** `/run/meshly/metadata.json` gains `network`: its address, its network, its gateway, its outgoing and public addresses, and its peers.

**`VPS_EGRESS`** on the control plane (`-vps-egress`) says whose traffic must go through a gateway once one runs:

- `optin` (the default): only VPSs whose owner chose it.
- `community`: every community VPS, so a stranger's VPS never uses a volunteer's home address.
- `all`: every VPS.

A forced VPS joins the network by itself, and its owner can't turn egress off.

**Admin → Gateways:**

- **Gateways:** add one, get its install command, make a new token, remove one. Removing a gateway moves its networks to another (private addresses stay) and takes back the public addresses it held.
- **Public addresses:** add and remove the addresses bought for a gateway.
- **Translated addresses:** where the provider translates them (AWS Elastic IPs), each address also has its local form, which goes on the interface. `translated` in the gateway's state keeps one VPS able to reach another's public address there.
- **Who had an address:** a lookup that answers an abuse report from the address history. For the gateway's own shared address, it points to the connection log first.

**UDP** (item 10) reaches a VPS through its public address. Links stay websites only.

## Why

- **It works behind any router.** Each VPS only makes an outgoing UDP connection: nothing opens on the volunteer's network, and carrier-grade NAT doesn't matter.
- **Volunteers are protected.** With `community`, the internet never sees a volunteer's home address from a stranger's VPS. Complaints come to Meshly, which can answer them: the gateway's connection log names a private address, and the history names the VPS and its owner.
- **Addresses follow the VPS,** private and public alike, as an Elastic IP does on EC2. Fly.io's private addresses, by contrast, change when a machine moves.
- **It is small.** Machines need only kernel WireGuard and the nftables they already use. A gateway is one Go program that keeps no state of its own.

Checked: `TestVPSNetReal` builds a machine, a gateway and "the internet" in network namespaces of its own. It sends real traffic through tunnels made the agent's way and a gateway that applies the real rules. It shows:

- same-network VPSs reach each other, and other networks are out of reach;
- a private-only VPS can't get out, even when its tunnel is pointed at the internet;
- egress leaves from the gateway's address, and a public address works both ways;
- port 25 stays shut;
- a tunnel turned off goes away.

The control plane's flow is `TestGateways`, `TestGatewayForcedEgress` and `TestNetAddresses`. The ruleset is checked against the kernel with `nft -c`. Not yet checked: real home connections in Pakistan to a real gateway (see below).

## What it costs

- **Meshly pays for gateways and their traffic.** Every byte of an egress VPS crosses the gateway on its way in and on its way out. The research's estimate is about $20-50 a month at a small scale and a few hundred at 1,000 VPSs on hosts with flat-rate traffic, and about ten times that on AWS. So production gateways belong on a flat-rate host, not AWS.
- **Delay:** every connection of an egress VPS adds the trip to the gateway: about 60 ms to the UAE on the team's one measurement.
- **A gateway is one point of failure for its networks.** While it is down, their VPSs lose their private network, and egress VPSs lose the internet (fail closed). There is no automatic switch to a second gateway yet.
- **DNS lookups still go through the machine.** An egress VPS asks Podman's resolver on its machine, which asks the machine's own DNS. Its traffic goes through the gateway, but the names it looks up are seen at home.
- **Smaller packets:** the tunnel's MTU is 1380.
- **Public addresses are bought one by one** and are scarce, hence two per person.
- **Machines need wireguard-tools.**
  - The desktop app's installer and `meshly join` add it.
  - A laptop set up before gets it in the background the next time its agent starts.
  - Other servers need `apt install wireguard-tools`.
  - Until then their VPSs can't join, and the page says why.

**Before strangers use it:**

- **WireGuard from Pakistani homes is unmeasured.** Networks there may slow or block it, being UDP. Measure first: a week of tests from several internet companies to the candidate gateway sites.
- **The PTA question is open.** Whether Pakistan's regulator treats a tunnel from a home to a foreign gateway as a VPN that must be registered needs a lawyer.

## What isn't built

- **More gateways:** two gateways per region, with a VPS switching to the other when one is down. Today a network moves only when its gateway is removed.
- **Getting through blocks:** a fallback that wraps WireGuard in ordinary HTTPS on port 443, where UDP is blocked or slowed.
- **Names and DNS:** names on the private network (`db.<project>.meshly.internal`), and DNS through the gateway.
- **IPv6:** none, for now.
- **Firewall:** a firewall for a VPS's public address. Its owner uses one inside it (ufw) meanwhile.
- **Traffic accounting:** counting each VPS's traffic for billing or limits. The gateway already reports bytes per tunnel.
- **Wider networks:** apps on the private network (only VPSs are on it), and an organization's own gateway.
- **Abuse handling:** a published abuse contact, intake of complaint emails, and a cut-off button. Stopping the VPS or taking back its address does that job meanwhile.
