# 0081. Sandboxes have the internet by default, and only through Meshly's gateway

Status: Accepted · 2027-01-01 · Changes [0049](0049-sandbox-internet.md) (a sandbox's internet) and [0064](0064-sandbox-fixed-outgoing-address.md) (a fixed outgoing address) · Code: `internal/cp/sandboxes.go`, `sandboxegress.go`; `pkg/gateway/proxy.go`, `gateway.go`, `cmd/gateway/main.go`; meshly-agent `internal/agent/sandboxes.go`, `localapi.go`, `cmd/meshly/main.go`; meshly-frontend `src/pages/sandboxes.tsx`, `sandbox.tsx`; meshly-sdk `src/sandbox.ts`, `mcp/server.ts`, `python/meshly/_sandboxes.py`

## Problem

A sandbox should work like a small cloud machine: you start it, and `pip install`, `npm install`, `git clone https://…` and API calls just work. Until now it had no internet unless the code listed websites, and even then only on a machine whose owner had typed `sudo meshly labs internet on`. In practice:

1. **Almost no machine had said yes.** The owner had to find the command, understand it, and trust strangers' code with their home address. A sandbox with the internet usually answered 503.
2. **The owner's "yes" protected nothing we needed.** With a gateway (0064), websites never see the owner's address: the owner's connection carries only an encrypted tunnel to the gateway. So the question to the owner ("may websites see your address?") no longer had a reason.
3. **Agents don't know which websites they need.** A list made up front is usually wrong, and a wrong list makes the first `pip install` fail.

## Decision

- **Every website by default.** A sandbox made without `internet` gets `{"allow": ["*"]}`. `"internet": false` (or `{"allow": []}`) means none; a list limits it, as before. `true` stands for every website. `POST /sandboxes/{id}/internet` takes the same forms.
- **Only through the gateway, always.** Every sandbox with the internet gets a gateway token (0064); `SANDBOX_EGRESS` is gone. The agent gives a sandbox the internet only when its spec names a gateway: never from the machine's own connection, even if the gateway is down (it fails closed).
- **No owner "yes".** The agent reports that it gives sandboxes the internet whenever it can (jailed, guest agent new enough). `meshly labs internet off` stays as an owner's opt-out (kept in `owner.json` as `sandbox_internet_off`), and `on` undoes it. An older agent's `sandbox_internet` is ignored.
- **No gateway yet.** A sandbox made without saying starts **without** the internet, with a warning in its events. One that asks for the internet (a list, `true`, `fixed_address` or API keys) is refused: 409 `not_supported`, field `internet`. Likewise when no machine can send to a gateway yet (older agents): the default starts without, a list gets 503.
- **A gateway counts only once it takes sandboxes' connections**: it has reported its proxy's port and pin (an up-to-date `meshly-gateway` with TCP 443 reachable). One that is added but older, or not updated, counts as no gateway, so sandboxes are never told they have an internet that can't work.
- **A daily limit per person at the gateway.** The gateway's proxy counts each person's sandboxes' bytes, both ways, per UTC day. Past `-owner-gb-day` (env `OWNER_GB_DAY`, default 50 GB; -1 for none), their connections end and new ones get 429 `data` until the next day. Ports stay 80 and 443 only (no mail, no SSH), private addresses stay blocked, and every connection is still logged with the sandbox and its owner.
- `GET /sandbox/v1/info` says `egress_always: true` and `internet_default: true`.

## Costs and risks

- **Only web ports.** `ssh`, `git@github.com:` (port 22) and databases on other ports don't work from a sandbox yet. Opening more ports is a later decision.
- **Our address takes the blame.** Abuse from a sandbox is reported against the gateway's address, not the owner's. The per-person limit, the port rule and the logs are the first answer; per-plan limits and blocking an account come later.
- **Our bill.** All sandbox traffic passes through the gateway; on AWS, data going out costs about $0.09 a GB. 50 GB a day is at most about $4.50 per person per day.
- **One gateway's capacity.** It carries at most 8,192 connections at once (256 per sandbox). More sandboxes need more gateways.
- **Rollout.** Agents from this release update themselves within hours (0077). Until a machine's agent does, it keeps the owner's old switch, which is off for most, so the default sandbox starts without the internet there. A gateway must run, with TCP 443 open (Admin → Gateways, and the AWS security group).
