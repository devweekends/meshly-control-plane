# 0020. The platform admin can see the dashboard as a normal account does

Status: Accepted · 2026-11-13

## Problem

A platform admin's dashboard is not the one their users get. It has a Platform section, a cloud switcher that starts on All clouds, and extra columns and hints on some pages. An admin who wants to check what a provider or consumer actually sees, or just use the platform as one, had no way to do it except signing up a second account.

## Options

| Option | Good | Problem |
|---|---|---|
| A second account for each admin | Exactly a normal account | Another password, another set of apps and machines, and nothing ties it to the admin |
| A switch in the dashboard: user view | One click each way, with the admin's own apps and machines | Only a view: the server still treats them as the admin |
| The server drops the admin's powers while the switch is on | The server answers exactly as for a normal account | A setting on the account that every handler has to check, and a forgotten switch quietly takes powers away |
| See the dashboard as a chosen person ("view as") | Helps with support | A different feature: it shows someone else's data, so it needs read-only enforcement on the server and an audit log |

## Decision

- **Switch to user view** in the account menu (platform admins only). The dashboard then treats the person as a normal account of their kind: no Platform section, no cloud switcher, their own cloud (`?org=community` or their organization's id), and the normal landing page. A bar at the top of every page says so and has **Back to admin view**, which also sits in the account menu.
- It lives in one place, the session (`web/src/session.tsx`): pages get `me` with `is_admin` off, so no page checks for user view. Admin pages send someone in user view to their home page.
- The choice is kept in the browser (`localStorage`) and cleared on log out.

## Why

Every page a normal account sees already asks the server only for that person's own things (`/api/v1/deployments`, `/api/v1/capacity?mine=1`, `/api/v1/jobs`, `/api/v1/credits`, `/api/v1/usage?mine=1`). The server answers those by who made them, and the cloud-wide calls (`/api/v1/pool`, new apps and machines) follow the cloud the dashboard sends, which user view pins to the admin's own. So a switch in the dashboard shows the real thing without a change on the server.

## Checked

Locally on 2026-11-13, with a test admin and a test provider in the community cloud, each with a promised machine and an app:

- In a browser, the admin's user view had the same menu (Deployments, Jobs, Machines, Credits, Usage), the same "Community cloud" card and the same "Provider" label as the provider's own dashboard, plus the bar. The provider's account menu had no switch.
- Opening `/admin/users` in user view went to the admin's home page. The choice lasted through page reloads, and logging out cleared it.
- Back to admin view went to `/admin` with All clouds picked, and the Deployments page got its Cloud column back.
- The bar fits a 375-pixel-wide phone screen without sideways scrolling, in light and dark.
- Through the API, the admin with `?org=community` got the same pool as the provider, and only their own machine, app and jobs.

## What it costs

- It is a view, not a lock. The server still lets the admin do admin things, for example open another person's machine page by its address.
- Apps and jobs the admin made while looking at an organization's cloud still show in their lists, because the lists go by who made them. A normal account only ever has apps in its own cloud, so for them the two are the same.
- The switch is per browser: another browser or device starts in admin view.
- "View as a chosen person" is not covered; it needs server work and an audit log, and would get its own decision.
