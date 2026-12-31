# 0064. A fixed outgoing address for sandboxes: the gateway makes their connections

Status: Accepted · 2026-12-30 · Builds on [0044](0044-vps-network-through-gateways.md) (gateways, private networks, egress), [0046](0046-agent-sandboxes.md) (agent sandboxes), [0049](0049-sandbox-internet.md) (a sandbox's internet) and [0063](0063-sandbox-api-keys.md) (API keys) · Research: `reports/Sandbox billing and missing features.md` · Code: `internal/gateway/proxy.go`, `gateway.go`; `internal/agent/sandboxegress.go`, `sandboxnet.go`, `sandboxes.go`; `internal/cp/sandboxegress.go`, `sandboxes.go`, `labs.go`, `gateways.go`; `web/src/pages/sandboxes.tsx`; `sdk/labs-js/src/sandbox.ts`, `sdk/labs-js/mcp/server.ts`; `sdk/python/meshly/_sandboxes.py`, `_aio.py`

## Problem

A sandbox with the internet (0049) reaches websites from its machine: a volunteer's home, an office, a rented server. Two things go wrong with that.

1. **Websites see the machine's address.** Many APIs a business uses let in only addresses they were told about: a bank's, a customer's database, a company's own servers behind a firewall. A sandbox that runs on whichever machine has room comes from a different address each time, so it can't be put on such a list.
2. **The machine's owner carries what sandboxes do.** A website that a sandbox annoys blocks, or complains about, the home or office connection it came from. On machines we trust this is rare; for strangers' code on volunteers' machines it isn't.

Every seller of agent sandboxes we looked at offers a fixed address for the first reason (E2B, Daytona, Modal, Vercel and others, often as a paid extra). We already rent one: the gateway VPSs leave from (0044).

## Options

**How a sandbox's traffic reaches the gateway:**

1. **WireGuard on the machine**, in the sandbox's network namespace, with its traffic marked and routed to the gateway (as VPSs' egress works). The filter's rule "a sandbox has no route out" (0049) would end: its packets would leave the machine, and every check the filter makes would have to be made again on the gateway, packet by packet. A WireGuard peer per sandbox on the gateway, and keys to hand out and take back.
2. **The filter asks the gateway** (chosen). The filter already makes every connection a sandbox has (0049), by name, after its checks. With a fixed address, instead of dialing the website, it opens a TLS connection to the gateway and asks it, with HTTP `CONNECT name:port`, to make the connection. The sandbox still has no route out; nothing changes inside it; the filter's limits, its list of websites and API keys (0063) work as before.

**How the gateway knows who asks:**

1. **One key per machine.** Simple, but the gateway couldn't tell sandboxes apart: no log of which made a connection, no share each.
2. **A token per sandbox** (chosen), made when the sandbox is, ended with it. The gateway gets only its hash.

**Which address:** one per sandbox would need many addresses, which cost money each (0044). One per owner: the address of the gateway their private network is on, the same as their VPSs' (chosen).

## Decision

