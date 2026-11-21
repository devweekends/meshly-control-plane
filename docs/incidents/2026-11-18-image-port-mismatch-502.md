# An image app was sent to a port it doesn't listen on

2026-11-18 · Status: Fixed

## What happened

`roastanas.meshlycloud.com`, an app deployed from the image `minorsoft/roasted-api:latest`, answered every visit with 502 Bad Gateway. Its copies were running, and the app inside them was fine.

## How we found it

No Piko tunnel was open for the app. An agent opens a copy's tunnel only once the copy's port accepts connections, so a running copy with no tunnel means nothing answers on that port. The app had been deployed with port 80. The image declares `EXPOSE 47300`, and its app listens on 47300.

## Cause

- Image apps get no `PORT` variable. Only apps built from source do ([2026-11-07](2026-11-07-app-port-mismatch.md)). An image's app listens wherever the image says, here on 47300.
- The deploy form starts an image's port at 80, and nothing compared that with the image. The agent waited for port 80, which never answered, so it never opened a tunnel, and Piko answered visitors with 502.
- Nothing said why. The copies looked like they were running normally.

A week earlier (2026-11-11) a different gap had the same root: `docker.io/arm64v8/nginx:alpine` was accepted, although it is built only for ARM, and failed on two machines with `no image found in image index for architecture "amd64"`. Both facts were in the image's registry.

## Fix

- **On the day, with the user's OK:** the app's port was set to 47300 in the database and its copies were ended. The scheduler started new ones within about 15 s, the tunnel opened, and the app answered (its own 404 at `/`).
- **In code** ([0021](../decisions/0021-read-images-before-deploying.md)): the control plane reads an image's config from its registry before deploying it. The deploy form fills in the port when the image declares exactly one, and warns while the typed port differs. A deploy with another port is still accepted, but its answer carries a warning that the app's page shows. Images with no amd64 build are refused with a plain message.

## What we learned

- A default that suits most images (80) is silently wrong for the rest. When the image itself says the answer, use it.
- A copy that runs isn't one that can be reached: a port that never answers keeps it behind a 502 indefinitely.
- An image app's port can't be changed from the dashboard yet, so this fix needed the database.
