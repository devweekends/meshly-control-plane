# AI-agent sandbox platforms: feature matrix, what buyers choose on, and the ranked gaps for a new platform (status 26 December 2026)

_Scope: E2B, Daytona, Modal Sandboxes, Vercel Sandbox, Cloudflare Sandbox SDK/Containers, Fly.io Sprites, Blaxel, Northflank, Beam, Koyeb, Morph Cloud, CodeSandbox SDK / Together Sandbox, Runloop (wound down), the open-source microsandbox / Arrakis / OpenSandbox, and notable 2026 entrants. Research done 26 Dec 2026. It builds on the 22 Dec notes in `research_notes/Cloud VMs for AI agents/` (sandbox_startups.md, agent_products.md, clouds_and_open_source.md). Facts reused from those notes keep their original URLs. "The reader's platform" means the small multi-tenant cloud described in the brief. Its name is deliberately left out._

## 1. Feature matrix: what the leading platforms offer, category by category

### Takeaway
By December 2026 the leading platforms share most of the same features. Every one of them offers custom images, a preview URL per port, some form of state that survives a stop, and egress allow-lists. Almost all offer a Python SDK and a way to keep API keys out of the VM (credential injection). Most offer volumes or bucket mounts, a terminal (PTY), webhooks or metrics, team roles with SSO, and ready-made plug-ins for the OpenAI and Anthropic agent frameworks. The reader's platform is level with them on start time (~0.5 s), exec/files, a browser template and an MCP server. It is behind on almost every other row.

### Cited Findings

