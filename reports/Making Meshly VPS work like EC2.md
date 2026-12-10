# Make a moving VPS behave like EC2

**A Meshly VPS can fix the three things users hit in the 27 November test in about two to two and a half months, without waiting for the microVM tier: programs that never come back, a link that changes on every move, and silence about what happened. What it can never do is keep programs running when a volunteer's laptop dies suddenly.** On Amazon's EC2, when the computer under a server breaks, Amazon restarts the server on another computer, and the move "will appear to the instance as an unplanned reboot". The server keeps its ID, its IP addresses, its settings and its disks ([AWS](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/ec2-instance-recover.html)). Meshly already does the hardest part of that better than Fly.io, Railway or Render. It restores the disk on another machine and loses only the last few seconds. Those platforms wait for the broken computer to come back, or restore a copy up to a day old ([Fly.io](https://docs.fly.io/apps/trouble-host-unavailable); [Render](https://render.com/docs/disks)). What a move loses today is everything else that makes a server feel like yours. **Programs stop** because the VPS's first program is a sleep loop that starts nothing. Booting each VPS with systemd fixes this. systemd is the program every normal Linux server uses to start its services, and it booted on Meshly's exact setup in about 0.6 seconds in a local test. **The address changes** because users run throwaway tunnels inside the box. A Meshly link per port fixes this. The link is tied to the VPS, not the machine, and it rides the connection each machine already keeps open. It takes about 1-2 weeks (estimate). **The outgoing address is the volunteer's home internet address.** Blocking email and home-network traffic costs nothing and should ship first. A fixed outgoing address through a Meshly-run WireGuard gateway comes next. It costs about $0.25-0.50 per VPS per month on flat-rate hosting, but about $4,600 a month at 1,000 VPSs if it runs on AWS (estimate). Keeping programs alive through a planned move is not worth building in today's container tier. It failed in four places on Meshly's container. The teams behind LXD, Incus and Proxmox gave up on it. And a 5-30 Mbps home upload would freeze the VPS for minutes. It becomes a sensible opt-in later, on the microVM tier, for small VMs on fast links. The microVM tier is still needed, but for Docker everywhere, kernel features and stronger isolation. It does not fix the problems users noticed first.

*How to read this report: the main body is plain English. "(estimate)" marks our own arithmetic or judgment, "(proposal)" marks a design idea we reasoned out rather than found in a source, and "(local test)" marks tests run on a Meshly laptop on 27 November 2026. Effort is given for one engineer who knows the code: XS is a few days, S is 1-2 weeks, M is 3-5 weeks and L is 6 weeks or more (estimate). A section for engineers with exact flags and numbers, a list of open questions and a glossary follow the main body.*

## EC2 keeps a server's identity through a failure, and Meshly keeps only its disk

A VPS (virtual private server) is a computer you rent in someone else's building that behaves as if it were your own. People who rent one from EC2, DigitalOcean, Hetzner, Linode or Vultr expect "a computer that stays mine". It keeps the same address after trouble. They log in with their own keys. They can run a setup script when they create it. They can take backups, make it bigger, set firewall rules, join it to a private network, watch graphs of it and run Docker on it. All four of Hetzner, Vultr, DigitalOcean and Linode put SSH keys, firewalls, private networks, backups and monitoring in their create forms ([Hetzner](https://docs.hetzner.com/cloud/servers/getting-started/creating-a-server/); [Vultr](https://docs.vultr.com/products/compute/cloud-compute/provisioning); [Akamai](https://techdocs.akamai.com/cloud-computing/docs/create-a-compute-instance)). When the hardware fails, EC2's automatic recovery keeps the "Instance ID; Public, private, and Elastic IP addresses; Instance metadata ... Attached EBS volumes". It loses only what was in memory, and "Operating system uptime resets to zero" ([AWS](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/ec2-instance-recover.html)). Hetzner and DigitalOcean go further for planned work. They move running servers between computers with **a blackout of "usually less than 1 second"**, and "IP addresses ... remain the same" ([Hetzner](https://docs.hetzner.com/cloud/servers/technical-concepts/architecture); [DigitalOcean](https://docs.digitalocean.com/products/droplets/resources/live-migration)).

On the disk, Meshly is already ahead of the platforms most like it. **A Meshly VPS sends its saved writes to the central copy every 2 seconds, so a laptop that dies loses only the last few seconds** ([decision 0022](../docs/decisions/0022-vps-write-log.md)). After 5 minutes offline, the VPS restarts on another machine with room ([decision 0023](../docs/decisions/0023-vps-stays-put-newest-disk-wins.md)). A planned move loses nothing, because the old machine finishes its last copy before the new one starts ([decision 0024](../docs/decisions/0024-vps-planned-move.md)). Compare Fly.io. Its disks are "pinned to physical hosts", a host can be down "for an hour, or a day, or sometimes longer", and the fallback is a snapshot taken "once every 24 hours" ([Fly.io](https://docs.fly.io/apps/trouble-host-unavailable)). In one Fly forum case from May 2026, a Postgres host was offline "a week or two" before staff declared it a permanent loss ([Fly community](https://community.fly.io/t/postgres-unreachable-due-to-irreparable-damage-on-host-machine/27891)). Railway support tells users to wait for a dead host and redeploy ([Railway](https://station.railway.com/questions/mysql-service-unavailable-restart-fails-f35efccd)). Render snapshots disks every 24 hours ([Render](https://render.com/docs/disks)). Akash says plainly: "If you close your deployment or switch providers, you lose your data" ([Akash](https://akash.network/docs/learn/core-concepts/persistent-storage/)).

The trouble is everything except the disk. Think of the VPS as a small shop that is sometimes moved to a new building overnight. Meshly moves all the shelves and stock (the disk) very carefully. But nobody tells the staff (the programs) to come to work at the new building, the shop's phone number (the link) changes, and the shop's letters now carry a different return address (the outgoing IP). Meshly's live test on 27 November showed exactly that. After a move, the user had to log in and start everything again. People had been running trycloudflare or localhost.run tunnels inside their VPS, and those links changed on every move. localhost.run also throttled traffic to about one request a second, so a Vite development page never finished loading (Meshly's live test, 27 November 2026). Users of other volunteer networks complain about the same thing. On Akash, people's Ubuntu "servers" reset and lost hand-installed packages, and the maintainer said VPS-style use "is not in the nature of the network right now" ([Akash #276](https://github.com/akash-network/support/issues/276)). Meshly keeps the packages. But if services don't restart, users will still say "it broke after the move".

The table shows what survives a move today, compared with EC2 and with Meshly after the plan in this report.

| What | EC2 automatic recovery | Meshly today | Meshly after this plan |
|---|---|---|---|
| Server ID, name, hostname | Kept | Kept | Kept |
| Disk | Kept | Kept, minus the last few seconds after a sudden death; nothing lost on a planned move | Same |
| Programs in memory, open connections and shells | Lost | Lost | Lost |
| Services set to start at boot | Come back | Nothing starts | Come back within about a second |
| Public address | Kept | The user's own tunnel link changes | Meshly link and TCP port kept; a dedicated IP later |
| Outgoing IP | Kept | Becomes the new volunteer's home IP | Kept, with the fixed-IP add-on |
| Private IP, firewall rules, settings ("metadata") | Kept | None exist | Kept |
| Being told | A Health Dashboard event | Activity log on the page only | Email and a banner, plus a notice inside the VPS before planned moves |

We count **36 separate gaps** (the full table is in the section "Every issue at a glance"). They fall into two kinds. About a third are **inside the box**: no startup program, wrong CPU and memory numbers, no Docker, no swap, no kernel modules, a blocked `sudo`. A microVM tier would close most of these by itself. A microVM is a small virtual machine with its own Linux kernel, such as Cloud Hypervisor, which Meshly plans for laptops that support it. The other two thirds are **around the box**: a fixed link and IP, a fixed outgoing IP, notifications, graphs, snapshots, resize, firewall, private network, a settings service, a rescue mode, honest billing and promises. A microVM closes none of these. Meshly must build them either way, and they then work the same for both tiers. History says the inside gaps matter too. In the 2010s, container-style VPSs (OpenVZ) lost customers to real virtual machines (KVM) because Docker failed and users could not load kernel modules or control swap. On KVM, by contrast, "practically every KVM VPS supports Docker" ([BuyVM](https://www.buyvm.net/openvz-vs-kvm)). For Meshly's users, though, the order is clear. Students and small developers run bots, class projects, small web apps and development boxes. Guides for them say to use "process managers like PM2 or systemd so the bot restarts after crashes or reboots" ([itechguides](https://www.itechguides.com/cheap-discord-bot-hosting-what-to-look-for-in-2026/), an affiliate site, so weak evidence). Our ranking of what they need, from most to least, is an inference. Things come back by themselves. The link stays the same. They hear when something happens. Docker works. The numbers inside are honest. Snapshots and resize exist. A fixed outgoing IP matters only to some. Private networks, firewall rules beyond the defaults, IPv6 and Terraform matter least.

## Programs cannot ride along a move, but they can be back in a second

### Why "keep running through a move" fails today

The technical name for moving running programs is checkpoint and restore. On Linux the tool is **CRIU** ("checkpoint/restore in user space"). It freezes programs, writes everything in their memory to files, and rebuilds them on another computer. It is like photographing a cook in the middle of a recipe and rebuilding the kitchen, the pans and the cook from the photo in another city. There are two cases, and the answer differs.

**When a laptop dies suddenly, nothing can save its programs, on Meshly or anywhere else.** The memory dies with the machine. Google Cloud says that if hardware fails completely, "the instance terminates and restarts automatically". Only failures spotted early get a live move ([Google Cloud](https://docs.cloud.google.com/compute/docs/instances/live-migration-process)). Azure moves VMs early only when its machine-learning predicts a hardware failure ([Azure](https://learn.microsoft.com/en-us/azure/virtual-machines/maintenance-and-updates)). Saving memory photos every few minutes does not help either. A memory photo only fits the disk as it was at the same instant. Restoring 10-minute-old memory onto a newer disk makes a database overwrite its own newer pages. Rolling the disk back to match throws away Meshly's seconds-level protection, and it repeats every email, payment and reply sent in those 10 minutes (inference, from Podman's rule that memory and disk must be captured "at the same point in time" ([Podman](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html))).

**When a move is planned, CRIU could in theory move the programs, but not for Meshly's VPS as it is built.** We tested it on a Meshly laptop with the agent's own container settings, and it failed in four separate places ([local test](../research_notes/Making%20Meshly%20VPS%20work%20like%20EC2/live_migration_state.md)):

1. CRIU's default network lock needs the program `iptables-restore`, which a modern nftables-only system does not have.
2. With a user namespace (the safety layer that maps "root inside" to a harmless user outside), the photo fails on the VPS's device files.
3. Podman's import refuses containers built from a folder (`--rootfs`), which is how every Meshly VPS is built.
4. Restoring in place failed inside CRIU's mount handling.

A plain container on the same laptop moved fine, so CRIU itself works. The problem is the VPS's shape. And the planned fix for "programs don't come back" makes things worse. Podman's own manual warns that if a container runs systemd, "checkpointing the container might not be possible" ([Podman](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html)). The best-funded container projects reached the same verdict years ago. Incus maintainers call CRIU migration "extremely limited and so generally seen as not functional" ([Incus](https://www.linuxcontainers.org/id/incus/news/)). In August 2026 Incus shipped a "near-live" move instead. It keeps copying the disk while the container runs, and stops the container only for the final copy ([linuxiac](https://linuxiac.com/incus-7-4-adds-near-live-container-migration-for-zfs-and-btrfs/)). Proxmox staff say CRIU is "still far from usable" and "if you need live migration, use VMs" ([Proxmox forum](https://forum.proxmox.com/threads/lxc-and-live-migration.35908/post-176153)). Fly.io stops a Machine and starts another one elsewhere ([Fly.io](https://fly.io/blog/machine-migrations/)).

Home internet makes it worse still. The memory photo must travel over the volunteer's upload. A frozen VPS stays frozen until it arrives. The table below is simple division, megabytes × 8 ÷ megabits per second (estimate).

| Compressed memory photo | 5 Mbps upload | 10 Mbps | 30 Mbps |
|---|---|---|---|
| 30 MB (our test) | 48 s | 24 s | 8 s |
| 100 MB (a small VPS) | 2.7 min | 1.3 min | 27 s |
| 500 MB | 13.3 min | 6.7 min | 2.2 min |
| 1,000 MB (a busy 2 GB VPS) | 26.7 min | 13.3 min | 4.4 min |

Sending most of the memory early while the VPS still runs ("pre-copy") only helps when the VPS changes its memory much more slowly than the upload can carry. At 5 Mbps that means under about 0.6 MB a second, so in practice only for almost idle VPSs. A study of moves over a slow, LTE-like link found that pre-copy "should be avoided" when the link is not much faster than the rate of change ([Puliafito et al.](https://pmc.ncbi.nlm.nih.gov/articles/PMC6480341/)). Even a perfect move would still drop every open connection. Users reach the VPS through the old machine's agent. DigitalOcean's own live moves reset connections behind its firewall too, because connection tracking "does not transfer to the new host" ([DigitalOcean](https://docs.digitalocean.com/products/droplets/resources/live-migration)).

| Situation | Can programs keep running? |
|---|---|
| The laptop dies suddenly (power cut, crash, unplugged) | **No, never**, on any platform. Make the restart fast and complete instead |
| A planned move in today's container tier | **No.** Not worth building: weeks of fragile work that systemd and Docker would break |
| A planned move on the future microVM tier | **Later, as an opt-in**: small VMs (up to 1-2 GB of memory) on fast uploads (at least 20-30 Mbps) or two machines on the same home network, falling back to a normal restart |
| The laptop is about to sleep, shut down or install Windows updates | **No, but turn it into a planned move** that loses no data, instead of a crash |

### The fix: boot every VPS with systemd

Every program on a Linux computer is started by another program, all the way back to the first one, called **PID 1** or the **init**. On a normal Ubuntu server, PID 1 is systemd. It reads a list of services that should run and starts them on every boot. When a user runs `systemctl enable myapp`, installs nginx or MySQL, sets up `pm2 startup` for a Node bot, or adds an `@reboot` line to cron (Linux's built-in scheduler), they are adding to that list. A Meshly VPS's PID 1 today is a shell loop that sleeps for a day, forever: `while :; do sleep 86400 & wait $!; done` ([code](../internal/agent/vps.go)). It starts nothing. Back to the shop: systemd is the shift roster pinned to the wall. Wherever the shop opens, the staff on the roster show up for work.

**systemd works on Meshly's own stack today.** In a local test, rootful Podman 5.7 booted stock Ubuntu 24.04 with systemd, dbus and cron added, from a plain folder, the way Meshly builds VPSs. Boot took **528-614 milliseconds** with no failed services. After a stop and start, and after deleting the container and creating a new one on the same disk (which is what a move does), nginx, cron and the user's own service were all running again. The `@reboot` job ran, and the machine's unique ID stayed the same. It also worked with a user namespace and an "idmapped" disk, the safety setup Meshly uses where it can ([local test](../research_notes/Making%20Meshly%20VPS%20work%20like%20EC2/services_after_move.md)). Systemd mode in Podman is a documented feature. It sets up the special folders systemd needs and the right stop signal, which "allows systemd to run in a confined container without any modifications" ([Podman](https://docs.podman.io/en/latest/markdown/podman-run.1.html)).

The test also found catches. All of them are fixable with settings, listed in the engineers' section. Podman puts `/tmp` and `/run` in memory with **no size limit (3.8 GB each on the test laptop)**, and anything written there counts against the VPS's memory allowance. Writing 100 MB to `/tmp` raised the VPS's memory use by exactly 100 MB, so a full `/tmp` could get the VPS killed. System logs also vanish at every reboot unless they are moved to disk. Every container boot reuses the host's boot ID, so "show me the logs from before the reboot" doesn't work. Typing `reboot` inside just stops the VPS. And `sudo` fails for normal users, because Meshly starts every VPS with a "no new privileges" flag, which blocks the very mechanism `sudo` uses ([local test](../research_notes/Making%20Meshly%20VPS%20work%20like%20EC2/services_after_move.md)).

Existing VPSs were built from minimal Docker images with no systemd. They should get an opt-in "Turn on boot services" button. It first takes an instant reflink backup of the disk (a copy that shares the data until something changes). It then installs systemd once and switches the VPS over. If anything fails, it puts the backup back. The button must warn that **programs the user installed earlier, such as nginx or MySQL, will start by themselves at the next boot.** The test saw exactly that with nginx, and it can clash with programs users start by hand. A few hosts cannot run systemd guests at all. Podman 6.0 (June 2026) "refuses to start on a cgroups v1 host" ([linuxiac](https://linuxiac.com/podman-6-0-lands-with-breaking-changes-amd-gpus-support/)), and systemd 258 "completely removes support for control groups v1" ([LWN](https://lwn.net/Articles/1038458/)). cgroups are the Linux feature that limits CPU and memory, and older servers still use version 1 of it. On those hosts, and for disks that can't be converted, Meshly should replace the sleep loop with a small **"Meshly init"** script (proposal). On every boot it clears stale lock files, runs `/etc/rc.local` and any scripts in `/etc/meshly/boot.d/`, and starts cron and sshd if they are installed. The scheduler must then never move a systemd VPS onto such a host, or it would come back without its services.

A "startup commands" box on the VPS page should run on **every boot**, the way Google Cloud's `startup-script` does "during each boot" ([Google Cloud](https://docs.cloud.google.com/compute/docs/instances/startup-scripts/linux)). EC2's user data runs "only during the boot cycle when you first launch an instance" ([AWS](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/user-data.html)). That is right for one-time setup but wrong for "start my app after a move". Meshly can offer both: a first-boot setup box and an every-boot box.

### Make each move a gentle reboot

Planned moves already lose no data. The old machine stops the VPS, sends a last copy, and the new machine restores it. That costs a few minutes of downtime for a small disk ([decision 0024](../docs/decisions/0024-vps-planned-move.md)). Four cheap additions make moves feel like a clean reboot rather than a crash.

First, **warn the programs inside.** DigitalOcean's metadata service returns `live_migrate` "at least 10 minutes before a scheduled migration" ([DigitalOcean](https://docs.digitalocean.com/products/droplets/resources/live-migration)). Azure's "Scheduled Events" usually warn about 15 minutes ahead ([Azure](https://learn.microsoft.com/en-us/azure/virtual-machines/maintenance-and-updates)). Meshly can put the same notice in a small settings file inside the VPS (see "metadata" below), so a database can finish its work and a bot can say goodbye.

Second, **turn predictable laptop "deaths" into planned moves** (proposal). Many laptop outages are visible in advance: the owner shuts down, the laptop goes to sleep or Modern Standby (Windows' low-power mode, already seen freezing WSL on the test laptop), the battery runs low, or Windows has an update reboot pending. If the Meshly app on Windows notices these, the VPS can drain and move before the laptop goes dark. That is the same "predicted failure, move first" idea Azure and Google use.

Third, **publish what survives a move, in EC2's words**: "To your VPS, a move looks like an unplanned reboot." Show the table from the first section, plus a "last saved copy: 4 seconds ago" line on every VPS.

Fourth, **give app owners the standard advice** that makes any server survive a reboot. Keep logins in a file or database, not in memory. Express's default session store "is purposely not designed for a production environment" ([Express](https://expressjs.com/en/resources/middleware/session)). Use job queues that survive a crash. With open-source Sidekiq, "if Sidekiq crashes while processing a job, it is lost forever" ([Sidekiq](https://sidekiq.org/wiki/Reliability)). Write jobs so that running them twice does no harm. Use systemd timers with `Persistent=true`, which run a job "immediately if it would have been triggered at least once during the time when the timer was inactive" ([systemd](https://www.freedesktop.org/software/systemd/man/latest/systemd.timer.html)).

Two upgrades belong later. A **near-live planned move** would copy the disk to the new machine while the VPS keeps running, then stop it only for the last few seconds of changes. That is Incus's August 2026 design, and it would cut planned-move downtime from minutes to seconds. Meshly's own notes on planned moves say it needs a change to how copies are fenced ([decision 0024](../docs/decisions/0024-vps-planned-move.md)) (proposal). A **true live move on the microVM tier** comes after that. Cloud Hypervisor already migrates running VMs, with a default target pause of 300 ms and a setting that cancels the move and keeps the VM running on the old machine if time runs out ([Cloud Hypervisor](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/live_migration.md)). On home links it is realistic only for small VMs on fast uploads. Expect several minutes of background copying, a pause of a few seconds, and still-dropped connections. That is the same "best effort" promise the big clouds make: Azure calls live migration "not a guaranteed operation" ([Azure](https://learn.microsoft.com/en-us/azure/virtual-machines/maintenance-and-updates)).

## A Meshly link per port replaces throwaway tunnels and survives every move

### Why tunnels inside the VPS fail

A tunnel here is a program inside the VPS that dials out to a service on the internet and gets a public web address in return. Users chose trycloudflare and localhost.run because a Meshly VPS has no public address. Its laptop sits behind home routers, and often behind the internet company's shared addresses (CGNAT, carrier-grade NAT, where hundreds of customers share one public address). Those tunnels are the wrong tool even without moves. Cloudflare says Quick Tunnels (trycloudflare) give a new hostname each time, are "intended for testing and development only", allow 200 concurrent requests before refusing more, do not support Server-Sent Events (a common way to stream live updates), and come with no uptime promise ([Cloudflare](https://developers.cloudflare.com/tunnel/get-started/quick-tunnels/)). ngrok's free plan has one endpoint, 1 GB of data a month, and a warning page in front of browser visitors ([ngrok](https://ngrok.com/docs/pricing-limits/free-plan-limits); [ngrok](https://ngrok.com/blog/fighting-abuse-on-the-ngrok-platform)).

### How the platforms do it, and what Meshly already has

Every platform that serves machines without public addresses uses the same pattern. A server at the edge of the internet owns a permanent web address and its padlock certificate (TLS, the encryption behind `https`). When a visitor arrives, the edge opens a stream back down a connection the machine dialed out earlier. The address points to the **workload, not the machine**, so it survives moves. Fly.io routes visitors "based on your app's domain" on shared addresses ([Fly.io](https://docs.fly.io/networking/services)). Tailscale Funnel answers with the address of "a Funnel relay server, not your device's IP address" ([Tailscale](https://tailscale.com/docs/features/tailscale-funnel)). In everyday terms it is a post-office box. The shop's mail always goes to the same box, and the post office forwards it to wherever the shop is this week.

**Meshly already has both halves.** Cloudflare and nginx form the edge for apps. The agent on every machine keeps one outgoing connection to the control plane, carrying many streams at once, with "no token that expires while it is open" ([code](../internal/tunnel/tunnel.go)). The agent can also see which ports a program inside listens on ([decision 0032](../docs/decisions/0032-see-the-ports-an-app-listens-on.md)). The missing piece is a small router that turns `5173-mybox.<domain>` into "open a stream to VPS mybox, port 5173". It looks up which machine runs the VPS right now, so the link keeps working after a move. The user runs `meshly vps port open mybox 5173 --public`, or clicks "open" next to a port the dashboard shows listening, and chooses who may visit: only them, their organization, or everyone. **Effort is about 1-2 weeks (S), plus a week to move it to a regional server** (estimate). These links should ride the agent's own connection, not Piko, the tunnel Meshly uses for apps. Piko closes a connection when its access token expires, and Meshly's 10-minute tokens cut any long stream about every 6 minutes ([Piko source](https://github.com/andydunstall/piko/blob/v0.10.1/server/upstream/server.go)). That would break the live-reload connection every development server keeps open.

Three details matter. First, put user pages on a **separate domain listed on the Public Suffix List**. That is the list browsers use to stop one site's cookies from reaching its neighbours. fly.dev, up.railway.app, onrender.com, vercel.app, ngrok-free.app, ts.net and trycloudflare.com are all on it ([PSL](https://publicsuffix.org/list/public_suffix_list.dat)). Without this, one user's phishing page could steal logins from another user's page, or get `meshlycloud.com` itself blocklisted. Keep names one level deep (`5173-mybox.<domain>`, not `mybox.vps.<domain>`), because Cloudflare's free certificate covers only "the root and first-level subdomains" ([Cloudflare](https://developers.cloudflare.com/ssl/edge-certificates/universal-ssl/limitations)). Second, **make development servers work out of the box.** Since version 5.4.12, Vite refuses requests whose Host name it doesn't know, to block an attack called DNS rebinding ([Vite](https://vite.dev/config/server-options.html)). The edge can rewrite the name, or Meshly can tell Vite the VPS's public names. Third, **state Cloudflare's limits.** The free plan caps uploads at 100 MB ([Cloudflare](https://developers.cloudflare.com/fundamentals/reference/connection-limits/)). It gives up on a reply that takes more than 100 seconds to start (Cloudflare's own pages say 100 s in one place and 120 s in another) ([Cloudflare](https://developers.cloudflare.com/support/troubleshooting/http-status-codes/cloudflare-5xx-errors/error-524)). Its terms require paid products for serving "video and other large files" ([Cloudflare](https://www.cloudflare.com/service-specific-terms-application-services)). Do not limit requests per second, which is what broke the Vite page on localhost.run. Limit bandwidth and open streams instead.

### The hidden problem is the road through Sydney

Today the control plane sits in Sydney. A Pakistani visitor opening a page on a Pakistani VPS goes Pakistan → Cloudflare → Sydney (about 300 ms) → back to the laptop in Pakistan (another 300 ms). That is **roughly 600 ms for every round trip** (estimate from the team's measured 310 ms Lahore-Sydney). A Vite development page loads hundreds of small files in a chain, so it takes seconds to tens of seconds. The Sydney server is also a t3.small, with **a baseline of 128 Mbps** that it can exceed only in bursts ([AWS](https://docs.aws.amazon.com/ec2/latest/instancetypes/gp.html)). Twenty VPSs each sending 10 Mbps would fill it. The fix is to move the visitor traffic to a server nearer Pakistan. Where exactly needs measuring, because the map misleads. Data-centre pings measured on 27 November show Karachi→Dubai at 20 ms but Lahore→Dubai at 142 ms. Lahore→Doha is 56 ms, and Mumbai is about 200 ms from both cities ([WonderNetwork Karachi](https://wondernetwork.com/pings/Karachi); [WonderNetwork Lahore](https://wondernetwork.com/pings/Lahore)). The team's own laptop in Lahore measured about 60 ms to AWS in the UAE and 85 ms to Mumbai, on one ISP on one day. So the path depends on the internet company. **Run one week of measurements from volunteers on PTCL, StormFiber, Nayatel, Jazz and Zong before choosing.**

There is also a zero-bandwidth option to test in parallel. Each machine can run Cloudflare's own connector (`cloudflared`). Then visitors and laptops both meet at Cloudflare's data centres in Karachi, Lahore and Islamabad ([Cloudflare](https://blog.cloudflare.com/ten-new-data-centers/)), and Meshly pays nothing for the traffic. Cloudflare's "Tunnels for Platforms" includes 1,000 tunnels per account and charges $4.50 per tunnel per month beyond that ([Cloudflare](https://developers.cloudflare.com/tunnel/features/tunnels-for-platforms/index.md)). Whether `cloudflared` connects reliably from Pakistani home internet is untested. A spike is 3-5 days (estimate). Once VPSs restart their services by themselves, a user's own named Cloudflare Tunnel on their own domain also survives moves, because its credentials live on the disk. That is a free stopgap for advanced users.

### Ports, addresses and plain SSH beyond the web

Web links cover most users. Four more steps cover the rest, in order of value.

**(B) Raw TCP ports on a relay.** TCP is the basic connection type that databases, SSH and most game servers use. A relay is a small Meshly server with a public address and a pool of ports. Each VPS port gets an address like `tcp.<domain>:21437` that it keeps for life, as Railway does with addresses such as `shuttle.proxy.rlwy.net:15140` ([Railway](https://docs.railway.com/networking/tcp-proxy)). Cloudflare cannot sit in front, because its product for arbitrary ports, Spectrum, is Enterprise-only ([Cloudflare](https://developers.cloudflare.com/fundamentals/reference/network-ports/)). So the relay needs a host with built-in DDoS protection and its own abuse limits. ngrok, for example, requires a card on file for TCP and allows 100 new connections a minute on its free plan ([ngrok](https://ngrok.com/docs/pricing-limits)). Effort is 2-3 weeks. UDP, which games and voice use, needs a UDP-capable tunnel such as WireGuard and takes 2-4 weeks more (estimate). Fly.io, for comparison, supports UDP only on a dedicated IPv4 address ([Fly.io](https://docs.fly.io/networking/services)).

**(C) A dedicated public IPv4 address that follows the VPS** (an "Elastic IP" in EC2's terms). The address lives on the relay. The relay forwards all its traffic down an encrypted WireGuard tunnel to whichever machine runs the VPS, and a move only means pointing that one route somewhere else. Addresses cost $2-3.65 each per month: OVH $2 ([OVH](https://us.ovhcloud.com/resources/blog/internet-protocol-version-4-ipv4-pricing-adjustments/)), Vultr $3 ([Vultr](https://docs.vultr.com/support/products/network/are-reserved-ips-free)) and AWS $3.65 ([AWS](https://aws.amazon.com/blogs/aws/new-aws-public-ipv4-address-charge-public-ip-insights)). Retail products built the same way sell for $8 a month (Hoppy) ([Hoppy](https://hoppy.network/pricing)), and playit.gg sells dedicated IPs in India for $3 ([playit](https://discuss.playit.gg/t/dedicated-ips-new-prices/2139)). AWS is a poor home for hundreds of addresses. Its default quota is 5 Elastic IPs per region ([AWS](https://docs.aws.amazon.com/general/latest/gr/ec2-service.html)), and each one uses up a limited slot on a server. Effort is 4-8 weeks (estimate).

**(D) IPv6.** IPv6 is the newer, plentiful kind of internet address. Giving each VPS one costs almost nothing once (C) exists. But only **23.97% of Pakistani users can reach IPv6 at all, and PTCL, the largest fixed-line network measured, sits at 0.27%**. Mobile networks do better: Ufone 76%, Jazz 71% and Telenor 59%, plus Nayatel at 59% ([APNIC](https://stats.labs.apnic.net/ipv6/PK)). So IPv6 can only ever be a free extra address, never the only one.

**Plain SSH.** Today `meshly ssh` works everywhere. Plain `ssh -p 21437 root@tcp.<domain>` comes free with (B). Next comes a "jump host" on the relay's port 22 (`ssh -J`), and finally `ssh root@<IP>` with (C). Port forwarding, which VS Code uses heavily, can be allowed safely only if the agent opens the forwarded connection **inside the VPS's own network space and only to the VPS itself**. If it dialed from the laptop's side, a user could reach the volunteer's home router and devices (proposal, following OpenSSH's own `PermitOpen` and `GatewayPorts` rules ([OpenSSH](https://man.openbsd.org/sshd_config))).

| Monthly cost (relay traffic at 20 GB per VPS) | 10 VPSs | 100 VPSs | 1,000 VPSs |
|---|---|---|---|
| Web links on today's Sydney server | $23 | $228 | $2,124 plus a bigger server |
| Web links or TCP ports on a relay in AWS UAE | $22 + server | $220 + server | $1,956 + server |
| The same on Oracle Middle East (10 TB a month free, then $0.05/GB) | $0 + server | $0 + server | $488 + server |
| The same on Vultr (2 TB free, then $0.01/GB) | $0 + server | $0 + server | about $180 + server |
| Cloudflare Tunnel from each machine | $0 | $0 | $0 (up to 1,000 tunnels) |
| Dedicated IPs (OVH $2 each) on a flat-rate relay | $20 + server | $200 + server | $2,000 + servers |
| Dedicated IPs on AWS UAE | $58.50 | $585 | $5,606 plus about 17 servers for address slots |

*All estimates from cited unit prices ([AWS Sydney](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AWSDataTransfer/current/ap-southeast-2/index.json); [AWS UAE](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AWSDataTransfer/current/me-central-1/index.json); [Oracle](https://apexapps.oracle.com/pls/apex/cetools/api/v1/products/?partNumber=B88327&currencyCode=USD); [Vultr](https://docs.vultr.com/support/platform/billing/what-is-the-bandwidth-overage-rate)). A small flat-rate relay server costs roughly $5-20 a month (unverified). 20 GB per VPS is an assumption until the agent's traffic counters give real numbers.*

Public links are also a gift to phishers. Allow public exposure only for verified accounts (Google or GitHub sign-in already exists). Show an ngrok-style first-visit warning on pages from new accounts, skipped for non-browser clients so APIs keep working. Keep a one-click switch that closes any VPS's links instantly.

## Outgoing traffic needs guardrails now and a fixed exit later

### What goes wrong when a VPS sends from a volunteer's home address

Every connection a VPS makes to the outside world carries a return address, its outgoing IP. Today that is the volunteer's home internet address. It changes to a different volunteer's address on every move. Think of letters sent with the landlord's home address on the envelope: replies go to the wrong house, complaints land on the landlord, and banks that only accept letters from a known address throw them away. Six things break.

**Allowlists break silently on every move.** An allowlist is a service's list of addresses it accepts connections from. Vercel lists the services that need one: "Amazon RDS, Google Cloud SQL, Azure SQL, and MongoDB Atlas", "Auth0, PayPal, Stripe, internal corporate APIs" ([Vercel](https://vercel.com/docs/networking/static-ips)). The Indian payment gateway Cashfree requires allowlisting in both test and live modes. It accepts "no more than 25 IP addresses", single addresses only, and says that for services with dynamic outgoing addresses "IP whitelisting may not be feasible" ([Cashfree](https://www.cashfree.com/docs/secure-id/get-started/integration/ip-whitelisting-verification)). A move happens after 5 minutes offline, often at night, and the app then fails until a person updates the list (inference). Behind CGNAT it is worse. Allowlisting the address lets in every other customer sharing it, so users give up and allow everyone (0.0.0.0/0), which defeats the point (inference).

**Email from home addresses is rejected.** Spamhaus's Policy Blocklist covers home internet ranges that "should not be sending mail directly", and only static mail servers with matching reverse DNS can get off it ([Spamhaus](https://www.spamhaus.org/faq/section/Spamhaus-PBL)). The anti-abuse body M3AAWG advises blocking outgoing port 25 (the email-sending port) from home ranges, because a few infected machines can get a provider's whole range blocklisted ([M3AAWG](https://www.internetsociety.org/wp-content/uploads/2018/01/MAAWG-Managing-Port-25-for-Residential-or-Dynamic-IP-Space-Benefits-of-Adoption-and-Risks-of-Inaction-0511.pdf)). AWS blocks port 25 by default ([AWS](https://repost.aws/knowledge-center/ec2-port-25-throttle)), and Google Cloud blocks it with no exceptions ([Google Cloud](https://docs.cloud.google.com/compute/docs/tutorials/sending-mail)). **Meshly does not block it today** ([decision 0020](../docs/decisions/0020-vps-first-version.md)).

**Abuse lands on the volunteer.** Spam, scanning or attacks from a VPS show up as the volunteer's home address, and complaints go to the volunteer's internet company (inference). Home addresses are exactly what criminals rent. In January 2026 Google and partners disrupted the IPIDEA residential-proxy network, "reducing the available pool of devices for the proxy operators by millions" ([The Register](https://www.theregister.com/2026/01/29/google_ipidea_crime_network/)). A platform that hands out shells on Pakistani home addresses will attract that business unless it designs against it.

**Shared addresses get punished.** Under CGNAT, "a single IPv4 address may represent hundreds or even thousands of users". Cloudflare found such addresses are "subject to rate limiting three times more often" ([Cloudflare](https://blog.cloudflare.com/detecting-cgn-to-reduce-collateral-damage/)). **The apparent location jumps** between cities and internet companies on each move, which risk-scoring sites may treat as suspicious (inference). And traffic inherits **Pakistan's national filtering**. X was blocked from February 2024 to May 2025 ([OONI](https://explorer.ooni.org/findings/255040833200)), and VPN access was restricted nationwide in November 2024 ([Dawn](https://www.dawn.com/news/1871473/reports-emerge-of-nationwide-vpn-access-restrictions-throttling)).

### Guardrails first: free, and they protect volunteers

The first fix costs nothing but 1-2 weeks of work (S). It is a set of firewall rules on every host that users cannot change (proposal). New connections from a VPS to private and home-network ranges are dropped. That covers `192.168.x.x`, where the volunteer's router admin page lives, plus the other private ranges, the host itself, the "link-local" range where cloud servers keep their secret settings service, and multicast, which discovers printers and smart TVs. Port 25 is blocked, while the authenticated mail ports 465 and 587 stay open for services like Amazon SES or Postmark. Each VPS gets limits on new connections per second and on bandwidth (for example at most half of the host's measured upload), so it cannot flood the volunteer's internet. Flow logs record who connected where, so Meshly can show that a tenant, not the volunteer, did something, and a kill switch can cut a VPS off. The rules live in the host's own Linux firewall (nftables) in a Meshly-owned table, where a "drop" is final: "drops take immediate effect, with no further rules or chains being evaluated", even if Podman's own rules would accept the packet ([nftables](https://wiki.nftables.org/wiki-nftables/index.php/Configuring_chains)). On Windows laptops, a second wall in the Hyper-V firewall blocks the home network even if someone breaks out to the WSL system. Root inside WSL cannot remove it ([Microsoft](https://learn.microsoft.com/en-us/windows/wsl/networking)). Golem, another volunteer network, goes further and allows outgoing traffic only to an approved list by default ([Golem](https://docs.golem.network/docs/providers/configuration/outbound)).

### A fixed outgoing address through a Meshly gateway

Every major platform sells a fixed outgoing address as a paid extra, because even they have the same problem. Fly.io says "IPv4 is NAT'd, so the source address depends on where a Machine runs or restarts" and charges **$3.60 a month per address** ([Fly.io](https://docs.fly.io/networking/egress-ips)). Render charges $100 a month for a set of 3 dedicated addresses ([Render](https://render.com/docs/dedicated-ips)). Vercel charges $100 a month per project, for addresses shared with "a small group of customers" ([Vercel](https://vercel.com/docs/networking/static-ips)). QuotaGuard's proxy service costs $19-219 a month ([QuotaGuard](https://www.quotaguard.com/pricing)).

Meshly can build the same thing with WireGuard, a modern encrypted tunnel built into Linux (proposal). The agent gives each VPS its own WireGuard tunnel to a Meshly gateway server that owns a few fixed addresses, and the VPS's outgoing traffic goes through it. The clever part is what happens on a move. The new machine builds the same tunnel with the same key. WireGuard "roams": the gateway learns the new home address from the first correctly signed packet, because both sides send to "the most recent IP endpoint for which they authentically decrypted data" ([WireGuard](https://www.wireguard.com/)). The tunnel is created on the host's side and then handed to the VPS. WireGuard keeps its real connection where it was created, so the VPS's root user cannot tamper with it ([WireGuard](https://www.wireguard.com/netns/)). **The outgoing address never changes, whatever machine the VPS runs on.**

| Monthly gateway cost (50 GB of internet traffic per VPS) | 10 VPSs | 100 VPSs | 1,000 VPSs |
|---|---|---|---|
| Flat-rate hosts (Akamai $5/TB, DigitalOcean or Vultr $10/TB, Hetzner Singapore $8.49/TB), including 2-6 small gateway servers | about $20-50 | about $25-60 | **about $230-530** |
| AWS in the UAE ($0.11/GB, then $0.085/GB) | about $55 + servers | about $550 + servers | **about $4,600** + servers |
| Only 20% of VPSs opt in | | | about $50-115 flat-rate, or about $1,126 on AWS |

*Estimates from cited prices ([Akamai](https://techdocs.akamai.com/cloud-computing/docs/network-transfer-usage-and-costs); [DigitalOcean](https://docs.digitalocean.com/products/billing/bandwidth); [Vultr](https://docs.vultr.com/support/platform/billing/what-is-the-bandwidth-overage-rate); [Hetzner](https://www.hetzner.com/cloud-singapore/); [AWS](https://aws.amazon.com/ec2/pricing/on-demand/)). Each byte crosses the gateway once in each direction it travels. On AWS, downloads enter free and are billed again on the way down to the laptop. The gateway server price of $10-25 each is unverified.*

**That is about $0.25-0.50 per routed VPS a month on flat-rate hosting, and roughly ten times more on AWS, so the gateways must never run on AWS.** A shared pool can be sized from Fly.io's published limits: up to 64 Machines per address, each allowed 1,024 connections per destination ([Fly.io](https://docs.fly.io/networking/egress-ips)). That multiplies to 65,536, the full port range of one address. So 1,000 opted-in VPSs need about 16 addresses: about $10 a month at Hetzner's €0.50 each, or $58 on AWS (estimate). A dedicated address per organization can sell for about **$4-6 a month**, between Fly.io and Render, and still cover its cost (estimate). The gateway adds the trip to its location to every connection, about 60 ms through the UAE on the team's measurement. That barely matters for American or European websites, but a Pakistani bank's API would go from perhaps 10-30 ms to about 120 ms or more (estimate).

Who should use it is a business decision. Sending everyone through the gateway costs the most, adds delay, and depends on WireGuard not being throttled as a "VPN". Sending only paying customers through it leaves volunteers exposed for every other VPS. The middle path is recommended (proposal). Offer a paid fixed address to users who need allowlists. **Force** free, unverified and flagged VPSs through the gateway, because they are the likeliest abusers, and a data-centre address is worthless as a residential proxy. Let verified paying organizations go direct, behind the guardrails.

The risks are real. The gateway becomes a new single point of failure. Run two per region and make the tunnel **fail closed**, so a VPS that pays for a fixed address never leaks out through the home address when the tunnel is down. Pakistani networks may throttle WireGuard, which travels over UDP, so keep a fallback that wraps it in ordinary web traffic on port 443. **Whether Pakistan's telecom regulator (PTA) treats a tunnel from a home to a foreign gateway as a VPN that must be registered is unknown.** PTA's page on "IP whitelisting" returned a 404 ([PTA](https://www.pta.gov.pk/en/media-center/single-media/pta-simplifies-ip-whitelisting-process-240320)), so this needs a lawyer before launch. Complaints will now come to Meshly's gateway host, and Meshly must answer fast. Hetzner notifies the customer, sets "a reasonable deadline", and may then "lock the customer's IP address" ([Hetzner](https://hetzner.com/legal/digital-services-act)). Meshly needs a published abuse contact, automated intake of complaint emails, logs that map (address, port, time) to a VPS for about 90 days, and a cut-off button (proposal). One tempting shortcut should be avoided: a webhook that updates customers' Atlas or payment allowlists after every move. It is fragile, and under CGNAT it opens the list to strangers.

## Private networks and firewalls should belong to the VPS, not the machine

### A private address that follows the VPS

A private network lets a user's VPSs and apps talk to each other without exposing anything to the internet. For example, a web app can reach its database VPS at `pg.myproject.meshly.internal`. Think of an internal phone line between your shops, where each shop keeps its extension number wherever it moves. The key design choice is that **the address belongs to the VPS, not the machine**. The control plane stores each VPS's private address, its name and its WireGuard key. Whichever machine runs it rebuilds the tunnel with the same address. Fly.io's private network does not do this. Its addresses "are not static and will change over time", including when a Machine moves host ([Fly.io](https://docs.fly.io/networking/private-networking)). Meshly can also issue a new key each time a VPS lands on a machine and revoke the old one, so a former host cannot impersonate the VPS later (proposal).

There are two ways to carry the traffic. **Start with hub-and-spoke** (proposal). Every VPS tunnels to two Meshly relays, which pass traffic between VPSs of the same organization and keep organizations apart. It needs no clever traversal code, it works behind any home router including CGNAT, and the same tunnel and servers carry the fixed outgoing address. The cost is that every private packet goes through a relay. A **mesh** (Headscale, Nebula or NetBird, which find direct paths between machines) can come later. Tailscale reports direct connections succeeding "well north of 90% in typical conditions", but CGNAT on both ends usually needs a relay ([Tailscale](https://tailscale.com/blog/nat-traversal-improvements-pt-1)). An independent study of a similar system measured 70% ± 7.1% ([arXiv](https://arxiv.org/html/2510.27500v1)).

The catch is delay. Lahore to a relay in the UAE and back to Karachi is about 110-120 ms per round trip (estimate). That is too slow for a web app that runs dozens of database queries per page. So put one relay inside Pakistan, and place VPSs that talk to each other on the same machine or in the same city where possible (proposal). Costs are modest if relays sit on flat-rate hosts. Assuming 10 GB of private traffic per VPS, it is about $20-50 a month at 10 or 100 VPSs and $50-160 at 1,000, against about $1,100 for the traffic alone on AWS (estimate). Effort is about 3-5 weeks (M). Until then, users can run Tailscale inside their VPS once systemd keeps it running.

### Firewall rules in two layers

EC2 calls a server's firewall rules a "security group". Linode labels the opt-out "No firewall - traffic is unprotected (not recommended)" ([Akamai](https://techdocs.akamai.com/cloud-computing/docs/create-a-compute-instance)). Meshly needs two layers (proposal). The **guardrails** from the previous section protect volunteers, and users can never change them. **User security groups** sit on top: rules such as "allow port 5432 only from my web app" or "allow SSH only from my office". Meshly stores them as data in the control plane, and whichever machine runs the VPS re-applies them, just as it re-applies the disk. Incoming rules belong at Meshly's edge, because only there is the visitor's real address visible. Outgoing rules belong in the host firewall, and private-network rules on the relays. Sensible defaults: nothing public unless the user opens a port, private traffic allowed within the same project or organization, outgoing internet allowed minus the guardrails, and an optional "allowlist only" mode for cautious organizations. Cost is $0. Effort is 3-5 weeks (M).

## The rest of the checklist is mostly small agent work, with Docker the exception

### Inside the box

**CPU and memory numbers show the whole laptop.** In a local test, a VPS limited to 1 CPU and 512 MB reported `nproc` = 16, listed 16 processors, showed 7,757 MB of memory in `free`, and gave the laptop's uptime ([local test](../research_notes/Making%20Meshly%20VPS%20work%20like%20EC2/services_after_move.md)). That is not just cosmetic. Many tools size themselves from these numbers and start 16 workers in a box that can afford one. It is like a flat's electricity display showing the whole building's meter. The fix is LXCFS, a small helper that serves each container its own version of these readings. It covers memory, CPU list, uptime, disk statistics and swap, and `-u` shows swap as zero ([LXCFS](https://github.com/lxc/lxcfs)). It has limits. It does not fix `nproc` unless Meshly pins the VPS to specific cores, which competes with the laptop's owner. busybox's `free` bypasses it, and needs a trick only LXD has ([linuxcontainers forum](https://discuss.linuxcontainers.org/t/busybox-free-inside-container/4941)). One memory field (`Shmem`) still shows the host's value ([lxc-users](https://groups.google.com/a/lists.linuxcontainers.org/g/lxc-users/c/ZoHNZUpUWGs)). And if the helper crashes, every VPS on that machine loses its readings until it restarts. It is untested with Podman on WSL2. Effort is 1-2 weeks (S) after a test.

**Docker inside the VPS works only with extra permissions, and it can freeze the laptop.** With today's settings, Docker inside a VPS fails. In a local test it worked after five extra permissions (`SYS_ADMIN, NET_ADMIN, NET_RAW, MKNOD, AUDIT_WRITE`), IP forwarding, and write access to network settings. Nested containers still ran as the VPS's harmless mapped user ([local test](../research_notes/Making%20Meshly%20VPS%20work%20like%20EC2/services_after_move.md)). That safety depends on the user namespace. Without it, those permissions are close to root on the laptop, and a VPS could change machine-wide settings (inference). The test found a second problem. **The agent quietly falls back to no user namespace on hosts that lack a "subuid" range** (the block of spare user numbers it maps VPS users into), and Meshly's installer never adds one. On the test laptop, every VPS therefore ran without that safety layer. That needs fixing whether or not Docker ships. Memory is the third problem. **During the Docker-inside test, the 16 GB Windows laptop ran out of memory (free memory fell to about 460-850 MB across readings), and the whole WSL system froze until it was restarted.** That froze the agent and every VPS on the machine. Docker's own setting to restart containers after a reboot, and its published ports, were left unverified. The freeze was not proven to be caused by Docker. But memory headroom on volunteer laptops is a real risk for Docker and any nested workload. Owner protection must watch **Windows'** free memory, not only what Linux reports. Sysbox, a product built for exactly this, does not support Podman or WSL hosts ([Sysbox](https://github.com/nestybox/sysbox/blob/master/docs/distro-compat.md)). Incus users report mixed results even with its nesting option ([linuxcontainers forum](https://discuss.linuxcontainers.org/t/whos-got-docker-working-in-an-incus-lxc/23947)). **Verdict:** offer Docker as an opt-in only on hosts where the user namespace is active and memory is plentiful, organization servers first, and price it as heavy. Everyone else waits for the microVM tier.

**Smaller inside-the-box fixes.** Drop the "no new privileges" flag for VPSs so `sudo` and users' own crontabs work. Keep it for apps. Ship images with an empty machine ID, so each VPS gets its own on first boot and keeps it across moves ([systemd](https://www.freedesktop.org/software/systemd/man/latest/machine-id.html)). Say plainly what a container VPS cannot do and the microVM tier will. That means no kernel modules, no custom kernel, no swap, no system settings outside networking (Elasticsearch's `vm.max_map_count`, for example), no snaps ("no plans to officially support running snaps inside docker" ([snapcraft](https://forum.snapcraft.io/t/snapd-in-docker/177)), so install certbot with apt or pip), and no setting the clock. The VPS uses the laptop's clock, so the agent should report how far that clock is off and avoid hosts more than about 2 seconds wrong (proposal). Licences tied to hardware IDs (FlexLM-style) break on every move, and users should be told ([IBM](https://www.ibm.com/support/pages/node/397721)). Finally, the laptop's owner always comes first. Meshly gives VPSs the lowest CPU priority and marks them first to be killed when memory runs out ([code](../internal/agent/vps.go)). Say so in the interface, let systemd's `Restart=on-failure` bring killed services back, and show those kills in the activity log.

### Around the box

**Notifications.** Today the VPS page and its activity log are the only places people find out about a move ([decision 0023](../docs/decisions/0023-vps-stays-put-newest-disk-wins.md)). Good providers warn ahead and report after. Linode emails 7 days before maintenance that needs a power-off ([Akamai](https://techdocs.akamai.com/cloud-computing/docs/host-maintenance-policy)). AWS posts recovery success and failure events ([AWS](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/ec2-instance-recover.html)). Fly.io shows host problems on a per-account status page ([Fly.io](https://docs.fly.io/apps/trouble-host-unavailable)). Meshly should send email and show a banner for each event. "The machine running X went offline at 14:02". "Moving X from the copy saved at 14:01:34". "X is running again; its outgoing IP changed; myapp.service failed to start". "No machine has room; X is waiting". "Planned move tonight". "Stopped for low credits". Webhooks can come later. Effort is 1-2 weeks (S).

**Graphs.** The agent already measures named containers with `podman stats` ([code](../internal/agent/runtime.go)). Adding VPS containers, storing the numbers, and drawing CPU, memory and disk graphs is 1-2 weeks (S). Alerts can follow, such as memory above 90% for 5 minutes.

**Snapshots and backups.** Hetzner keeps seven daily backups for 20% of the server price. Its manual snapshots are "never created automatically and never deleted automatically" and outlive the server ([Hetzner](https://docs.hetzner.com/cloud/servers/backups-snapshots/overview/)). Meshly already has a continuous copy in storage. A "take snapshot" button can pin the current copy point so it is never deleted, "restore" can create a new VPS from it, and a daily schedule can keep seven (proposal). Storage costs about $0.025 per GB-month on S3 ([AWS](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonS3/current/me-central-1/index.json)), billed to the user per GB. A restore into a new VPS must reset its machine ID, SSH host keys and setup ID, so the clone does not pretend to be the original. Effort is 3-5 weeks (M).

**Resize.** DigitalOcean lets users change CPU and memory both ways, but "a Droplet's disk size cannot be decreased", and the server must be off ([DigitalOcean](https://docs.digitalocean.com/products/droplets/how-to/resize/)). Meshly can do the same. Stop, change the limits, start again, using the planned-move path if the current machine lacks room. Disks only grow: enlarge the image and the filesystem while stopped. Effort is 1-2 weeks (S).

**Setup at create (cloud-init).** cloud-init is the standard program that sets up a new cloud server from a "user data" script. Hetzner's create form has a "Cloud config" box with a 32 KiB limit ([Hetzner](https://docs.hetzner.com/cloud/servers/getting-started/creating-a-server/)). cloud-init's "NoCloud" mode reads two files from a folder on the disk, and both "must be present" ([cloud-init](https://docs.cloud-init.io/en/latest/reference/datasources/nocloud.html)). Meshly can write them before first boot, with the VPS's ID as the setup ID so that a move never re-runs first-boot setup. Effort is 1-2 weeks (S), after systemd.

**A settings service inside the VPS ("metadata").** EC2 and DigitalOcean let programs inside a server ask "who am I, what is my address, is a move coming?" at a special address. AWS hardened theirs (IMDSv2) after attackers abused it. A session must start with a special request, requests forwarded by proxies are refused, and the reply cannot travel far ([AWS](https://aws.amazon.com/blogs/security/defense-in-depth-open-firewalls-reverse-proxies-ssrf-vulnerabilities-ec2-instance-metadata-service/)). Meshly should start simpler and safer. A read-only file or local socket inside each VPS, in the style of Incus, where queries "will only return information related to the requesting instance" ([Incus](https://linuxcontainers.org/incus/docs/main/dev-incus/)). It would hold the ID, name, size, links, outgoing IP and any planned move. Effort is 1-2 weeks (S).

**Rescue mode.** DigitalOcean's recovery console "is like plugging a keyboard and monitor directly into the Droplet" ([DigitalOcean](https://docs.digitalocean.com/products/droplets/how-to/connect-with-console/)). Once VPSs boot systemd, a broken service can stop a VPS from booting. A "start in rescue mode" button that boots with the old sleep loop lets the user fix things from the browser terminal. Effort is a few days to a week.

**Waiting for room.** When no machine has room, the VPS waits on its own machine and the page says so ([decision 0023](../docs/decisions/0023-vps-stays-put-newest-disk-wins.md)). Fly.io's "insufficient resources" errors and Railway's "wait for the host" show this is where users get stuck and angry ([Fly community](https://community.fly.io/t/how-to-restore-a-volume-where-a-machine-cant-be-provisioned-due-to-low-capacity/25169)). Add a notification and choices: start on my organization's server, restore at a smaller size, or keep waiting. Keep a small reserve of organization servers for moves, and charge no compute while waiting.

**Billing and promises.** DigitalOcean bills a powered-off server "because the compute resources stay reserved" ([DigitalOcean](https://docs.digitalocean.com/products/droplets/details/pricing/)). Meshly can charge only for disk while a VPS is stopped, and should show the rate for each state. Do not promise an uptime percentage on volunteer laptops. Even a single EC2 instance only targets 99.5% ([AWS](https://aws.amazon.com/ec2-sla/)). Publish instead the seconds-level data-loss window and measured move times. Offer TensorDock-style credits: 10× or 5× the hourly rate per hour of downtime, and 40× for data loss ([TensorDock](https://docs.tensordock.com/legal-information/downtime-compensation)). Make `meshly vps ... --json` complete and stable now. Terraform support can come later.

## Every issue at a glance

*"Now" means it can be built in today's container tier. "Next" means it needs an earlier item or Meshly-run servers. "Later" means it waits for the microVM tier or for demand. Costs are extra infrastructure per month. Effort is per item (estimate).*

| # | Problem in plain words | Fix | When | Extra monthly cost | Effort | Main risk |
|---|---|---|---|---|---|---|
| **Programs and moves** | | | | | | |
| 1 | Programs stop after a move or reboot and never come back | systemd as PID 1, new images, opt-in conversion of old disks, "Meshly init" fallback | Now | $0 | S-M | cgroup v1 hosts; RAM-backed `/tmp`; converted disks start old services; SELinux/AppArmor hosts untested |
| 2 | Programs can't keep running through a move | Make a move a clean reboot; later an opt-in live move on microVMs | Crash: never. Planned: later | $0 now | L, later | CRIU fragile; minutes of freeze on home uploads |
| 3 | Programs get no warning before a planned move | Notice in the metadata file at least 10 minutes ahead | Next | $0 | XS-S | Apps must choose to read it |
| 4 | Predictable laptop shutdowns (sleep, shutdown, low battery, Windows Update) become crash moves | Notice them and run a planned move first | Next | $0 | M | Windows hooks; too little time before sleep |
| 5 | Nobody is told when a VPS moves | Email and banner; webhooks later | Now | Email sending only | S | Too many emails; group events |
| 6 | "What survives a move" isn't written down | EC2-style list, "last saved N s ago" | Now | $0 | XS | None |
| **Reaching the VPS** | | | | | | |
| 7 | No stable link; users run trycloudflare or localhost.run | Meshly link per port over the agent's tunnel, tied to the VPS, on a separate public-suffix domain | Now | About $23 at 10 VPSs through Sydney | S | Phishing; Cloudflare's 100 MB / 100 s limits; never route to an old placement |
| 8 | Visitor traffic detours through Sydney (~600 ms per round trip) on a 128 Mbps server | Regional edge after a week of measurement, or Cloudflare Tunnel per machine | Now | $0-50 + server small; about $180-500 + server at 1,000 (flat-rate) | S | Routes depend on the ISP; `cloudflared` from Pakistan untested |
| 9 | No raw TCP ports (databases, game servers, plain `ssh`) | Relay with a port pool; jump host | Next | Flat-rate server + bandwidth | S-M | DDoS and abuse without Cloudflare in front |
| 10 | No UDP ports | UDP over the WireGuard link | Next | As #9 | M | WireGuard throttling in Pakistan |
| 11 | No dedicated public IP | Address on a relay, forwarded down WireGuard, repointed on a move | Later | $2-3.65 per IP + bandwidth | L | Relay is a single point; legal questions |
| 12 | No IPv6 | A /64 per VPS from the relay's block | Later | About $0 | S after #11 | 76% of Pakistani users can't reach it |
| 13 | Plain SSH port forwarding (VS Code) is refused | Forward only inside the VPS's own network space | Now | $0 | S | Must never dial from the host side |
| **Outgoing traffic** | | | | | | |
| 14 | A VPS can reach the volunteer's home network and has no limits | Guardrails: block private ranges, host, metadata and multicast; caps; flow logs; kill switch; Hyper-V backstop | Now | $0 | S | Clashes with Podman's own rules; WSL "mirrored" mode untested |
| 15 | Port 25 is open, and home-IP email is rejected anyway | Block 25; use 465/587 to mail services; 25 only on a reviewed fixed IP with reverse DNS | Now | $0 | XS | A few users want their own mail server |
| 16 | Outgoing IP changes on every move, breaking allowlists | Opt-in fixed outgoing IP through a WireGuard gateway | Next | About $0.25-0.50 per routed VPS (flat-rate); IPs $0.60-3.65 each | M | Gateway outage (fail closed); VPN rules; +~60 ms |
| 17 | Free or unverified users can turn volunteers' homes into proxies | Force their traffic through the gateway; abuse desk | Next | As #16 | S after #16 | How fast the abuse desk answers |
| **Private network and firewall** | | | | | | |
| 18 | No private network between a user's VPSs and apps | Hub-and-spoke WireGuard, a fixed private IP and name per VPS | Next | $20-50 small; $50-160 at 1,000 | M | 110-120 ms through the UAE; relay bandwidth |
| 19 | No user firewall rules | Security groups at the edge, the host and the relays, following the VPS | Next | $0 | M | Complexity; users locking themselves out |
| **Inside the box** | | | | | | |
| 20 | CPU and memory numbers show the whole laptop | LXCFS; optional core pinning | Now, after a test | $0 | S | Helper crash; FUSE on WSL untested; `nproc` |
| 21 | Docker inside fails | Opt-in on hosts with a user namespace and spare memory; microVM for the rest | Now (limited); later (all) | $0 | S-M | Near host-root without a user namespace; WSL freeze on low memory |
| 22 | Many hosts run VPSs without the user-namespace safety layer | Installer adds a subuid range | Now | $0 | XS | None found; disks stay portable |
| 23 | `sudo` and users' crontabs fail | Drop "no new privileges" for VPSs | Now | $0 | XS | Slightly larger attack surface |
| 24 | No kernel modules, custom kernel, swap, most system settings, snaps | Document; microVM tier | Later | n/a | L (microVM) | OpenVZ-style complaints until then |
| 25 | VPS slowed or killed when the owner needs the laptop | Say so; `Restart=on-failure`; show kills; watch Windows free memory | Now | $0 | S | Steady workloads unhappy on laptops |
| 26 | The clock may be wrong on volunteer machines | Report clock offset; avoid hosts off by more than ~2 s | Now | $0 | S | None |
| 27 | Hardware-tied licences break on every move | Document it | Now | $0 | XS | None |
| **Platform features** | | | | | | |
| 28 | No graphs | Add VPSs to the existing stats call; graphs; alerts later | Now | $0 | S | Storing the series |
| 29 | No snapshots or scheduled backups | Pin a copy point; restore into a new VPS; daily, keep 7 | Next | S3 at $0.025/GB-month, billed on | M | Clean-up must respect pins |
| 30 | No resize | CPU and memory: stop, change, start; disk grows only | Next | $0 | S | Disks can never shrink |
| 31 | No setup at create (cloud-init) | NoCloud seed; first-boot and every-boot script boxes | Next | $0 | S | Setup ID must stay stable across moves |
| 32 | No metadata service | Read-only file or socket; later IMDSv2-style web endpoint | Next | $0 | S | Request-forgery attacks if done as a naive web endpoint |
| 33 | No rescue mode | Start with the sleep loop instead of systemd | Next | $0 | XS-S | None |
| 34 | Silent wait when no machine has room | Notify; offer choices; small reserve; no compute charge | Next | Reserve servers | S-M | Cost of the reserve |
| 35 | Unclear price per state; no uptime promise | Price per state; publish loss window and move times; credits | Next | Credits | S | None |
| 36 | No full API or Terraform | Complete `--json`; Terraform later | Later | $0 | M | None |

## What is possible now, later, and never

| | What it covers | Why |
|---|---|---|
| **Possible now, in today's container tier, for $0 a month** | Services that come back, notifications, the "what survives" page, graphs, guardrails and the port 25 block, honest numbers (LXCFS), `sudo`, the subuid fix, snapshots, resize, setup scripts, metadata file, rescue mode, warnings before planned moves, clock checks | Agent and control-plane changes only |
| **Possible now, but needs Meshly-run servers and a monthly bill** | The permanent link per port (it can start on today's Sydney server), a regional edge, TCP and UDP ports, the private network, the fixed outgoing IP, dedicated public IPs, IPv6 | Bandwidth and addresses cost money. One small fleet of flat-rate servers can carry all of these; never AWS for traffic |
| **Later, with the microVM tier** | Docker for everyone safely, kernel modules, swap, system settings, the VPS's own clock, stronger isolation, a live move of small VMs on fast links | Needs a real virtual machine with its own kernel |
| **Never** | Programs surviving a sudden laptop death; an uptime percentage on volunteer machines; hiding a running VPS from a skilled volunteer | Memory dies with the machine, even at AWS and Google. No consumer CPU can hide a running VM from its owner, and server-grade protection breaks with physical access ([TEE.fail](https://thehackernews.com/2025/10/new-teefail-side-channel-attack.html)) |

## Build in five phases, starting with what users felt

The order follows what users hit first, then what is cheapest, then what needs legal checks and money. Weeks assume **two engineers who know the code working in parallel** (estimate). Phase 0 runs alongside phase 1.

| Phase | Weeks | What gets built (table numbers) | What users get | Extra infrastructure |
|---|---|---|---|---|
| **0. Measure first** | 1-2 | A week of ping, loss and speed tests from PTCL, StormFiber, Nayatel, Jazz and Zong to AWS UAE, AWS Mumbai, Oracle Dubai, a Doha server and a Karachi data centre. On each host: CGNAT check, NAT type, whether port 25 and WireGuard (UDP) get out, whether `cloudflared` connects. Real traffic per VPS, real move times. systemd mode on one native Ubuntu (AppArmor) and one Fedora/RHEL (SELinux) server; LXCFS on WSL2 | Nothing visible, but every later number becomes real | A few test servers for a week |
| **1. It comes back by itself, and you hear about it** | 4-6 | 1, 5, 6, 14, 15, 20, 22, 23, 25, 26, 27, 28 | Services restart after every move; email when anything happens; volunteers' home networks protected; honest numbers and graphs | Email sending |
| **2. One link that never changes** | 3-4 | 7, 8, 9, 13 | `https://5173-mybox.<domain>` and `tcp.<domain>:21437` that survive moves; fast pages from a regional edge; plain `ssh` | About $0-50 a month at 100 VPSs on flat-rate hosting |
| **3. The rest of a real VPS** | 7-12 | 3, 4, 19, 29, 30, 31, 32, 33, 34, 35 | Snapshots, resize, setup scripts, a settings file with move warnings, rescue mode, firewall rules, choices while waiting, fewer crash moves | Snapshot storage, billed on |
| **4. A fixed identity on the network** (after a legal check) | 5-8 | 18, 16, 17, 10 | Private addresses and names that never change; a fixed outgoing IP for allowlists; UDP ports; free accounts no longer exposing volunteers | About $20-50 small; about $100-700 at 1,000 VPSs, depending on opt-in |
| **5. Later, on demand** | n/a | microVM tier (21 for all, 24), 11, 12, 2 (live move), 36, mesh private network | Docker and kernel features everywhere; `ssh root@<IP>` "like EC2"; IPv6; live moves for small VMs | IPs at $2-3.65 each |

Phases 1 and 2 fix everything users noticed in the November test, in about **two to two and a half months**. Through phase 3 is about **three and a half to five and a half months**. The full list except the microVM tier takes about **four and a half to seven months** (estimate). Phase 4 waits for two outside answers: whether WireGuard works reliably from Pakistani home internet, and what PTA's rules say about tunnels to foreign gateways.

## For engineers: exact designs, flags and numbers

Everything below is a proposal built on the cited facts and local tests. Treat numbers as starting values unless they are cited.

### E1. Boot with systemd

**Host probe (once at agent start; reported to the control plane).** Systemd mode is allowed only if `stat -fc %T /sys/fs/cgroup` = `cgroup2fs`. A user namespace is available only if `/etc/subuid` and `/etc/subgid` have a `containers:` line. The installer should add one, for example `containers:2147483647:2147483648`, the range in Podman's examples (not re-verified). Treat Podman ≥ 4.4 with crun as the baseline (a version guess). The scheduler must never place or move a systemd-mode VPS onto a host that fails the probe.

**Per-disk boot mode.** A disk uses systemd mode if `<mnt>/usr/lib/systemd/systemd` exists and `/sbin/init` resolves to it **inside** `<mnt>`. Resolve with a chroot-safe join such as `filepath-securejoin`, because guest symlinks are relative to the guest. Otherwise the disk uses legacy mode.

**Systemd-mode create** (verified in local tests T1-T5 except `--userns=auto` itself and `-e container=podman`):

```
podman create --name fyp-vps-<id> --hostname <name> \
  --label fyp.vps=<id> --label fyp.vpsmachine=<machine> --label fyp.vpsgen=<gen> \
  --systemd=always -e container=podman \
  --cpus <c> --memory <m>m --memory-swap <m>m --pids-limit 4096 \
  --cpu-shares 2 --oom-score-adj 1000 \
  --cap-add SYS_BOOT \
  --tmpfs /tmp:rw,nosuid,nodev,mode=1777,size=<clamp(m/4, 64, 1024)>m \
  -v <mnt>/var/log/journal:/var/log/journal \
  -v <agent-state>/vps-<id>/boot_id:/proc/sys/kernel/random/boot_id:ro \
  -e PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin -e HOME=/root \
  --network fyp-vpsnet-<id> \
  [--userns=auto:size=65536 --rootfs <mnt>:idmap  |  --rootfs <mnt>] \
  /sbin/init
```

Lifecycle rules:

- No `--init` (catatonit). systemd must be PID 1.
- No `--security-opt no-new-privileges` for VPSs. Keep it for app containers. Locally it broke `sudo` ("The "no new privileges" flag is set") and user crontabs.
- Do not add `:idmap` to the journal bind under a user namespace. Locally, `mount_setattr ... Operation not permitted` appeared with it; the bind works without it and inherits the mapping.
- Rewrite the `boot_id` file with a fresh UUID before every `podman start` and `restart`. Without it, `journalctl --list-boots` shows a single boot.
- `mkdir -p <mnt>/var/log/journal` before the first start.
- Stop and restart with `-t 30` (today `-t 10`), with the image drop-in `DefaultTimeoutStopSec=20s`. A clean `podman stop -t 30` took 1,448 ms locally.
- On exit, read `.State.ExitCode`:
  - **129** means the guest ran `reboot` (needs `SYS_BOOT`): start again at once.
  - **130** means `poweroff`: either start again Linode-Lassie-style, which is today's behaviour ([Akamai](https://techdocs.akamai.com/cloud-computing/docs/recover-from-unexpected-shutdowns-with-lassie)), or set desired power Off. Pick one and document it.
  - Anything else (0, 137 for an OOM kill): restart with the existing `mayTry` backoff. Without `SYS_BOOT`, both reboot and poweroff exit 0.
- After each start, run `podman exec fyp-vps-<id> systemctl is-system-running --wait` with a 60 s timeout. On `degraded`, collect `systemctl --failed --plain --no-legend` for the "after moving, myapp.service failed" notification.
- Write into `<mnt>` (SSH keys, seed files, boot-mode flag) only while the VPS is stopped. While it runs, Podman leaves an idmapped overmount on the host folder (T3).
- Move: keep `/etc/machine-id`, SSH host keys and the cloud-init `instance-id`. Clone: truncate machine-id, delete `/etc/ssh/ssh_host_*`, and issue a new `instance-id`.
- Agents that use Docker instead of Podman (`isDocker(m.bin)` in `vps.go`) have no `--systemd`. They need tmpfs on `/run`, a private cgroup namespace and `--stop-signal SIGRTMIN+3` set by hand.

**Image** (Debian 12 untested; expected identical package names):

```
FROM docker.io/library/ubuntu:24.04
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      systemd systemd-sysv dbus libpam-systemd cron \
      sudo ca-certificates iproute2 iputils-ping less nano logrotate tzdata \
    && apt-get clean && rm -rf /var/lib/apt/lists/* \
    && truncate -s0 /etc/machine-id && rm -f /var/lib/dbus/machine-id \
    && mkdir -p /etc/systemd/journald.conf.d /etc/systemd/system.conf.d \
    && printf '[Journal]\nSystemMaxUse=200M\nRuntimeMaxUse=32M\n' > /etc/systemd/journald.conf.d/meshly.conf \
    && printf '[Manager]\nDefaultTimeoutStopSec=20s\n' > /etc/systemd/system.conf.d/meshly.conf
```

`apt-get install systemd` writes a 33-byte machine-id, so the `truncate` is essential. Without it, every VPS from the image shares one ID (seen in T1). Do not install netplan, networkd, resolved, snapd or cloud-init in the base image. LXC "cloud" images enable networkd DHCP on eth0 and symlink `resolv.conf` to resolved, which would fight Podman's static address and bind-mounted `resolv.conf` ([lxc-ci](https://github.com/lxc/lxc-ci/blob/main/images/ubuntu.yaml)). If sshd is added, delete the host keys in the image.

**Converting an existing disk (opt-in).**

1. Stop the VPS cleanly.
2. `cp --reflink=always disk.img disk.pre-systemd.img` on the XFS store.
3. Run a one-shot legacy-mode container on the disk with the same network and user-namespace flags: `apt-get install -y --no-install-recommends systemd systemd-sysv dbus cron libpam-systemd`.
4. Verify `/usr/lib/systemd/systemd`.
5. Show the user `<mnt>/etc/systemd/system/*.wants/*`.
6. Record the boot mode, re-create the container in systemd mode, and wait for `is-system-running`.
7. On any failure (apt error, held packages, full disk, unreachable mirror), restore the reflink copy and stay in legacy mode.

**Legacy "Meshly init"** (keeps `--init`; replaces `vpsInit`):

```
/bin/sh -c '
  log=/var/log/meshly-boot.log; echo "boot $(date -Is)" >>$log
  rm -f /run/*.pid /var/run/*.pid /run/crond.reboot /var/run/crond.reboot
  [ -x /etc/rc.local ] && /etc/rc.local >>$log 2>&1
  for f in /etc/meshly/boot.d/* /var/lib/cloud/scripts/per-boot/*; do [ -x "$f" ] && "$f" >>$log 2>&1; done
  command -v cron >/dev/null && cron
  [ -x /usr/sbin/sshd ] && mkdir -p /run/sshd && /usr/sbin/sshd
  trap "for f in /etc/meshly/stop.d/*; do [ -x \"\$f\" ] && \"\$f\"; done; exit 0" TERM INT
  while :; do sleep 86400 & wait $!; done'
```

Without systemd mode, `/run` lives on the disk, so stale PID files survive a crash. The Debian cron `crond.reboot` marker behaviour is from memory and was not verified. Clearing it is cheap. The startup-commands box writes `<mnt>/etc/meshly/boot.d/50-user` while the VPS is stopped. In systemd mode, ship a `meshly-boot.service` (`Type=oneshot`, `After=network-online.target`) that runs the same folder.

**Known failure modes.**

- `/run` stays an uncapped tmpfs. Overriding it was not tested, and Podman warns that mounting over `/run` breaks `--init`.
- A SIGKILL at the stop timeout makes databases crash-recover at the next boot.
- Up to a few seconds of writes are lost after a host death, followed by an ext4 journal replay.
- Converted disks start dormant services.
- A move changes the VPS's bridge IP, so services must bind `0.0.0.0`.
- AppArmor (`apparmor_restrict_unprivileged_userns=1` on Ubuntu 24.04) and SELinux (`container_manage_cgroup`) are untested.
- WSL laptops short of Windows memory can hang the whole WSL VM (`Wsl/Service/HCS_E_CONNECTION_TIMEOUT`); the fix was `wsl --shutdown`.

### E2. Why not CRIU, and what a later live move needs

**Local results** (Podman 5.7.0, crun 1.21, CRIU 4.2, WSL2 kernel 6.18.33.2; the kernel passes `criu check --all`):

1. The default network lock fails with `execvp("iptables-restore") failed`. The host is nftables-only and `criu check --feature network-lock-nftables` fails. Neither the `org.criu.config` annotation nor `CRIU_CONFIG_FILE` changed crun's CRIU behaviour.
2. With a user namespace, the dump fails with `mnt: ./dev/urandom doesn't have a proper root mount`, also on a plain image container.
3. `restore --import` of a `--rootfs` container fails with `repository name must have at least one component`.
4. An in-place restore fails with `mnt-v2: Can't remount ... with MS_PRIVATE: Invalid argument`.

Without a user namespace, the dump of 57.4 MiB of process memory froze the processes for 0.29-0.42 s and produced a 30.8 MB zstd archive. A memory-only pre-dump took 2.8-4.8 s. A plain alpine container moved correctly: its counter kept counting, 8 → 14 ([local test](../research_notes/Making%20Meshly%20VPS%20work%20like%20EC2/live_migration_state.md)).

Making it work would need all of the following:

- iptables or `network-lock skip` on every host;
- the runtime's `/dev` binds listed as external mounts;
- a custom `crun restore` path for rootfs containers;
- a fix for the mount-v2 error (`--mntns-compat-mode` is untried);
- identical CRIU, crun and catatonit builds everywhere (restore checks build IDs and the runtime);
- a CPU feature floor (`--cpu-cap=all`). The test i5-1240P has no AVX-512;
- ending SSH and exec sessions before the dump.

Ubuntu 24.04 also dropped the criu package ([Launchpad](https://bugs.launchpad.net/bugs/2066148)). systemd units with `PrivateTmp=` or `ProtectHostname=` add nested namespaces, the "Can't dump nested uts namespace" failure class. Docker inside adds overlay mounts, veths and netfilter state with no evidence CRIU handles them.

**MicroVM live move (later, opt-in).** Use Cloud Hypervisor `ch-remote send-migration destination_url=tcp:...`. `downtime_ms` defaults to 300 and `timeout_s` to 3600. Use `timeout_strategy=cancel`, which keeps the VM on the source. v53.0 added post-copy and mTLS migration, and v54.0 added n-2 compatibility and `vm.cancel-migration` ([Cloud Hypervisor](https://github.com/cloud-hypervisor/cloud-hypervisor/releases)). The host kernel must be ≥ 6.8. Migration is "without storage", which fits Meshly's own disk replication. The sequence is:

1. Pre-copy RAM while the write log drains.
2. Pause.
3. Flush the final log and dirty pages.
4. Resume on the target.

Conditions:

- guest RAM of at most 1-2 GiB;
- a measured uplink of at least 20-30 Mbps, or both hosts on the same LAN;
- a host-to-host stream (direct or relayed);
- a pool-wide baseline CPU model.

Never use post-copy over a WAN, because a dropped link loses the VM. The first pass of 1 GiB takes about 29 min at 5 Mbps and 4.8 min at 30 Mbps (estimate). Firecracker is not a candidate: it only restores snapshots on "identical" hardware and software ([Firecracker](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)).

### E3. Inbound: links, ports, addresses, SSH

**HTTP per port.**

- **Stream.** Add a new stream kind on the agent tunnel: `{"kind":"port","vps":"<id>","port":5173}`. The agent checks its own exposure list and dials only the container's bridge IP:port, never a host address.
- **Exposure record.** Store `(vps_id, port, protocol=http, visibility=private|org|public, host_rewrite, created_by)`.
- **Names.** Parse the first label with `^(\d{1,5})-(.+)$`. A bare `mybox.<domain>` maps to the main port.
- **Request path.** Cloudflare → nginx, accepting 443 only from Cloudflare's IP ranges → an `edge` handler, at first inside the control-plane binary. It looks up the VPS → current machine and generation (refuse stale placements) → visibility, where private links use a session cookie for the user-content domain set by a one-time-token redirect from `meshlycloud.com` → opens a stream. Use `httputil.ReverseProxy` with `FlushInterval: -1`, and pass WebSocket upgrades through.
- **Dev servers.** Offer a per-port Host rewrite to the container IP plus `X-Forwarded-Host`. Set `__VITE_ADDITIONAL_SERVER_ALLOWED_HOSTS` in the VPS environment.
- **Limits.** No per-request throttle. About 256 concurrent streams per VPS. Agent-side upload shaping at ≤ 50% of the measured uplink.
- **Custom domains.** A CNAME to `mybox.<domain>`, with certificates from the apps' existing Let's Encrypt flow (50 certificates per registered domain per 7 days and 300 new orders per account per 3 hours ([Let's Encrypt](https://letsencrypt.org/docs/rate-limits/))), or Cloudflare for SaaS (100 hostnames included, then $0.10 each ([Cloudflare](https://developers.cloudflare.com/cloudflare-for-platforms/cloudflare-for-saas/plans/))).
- **Regional edge.** Agents dial a second tunnel to the edge the control plane assigns. Keep a machine → edge map, and fail over by a DNS change behind proxied Cloudflare.
- **nginx.** It must `deny` `/_piko/` if Piko's proxy port is fronted, because its raw-TCP route is unauthenticated today (from the earlier SSH research).

**TCP relay.**

- `meshly-relay` runs on a flat-rate server with DDoS protection, as `tcp.<domain>`.
- Port pool 20000-39999 (20,000 ports). One IPv4 serves 1,000 VPSs × 5 ports.
- A port is bound to (VPS, internal port) for life. Do not reuse a released port for 30 days.
- Stream kind `tcp`. PROXY protocol v2 is opt-in per port.
- Verified accounts only. 100 new connections a minute per port by default. Never allocate 25.
- A jump host on relay port 22 turns `direct-tcpip mybox:22` into a stream to the agent's SSH server, with the same member keys.

**Dedicated IPv4 (1:1 NAT, EC2-style).**

- The relay owns public address P and DNATs P → the VPS's inner address (e.g. `10.77.0.42`) down WireGuard, with no SNAT, so the VPS sees real client addresses.
- On the host, connections arriving from `wg0` get a connmark, and replies with that mark are policy-routed back into `wg0`. Otherwise replies leave through the home ISP with the wrong source and are dropped.
- On a move, the control plane runs `wg set ... allowed-ips` to take `10.77.0.42/32` off the old host's peer and put it on the new one's.
- Use routed blocks from OVH or Hetzner. Hetzner charges €1.70 per extra IP plus €4.90 setup, or €435.20 for a /24 ([Hetzner](https://docs.hetzner.com/general/infrastructure-and-availability/ipv4-pricing)).
- Run a standby relay with a provider IP that can move between servers.
- IPv6: a /64 per VPS from the relay's routed /56, using NDP proxying if the provider's /64 is on-link.

**SSH forwarding.**

- `-L` (direct-tcpip): dial from inside the container's network namespace (`setns` on a locked OS thread, or a helper run with `podman exec`). Allow only 127.0.0.1, ::1 and the container's own IP. Reject RFC 1918, link-local and 100.64.0.0/10.
- `-R`: bind only on loopback inside the container (`GatewayPorts=no` semantics), or keep refusing it.
- Brute force: keep key-only login and rate-limit new connections per source IP at the relay.

### E4. WireGuard for the fixed outgoing IP and the private network

**Per VPS, on every start.**

1. `ip link add wg-<vps> type wireguard` in the **host** namespace, so the UDP socket uses the host's internet connection.
2. Set the key and peer: endpoint `gw-<region>:51820`, `PersistentKeepalive = 25` for NAT and CGNAT.
3. `ip link set wg-<vps> netns <vps-netns>`.
4. Inside the VPS namespace, add the overlay address and routes.

Use two AllowedIPs profiles in one code path: **private-only** (the org overlay prefix) or **private plus default route** (`0.0.0.0/0`) for the fixed outgoing IP. The VPS has no `NET_ADMIN` by default, so its root cannot change the tunnel (verify the capability set).

**Settings and failure behaviour.**

- MTU 1412 or lower, because PPPoE links run at 1492 and WireGuard adds about 60-80 bytes. Clamp TCP MSS.
- Fail closed: in fixed-IP mode, drop non-tunnel egress when the tunnel is down.
- Run two gateways per region behind a floating IP.
- Rotate the key per placement and revoke the old one.
- When UDP is blocked, fall back to WireGuard over WebSocket on 443 (for example wstunnel), as a fallback only, because TCP-over-TCP is slow.

**Gateway NAT.**

- Shared pool: `snat` to a few IPs per region, at most about 64 VPSs per IPv4.
- Per organization: `ip saddr @org_X snat to <org IP>`.
- Per VPS: 1:1 NAT, which also carries inbound traffic (the Elastic IP).
- Keep NAT logs (public IP, port, time → VPS) for about 90 days.
- Take complaint emails in automatically (ARF and X-ARF formats).
- Provide a per-VPS "cut egress" button.
- Choose gateway hosts that tolerate VPN-like traffic, and spread across two providers.

**Private addressing.**

- Per org, a /22 inside 100.64.0.0/10 (matching Headscale and Tailscale defaults) plus one IPv6 from a Meshly ULA /48.
- Names like `db.<project>.<org>.meshly.internal`, served by a resolver at a fixed overlay address (Fly uses `fdaa::3`).
- Keep records for stopped VPSs, so clients get "connection refused" instead of "name not found".
- The host guardrail that blocks 100.64.0.0/10 must exempt overlay interfaces.
- At agent start, detect overlaps between Podman bridge subnets (10.88-10.89.x by default) and the volunteer's LAN.
- Relays enforce org isolation and ACLs with nftables.
- Mesh v2 later: one `tailscaled` per VPS with Headscale (keep `tailscaled.state` with the VPS), or Nebula, where the IP lives in a CA-signed certificate ([Defined Networking](https://docs.defined.net/architecture/)). The scale of Headscale at 1,000+ nodes, and whether it can pin a node's IP, are unverified.

### E5. Firewall: guardrails and security groups

**Table and chains.** Use `table inet meshly` with base chains on `forward` and `input` at priority about -10, written atomically with `nft -f` from control-plane state at every VPS start.

**Drop new outbound connections to:**

- IPv4: 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10 (also covers the Alibaba and Tencent metadata addresses), 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.0.0.0/24, 192.168.0.0/16, 198.18.0.0/15, 224.0.0.0/4, 240.0.0.0/4, and 168.63.129.16 (Azure WireServer, from memory).
- IPv6: fc00::/7 (covers `fd00:ec2::254`), fe80::/10, ff00::/8, ::ffff:0:0/96.
- Attackers also use encoded forms of the metadata address ([Elastic](https://www.elastic.co/guide/en/security/current/web-server-cloud-metadata-ssrf-request.html)).

**Input chain (VPS → host).** Accept established and related traffic, and udp/tcp 53 to the bridge gateway (aardvark-dns). Drop everything else, which covers the agent's local API, WSL services, and the Windows host's own addresses in mirrored mode.

**Other rules.**

- Isolate VPS bridges from each other (Podman `isolate=strict`; check the default on hosts ([Podman](https://docs.podman.io/en/latest/markdown/podman-network-create.1.html))).
- Drop TCP 25 on the direct path.
- Limit new connections with a meter at 50/s, burst 200, and concurrent connections with `ct count` at 4,000.
- Count distinct destinations per minute to catch scans.
- Shape bandwidth with `tc` on the veth to at most 50% of measured upload.
- Account flows per VPS from conntrack, with a kill switch.
- Keep VPS bridges IPv4-only (Podman's default without `--ipv6`).

**Windows backstop.** At install time, add `New-NetFirewallHyperVRule` outbound blocks for the LAN ranges, using the WSL VMCreatorId `{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}` ([Microsoft](https://learn.microsoft.com/en-us/windows/wsl/networking)). Whether outbound rules filter by remote address in NAT and mirrored modes must be tested on a Meshly laptop.

**Security groups.** Store rules as data: `{protocol, port, source CIDR | same-group | same-org, direction}`. Inbound rules are enforced at the edge and relays, outbound rules in the host table and on the gateway. Each VPS gets one nftables set, keyed by bridge IP or veth name.

### E6. Inside-the-box and platform details

**LXCFS.**

- Run `lxcfs /var/lib/lxcfs` (with `--enable-cfs` where supported, and `-u` to zero swap).
- Bind read-only only the files that exist: `/var/lib/lxcfs/proc/{cpuinfo,meminfo,stat,uptime,diskstats,swaps}` onto `/proc/...`, and `/var/lib/lxcfs/sys/devices/system/cpu` onto `/sys/devices/system/cpu`.
- Upgrade with SIGUSR1, never a restart, which leaves "broken fuse mounts".
- Health-check the daemon from the agent.
- `nproc` and `os.availableParallelism()` follow CPU affinity, so they need `--cpuset-cpus`.
- It is untested how LXCFS picks limits for systemd sub-cgroups inside the VPS.

**Docker inside (opt-in, user-namespace hosts only).**

- Flags: `--cap-add SYS_ADMIN,NET_ADMIN,NET_RAW,MKNOD,AUDIT_WRITE --sysctl net.ipv4.ip_forward=1 --security-opt unmask=/proc/sys`.
- Native overlayfs worked in nested user namespaces, so `/dev/fuse` is not needed. Red Hat's Podman-in-Podman recipe still uses fuse-overlayfs ([Red Hat](https://www.redhat.com/en/blog/podman-inside-container)).
- Refuse the setting when the host has no subuid range.
- Gate it on measured Windows free memory. A refusal threshold of about 2 GB free is a proposal to tune after testing.
- Count nested images against the VPS disk, because they also load the write log.
- Still to verify: published ports, `--restart unless-stopped` across a VPS reboot, and that host-wide sysctls such as `kernel.core_pattern` stay refused.
- `ufw`/iptables inside needs only `NET_ADMIN,NET_RAW`, which is safe with a user namespace.

**Metadata.**

- A read-only file `/run/meshly/metadata.json`, or a Unix socket `/dev/meshly/sock` that answers only for the calling VPS.
- Fields: `id, name, size, links[], tcp_ports[], egress_ip, private_ip, generation, maintenance {kind: planned_move, at}`.
- Set `maintenance` at least 10 minutes before a planned move.
- A later HTTP endpoint must follow IMDSv2: a PUT session token, refuse `X-Forwarded-For`, hop limit 1.

**cloud-init seed.** Write `<mnt>/var/lib/cloud/seed/nocloud/meta-data` (`instance-id: <vps-id>`, `local-hostname`) and `user-data` while the VPS is stopped. Both files must exist. `runcmd` is once-per-instance and `bootcmd` and `scripts/per-boot` run every boot ([cloud-init](https://docs.cloud-init.io/en/latest/reference/modules.html)).

**Snapshots.**

- A pin is an immutable manifest of the current copy point, taken at a clean point (the planned-move drain already reaches one).
- Garbage collection must treat pins as roots.
- Daily schedule: pin at a quiet hour, keep 7.
- Restore creates a new VPS ID and generation, and applies the clone rules from E1.

**Resize.**

- CPU and memory: stop, then recreate the container with new `--cpus/--memory`. If the machine lacks room, use the planned-move path.
- Disk: grow only. Stop, `truncate -s <new>G disk.img`, `e2fsck -f`, `resize2fs`, start.

**Notification events.** `host_offline`, `moving {from_copy_at}`, `running {egress_ip_changed, failed_units[]}`, `waiting_for_room`, `planned_move {at}`, `stopped_low_credits`, `oom_kill {unit}`. Email and banner first; webhooks later.

**Clock.** Each heartbeat carries the agent's clock offset against the control plane. Do not place VPSs on hosts more than about 2 s off, and alert the owner. In a microVM, chrony with `makestep` handles steps after a cold boot ([chrony](https://chrony-project.org/faq.html)).

### E7. Cost reference (monthly, estimates)

| Item | 10 VPSs | 100 VPSs | 1,000 VPSs | Basis |
|---|---|---|---|---|
| Guardrails, security groups, systemd, LXCFS, metrics, metadata, resize | $0 | $0 | $0 | Agent and control-plane work |
| Web links through Sydney (20 GB/VPS) | $23 | $228 | $2,124 + bigger server | $0.114/GB then $0.098 |
| Web links or TCP ports on Vultr or Oracle | $0 + server | $0 + server | $180-488 + server | Included allowances, then $0.01 or $0.05/GB |
| Cloudflare Tunnel per machine | $0 | $0 | $0 | 1,000 tunnels included, $4.50 each beyond |
| Fixed outgoing IP, flat-rate (50 GB/VPS, all VPSs) | $20-50 | $25-60 | $230-530 | $5-10/TB + 2-6 servers |
| Fixed outgoing IP on AWS UAE | about $55 + servers | about $550 + servers | about $4,600 + servers | $0.11/GB then $0.085 |
| Per-org IPs (3 / 20 / 150 orgs, half buying) | $1-7 | $6-37 | $45-275 | $0.60-3.65 per IP |
| Private network, hub-and-spoke (10 GB/VPS) | $20-50 | $20-50 | $50-160 | Flat-rate relays |
| Private network, mesh later (10-50% relayed) | $10-25 | $10-25 | $20-60 | Self-hosted relays |
| Dedicated IPs (OVH) | $20 + server | $200 + server | $2,000 + servers | $2 per IP |

## What the research could not confirm

Several numbers in this plan rest on assumptions:

- **Traffic per VPS** is assumed at 20 GB through the edge, 50 GB to the internet and 10 GB private. The agent's counters should replace it within a month.
- **Real Meshly move times** (detection, restore and boot) have not been measured, so the comparison with Hetzner, Fly and Railway stays qualitative.
- **Latency from Pakistani home connections** to candidate edge sites is unmeasured. The data-centre pings and the team's one-laptop test disagree, especially on Lahore to Dubai.
- **Pakistani networks:** CGNAT share, NAT types, whether port 25 gets out, whether WireGuard over UDP gets through, and whether `cloudflared` connects reliably are all unknown.
- **Legal questions:** whether PTA's VPN rules cover a tunnel from a home to a foreign gateway, and what liability volunteers carry for traffic from their address, were not researched. Either could change the egress plan.
- **Gateway and relay server prices** at Akamai, Vultr, OVH and Hetzner were not verified, and no flat-rate host in the UAE was priced.
- **Prices from secondary pages:** Render's dedicated-IP price comes from a search summary, and Hetzner's Singapore overage price conflicts between sources.
- **Untested setups:** systemd mode with `--userns=auto` itself, on NBD-backed disks, on SELinux and AppArmor servers and on Debian 12; LXCFS under Podman on WSL2; nested Docker's ports and restart behaviour.
- **The laptop freeze:** whether Docker caused the WSL hang, or merely coincided with it, is not established.
- **Cloudflare's timeout** is given as 100 s on one of its pages and 120 s on another.
- **Who wants what:** no primary user research ranked what students want from a VPS (only affiliate sites), and none asked how much Meshly users would value keeping memory through a move against fast automatic restarts.
- **Effort figures** are judgment, not data.

## Glossary

| Term | Plain meaning |
|---|---|
| VPS (virtual private server) | A rented computer in someone else's building that behaves like your own |
| EC2 | Amazon's VPS service, the standard people compare against |
| Container | A walled-off area on a shared computer; it shares that computer's core (kernel) |
| microVM, KVM | A small virtual machine with its own kernel; KVM is the Linux feature that runs them |
| Kernel | The core of the operating system that talks to the hardware |
| PID 1, init | The first program in a system, which starts all the others |
| systemd | The init used by Ubuntu and most Linux servers; starts services on every boot |
| Service | A program meant to run in the background all the time, like a web server or bot |
| cron | Linux's built-in scheduler for jobs at set times |
| CRIU, checkpoint/restore | A tool that freezes running programs, saves their memory, and rebuilds them elsewhere |
| Pre-copy | Sending most of the memory early while programs still run, to shorten the final freeze |
| Live migration | Moving a running server to another computer without stopping it |
| Write log, generation | Meshly's stream of disk changes to central storage, and the counter that stops an old machine writing after a move |
| Drain | Meshly's planned move: stop, send the last copy, then start on the new machine |
| Upload, Mbps | The home connection's sending speed, in megabits per second |
| Latency, round trip, ms | The time a message takes to go and come back, in milliseconds |
| NAT, CGNAT | Routers, or whole internet companies, sharing one public address among many users, so outsiders cannot connect in |
| Tunnel | A connection a machine dials out so outsiders can reach it back through it |
| Edge, relay, gateway | Meshly-run servers on the public internet that visitors, ports and outgoing traffic pass through |
| PoP | A point of presence: one of a network company's data centres |
| TLS, certificate | The encryption behind `https` and the padlock, and the file that proves a site's name |
| Domain, Public Suffix List | A website name; the browser list that keeps sites under a shared name from reading each other's cookies |
| Port | A numbered door on a server; web is 443, SSH is 22, email sending is 25 |
| TCP, UDP | The two basic kinds of internet connection: TCP is reliable streams, UDP is quick packets for games and voice |
| WebSocket, yamux | A long-lived web connection, and a way of carrying many streams inside one connection |
| Piko | The tunnel Meshly uses for apps; its tokens cut long connections |
| IP address, IPv4, IPv6 | A machine's internet address; IPv4 is the old scarce kind, IPv6 the new plentiful kind |
| Outgoing IP, egress | The return address on everything a VPS sends out |
| Allowlist | A service's list of addresses allowed to connect to it |
| Spamhaus PBL | A blocklist of home internet ranges that should not send email directly |
| Reverse DNS | A record that maps an address back to a name; mail servers check it |
| Elastic IP | EC2's fixed public address that can be moved between servers |
| WireGuard, roaming | A modern encrypted tunnel; roaming means it follows a machine whose address changes |
| Private network, overlay | Addresses only your own servers can use, carried over the internet in tunnels |
| Security group, firewall | Rules for which connections may enter or leave a server |
| nftables, Hyper-V firewall | The Linux firewall, and the Windows firewall that guards the WSL system |
| LXCFS | A helper that shows each container its own CPU and memory readings |
| cgroup | The Linux feature that limits a container's CPU and memory |
| User namespace, subuid | The safety layer that maps "root inside" to a harmless user outside, and the block of user numbers it uses |
| Capability | One slice of root's powers that can be granted separately |
| No new privileges | A flag that stops programs gaining powers; it also blocks `sudo` |
| Docker inside | Running Docker containers within the VPS; needs extra permissions |
| Metadata service, IMDSv2 | A place inside a server to ask "who am I?"; IMDSv2 is AWS's hardened version |
| SSRF | An attack that tricks a server into making requests for the attacker |
| cloud-init, NoCloud | The standard setup program for new cloud servers, and its mode that reads files from the disk |
| Snapshot, manifest | A saved copy of the disk at a moment, and the index that lists its pieces |
| Rescue mode | Starting a broken server in a minimal way so it can be fixed |
| machine-id, boot ID | A system's permanent unique ID, and an ID that changes on every boot |
| Journal | systemd's system log |
| tmpfs | A folder kept in memory instead of on disk |
| OOM kill | The system killing a program because memory ran out |
| WSL2, Modern Standby | Windows' built-in Linux, and Windows' low-power sleep mode |
| SLA, credits | A written uptime promise, and money back when it is missed |
| PTA | Pakistan Telecommunication Authority, the regulator |
| Residential proxy | A paid service that sends traffic through other people's home connections |

## Conclusion

The microVM tier is not the answer to what users felt. A startup program and a Meshly-owned address are. The container tier can deliver most of EC2's feel within a few months: services that come back, a link that never changes, email when something happens, honest numbers and the rest of the checklist. The microVM tier stays important for Docker, kernel features and isolation, but it can follow rather than lead. One rule runs through the whole plan, and Meshly already applies it to disks. **Identity belongs to the VPS, not the machine.** Every name, address, port, firewall rule, private IP and key should live in the control plane, fenced by the generation number, and be re-applied by whichever machine runs the VPS at every start. That is why the disk survives moves today. Extending the same rule to the network turns "a container that keeps its files" into "a server that keeps its name".

The money decision is about where traffic flows, not which features to build. A single small fleet of regional servers on flat-rate hosting can carry the web links, TCP ports, private network and fixed outgoing IPs over one WireGuard system. That costs a few hundred dollars a month at 1,000 VPSs, against several thousand on AWS. And Meshly can make an honest promise that matches EC2's own and beats Fly.io's, Railway's and Render's for disks: **"A move is an unplanned reboot on another computer. Your name, your addresses and your data up to the last few seconds come with it. Memory and open connections do not, and your services start again by themselves."**
