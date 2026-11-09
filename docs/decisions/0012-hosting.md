# 0012. One server in Sydney, behind Cloudflare, for now

Status: Accepted · 2026-11-06

## Problem

The platform needs a public home, on a limited AWS credit balance.

## Options

- **Mumbai,** closer to the team. We decided on this first, on 2026-11-06.
- **Stay in Sydney.**

## Decision

Everything runs on one t3.small in Sydney with a 30 GB disk, next to a builder that sleeps when idle. The old vendorzone.tech shop on that server was retired to make room. `meshlycloud.com` is proxied through Cloudflare with a self-signed origin certificate. Community capacity comes from two Oracle Cloud Always Free machines in Mumbai.

## Why

Mumbai wasn't possible: the AWS account's organization has a service control policy that denies EC2 in every region tested except `ap-southeast-2`. The account is on AWS's free plan, which also limits instance types, so the builder is a c7i-flex.large (t3.medium was refused). Arm machines on Oracle gave "Out of host capacity", and multi-architecture images were postponed.

## What it costs

One server is a single point of failure, and everything competes for 1.9 GB of memory. Sydney is far from the team in Pakistan. Cloudflare Free caps request bodies at 100 MB and proxied requests at 100 s, and only a domain admin can change its settings. Moving needs the organization's admin to allow another region.