#### Conventions used in the tables
- "Yes / No / Beta" = what the vendor documents. "n/v" = not verified: not found in the pages read. It may still exist.
- "(index)" = the feature appears as a page title in the vendor's official docs index (llms.txt). The page itself was not opened. Indexes read: [E2B docs index](https://e2b.dev/docs/llms.txt), [Daytona docs index](https://www.daytona.io/docs/llms.txt) (first ~200k of 241k characters), [Cloudflare Sandbox docs index](https://developers.cloudflare.com/sandbox/llms.txt), [Blaxel docs index](https://docs.blaxel.ai/llms.txt).
- "(Upstash)" = from [Upstash: AI Agent Sandboxes Compared, 15 providers](https://upstash.com/blog/ai-agent-sandbox-providers-compared-2026). It was published 17 Sep 2026 and its provider docs were "last checked in November 2026". Upstash sells a competing product (Upstash Box).
- Dates without a year are 2026.

#### 1a. Reference row: the reader's platform today (from the brief)
- Has: create/delete from 4 templates (base, python, node, browser with Playwright + Chromium); exec with streaming output, stdin and timeouts up to 1 h; file read/write/list, upload/download; sandbox timeout up to 1 h; internet limited to a domain allow-list on ports 80/443, with bandwidth and connection limits; TypeScript SDK; MCP server with 15 tools; self-serve API keys; sandboxes only on admin-trusted machines; credits billed by memory-minutes; ~0.5 s start from a snapshot.
- Does not have: pause/resume, volumes, preview URLs, credential injection, fixed-IP egress for sandboxes, interactive terminal, Python SDK, Dockerfile templates, OpenAI/Anthropic plug-ins, a cheap tier on volunteer machines, surviving a host shutdown, real billing with payments.

#### 1b. Lifecycle: pause/resume, idle handling, snapshots, fork, lifetime

| Platform | Pause/resume keeps memory? | Idle auto-pause / auto-stop | Auto-resume on request | Snapshots | Fork / clone | Max run per session | Sources |
|---|---|---|---|---|---|---|---|
| Reader's platform | No | No (sandbox ends at its timeout) | No | Template snapshots only | No | 1 h | brief |
| E2B | Yes: memory and running processes. Also filesystem-only pause and "reboot on resume" modes (12 Oct) | Yes: `onTimeout: "pause"` | Yes ("Auto-resume on request", index) | Yes, persistent snapshots. Paused sandboxes kept from 1 h to 100 years (30 Nov) | Yes: SDK fork 21 Jul, CLI fork 21 Sep, fork-count limit 5 Oct. Runtime starts "up to a hundred" copies | 1 h Hobby / 24 h Pro. The limit resets after pause + resume | [E2B persistence](https://e2b.dev/docs/sandbox/persistence), [E2B changelog](https://docs.e2b.dev/changelog), [e2b-dev/runtime](https://github.com/e2b-dev/runtime), index |
| Daytona | VM classes only. Container class (the default) clears memory on every stop | Auto-stop after 15 min (containers, GPU), auto-pause after 60 min (VMs), auto-archive after 7 days stopped, optional TTL | n/v | Yes: snapshot images, plus "hot" memory snapshots on VM classes | VM classes only ("Fork sandboxes", index) | No hard cap (auto-stop can be set to 0). Background processes do not reset the idle timer | [Daytona persistence](https://www.daytona.io/docs/en/persistence/), [Daytona sandboxes](https://www.daytona.io/docs/en/sandboxes/), index |
| Modal | No pause state. Memory snapshots are alpha (snapshotting ends the sandbox; 7-day expiry; same instance type) | n/v | No | Filesystem (30-day default TTL), Directory (beta since Feb), Memory (alpha) | New sandboxes from snapshots | 24 h | [Modal snapshots](https://modal.com/docs/guide/sandbox-snapshots), [Modal directory snapshots](https://modal.com/blog/directory-snapshots-resumable-project-state-for-sandboxes), Upstash |
| Vercel Sandbox | Files only. Persistent by default since GA on 26 May: each stop takes a filesystem snapshot | Default timeout 5 min, extendable | Yes: any SDK call on a stopped persistent sandbox resumes it | Yes. They expire 30 days after last use by default (configurable) | `Sandbox.fork()` | 45 min Hobby / 24 h Pro per session. It resets on each resume, so lifetime is "effectively unbounded" | [Vercel persistence GA](https://vercel.com/changelog/sandbox-persistence-is-now-ga), [Vercel pricing and quotas](https://vercel.com/docs/vercel-sandbox/pricing) |
| Cloudflare | Files only. Memory capture promised for "future releases" | `sleepAfter`. Inactivity timeout up to 6 h (Upstash) | n/v | Disk snapshots to R2 (public beta since 30 Sep), `DirectoryBackup` | From snapshots | No fixed cap beyond the inactivity timeout | [Cloudflare: Sandboxes GA](https://blog.cloudflare.com/sandbox-ga/), [Cloudflare, 30 Sep](https://blog.cloudflare.com/faster-agent-sandboxes/), index, Upstash |
| Fly Sprites | Memory only while warm. A checkpoint restore "roll[s] back files, not running processes" | Auto-sleep (warm, then cold) | n/v (Upstash: wakes in 100-500 ms when warm) | Whole-filesystem checkpoints in about a second | Yes: one checkpoint forks into up to 10,000 Sprites (2.0, GA 15 Dec) | None | [Fly Sprites](https://fly.io/sprites/), [Sprites 2.0](https://fly.io/blog/sprites-2/), Upstash |
| Blaxel | Yes, automatic. Standby a few seconds after the last connection snapshots memory, files and processes. Resume ~25 ms | Yes (automatic; "Standby control", index) | Yes (a new connection resumes it) | Yes ("Snapshots and forking", index) | Yes | None on Tier 2+. TTLs on starter tiers | [Blaxel sandboxes](https://docs.blaxel.ai/Sandboxes/Overview), [Blaxel pricing](https://blaxel.ai/pricing), index |
| Northflank | No memory. Files on volumes | Scale to zero keeps volumes | n/v | Container snapshots on Kata only | No | None | [Northflank sandboxes](https://northflank.com/product/sandboxes), Upstash |
| Beam | Memory snapshots are used to fork. Sandboxes have no pause (billed until TTL). A separate persistent "VM" product pauses with memory | TTL (600 s default, `-1` = none) | n/v | Memory and filesystem snapshots. A filesystem snapshot can become an image | From memory snapshots | No cap with TTL −1 | [Beam sandbox overview](https://docs.beam.cloud/v2/sandbox/overview), [Beam docs](https://docs.beam.cloud/llms-full.txt), Upstash |
| Koyeb (bought by Mistral, Feb) | No (ephemeral). Experimental filesystem snapshots in the Python SDK | Scale to zero | n/v | Experimental | No | 24 h, then auto-delete | Upstash |
| Morph Cloud | Yes: pause keeps memory and processes and bills storage only | Auto-sleep and TTL policies (can be turned off) | n/v | Infinibranch snapshot / branch / restore in "<250 ms" | Yes (branch = snapshot + many instances) | Policy-based | [Morph FAQ](https://cloud.morph.so/docs/faq), [Morph docs](https://cloud.morph.so/docs/developers), [Morph Devboxes](https://cloud.morph.so/web/product/devboxes) |
| Together Sandbox (formerly CodeSandbox SDK) | "Hibernate" = terminate with a memory snapshot, then create from it | No idle detection in the new SDK (the legacy SDK had it) | No auto-wake on HTTP in the new SDK (the legacy SDK had it) | Yes | No live fork in the new SDK (the legacy SDK had it) | Until terminated, or a TTL set at creation | [Together docs](https://docs.together.ai/docs/together-code-sandbox), [together-sandbox migration guide](https://raw.githubusercontent.com/togethercomputer/together-sandbox/main/docs/migrating-from-codesandbox.md) |
| Runloop (wound down; support ended 13 Nov) | Suspend/resume. Upstash says disk only; the vendor said running services were kept | Idle and wake policies | n/v | Snapshots, Blueprints | From snapshots | 1 h default, configurable | Upstash, [Runloop blog, Apr](https://runloop.ai/blog/runloop-openai-agents-sdk-release), [Crunchy (aggregator)](https://crunchy.m-mooga.com/company/runloop.html) |

#### 1c. Storage: volumes, bucket mounts, sharing

| Platform | Persistent volumes | Bucket mount (S3 / GCS / R2) | Shared between sandboxes | Disk per sandbox | Sources |
|---|---|---|---|---|---|
| Reader's platform | No | No | No | Template disk | brief |
| E2B | Volumes: a team volumes API with a full docs section. Still "private beta" in the 14 Sep changelog | "Cloud buckets" and "Archil" pages (index) | Team-level volumes (whether several sandboxes can mount one at once: n/v) | 10 GiB Hobby / 20 GiB Pro | index, [E2B changelog](https://docs.e2b.dev/changelog), [E2B pricing](https://e2b.dev/pricing) |
| Daytona | Volumes (S3-backed) | "Mount External Storage" covers S3 buckets (index) | n/v | 3 GiB default, org max 10 GB | index, [Daytona architecture](https://www.daytona.io/docs/en/architecture/), [Daytona sandboxes](https://www.daytona.io/docs/en/sandboxes/) |
| Modal | Volumes | `CloudBucketMount` | n/v | n/v | [Modal Sandboxes guide](https://modal.com/docs/guide/sandboxes), [Modal Proxies](https://modal.com/docs/guide/proxy-ips) |
| Vercel Sandbox | Drives (GA 15 Oct): up to 4 per sandbox, 1 TiB default, up to 16 TiB. One read-write mount at a time, many read-only snapshots. Drives can be forked | S3 through a FUSE driver ("Mount remote storage"); Box Mount | Read-only snapshot mounts | 64 GB ephemeral NVMe | [Vercel Drives GA](https://vercel.com/changelog/vercel-drives-is-now-generally-available), [Vercel Sandbox docs](https://vercel.com/docs/vercel-sandbox), [Vercel ecosystem](https://vercel.com/docs/sandbox/ecosystem), [Vercel pricing](https://vercel.com/docs/vercel-sandbox/pricing) |
| Cloudflare | Directory backups to R2 | `S3Mount` (R2 or S3) | Through R2 | Up to 40 GB on custom instances (17 Dec) | index, [Sandbox SDK 1.0](https://developers.cloudflare.com/changelog/post/2026-09-30-sandbox-sdk-1-0/), [Cloudflare, 17 Dec](https://developers.cloudflare.com/changelog/post/2026-12-17-double-default-instance-limits/) |
| Fly Sprites | Durable root disk on object storage, up to 1 TB | n/v | No (one disk per Sprite) | 1 TB durable + up to 100 GB ephemeral | [Fly Sprites](https://fly.io/sprites/), [Fly: Sprite Block Device](https://fly.io/blog/sprites-block-device/) |
| Blaxel | Volumes and volume templates. Agent Drive: a shared filesystem with permissions and an S3 endpoint | Agent Drive over S3 | Yes (Agent Drive) | n/v | index, [Blaxel pricing](https://blaxel.ai/pricing) |
| Northflank | Volumes, including multi-read-write; block volumes up to 64 TB | S3 through FUSE | Multi-read-write volumes | n/v | [Northflank sandboxes](https://northflank.com/product/sandboxes) |
| Beam, Koyeb, Morph, Together, Runloop | n/v in pages read (Beam does not bill storage yet) | n/v | n/v | n/v | [Beam pricing](https://www.beam.cloud/pricing) |

#### 1d. Networking: preview URLs, egress control, secrets, IPs

| Platform | Preview URL per port | Private / signed URLs | Custom domains | Egress allow/deny | Credential injection (key never enters the VM) | Static egress IP | Raw TCP inbound | Private net between sandboxes | Sources |
|---|---|---|---|---|---|---|---|---|---|
| Reader's platform | No | No | No | Domain allow-list, ports 80/443 only, bandwidth and connection limits | No | No for sandboxes (the VPS product has WireGuard gateways with fixed IPs) | No | No | brief |
| E2B | Yes (public URL per port) | Yes. "Every sandbox secured" (21 Sep). New projects private by default since 30 Oct (token needed) | Yes ("Custom domain", index) | IP, CIDR and domain allow/deny. Domains only for HTTP on 80 (Host header) and TLS on 443 (SNI). DNS-server allow-lists (26 Oct). Rules can change on a running sandbox | Yes ("Injecting secrets into requests"). Secrets private beta 14 Sep, request transforms GA 14 Dec, random placeholders 21 Dec | None "on any plan (including Enterprise)". Bring-your-own SOCKS5 proxy since 24 Aug | n/v ("Proxy tunneling", CLI port-forward) | n/v | [E2B internet access](https://docs.e2b.dev/network/internet-access), [E2B restrict public access](https://docs.e2b.dev/network/restrict-public-access), [E2B egress IP FAQ](https://docs.e2b.dev/faq/egress-ip-ranges), [E2B BYOP](https://docs.e2b.dev/network/byop), [E2B changelog](https://docs.e2b.dev/changelog), index |
| Daytona | Yes (preview URLs with tokens, signed URLs, or public) | Yes | "Custom Preview Proxy" (index) | Up to 10 CIDRs, up to 100 domains (wildcards), block-all, outbound proxy URL. Tier 1-2 orgs have restricted internet they cannot override | Yes: the env var holds a `dtn_secret_…` placeholder. A proxy swaps in the real value in HTTPS request headers only, for allow-listed hosts. Not in bodies, query strings, plain HTTP, SQL, raw TCP, SSH or WebSocket | n/v (bring your own outbound proxy) | n/v | "Linked" sandboxes share a network | [Daytona network limits](https://www.daytona.io/docs/en/network-limits/), [Daytona secrets](https://www.daytona.io/docs/en/secrets.md), [Daytona isolation](https://www.daytona.io/docs/en/isolation/), index |
| Modal | Yes (`encrypted_ports`, `h2_ports` tunnels) | Connect Tokens (header, query or cookie; server gets `X-Verified-User-Data`). `inbound_cidr_allowlist` | Beta. Team and Enterprise only. Manual onboarding | Outbound Policies: allow/block by domain or CIDR, changeable while running, DNS filtering. `block_network` | Yes: Outbound Policies inject Secrets per domain on HTTPS | Yes: Proxies. Team and Enterprise only, beta. 1 proxy (Team) or 3 (Enterprise), up to 5 static IPs each | Yes (`unencrypted_ports`; the inbound allow-list is not enforced on them) | n/v | [Modal sandbox networking](https://modal.com/docs/guide/sandbox-networking), [Modal Proxies](https://modal.com/docs/guide/proxy-ips) |
| Vercel Sandbox | Yes, up to 15 open ports | n/v | n/v | Firewall: deny-all, domain and CIDR allow, live updates | Yes: managed credentials (AI Gateway, npm) and "credential brokering in the firewall" | Yes: Secure Compute (static IPs + VPC peering) | n/v | Separate Linux users per agent inside one sandbox | [Vercel Sandbox docs](https://vercel.com/docs/vercel-sandbox), [Vercel pricing](https://vercel.com/docs/vercel-sandbox/pricing), Upstash |
| Cloudflare | Yes ("Preview a web application") | Yes (own hostnames and auth, SDK 1.0) | Yes ("Serve previews on their own hostnames") | Host allow/deny globs and CIDRs, HTTP/HTTPS only. Closed by default on SDK 1.0 (Upstash) | Yes: per-host outbound handlers ("Call an authenticated API from a sandbox") | n/v | n/v | n/v | index, [Sandbox SDK 1.0](https://developers.cloudflare.com/changelog/post/2026-09-30-sandbox-sdk-1-0/), [Cloudflare: Sandboxes GA](https://blog.cloudflare.com/sandbox-ga/), Upstash |
| Fly Sprites | Yes: an HTTPS URL per Sprite and per named service | Private to the org by default | n/v | Egress filtered by host, path and HTTP method | Yes: "Connectors" go through a gateway that holds the token | n/v for Sprites (Fly Machines: static egress IP at $0.005/h) | Sprite-to-Sprite TCP via "service grants" | Yes (2.0; also reaches Fly Machines and Managed Postgres) | [Fly Sprites](https://fly.io/sprites/), [Sprites 2.0](https://fly.io/blog/sprites-2/), [Fly pricing](https://docs.fly.io/about/pricing) |
| Blaxel | Yes ("Ports", "Real-time previews") | Client-side sessions, access tokens | Yes | Domain filtering with wildcards, method and path rules. No CIDR (Upstash) | Yes ("Proxy routing with secrets injection") | Yes ("Dedicated egress gateways"; free during beta) | n/v | Private endpoints into your VPC (custom plans) | index, [Blaxel pricing](https://blaxel.ai/pricing), Upstash |
| Northflank | Yes (public DNS per port) | n/v | n/v | IP/CIDR/FQDN policies, but only on BYOC (Upstash) | Yes (secret injection at egress) | Yes: egress gateway with a dedicated IP, $15 per gateway per month | n/v | Tailscale, mTLS | Upstash, [Northflank pricing](https://northflank.com/pricing), [Northflank sandboxes](https://northflank.com/product/sandboxes) |
| Beam | Yes (`expose_port`) | n/v | n/v | Block-all, or allow-list of hostnames, wildcards, IPs and CIDRs (up to 64), changeable at runtime | Yes: a placeholder swapped in HTTPS headers for approved hosts | n/v | n/v | n/v | [Beam sandbox](https://www.beam.cloud/sandbox), Upstash |
| Koyeb | Yes (`expose_port`) | n/v | n/v | Block-all or IP/CIDR allow-list | No (Upstash) | n/v | TCP proxy | n/v | Upstash |
| Morph | Share by URL | n/v | n/v | Not published | n/v | n/v | n/v | n/v | [Morph Devboxes](https://cloud.morph.so/web/product/devboxes), [AI Sandbox Hunt: Morph](https://aisandboxhunt.com/morph) |
| Runloop | Tunnels with bearer auth | Yes | n/v | Hostname allow-list, deny-all, no CIDR | Agent Gateway | n/v | n/v | n/v | Upstash |

#### 1e. Access: terminal, SSH, IDE, desktop, browser

| Platform | PTY / web terminal | SSH | VS Code / IDE | Desktop + VNC (computer use) | Browser automation | Sources |
|---|---|---|---|---|---|---|
| Reader's platform | No | No | No | No (screenshot tool only) | Yes (Playwright + Chromium template) | brief |
| E2B | Yes ("Interactive terminal (PTY)") | Yes ("SSH access") | n/v | Yes: Desktop template (XFCE + noVNC, view-only stream links), also Android | "Cloud browser" guide | index, [E2B computer use](https://docs.e2b.dev/use-cases/computer-use) |
| Daytona | Yes (PTY and web terminal) | Yes (SSH tokens; "Connect with VS Code") | VS Code over SSH | Yes: VNC on Linux, Windows and macOS sandboxes | n/v | index, [Daytona computer use](https://www.daytona.com/docs/computer-use) |
| Modal | n/v | n/v | n/v | Windows Sandboxes (beta 14 Dec): 1920x1080 headless desktop, GUI automation via exec | n/v | [Modal Windows Sandboxes](https://modal.com/blog/windows-sandboxes-available-beta) |
| Vercel Sandbox | Interactive shell from the CLI (`sandbox sh`). Agent CLIs run in the sandbox while their UI shows in your local terminal | n/v | n/v | n/v | n/v | [Vercel Sandbox docs](https://vercel.com/docs/vercel-sandbox), [Vercel ecosystem](https://vercel.com/docs/sandbox/ecosystem) |
| Cloudflare | Yes (browser terminals, several shells) | Yes ("SSH into containers", GA changelog 13 Apr) | n/v | n/v | Separate Browser Rendering product | [Cloudflare GA changelog](https://developers.cloudflare.com/changelog/post/2026-04-13-containers-sandbox-ga/), index |
| Fly Sprites | `fly sprites console` | Yes (`ssh my-org@sprites.dev`) | n/v | n/v | n/v | [Fly Sprites](https://fly.io/sprites/) |
| Blaxel | PTY (Upstash) | Via a Tailscale tutorial | code-server tutorial | n/v | n/v | Upstash, index |
| Northflank | Exec API | n/v | n/v | n/v | n/v | Upstash |
| Morph | tmux API to drive CLI agents | n/v | One-click VS Code / Cursor | Remote desktop | n/v | [Morph Devboxes](https://cloud.morph.so/web/product/devboxes), [Morph docs](https://cloud.morph.so/docs/developers) |
| Together (legacy CodeSandbox SDK) | Interactive terminals, multi-user sessions | n/v | Dev Containers | n/v | n/v | [Together blog, May 2025](https://www.together.ai/blog/code-sandbox) |
| Runloop | PTY and SSH (`rli` CLI) | Yes | n/v | n/v | n/v | [Runloop rli blog](https://runloop.ai/blog/rli-release-jan-2026), Upstash |
| Beam, Koyeb | n/v (process and file APIs; Koyeb has CLI access) | n/v | n/v | n/v | n/v | [Koyeb changelog](https://www.koyeb.com/changelog) |

#### 1f. Process and developer APIs

| Platform | Background processes; list / signal / kill | Streaming stdin | Wait for a port / readiness | Filesystem watch | Git helpers | Code interpreter (stateful, charts) | Other notable | Sources |
|---|---|---|---|---|---|---|---|---|
| Reader's platform | Exec with streaming output and timeouts | Yes | No | No | No | "Run code" MCP tool (no charts listed) | — | brief |
| E2B | Yes: background commands; process `List`, `SendSignal`, `SendInput`, `StreamInput`, `Connect` | Yes (26 Oct: streaming input to commands and terminals) | Template "ready command" | Yes (`WatchDir`) | Git module deprecated (31 Aug) | Yes: code contexts; Python, JS/TS, R, Java, bash; static and interactive charts | Idempotent create (2 Nov), metadata on sandboxes and files, custom command shells (16 Nov) | index, [E2B changelog](https://docs.e2b.dev/changelog) |
| Daytona | Sessions, log streaming | n/v | n/v | n/v | Yes ("Git Operations") | Stateless and stateful code runs | Language Server Protocol | index |
| Modal | `exec` with streamed stdout; entrypoint for long-lived services | n/v | Readiness probes (`Probe.with_tcp`, `wait_until_ready()`) | n/v | n/v | n/v | Named sandboxes, tags, `from_id` pools, `detach()` | [Modal Sandboxes guide](https://modal.com/docs/guide/sandboxes), [Modal sandbox networking](https://modal.com/docs/guide/sandbox-networking) |
| Vercel Sandbox | `runCommand` | n/v | n/v | n/v | n/v | AI SDK examples run JS per tool call | One Linux user per agent; "system-privileged processes" (Docker, VPN, FUSE) | [Vercel Sandbox docs](https://vercel.com/docs/vercel-sandbox), [Vercel ecosystem](https://vercel.com/docs/sandbox/ecosystem) |
| Cloudflare | Background processes, follow output, run servers | n/v | n/v | Yes ("File watching") | Yes ("Work with Git") | Persistent interpreter contexts (Python/JS/TS) | Docker-in-Docker; code that runs when a sandbox stops | index, [Cloudflare GA changelog](https://developers.cloudflare.com/changelog/post/2026-04-13-containers-sandbox-ga/) |
| Blaxel | Process execution, log streaming | n/v | n/v | File-change streaming (API reference only) | n/v | "Code generation tools" | Schedules, lifecycle signals | index |
| Fly Sprites | exec; named services with URLs | n/v | n/v | n/v | n/v | n/v | Claude Code preinstalled and checkpointing automatically | [Fly Sprites](https://fly.io/sprites/), [Fly design blog](https://fly.io/blog/design-and-implementation/) |
| Beam | `process.exec`, `run_code`, `upload_file` | n/v | n/v | n/v | n/v | `run_code` | Docker inside; attach GPUs | [Beam sandbox](https://www.beam.cloud/sandbox) |
| Others (Northflank, Koyeb, Morph, Together, Runloop) | Exec and file APIs | n/v | n/v | n/v | n/v | n/v | Morph: tmux API; Runloop: Axons event stream | Upstash, [Runloop Axons blog](https://runloop.ai/blog/axons-remote-agent-sdk-launch) |

#### 1g. Templates and images

| Platform | Build from Dockerfile / OCI image | Build logs | Versions / tags | Private registry | Prebuilt images | Sources |
|---|---|---|---|---|---|---|
| Reader's platform | No (4 fixed templates) | — | — | — | base, python, node, browser | brief |
| E2B | Yes: template builder from a base image; "Docker-compatible template copies" (21 Jul); Docker-style ignore files (5 Oct) | Yes (build logs API, "Logging") | Yes ("Template tags & versioning") | Yes | base, code-interpreter, desktop, Claude Code, Next.js, Expo, Docker; Fedora, Alpine, Arch, NixOS bases (3 Aug) | index, [E2B changelog](https://docs.e2b.dev/changelog) |
| Daytona | Declarative builder with Dockerfile integration; snapshots from images | n/v | n/v | Yes (private registries, local images) | n/v | index |
| Modal | Images by method chaining, Dockerfile commands, registry images, Named Images | Yes (`modal.enable_output()`) | Named images; external tags treated as immutable | Registry images | n/v | [Modal Sandboxes guide](https://modal.com/docs/guide/sandboxes) |
| Vercel Sandbox | Custom OCI images in Vercel Container Registry, shareable across projects and teams | n/v | n/v | Vercel Container Registry | `vercel/sandbox/universal`: Node LTS, Python 3.14, coding agents | [Vercel Sandbox docs](https://vercel.com/docs/vercel-sandbox) |
| Cloudflare | Dockerfile (Wrangler config); Docker Hub images | n/v | n/v | Docker Hub | n/v | index, [Cloudflare GA changelog](https://developers.cloudflare.com/changelog/post/2026-04-13-containers-sandbox-ga/) |
| Fly Sprites | Custom images arrived with 2.0 (before, one standard image) | n/v | n/v | n/v | Standard image with Claude Code | [Sprites 2.0](https://fly.io/blog/sprites-2/), [Fly design blog](https://fly.io/blog/design-and-implementation/) |
| Blaxel | "Build reusable sandbox images with Dockerfiles" | n/v | n/v | n/v | n/v | index |
| Together | Snapshots from a Docker image or Dockerfile, with aliases | n/v | Aliases | n/v | n/v | [Together docs](https://docs.together.ai/docs/together-code-sandbox) |
| Koyeb | Any Docker image | n/v | n/v | n/v | Default image with Mistral Vibe, Codex, Gemini and OpenCode CLIs | [Koyeb launch blog](https://www.koyeb.com/blog/koyeb-sandboxes-fast-scalable-fully-isolated-environments-for-ai-agents), Upstash |
| Northflank | Any OCI image without changes | n/v | n/v | n/v | n/v | [Northflank blog](https://northflank.com/blog/run-ai-generated-code) |
| Beam | Custom images; filesystem snapshot to image | n/v | n/v | n/v | n/v | [Beam docs](https://docs.beam.cloud/llms-full.txt) |

#### 1h. SDKs, CLI, API, MCP

| Platform | SDK languages | CLI | REST API | MCP | Sources |
|---|---|---|---|---|---|
| Reader's platform | TypeScript | n/v | Yes (API keys) | Yes, 15 tools | brief |
| E2B | Python (sync/async), JS/TS. A Go SDK is requested (issue #985, open since Oct 2025) | Yes | Yes (OpenAPI spec) | MCP gateway (catalog of MCP servers run inside sandboxes); "Agent skill and MCP" | index, [E2B issue #985](https://github.com/e2b-dev/E2B/issues/985) |
| Daytona | Python, TypeScript, Ruby, Go (Upstash also lists Java) | Yes | Yes | Yes (Daytona MCP Server); agent skills | index, Upstash |
| Modal | Python, JavaScript, Go | Yes | n/v | No (Upstash) | [Modal Sandboxes guide](https://modal.com/docs/guide/sandboxes), Upstash |
| Vercel Sandbox | JS/TS (`@vercel/sandbox`), Python (`vercel-sandbox`) | Yes (`sandbox` / `sbx`) | Yes (Upstash) | No (Upstash); agent skills on skills.sh | [Vercel Sandbox docs](https://vercel.com/docs/vercel-sandbox), Upstash |
| Cloudflare | TypeScript (inside Workers) only | Wrangler | Through your Worker | No (Upstash) | Upstash |
| Fly Sprites | JavaScript, Go, Python, Elixir | Yes | Yes (api.sprites.dev) | Hosted MCP (control only) | [Fly Sprites](https://fly.io/sprites/), Upstash |
| Blaxel | TypeScript, Python, Go | Yes | Yes | An MCP server per sandbox | index |
| Northflank | JavaScript and Python clients | Yes | Yes | Hosted MCP (control only) | Upstash |
| Beam | Python, TypeScript | Yes | n/v | No | [Beam sandbox](https://www.beam.cloud/sandbox), Upstash |
| Koyeb | Python, JS/TS | Yes (Feb) | n/v | No | [Koyeb changelog](https://www.koyeb.com/changelog), Upstash |
| Morph | Python, TypeScript | Yes | Yes | n/v | [Morph docs](https://cloud.morph.so/docs/developers) |
| Together | Python, TypeScript | Yes | n/v | n/v | [Together docs](https://docs.together.ai/docs/together-code-sandbox) |
| Runloop | Python, TypeScript | `rli` (with a built-in MCP server) | Yes | MCP Hub | [Runloop rli blog](https://runloop.ai/blog/rli-release-jan-2026), Upstash |

#### 1i. Observability: logs, metrics, events, webhooks

| Platform | Logs | Metrics | Lifecycle events / webhooks | OpenTelemetry | Audit logs | Sources |
|---|---|---|---|---|---|---|
| Reader's platform | n/v (not in the brief) | n/v | No | No | n/v | brief |
| E2B | Sandbox logs API (v1, v2) | Per-sandbox and team metrics APIs | Events API; lifecycle webhooks with delivery history and statistics | Yes ("OTel telemetry export") | n/v | index, [E2B changelog](https://docs.e2b.dev/changelog) |
| Daytona | Log streaming | Through OpenTelemetry ("Exported metrics") | Webhooks | Yes (OTel collection, agent tracing) | Yes | index |
| Vercel Sandbox | n/v | Observability tab: CPU and memory per sandbox. Alerts through custom monitors (Pro/Enterprise with Observability Plus) | Lifecycle webhooks | n/v | n/v | [Vercel Sandbox docs](https://vercel.com/docs/vercel-sandbox) |
| Cloudflare | n/v (no dedicated pages in the index) | n/v | Code that runs when a sandbox stops | n/v | n/v | index |
| Blaxel | Log streaming; "Logs & traces" | n/v | "Lifecycle signals" | Traces | n/v | index |
| Modal | Termination reasons | Tags for cost attribution | n/v | n/v | n/v | [Modal Sandboxes guide](https://modal.com/docs/guide/sandboxes) |
| Runloop | Axons: an append-only event stream per session | — | — | — | — | [Runloop Axons blog](https://runloop.ai/blog/axons-remote-agent-sdk-launch) |

#### 1j. Limits, GPUs, regions (from the 22 Dec notes)

| Platform | Max size per sandbox (self-serve) | Concurrency (self-serve) | GPUs | Regions | Sources |
|---|---|---|---|---|---|
| E2B | 8 vCPU / 8 GiB (32/32 on request) | 10 Hobby / 100 Pro (add-ons to 600 or 1,100) | No | US (AWS, GCP), EU, APAC; one console since 28 Sep | [E2B pricing](https://e2b.dev/pricing), [E2B egress FAQ](https://docs.e2b.dev/faq/egress-ip-ranges), [E2B changelog](https://docs.e2b.dev/changelog) |
| Daytona | Org max 4 vCPU / 8 GB / 10 GB | By tier. A customer called the limits "very stringent" (Aug) | Yes (up to 8 GPUs) | us, eu | [Daytona sandboxes](https://www.daytona.io/docs/en/sandboxes/), [HN comment](https://news.ycombinator.com/item?id=49158840) |
| Modal | Default sandbox bursts to 4 cores / 8 GiB | 250 containers (Starter) / 10,000 (Team) | Yes | Several; region choice costs 1.15-1.75x | [Modal pricing](https://modal.com/pricing) |
| Vercel Sandbox | 8 vCPU / 16 GB Pro; 32 / 64 Enterprise | 10 Hobby / 10,000 Pro | Not listed | 19 regions incl. Mumbai, Singapore | [Vercel pricing](https://vercel.com/docs/vercel-sandbox/pricing) |
| Cloudflare | Up to 8 vCPU / 24 GiB / 40 GB (17 Dec) | Account limit 1,500 vCPU / 6 TiB memory | Not listed | Global | [Cloudflare, 17 Dec](https://developers.cloudflare.com/changelog/post/2026-12-17-double-default-instance-limits/), [Cloudflare, 25 Feb](https://developers.cloudflare.com/changelog/post/2026-02-25-higher-container-resource-limits/) |
| Fly Sprites | Up to 32 GB memory | 100 active (Developer) / 2,500 (Team) | No | Virginia only for Sprites 2.0 | [Fly Sprites](https://fly.io/sprites/), [Fly pricing](https://docs.fly.io/about/pricing) |
| Blaxel | Up to 256 GB RAM (custom) | 10 (Tier 0) up to 100,000+ | No | EU and US | [Blaxel sandboxes](https://docs.blaxel.ai/Sandboxes/Overview), [Blaxel pricing](https://blaxel.ai/pricing) |
| Northflank | n/v | "100,000+ at once" (claim) | Yes | Several; BYOC anywhere | [Northflank sandboxes](https://northflank.com/product/sandboxes) |
| Beam | n/v | 30 vCPU + 5 GPUs (Developer) | Yes | n/v | [Beam pricing](https://www.beam.cloud/pricing) |
| Koyeb | Up to 40 vCPU / 128 GB | n/v | Yes | 7 (US, EU, Asia) | [Koyeb instances](https://www.koyeb.com/docs/reference/instances) |
| Morph | Up to 64 vCPU / 256 GB (Developer) | Devboxes 8 / 32 / 128 by plan | n/v | Not published | [Morph subscribe](https://cloud.morph.so/web/subscribe) |

#### 1k. Security and compliance

| Platform | Isolation | SOC 2 / HIPAA (as claimed) | Workload identity | Self-host / BYOC | Sources |
|---|---|---|---|---|---|
| E2B | Firecracker microVM | Docs have an "Is E2B SOC 2 compliant?" page. A SOC 2 Type II report via its Trust Center and a BAA on Enterprise are claimed in comparison summaries (not checked first-hand) | Workload identity tokens (17 Aug) | Apache-2.0 runtime ("E2B Embed", single KVM host, 14 Sep) and BYOC on Enterprise | index, [E2B changelog](https://docs.e2b.dev/changelog), [e2b-dev/runtime](https://github.com/e2b-dev/runtime), [Blaxel SOC 2 roundup (competitor)](https://blaxel.ai/blog/soc-2-compliant-sandbox-providers) |
| Daytona | Containers by default (shared kernel); VM classes with their own kernel. A Sysbox escape was reported on 2 Oct and fixed | SOC 2 Type II report issued 28 Jul 2026, per comparison summaries quoting its trust center. HIPAA not verified | n/v | Closed source since 11 Jun; BYOC | [Daytona isolation](https://www.daytona.io/docs/en/isolation/), [SiliconANGLE, 21 Dec](https://siliconangle.com/2026/12/21/sysbox-vulnerabilities-gave-codeant-ai-researchers-root-access-to-daytonas-ai-agent-cloud/), [Daytona: going closed source](https://www.daytona.com/blog/updates/daytona-is-going-closed-source) |
| Modal | gVisor by default; Cloud Hypervisor VM runtime (GA 1 Oct) | SOC 2 Type II; BAA on Enterprise (comparison summaries) | OIDC identity token injection | Managed only | [Modal VM Sandboxes](https://modal.com/blog/vm-sandboxes-agent-computers), [Modal Sandboxes guide](https://modal.com/docs/guide/sandboxes), [Modal resources page (vendor)](https://modal.com/resources/best-code-execution-sandboxes-ai-agents) |
| Vercel Sandbox | Firecracker microVM | n/v (platform-level, not checked) | OIDC tokens for SDK auth | Managed (SDK and CLI are open source) | [Vercel Sandbox docs](https://vercel.com/docs/vercel-sandbox) |
| Cloudflare | A microVM per instance | n/v | n/v | Managed | [Cloudflare Sandbox docs](https://developers.cloudflare.com/sandbox/) |
| Fly Sprites | Firecracker (1.0) | n/v | n/v | Managed | [Fly design blog](https://fly.io/blog/design-and-implementation/) |
| Blaxel | microVM | SOC 2 Type II, ISO 27001; HIPAA BAA add-on at $250/month | Service accounts | Bring-your-own-metal | [Blaxel sandboxes page](https://blaxel.ai/platform/sandboxes), [Blaxel pricing](https://blaxel.ai/pricing) |
| Northflank | Kata + Cloud Hypervisor; gVisor for GPU | SOC 2 Type II; BAAs under Enterprise (vendor blog) | n/v | Self-serve BYOC | [Northflank enterprise blog (vendor)](https://northflank.com/blog/best-enterprise-ai-sandbox-platforms) |
| Beam | gVisor + runc; microVM opt-in | n/v | n/v | beta9 (AGPL-3.0); its GitHub URL returned 404 on 22 Dec | [Beam self-host blog](https://www.beam.cloud/blog/how-to-self-host-code-sandbox) |
| Koyeb, Morph, Together | microVM (Koyeb), VM (Morph), Firecracker (Together) | n/v | n/v | Managed only | [Koyeb launch blog](https://www.koyeb.com/blog/koyeb-sandboxes-fast-scalable-fully-isolated-environments-for-ai-agents), [AI Sandbox Hunt: Morph](https://aisandboxhunt.com/morph), [Together blog](https://www.together.ai/blog/code-sandbox) |

#### 1l. Team and account controls

| Platform | Orgs / projects | Roles | SSO / SCIM | API key scopes | Spend controls and billing | Sources |
|---|---|---|---|---|---|---|
| Reader's platform | API keys on a dashboard | n/v | No | n/v | Credits by memory-minutes; no payments | brief |
| E2B | Workspaces + projects (Sep); invitation-only membership (9 Nov); project-level member access (2 Nov) | Read-only Viewer role (7 Dec) | Okta SSO; workspace SSO via OpenID Connect (7 Dec); SCIM FAQ | n/v | Billing limits exist (a usage-reporting spike on 27 Apr caused false "billing limit" errors); invoices with tax IDs (7 Dec); SSO add-on $300/month on Pro | index, [E2B changelog](https://docs.e2b.dev/changelog), [PulsAPI: E2B incidents](https://www.pulsapi.com/services/e2b/incidents), [E2B pricing](https://e2b.dev/pricing) |
| Daytona | Organizations (members, invitations, regions) | Roles and role assignments | Organization SSO with SCIM directory sync | Yes ("Permissions & Scopes") | "Billing" page with a "Spending" section; tiers and rate limits | index |
| Blaxel | Workspaces, users and roles | Yes | SAML and Directory Sync; domain capture; MFA | Service accounts, access tokens | "Usage and quotas"; top-up tiers ($20 unlocks 50 sandboxes, $50 unlocks 200) | index, [Blaxel pricing](https://blaxel.ai/pricing) |
| Vercel Sandbox | Teams and projects (the SDK resolves team and project) | n/v | n/v | Access tokens, OIDC | Usage draws from the plan's credit; alert monitors | [Vercel Sandbox docs](https://vercel.com/docs/vercel-sandbox), [Vercel pricing](https://vercel.com/docs/vercel-sandbox/pricing) |
| Modal | Workspaces; Team plan | n/v | n/v | n/v | Team $250/month incl. credit. Static IPs and custom domains only on Team/Enterprise | [Modal pricing](https://modal.com/pricing), [Modal Proxies](https://modal.com/docs/guide/proxy-ips) |
| Others | n/v | n/v | n/v | n/v | n/v | — |

#### 1m. Integrations with agent frameworks and hosted agent APIs

| Integration | How a provider plugs in | Platforms with built-in support or an official guide | Sources |
|---|---|---|---|
| OpenAI Agents SDK "Sandbox Agents" (Python, launched 15 Apr) | Implement `BaseSandboxClient` (create, resume, delete, deserialize) and `BaseSandboxSession` (exec, read, write, running, persist/hydrate workspace). Unsupported PTY, users, ports or mounts must be rejected explicitly | Built in: Blaxel, Cloudflare, Databricks, Daytona, E2B, Modal, Vercel (Runloop was listed at launch) | [OpenAI, 15 Apr](https://openai.com/index/the-next-evolution-of-the-agents-sdk/), [Agents SDK sandbox clients](https://openai.github.io/openai-agents-python/sandbox/clients/), [Build a sandbox provider](https://openai.github.io/openai-agents-python/sandbox/custom-providers/) |
| OpenAI Agents API (OpenAI-hosted harness, preview) | OpenAI sends an `agent.session.action_required` webhook. Your controller creates a worker sandbox and starts `codex exec-server`, which "connects out to OpenAI". Workers keep files between turns; pausing keeps files | Guides: E2B, Cloudflare, Vercel, Blaxel | [E2B: OpenAI Agents API](https://docs.e2b.dev/agents/openai-agents-api), Cloudflare index, [Vercel ecosystem](https://vercel.com/docs/sandbox/ecosystem), Blaxel index |
| Claude Managed Agents self-hosted sandboxes (beta) | A worker in your sandbox polls a work queue over outbound HTTPS only. Prebuilt workers ship in the `ant` CLI and the Python, TypeScript and Go SDKs | Guides: AWS Lambda MicroVMs, Blaxel, Cloudflare, Daytona, E2B, Fly.io (Sprites), GKE Agent Sandbox, Modal, Namespace, Superserve, Vercel | [Anthropic: self-hosted sandboxes](https://platform.claude.com/docs/en/managed-agents/self-hosted-sandboxes) |
| Claude Agent SDK | Guides | E2B, Daytona, Blaxel, Freestyle (Upstash) | indexes, Upstash |
| Gemini API Managed Agents | Guides | E2B, Cloudflare, Vercel | indexes, [Vercel ecosystem](https://vercel.com/docs/sandbox/ecosystem) |
| LangChain Deep Agents | A sandbox backend only has to implement `execute()`. Deep Agents Code CLI built-ins: LangSmith, AgentCore, Daytona, Modal, Runloop, Vercel. E2B ships via the separate `langchain-e2b` package | Also LangChain guides from Daytona, Vercel, Blaxel and E2B (Deep Agents, LangGraph, Open SWE) | [LangChain: Deep Agents sandboxes](https://docs.langchain.com/oss/python/deepagents/sandboxes.md), [LangChain: remote sandboxes](https://docs.langchain.com/oss/python/deepagents/code/remote-sandboxes.md) (both seen as search-result summaries, not opened), [LangChain blog](https://www.langchain.com/blog/execute-code-with-sandboxes-for-deepagents) |
| Vercel AI SDK | Guides / examples | E2B, Vercel, Blaxel | indexes |
| Mastra | Guides | E2B, Daytona, Vercel, Blaxel, Freestyle (Upstash) | indexes |
| CrewAI | Guides | E2B, Blaxel | indexes |
| Coding agents that rent third-party sandboxes | Cursor Cloud Agents "self-hosted machines"; Devin Outposts | E2B, Vercel, Cloudflare | indexes |
| Eval and RL harnesses | Harbor / Terminal-Bench, Scale AgentEnv, NeMo Gym, OpenEnv, TRL | E2B, Vercel | indexes |
| MCP | A server that controls sandboxes, or MCP servers running inside them | E2B (gateway and skill), Daytona, Blaxel (per sandbox), Fly Sprites, Northflank, Runloop, Namespace, Upstash; Arrakis (open source). Not Modal, Vercel, Cloudflare, Koyeb or Beam (per Upstash) | indexes, Upstash |
| browser-use | — | No sandbox-provider integration page found in the indexes read | (gap) |

#### 1n. Open-source projects

| Project | Isolation | Lifecycle | Networking and secrets | APIs | SDKs | Status | Sources |
|---|---|---|---|---|---|---|---|
| microsandbox (Apache-2.0) | libkrun microVM with its own kernel; Linux KVM, macOS, Windows (WHP) | Fork live sandboxes; save and restore running state; claims boot under 100 ms | Userspace network stack; `public_only` default policy; secrets as placeholders swapped by a host proxy only for allowed hosts | Embeddable library, no daemon; OCI images | Several incl. Go (Rust core) | "Beta"; v0.8.7 (19 Dec); managed cloud option | [microsandbox](https://github.com/superradcompany/microsandbox), [microsandbox secrets](https://docs.microsandbox.dev/security/secrets), [PR #447](https://github.com/superradcompany/microsandbox/pull/447) |
| Arrakis (AGPL-3.0) | Cloud Hypervisor microVM; Linux with `/dev/kvm` only | Snapshot-and-restore "backtracking" | Automatic port forwarding | REST API; VNC and Chrome inside; MCP server | Python | Dormant: last push 2 Jun 2025 | [Arrakis](https://github.com/abshkbh/arrakis) |
| OpenSandbox (Apache-2.0; from Alibaba) | Docker, Kubernetes, or Firecracker "Fast Sandbox" | Full memory + disk pause/resume (Fast Sandbox); 65.3 ms P50 create; up to 800 microVMs per node | Egress modes `dns`, `dns+nft`, `forward`; a Credential Vault for TLS credential injection | `execd`: SSE command streaming, stateful shells, Jupyter contexts, PTY over WebSocket, files, metrics, port proxy | Python, Java/Kotlin, TS, C#, Go | Active; ~18.5k stars; 1.3.2-rc.1 (20 Dec) | [OpenSandbox README](https://github.com/alibaba/OpenSandbox/blob/main/README.md), [OpenSandbox execd](https://github.com/alibaba/OpenSandbox/blob/main/docs/architecture/data-plane/execd.md), [OpenSandbox server config](https://github.com/alibaba/OpenSandbox/blob/main/server/configuration.md) |
| E2B runtime (Apache-2.0) | Firecracker | Snapshot templates, lazy memory loading, pause to object storage, auto-resume on traffic, fork | Host-side egress proxies | Orchestrator, in-VM `envd`, edge proxy | Go (runtime); Python/JS SDKs | Active; single-host "Embed" mode | [e2b-dev/runtime](https://github.com/e2b-dev/runtime) |

#### 1o. Other notable entrants in 2026
- **Freestyle** (YC; Launch HN 6 Apr, 322 points): full KVM VMs with systemd on its own bare metal; forks a running VM's memory with "no more than a 400ms pause"; ~500 ms start; nested virtualization, eBPF and FUSE; built-in multi-tenant git hosting; deny-by-default egress with header injection; TypeScript SDK and CLI — [Launch HN: Freestyle](https://news.ycombinator.com/item?id=47663147), Upstash
- **Tensorlake**: suspend/resume with memory, live migration during maintenance, clone running sandboxes, PTY, a VNC image, BYOC — [Tensorlake update](https://tensorlake.beehiiv.com/p/fastest-agent-sandboxes-are-here), Upstash
- **Upstash Box**: a built-in agent harness (`box.agent.run()` with Claude Code, Codex, OpenCode, Cursor), SSH and PTY, remote MCP, header injection; billed on active CPU with memory free — Upstash
- **Namespace**: microVMs on its own hardware; SSH; ingress URLs with custom domains; "INJECT" credential rules from Vault; Go, TypeScript and gRPC SDKs — Upstash
- **Agent37** (YC F26; Launch HN 12 Oct, 163 points): sells sandboxes at "under 10%" of most providers' cost, averaging $0.37 per sandbox per month, using gVisor on rented Hetzner/OVH bare metal; a full-VM tier costs more; open-source gateway API, managed MCPs, an LLM gateway and a cron API — [Launch HN: Agent37](https://news.ycombinator.com/item?id=50059096)
- **Docker Sandboxes** (HN 10 Aug, 694 points, the most-discussed sandbox story of 2026): microVMs on macOS, Windows and Linux; a host-side proxy swaps a "sentinel credential" for the real one; cloud sandboxes live "1 hour by default, up to 24" and cost "from 0.07 an hour" (21 Dec) — [HN](https://news.ycombinator.com/item?id=49239751), [Docker architecture](https://docs.docker.com/ai/sandboxes/architecture), [Docker blog, 21 Dec](https://www.docker.com/blog/docker-sandboxes-local-vs-cloud/)
- **Alibaba Cloud Agent Sandbox**: its main integration goal is "native compatibility with the E2B SDK" — [Alibaba: migrating from E2B](https://help.aliyun.com/en/agent-sandbox/migrating-from-e2b)

### Inferences
- **Table stakes in December 2026.** These features are offered by nearly all of the nine biggest platforms (E2B, Daytona, Modal, Vercel, Cloudflare, Sprites, Blaxel, Northflank, Beam):
  - custom images from a Dockerfile or OCI image (9 of 9);
  - a preview URL per port (9 of 9);
  - state that outlives a stop: pause, persistence or snapshots (9 of 9);
  - an egress allow-list (9 of 9; Northflank only on BYOC);
  - credential injection (9 of 9);
  - a Python SDK (8 of 9; Cloudflare is TypeScript-only);
  - volumes or bucket mounts (7 of 9);
  - a PTY or interactive shell (at least 6 of 9).
- **Differentiators.** Memory-keeping pause and fork (E2B, Blaxel, Morph, Freestyle, Tensorlake, Daytona VMs). Forking at large scale (Sprites up to 10,000 from one checkpoint). Static egress IPs (Vercel, Modal, Blaxel, Northflank; E2B has none). Windows/macOS desktops (Daytona, Modal). GPUs (Modal, Daytona, Northflank, Beam, Koyeb). Self-hosting (E2B, Beam, OpenSandbox, microsandbox).
- **Where the reader's platform stands.** It is level on start time, exec/files, a browser template and an MCP server. On MCP it is ahead of Modal, Vercel and Cloudflare, which have none per Upstash. Its allow-list is domain-only on 80/443, the same limit E2B has for domains, but E2B also offers IP/CIDR rules and DNS-server allow-lists. It is missing every other table-stakes row above.
- **Trend.** The table-stakes list grew in 2026. Credential injection, persistence by default, webhooks and team SSO were "extras" in 2025 (see section 2a). A new platform is being compared against this December 2026 baseline, not last year's.

### Gaps
- Not verified in the pages read: Modal PTY and SSH; Vercel SSH and custom domains; Cloudflare static IPs, logs and metrics; storage features for Beam, Koyeb, Morph and Together; team features (RBAC, SSO) for Modal, Vercel and Cloudflare sandboxes specifically.
- Many E2B, Daytona, Cloudflare and Blaxel cells come from docs-index page titles, not opened pages. Each title shows that a feature exists, but limits, plan gating and maturity (beta or GA) are often unknown.
- The last ~41k characters of the Daytona index were not read, and the E2B changelog was read only for July-December 2026.
- SOC 2 and HIPAA status comes mainly from vendor-written comparison blogs (Blaxel, Modal, Northflank). Treat it as unverified until checked on each trust center.
- The OpenAI Agents API "environments" page returned 404, so that protocol is taken from E2B's guide only.
- Nothing here was tested hands-on.

## 2. What customers actually ask for and choose on (2026 evidence)

### Takeaway
The strongest signals point to six things. Buyers want (1) security beyond isolation, meaning egress control and keys kept out of the VM; (2) state that lasts: pause/resume, longer sessions and forking; (3) low price and little friction from credits, tiers and concurrency limits; (4) an easy switch, through E2B-compatible APIs and presence in agent-framework provider lists; (5) reliability, including a fallback provider; and (6) compliance (SOC 2, HIPAA BAA), mainly for regulated buyers. The best evidence is that vendors converged on the same features during 2026. E2B's top GitHub requests, Hacker News launch threads and the many "migrate from E2B" guides say the same. No survey data was found.

### Cited Findings

#### 2a. What vendors shipped in 2026 (shared features show demand)
- **Credential injection became nearly universal:**
  - E2B: secrets entered private beta 14 Sep, request transforms went GA 14 Dec, placeholders became random on 21 Dec — [E2B changelog](https://docs.e2b.dev/changelog)
  - Daytona: placeholder secrets swapped by a proxy — [Daytona secrets](https://www.daytona.io/docs/en/secrets.md)
  - Vercel: managed credentials and brokering — [Vercel Sandbox docs](https://vercel.com/docs/vercel-sandbox); Upstash
  - Modal: per-domain secret injection — [Modal networking](https://modal.com/docs/guide/sandbox-networking)
  - Cloudflare: at GA on 13 Apr — [Cloudflare: Sandboxes GA](https://blog.cloudflare.com/sandbox-ga/)
  - Blaxel — Blaxel index. Beam, Northflank, Freestyle, Namespace — Upstash. Fly Sprites "Connectors" — [Fly Sprites](https://fly.io/sprites/)
  - The model companies' own hosted tools do the same: OpenAI hosted containers use "domain-scoped secret injection at egress" — [OpenAI, 11 Mar](https://openai.com/index/equip-responses-api-computer-environment/); Claude Managed Agents adds credentials "at the network boundary" — [Claude Managed Agents](https://claude.com/platform/claude-managed-agents)
- **Persistence by default and long retention:** Vercel persistence went GA, on by default, on 26 May — [Vercel](https://vercel.com/changelog/sandbox-persistence-is-now-ga). E2B paused retention now runs up to 100 years (30 Nov) — [E2B changelog](https://docs.e2b.dev/changelog). Cloudflare snapshots entered beta 30 Sep — [Cloudflare](https://blog.cloudflare.com/faster-agent-sandboxes/). In Sprites 2.0 (15 Dec) a Sprite "starts wherever there is capacity and its disk comes to it" — [Fly](https://fly.io/blog/sprites-2/)
- **Fork / clone:** E2B fork (21 Jul) — [E2B changelog](https://docs.e2b.dev/changelog); Sprites 2.0 forking — [Fly](https://fly.io/blog/sprites-2/); Vercel `fork()` — [Vercel](https://vercel.com/changelog/sandbox-persistence-is-now-ga); Blaxel "Snapshots and forking" — Blaxel index
- **Volumes:** Vercel Drives GA 15 Oct — [Vercel](https://vercel.com/changelog/vercel-drives-is-now-generally-available); E2B volumes (beta) — E2B index; Modal Directory Snapshots (24 Feb) — [Modal](https://modal.com/blog/directory-snapshots-resumable-project-state-for-sandboxes)
- **Static egress IPs:** Vercel Secure Compute — [Vercel](https://vercel.com/docs/vercel-sandbox); Modal Proxies (beta) — [Modal](https://modal.com/docs/guide/proxy-ips); Blaxel dedicated egress gateways — Blaxel index. E2B offers none and added bring-your-own-proxy on 24 Aug instead — [E2B FAQ](https://docs.e2b.dev/faq/egress-ip-ranges), [E2B changelog](https://docs.e2b.dev/changelog)
- **Private URLs by default:** E2B secured every sandbox (21 Sep) and made new projects private (30 Oct) — [E2B changelog](https://docs.e2b.dev/changelog), [E2B restrict public access](https://docs.e2b.dev/network/restrict-public-access). Sprites URLs are private by default — [Fly Sprites](https://fly.io/sprites/)
- **Team and enterprise controls:** E2B workspaces (Sep), Viewer role and OIDC SSO (7 Dec) — [E2B changelog](https://docs.e2b.dev/changelog); Daytona SSO, SCIM, audit logs and API key scopes — Daytona index; Blaxel SAML and directory sync — Blaxel index
- **Webhooks and telemetry:** E2B lifecycle webhooks, events API, metrics and OTel — E2B index; Vercel lifecycle webhooks and Observability tab — [Vercel](https://vercel.com/docs/vercel-sandbox); Daytona webhooks, OTel and agent tracing — Daytona index
- **VM-level features in the guest:** Modal's VM runtime (GA 1 Oct) added Docker, eBPF, systemd, cgroups and custom mounts after gVisor needed "workarounds at every layer" — [Modal VM Sandboxes](https://modal.com/blog/vm-sandboxes-agent-computers). Vercel allows "system-privileged processes" (Docker, VPN, FUSE) — [Vercel](https://vercel.com/docs/vercel-sandbox). Freestyle sells nested virtualization, eBPF and FUSE — [Launch HN](https://news.ycombinator.com/item?id=47663147)
- **Hosted agent APIs that use third-party sandboxes:** OpenAI Agents API (preview; E2B guide 14 Sep) — [E2B](https://docs.e2b.dev/agents/openai-agents-api); Gemini Managed Agents — Vercel/E2B/Cloudflare indexes; Claude Managed Agents self-hosted sandboxes — [Anthropic](https://platform.claude.com/docs/en/managed-agents/self-hosted-sandboxes)

#### 2b. Most-reacted issues on E2B's GitHub (first page, sorted by thumbs-up, read 26 Dec)
- #1160 "Credential/Secret Brokering for HTTP(S) Requests" (feature; closed 15 May 2026, then shipped as secrets) — [issue](https://github.com/e2b-dev/E2B/issues/1160)
- #985 "Request to add the golang sdk" (feature; still open since 22 Oct 2025) — [issue](https://github.com/e2b-dev/E2B/issues/985)
- #879 "E2b is not honoring timeout" (bug; closed 13 Jan 2026) — [issue](https://github.com/e2b-dev/E2B/issues/879)
- #928 "Sandbox clone functionality" (feature; closed 15 May 2026; fork shipped 21 Jul) — [issue](https://github.com/e2b-dev/E2B/issues/928)
- Also on page 1: #1034 `AsyncCommandHandle.kill()` blocks (open); #1061 "can e2b support on k8s" (open); #560 date dataframe columns fail to serialize in the code interpreter (open); #817 question about autoPause; #1032 Dockerfile WORKDIR overwritten by the template builder — [E2B issues by reactions](https://github.com/e2b-dev/E2B/issues?q=is%3Aissue%20sort%3Areactions-%2B1-desc)
- Caveat: the page did not show reaction counts, so the order is GitHub's sort, not a measured count. 440 issues in total; only page 1 was read.

#### 2c. Hacker News: what commenters asked for
- **Agent37 launch, 12 Oct** — [thread](https://news.ycombinator.com/item?id=50059096)
  - Why people chose or left providers: Daytona credits are "close to useless given their restrictions until you hit tier 3" (alasano). Others self-host sandboxes on Proxmox or want a backup setup to avoid lock-in.
  - What they asked for:
    - a persistent "tmux I can ssh into" (stillpointlab);
    - scoped, short-lived credentials (talkarimli);
    - "The host isolation everyone is comparing on price is not the hard problem" — egress and credential controls are (ekorondy);
    - "What's your turn around time to sign a BAA?" (ghm2180) and SOC 2 status;
    - PayPal payments (bambax);
    - how agents with outbound connections (Telegram polling) wake up;
    - how state survives restarts;
    - a cheap check before waking an agent on cron;
    - burst capacity and 429 errors;
    - cold-start latency.
  - Doubts: several commenters questioned gVisor's security compared with VMs.
- **Freestyle launch, 6 Apr** — [thread](https://news.ycombinator.com/item?id=47663147)
  - Asks:
    - pay-as-you-go with no subscription, and live RAM scaling (tomComb);
    - pause/resume with state intact, and what idle costs;
    - Kubernetes (KIND) inside a VM; eBPF/XDP; nested virtualization;
    - forking to explore UI states automatically (TheTaytay);
    - protection against prompt injection and credential exposure;
    - Windows, which most providers lack.
  - Complaints: "50 concurrent VMs is not a lot" (_pdp_); Fly Sprites "have been weird lately" (tomComb); closed-source SaaS sandboxes are a poor choice (jFriedensreich); agents are "too expensive" to run (holoduke).
  - Founders' pitch: memory fork, ~500 ms start, a full VM with systemd, nested virtualization, git hosting, and own hardware for lower cost.
- **Top 2026 HN stories about agent sandboxes** — [Algolia query](https://hn.algolia.com/api/v1/search?query=sandbox%20agents&tags=story&numericFilters=created_at_i%3E1767225600,points%3E40&hitsPerPage=40):
  - Docker Sandboxes, 694 points / 396 comments (10 Aug) — [HN](https://news.ycombinator.com/item?id=49239751)
  - Freestyle launch, 322 points (6 Apr)
  - "Firecracker vs. GVisor for AI Agent Sandboxes" (an E2B article), 217 points (23 Dec) — [HN](https://news.ycombinator.com/item?id=51028083)
  - Tilde.run, "agent sandbox with a transactional, versioned filesystem", 205 points (6 May) — [HN](https://news.ycombinator.com/item?id=48037724)
  - "The agent harness belongs outside the sandbox", 182 points (2 May) — [HN](https://news.ycombinator.com/item?id=47990675)
  - Agent37 "low-cost agent sandboxes", 163 points (12 Oct)
- **Earlier 2026 complaints (from the 22 Dec notes):**
  - A startup uses Daytona as a fallback "in case Modal experiences an outage" and calls Daytona's concurrency limits "very stringent" (Aug) — [HN](https://news.ycombinator.com/item?id=49158840)
  - Providers charge "50x what the CPU is worth" (Jul) — [Hacker Approved: E2B](https://hackerapproved.com/p/e2b/)
  - At the Sprites launch: sparse docs, a Sprite running 23 hours despite auto-sleep, "extremely expensive" (Jan) — [HN](https://news.ycombinator.com/item?id=46634450)

#### 2d. Switching: E2B's API is the de-facto standard
- Vercel publishes a migration guide from E2B. It maps E2B templates to images and replaces pause/resume with persistent sandboxes — [Vercel: migrate from E2B](https://vercel.com/kb/guide/migrate-from-e2b-to-vercel-sandbox)
- Alibaba Cloud's Agent Sandbox aims for "native compatibility with the E2B SDK". Its Function Compute sandbox suggests changing only the connection settings first — [Alibaba Agent Sandbox](https://help.aliyun.com/en/agent-sandbox/migrating-from-e2b), [Alibaba Function Compute](https://help.aliyun.com/en/functioncompute/migrating-from-e2b)
- Blaxel publishes a "migrate-from-e2b" agent skill — [skills.sh](https://skills.sh/blaxel-ai/agent-migration-skills/migrate-from-e2b). Agent37 describes a staged cutover from E2B — [Agent37 docs](https://www.agent37.com/docs/agents-api/migrate-from-e2b). Synapse offers an E2B compatibility layer ("change one import") — [Synapse](https://synapse-run.github.io/cell/getting-started/migrating-from-e2b/). Novita publishes a migration checklist for E2B-compatible sandboxes — [Novita](https://blogs.novita.ai/e2b-compatible-sandbox-migration-questions/)
- No first-person "why we moved from X to Y" post was found. The search returned only vendor migration guides.

#### 2e. Independent tests: what evaluators measure
- GIC/Cofounder ran 13,000+ test sandboxes across 13 providers and rated them on speed, reliability and cost (Nov) — [Cofounder research](https://cofounder.co/research/sandbox-providers)
- AIMultiple measured cold start, burst behaviour, resume after a 1-hour pause, and a real clone/install/build/test workload (pub. 16 Dec) — [AIMultiple](https://aimultiple.com/ai-agent-sandbox)
- Pydantic measured time from a new session to the result of `1+1` (Nov) — [pydantic/sandbox-benchmarks](https://github.com/pydantic/sandbox-benchmarks)
- Caveats: ComputeSDK takes provider sponsorship — [AI Sandbox Hunt](https://aisandboxhunt.com/benchmarks). Blaxel's terms forbid publishing benchmarks of Blaxel — [ColdTally](https://coldtally.com/startup-times/)

#### 2f. Compliance asks
- Vendor-written comparisons claim SOC 2 Type II for E2B, Daytona (report dated 28 Jul 2026), Modal, Northflank and Blaxel (plus ISO 27001), with HIPAA BAAs on Enterprise plans or as an add-on — [Blaxel SOC 2 roundup](https://blaxel.ai/blog/soc-2-compliant-sandbox-providers), [Blaxel HIPAA roundup](https://blaxel.ai/blog/best-hipaa-compliant-ai-sandboxes-baa), [Northflank blog](https://northflank.com/blog/best-enterprise-ai-sandbox-platforms) (all written by competitors)
- On HN, buyers asked a brand-new vendor for a BAA and its SOC 2 status, and one said regulated teams need deployments in an isolated environment — [Agent37 thread](https://news.ycombinator.com/item?id=50059096), [Freestyle thread](https://news.ycombinator.com/item?id=47663147)

#### 2g. Price sensitivity and a low-cost segment
- Agent37's whole pitch is price ("under 10%" of most providers; $0.37 per sandbox per month on average; free personal-agent plan costing it $0.05-0.10 per user per month) — [Agent37 thread](https://news.ycombinator.com/item?id=50059096)
- Other low price points:
  - Beam spot $0.0063 per vCPU-hour — [Beam pricing](https://www.beam.cloud/pricing)
  - Northflank $0.01667 per vCPU-hour — [Northflank pricing](https://northflank.com/pricing)
  - DigitalOcean MicroVMs $0.022 per vCPU-hour in preview — [The Beat (secondary)](https://thebeat.dev/deep-dives/everyone-wants-to-sell-agents-a-computer/)
- The reader's memory-minute credits resemble Blaxel's memory-only price ($0.0000115 per GB-second, CPU included) — [Blaxel pricing](https://blaxel.ai/pricing)
- Counter-signal (secondary sources): infrastructure is "roughly 3 to 8%" of a typical agent run's cost, and an average sandbox keeps its CPUs busy only ~15% of the time — [The Beat](https://thebeat.dev/deep-dives/everyone-wants-to-sell-agents-a-computer/)
- About 70% of Daytona's revenue reportedly comes from AI labs' post-training (RL) — [The Beat](https://thebeat.dev/deep-dives/everyone-wants-to-sell-agents-a-computer/)

### Inferences
- **Ranked by strength of evidence, buyers choose on:**
  1. Keys and egress control. All the leading vendors shipped it, it was E2B's top feature request, and HN buyers say it matters more than isolation.
  2. State. Persistence by default (Vercel), memory pause (E2B, Blaxel), fork (E2B request #928, Sprites 2.0) and longer sessions.
  3. Price and friction. Agent37's traction, complaints about Daytona's tiers and "50 is not a lot", and asks for pay-as-you-go and PayPal.
  4. Easy switching and distribution. E2B-compatible APIs, and the provider lists in the OpenAI, Anthropic and LangChain frameworks.
  5. Reliability. Teams keep fallback providers.
  6. Compliance. It mostly gates enterprise deals.
- **Much of 2026's feature work was enterprise plumbing** (SSO, SCIM, roles, audit logs, invoices with tax IDs). That shows what larger paying customers need. A first small developer customer is less likely to require it, apart from scoped API keys and basic team access.
- **Two different buyer groups exist.** One pays for price (personal agents and hobby agents, the OpenClaw-style crowd that Agent37 serves). The other pays for features and trust (agent startups, AI labs). A small new platform has to pick one for its first customer, because the must-have list differs: the cheap segment needs long-lived, wake-on-message boxes at very low cost, while the feature segment needs the table stakes in section 1.

### Gaps
- No quantitative survey of buyer criteria was found. The ranking above comes from what vendors shipped and what commenters said.
- The HN threads were summarised by a fetch tool; who wrote which nested reply is best-effort. Reddit was not searched.
- E2B reaction counts were not visible, and only page 1 of 440 issues was read. Other vendors' issue trackers were not checked.
- No first-person "we switched from X to Y" engineering posts were found for 2026.

## 3. Ranked gaps for winning a first paying developer customer

### Takeaway
To win a first paying developer customer, six gaps are must-haves: (1) real billing with payments, (2) a Python SDK, (3) templates from a Dockerfile, (4) preview URLs per port, (5) pause/resume with sessions longer than 1 hour, and (6) credential injection. Next come the should-haves: an interactive terminal and SSH, framework plug-ins, webhooks and metrics, volumes, fork, team accounts with scoped keys, fixed-IP egress, surviving a host shutdown, an E2B-compatible API, and an agent-ready template. The volunteer-machine cheap tier, desktops, GPUs and compliance can wait. Several important gaps are not on the reader's own list: longer sessions, fork, webhooks/metrics, team roles, E2B compatibility, richer egress rules, an agent-ready template, and reliability basics.

### Cited Findings
How common each candidate gap is in the market, and the demand evidence. Details and sources are in sections 1 and 2. The "In list?" column says whether the brief already named it.

| Gap | In list? | Who offers it (Dec 2026) | Demand evidence | Key sources |
|---|---|---|---|---|
| Real billing: card payment, prepaid credits, usage page, invoices, spend caps | Yes | Every vendor bills per second or minute. Free credit: E2B $100 one-time, Daytona $200, Blaxel up to $200, Modal $30/month, Northflank free plan up to $20/month, Vercel Hobby free quotas. Spend controls at Daytona ("Spending") and E2B (billing limits). Invoices with tax IDs at E2B (7 Dec). Top-up tiers at Blaxel | Asks for pay-as-you-go without a subscription, and for PayPal | [E2B pricing](https://e2b.dev/pricing), [Daytona pricing](https://www.daytona.io/pricing), [Blaxel pricing](https://blaxel.ai/pricing), [Modal pricing](https://modal.com/pricing), [Northflank pricing](https://northflank.com/pricing), [Vercel pricing](https://vercel.com/docs/vercel-sandbox/pricing), [E2B changelog](https://docs.e2b.dev/changelog), [Freestyle HN](https://news.ycombinator.com/item?id=47663147), [Agent37 HN](https://news.ycombinator.com/item?id=50059096) |
| Python SDK | Yes | All major vendors except Cloudflare | OpenAI's sandbox-provider contract is a set of Python classes; LangChain Deep Agents and most agent frameworks are Python-first | Table 1h, [OpenAI custom providers](https://openai.github.io/openai-agents-python/sandbox/custom-providers/) |
| Templates from Dockerfile / OCI image | Yes | All 13 platforms in table 1g | E2B issues about Dockerfile builds (#1032) and v2 templates (#1024) show heavy use | Table 1g, [E2B issues](https://github.com/e2b-dev/E2B/issues?q=is%3Aissue%20sort%3Areactions-%2B1-desc) |
| Preview URL per port (private by default) | Yes | All 13 platforms in table 1d | App builders are a big paying group: v0 runs on Vercel Sandbox; Vercel's KB shows a "v0-style app builder" with live preview; Lovable is a Modal sandbox user | [Vercel GA changelog](https://vercel.com/changelog/vercel-sandboxes-ga), [Vercel ecosystem](https://vercel.com/docs/sandbox/ecosystem), [Modal directory snapshots](https://modal.com/blog/directory-snapshots-resumable-project-state-for-sandboxes) |
| Pause/resume (+ auto-pause on idle, resume on request) | Yes (auto-pause/resume-on-request not named) | Memory kept: E2B, Blaxel, Morph, Daytona VMs, Freestyle, Tensorlake. Files only: Vercel, Cloudflare, Sprites. None: Koyeb; Modal has snapshots only | HN asks about pause/resume, idle cost, state after restarts and waking agents; E2B autoPause question #817 | Table 1b, section 2c |
| Sessions longer than 1 h | No | E2B 24 h on Pro (resets on pause); Vercel 24 h per session, unbounded overall; Modal 24 h; no cap at Daytona, Sprites, Blaxel, Northflank, Freestyle; Docker cloud up to 24 h | E2B's 24 h cap is a cited complaint | Table 1b, [Hacker Approved](https://hackerapproved.com/p/e2b/) |
| Credential injection | Yes | 9 of the 9 biggest, plus OpenAI, Anthropic, Codex and Docker | E2B's top feature issue (#1160); HN: egress and credentials are "the hard problem" | Table 1d, sections 2a-2c |
| PTY + SSH | Yes (terminal); SSH not named | PTY: E2B, Daytona, Cloudflare, Blaxel, Runloop, Tensorlake, Upstash, Freestyle. SSH: E2B, Daytona, Cloudflare, Sprites, Runloop, Freestyle, Namespace, Upstash | "a persistent tmux I can ssh into" | Table 1e, [Agent37 HN](https://news.ycombinator.com/item?id=50059096) |
| Framework plug-ins | Yes | OpenAI Agents SDK built-ins: 7 vendors. Anthropic self-hosted guides: 11 platforms. Deep Agents built-ins: 6 | These lists are where developers pick a provider | Table 1m |
| Webhooks, events, logs and metrics API | No | E2B, Daytona, Vercel, Blaxel (signals), Cloudflare (stop hook) | The OpenAI Agents API and Claude Managed Agents flows are driven by webhooks | Table 1i, [E2B: OpenAI Agents API](https://docs.e2b.dev/agents/openai-agents-api) |
| Persistent volumes / bucket mounts | Yes | E2B (beta), Daytona, Modal, Vercel (GA), Cloudflare, Blaxel, Northflank | No direct ask found; widely shipped | Table 1c |
| Fork / clone | No | E2B, Vercel, Sprites (up to 10,000), Daytona VMs, Blaxel, Morph, Freestyle, Tensorlake, Beam | E2B request #928; HN: fork to explore UI states; RL labs are ~70% of Daytona revenue (secondary) | Tables 1b, 2b-2c, 2g |
| Team accounts: roles, scoped API keys (SSO later) | No | E2B, Daytona and Blaxel all have roles and SSO; Daytona has key scopes | E2B shipped a Viewer role and OIDC SSO on 7 Dec | Table 1l |
| Fixed-IP egress | Yes | Vercel, Modal (Team+, beta), Blaxel, Northflank ($15/month), Fly Machines ($0.005/h). E2B: none on any plan | No direct ask found. E2B's FAQ answer suggests it gets asked | Table 1d, [E2B egress FAQ](https://docs.e2b.dev/faq/egress-ip-ranges) |
| Survive host shutdown / resume elsewhere | Yes | Sprites 2.0 (the disk follows the Sprite), Tensorlake live migration, E2B pause to object storage, Cloudflare snapshots in R2. Blaxel warns standby data has "low durability" | No direct ask found | [Sprites 2.0](https://fly.io/blog/sprites-2/), [e2b-dev/runtime](https://github.com/e2b-dev/runtime), [Blaxel blog](https://blaxel.ai/blog/persistent-ai-sandboxes-blaxel) |
| E2B-compatible API | No | Alibaba Agent Sandbox, Synapse, Novita. Migration guides from Vercel, Blaxel, Agent37 | Section 2d | Section 2d |
| Richer egress rules (CIDR, deny lists, other ports, DNS) | No | E2B (IP/CIDR, DNS-server allow-lists), Daytona (CIDR + domain), Modal (domain/CIDR, changes at runtime), Beam (up to 64 rules), Blaxel and Sprites (method/path rules) | No direct ask found | Table 1d |
| Agent-ready template (agent CLIs preinstalled) + Docker inside | No | Vercel universal image with coding agents, plus Docker allowed; Koyeb default image with agent CLIs; Sprites with Claude Code; E2B Claude Code and Docker templates; Upstash `box.agent.run()` | HN asks to run K8s/KIND inside the VM, and for eBPF and nested virtualization | Table 1g, 1o, [Freestyle HN](https://news.ycombinator.com/item?id=47663147) |
| Reliability basics: status page, retry hints, idempotent create, tags/metadata | No | E2B: idempotency keys (2 Nov), `Should-Retry` hints (26 Oct), automatic 429 retries (14 Sep). Modal tags, Vercel tags, E2B metadata | HN asks about burst 429s; teams keep fallback providers | [E2B changelog](https://docs.e2b.dev/changelog), [Agent37 HN](https://news.ycombinator.com/item?id=50059096), [HN 49158840](https://news.ycombinator.com/item?id=49158840) |
| Code interpreter with charts | No | E2B (charts, contexts, 6 languages), Daytona (stateful), Cloudflare (contexts), OpenSandbox (Jupyter) | E2B issue #560 (dataframe serialization) shows use | Table 1f |
| Desktop / VNC, live view | No | E2B Desktop, Daytona (Linux/Windows/macOS), Modal Windows (beta), Morph remote desktop, Tensorlake, Arrakis | HN: Windows is missing from most providers | Table 1e, [Freestyle HN](https://news.ycombinator.com/item?id=47663147) |
| Custom domains for previews | No | E2B, Cloudflare, Modal (beta, Team+), Blaxel, Namespace, Daytona (custom preview proxy) | — | Table 1d |
| SOC 2 / HIPAA BAA | No | Claimed by E2B, Daytona, Modal, Northflank, Blaxel, Tensorlake | HN asks for a BAA and SOC 2 even from a brand-new vendor | Section 2f |
| Cheap tier on volunteer machines | Yes | No leader uses volunteer hardware. Low-cost entrants: Agent37 (gVisor on rented bare metal), Beam spot, DigitalOcean MicroVMs | HN doubts about gVisor security; "50x what the CPU is worth" | Section 2g |
| GPUs, Windows/macOS, more regions | No | GPUs: Modal, Daytona, Northflank, Beam, Koyeb. Windows: Daytona, Modal. Regions: Vercel 19, Cloudflare global | — | Tables 1e, 1j |
| Filesystem watch, git helpers, LSP, Go SDK, BYOC, schedules | No | Watch: E2B, Cloudflare. Git: Daytona, Cloudflare (E2B deprecated its git module). LSP: Daytona. Go SDK: Daytona, Modal, Sprites, Blaxel (E2B request #985 still open). BYOC: E2B, Northflank, Blaxel, Beam. Schedules: Blaxel, Agent37 cron | — | Tables 1f, 1h, 1k |

Internal context (not web, used only for the effort hints below): the 22 Dec notes say the platform's Firecracker labs already "snapshot after setup, restore copies" and run "commands and terminals over vsock". Its VPS product already copies disks to S3, restarts elsewhere, and has fixed egress IPs through WireGuard gateways — local file `research_notes/Cloud VMs for AI agents/agent_products.md` (section 1, Inferences).

### Inferences
**Must-have: without these, a developer is unlikely to pay.**
1. **Real billing with payments** (in list). There is no "paying" customer without it. The market norm is pay-as-you-go per second or minute, a free starting credit ($100-$200 one-time or ~$30/month), prepaid top-ups, a usage page, spend caps with alerts, and invoices. Memory-only pricing has a precedent (Blaxel), so the memory-minute meter can stay. Offer no-subscription pay-as-you-go, which HN buyers ask for. Payment rails are covered in the sibling notes `payments_pakistan.md` and `metering_engineering.md`.
2. **Python SDK** (in list). Every major vendor except Cloudflare has one, and the OpenAI Agents SDK provider contract is Python, so a TypeScript-only platform cannot enter that list. Mirroring E2B's method names (see item 15) would make switching easy.
3. **Templates from a Dockerfile / OCI image, with build logs and version tags** (in list). Offered by all 13 platforms. With only 4 fixed templates, most real agents cannot install their tools. The usual flow is: build the image, boot it, run a "ready" check, then snapshot it (E2B ready commands; Lambda MicroVMs use the same image-then-snapshot model, per the 22 Dec notes).
4. **Preview URLs per port, private by default with a token** (in list). Offered by all 13 platforms. They are required by app-builder agents (v0-style), the clearest paying use case. The common design routes `{port}-{sandboxId}.{domain}` through an edge proxy (Daytona's architecture), which can also wake a paused sandbox on traffic (E2B's client proxy).
5. **Pause/resume, auto-pause when idle, resume on request, and sessions beyond 1 hour** (pause in list; the other three are **not**). A 1-hour hard cap is below everyone except E2B Hobby. Keeping files is the minimum (Vercel, Cloudflare). Keeping memory is the stronger offer (E2B, Blaxel). The platform already snapshots Firecracker VMs for templates (internal note), so memory pause is an extension of existing work, not new research. Snapshots should go to object storage, which also unlocks item 13.
6. **Credential injection** (in list). All nine of the biggest platforms have it, it was E2B's top feature request, and buyers call it "the hard problem". Extend the existing allow-list proxy: put a placeholder in the env var and swap it for the real value only in HTTPS headers, only for allowed hosts. Daytona's documented limits (headers only, no bodies, no plain HTTP) are a sensible first scope. It is also a precondition for any volunteer tier (item 22), because the real keys must stay on machines the platform controls.

**Should-have: needed to keep a first customer, and to win the next few.**
7. **Interactive terminal (PTY) and SSH** (terminal in list; **SSH not**). Table stakes for coding agents and for a human to take over. The labs already run terminals over vsock (internal note), so the PTY should be low effort.
8. **Framework plug-ins** (in list). In order of effort:
   - a LangChain Deep Agents backend (only `execute()` is needed);
   - a Claude Managed Agents guide (Anthropic's prebuilt worker runs inside the sandbox and needs only outbound HTTPS);
   - an OpenAI Agents SDK client (Python; needs item 2);
   - OpenAI Agents API and Gemini guides;
   - Vercel AI SDK and Mastra examples.
   These lists are where developers choose providers.
9. **Webhooks, events, logs and metrics API** (**not in list**). Needed to run sandboxes in production. The OpenAI Agents API and Claude Managed Agents flows start sandboxes from webhooks. E2B, Daytona and Vercel all have them.
10. **Persistent volumes and S3 bucket mounts** (in list). Offered by 7 of the 9 biggest. Lets data outlive a sandbox and lets several sandboxes share datasets.
11. **Fork / clone** (**not in list**). It is cheap once snapshots exist: restore N copies. It serves RL/eval fan-out (the biggest revenue pool, per Daytona) and "explore many paths" agents. It was E2B's second big feature request.
12. **Team accounts, roles and scoped API keys** (**not in list**). A paying startup has more than one engineer. E2B added a read-only role in December; Daytona has key scopes. SSO/SCIM can wait for enterprise deals.
13. **Survive a host shutdown** (in list). With snapshots in object storage, a sandbox can resume on another trusted machine. Sprites 2.0 and Tensorlake show the target. Even Blaxel admits its standby data has "low durability", so being honest about it is fine at first. The VPS disk-copy work is reusable (internal note).
14. **Fixed-IP egress through the existing gateways** (in list). A real differentiator: E2B has none, and Vercel and Modal limit it to higher plans. It matters to agents calling IP-allow-listed company APIs. It should be cheap here because WireGuard gateways with fixed IPs already exist (internal note).
15. **E2B-compatible API** (**not in list**). This is a strategic option rather than a feature. Alibaba, Synapse and Novita sell "change one import" compatibility, and the E2B SDKs are Apache-2.0. It would give Python and JS SDKs and E2B's many framework guides almost for free. The risk is that E2B changes its protocol often (v2 create/connect endpoints on 21 Sep), so the compatibility layer needs upkeep.
16. **Agent-ready template and Docker inside the sandbox** (**not in list**). Preinstall Claude Code, Codex and OpenCode, as Vercel, Koyeb, Sprites and E2B do. Also check that Docker, systemd and FUSE work in the Firecracker guest: coding agents run `docker compose` tests, and Modal moved to VMs for exactly this.
17. **Richer egress rules and reliability basics** (**not in list**). Add CIDR allow/deny, ports other than 80/443, deny lists and DNS controls, changeable at runtime. Add a public status page, retry hints on 429s, idempotent create, and tags/metadata. Each is small. Together they make the platform look production-ready.

**Nice-to-have: later or segment-specific.**
18. **Code interpreter with stateful contexts and charts** (**not in list**): only for data-analysis agents (E2B's flagship use case).
19. **Desktop/VNC with live view and takeover** (**not in list**): for computer-use agents. The browser template and screenshot tool cover part of this today.
20. **Custom domains for preview URLs** (**not in list**): for white-label app builders.
21. **SOC 2 (then HIPAA BAAs)** (**not in list**): gates enterprise and regulated buyers, not a first small customer. Start a readiness checklist early, because even brand-new vendors get asked.
22. **Cheap tier on volunteer machines** (in list): a real low-price segment exists (Agent37). But buyers doubt weaker isolation, and the RL segment needs reliable bursts. Build it after items 5, 6 and 13, so state lives off-host and keys stay on platform machines.
23. **GPUs, Windows/macOS, more regions** (**not in list**): several leaders (E2B, Vercel, Cloudflare, Sprites, Blaxel) win without GPUs. A South/Central Asia region could be a niche (22 Dec notes).
24. **Filesystem watch, git helpers, LSP, Go SDK, BYOC/self-host, schedules** (**not in list**): small or niche. E2B even deprecated its git module.

**Which first customer needs what (inference):**
- App builder: items 3, 4, 5, 10, 20.
- Coding agent: 3, 5, 6, 7, 16, 8.
- Data-analysis agent: 2, 3, 18, 10.
- RL / eval lab: 11, 2, high concurrency, reliability (17).
- Personal always-on agent (cheap segment): 5 (long-lived with wake-on-message), 1 (very low price), 22.

### Gaps
- Effort hints depend on internal notes about labs (vsock terminals, snapshot-restore) and the VPS (S3 disk copy, WireGuard gateways). Whether that code can be reused for sandboxes was not checked in the code base.
- Whether Docker, systemd and FUSE already work inside the platform's Firecracker guests is unknown. It matters for item 16.
- Which segment the first customer will come from is unknown, so the order inside "should-have" may change once a real prospect is known.
- Billing mechanics (metering accuracy, payment rails available locally, refunds) are covered by the sibling researchers' notes in this folder and were not re-researched here.
- No survey data exists to weight the items. The ranking combines how widely each feature is shipped, HN and GitHub asks, and judgement.
