# 0008. Railpack builds repositories with no Dockerfile

Status: Accepted · 2026-11-06

## Problem

Most repositories have no Dockerfile. Something has to detect the language and framework, plan the steps, and produce an image.

## Options

We built seven fresh generator apps with defaults only, on `meshly-builder`, on 2026-11-06:

| Builder | Worked out of the box | Failures |
|---|---|---|
| Railpack 0.43 (BuildKit 0.34.1) | 5 of 7, with the smallest images (Vite 154 MB, Django 395, Express 456) | Rails ran in development mode; Laravel picked PHP 8.3 from `composer.json` although the lock file needs 8.4 |
| `heroku/builder:24` | 4 of 7 | No start command for Vite; Django's `collectstatic` failed with no `STATIC_ROOT`; Laravel gave 403 (needs a `Procfile`) |
| `paketobuildpacks/builder-jammy-full` | 2 of 7, with images around 1 GB | Nest (`nest: not found`), Next 16 (Turbopack can't find `next`), and no start command for Vite, Django and Laravel |

The apps were Express, NestJS, Next 16.4, Vite 8, Django 5.2, Rails 8.1 and Laravel 13.40.

## Decision

A `Dockerfile` in the app's folder wins (`build --pull`). Otherwise, `railpack build` on BuildKit. An owner's build and start commands override Railpack's guesses.

## Why

Railpack had the most working apps and the smallest images, and small images matter when laptops download them over home internet. Its failures can be fixed on our side (`sourceEnv` sets `RAILS_ENV=production`), while Heroku's need changes in the user's repository.

Railpack does more than detect: it also plans the steps and builds the image, without ever writing a Dockerfile.

## What it costs

BuildKit is needed on builders. Railpack's findings reach us only as log lines today, and it sees one folder only, after Deploy is clicked ([0013](0013-detect-apps-before-building.md)). Laravel's PHP version is still an open follow-up.
