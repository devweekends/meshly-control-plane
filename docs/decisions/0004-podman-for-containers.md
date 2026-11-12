# 0004. Podman runs apps; builders use Docker

Status: Accepted · 2026-10-16

## Problem

Apps run in containers on machines we don't own, with hard CPU and memory limits, without getting in the owner's way.

## Options

- **Docker.** Rejected as too heavy for people's laptops.
- **Podman.** Runs without a background daemon.
- **Heavy sandboxing** (gVisor, Kata). Left out for now.
- **Kubernetes.** The mentor explicitly wanted to avoid the "K8s/etcd tax".

## Decision

Podman runs every app. The agent starts each container with CPU, memory and process limits, `no-new-privileges`, and the port published on 127.0.0.1 only. On community machines the container also gets the lowest CPU priority and the highest OOM score, so the owner's programs always win.

Builders use Docker, because Amazon Linux 2023 has no Podman package and Railpack needs BuildKit anyway.

## Why

No daemon means less memory taken from the people sharing their machines. Podman's commands are close enough to Docker's that the agent supports both with small differences (`internal/agent/runtime.go`).

## What it costs

- Containers share the host's kernel, so a kernel escape would reach the machine.
- In practice Podman runs as root: WSL has no systemd for rootless setups, and the agent runs as a system service.
- There is no disk limit or per-customer network yet ([Phase 0](../roadmap.md#phase-0-safe-for-strangers)).
