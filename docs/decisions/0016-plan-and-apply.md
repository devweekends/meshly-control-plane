# 0016. Everything that creates a project goes through one plan

Status: Proposed · 2026-11-08

## Problem

Projects will be created from many places: the import screen, a config file in the repository, a template, a compose file, the CLI. If each has its own code, they will drift apart.

## Options

- **Each source creates resources its own way.** Quickest for the first one, and worse with each one after.
- **One declarative plan and one apply step,** as Render does with its [Blueprints](https://render.com/docs/blueprint-spec) and Terraform does generally.

## Decision (proposed)

A plan is a document listing resources, environments, bindings and routes. Variables can refer to other resources, such as the backend's address or a database's connection string.

Every source produces a plan. One apply step validates it, shows what would change, and carries it out.

```
detection ──┐
config file ┤
template  ──┼──► plan ──► review ──► apply ──► project
compose   ──┤
CLI       ──┘
```

The same plan can be saved in the repository as `meshly.yaml`.

## Why

The import screen becomes an editor for a plan, not a special case. Templates and compose import cost little once it exists. Applying the same plan twice changes nothing, so a retry after a failure is safe.

## What it costs

The plan format becomes a public contract that has to stay compatible once people commit it to their repositories. Showing an accurate difference against a running project takes real work.
