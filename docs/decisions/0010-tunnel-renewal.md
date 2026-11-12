# 0010. Tunnels are renewed make-before-break

Status: Accepted · 2026-11-07

## Problem

Piko checks a tunnel's token only when it connects, and closes the connection when the token expires. A token can't be swapped on an open connection, so a tunnel must be replaced before its token runs out, without visitors noticing.

## Options

- **Keep the tunnel and only check the token.** Not possible: Piko closes it at expiry.
- **Long-lived tokens.** The short token is what stops a machine that has left the pool, or ignores the control plane, from serving an app for long afterwards.
- **Make-before-break with Piko's `Close`.** What we had. `Close` is only a yamux GoAway: the connection stays on the server's list and the next request sent to it fails with a 502 ([incident](../incidents/2026-11-07-tunnel-renewal-502s.md)).
- **Make-before-break with `Shutdown`,** after a drain.

## Decision

With 10-minute tokens, a tunnel is renewed when less than 4 minutes remain, so about every 6 minutes:

1. The new tunnel connects, and Piko sends requests to both connections in turn.
2. The old one serves until it has no request in flight (30 s at most).
3. The old connection is shut outright with `Shutdown`.

The agent takes streams from `Upstream.Listen` and forwards them itself, because `ListenAndForward` only offers `Close`. An app no longer wanted here gets the same treatment with a shorter drain (1.5 s), which is less than the 2 s the reconciler waits before removing the container.

The full reasoning is at the top of `internal/agent/tunnel.go`.

## Why

No gap and no failed request. In production, 196 requests across renewals on both apps all succeeded, and Piko showed the old connection leaving about 0.25 s after the new one arrived.

## What it costs

`Shutdown` resets anything still on the connection, so a request still running when the drain ends is cut, as is one Piko hands over in the moment before the shutdown. Thirty-minute tokens would make renewals rarer, at the cost of a longer window for a machine that should have stopped.
