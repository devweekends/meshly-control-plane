# 0071. Shared doors instead of an address each: ports of the gateway's address, and an SSH door

Status: Proposed · 2027-01-01 · Builds on [0036](0036-vps-links-and-domains.md) (links), [0044](0044-vps-network-through-gateways.md) (gateways, public addresses) and [0045](0045-vps-console-and-firewall.md) (firewall) · Research: "Tailscale and Instabox for VPS addresses" (2027-01-01) · Code: `internal/cp/vpsforwards.go`, `internal/cp/sshdoor.go`, `pkg/gateway/rules.go`, `pkg/proto/gateway.go`

## Problem

Under 0044, a VPS that the internet must reach gets a public address of its own, one to one. On AWS each Elastic IP needs a private address slot on the gateway's network card, and small instances have few: a t3.micro can give one VPS an address, a t3.large eleven. So every few addresses the gateway needs a bigger instance, AWS allows 5 Elastic IPs per region at first, and each address costs $3.65 a month whether used or not. A thousand VPSs would need a thousand addresses.

Nobody else does it this way. Tailscale's Funnel, InstaBox, Fly.io, Railway and "NAT VPS" hosts give machines no address of their own: a few shared addresses, and a door that reads a name or a port number and finds the machine. Meshly's links already work like that for websites. What was missing is everything that isn't a website: SSH from a plain client, databases, game servers.

## Options

1. **Keep an address each, and grow the gateway.** Simple, and a real "like EC2" address, but it costs a bigger server and $3.65 per VPS, and runs into AWS's quota.
2. **Many addresses on one slot (AWS prefix delegation, a /28 per slot).** Maybe 16 addresses per slot, untested. It stops the resizing, not the cost per address.
3. **Shared doors (chosen):**
   - **ports of the gateway's own address:** door:20417 leads to the VPS's port 5432;
   - **an SSH door:** `ssh -J door root@myvps`;
   - links for websites, as now.
4. **IPv6, an address each for free.** Only about a fifth of Pakistan can reach IPv6 (PTCL about 0.3%), so it can be an extra, never the answer.

## Decision

**Ports of the gateway's shared address.**

- **Opening one:** on its Networking tab, the owner opens one of the VPS's ports (TCP or UDP), and Meshly picks a free port of the gateway's address, 20000-32767. `POST /api/v1/vps/{name}/forwards {to_port, proto, note}`; `DELETE /api/v1/vps/{name}/forwards/{proto}/{port}`.
- **Meshly picks, never the owner:** on shared addresses elsewhere, letting people pick meant taking each other's.
- **Limits:** at most 5 per VPS and 10 per person; never TCP 25; a community VPS needs credits. A closed port is given again only after 30 days, so the next VPS doesn't get the last one's visitors. Its row stays for that.
- **Answers go back the way they came:** opening a port turns on egress for the VPS (all its traffic through the gateway), as a public address does, and it can't be turned off while a port is open. So the VPS sees its visitors' real addresses, and its firewall (0045) decides what gets in.
- **On the gateway:** `GatewayState.Forwards`. Its table gains a set and a map per protocol: what comes to the gateway's own address (`fib daddr type local`, never an address it holds for a VPS) on a forwarded port is translated to the VPS's address and port. The forward chain's inbound map includes such VPSs, through their firewall's chain. A gateway too old to know `forwards` ignores it.
- **History:** `vps_address_history` keeps `door:port/proto` (kind `forward`), so an abuse report about a port finds the VPS that had it.
- **When a port closes by itself:** when the VPS is deleted, when its gateway is removed, and when its network moves to another gateway.

**The SSH door** (`-ssh-door :2222`, env `SSH_DOOR`; `SSH_DOOR_HOST` is what people type).

- **How it works:** a jump host in the control plane. The person's ssh logs in with one of the keys on their Meshly account, which says who they are, and asks for `myvps:22`. The door checks they may reach that VPS, and joins the connection to the VPS's SSH server over its machine's agent tunnel, as `meshly ssh` does.
- **End to end:** the session inside runs between the person's ssh and the VPS. The door can't read it, and the VPS checks the key again.
- **Limits:** only port 22, at most 8 connections at once from one address. A plain login to the door says how to use it.
- **Its host key comes from `SECRETS_KEY`,** so it is the same at every start, with no file to keep.
- **On the page:** each session shows on the VPS's page, with where it came from.

**No more public addresses of their own by default.** `-vps-public-ips` (env `VPS_PUBLIC_IPS`) is how many one person may hold; its default is now 0. Addresses already given stay until given back. The Networking tab hides the public-address card when none are offered, and the Connect window's "From anywhere" shows the SSH door.

## What it gives

- **Cost:** one address serves about 12,000 forwarded ports per protocol, and any number of SSH and website visitors. The gateway never needs a bigger server for addresses, and Meshly pays for one address instead of one per VPS.
- **Plain ssh, scp, sftp and VS Code's Remote-SSH work from anywhere** with a three-line ssh config and no Meshly CLI.
- **Nothing changes on volunteers' machines:** the agent already carries SSH streams and WireGuard.

## What it costs

- **Not "an address of its own":** port numbers are odd (door:20417, not :5432), and a program that needs a fixed well-known port, or mail, can't have one. A paid dedicated address can come back later for those (`VPS_PUBLIC_IPS` above 0), ideally from a host that routes a block of addresses to one server.
- **The gateway's address is everyone's,** for the way out and the ports in. Abuse on one VPS's port can harm the address's reputation for all, hence the limits and the history.
- **The SSH door runs in the control plane:** SSH traffic crosses the main server, like `meshly ssh` and the browser terminal already do. Its name must be DNS only (Cloudflare's proxy doesn't carry SSH), and its port open in the main server's firewall.
- **More AWS traffic:** a VPS with a port open sends all its traffic through the gateway.
- **Ports to another VPS's door from inside the gateway's network** (hairpin) aren't translated. VPSs reach each other on the private network instead.
- **Not tested on a live gateway yet.** nftables accepted the rules (`nft -c`, as root), and the control plane's tests cover the rest.

## Update (2027-01-01): forwards are off until an operator turns them on

The first release showed **Ports from the internet** as soon as a gateway ran. On the live site the gateway's firewall didn't let 20000-32767 in yet, so a port opened there would look open and never be reached. Now:

- **`VPS_FORWARDS=on`** (flag `-vps-forwards`) turns forwards on. Without it, opening a port is refused with a plain message, the card is hidden, and ports already open can still be closed.
- **The firewall counts for forwarded ports too:** its page no longer says "it has no public address, these rules don't count" for a VPS whose ports are open on the shared address, because the gateway does check those visits against its rules.
- **The dashboard stops offering "a public address"** where none is given out, and explains the three network choices with a small picture of each.
