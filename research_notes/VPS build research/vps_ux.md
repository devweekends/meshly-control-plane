# VPS UX in real cloud products: create, list, detail, console, states, warnings (for Meshly's VPS kind)

Scope note: researched 2026-11-15 from official docs (DigitalOcean, Hetzner, Vultr, Akamai/Linode, AWS Lightsail, Fly.io, Render, GitHub Codespaces, Coder, GCP, AWS EC2 Spot, Vast.ai, Akash). Docs describe the UI in text; no screenshots were inspected directly, so pixel-level layout claims are avoided. Railway, Oracle Cloud and TensorDock were not covered (tool budget); see Gaps.

Meshly dashboard context (local skim of `web/src/pages/jobs.tsx`, `deploy.tsx`): pages already use shared primitives `components/ui/{button,card,choice,confirm,copy,input,select,status,switch,table,tabs,tooltip,feedback}`, `lib/poll` for status polling, `sonner` toasts, lucide icons. The recommendations below map onto those (e.g. `choice` for size cards, `copy` for command boxes, `confirm` for type-the-name delete, `status` for badges, `tabs` for the detail page).

## 1. Create flow: steps, fields, defaults, pricing, required fields

### Takeaway
Every major VPS console follows the same order: where (region) → what OS (image) → how big (plan cards with price) → how you log in (SSH key or password) → optional extras (backups, networking, user data) → name → Create, with a live price summary. A minimal Meshly form can copy the core five (image, size, placement, SSH key, name) and drop everything else.

