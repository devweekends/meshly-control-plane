# A failed request every tunnel renewal

2026-11-07 · Status: Fixed

## What happened

Apps returned an occasional 502: one failed request per app about every 6 minutes.

## How we found it

**Wrong turn:** the first reading was a 2-minute outage on every renewal cycle. Looking closer showed no outage at all, and only single failures.

Piko's logs showed `upstream token expired` followed by `upstream disconnected`, minutes after each renewal. Reading Piko 0.10.1's source explained why: the client's `Close` is only a yamux GoAway. The connection stays open and on the server's round-robin list until a dial on it fails with `ErrGone`, which answers that request with a 502 ("gone").

## Cause

The agent renewed correctly (new tunnel first, then close the old one), but "close" didn't remove the old connection from Piko's list. Requests went to both connections in turn, so one landed on the dead connection after each renewal.

## Fix

Commit `fbe151a`. The agent forwards streams itself and shuts the old connection with `Shutdown`, after a drain ([0010](../decisions/0010-tunnel-renewal.md)).

`TestTunnelRenewalLosesNoRequest` runs a real Piko binary, and fails with the old code ("request 0 after the renewal: 502").

The new agent went onto all three machines. Checked in production through real renewals of both live apps: 196 requests over about 7 minutes, 0 failed, with Piko showing the old connection leaving 0.25 s after the new one arrived.

## What we learned

A function called `Close` may not close anything. When a library's behaviour matters, read its source and test against the real thing. Don't import `pikotest` for that, though: it adds about 45 modules to `go.mod`, so the test runs the Piko binary instead.