**Asking for one:** `POST /sandbox/v1/sandboxes` with `"fixed_address": true`. Its view says where websites see it come from: `"outgoing_address": "203.0.113.7"` (the gateway's `egress_ip`).

- With no gateway running: 409 `not_supported`, field `fixed_address`.
- It goes only to a machine whose filter can send its connections to a gateway (`machines.sandbox_egress`, which the agent says when it gives sandboxes the internet and is up to date): 503 `no_capacity` otherwise, saying so.
- Made without an internet list, it has no internet until its code sets one (`POST …/internet`), which then leaves from the gateway too. It lands on a machine that can do that.
- `GET /sandbox/v1/info` says `fixed_address` (a gateway can give one), `outgoing_address`, `egress_machines` and `egress_always`.

**For every sandbox:** `SANDBOX_EGRESS` on the control plane: `optin` (the default: only those that ask), `community` (every sandbox with the internet on community machines) or `all`. Once a gateway runs, the sandboxes it covers leave from it whether they asked or not; one given the internet later gets its token then (409 if its machine can't send it to a gateway). With no gateway running, they use their machine's internet as before.

**Which gateway:** the owner's private network's (an organization's, or a person's in the community cloud), made when it is their first, as for a VPS. When networks move to another gateway, the machines with their sandboxes hear at once.

**The token:** `sbe_` and 48 hex digits, made with the sandbox and kept in `lab_sessions.egress_token`.

- Its machine gets it in the sandbox's spec (`LabSpec.Egress`): the gateway's address and proxy port, the pin of its certificate, the token and the outgoing address. A printed spec never shows the token.
- The gateway gets, in each answer to its sync, the sandboxes it carries: id, owner, and the token's SHA-256. An ended sandbox drops off within one sync, and its token stops working.

**On the gateway** (`internal/gateway/proxy.go`): a TLS proxy on TCP 443.

- Its certificate is its own: ECDSA P-256, made once in its state folder (`proxy.key`, 0600, and `proxy.crt`). It tells the control plane its port and the certificate's pin (the SHA-256 of its public key) in each sync. A new port or pin moves on the desired state of the machines with its sandboxes.
- TLS 1.3 only. Each connection asks once: `CONNECT name:port` with `Proxy-Authorization: Bearer <token>`, then bytes both ways, idle for at most 10 minutes.
- It refuses, with a reason in a `Meshly-Reason` header: an unknown or ended token (407); a port other than 80 or 443, or an address in place of a name (403); a name that resolves only to private, shared or reserved addresses, or to the gateway's own and its VPSs' (403, `private`); a name that doesn't exist (404, `no-such-host`); more than 256 connections for one sandbox, or 8192 in all (429, `busy`).
- It dials only public IPv4 addresses, the first four a name has, checked again after its own name lookup. Its connections leave from the server's own address, which is what its `egress_ip` usually is (0044): a gateway whose `egress_ip` is another address shows the wrong one as `outgoing_address`.
- It logs each connection: `meshly-out: sandbox <id> of <owner> to <name>:<port> (<address>)`, at most 200 lines a second.
- When only its list of sandboxes changed in a sync, it doesn't apply its WireGuard and nftables setup again.
- `install-gateway.sh` opens TCP 443 in ufw. The provider's firewall (an AWS security group) needs it open too. `meshly-gateway -proxy off` runs without it.

**In the machine's filter** (`internal/agent/sandboxegress.go`): for a sandbox with a fixed address, every connection the filter would make, plain websites, its API keys' websites (0063) and HTTP alike, goes through the gateway instead.

- It checks the gateway's certificate by its pin alone, not by a name or an authority: the control plane told it which.
- A refusal comes back to the sandbox as the filter's own would: `private` and `no-such-host` as before, others as "its gateway" and the reason.
- **It fails closed.** A gateway that hasn't said where its proxy is yet, one that can't be reached, or a refusal: the connection fails. It never goes from the machine instead.

**In the SDKs and the MCP server:**

- JavaScript: `sandboxes.create({ fixedAddress: true })` and the sandbox's `outgoing_address`.
- Python: `create(..., fixed_address=True)` and the sandbox's `outgoing_address`, sync and async.
- MCP: `sandbox_create` takes `fixed_address`, and its answer says the outgoing address.
- The dashboard's quick start has a switch for it, and a sandbox's row shows its address.

## What it doesn't do

- **Names are still looked up on the machine.** The sandbox's name questions are answered by its filter (0049), which asks the machine's resolver. The machine's DNS server sees the names; the websites don't see the machine.
- **The address isn't the owner's alone.** In the community cloud, people whose networks share a gateway share its address. An API that lets that address in lets all of them in. An organization that needs its own rents its own gateway, or a held address (0044).
- **One gateway carries every sandbox on it.** If it's down, those sandboxes have no internet until it's back. There is no second gateway to fall back to yet.
- **Traffic costs the gateway's bandwidth.** Every byte comes in to the gateway and goes out again. A rented server pays for it (AWS charges for data out). There is no per-GB price for it yet, and no byte count on the gateway.
- **UDP and other ports** don't go out, with or without a fixed address (0049).

## Measured

Unit tests, run by CI: `internal/gateway/proxy_test.go`, `internal/agent/sandboxegress_test.go`, `internal/cp/sandboxegress_test.go`; the SDKs' fakes and tests. The proxy's and the filter's tests were also run on Windows, outside their packages' Linux-only parts.

- **Gateway proxy:** its certificate made once and kept, a half-missing pair refused; a sandbox's connection carried both ways through a real TLS listener; refusals for a missing or unknown token, a port, an address, a private name, the gateway's own address, a name that doesn't exist and an ended sandbox; one sandbox held to its share while another still connects; the addresses it counts as private or its own; names it refuses; a sync that changes only the sandboxes leaving WireGuard and nftables alone.
- **Machine's filter:** a sandbox's connection through a fake gateway, its token sent and its pin checked; a gateway with the wrong certificate, one that can't be reached, one not ready yet and its refusals all failing, never going direct; a sandbox's API key added on a connection that goes through the gateway; the spec's gateway counted in when the filter is rebuilt.
- **Control plane:** a fixed address asked for with no gateway (409) and no machine that can (503); the token reaching the machine's spec with the gateway's port and pin, only once the gateway has said them; the gateway listing the sandbox by its token's hash and never another; the address in the view and the info; an ended sandbox off the gateway's list; `SANDBOX_EGRESS=all`, a sandbox given the internet later getting its token.

Not yet tried on a real Firecracker machine or a real gateway.

## Not yet

- **A held address for one owner**, for sandboxes as VPSs have (0044).
- **Names looked up on the gateway**, so the machine's resolver sees nothing.
- **A second gateway** to fall back to.
- **Bytes counted** on the gateway, and a price per GB.