### Cited Findings
- **DigitalOcean order**: Region → Image → Configuration type (Bundled vs v5) → CPU options → Size/plan → Additional storage → Backups → Authentication → Networking → Monitoring → Additional options (startup scripts) → Finalize (quantity, hostname, tags, project) → Create Droplet. — [DO: Create a Droplet](https://docs.digitalocean.com/products/droplets/how-to/create/)
- DO region is preselected: "A good default is selected for you, but for the best performance and minimal latency, choose the datacenter nearest to you and your users." Incompatible region options are hidden or disabled. — [DO: Create a Droplet](https://docs.digitalocean.com/products/droplets/how-to/create/)
- DO authentication is a required choice between **SSH key** (labelled more secure) and **Password**. — [DO: Create a Droplet](https://docs.digitalocean.com/products/droplets/how-to/create/)
- DO v5 configuration shows each resource's hourly price and a Summary sidebar with the total hourly cost. — [DO: Create a Droplet](https://docs.digitalocean.com/products/droplets/how-to/create/)
- DO backups toggle ("Enable automated backups") "adds a cost to the Droplet's price depending on the frequency of the backups"; options Basic (weekly/daily, % of monthly cost) or usage-based (per GiB). — [DO: Create a Droplet](https://docs.digitalocean.com/products/droplets/how-to/create/)
- DO add-ons guidance: "Enable only what you need." Hostnames are prefilled from selections; with quantity >1 they become `example`, `example-02`. — [DO: Create a Droplet](https://docs.digitalocean.com/products/droplets/how-to/create/)
- DO after Create: "A progress bar displays how close your Droplet is to being ready." The IP appears when setup completes. A **Create via command line** button generates the equivalent cURL/`doctl` command. — [DO: Create a Droplet](https://docs.digitalocean.com/products/droplets/how-to/create/)
- **Hetzner Cloud order**: Type (plan) → Location → Image → Networking (IPv4+IPv6 / one / none) → SSH key → Volumes → Firewalls → Backups → Placement groups → Labels → Cloud config (32 KiB limit) → Name → **CREATE & BUY NOW**. — [Hetzner: Creating a server](https://docs.hetzner.com/cloud/servers/getting-started/creating-a-server/)
- Hetzner reassures at the plan step: "You will be able to change the performance at any time via the 'Rescale' option." It warns that SSH keys cannot be added through the console after creation. Server names must be unique per project and follow RFC 1123. — [Hetzner: Creating a server](https://docs.hetzner.com/cloud/servers/getting-started/creating-a-server/)
- **Vultr order**: Instance type → Plan category → Plan → Location → Image → Server settings (SSH keys, startup script, firewall) → Hostname and label → Connectivity → IPv4 (on by default)/IPv6 → VPC → **Automatic Backups (on by default; turning off requires confirming you understand the risks)** → DDoS → Limited user login (non-root `linuxuser` with sudo) → cloud-init → Summary and Deploy. — [Vultr: Provisioning Cloud Compute](https://docs.vultr.com/products/compute/cloud-compute/provisioning)
- **Akamai/Linode order**: Region (required, before plan: "You need to select a region before selecting your plan type") → Image → Plan → Label → Tags → Placement group → SSH keys (pick from account list or add) → Root password → Encrypt disk → User data → Networking/firewall → Add-ons (backups, private IP) → **Create Linode**. — [Akamai: Create a compute instance](https://techdocs.akamai.com/cloud-computing/docs/create-a-compute-instance)
- Linode auth rule: "If you're provisioning your Linode with SSH keys, creating a password is optional." "You need to set at least one form of authentication to access your Linode." Firewall opt-out is labelled "No firewall - traffic is unprotected (not recommended)." — [Akamai: Create a compute instance](https://techdocs.akamai.com/cloud-computing/docs/create-a-compute-instance)
- **Lightsail**: region/AZ → platform and blueprint (OS only, or apps like WordPress/LAMP) → plan (bundle) → networking (IPv4/IPv6) → name → tags. — [AWS Lightsail: Create an instance](https://docs.aws.amazon.com/lightsail/latest/userguide/how-to-create-amazon-lightsail-instance-virtual-private-server-vps.html)

### Inferences
- Copy for Meshly's minimal form: (1) Image (Ubuntu LTS preselected, one or two choices), (2) Size as cards (CPU/RAM/disk + price, Hetzner/DO style), (3) Where it runs (Community vs My organization's servers), Meshly's equivalent of "Region", with a good default preselected as DO does, (4) SSH key (pick from account keys or paste one; required, Linode's "at least one form of authentication" rule), (5) Name (prefilled, RFC 1123 validated as Hetzner does), plus a sticky price summary and a "Create via CLI" disclosure (DO) showing the equivalent `meshly` command.
- Skip at MVP: quantity, tags, VPC, firewalls, placement groups, user data, IPv6.
- Backups: Meshly's central copy is always on (it is the data-protection mechanism), so present it as an included, non-optional line item ("Continuous backup: included"), not a toggle. That contrasts with Vultr's default-on toggle.
- Put the honest "where it runs" choice **before** the size, because it changes the promises (owner can read it, restart window). Akamai puts region before plan for a similar reason.

### Gaps
- Exact default authentication method and password rules on DO/Linode are not stated in docs. Whether DO bundled plans display monthly or hourly first is not described (the doc only covers v5 hourly). Hetzner docs don't describe the price display or what happens with no SSH key.
- Railway, Render (no VPS product), Fly Machines' dashboard create flow and Oracle Cloud's create-instance flow were not researched.

## 2. SSH key management and "copy this command" UX

### Takeaway
Keys live at the account level and are picked per server at create time. Connection is a one-line copyable command, and PaaS-style platforms add a CLI wrapper (`fly ssh console`, `render ssh`, `gh codespace ssh`, `coder ssh`) that avoids key setup entirely.

### Cited Findings
- Render: keys are **account-level** (Account settings → SSH Public Keys → "+ Add SSH Public Key": name the key and paste the `.pub` contents). Supported types are ed25519, ecdsa and rsa, plus FIDO hardware keys (YubiKey, i.e. `-sk` variants). — [Render: SSH](https://render.com/docs/ssh)
- Render's per-service **Connect** dropdown has an **SSH** tab with a copyable command. The username is the service ID (`<service-id>-<instance-slug>` targets one instance). On first connect, users are told to check the host key fingerprint against Render's published fingerprints before typing `yes`. Sessions close on redeploy, restart or maintenance. — [Render: SSH](https://render.com/docs/ssh)
- Render CLI: `render ssh` opens an interactive picker of SSH-capable services, or you pass the ID directly. — [Render: SSH](https://render.com/docs/ssh)
- Render also has a dashboard **Shell** page per service with an Instance dropdown when scaled. — [Render: SSH](https://render.com/docs/ssh)
- Linode: SSH keys are selected from the account's key list at create, or added inline. — [Akamai: Create a compute instance](https://techdocs.akamai.com/cloud-computing/docs/create-a-compute-instance)
- Hetzner: SSH key chosen at create, and it cannot be added via the console after creation. — [Hetzner: Creating a server](https://docs.hetzner.com/cloud/servers/getting-started/creating-a-server/)
- Fly: `fly ssh console`, "Connect to a running instance of the current app." Flags: `--machine <id>`, `-s/--select` (pick instance), `-C/--command`, `--pty`, `-u/--user` (default `root`). — [Fly: flyctl ssh console](https://docs.fly.io/flyctl/ssh-console)
- GitHub: `gh codespace ssh -c CODESPACE-NAME` (omit `-c` to pick from a list). "GitHub Codespaces creates a local SSH key automatically to provide a seamless authentication experience." The codespace must run an SSH server. — [GitHub Docs: Codespaces with GitHub CLI](https://docs.github.com/en/codespaces/developing-in-a-codespace/using-github-codespaces-with-github-cli)
- Coder: `coder config-ssh` (with `--dry-run` preview, then confirm) makes each workspace reachable as `ssh coder.<workspace>`. `coder ssh <workspace>` picks the best path but "lacks full parity with standard SSH". `--no-wildcard` writes per-host entries for tools like VS Code Remote-SSH. Coder generates key pairs per user. — [Coder: Workspace access](https://coder.com/docs/user-guides/workspace-access)
- DO Droplet Console gives "one-click SSH access to your Droplet without the need for a password or manual SSH key configuration". The agent fetches keys from the metadata service. — [DO: Droplet Console](https://docs.digitalocean.com/products/droplets/how-to/connect-with-console/)

### Inferences
- Meshly pattern: account-level **SSH keys** page (Settings → SSH keys: Name + Public key textarea). Validate on paste: one line, prefix in {`ssh-ed25519`, `ssh-rsa`, `ecdsa-sha2-nistp256/384/521`, `sk-ssh-ed25519@openssh.com`, `sk-ecdsa-sha2-nistp256@openssh.com`}, base64 body; show the computed SHA256 fingerprint after save; reject private keys ("This looks like a private key. Paste the .pub file instead."). The create form shows a checklist of account keys plus "Add key" inline (Linode style).
- Because a Meshly VPS has no public IP of its own (volunteer laptops behind NAT), the honest "Connect" box is a ProxyCommand-based command (the Coder/Fly model), not `ssh root@IP`. Offer three copy boxes in a "Connect" card:
  1. `meshly ssh <name>` (CLI wrapper, like `fly ssh console`)
  2. `meshly config-ssh` → then `ssh <name>.meshly` (Coder model, works with VS Code Remote-SSH)
  3. a raw `ssh -o ProxyCommand="meshly proxy %h" root@<name>` line for people who won't install anything beyond the CLI
  plus an "Open browser terminal" button.
- Unlike Hetzner (which fixes keys at create), allow adding keys to a running VPS (push to `authorized_keys` via agent). That is a UX win, but say "Applies within ~1 minute" if it's async.

### Gaps
- I did not retrieve `gh codespace ssh --config` (ProxyCommand) output or Coder's exact config text. Both are described from the docs' summaries only, without the ProxyCommand line. No source found on how any provider validates key format in the UI.

## 3. Detail page: lifecycle states, actions, metrics, web console

### Takeaway
Providers expose a small set of user-facing states (DO: new/active/off/archive) or a richer transitional set (Linode: provisioning, booting, running, rebooting, shutting_down, offline, migrating, rebuilding, restoring, deleting…). Destructive actions sit in a separate danger area behind a type-the-name confirm. The browser console is one click from the detail page.

### Cited Findings
- DO Droplet status values are `new`, `active`, `off`, `archive`. "new" means created but not yet usable, and "archive" corresponds to destroyed. Sources are SDK/community docs rather than the official API reference. — [DO Gradient SDK: gpu_droplets](https://gradient-sdk.digitalocean.com/api/python/resources/gpu_droplets.md); [doapi docs](https://doapi.readthedocs.io/en/dev/library/droplets.html); [DO community: when is a droplet ready](https://www.digitalocean.com/community/questions/how-do-i-know-when-an-api-created-droplet-is-ready)
- Linode instance status enum: running, offline, booting, rebooting, shutting_down, provisioning, deleting, migrating, rebuilding, cloning, restoring, stopped. "migrating" means being moved to a new host/region. A create returns `provisioning` and can take a few minutes to reach `running`, with no progress percentage. These come from third-party schema mirrors and a community post, not the official reference page. — [apis.io Linode schema](https://apis.io/schemas/linode/linode-instance/); [linodego instances.go](https://sources.debian.org/src/golang-github-linode-linodego/1.55.0-1/instances.go); [Akamai community: create progress](https://www.akamai.com/cloud/community/questions/23039/linode-api-create-instance-how-do-i-know-the-progress)
- Linode lets users pick a maintenance policy at create: "Migrate" or "Power off / power on". — [Akamai: Create a compute instance](https://techdocs.akamai.com/cloud-computing/docs/create-a-compute-instance)
- DO destroy flow: Settings tab (or Actions menu, or list-row More menu) → **Destroy** → "Droplet Danger Zone" window → optionally tick associated snapshots/volumes (none by default) → **type the Droplet's name** → Destroy. Warning: "Deleting a Droplet permanently and irreversibly destroys the Droplet." "Destroying a Droplet does not destroy its automated backups." Backups remain until retention ends (7 days daily / 4 weeks weekly), listed with a deletion date, restorable to a new Droplet. — [DO: Destroy a Droplet](https://docs.digitalocean.com/products/droplets/how-to/destroy/)
- Hetzner: image change later "erases existing disk data". Resize is "Rescale". — [Hetzner: Creating a server](https://docs.hetzner.com/cloud/servers/getting-started/creating-a-server/)
- **DO Droplet Console**: opened from the Droplet detail page via **Web Console**, or Actions → Connect. Requires the Droplet agent (default since Aug 2021) and outbound access to the metadata service: "Without this access, the Droplet Console cannot authenticate your session." Not available for private Droplets. A separate VNC **Recovery Console** "is like plugging a keyboard and monitor directly into the Droplet" and "doesn't fully support features like copying and pasting". "The Droplet Console is otherwise a better option for general command-line management." — [DO: Droplet Console](https://docs.digitalocean.com/products/droplets/how-to/connect-with-console/)
- **Lightsail browser SSH**: three entry points (quick-connect icon on the instance card, ⋮ menu → Connect, or instance page **Connect** tab → "Connect using SSH"). "The browser-based SSH client requires no software installation, and is available almost immediately after you create an instance." The Connect tab also shows details for your own SSH client. Copy/paste goes through a **clipboard icon** that opens a text box; right-click pastes into the terminal. — [AWS Lightsail: Connect to Linux instances](https://docs.aws.amazon.com/lightsail/latest/userguide/lightsail-how-to-connect-to-your-instance-virtual-private-server.html)
- Coder Web Terminal: xterm.js over WebSocket, "persistent sessions", Unicode and clickable URLs. — [Coder: Workspace access](https://coder.com/docs/user-guides/workspace-access)
- Render: shell sessions close automatically on redeploy, restart or scheduled maintenance. — [Render: SSH](https://render.com/docs/ssh)

### Inferences
- Meshly MVP state machine (badge label → meaning):
  - `Creating` (blue, spinner; "Finding a machine and starting Ubuntu…")
  - `Running` (green)
  - `Stopping` / `Starting` / `Rebooting` (blue, spinner)
  - `Stopped` (grey)
  - `Moving` (amber; the Meshly-specific state, Linode's "migrating": "The machine it ran on went offline. Restarting from the last copy on another machine.")
  - `Waiting for capacity` (amber; no host available)
  - `Failed` (red, with reason and Retry)
  - `Deleting` (spinner), then gone from the list. Keep DO's "archive" concept internal only.
- Detail page tabs: **Overview** (status, size, where it runs, uptime, the "Last saved copy: 42 s ago" indicator, Connect card with copy boxes, CPU/RAM/disk sparklines), **Console** (embedded xterm in-tab with a "Pop out" button that opens a new window; reconnect banner on WebSocket drop; Lightsail-style clipboard hint "Use Ctrl+Shift+V to paste" or a clipboard button), **Backups/Activity** (timeline: created, started, moved from host A to B, copies taken, restores), **Settings** (rename, SSH keys on this VPS, resize, reinstall, danger zone with Delete via type-the-name using existing `confirm` component).
- MVP actions: Start, Stop, Reboot, Open console, Delete (type name). Defer: resize, reinstall/rebuild, snapshots-on-demand, recovery console.
- Console reconnect: because the VPS can move hosts, the terminal must survive reconnection. Show "Disconnected. The VPS is moving to another machine. Reconnecting automatically…" rather than a dead terminal. Note that a move restarts the OS, so shell sessions are lost (like Render's "sessions close on restart").

### Gaps
- No primary source found for whether DO/Lightsail consoles open in a new window vs. in-page, or for their reconnect behaviour and font/size settings. Hetzner's console UX was not retrieved. No official DO/Akamai metrics-tab details were retrieved.

## 4. Communicating risk and limits honestly (wording to adapt)

### Takeaway
The best honest wording is short, concrete and names the failure: Fly ("If you only have a single copy of your data on a single volume, and that drive fails, then the data is lost"), Akash ("storage is lost when… the deployment's lease is closed"), GCP/AWS spot (exact notice windows, "not covered by any SLA"). Meshly should state its loss window and owner-visibility in the same plain style.

### Cited Findings
- Fly volumes: "Each volume exists on one server in a single region." "If you only have a single copy of your data on a single volume, and that drive fails, then the data is lost." Daily snapshots, retained 1-60 days (default 5), but "the snapshots shouldn't be your primary backup method" and "Daily automatic snapshots may not have your latest data." "Volumes don't have built-in replication between them." Fly recommends at least two Machines/volumes per app. — [Fly: Volumes overview](https://docs.fly.io/volumes/overview)
- GCP Spot: "Compute Engine might preempt Spot VMs at any time to reclaim resources." Spot VMs "are not covered by any Service Level Agreement." The shutdown period "is best effort and up to 30 seconds". The preemption notice is 0 s (default) or 120 s via the `preempted` metadata flag. With STOP the VM goes to `TERMINATED` and attached disks remain recoverable (and still billed). Intended "for fault-tolerant workloads, such as batch processing jobs or stateless applications." — [GCP: Spot VMs](https://docs.cloud.google.com/compute/docs/instances/spot)
- AWS Spot: "a warning that is issued two minutes before Amazon EC2 stops or terminates your Spot Instance". AWS recommends polling metadata every 5 seconds. Notices go to EventBridge ("EC2 Spot Instance Interruption Warning") and instance metadata `spot/instance-action`, and "are emitted on a best effort basis." — [AWS: Spot interruption notices](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/spot-instance-termination-notices.html)
- Akash: "The storage is lost when: The deployment is migrated to a different provider. The deployment's lease is closed. Even when relaunched onto the same provider, storage will not persist across leases." Console FAQ: "If your lease is closed, but your deployment isn't, that means your provider closed it." — [Akash: Persistent storage](https://akash.network/docs/network-features/persistent-storage); [Akash Console FAQ](https://console.akash.network/faq)
- Vast.ai (wording collected via search summaries of the docs, attribution to individual pages approximate): "Container storage is lost when instance is destroyed." Volumes "can only attach to instances on the same host". "No data is lost when stopping instances", but storage billing continues. "Always assume your instance will be lost once the lifetime expires and copy out any important data before then." "Expired instances may be deleted 48 hours after expiration… Retrieve your data promptly." — [Vast.ai: Storage types](https://docs.vast.ai/guides/instances/storage/types.md); [Vast.ai: Volumes](https://docs.vast.ai/guides/instances/storage/volumes.md); [Vast.ai: Instances FAQ](https://docs.vast.ai/guides/reference/faq/instances.md)
- Vultr makes users confirm they "understand the risks" to disable default-on backups. — [Vultr: Provisioning](https://docs.vultr.com/products/compute/cloud-compute/provisioning)
- Linode labels the unsafe choice inline: "No firewall - traffic is unprotected (not recommended)." — [Akamai: Create a compute instance](https://techdocs.akamai.com/cloud-computing/docs/create-a-compute-instance)

### Inferences
- Proposed Meshly copy (adapt numbers to the real system):
  - **Create page, "Where it runs" choice, Community card**: "Runs on a volunteer's computer. Cheapest. The computer can go offline at any time. If it does, your VPS restarts on another computer from its last saved copy, usually within 5 minutes. Changes made in the last minute or so before it went offline may be lost. The volunteer who owns the computer could technically read what's on a running VPS, so don't keep secrets here you wouldn't hand to a stranger."
  - **Organization's servers card**: "Runs only on servers your organization added. Only your organization's admins have physical access."
  - **Required checkbox on Community** (Vultr-style acknowledgment): "I understand this VPS can restart on another machine and may lose up to ~1 minute of recent changes."
  - **Overview "Data safety" line**: "Last saved copy: 38 seconds ago · Copies are taken every 30-60 s." Turn amber if >2 min, red if >5 min ("We haven't been able to save a copy for 6 minutes. The host may be unreachable.").
  - **Moving banner**: "The computer running this VPS went offline at 14:02. We're restarting it on another computer from the copy saved at 14:01:34. Anything written after that may be lost. Your shell sessions were closed." Model this on GCP's factual tone.
  - **Not-for list** (GCP-style "best for…"): "Good for: dev boxes, bots, side projects, CI runners, game servers. Not for: databases that can't lose a minute of writes, secrets, or anything that needs 100% uptime."
  - Avoid "secure", "guaranteed" and "always on". Say "no uptime guarantee (SLA)" as GCP does.

### Gaps
- TensorDock wording not retrieved. No source found on how providers display "last backup X ago" in a live indicator. That pattern is my recommendation, not a cited precedent.

## 5. Billing display

### Takeaway
Mainstream VPS clouds bill a powered-off server as if running, because resources stay reserved. To stop paying, you delete (optionally after snapshotting). Prices are shown hourly with a monthly cap or estimate.

### Cited Findings
- DO bundled Droplets: "billed per second with a minimum charge of 60 seconds or $0.01"; "Usage is capped at 672 hours (28 days) per month"; v5 Droplets "do not have a monthly usage cap." Powered-off Droplets are still billed "because the compute resources stay reserved on the hypervisor". "To end billing, destroy the Droplet." — [DO: Droplet pricing](https://docs.digitalocean.com/products/droplets/details/pricing/)
- DO destroy: "Associated resources that you do not destroy remain in your team, and billing continues for them." — [DO: Destroy a Droplet](https://docs.digitalocean.com/products/droplets/how-to/destroy/)
- Hetzner: powering off does not stop charges. For long pauses, take a snapshot, delete the server and recreate it later (snapshots cost less than idle servers). Unassigned Primary IPs keep billing. (Via search summary of Hetzner's billing FAQ.) — [Hetzner Cloud billing FAQ](https://docs.hetzner.com/cloud/billing/faq/)
- GCP Spot: disks of a stopped/preempted VM remain and "still incur storage charges". — [GCP: Spot VMs](https://docs.cloud.google.com/compute/docs/instances/spot)
- Vast.ai: stopped instances keep data but storage billing continues until destroyed. — [Vast.ai: Instances FAQ](https://docs.vast.ai/guides/reference/faq/instances.md)
- DO backups price as a % of monthly cost (Basic) or per GiB (usage-based). — [DO: Create a Droplet](https://docs.digitalocean.com/products/droplets/how-to/create/)

### Inferences
- Meshly can be more generous and more honest. A stopped community VPS holds no host capacity, so charge **only storage while stopped** and say it plainly on the Stop dialog: "While stopped you pay only for disk (X credits/hour). Delete the VPS to stop all charges."
- Show price in credits/hour on size cards with an "≈ N credits/month" sub-line (DO/Hetzner convention), and a sticky summary ("Total: 4 credits/hour · ≈ 2,900/month"). Show the remaining credit balance and "≈ runs for N days at this size" in the summary, since Meshly uses credits (`credits.tsx` exists).
- Low-balance behaviour must be stated up front (e.g. "When credits run out, the VPS is stopped, not deleted. Disk is kept for 7 days.") Vast's expiry wording ("Retrieve your data promptly") is the cautionary model.

### Gaps
- Lightsail/Vultr/Linode/Hetzner exact price-display formats (monthly-first vs hourly-first) were not confirmed from docs. Credits-based billing UX (Fly, Railway) was not researched.

## 6. Recommendation: Meshly screen list, minimum fields, MVP states/actions, copy

### Takeaway
Ship four surfaces: VPS list, Create, Detail (Overview / Console / Backups & Activity / Settings) and account SSH keys. Copy the DO/Hetzner create order, the DO type-the-name destroy, the Lightsail one-click console, and the Coder/Fly ProxyCommand connect pattern. Put Meshly-specific honesty (owner can read it, ~1 min loss window, ~5 min restart) on the create choice, the overview and the moving banner.

### Cited Findings
- (Synthesis of sections 1-5. Precedents: DO create/destroy/console — [DO create](https://docs.digitalocean.com/products/droplets/how-to/create/), [DO destroy](https://docs.digitalocean.com/products/droplets/how-to/destroy/), [DO console](https://docs.digitalocean.com/products/droplets/how-to/connect-with-console/); Lightsail connect tab — [Lightsail connect](https://docs.aws.amazon.com/lightsail/latest/userguide/lightsail-how-to-connect-to-your-instance-virtual-private-server.html); Render account keys + Connect dropdown — [Render SSH](https://render.com/docs/ssh); Coder config-ssh — [Coder](https://coder.com/docs/user-guides/workspace-access); Fly loss wording — [Fly volumes](https://docs.fly.io/volumes/overview).)

### Inferences
- **/vps (list)**: table (existing `table` + `status`) with columns Name · Status badge · Size (2 vCPU · 4 GB · 40 GB) · Runs on (Community / Org name) · Last saved copy (e.g. "41 s ago") · Cost/hr · row actions (Console, ⋮ Start/Stop/Reboot/Delete). Lightsail-style quick "Console" icon per row. Empty state: "Create your first VPS: an Ubuntu box with root and SSH, ready in about a minute." plus Create button.
- **/vps/new (create)**, single page, top to bottom:
  1. **Where it runs** (`choice` cards: Community / My organization's servers, with the honest copy from section 4 and the required acknowledgment checkbox on Community)
  2. **Image** (Ubuntu 24.04 LTS preselected; one card is fine)
  3. **Size** (`choice` cards: e.g. Small 1 vCPU/1 GB/20 GB, Medium 2/4/40, Large 4/8/80, each with credits/hr and ≈/month)
  4. **SSH keys** (checkbox list of account keys, inline "Add key"; at least one required, Linode's rule; helper text "Paste the contents of ~/.ssh/id_ed25519.pub")
  5. **Name** (prefilled like `ubuntu-small-7f3`, RFC 1123 validation)
  6. Sticky summary with total and a "Create" button; collapsible "Create from CLI" showing `meshly vps create --size medium --key laptop --name …` (DO's "Create via command line").
  Password auth: omit at MVP. Browser terminal covers the no-key case, and DO's console proves keyless one-click access is an accepted pattern.
- **/vps/:id**, header: name, status badge, Start/Stop/Reboot buttons, "Open console" primary button.
  - **Overview**: specs; where it runs (for Community: "on a volunteer's computer in <coarse location>", never the volunteer's identity); Data-safety card (last copy age, cadence, "Restore point" time); Connect card with `copy` boxes (`meshly ssh name`, `meshly config-ssh` + `ssh name.meshly`, raw ProxyCommand line); CPU/RAM/disk charts (existing `chart`).
  - **Console**: in-page xterm with "Pop out" (new window), reconnect banner, paste hint, "Session ends if the VPS restarts or moves."
  - **Backups & Activity**: event timeline (Created, Started, Copy saved [collapsed/aggregated], Host went offline, Moved to new host, Restored from copy at hh:mm:ss, Stopped, Resized).
  - **Settings**: Rename; SSH keys on this VPS (add/remove); Danger zone: Delete (`confirm` with type-the-name; text: "Deleting permanently destroys this VPS and its saved copies. This can't be undone.").
- **/settings/ssh-keys**: list (name, type, SHA256 fingerprint, added date, Delete) plus Add dialog (Name, Public key) with prefix/base64 validation and a private-key guard.
- **MVP states**: Creating, Running, Stopping, Stopped, Starting, Rebooting, Moving, Waiting for capacity, Failed, Deleting. **MVP actions**: Create, Start, Stop, Reboot, Console, Add/remove SSH key, Delete. **Later**: Resize, Reinstall, manual snapshot, restore to an earlier point, recovery console.
- **Stop dialog copy**: "Stop <name>? The OS shuts down and the disk is kept. While stopped you pay only for disk (0.2 credits/hour). Start it again any time. It may start on a different machine."
- **Reboot dialog copy**: "Reboot <name>? Open SSH and console sessions will close."

### Gaps
- Recommendations are synthesized design proposals, not cited facts. Numeric examples (credit prices, sizes) are placeholders. Validate against Meshly's actual copy cadence, restart SLO and pricing before shipping.
