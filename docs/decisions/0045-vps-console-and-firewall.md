# 0045. A VPS console like a cloud's: one place for everything, a firewall, delete protection and moving an address

Status: Accepted · 2026-12-18 · Builds on [0044](0044-vps-network-through-gateways.md), [0036](0036-vps-links-and-domains.md) · Research: [Making Meshly VPS work like EC2](../../reports/Making%20Meshly%20VPS%20work%20like%20EC2.md) (E5 security groups; "around the box")

## Problem

After [0044](0044-vps-network-through-gateways.md), a VPS can have a private address and a public address of its own. The first testers found the pages hard to use next to a cloud console such as AWS's:

- **The list** showed name, status, size and machine. It didn't show a VPS's addresses, whether it was healthy, or a way to act on it without opening it.
- **Its page** opened on the terminal. Its addresses, size, machine, boot mode and host key were spread over five tabs. "How do I log in?" had a tab of its own, and nothing about the public address.
- **A public address was open on every port.** The only advice was "turn on ufw inside it". A cloud has a security group: rules, kept outside the server, of what may come in.
- **Nothing stopped a delete** but typing the name. A cloud has termination protection.
- **A public address couldn't move.** To hand it to a new server, its owner had to give it back and hope to get the same one. A cloud's Elastic IP moves between servers.

## Options

For the firewall:

1. **Leave it to the VPS** (ufw, nftables inside it). Nothing to build, but every owner must get it right, and a mistake shows only after an attack. The rules also aren't visible on its page. Turned down as the only answer; it stays possible on top.
2. **Rules on its machine** (the agent's nftables for the VPS's network). Public traffic comes through the gateway and its tunnel, so the machine could filter after the tunnel. But that traffic would already have crossed the volunteer's home internet, and a VPS on a forced-egress platform has no other way in. Turned down.
3. **Rules on its gateway** (chosen). Traffic to a public address arrives at the gateway first. Dropping it there costs nothing downstream, works the same wherever the VPS moves, and is where the address itself lives.

For what the firewall covers: AWS's security groups also filter traffic between servers in a VPC. Here each private network belongs to one owner ([0044](0044-vps-network-through-gateways.md)), so filtering it would only stop an owner's own VPSs from talking to each other. The firewall covers the **public address** only.

## Decision

**The firewall** (`internal/cp/vpsfirewall.go`, `internal/gateway/rules.go`):

- A VPS has a firewall, **off** by default, so nothing changes for VPSs that have addresses already.
- **Off:** everything sent to its public address reaches it, as before.
- **On:** only what a rule lets in. Everything else is dropped at the gateway. Answers to the VPS's own connections still get in (connection tracking). Its owner's other VPSs reach it over the private network whatever the rules say.
- **A rule** is `{proto, ports, from, note}`:
  - `proto`: `tcp`, `udp` or `icmp` (ping);
  - `ports`: one port or a range, tcp and udp only;
  - `from`: an IPv4 address or CIDR range, or anywhere;
  - `note`: the owner's words, which never reach the gateway.
- **Limits:** at most 50 rules. On with no rules means nothing gets in.
- **Checking:** the API checks every rule strictly and refuses the whole set if one is bad. The gateway checks each rule again (`FirewallRule.Match`) before writing it into nftables, and leaves out one that isn't valid, so it lets in less, never more. A rule's text never reaches nftables except as numbers and a parsed address range.
- **At the gateway:** the forward chain's `oifname mgw0 ct status dnat accept` became a verdict map, `ip daddr vmap { ADDR : accept, ADDR : jump wall_ADDR }`. A VPS without a firewall maps to `accept`. One with a firewall jumps to its own chain of `accept` rules; what falls through meets the chain's `drop` policy. The lookup costs the same for one VPS or a thousand.
- **What it doesn't affect:** the terminal, `meshly ssh` and links ([0036](0036-vps-links-and-domains.md)) come through Meshly, not the public address, so a firewall never shuts its owner out.

**Delete protection:** a switch on its Security tab. While it is on, `DELETE /api/v1/vps/{name}` answers 409, and the page explains why. Stop, reboot and move still work.

**Moving a public address:** `POST /api/v1/vps/{name}/public-ip/move {"to": OTHER}` gives the address to another VPS of the same owner, on the same gateway, that has none. The other VPS joins its network if it wasn't on it, and its traffic goes through the gateway. Who had the address, and when, is kept as for any address ([0044](0044-vps-network-through-gateways.md)). The firewall stays with each VPS: the new holder's own rules apply from then on.

**The pages** (`web/src/pages/vps.tsx`, `vps-console.tsx`):

- **The list:**
  - columns: name, state, status checks, private and public address (each with a copy button), machine;
  - a warning icon on a public address whose firewall is off;
  - a search over name, ID, address and machine;
  - filters: all, running, stopped, needs a look;
  - a row menu: Connect, start, stop, reboot.
- **Status checks**, worked out from what is known already:
  - machine check: its machine is online;
  - VPS check: it runs, can be reached, and no systemd service failed.
- **Its page:**
  - **Connect**, a **VPS state** menu (start, stop, reboot, delete) and an **Actions** menu at the top;
  - tabs: Details (the default: every fact about it, with its status checks), Terminal, Monitoring, Networking (its network, public address and links), Security (firewall, who can log in, delete protection), Storage (its disk and snapshots), Activity and Settings;
  - links to old tab names still work.
- **The Connect window:** the browser terminal, `meshly ssh`, an SSH client through Meshly, the public address and the private network.
  - For the last two, it gives commands to set up an SSH server inside, with the owner's keys for root. They are run once, in its terminal: Meshly doesn't change files inside a VPS.
  - It says whether its firewall lets SSH in.
- **The API:**
  - the list and the page give each VPS's `id`, `private_ip`, `public_ip`, `firewall_on` and `delete_protection`;
  - the page also gives `firewall` and the owner's `authorized_keys`.

## Consequences

- **A forgotten SSH rule** shuts out `ssh root@ADDRESS`, but never the terminal or `meshly ssh`.
- **Changing rules doesn't cut open connections.** Connection tracking keeps them until they end. New ones follow the new rules within a few seconds (the gateway's long poll).
- **Moving an address doesn't take its firewall along.** Its activity says so, and the move asks first.
- **Not done yet:**
  - firewall rules chosen when a VPS is made;
  - rules shared by several VPSs (a named group);
  - IPv6;
  - outbound rules;
  - a "my address" button for `from`.
