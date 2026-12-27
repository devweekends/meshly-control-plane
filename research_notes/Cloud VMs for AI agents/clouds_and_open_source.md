# Agent sandboxes and code-execution offerings: big clouds, AI model providers, and open-source stacks (as of 22 December 2026)

## Key question 1 — (a) Big clouds: isolation, start time, max session length, persistence, network policy, pricing, limits, regions

### Takeaway
Every big cloud now sells a "sandbox per agent session" product. They all use VM-grade isolation (Firecracker-style microVMs, Hyper-V, Nitro, or gVisor), start sessions from snapshots or warm pools, cap a running compute lifetime at about 8 hours (longer on "instance" tiers), keep durable state separately (session storage, snapshots, volumes), and block outbound traffic by default. Compute prices sit at roughly $0.085–0.15 per vCPU-hour plus $0.009–0.02 per GB-hour. 2026 brought three new primitives: AWS Lambda MicroVMs (June), AWS Nitro Sandboxes (November), and Google's Agent Substrate (May; 1.0 and donated to CNCF by November). Each one runs per-session VMs or gVisor sandboxes on shared hosts, snapshots idle sessions, and resumes them in under a second.

### Cited Findings

#### AWS — Amazon Bedrock AgentCore (Runtime, Code Interpreter, Browser)
- AgentCore Runtime offers two compute types: "microVMs (serverless, consumption-based) and Instances (EC2 instance cost plus a management fee)". On Instances, "sessions persist up to 14 days, and you can co-locate multiple agents on a single instance", and EBS volumes are billed even while a session is stopped (pricing page, accessed 22 Dec 2026) — [AWS AgentCore pricing](https://aws.amazon.com/bedrock/agentcore/pricing/)
- Isolation: "Each session in AgentCore Runtime receives its own dedicated microVM with isolated compute, memory, and filesystem resources... After session completion, the entire microVM is terminated and memory is sanitized" — [AgentCore runtime sessions](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/runtime-sessions.html). The pages I read say "microVM" but do not name the hypervisor.
- Lifecycle: the idle timeout defaults to 900 s and the max lifetime to 28,800 s (8 h). The range is 60–28,800 s on microVMs and 60–1,209,600 s (14 days) on Instances. "The session itself can persist beyond this with a new instance provisioned" — [AgentCore lifecycle settings](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/runtime-lifecycle-settings.html)
- After a stop, the next invoke with the same session ID provisions a new microVM. If session storage is configured, "filesystem data at the configured mount path persists across stop/resume cycles". `InvokeAgentRuntimeCommand` runs "deterministic shell command execution within the same session" — [AgentCore runtime sessions](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/runtime-sessions.html)
- Managed session storage is "currently in public preview" and "not charged during public preview" — [AWS AgentCore pricing](https://aws.amazon.com/bedrock/agentcore/pricing/). Limits: 1 GB per session and ~50 MB of filesystem metadata (~100,000–200,000 files) — [AgentCore quotas](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/bedrock-agentcore-limits.html)
- Invocation limits: 15-minute synchronous request timeout, 100 MB payload, 60-minute streaming/WebSocket, and async jobs of 8 h on microVMs or 14 days on Instances — [AgentCore quotas](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/bedrock-agentcore-limits.html)
- Prices (pricing page, accessed 22 Dec 2026):
  - Runtime microVMs v2 x86: $0.1505 per vCPU-hour and $0.0199 per GB-hour on consumption; $0.1176 and $0.0156 on committed baseline.
  - Runtime microVMs v2 Arm: $0.1276 and $0.0169 on consumption; $0.0997 and $0.0132 on committed baseline.
  - Browser and Code Interpreter: $0.0895 per vCPU-hour and $0.00945 per GB-hour.
  - Billing is per second with a 1-second minimum and a 128 MB memory minimum. CPU is free during I/O wait, and "Idle memory is reclaimed automatically in Runtime v2 after 120 seconds".
  - Browser profiles in S3 are billed starting 15 April 2026.
  - Source: [AWS AgentCore pricing](https://aws.amazon.com/bedrock/agentcore/pricing/)
- Browser quotas: 1 vCPU/4 GB per session (not adjustable), 1,000 concurrent sessions per account by default, 10 GB disk, one automation stream and one live-view stream per session, and up to 10 extensions — [AgentCore quotas](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/bedrock-agentcore-limits.html)
- Code Interpreter:
  - Quotas: 2 vCPU/8 GB per session, 10 GB disk, async commands up to 8 h — [AgentCore quotas](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/bedrock-agentcore-limits.html)
  - Sessions default to 900 s and can be set up to 8 h. Session data has a 30-day retention TTL, and each tool session runs in a dedicated microVM — [AgentCore Code Interpreter sessions](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/code-interpreter-session-characteristics.html)
  - Files: inline uploads up to 100 MB, and up to 5 GB via S3. It offers "internet access" and configurable "network modes" — [AgentCore Code Interpreter](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/code-interpreter-tool.html)

#### AWS — Lambda MicroVMs (new, announced 22 June 2026)
- A "new serverless compute primitive within AWS Lambda... to run code generated by users or AI in isolated, stateful execution environments", powered by Firecracker. Each session runs in its own MicroVM "with no shared kernel" — [AWS News Blog, 22 Jun 2026](https://aws.amazon.com/blogs/aws/run-isolated-sandboxes-with-full-lifecycle-control-aws-lambda-introduces-microvms/)
- "Image-then-launch" model:
  - You supply a Dockerfile plus a code zip in S3. Lambda builds and initializes the environment, then takes a Firecracker snapshot of memory and disk.
  - Launches and idle resumes restore from that snapshot.
  - Runtime is up to 8 h total. A MicroVM can be suspended with memory and disk intact, either automatically after an idle window or by API call.
  - Source: [AWS News Blog](https://aws.amazon.com/blogs/aws/run-isolated-sandboxes-with-full-lifecycle-control-aws-lambda-introduces-microvms/)
- Launch scope: regions us-east-1, us-east-2, us-west-2, eu-west-1 and ap-northeast-1; ARM64 only; "up to 16 vCPUs, 32 GB of memory, and 32 GB of disk per MicroVM" — [AWS News Blog](https://aws.amazon.com/blogs/aws/run-isolated-sandboxes-with-full-lifecycle-control-aws-lambda-introduces-microvms/)
- Sizing and networking:
  - The default baseline is 2 GB/1 vCPU (configurable up to 8 GB/4 vCPU) and scales vertically "by up to 4x automatically". AWS says you can "launch several hundred within a minute".
  - Each MicroVM gets a dedicated HTTPS endpoint (HTTP, WebSocket, gRPC). Outbound internet works by default, and VPC access goes through a new "Lambda Network Connector".
  - Source: [AWS Compute Blog, 10 Jul 2026](https://aws.amazon.com/blogs/compute/announcing-lambda-microvms-serverless-compute-environments-with-vm-level-isolation-and-near-instant-startup/)
- The guest OS is Amazon Linux 2023. States: PENDING → RUNNING → SUSPENDING/SUSPENDED → TERMINATED. A `/ready` hook gates the snapshot and a `/run` hook generates per-instance unique data after restore — [Lambda MicroVMs concepts](https://docs.aws.amazon.com/lambda/latest/dg/microvms-how-it-works.html)
- Prices (Arm, us-east-1; derived by the fetch tool from the pricing page's worked examples, so confirm before use):
  - Compute: $0.0000276944 per vCPU-second (≈$0.0997 per vCPU-hour) and $0.0000036667 per GB-second (≈$0.0132 per GB-hour).
  - Snapshots: $0.0038/GB to write and $0.00155/GB to read.
  - Image and suspended storage: $0.08/GB-month. Image storage has a 1-week minimum. There is no compute charge while suspended (up to 8 h).
  - Source: [AWS Lambda pricing](https://aws.amazon.com/lambda/pricing/)
- AWS documents Lambda MicroVMs as a sandbox for Claude Managed Agents self-hosted sandboxes:
  - A `session.status_run_started` webhook triggers a launcher Lambda, which calls `RunMicroVM`.
  - Code on the MicroVM claims the session and runs bash/read/write/edit/glob/grep in `/workspace`.
  - `maximumDurationInSeconds` can be at most 28,800 s.
  - Source: [Lambda MicroVMs for Claude Managed Agents](https://docs.aws.amazon.com/lambda/latest/dg/microvms-integrations-claude-managed-agents.html)

#### AWS — Nitro Sandboxes (new, announced 9 November 2026)
- "Lightweight VMs managed by the Nitro Hypervisor". You can use them "for an Amazon EKS pod, or Amazon ECS task, or lightweight Virtual Machines (VMs), including AI agents running inside them". They run on your own EC2 instances with attestation, in "all commercial regions worldwide, at no additional charge" — [AWS What's New, 9 Nov 2026](https://aws.amazon.com/about-aws/whats-new/2026/11/nitro-sandboxes-eks-ecs-ec2/)
- Requirements and modes:
  - The parent instance must have Nitro Enclaves enabled.
  - "Currently, Firecracker is the only VMM that supports Nitro Sandboxes, and the driver is available for Linux."
  - Confidential mode means the parent cannot read sandbox memory, with NSM attestation. Direct mode means the parent shares memory, a "trust model... equivalent to that of a nested virtual machine".
  - Source: [EC2 Nitro Sandboxes guide](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/amazon-ec2-nitro-sandboxes.html)
- AWS's own decision guide: use Lambda MicroVMs if you want to manage nothing, Nitro Sandboxes on your own instance, Nitro Enclaves for tiny sensitive jobs, and nested virtualization if you bring your own hypervisor — [EC2 Nitro Sandboxes guide](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/amazon-ec2-nitro-sandboxes.html)
- Sandbox vCPUs can time-slice cores with the parent, and sandboxes get virtio network and block devices. EKS and ECS offer `CONFIDENTIAL_SANDBOX` and `ISOLATED_SANDBOX` modes — [AWS Compute Blog, 10 Nov 2026](https://aws.amazon.com/blogs/compute/nitro-sandboxes-hardware-isolation-for-every-eks-pod-ecs-task-and-ec2-workload/)
- On EKS, you set `runtimeClassName` to `isolated-sandbox` or `confidential-sandbox`. Each pod "runs as a first-level guest with direct hardware-assisted virtualization, not through emulation or nested virtualization". This needs Kubernetes 1.36+ — [EKS sandboxing](https://docs.aws.amazon.com/eks/latest/userguide/sandboxing.html)
- When firecracker-containerd was archived (10 Nov 2026), its README pointed users to Nitro Sandboxes and noted they are "currently closed-source" — [firecracker-containerd README](https://github.com/firecracker-microvm/firecracker-containerd)

#### Microsoft — Azure Container Apps dynamic sessions
- Sessions use "Hyper-V isolation and optional network controls". Prewarmed session pools give "subsecond launch times", and sessions are destroyed after a cooldown. The page lists about 40 regions across the Americas, Europe, Asia Pacific and the Middle East/Africa (page updated 14 Apr 2026) — [ACA dynamic sessions](https://learn.microsoft.com/en-us/azure/container-apps/sessions)
- Pool settings:
  - Container types are `PythonLTS`, `NodeLTS`, `Shell` and `CustomContainer`.
  - A pool allows at most 600 concurrent sessions.
  - Cooldown is 300–3,600 s.
  - Egress is `EgressDisabled` by default.
  - Lifecycle `Timed` resets the cooldown on each request. `OnContainerExit` (custom containers) runs until the container exits or `maxAlivePeriodInSeconds` is reached.
  - Source (updated 6 Apr 2026): [ACA session pools](https://learn.microsoft.com/en-us/azure/container-apps/session-pool)
- Code interpreter: each execution runs at most 220 s, file uploads are limited to 128 MB, and files live in `/mnt/data` (updated 10 May 2026) — [ACA code interpreter sessions](https://learn.microsoft.com/en-us/azure/container-apps/sessions-code-interpreter)
- Custom container sessions start "in their own Hyper-V sandboxes using the provided image". The container must expose an HTTP server on a port — [ACA custom container sessions](https://learn.microsoft.com/en-us/azure/container-apps/sessions-custom-container)
- Price: the built-in container (Python, Node.js, Shell) costs $0.03 per session-hour pay-as-you-go, $0.026 on a 1-year plan and $0.025 on a 3-year plan — [Azure Container Apps pricing](https://azure.microsoft.com/en-us/pricing/details/container-apps/). Code interpreter is billed "from the time it's allocated until it's deallocated in increments of one hour". Custom container pools are billed on the Dedicated plan "on dedicated E16 compute instances" sized by active plus ready sessions — [ACA billing](https://learn.microsoft.com/th-th/azure/container-apps/billing)
- Older context: dynamic sessions entered public preview on 16 May 2024 at $0.03 per session-hour — [Microsoft Tech Community, 2024](https://techcommunity.microsoft.com/blog/appsonazureblog/new-secure-sandboxes-at-scale-with-azure-container-apps-dynamic-sessions/4142148)

#### Microsoft — Foundry Agent Service (code interpreter, hosted agents)
- Code Interpreter costs $0.033 per session. Hosted agents cost $0.0994 per vCPU-hour and $0.0118 per GiB-hour — [Foundry Agent Service pricing](https://azure.microsoft.com/en-us/pricing/details/foundry-agent-service/). A secondary source (checked Nov 2026) says a session "stays active for one hour, with a 30-minute idle timeout" — [SPIRITT guide](https://spiritt.ai/resources/guides/azure-ai-agent)
- A "custom code interpreter" (preview; doc dated 24 Nov 2026) runs on ACA custom-container session pools that expose an MCP server. The E16 instances bill even for idle ready sessions, and files must go in and out through data URLs or SAS URLs — [Foundry custom code interpreter](https://learn.microsoft.com/en-us/azure/foundry/agents/how-to/tools/custom-code-interpreter)

#### Microsoft — Windows 365 for Agents
- Cloud PCs for agents, using a "check-out/check-in model". They are Intune-managed and Entra-governed, with APIs for provisioning, session control and UI automation. Users include Copilot Studio computer use, Project Opal, Researcher computer use ("on Linux Cloud PCs") and Agent 365 — [Microsoft Learn intro, 23 Jul 2026](https://learn.microsoft.com/en-us/windows-365/agents/introduction-windows-365-for-agents)
- Timeline:
  - Public preview for agent makers: 18 Nov 2025 (pay-as-you-go; Windows, Linux and browser environments; partners Manus, Fellou, Genspark, Simular, TinyFish) — [Windows IT Pro Blog, 18 Nov 2025](https://techcommunity.microsoft.com/blog/windows-itpro-blog/windows-365-for-agents-unlocks-secured-scalable-ai-automation/4468107)
  - Public preview through Agent 365, US only: 1 May 2026 — [Windows IT Pro Blog, 1 May 2026](https://techcommunity.microsoft.com/blog/windows-itpro-blog/windows-365-for-agents-now-in-public-preview-run-ai-agents-securely-at-scale/4513479)
  - Generally available in the week of 1 June 2026. Since November 2026, new customers are billed in Copilot Credits; the service is consumption-based and reports "session utilization hours" — [What's new, 17 Nov 2026](https://learn.microsoft.com/en-us/windows-365/agents/whats-new)
- At Ignite (17 Nov 2026), Microsoft said it is "coming to Microsoft Foundry in preview early next year" and that "persistent agent Cloud PCs for long-running, always-on work are coming to Frontier preview" — [Windows Experience Blog](https://blogs.windows.com/windowsexperience/2026/11/17/microsoft-ignite-2026-building-windows-for-the-next-era-of-work/)

#### Google — Agent Platform sandboxes (formerly "Vertex AI Agent Engine Code Execution")
- Naming: the docs now sit under "Gemini platform" and "gemini-enterprise-agent-platform" URLs — [Sandboxes overview, 21 Dec 2026](https://docs.cloud.google.com/gemini/platform/scale/sandbox). An independent tester calls it "the product formerly known as Vertex AI" — [my2cents.ai, 16 Nov 2026](https://www.my2cents.ai/deep-dive/gcp-agent-platform-sandboxes/)
- Isolation: code runs "in a Google-managed tenant project inside a gVisor-isolated container" and does not inherit the parent agent's credentials. Sandbox types are code execution, computer use (Chrome), shell, and custom containers (BYOC).
- TTLs range "from 7 days for a custom container image to 14 days for a code execution sandbox". A cold provision "takes up to 2 minutes", and after that sandboxes "usually spin up in seconds". The docs point to the open-source "AX and Substrate" projects for the underlying architecture.
- Networking:
  - Code-execution sandboxes have no internet or VPC access.
  - Template-backed sandboxes default to `internet_access: False`.
  - Direct egress blocks RFC 1918 ranges and the 169.254/16 metadata range.
  - Domain allowlists require routing egress into your VPC (Private Service Connect) and enforcing them with Cloud NGFW or Secure Web Proxy.
  - Source for this bullet and the two above: [Sandboxes overview](https://docs.cloud.google.com/gemini/platform/scale/sandbox)
- Code execution: create and execute "in under a second", 100 MB of file I/O per request, state kept "for up to 14 days", no snapshots, and "You can't install your own libraries" — [Code Execution overview](https://docs.cloud.google.cn/gemini-enterprise-agent-platform/scale/sandbox/code-execution-overview). Machine configs are 2,000 milligcu/1.5 GiB by default or 4 vCPU/4 GiB, with Python or JavaScript. If no TTL is set, "the SandboxEnvironment will not be automatically deleted" (REST reference, 11 Dec 2026) — [REST sandboxEnvironments](https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/rest/v1/projects.locations.reasoningEngines.sandboxEnvironments)
- History: Code Execution entered preview on 10 Sep 2025. Charging for Code Execution began on 28 Jan 2026 (announced 16 Dec 2025) — [Vertex AI release notes](https://docs.cloud.google.com/vertex-ai/generative-ai/docs/release-notes); [Google Developer forum launch post, 11 Sep 2025](https://discuss.google.dev/t/introducing-code-execution-the-code-sandbox-for-your-agents-on-vertex-ai-agent-engine/264336)
- Independent hands-on test (secondary; tested 14 Nov 2026):
  - Shell and Computer Use went GA on 9 Sep 2026. Custom containers, templates and snapshots entered preview on 26 May 2026.
  - The guest kernel reports `4.19.0-gvisor`.
  - Default expiry is none for Code Execution and 2 h for Shell and Computer Use.
  - List prices are Agent Compute $0.085/vCPU-hour, Agent Memory $0.009/GiB-hour and Agent Storage $0.30/GiB-month. Templates keep 10 warm sandboxes by default.
  - Source: [my2cents.ai](https://www.my2cents.ai/deep-dive/gcp-agent-platform-sandboxes/)
- The ADK docs describe an "Agent Engine sandbox, a gVisor-isolated container on GKE with a persistent filesystem... the sandbox pauses between uses instead of being deleted" — [google/adk-python docs](https://github.com/google/adk-python/blob/main/docs/guides/integrations/vmaas/agent_engine_environment/index.md)

#### Google — GKE Agent Sandbox (built on kubernetes-sigs/agent-sandbox)
- Announced at KubeCon NA in November 2025. Google described it as "built on gVisor with additional support for Kata Containers" and said warm pools give "sub-second latency... up to a 90% improvement over cold starts". Pod Snapshots were in limited preview — [Google Cloud Blog, 11 Nov 2025](https://cloud.google.com/blog/products/containers-kubernetes/agentic-ai-on-kubernetes-and-gke); [Google Open Source Blog, 11 Nov 2025](https://opensource.googleblog.com/2025/11/unleashing-autonomous-ai-agents-why-kubernetes-needs-a-new-standard-for-agent-execution.html)
- Generally available on 20 May 2026:
  - Throughput: "allocate 300 sandboxes per second, per cluster... 90% of allocations completing in 200 milliseconds".
  - Warm pools are refilled from a "cold pool of suspended sandboxes" (standby capacity buffers).
  - Google reported "16x growth in sandboxes on GKE in less than 5 months", with customers including LangChain and Lovable.
  - Source: [Google Cloud Blog, 20 May 2026](https://cloud.google.com/blog/products/containers-kubernetes/bringing-you-agent-sandbox-on-gke-and-agent-substrate)
- Current GKE doc (16 Dec 2026):
  - "For most agent workloads, you should use Agent Substrate on GKE instead."
  - Suspending sets `spec.operatingMode: Suspended`. The Pod is deleted but PVCs are kept; memory is lost unless a Pod snapshot was taken.
  - Pod snapshots require gVisor (not microVMs), GKE 1.35.3-gke.1234000+, and a non-E2 machine series.
  - A default-deny NetworkPolicy is created per SandboxTemplate.
  - Isolation runtimes are gVisor and "microVMs"; GPUs work only with gVisor.
  - Source: [About Agent Sandbox on GKE](https://docs.cloud.google.com/kubernetes-engine/docs/concepts/machine-learning/agent-sandbox)

#### Google — Agent Substrate and AX (open source, 2026)
- Agent Substrate was introduced on 20 May 2026. Its "minimal control plane" bypasses Kubernetes limits for "millions of sub-second tool calls" — [Google Cloud Blog, 20 May 2026](https://cloud.google.com/blog/products/containers-kubernetes/bringing-you-agent-sandbox-on-gke-and-agent-substrate)
- Repository (`agent-substrate/substrate`):
  - Apache-2.0, created 13 May 2026, about 9,176 stars when crawled.
  - It is "Always sandboxed... gVisor (`runsc`) or Cloud Hypervisor microVM... Plain Linux containers are not supported".
  - Each actor gets a short-lived SPIFFE certificate. An egress gateway injects credentials outside the sandbox, and networking is default-deny.
  - It resumes in under 500 ms with more than 500 activations per second, and the project says it "has reached 1.0".
  - Source: [agent-substrate/substrate](http://github.com/agent-substrate/substrate)
- On GKE (blog 15 Sep 2026): snapshots go "to local disk and Google Cloud Storage", resume takes under 500 ms, and it "can pack over 1,000 dormant agents per host" — [Google Cloud Blog, 15 Sep 2026](https://cloud.google.com/blog/products/containers-kubernetes/agent-substrate-available-on-gke). The docs (16 Dec 2026) note that the application decides when to suspend, that suspend "doesn't preserve its open network connections", and that Substrate ships its own gVisor — [About Agent Substrate on GKE](https://docs.cloud.google.com/kubernetes-engine/ai-ml/about-agent-substrate)
- Contributed to CNCF; by 5 Nov 2026 it had more than 100 contributors — [Google Cloud Blog, 5 Nov 2026](https://cloud.google.com/blog/products/containers-kubernetes/open-infrastructure-for-autonomous-agents-comes-to-cncf)
- `google/ax` (Agent Executor) is Apache-2.0, created 30 Mar 2026, about 15,387 stars when crawled. It is "in heavy development", provides declarative `Task`/`Workspace`/`Model`/`Gateway` objects, and runs on Agent Substrate — [google/ax](https://github.com/google/ax/)

#### Google — Cloud Run sandboxes (public preview since 9 July 2026)
- Sandboxes are spawned "within your existing Cloud Run service instances". Google's demo started, ran and stopped 1,000 sandboxes "with an average of 500ms latency". They are deny-egress by default, use a read-only filesystem overlay, and get no env vars or metadata-server access. There is "no additional cost" because they share instance CPU and memory — [Google Cloud Blog, 9 Jul 2026](https://cloud.google.com/blog/topics/developers-practitioners/google-cloud-run-sandboxes-are-in-public-preview)
- Sandboxes require the second-generation execution environment and allow up to 10 sandbox templates (images) per resource — [Configure sandboxes, 18 Dec 2026](https://docs.cloud.google.com/run/docs/configuring/services/sandboxes). Processes run "with `sudo` privileges as a non-root user" and can keep state through persistent directories or snapshots — [Code execution in Cloud Run](https://docs.cloud.google.com/run/docs/code-execution)
- On the platform itself, Cloud Run gen1 "is based on the gVisor container security platform" and gen2 "is based on Linux microVMs" — [Cloud Run security design](https://docs.cloud.google.com/run/docs/securing/security)

#### Alibaba Cloud — AgentBay (Wuying)
- Sandbox types are Browser Use, Computer Use, Mobile Use and Code Space, accessed through SDK, MCP and ASP streaming, with "VM-level security isolation" and a configurable egress IP.
- Pricing: Basic is free plus pay-as-you-go (10 concurrent sessions); Pro is CNY 999/month (200 sessions); Ultra is CNY 1,499/month. Compute is CNY 0.2 per vCPU-hour and CNY 0.05 per GiB-hour, billed per second. The brochure is undated.
- Source: [AgentBay product introduction PDF](https://ecd-client.oss-accelerate.aliyuncs.com/intl/Product%20Introduction/AgentBay%20product%20introduction_EN.pdf)

#### Oracle — OCI Generative AI Code Interpreter and Sandboxes
- Code Interpreter uses "the same format as the OpenAI code interpreter tool". It ships 420+ preinstalled libraries and has no external network. Container sizes are 1/4/16/64 GB from a shared 64 GB pool per tenancy, and containers expire after 20 minutes of inactivity — [OCI Code Interpreter](https://docs.oracle.com/en-us/iaas/Content/generative-ai/code-interpreter.htm)
- OCI Generative AI Sandboxes were released on 20 Oct 2026 — [OCI release note](https://docs.oracle.com/en-us/iaas/releasenotes/generative-ai/sandboxes.htm)
  - The runtime is Oracle Linux with Python 3.11, or a custom image. Shapes are SMALL (1 OCPU/4 GB), MEDIUM (2/8) and LARGE (4/16). The maximum initial lifetime is 48 h, with extend operations — [OCI sandbox limits](https://docs.oracle.com/en-us/iaas/Content/generative-ai/sandbox-limits.htm)
  - Warm pools are optional. Managed networking supports domain and wildcard allowlists. "Snapshots don't preserve running processes or memory" — [OCI Sandboxes](https://docs.oracle.com/en-us/iaas/Content/generative-ai/sandboxes.htm)

#### Cloudflare — Sandboxes and Containers (GA 13 April 2026)
- GA date and features: Containers and Sandboxes are GA. Features include credential injection through a programmable egress proxy, PTY, persistent code interpreters, preview URLs and filesystem watching. Disk snapshots to R2 were "rolling out in the coming weeks", with live memory capture planned. Limits are "15,000 concurrent instances of the lite instance type, 6,000 instances of basic, and over 1,000 concurrent larger instances". Pricing is "Active CPU", charging only for used CPU cycles — [Cloudflare Blog, 13 Apr 2026](https://blog.cloudflare.com/sandbox-ga/); [Cloudflare changelog](https://developers.cloudflare.com/changelog/post/2026-04-13-containers-sandbox-ga/)
- "Each instance is a microVM with its own kernel and network". It needs the Workers Paid plan, and Dynamic Workers are offered as a lighter isolate-based option — [Cloudflare Sandboxes docs](https://developers.cloudflare.com/sandbox/)

#### Summary table (big clouds; every value is from the sources above)

| Offering | Isolation | Compute lifetime | Persistence | Default egress | Price anchor | Status (date) |
|---|---|---|---|---|---|---|
| AWS AgentCore Runtime | dedicated microVM per session | idle 15 min default; max 8 h (Instances 14 d) | session storage 1 GB (preview), AgentCore Memory | configurable | x86 $0.1505/vCPU-h + $0.0199/GB-h | GA (pricing page Dec 2026) |
| AWS AgentCore Code Interpreter / Browser | microVM per session | 15 min default, up to 8 h | per session; data TTL 30 d | internet/network modes | $0.0895/vCPU-h + $0.00945/GB-h | GA |
| AWS Lambda MicroVMs | Firecracker | up to 8 h | suspend with memory+disk; image snapshots | outbound internet on | ≈$0.0997/vCPU-h + $0.0132/GB-h (Arm, derived) | launched 22 Jun 2026 |
| AWS Nitro Sandboxes | Nitro Hypervisor VM (Firecracker VMM) on your EC2 | your choice | your choice | your choice | no extra charge | launched 9 Nov 2026 |
| Azure dynamic sessions | Hyper-V | cooldown 5–60 min; OnContainerExit + maxAlive | none built in | disabled | $0.03/session-hour (hourly increments) | GA (docs 2026) |
| Foundry code interpreter | (Azure) | 1 h session / 30 min idle (secondary) | — | — | $0.033/session | GA |
| Windows 365 for Agents | Cloud PC (Windows/Linux) | check-out/check-in | persistent Cloud PCs coming | Intune/Entra policies | consumption, Copilot Credits | GA June 2026 |
| Google Agent Platform sandboxes | gVisor container (tenant project) | TTL up to 7–14 d | stateful days; snapshots (preview) | off by default | $0.085/vCPU-h + $0.009/GiB-h (secondary) | Shell/CU GA Sep 2026; Code Exec preview |
| GKE Agent Sandbox | gVisor or microVM (or Kata) | until suspended | PVC + Pod snapshots | default-deny NetworkPolicy | GKE compute | GA 20 May 2026 |
| Agent Substrate (OSS, GKE) | gVisor or Cloud Hypervisor | actors snapshot/resume | RAM+FS snapshots to disk/GCS | default-deny + egress gateway | GKE compute | 1.0, CNCF (Nov 2026) |
| Cloud Run sandboxes | inside gen2 microVM instance | tied to instance | persistent dirs/snapshots | denied | no extra cost | preview 9 Jul 2026 |
| OCI GenAI Sandboxes | not stated | 48 h initial + extend | FS snapshots (no memory) | managed allowlists | not found | released 20 Oct 2026 |
| Cloudflare Sandboxes | microVM per instance | sleeps when idle | backups/snapshots to R2 | programmable egress proxy | active-CPU pricing | GA 13 Apr 2026 |
| Alibaba AgentBay | "VM-level" | — | unified persistence | configurable egress IP | CNY 0.2/vCPU-h + CNY 0.05/GiB-h | brochure undated |

### Inferences
- **The cloud design is the same everywhere.** A pool of hosts runs many hardware- or gVisor-isolated sessions. A session starts from a snapshot or warm pool. Idle sessions are suspended to storage. Credentials are injected outside the sandbox by an egress proxy. Durable state lives outside the compute (session storage, PVCs, snapshots in object storage). A volunteer-compute platform would be judged against this baseline.
- **AWS's two new primitives are not tied to bare metal.** Lambda MicroVMs (serverless) and Nitro Sandboxes (Firecracker on ordinary EC2 without nested virtualization) mean AWS no longer requires bare-metal instances for Firecracker-style isolation. This removes a cost barrier for any AWS-hosted part of a platform.
- **Lambda MicroVMs and AgentCore may share an engine (speculative).** The Arm rates for Lambda MicroVMs (≈$0.0997/vCPU-h, $0.0132/GB-h) equal AgentCore Runtime v2's Arm committed-baseline rates, which hints at a shared Firecracker platform. This is a pattern in the prices, not something AWS has said.
- **The common lifetime cap is about 8 hours.** That is the maximum running time for AgentCore microVMs and Lambda MicroVMs. Longer-lived "agent computers" exist as separate tiers: AgentCore Instances (14 days), persistent Windows 365 agent Cloud PCs (coming), and Google's 7–14-day TTL sandboxes. A product for long-running agents is a distinct tier.
- **Google is moving its recommendation.** Its docs steer most agent workloads from per-Pod Agent Sandbox to Agent Substrate's "actors on workers" model (snapshot idle actors and resume them on any worker). The industry is optimizing for mostly-idle agents, not for raw boot speed.

### Gaps
- I did not fetch the AgentCore "Supported AWS Regions" page, so I have no region list for AgentCore. I found no published start-latency figure; AWS only says "predictable, fast session initialization".
- The Lambda MicroVMs per-second rates were derived from worked examples on the pricing page. The x86 rates and any free tier were not shown.
- The Azure code-interpreter per-session vCPU and RAM are not published. A secondary tracker (aisandboxhunt.com) says so too, and I did not find them myself.
- The Foundry Code Interpreter session length (1 h, 30 min idle) comes from a secondary source.
- Windows 365 for Agents has no published unit price in what I read. It is billed by consumption and in Copilot Credits.
- I found no official Google Agent Platform sandbox price page. The $0.085/$0.009 figures come from an independent tester's reading of the price sheet.
- I found no pricing page for OCI Sandboxes and no statement of their isolation technology.
- The isolation of the inner sandbox in Cloud Run sandboxes is not named in the docs I read. They say only that sandboxes "isolate process execution" inside a gen2 (microVM) instance.
- The AgentBay brochure is undated.

## Key question 2 — (b) AI model providers' built-in environments: lifetime, preinstalled software, network, files, limits, pricing

### Takeaway
The model providers' built-in code tools are small, short-lived, and mostly offline:
- OpenAI: 1–64 GB containers that expire after 20 idle minutes.
- Anthropic: a 1 CPU / 5 GiB container that is checkpointed after about 5 idle minutes and expires 30 days after creation.
- Gemini: Python only, with a 30-second run limit.

The bigger 2026 change is that providers split the agent harness from the compute. OpenAI's Agents SDK has pluggable "sandbox clients", and its docs mention an "Agents API: Connect a sandbox". Anthropic's Managed Agents offers "self-hosted sandboxes": a worker on your own infrastructure polls a queue over outbound HTTPS. Both providers list third-party sandbox providers (E2B, Daytona, Modal, Cloudflare, Vercel, Blaxel and others, plus AWS Lambda MicroVMs and GKE for Anthropic). These are ready-made integration points for any new sandbox provider.

### Cited Findings

#### OpenAI — Code Interpreter, Containers API, Hosted Shell (Responses API)
- A container is "a fully sandboxed virtual machine that the model can run Python code in". It is created in auto mode or explicitly via `/v1/containers`. `memory_limit` is `1g` (default), `4g`, `16g` or `64g`.
- "A container expires if it is not used for 20 minutes". Expired containers cannot be reactivated, and any container operation refreshes `last_active_at`.
- Files the model creates are cited via `container_file_citation`, and input files are uploaded automatically.
- Source: [OpenAI Code Interpreter guide](https://developers.openai.com/api/docs/guides/tools-code-interpreter)
- On 10 Feb 2026, OpenAI "Launched a new Hosted Shell tool, as well as support for networking in containers", plus Skills in the Responses API — [OpenAI changelog](https://developers.openai.com/api/docs/changelog?cb=20261001)
- The hosted shell runtime is "based on `Debian 12`" with working directory `/mnt/data`. It has no interactive TTY and no `sudo`, but you "can run services inside the container". Preinstalled languages: Python 3.11, Node.js 22.16, Java 17.0, PHP 8.2, Ruby 3.1, Go 1.23 — [OpenAI Shell guide](https://developers.openai.com/api/docs/guides/tools-shell)
- Network: "Hosted containers don't have outbound network access by default". An org admin allowlist sets the maximum, and a request-level `network_policy` must be a subset of it — [OpenAI Shell guide](https://developers.openai.com/api/docs/guides/tools-shell). The Containers API also supports `network_policy: {type: "allowlist", allowed_domains, domain_secrets}`, `expires_after` (anchor `last_active_at`) and `skills` — [Containers create reference](https://developers.openai.com/api/reference/resources/containers/methods/create)
- Design: "hosted containers... use a sidecar egress proxy... For credentials, we use domain-scoped secret injection at egress. The model and container only see placeholders" — [OpenAI blog, 11 Mar 2026](https://openai.com/index/equip-responses-api-computer-environment/)
- Pricing history:
  - Rates: 1 GB $0.03, 4 GB $0.12, 16 GB $0.48, 64 GB $1.92 per container. From 31 Mar 2026 these became per 20-minute session — [OpenAI pricing, archived 4 Mar 2026](https://web.archive.org/web/20260304030314id_/https:/developers.openai.com/api/docs/pricing)
  - From 2 Jun 2026, "eligible container sessions will be billed per minute with a 5-minute minimum... The underlying per-minute rate will remain the same" — [OpenAI changelog](https://developers.openai.com/api/docs/changelog?cb=20261001)
- Container data is deleted when the container expires or is deleted, and it lives on ephemeral block storage — [OpenAI Shell guide](https://developers.openai.com/api/docs/guides/tools-shell)

#### OpenAI — Agents SDK "Sandbox Agents" (bring-your-own compute)
- Launched 15 Apr 2026. "Developers can bring their own sandbox or use built-in support for Blaxel, Cloudflare, Daytona, E2B, Modal, Runloop, and Vercel". A `Manifest` describes the workspace and supports mounts from S3, GCS, Azure Blob and R2 — [OpenAI blog, 15 Apr 2026](https://openai.com/index/the-next-evolution-of-the-agents-sdk/); added as a beta in SDK release 0.14.0 — [Agents SDK release notes](https://openai.github.io/openai-agents-python/release/)
- Clients:
  - `UnixLocalSandboxClient` "adds no OS-level confinement" on Linux and uses `sandbox-exec` on macOS.
  - `DockerSandboxClient` runs work in Docker.
  - Hosted clients: Blaxel, Cloudflare, Databricks, Daytona, E2B, Modal, Vercel.
  - External providers plug in via `SandboxRunConfig(client=...)`.
  - Source: [Agents SDK sandbox clients](https://openai.github.io/openai-agents-python/sandbox/clients/)
- Contract for a custom provider "such as a micro-VM service":
  - Implement `BaseSandboxClient` (`create`, `resume`, `delete`, `deserialize_session_state`) and `BaseSandboxSession` (`_exec_internal`, `read`, `write`, `running`, `persist_workspace`, `hydrate_workspace`).
  - Use a stable `backend_id`.
  - "Reject unsupported PTY sessions, users, exposed ports, mounts... explicitly".
  - Source: [Build a sandbox provider](https://openai.github.io/openai-agents-python/sandbox/custom-providers/)
- The guide says: "For an OpenAI-managed harness, use Agents API: Connect a sandbox" — [OpenAI Sandbox Agents guide](https://developers.openai.com/api/docs/guides/agents/sandboxes)

#### Anthropic — Code execution tool (Messages API)
- Tool versions:
  - `code_execution_20250825` covers Bash and file operations.
  - `code_execution_20260120` adds REPL state persistence and programmatic tool calling.
  - `code_execution_20260521` adds a 90-second per-cell wall-clock limit.
  - None of them needs a beta header.
  - Source: [Code execution tool docs](https://platform.claude.com/docs/en/agents-and-tools/tool-use/code-execution-tool)
- Container specs: Python 3.11, x86_64, 5 GiB RAM, 5 GiB workspace disk, 1 CPU. "Internet access: Completely disabled", so packages cannot be installed at runtime — [Code execution tool docs](https://platform.claude.com/docs/en/agents-and-tools/tool-use/code-execution-tool)
- Preinstalled software includes pandas, numpy, scipy, scikit-learn, statsmodels, matplotlib, seaborn, pyarrow, openpyxl, python-docx, python-pptx, pypdf, pdfplumber and reportlab, plus CLI tools (ripgrep, fd, sqlite, 7zip and others). Files come in through the Files API (`container_upload` blocks), and files Claude creates are retrievable via the Files API — [Code execution tool docs](https://platform.claude.com/docs/en/agents-and-tools/tool-use/code-execution-tool)
- Lifetime: "Containers expire 30 days after creation. After about 5 minutes of inactivity a container is checkpointed, and sending a request with its ID inside the 30-day window restores it". Container data is retained for up to 30 days — [Code execution tool docs](https://platform.claude.com/docs/en/agents-and-tools/tool-use/code-execution-tool)
- Price: free when used with `web_search_20260209` or `web_fetch_20260209` (or later). Otherwise billing has "a minimum of 5 minutes", each org gets "1,550 free hours of usage per month", and after that it costs "$0.05 USD per hour, per container" — [Claude pricing](https://platform.claude.com/docs/en/about-claude/pricing)

#### Anthropic — Claude Managed Agents, cloud sandboxes (beta)
- Uses beta header `managed-agents-2026-04-01`. "Each session gets its own isolated sandbox (a fresh Linux container)". Networking is `limited` (with `allowed_hosts`, `allow_package_managers`, `allow_mcp_servers`) or `unrestricted`. Note: "a create request that omits it gets `unrestricted`". A `packages` field installs apt/cargo/gem/go/npm/pip packages before use — [Managed Agents cloud environments](https://platform.claude.com/docs/en/managed-agents/environments)
- Sandbox specs: Ubuntu 24.04, x86_64, "Up to 8 GB" memory, "Up to 10 GB" disk.
  - Languages: Python 3.10–3.13, Node 22/24, Go 1.27, Rust, Java 21, Ruby, PHP 8.3, GCC/Clang.
  - Services: PostgreSQL 16 and Redis 7 are installed but not running.
  - Browser: Playwright with Chromium.
  - `docker` has "limited availability".
  - Source: [Cloud sandbox reference](https://platform.claude.com/docs/en/managed-agents/cloud-sandboxes-reference)
- Price: "$0.08 USD per session-hour", measured to the millisecond, and accruing "only while the session's status is `running`". Idle time is free. "Session runtime replaces the code execution container-hour billing model". Tokens are billed separately. For self-hosted Claude Managed Agents (the whole service), "contact your Anthropic account team" — [Claude pricing](https://platform.claude.com/docs/en/about-claude/pricing)

#### Anthropic — Managed Agents "self-hosted sandboxes" (beta; bring your own compute)
- How it works:
  - "A `self_hosted` environment acts as a work queue". Your "environment worker" claims work items, downloads skills and memory stores, runs each tool call locally and posts the results back. Claude keeps running on Anthropic's side.
  - Host requirements: Linux or macOS with `/bin/bash`. "The worker needs only outbound HTTPS".
  - Prebuilt workers ship in the `ant` CLI and the Python, TypeScript and Go SDKs. A Helm chart runs "one sandbox per session" on Kubernetes. Custom workers send an `Anthropic-Worker-ID` header when polling.
  - Only `memory_store` resources are supported; files and GitHub repos are rejected.
  - Source: [Self-hosted sandboxes](https://platform.claude.com/docs/en/managed-agents/self-hosted-sandboxes)
- Published platform guides: AWS Lambda MicroVMs, Blaxel, Cloudflare, Daytona, E2B, Fly.io (Sprites), GKE Agent Sandbox, Modal, Namespace, Superserve, Vercel — [Self-hosted sandboxes](https://platform.claude.com/docs/en/managed-agents/self-hosted-sandboxes)

#### Google — Gemini API code execution
- Python only. "The maximum runtime of the code environment is 30 seconds". It has 37 preinstalled libraries (numpy, pandas, matplotlib, scikit-learn, tensorflow, opencv-python, geopandas and others), and "You can't install your own libraries".
- File input is "limited by the model token window". The model retries up to 5 times on errors. "There's no additional charge for enabling code execution" beyond tokens.
- Source: [Gemini code execution docs](https://aistudio.google.com/docs/code-execution)

#### Summary table (model providers)

| Tool | Lifetime | Size | Network | Price |
|---|---|---|---|---|
| OpenAI Code Interpreter / Hosted Shell | expires after 20 min idle | 1/4/16/64 GB RAM | off; org + request allowlist with secret injection | $0.03–$1.92 per 20 min (per-minute billing since 2 Jun 2026, 5-min minimum) |
| Anthropic code execution | checkpoint after ~5 min idle; expires 30 days after creation | 1 CPU, 5 GiB RAM, 5 GiB disk | none | 1,550 free h/month, then $0.05/container-hour; free with web search/fetch |
| Anthropic Managed Agents (cloud) | per session | up to 8 GB RAM, 10 GB disk | limited allowlist or unrestricted | $0.08/session-hour while running, plus tokens |
| Gemini API code execution | per request | not stated | not stated | free beyond tokens |

(Sources as cited above.)

### Inferences
- **Built-in tools are not "cloud VMs for agents".** They are short-lived and small, and mostly offline: OpenAI 20 min idle; Anthropic 1 CPU with no internet; Gemini 30 s. The demand for full agent computers is being met by the bring-your-own-sandbox interfaces. That is where a third-party compute provider can plug in.
- **Anthropic's worker model fits a dial-out agent.** The worker polls over outbound HTTPS and runs tools locally. A platform whose machines already keep an outgoing connection to a control plane could likely implement it with the official Go SDK.
- **Two integration targets exist.** Anthropic's `environment worker` and OpenAI's `BaseSandboxClient`/`BaseSandboxSession` contract have both been implemented by E2B, Daytona, Modal, Cloudflare and Vercel. Adding an Anthropic worker and an OpenAI Agents SDK client package is a low-cost way to become a "provider".
- **Model providers set the price buyers compare against.** Anthropic charges $0.08/session-hour of running time. OpenAI's 1 GB container works out to $0.09/hour, 4 GB to $0.36/hour, and 64 GB to $5.76/hour (derived from $0.03/$0.12/$1.92 per 20 minutes).
- **Egress proxies with placeholder secrets are now the norm.** OpenAI, Docker, Cloudflare, microsandbox, OpenSandbox and Agent Substrate all use them (see Q3). Buyers will expect this feature.

### Gaps
- I did not fetch OpenAI's "Agents API: Connect a sandbox" page. It appears to be an OpenAI-hosted harness that runs tools in your sandbox, similar to Anthropic's self-hosted sandboxes, but I have not verified its protocol.
- The Anthropic pricing page does not say whether sessions on self-hosted sandboxes still pay the $0.08/session-hour runtime fee.
- No provider discloses the isolation technology behind its hosted containers. OpenAI says "virtual machine"; Anthropic says "container".
- Gemini docs do not state network access or state persistence between turns.
- I did not research xAI, Mistral or other model providers' code tools.

## Key question 3 — (c) Open-source / self-hostable stacks: license, maturity, host requirements, features, operability, and no-KVM options

### Takeaway
The open-source landscape shifted in 2026:
- Daytona went closed source (11 Jun 2026). Its last open release (v0.190.0, AGPL) lives on only as a community fork, Nightona.
- firecracker-containerd and the Firecracker Go SDK were archived on 10 Nov 2026.
- E2B's infra repo became `e2b-dev/runtime`, with a single-host "Embed" mode.
- New Apache-2.0 projects matured: kubernetes-sigs/agent-sandbox (v1.0.x), Agent Substrate (1.0), OpenSandbox (18.5k stars), microsandbox and BoxLite.

Almost every strong option (Firecracker, Cloud Hypervisor, libkrun, Kata) needs `/dev/kvm`. The real no-KVM options are gVisor's systrap platform, plain containers, Edera's Xen paravirtualization (which replaces the host kernel), and QEMU TCG emulation (slow).

### Cited Findings

#### How the maturity numbers were gathered
- Star counts, licenses, `pushed_at` and `archived` flags come from the public GitHub REST API (`api.github.com/repos/{owner}/{repo}`). Latest-release dates come from each repo's `releases.atom` feed. Both were queried on 22 Dec 2026. Where the API rate limit hit, I used shields.io badges, which round the numbers (marked "~"). Exa crawl snapshots are marked "(crawl)". The source for each row is the repository URL in the row.

| Project | Repo (current name) | License | Stars | Latest release (date) | Last push | Status |
|---|---|---|---|---|---|---|
| E2B runtime | [e2b-dev/runtime](https://github.com/e2b-dev/runtime) (API redirects from e2b-dev/infra) | Apache-2.0 | 1,969 | "2026.30" (2026-09-10) | 2026-12-22 | active |
| E2B SDK | [e2b-dev/E2B](https://github.com/e2b-dev/E2B) | Apache-2.0 | 15,329 | e2b@2.68.0 (2026-12-14) | 2026-12-21 | active |
| Daytona | [daytonaio/daytona](https://github.com/daytonaio/daytona/) | API reports none (see note) | 71,084 | v0.190.0 (2026-06-25) | 2026-07-24 | **archived** |
| microsandbox | [superradcompany/microsandbox](https://github.com/superradcompany/microsandbox) (API redirects from microsandbox/microsandbox) | Apache-2.0 | 9,545 | v0.8.7 (2026-12-19) | 2026-12-22 | active, "beta software" |
| BoxLite | [boxlite-ai/boxlite](https://github.com/boxlite-ai/boxlite) | Apache-2.0 | ~2.8k | v0.17.3 (2026-12-21) | 2026-12-22 | active |
| Kata Containers | [kata-containers/kata-containers](https://github.com/kata-containers/kata-containers) | Apache-2.0 | 9,381 | 4.5.0 (2026-12-18) | 2026-12-22 | active |
| agent-sandbox | [kubernetes-sigs/agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox) | Apache-2.0 | 4,972 | v1.0.15 (2026-12-17) | 2026-12-22 | active |
| Agent Substrate | [agent-substrate/substrate](http://github.com/agent-substrate/substrate) | Apache-2.0 | 9,176 (crawl) | "reached 1.0" | — | active |
| OpenSandbox | [opensandbox-group/OpenSandbox](https://github.com/alibaba/OpenSandbox/blob/main/README.md) (API redirects from alibaba/OpenSandbox) | Apache-2.0 | 18,561 | 1.3.2-rc.1 (2026-12-20) | 2026-12-22 | active (created 2025-12-17) |
| Arrakis | [abshkbh/arrakis](https://github.com/abshkbh/arrakis) | AGPL-3.0 | 904 | 2025-06-02 | 2025-06-02 | dormant |
| Cua | [trycua/cua](https://github.com/trycua/cua/blob/main/README.md) | MIT (+FSL-1.1-MIT parts) | 36,758 | lume nightly (2026-12-22) | 2026-12-22 | active |
| Firecracker | [firecracker-microvm/firecracker](https://github.com/firecracker-microvm/firecracker) | Apache-2.0 | 38,660 | v1.19.0 (2026-12-17) | 2026-12-21 | active |
| firecracker-containerd | [firecracker-microvm/firecracker-containerd](https://github.com/firecracker-microvm/firecracker-containerd) | Apache-2.0 | 2,983 | — | 2026-11-10 | **archived 2026-11-10** |
| firecracker-go-sdk | [firecracker-microvm/firecracker-go-sdk](https://github.com/firecracker-microvm/firecracker-go-sdk) | Apache-2.0 | 679 | v1.0.0 (2022-09-07) | 2026-11-10 | **archived** |
| Flintlock | [liquidmetal-dev/flintlock](https://github.com/liquidmetal-dev/flintlock) | MPL-2.0 | 1,544 | v0.18.0 (2026-12-14) | 2026-12-21 | active |
| nerdbox | [containerd/nerdbox](https://github.com/containerd/nerdbox) | Apache-2.0 | 207 (crawl) | — | — | "Experimental" |
| gVisor | [google/gvisor](https://gvisor.dev/docs/architecture_guide/platforms/) | Apache-2.0 | ~20k | 20261222.0 (2026-12-22) | 2026-12-22 | active (weekly) |
| Cloud Hypervisor | [cloud-hypervisor/cloud-hypervisor](https://github.com/cloud-hypervisor/cloud-hypervisor) | badge: "not specified" | ~6.7k | v54.2 (2026-12-15) | 2026-12-21 | active |
| libkrun | [containers/libkrun](https://github.com/containers/libkrun) | Apache-2.0 | ~3.1k | libkrun-2.0.0 (2026-12-18) | 2026-12-21 | active |
| KraftKit (Unikraft) | [unikraft/kraftkit](https://github.com/unikraft/kraftkit) | BSD-3-Clause | 465 | v0.13.1-45 (2026-12-21) | 2026-12-21 | active |
| Unikraft | [unikraft/unikraft](https://github.com/unikraft/unikraft) | API: NOASSERTION | 3,974 | v0.21.0 (2026-05-20) | 2026-12-15 | active |
| krata (Edera) | [edera-dev/krata](https://github.com/edera-dev/krata) | GPL-2.0 | 331 | v0.0.25 (2026-10-27) | 2026-12-21 | active |
| styrolite (Edera) | [edera-dev/styrolite](https://github.com/edera-dev/styrolite) | Apache-2.0 | 287 | v0.5.1 (2026-11-09) | 2026-12-21 | active |
| Coder | [coder/coder](http://github.com/coder/coder) | AGPL-3.0 | 17,702 | v2.40.2 (2026-12-15) | 2026-12-22 | active |
| OpenHands | [OpenHands/OpenHands](https://github.com/OpenHands/OpenHands) | MIT | 96,086 | v1.58.0 (2026-12-21) | 2026-12-22 | active |
| OpenHands SDK / agent-server | [OpenHands/software-agent-sdk](https://github.com/OpenHands/software-agent-sdk) | MIT | 1,545 | v1.73.1 (2026-12-18) | 2026-12-22 | active |
| SWE-ReX | [SWE-agent/SWE-ReX](https://github.com/SWE-agent/SWE-ReX) | MIT | 683 | v1.4.0 (2025-08-14) | 2026-12-21 | maintained, no 2026 release |
| AIO Sandbox | [agent-infra/sandbox](https://github.com/agent-infra/sandbox) | Apache-2.0 | 6,468 (crawl) | v1.11.0 (2026-06-23) | Dec 2026 | active |
| Hyperlight | [hyperlight-dev/hyperlight](https://github.com/hyperlight-dev/hyperlight) | Apache-2.0 | ~4.9k | prerelease (2026-12-21) | 2026-12-21 | active |
| sandbox-runtime | [anthropic-experimental/sandbox-runtime](https://github.com/anthropic-experimental/sandbox-runtime) | Apache-2.0 | ~7.6k | v0.0.84 (2026-12-18) | Dec 2026 | active |
| container-use | [dagger/container-use](https://github.com/dagger/container-use) | Apache-2.0 | ~4.1k | v0.4.2 (2025-08-19) | Dec 2026 | no 2026 release |
| apple/container | [apple/container](https://github.com/apple/container) | Apache-2.0 | ~53k | 1.8.0 (2026-12-16) | 2026-12-21 | active |
| Incus | [lxc/incus](https://github.com/lxc/incus) | Apache-2.0 | ~7k | Incus 7.8 (2026-12-19) | 2026-12-22 | active |
| Steel Browser | [steel-dev/steel-browser](https://github.com/steel-dev/steel-browser) | Apache-2.0 | ~8.1k | v0.5.7-beta (2026-12-04) | 2026-12-22 | active |
| Cloudflare Sandbox SDK | [cloudflare/sandbox-sdk](https://github.com/cloudflare/sandbox-sdk) | badge: not identifiable | ~1.2k | @cloudflare/sandbox@1.0.3 (2026-10-22) | Nov 2026 | client SDK for Cloudflare only |
| beam-cloud/beta9 | github.com/beam-cloud/beta9 | — | — | — | — | repo URL returns 404 (renamed or removed) |

#### E2B runtime (formerly `e2b-dev/infra`) — Apache-2.0, Go, Firecracker
- What it is: "the open-source runtime behind E2B's cloud". It runs Firecracker microVMs that "resume from a snapshot, run untrusted agent code, and pause when the agent stops".
- Components:
  - API (lifecycle, placement, auth, quotas).
  - Orchestrator on each node (create/pause/resume/kill/checkpoint Firecracker VMs). The template manager is an orchestrator role on build nodes.
  - Client proxy (maps sandbox URLs to nodes and "auto-resumes sandboxes on traffic").
  - `envd` inside every VM (processes, filesystem, ports).
  - Data stores: PostgreSQL, Redis, ClickHouse and object storage.
- Features:
  - Templates are pre-booted VM snapshots, and memory is served lazily via `userfaultfd`.
  - Pause ships memory and disk diffs to object storage, and idle sandboxes auto-pause.
  - Fork checkpoints a live sandbox and starts "up to a hundred" copies.
  - Templates are layered builds from Docker images.
  - Also: persistent volumes, secrets, workload identity, OpenTelemetry.
- Host requirements and deployment:
  - "The runtime needs Linux with KVM".
  - "E2B Embed" runs the whole stack on "a single Linux host with KVM" via Docker Compose.
  - Terraform for GCP, AWS and Azure, plus a Kubernetes manifest.
  - Nomad and Consul appear only in repo topics.
- Source for all four bullets: [e2b-dev/runtime README](https://github.com/e2b-dev/runtime)
- E2B is a listed provider in both the OpenAI Agents SDK and Anthropic self-hosted sandboxes — [OpenAI blog](https://openai.com/index/the-next-evolution-of-the-agents-sdk/); [Anthropic self-hosted sandboxes](https://platform.claude.com/docs/en/managed-agents/self-hosted-sandboxes)

#### Daytona — closed source since June 2026; community fork Nightona
- On 11 Jun 2026 Daytona moved "Daytona's production codebase to closed source". The stated reason was security: AI-assisted vulnerability discovery against public isolation code. The old repo stays public but unmaintained, and SDKs and docs moved to github.com/daytona — [Daytona blog, 11 Jun 2026](https://www.daytona.com/blog/updates/daytona-is-going-closed-source); [README notice](https://github.com/daytonaio/daytona/)
- Architecture (docs):
  - NestJS API with PostgreSQL, Redis and OIDC.
  - Proxy that routes `{port}-{sandboxId}.{domain}`.
  - Snapshot builder and an OCI registry on S3.
  - Runners that poll the control plane for jobs.
  - In-sandbox daemon exposing a "Toolbox API" (files, git, processes, PTY, computer use).
  - S3-backed volumes.
  - Each sandbox has "its own Linux namespaces".
  - Source: [Daytona architecture](https://www.daytona.io/docs/en/architecture/)
- The fork `nightona-co/nightona` continues from v0.190.0 under AGPL-3.0. It is in a "bootstrap phase" and self-hosts via Docker Compose or Helm — [Nightona README](https://github.com/nightona-co/nightona). Note: the GitHub API reports no detected license for the archived `daytonaio/daytona` repo (queried 22 Dec 2026), which conflicts with Nightona's AGPL-3.0 statement.
- Security incident: CodeAnt AI chained two Sysbox bugs (CVE-2026-138002 and GHSA-29f3-v999-h2q5 in `sysbox-mgr`) from "one ordinary paying account" to "root access on seven CPU runners in two regions" plus an H100 GPU node. "A single runner was found to host more than 100 customer organizations". It was reported on 2 Oct 2026, hotfixed three days later, and fixed in Sysbox CE 0.7.2 on 23 Nov 2026 — [SiliconANGLE, 21 Dec 2026](https://siliconangle.com/2026/12/21/sysbox-vulnerabilities-gave-codeant-ai-researchers-root-access-to-daytonas-ai-agent-cloud/)
- A secondary analysis says Daytona's default isolation is "plain OCI containers on a shared kernel, with Kata Containers, gVisor, or Sysbox as options". After the change, self-hosting covers only runners and region components, with the control plane staying on Daytona's side — [bex.co, 9 Sep 2026](https://bex.co/blog/2026/09/09/daytona-closed-source-self-hostable-meaning)

#### microsandbox — Apache-2.0, Rust core, SDKs including Go; libkrun microVMs
- Features: "Fork live sandboxes... Save running sandbox state and restore later". It runs on Linux, macOS and Windows and uses OCI images. "Average boot times under 100 milliseconds". "Embeddable: Spawn VMs right within your code. No setup server. No long-running daemon". "Secrets That Can't Leak".
- Requirements: macOS on Apple Silicon, Linux with "KVM enabled", Windows with "WHP enabled". The project warns that it is "still beta software".
- The Go SDK is `github.com/superradcompany/microsandbox/sdk/go`; `EnsureRuntime` "Downloads the microsandbox runtime... on first run".
- Source for the three bullets above: [microsandbox README](https://github.com/superradcompany/microsandbox)
- Isolation: each sandbox has "its own Linux kernel... (built from libkrunfw)... scheduled by a hardware hypervisor... through the libkrun VMM". The in-guest `agentd` is PID 1 and talks to the host over `virtio-console` — [microsandbox isolation docs](https://docs.microsandbox.dev/security/isolation)
- Networking: an in-process smoltcp TCP/IP stack "requiring no root privileges, no TAP devices", with DNS interception, TLS MITM and secret injection. The default `NetworkPolicy::public_only()` denies loopback, private, link-local and metadata addresses (merged 25 Mar 2026) — [microsandbox PR #447](https://github.com/superradcompany/microsandbox/pull/447)
- Secrets: the guest sees a placeholder, and the host proxy swaps in the real value only for allowed hosts after TLS identity checks — [microsandbox secrets docs](https://docs.microsandbox.dev/security/secrets)
- A managed cloud option exists ("connect to our managed cloud and keep the same sandbox workflow") — [microsandbox docs](https://docs.microsandbox.dev)

#### BoxLite — Apache-2.0, Rust core, Go/Python/Node/Rust/C SDKs
- "A hardware-isolated micro-VM that runs any OCI image — and it persists".
  - Daemonless library with optional `boxlite serve` REST server.
  - KVM or Hypervisor.framework, plus an OS sandbox (seccomp or sandbox-exec).
  - `allow_net` egress allowlist and host-proxy secret injection.
  - Per-box QCOW2 copy-on-write disk; PTY.
  - "Distribute" mode: a shared control plane plus VM runners in AWS or GCP.
  - The Go SDK needs Go 1.24+ with CGO.
- Users listed in the README: Pydantic AI, Databricks Omnigent, Alibaba AgentScope Runtime, ByteDance deer-flow and others. Created 7 Dec 2025.
- Source: [BoxLite README](https://github.com/boxlite-ai/boxlite)

#### kubernetes-sigs/agent-sandbox — Apache-2.0, Go
- Core and extensions: the `Sandbox` CRD provides a "single, stateful pod with a stable identity and persistent storage", with pause and resume. Extensions are `SandboxTemplate`, `SandboxClaim` and `SandboxWarmPool`. Low-level isolation is delegated to "gVisor or Kata Containers... via `RuntimeClass`". SDKs: Go `sigs.k8s.io/agent-sandbox/clients/go/sandbox` and Python `k8s-agent-sandbox` — [agent-sandbox README](https://github.com/kubernetes-sigs/agent-sandbox/blob/main/README.md)
- v1.0.15 (17 Dec 2026) adds PVC retention policies, namespace-scoped controllers, GKE Pod Snapshot extensions in the Go and TypeScript SDKs, and `sandboxd` fixes — [agent-sandbox releases](https://github.com/kubernetes-sigs/agent-sandbox/releases)
- Kubernetes blog explainer — [Kubernetes blog, 20 Mar 2026](https://kubernetes.io/blog/2026/03/20/running-agents-on-kubernetes-with-agent-sandbox/)

#### Alibaba OpenSandbox (now `opensandbox-group/OpenSandbox`) — Apache-2.0
- Runtime backends: Docker (single host), Kubernetes (`BatchSandbox` with pre-warmed `Pool`s, or agent-sandbox), and "Fast Sandbox" Firecracker microVMs on pre-warmed "Fastlet" pods. The lifecycle server is FastAPI (Python) with SQLite or PostgreSQL for catalog data. SDKs: Python, Java/Kotlin, TS, C#, Go — [OpenSandbox architecture](https://github.com/alibaba/OpenSandbox/blob/main/docs/architecture/index.md)
- Fast Sandbox benchmarks: "65.3 ms P50 (serial)" create, "up to 800 concurrent live MicroVMs per Fastlet", "~10.2 MiB Firecracker PSS... per 2 GiB sandbox", and full memory and disk pause/resume — [OpenSandbox README](https://github.com/alibaba/OpenSandbox/blob/main/README.md)
- `execd` is the in-sandbox daemon on port 44772. It provides SSE command streaming, stateful shells, Jupyter contexts, PTY over WebSocket, files, metrics and a port proxy. Its "isolated sessions" use bubblewrap, with optional seccomp/Landlock hardening and eBPF auditing — [OpenSandbox execd](https://github.com/alibaba/OpenSandbox/blob/main/docs/architecture/data-plane/execd.md)
- Egress: modes are `dns`, `dns+nft` and `forward`, with a Credential Vault for TLS credential injection — [OpenSandbox server config](https://github.com/alibaba/OpenSandbox/blob/main/server/configuration.md). Under gVisor the egress sidecar is "rejected with `400`; gVisor lacks iptables/nft `nat` table", and Kubernetes pause/resume is not supported — [OpenSandbox secure container guide](https://github.com/opensandbox-group/OpenSandbox/blob/main/docs/guides/secure-container.md)

#### Kata Containers — Apache-2.0 (Go/Rust)
- Host support: 64-bit hosts with hardware virtualization (Intel VT-x, AMD SVM, ARM Hyp, IBM Power, s390x SIE), checked with `kata-runtime check`. Components: containerd shimv2 runtime (Go and Rust `runtime-rs`), in-VM agent, optional built-in `dragonball` VMM. "Architecture 4.0" docs exist — [Kata README](https://github.com/kata-containers/kata-containers)
- Used as the pluggable microVM option in GKE Agent Sandbox and in OpenSandbox ("Kata (QEMU / CLH)", "Kata (Firecracker)") — [GKE doc](https://docs.cloud.google.com/kubernetes-engine/docs/concepts/machine-learning/agent-sandbox); [OpenSandbox secure container guide](https://github.com/opensandbox-group/OpenSandbox/blob/main/docs/guides/secure-container.md)

#### gVisor — Apache-2.0, Go; the main no-KVM option
- Platforms: "when running on bare-metal... the KVM platform will provide the best performance. The `systrap` platform is a better choice when running inside a VM, or on a machine without virtualization support". systrap uses seccomp `SECCOMP_RET_TRAP` and became the default in mid-2023. ptrace is unsupported and expected to be removed — [gVisor platform guide](https://gvisor.dev/docs/architecture_guide/platforms/)
- Production use: Google Agent Platform sandboxes [docs](https://docs.cloud.google.com/gemini/platform/scale/sandbox), GKE Agent Sandbox [docs](https://docs.cloud.google.com/kubernetes-engine/docs/concepts/machine-learning/agent-sandbox), Cloud Run gen1 [docs](https://docs.cloud.google.com/run/docs/securing/security), and Agent Substrate [repo](http://github.com/agent-substrate/substrate)
- Cua's SDK runs local container sandboxes with "`gvisor` (auto when installed), `runc`, on Docker or Podman" — [Cua local runtimes](https://cua.ai/docs/cua-sdk/guides/local-runtimes)

#### Firecracker ecosystem changes
- firecracker-containerd: "As of November 10 2026, this project is no longer maintained". Suggested alternatives are Nitro Sandboxes (closed source), Kata Containers, apple/container, nerdbox (libkrun) and Lima — [firecracker-containerd README](https://github.com/firecracker-microvm/firecracker-containerd)
- firecracker-go-sdk is archived according to the GitHub API (last push 10 Nov 2026; last release v1.0.0 on 7 Sep 2022) — [firecracker-go-sdk](https://github.com/firecracker-microvm/firecracker-go-sdk)
- Docker chose not to use Firecracker for Docker Sandboxes because it "has no native support for macOS or Windows, full stop" — [Docker blog, 16 Apr 2026](https://www.docker.com/blog/why-microvms-the-architecture-behind-docker-sandboxes/)

#### Flintlock (Liquid Metal) — MPL-2.0, Go
- A service that manages microVMs on a host using "the Cloud Hypervisor and Firecracker VMMs". It exposes a gRPC/HTTP API for create, get, list, pause, resume and delete. It can "Snapshot, restore and clone microVMs on a host", use OCI images for volumes, kernel and initrd, attach TAP or macvtap, share virtiofs (CH only), "Talk to a guest agent in the microVM over a vsock device", and export Prometheus metrics. It is orchestrated by "Battery" (a warm-pool manager) and "Brigade" (a fleet scheduler). It was created by Weaveworks staff ("RIP Weaveworks") — [Flintlock README](https://github.com/liquidmetal-dev/flintlock)

#### nerdbox (containerd) — Apache-2.0, Go; libkrun
- "(Experimental)... a containerd runtime shim which isolates container processes using a virtual machine". It runs Linux containers on Linux and macOS ("soon Windows"), is rootless by default, and uses one VM per container. It requires libkrun ≥1.18 — [nerdbox README](https://github.com/containerd/nerdbox)

#### Arrakis — AGPL-3.0, Go; Cloud Hypervisor
- Self-hosted sandboxes, each in a microVM running Ubuntu with a code-execution service, VNC and Chrome. It offers a REST API, Python SDK and MCP server, snapshot-and-restore "backtracking", and automatic port forwarding. "`cloud-hypervisor` only works with `/dev/kvm`... we only support Linux machines" — [Arrakis README](https://github.com/abshkbh/arrakis). Last push 2 Jun 2025 (GitHub API).

#### Docker Sandboxes — closed tooling as far as found
- MicroVM isolation launched for macOS and Windows on 30 Jan 2026, with network allow/deny lists and a private Docker daemon per sandbox — [Docker blog, 30 Jan 2026](https://www.docker.com/blog/docker-sandboxes-run-claude-code-and-other-coding-agents-unsupervised-but-safely/)
- Docker "built a new VMM" running on Hypervisor.framework, Windows Hypervisor Platform and Linux KVM — [Docker blog, 16 Apr 2026](https://www.docker.com/blog/why-microvms-the-architecture-behind-docker-sandboxes/). The product page says it runs on macOS, Windows and Linux and "Docker Desktop isn't required" — [Docker Sandboxes product page](https://www.docker.com/products/docker-sandboxes/)
- All outbound TCP goes through a host-side proxy that enforces policy and swaps "a sentinel credential with the real value". An MCP gateway runs on the host side — [Docker Sandboxes architecture](https://docs.docker.com/ai/sandboxes/architecture)
- Cloud sandboxes (`sbx --cloud run claude`) live "1 hour by default, up to 24" and cost "Per second, from 0.07 an hour". Local sandboxes are free — [Docker blog, 21 Dec 2026](https://www.docker.com/blog/docker-sandboxes-local-vs-cloud/)

#### Cua — computer-use sandboxes
- Licensing: MIT for the SDK, Cua Driver, Lume and most of the repo. Cua Spaces and `cua-spacesd` are "source-available under FSL-1.1-MIT... no competing hosted service". Lume creates "macOS and Linux VMs on Apple Silicon using Apple's Virtualization.Framework" — [Cua README](https://github.com/trycua/cua/blob/main/README.md)
- Runtimes:
  - Local: gVisor or runc (Docker or Podman), QEMU, Lume, and microVMs (Firecracker on Linux with KVM, `vz`, or Apple Containerization on macOS 26).
  - Your own cloud: AWS, GCP, Azure, Hetzner, Modal.
  - Other providers: E2B, Daytona, Modal.
  - QEMU uses "TCG otherwise" when no hardware accelerator exists.
  - Sources: [Cua how sandboxes work](https://cua.ai/docs/cua-sdk/concepts/how-sandboxes-work); [Cua local runtimes](https://cua.ai/docs/cua-sdk/guides/local-runtimes)
- "Cua Cloud (Fleets) ended on 18 October 2026". Cua Driver (MIT) was released on 22 Apr 2026 for background, window-level computer use on macOS, Windows and Linux (v0.8) — [Cua blog, 13 Jul 2026](https://cua.ai/blog/computer-use-2-ai-engineer-worlds-fair). Teams costs $30 per seat per month — [Cua SDK docs](https://cua.ai/docs/cua-sdk)

#### Unikraft / Unikraft Cloud — commercial platform; OSS unikernel tooling
- Sandboxes: "cold start & scale-to-zero < 10 ms", one hardware-isolated microVM per sandbox, a "network shield" microVM that filters egress and injects secrets, and branching/checkpoints "in < 10 ms" (docs dated 17 Dec 2026) — [Unikraft sandboxes](https://unikraft.com/docs/use-cases/sandboxes)
- Plans: Hobby $0 (2 running / 5 standby instances), Team $39/month, Pro $199/month (24 running / 5,000 standby), and Enterprise with "On-prem / BYOC" — [Unikraft pricing](https://unikraft.com/pricing/). Unikraft OSS builds unikernels (`kraft`). The cloud runs on "dedicated hosts, in your cloud account, or on your own servers" by arrangement — [Unikraft FAQ](https://unikraft.com/docs/faq)

#### Edera — Xen-based zones; works without nested virtualization (with caveats)
- Zones are lightweight VMs on a Xen-based hypervisor whose control stack is rewritten in Rust. "This design avoids the need for nested virtualization, making Edera compatible with nearly all cloud instance types". It integrates with Kubernetes via RuntimeClass, or the `protect` CLI is used outside Kubernetes — [Edera architecture](https://docs.edera.dev/technical-overview/architecture/overview/)
- Two backends:
  - Xen (recommended): "Edera-built and maintained kernel", reboot required, bootloader modified, nested virtualization "Not required".
  - KVM: your own kernel, but it needs nested virtualization when not on bare metal.
  - Source: [Edera install guide](https://docs.edera.dev/guides/install/edera-installer/)
- PV zones need "no hardware virtualization required" — [krata technical overview](https://github.com/edera-dev/krata/blob/main/technical-overview.md); rationale for cloud VMs without VT-x — [Edera blog, 1 Jul 2025](https://edera.dev/stories/why-edera-built-on-xen-a-secure-container-foundation)
- Edera 1.14 (4 Dec 2026) shipped an "Agent Runtime" Python SDK and a Fork CRD, snapshot/restore for KVM and Xen PV zones, and CRI conformance results — [Edera 1.14](https://edera.dev/stories/edera-1-14-agent-runtime-sdk-fork-crd-cri-conformance-zone-snapshots). Open components are krata (GPL-2.0, "a component of Edera Protect") and styrolite (Apache-2.0) — [krata](https://github.com/edera-dev/krata)

#### Coder — AGPL-3.0, Go
- "Workspaces are defined with Terraform, connected through a secure Wireguard® tunnel, and automatically shut down when not used". Production needs PostgreSQL 13+ — [coder/coder](http://github.com/coder/coder)
- "Coder Agents" (introduced in v2.32; replaces Coder Tasks, which was deprecated in 2.34) runs the agent loop in the control plane. "No API keys in workspaces", and tool calls run over the existing workspace connection — [Coder Agents docs](https://coder.com/docs/coder-agents); [Coder ESR upgrade notes](https://coder.com/docs/install/operate/upgrade/esr-2-29-2-34-upgrade.md)
- "Agent Firewall" (formerly Agent Boundaries) is a process-level network firewall in the Premium tier. It is "being phased out in favor of more comprehensive approaches to sandboxing workspaces" — [Coder Agent Firewall](https://coder.com/docs/ai-governance/agent-firewall)

#### OpenHands runtime (agent-server) — MIT, Python
- `DockerWorkspace` runs the prebuilt `ghcr.io/openhands/agent-server` image, a FastAPI HTTP/WebSocket server for commands, files, events, desktop and VSCode. `APIRemoteWorkspace` connects to a runtime API, and the hosted `runtime.all-hands.dev` is "designed primarily for benchmark evaluation" — [OpenHands Docker sandbox](https://docs.openhands.dev/sdk/guides/agent-server/docker-sandbox); [agent-server overview](https://docs.openhands.dev/sdk/guides/agent-server/overview); [API sandbox](https://docs.openhands.dev/sdk/guides/agent-server/api-sandbox); [SDK architecture](https://docs.openhands.dev/sdk/arch/overview)
- With `OH_CONVERSATION_RUNTIME=docker`, each conversation gets its own container, started on demand and suspended after `OH_CONVERSATION_IDLE_TTL_SECONDS` — [agent-server README](https://github.com/OpenHands/software-agent-sdk/blob/main/openhands-agent-server/openhands/agent_server/README.md)

#### SWE-ReX — MIT, Python
- A "runtime interface for interacting with sandboxed shell environments". It handles interactive shell sessions and parallel runs. Backends: local, Docker, AWS Fargate, Modal, and Daytona (WIP) — [SWE-ReX README](https://github.com/SWE-agent/SWE-ReX)

#### Other projects with real use (brief)
- AIO Sandbox (`agent-infra/sandbox`, Apache-2.0) puts browser (VNC/CDP), shell, file, VSCode Server, Jupyter and MCP "in a single Docker container". Its quick-start runs it with `--security-opt seccomp=unconfined`, and it has a Go SDK (`github.com/agent-infra/sandbox-sdk-go`) — [AIO Sandbox README](https://github.com/agent-infra/sandbox)

#### Running without KVM; WSL2 note
- Needs `/dev/kvm` or a hypervisor:
  - E2B runtime ("Linux with KVM") — [E2B runtime](https://github.com/e2b-dev/runtime)
  - microsandbox (KVM, HVF or WHP) — [microsandbox](https://github.com/superradcompany/microsandbox)
  - BoxLite (KVM or HVF) — [BoxLite](https://github.com/boxlite-ai/boxlite)
  - Kata (VT-x/SVM) — [Kata](https://github.com/kata-containers/kata-containers)
  - Arrakis (`/dev/kvm`) — [Arrakis](https://github.com/abshkbh/arrakis)
  - Cua's Firecracker runtime ("Linux with KVM") — [Cua](https://cua.ai/docs/cua-sdk/guides/local-runtimes)
- Works without KVM:
  - gVisor systrap — [gVisor](https://gvisor.dev/docs/architecture_guide/platforms/)
  - Plain runc/Docker/Podman containers, as in OpenSandbox's `runc` mode and Cua's container runtimes — [OpenSandbox](https://github.com/opensandbox-group/OpenSandbox/blob/main/docs/guides/secure-container.md); [Cua](https://cua.ai/docs/cua-sdk/guides/local-runtimes)
  - QEMU TCG emulation — [Cua](https://cua.ai/docs/cua-sdk/guides/local-runtimes)
  - Edera Xen PV, but only with an Edera host kernel — [Edera](https://docs.edera.dev/guides/install/edera-installer/)
- WSL2: `.wslconfig` key `nestedVirtualization` defaults to `true` ("enabling other nested VMs to run inside WSL 2") and is "Only available on Windows 11". The same page documents `systemd=true` in `wsl.conf` (page updated 16 Oct 2026) — [WSL advanced settings](https://learn.microsoft.com/en-us/windows/wsl/wsl-config)

### Inferences
- **Most mature and active Apache-2.0 building blocks for a self-hosted agent sandbox (Dec 2026):** Firecracker, gVisor, Kata, Cloud Hypervisor, libkrun, kubernetes-sigs/agent-sandbox, Agent Substrate, E2B runtime, OpenSandbox, microsandbox and BoxLite.
- **Projects to avoid or treat as frozen:** Daytona upstream (closed), firecracker-containerd and firecracker-go-sdk (archived), and Arrakis (dormant since June 2025).
- **Licenses matter for a hosted service** (not legal advice):
  - AGPL-3.0 (Coder, Arrakis, Nightona) can oblige you to publish modified source to network users.
  - MPL-2.0 (Flintlock) is file-level copyleft.
  - FSL-1.1-MIT (Cua Spaces) forbids competing hosted services for two years.
  - Apache-2.0 and MIT projects are the safest to embed or copy.
- **Cross-OS support:** only libkrun-based projects (microsandbox, nerdbox, BoxLite on Mac and Linux) and Docker's closed VMM cover macOS hosts. Firecracker is Linux-only, and Docker said this was why it built its own VMM. microsandbox is the only open-source project found that claims Windows-native (WHP) support.
- **WSL2 laptops may be able to run KVM-based stacks.** WSL2 on Windows 11 enables nested virtualization by default, so `/dev/kvm` may exist inside WSL2 when the CPU and BIOS allow it. This is not stated explicitly in the doc and needs a test on real volunteer machines. Windows 10 WSL2 lacks the setting, so those hosts would need gVisor or plain containers.
- **gVisor's coverage gap.** gVisor is the only widely used open-source option that keeps strong isolation without KVM. But OpenSandbox documents gaps: no iptables nat (so no egress sidecar) and no rootfs-commit pause/resume. Any platform using gVisor as a fallback tier needs a different egress-control mechanism, such as a host-side proxy.
- **Shared-kernel containers are risky.** The Daytona/Sysbox breach (Oct–Dec 2026: root on runners hosting 100+ orgs from a single paid account) is the clearest recent evidence that shared-kernel container isolation is a real risk for multi-tenant agent sandboxes.

### Gaps
- Daytona's open-source license: the GitHub API shows no detected license, while the Nightona fork says AGPL-3.0. I did not read the LICENSE file.
- E2B runtime: I did not read `docs/ARCHITECTURE.md` or `embed/README.md`, so exact Embed host requirements (CPU, RAM, kernel version) and whether Nomad and Consul are still used are unverified.
- microsandbox: I did not verify whether the Go SDK is a CGO/FFI binding or drives a runtime binary. "EnsureRuntime downloads the runtime" suggests a separate binary. I found no production users beyond the README showcase.
- BoxLite: the underlying VMM (likely libkrun) is not named in what I read.
- Docker Sandboxes: I found no public source repository (`github.com/docker/sandboxes` returns 404), and the VMM's name was not found.
- I did not read the READMEs for Anthropic's sandbox-runtime, Hyperlight, apple/container or Incus. Only their GitHub stats are listed.
- gVisor inside WSL2 and libkrun inside WSL2 are untested in any source I found.
- `beam-cloud/beta9` returned 404. Its new location was not found.
- Shields.io star counts are rounded, and crawl-snapshot counts have unknown dates.

## Key question 4 — Which stacks could a small team with its own Go control plane and a Go agent per machine realistically use, embed or copy? (ranked)

### Takeaway
No single open-source stack fits a volunteer fleet (Windows+WSL2, Macs, university servers) out of the box. The best plan is to:
- **copy** E2B runtime's Firecracker design (Go, Apache-2.0) into the existing Firecracker labs code;
- **embed** a libkrun-based microVM library (microsandbox, or BoxLite as the alternative) in the Go agent for hosts where Firecracker cannot run, especially Macs;
- **use gVisor** as the no-KVM fallback tier;
- **copy the API vocabulary** of kubernetes-sigs/agent-sandbox and Agent Substrate (template, claim, warm pool, suspend/resume, actor-on-worker);
- **ship provider adapters** for Anthropic's self-hosted sandbox worker and OpenAI's Agents SDK sandbox client.

### Cited Findings
Facts that drive the ranking (details and sources in Q1–Q3):
- E2B runtime is Apache-2.0 and written in Go. It runs Firecracker microVMs with snapshot templates, `userfaultfd` lazy memory, pause to object storage, auto-resume on traffic, fork, and Docker-image templates. A single-host "Embed" mode needs only "Linux with KVM" — [E2B runtime](https://github.com/e2b-dev/runtime)
- The Firecracker Go SDK and firecracker-containerd were archived on 10 Nov 2026 — [firecracker-containerd](https://github.com/firecracker-microvm/firecracker-containerd); [firecracker-go-sdk](https://github.com/firecracker-microvm/firecracker-go-sdk)
- Firecracker has "no native support for macOS or Windows" — [Docker blog](https://www.docker.com/blog/why-microvms-the-architecture-behind-docker-sandboxes/)
- microsandbox (Apache-2.0) has a Go SDK and runs on Linux KVM, macOS Apple Silicon and Windows WHP, with no daemon. It has user-space networking without root or TAP, a public-only default policy, placeholder secret injection, and fork/snapshot. It is beta — [microsandbox](https://github.com/superradcompany/microsandbox); [PR #447](https://github.com/superradcompany/microsandbox/pull/447)
- BoxLite (Apache-2.0) has a Go SDK (CGO), KVM or HVF, persistent QCOW2 disks, a REST server mode, and named framework adopters — [BoxLite](https://github.com/boxlite-ai/boxlite)
- agent-sandbox is Apache-2.0 with a Go SDK and the Sandbox/Template/Claim/WarmPool CRDs — [agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox/blob/main/README.md). Agent Substrate is Apache-2.0 at 1.0, with the actor/worker snapshot model, egress-gateway credential injection and SPIFFE identity — [Agent Substrate](http://github.com/agent-substrate/substrate)
- gVisor systrap suits machines "without virtualization support" — [gVisor](https://gvisor.dev/docs/architecture_guide/platforms/). Cua runs gVisor "on Docker or Podman" — [Cua](https://cua.ai/docs/cua-sdk/guides/local-runtimes)
- OpenSandbox (Apache-2.0) documents an in-sandbox `execd` API (PTY/WebSocket, Jupyter, files, bubblewrap sessions) and DNS+nftables egress with a credential vault — [OpenSandbox execd](https://github.com/alibaba/OpenSandbox/blob/main/docs/architecture/data-plane/execd.md); [config](https://github.com/alibaba/OpenSandbox/blob/main/server/configuration.md)
- Anthropic's self-hosted sandbox worker "needs only outbound HTTPS" and ships prebuilt in the Go SDK — [Anthropic self-hosted sandboxes](https://platform.claude.com/docs/en/managed-agents/self-hosted-sandboxes). OpenAI's Agents SDK accepts external sandbox clients that implement documented base classes — [OpenAI custom providers](https://openai.github.io/openai-agents-python/sandbox/custom-providers/)
- Flintlock (MPL-2.0, Go) manages Firecracker and Cloud Hypervisor with snapshot/restore/clone and a vsock guest agent — [Flintlock](https://github.com/liquidmetal-dev/flintlock)
- Edera avoids nested virtualization only with its own Xen host kernel and bootloader changes — [Edera install](https://docs.edera.dev/guides/install/edera-installer/)

### Inferences
Ranking (my judgement, based on the findings above):
1. **E2B runtime — copy its design and selected code into the existing Firecracker "hosted labs".**
   - Why: it uses the same VMM (Firecracker) and the same language (Go), under a permissive license.
   - Its parts map one-to-one onto a control-plane/agent split: API to control plane, orchestrator to per-machine agent, `envd` to the in-VM daemon, client-proxy to gateway.
   - It already solves what the labs lack: lazy `userfaultfd` restore, memory and disk diffs uploaded to object storage on pause (the same idea as copying VPS disks to S3), auto-pause and resume-on-traffic, fork, and Docker-image templates.
   - Caveats: KVM is required; adopting the full multi-node stack would pull in PostgreSQL, Redis, ClickHouse and object storage. Lifting `envd` and the snapshot/diff logic is likely cheaper than running E2B wholesale.
2. **microsandbox (first choice) or BoxLite (alternative) — embed as a second backend in the Go agent.**
   - Why: this is the only open-source path to hardware-isolated sandboxes on Mac volunteers (libkrun on Hypervisor.framework). microsandbox also claims Windows-native WHP support.
   - Both are daemonless libraries with OCI images, egress allowlists, secret injection and snapshot/fork. That matches the sandbox feature set buyers now expect from clouds (Q1/Q2).
   - Caveats: both are young (microsandbox calls itself beta), the Go bindings wrap a Rust runtime, and the snapshot formats differ from Firecracker's. Run a bake-off on real volunteer hardware before committing.
3. **kubernetes-sigs/agent-sandbox and Agent Substrate — copy the API and lifecycle model, not the code.**
   - Their resource model (Sandbox, Template, Claim, WarmPool, suspend/resume) and Substrate's "actors on workers" model (snapshot idle agents to storage, resume them on any worker, egress gateway with credential injection, per-agent identity) are becoming the shared vocabulary on GKE and in CNCF.
   - A home-grown Go control plane can follow the same API shapes without running Kubernetes on volunteer machines.
4. **gVisor (runsc, systrap) — the fallback tier for hosts without usable KVM.** Examples are Windows 10 WSL2 and servers whose admins refuse nested virtualization. It plugs into Podman as an OCI runtime (Cua uses it with Podman). Caveats: partial syscall compatibility, and egress control must happen outside the sandbox because gVisor lacks iptables nat (per OpenSandbox).
5. **OpenSandbox — copy `execd` and the egress design.** Its in-sandbox API (SSE commands, PTY over WebSocket, Jupyter contexts, files, bubblewrap sub-sessions) and its DNS+nftables egress with a TLS credential vault are a complete, Apache-licensed reference. Its Fast Sandbox numbers (65 ms P50 create, ~10 MiB Firecracker overhead per sandbox, 800 microVMs per node) are useful targets. Caveat: the lifecycle server is Python and Kubernetes-centric at scale.
6. **Provider adapters (integration, not infrastructure).**
   - An Anthropic Managed Agents self-hosted worker matches a dial-out Go agent: it polls over outbound HTTPS and runs tool calls locally.
   - An OpenAI Agents SDK sandbox client package (`BaseSandboxClient`/`BaseSandboxSession`) makes the platform selectable next to E2B, Modal, Daytona, Cloudflare and Vercel.
   - This is how AWS (Lambda MicroVMs) and Google (GKE Agent Sandbox) reached agent builders in 2026.
7. **Flintlock — optional.** It is a maintained Go microVM manager (Firecracker and Cloud Hypervisor; snapshot/restore/clone; vsock agent; warm-pool companion "Battery"). It could replace direct Firecracker API calls, but it adds containerd and MPL file-level copyleft. It is less useful if the team already drives Firecracker's API directly.
8. **Cua (MIT parts: Lume, Cua Driver).** Useful only if the product offers computer-use or macOS desktops on Mac volunteer machines. Avoid the FSL-licensed Spaces for a hosted service.

Not recommended for this team:
- Daytona upstream or Nightona: AGPL, upstream frozen, and shared-kernel Sysbox exploited in 2026.
- firecracker-containerd and firecracker-go-sdk: archived.
- Arrakis: dormant and AGPL.
- Kata: a containerd/Kubernetes shim, heavier than calling Firecracker directly; Linux-only.
- Edera: needs a Xen host kernel; commercial.
- Coder: AGPL, a dev-environment platform. Its "agent loop in the control plane, no keys in workspace" pattern is worth copying, though.
- Unikraft Cloud: commercial; its OSS part is unikernel tooling.
- OpenHands agent-server and SWE-ReX: harness-side Python. Treat them as clients the platform should support (for example, run the `ghcr.io/openhands/agent-server` image inside a sandbox), not as infrastructure.

### Gaps
- No source compares boot or restore latency, or memory density, across Firecracker, libkrun (microsandbox/BoxLite) and gVisor on the same consumer hardware. On laptops and inside WSL2 nested virtualization especially, these numbers would need in-house benchmarks.
- I did not verify that microsandbox's or BoxLite's snapshot or fork can be moved between machines (needed for "restart on another machine" like the VPS disk copy). The READMEs show local snapshot files and `.boxlite` export/import archives, but say nothing about cross-host restore with memory.
- I did not check whether E2B runtime's `envd` can be used on its own (separately buildable, no API dependencies). That needs a code read.
- I found no source on running gVisor with Podman rootless inside WSL2.
