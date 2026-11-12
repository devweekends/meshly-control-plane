# An app listened on one port and was sent to another

2026-11-07 · Status: Fixed

## What happened

The multivendor shop's API, deployed from GitHub, answered every request with a 502. In the browser, the frontend's calls showed up as CORS errors on URLs starting `//api/v1`.

## How we found it

The browser's CORS errors were a side effect: a 502 from the platform has no CORS headers. The double slash was a separate fault.

**Wrong turns:** `PORT=8000` was in the variables on our advice, while the form's port stayed at its default of 8080. We then advised deleting `PORT` and redeploying, which couldn't be done: plain variables can't be edited after deploy.

## Cause

Two separate faults:

1. The owner set `PORT=8000` in the app's variables, and the form's port stayed at 8080. `sourceEnv` lets the owner's `PORT` win, so the app listened on 8000, while the control plane routed to the form's 8080.
2. `VITE_API_BASE` ended with a slash, and Vite bakes it in at build time, so requests went to `//api/v1`.

## Fix

Commit `9f54e41`: a `PORT` in an app's variables now also decides where its traffic goes, an invalid `PORT` is refused with a 400, and the deploy form shows the port that will be used. `TestSourceAppPort` covers it.

The existing apps needed a one-off database update, which the owner ran, and a redeploy of the frontend. The API's container also had to be removed, because the agent keeps an existing container for the same instance ID whatever its spec says, and recreates one only if it's gone.

## What we learned

- One setting must not be able to say two different things. The port lived in the form and in the variables.
- Check that advice can actually be carried out before giving it. Being unable to edit a variable after deploy is a real gap ([Phase 3](../roadmap.md#phase-3-deploy-loop)).
- The agent not noticing a changed spec is a trap for anything that changes a running copy.
