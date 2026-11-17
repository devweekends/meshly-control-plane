# Keep the courier, harden the safe

**Meshly's chosen disk design is the right one. Nothing we found in the world beats it for a VPS running on a home laptop behind home internet in Pakistan.** Every serious company that has solved "fast disk now, safe copy elsewhere" has ended up with the same shape: write to the local disk at full speed, and ship an ordered list of changes to central storage that only accepts complete batches. That includes Fly.io's Sprites, Replit, Modal, E2B, Cloudflare's Durable Objects and the LSVD research system ([Fly.io](https://fly.io/blog/sprites-block-device/); [Replit](https://frontier.replit.com/replit-storage-the-next-generation/); [Modal](https://modal.com/blog/vm-sandbox-filesystem); [Cloudflare via Simon Willison](https://simonwillison.net/2024/Oct/13/zero-latency-sqlite-storage-in-every-durable-object/)). Every decentralised compute platform that tried something else either tells users plainly that their data dies with the provider (Akash, TensorDock, Salad) or moved anything that must persist into data centres (RunPod, Spheron, Hivenet). Copying to other volunteers' laptops, or splitting the disk into coded pieces across many laptops, costs two to three times the scarce home upload and still delivers fewer "nines" than one central copy. **The weak spots are not the courier. They are the safe and the locks.** As written, the design does not say what the hub stores data on. A single cloud disk would lose the whole fleet's copy about once in 500-1,000 years of running (0.1-0.2% a year). A naive upload pattern could cost about $14,000 a month in storage request fees at 1,000 VPSs. Acked batches could be deleted from the laptop before they are truly durable. And the provider can read every disk. The improved design keeps the courier and lock numbers. Its safe is a front door that stores everything in Amazon S3 (designed for 11 nines of durability) and gives two receipts. It also adds an encrypted notebook, tamper-evident batches, a time limit as the main limit on the list, and restart targets chosen on a different internet company and power area. At 1,000 VPSs it costs about **$1.3-1.8 per VPS per month** for storage (estimate). A two-person Go team should build the chaos-test harness, the lock numbers and a "checkpoint every 30-60 seconds" version first, and the second-by-second ordered list second. That MVP is roughly 4-6 months (estimate). Meshly can honestly promise a small, visible data-loss window and no silent corruption of saved history. It cannot promise privacy from a skilled provider while the VPS is running on their machine.

*How to read this report: "(estimate)" marks our own arithmetic or judgment, and "(proposal)" marks a design idea we reasoned out rather than found in a source. Everything else is cited. The main body is plain English. A clearly marked section for engineers, a list of gaps and a glossary follow it.*

## The picture so far: a notebook, a list, a courier, a safe and a lock number

The earlier reports used one picture, and this one keeps it. Each VPS disk is a **notebook** kept on the volunteer provider's laptop or home server. The VPS writes in it all day, at full laptop speed. Every change is also added, in order, to a **list** by the door (engineers call it the write log). A **courier** (the Go uploader program) carries the list in bundles to a **safe** in a nearby city (the central storage hub). A bundle always ends at a moment when the VPS said "make sure this is saved" (a flush). The safe only pastes a bundle into its copy once the whole bundle has arrived. So the safe's copy always looks like the notebook did at some earlier moment, as if the power had been cut then. Linux and databases know how to recover from that.

When the safe confirms a bundle (an "ack"), those pages leave the list. If the list grows too long, the VPS is made to write more slowly (throttling). At the ceiling, the list turns into a **row of yes/no boxes**, one per page, that only records *which* pages changed (a dirty-block bitmap). The courier later sends those pages' current contents into a **draft copy** at the safe, and the draft replaces the good copy only once it is complete. Every few seconds the laptop sends a short "I'm alive" message (the heartbeat) that also reports how big the list is. If the laptop loses its permission to run (its lease), it freezes the VPS after 45 seconds. After 5 minutes Meshly restarts the VPS on another machine from the safe's copy. Each move raises a **lock number** (the generation number), and both the safe and the Piko tunnel refuse anything carrying an old number. The old laptop's unsent pages are kept for 7 days as a read-only copy the user can browse. The courier shares the home upload politely with the VPS's visitors and squeezes its bundles first: it sends only the last version of a page rewritten many times (coalescing), skips pages the safe already has (dedup), and compresses the rest with zstd.

This review asks three questions. Is that design good? Does anything better exist? And what should the final version look like?

## What the chosen design gets right, and where it is thin

The design's biggest strength is that the internet is never in the VPS's way. Reads and writes go to the local SSD. Keeping the disk only in the safe would allow only about 12-50 disk requests a second over a home link, against about 12,000 on a local SSD (estimate from the earlier research). Making every save wait for the safe would cap a database at about 15-20 saves a second to the UAE and about 3 to Sydney (estimate). The second strength is that the safe's copy is always usable, because it only accepts complete bundles. LSVD showed that this "numbered batches, stop at the first gap" rule keeps the remote disk valid ([LSVD paper](https://www.ugurkaynar.com/publications/lsvd-eurosys22.pdf)). The third strength is that everything flows outward from the laptop. That works behind home routers and the shared addresses many Pakistani internet companies use (carrier-grade NAT). Flux and TensorDock, by contrast, require providers to have public or fixed IP addresses ([Flux docs](https://docs.runonflux.com/fluxnodes/legacy-fluxnode/step-by-step-guide/step-2-choose-your-hosting-setup/); [TensorDock](https://marketplace.tensordock.com/host.html)). The fourth strength is that the safe is the only judge of who owns a disk. Flux, the one platform that keeps app data alive across operators' machines, needs a careful election among peers. Its own notes say the worst outcome is "two primaries, or a primary running on an empty disk" ([RunOnFlux](https://runonflux.com/one-live-one-standing-by/)). Meshly avoids peer elections entirely.

The thin spots are mostly about things the design does not yet say. The table sums them up.

| Part of the design | What is good about it | What is weak or missing | Verdict |
|---|---|---|---|
| Notebook on the laptop, served by a Go program through NBD | Full local SSD speed; works on the stock WSL2 kernel, where NBD is present | If the Go program crashes, the disk hangs. User-space overhead has not been measured | Keep. Make the program fail-stop and measure it |
| Ordered list, bundles cut at flushes | The safe's copy is always a clean "power cut" copy | Replit's chaos tests corrupted a filesystem "within seconds" until they changed when a state counts as safe ([Replit](https://frontier.replit.com/replit-storage-the-next-generation/)). Cutting at flushes follows the Linux rules but is unproven in practice | Keep. Prove it with brutal kill-the-machine tests first |
| Safe applies only complete bundles; acked bundles are removed | Bounded loss; the list stays small | The design does not say where the safe keeps its data. One cloud disk (EBS gp3) is rated only 99.8-99.9% durable per year ([AWS](https://docs.aws.amazon.com/prescriptive-guidance/latest/sql-server-ec2-ha-dr/ebs-storage-types.html)). If the safe acks before data is truly durable and then dies, the laptop has already thrown the pages away | **Change:** S3 becomes the real record, and the safe gives two receipts |
| Upload to central storage | Uploads into AWS are free ([AWS](https://aws.amazon.com/ec2/pricing/on-demand/)) | Writing one storage object per VPS every second would cost about $14,000 a month at 1,000 VPSs (estimate from AWS prices) | **Change:** the safe gathers all VPSs' bundles into one object every 1-2 s |
| Cap of min(8 GiB, 10% free SSD) plus a time limit | Protects the volunteer's own disk, which PostgreSQL's "unlimited" default has failed to do in real outages ([PostgreSQL docs](https://www.postgresql.org/docs/18/runtime-config-replication.html)) | 8 GiB takes about 3.8 hours to send at 5 Mbps and about 38 minutes at 30 Mbps (estimate). Size alone allows hours of loss | **Change:** make "time to empty the list" the main limit; keep 8 GiB only as a disk-safety backstop |
| Throttle near the ceiling, then the yes/no boxes, then a draft copy at the safe | Graceful; the same pattern as DRBD and Zerto ([DRBD guide](https://linbit.com/drbd-user-guide/drbd-guide-9_0-en/)) | The boxes should be kept up to date all the time, not only switched on at the ceiling, or a crash forces a slow full compare | **Change:** keep the boxes always on and saved to disk |
| Heartbeat carries backlog numbers | Catches the "slow but alive" failure that ordinary health checks miss ([Gray Failure](https://www.microsoft.com/en-us/research/wp-content/uploads/2017/06/paper-1.pdf)) | None, as long as the safe also measures lag on its own | Keep |
| Freeze after 45 s, restart elsewhere after 5 min | Matches Kubernetes-style patience ([Kubernetes](https://kubernetes.io/docs/concepts/architecture/nodes/)) | The new machine may sit in the same city, on the same internet company and in the same power-cut area, so it is likely to fail at the same moment (inference) | **Change:** choose restart targets on a different network and power area |
| Lock numbers at the safe and at Piko | The real protection against two live copies ([Kleppmann](https://martin.kleppmann.com/2016/02/08/how-to-do-distributed-locking.html)) | Not yet applied to the SSH gateway or the disk-key release | **Extend** to every door |
| Old laptop's pages kept 7 days, read-only | Honest; nobody merges divergent disks safely | None | Keep |
| Polite upload sharing, coalescing, dedup, zstd | Large savings for free | **Conflicts with encryption.** Encrypted data does not compress or dedup | **Change:** encrypt after compressing, inside the Go program (see below) |
| Security | Firecracker's jailer isolates the VPS from the host ([Firecracker](https://github.com/firecracker-microvm/firecracker/blob/main/docs/design.md)) | The provider is root on the laptop and can read the notebook file. The courier is the provider's own program, so a "complete bundle" check alone does not stop a provider from forging bundles | **Add:** encryption, chained bundles and spot checks |

Two lessons from failures elsewhere belong with this table. Akash providers deleted live customer workloads after brief errors made them believe they had none ([Akash #17](https://github.com/akash-network/support/issues/17)). A Flux node deleted a standby container and then reported "running" for 13 hours ([Flux releases](https://github.com/RunOnFlux/flux/releases/)). Meshly's control loop must never delete a disk, a draft or an orphan copy because it got an "I don't know" answer. Flux's rule is a good motto: "'I don't know' is never treated as 'no'" ([RunOnFlux](https://runonflux.com/one-live-one-standing-by/)).

## Does anything in the world beat this? Nothing does, but several ideas improve parts of it

We looked at peer-to-peer storage, coded storage, ready-made open-source engines, hypervisor features, secure-hardware chips and every decentralised compute platform we could find. The verdicts follow.

| Alternative | What it is, in plain words | Verdict | Why |
|---|---|---|---|
| Copy the list to 1-3 other volunteers' laptops instead of a safe | Friends keep copies of your notebook | **No** | Each copy costs another full share of the home upload. At realistic volunteer uptime (BOINC hosts are on about 81% of the time; one peer-to-peer network's median host was online only 30% of the time), 99.9% availability needs about 5 copies at 80% uptime and 10 at 50% (estimate from the availability formula) ([Anderson & Fedak](https://arxiv.org/pdf/cs/0602061); [Bhagwan et al.](https://www.sysnet.ucsd.edu/projects/recall/papers/iptps.pdf)) |
| Split the disk into coded pieces across many volunteers (Storj, Sia, Tahoe-LAFS style) | Tear each page into 80 scraps, any 29 of which can rebuild it | **No, for the live disk** | Storj's own staff say this costs "a 2.68x upload multiplier" from the client ([rclone forum](https://forum.rclone.org/t/need-clarification-on-the-storj-native-backend-and-s3-gateway/31709)). Even inside data centres, coded block storage "perform[s] much worse" ([Canonical](https://canonical.com/ceph/docs/latest/snap/explanation/canonical-ceph-reference-architecture/replication-vs-erasure-coding/)). We found no system that runs a live VM disk this way |
| Coded storage *behind* the safe | The safe's own storage provider does the scrap-spreading | **Yes, already included** | S3 and similar services do this for you at 1x upload cost |
| A "warm standby" volunteer that receives already-saved bundles from the safe | A second house that keeps an almost-current copy so a restart takes minutes | **Later, as a paid extra** | It speeds up restarts without spending the first laptop's upload. It must never count as the real copy ([Wuala study](https://www.eurecom.fr/en/publication/3772): peers survived only as caches, then were dropped) |
| Keep the disk only in central storage and serve it over the internet (ZeroFS style) | Phone the safe for every word | **No, on laptops** | ZeroFS confirms a save only "after data is durable" in object storage ([ZeroFS](https://github.com/Barre/ZeroFS)). Over a 50-310 ms link, that is the "phone the safe for every line" failure |
| Wait for the safe on every write (DRBD protocol C, Ceph, Longhorn) | Read every line out before writing the next | **No** | "The latency of a write is currently always determined by the slowest replica" ([Longhorn](https://github.com/longhorn/longhorn/issues/13776)) |
| Photograph the disk every 30-60 s and ship only the changes (snapshot shipping, QEMU incremental backup) | A courier who photocopies changed pages now and then | **Yes, as the first step** | It is simpler, always consistent, and loses minutes instead of seconds. It is the same machinery as the yes/no boxes mode, so nothing is wasted ([QEMU bitmaps](https://www.qemu.org/docs/master/interop/bitmaps.html)) |
| Let the hypervisor mirror the disk (QEMU drive-mirror) | A built-in photocopier | **No, except as a fallback** | Its safe mode copies "synchronously" and its background mode is not crash-consistent until it finishes ([QEMU](https://www.qemu.org/docs/master/interop/qemu-storage-daemon-qmp-ref.html)) |
| Adopt an open-source engine (ZeroFS, GlideFS, Viperblock, epochnbd) | Buy a ready-made courier | **No; borrow parts** | They are AGPL-licensed Rust or Go, or days old. None ships an ordered, fenced list over a slow uplink ([GlideFS](https://github.com/beyondoss/glidefs); [Viperblock](https://github.com/mulgadc/viperblock/); [epochnbd](https://github.com/c789a123/epochnbd)) |
| Secure-hardware chips that hide the VPS from the provider (AMD SEV-SNP, Intel TDX) | A sealed glass box the house owner cannot open | **Not on laptops; maybe later on Meshly-owned servers** | Only server CPUs have them, SGX was removed from client CPUs from the 11th generation, and cheap memory-bus devices break them for anyone with physical access ([Intel](https://www.intel.com/content/www/us/en/support/articles/000089271.html); [TEE.fail](https://thehackernews.com/2025/10/new-teefail-side-channel-attack.html)) |
| Database-level copying (PostgreSQL streaming, Litestream) | Copy only the shop's ledger, not the whole notebook | **Yes, as a premium add-on** | It loses less and uses less upload, but only works for databases Meshly manages |
| Hold every outside reply until its writes are saved (Cloudflare's "output gate") | Do not tell a customer "order placed" until the safe has the page | **Optional strict mode only** | It works for small objects. For a whole VM it adds delay ([Cloudflare interview](https://www.youtube.com/watch?v=C5-741uQPVU)) |
| Give up on laptops for stateful VPSs and use data centres | What Spheron and Hivenet did | **No, but borrow the idea** | Spheron now says "all infrastructure comes from Tier 2/3/4 compliant facilities (not consumer hardware)" ([Spheron](https://www.spheron.network/llms-full.txt)). Meshly can keep a small pool of org or Meshly servers near the safe as fast restart targets |

The overall verdict is clear. **No published system beats the chosen design for this setting, and no platform runs this exact design for full VMs on home machines either.** So there is no proven precedent, but also no evidence that the approach is wrong ([decentralised platform survey, Akash docs](https://akash.network/docs/learn/core-concepts/persistent-storage/); [TensorDock FAQ](https://console.tensordock.com/faq); [Salad docs](https://docs.salad.com/container-engine/explanation/core-concepts/overview)). Akash says it outright: "Akash persistent storage is provider-local. If you close your deployment or switch providers, you lose your data." TensorDock's FAQ asks "Is there any redundancy?" and answers "No." Meshly's design is ahead of the field on this exact problem. The improvements below come from borrowing the field's best pieces: Fly.io's "index only after data", SlateDB's fencing, Flux's cautious elections, Storj's spot checks and Akash's grace window.

## The improved design: the same courier, a stronger safe, a locked notebook

### The whole picture in one diagram

```
 VOLUNTEER'S LAPTOP (home NAT, 5-30 Mbps up)                REGIONAL SAFE (AWS UAE or Mumbai)
 ┌────────────────────────────────────────────┐              ┌──────────────────────────────────────┐
 │ microVM (the VPS)                          │              │ Front door (EC2, local NVMe)         │
 │   └ disk = /dev/nbdX                       │   bundles,   │  1 checks lock number + bundle chain │
 │ meshly-blk (Go)                            │  lock number │  2 writes to local disk  → receipt 1 │
 │   ├ notebook file (encrypted at rest)      │ ───────────► │  3 every 1-2 s: ONE object for ALL   │
 │   ├ ordered list (encrypted, capped        │  (outbound   │    VPSs → S3 Standard   → receipt 2  │
 │   │   by time-to-empty, 8 GiB backstop)    │   only)      │  4 applies complete bundles only;    │
 │   ├ yes/no boxes (always on, saved)        │ ◄─────────── │    drafts for catch-up               │
 │   └ courier: coalesce → zstd → encrypt →   │  receipts,   │  5 index written only after data     │
 │       polite pacer → hub                   │  lease       │ Postgres: lock number (CAS), leases  │
 │ heartbeat: list age, size, time-to-empty   │              │ Key service: gives disk key only to  │
 │ freeze at 45 s without lease               │              │   the current lock number            │
 │ outbound guardrails: port 25 blocked,      │              └──────────────┬───────────────────────┘
 │   home network blocked, rate limits        │                             │ daily, compacted
 └───────────────┬────────────────────────────┘                             ▼
                 │ visitors, SSH (through Piko, outbound only)  ┌──────────────────────────────────┐
                 ▼                                              │ Second safe: Backblaze B2 or R2, │
   Piko edge + SSH gateway: refuse old lock numbers             │ locked against deletion,         │
                                                                │ separate account                 │
                                                                └──────────────────────────────────┘
 Restart elsewhere: pick a machine on a DIFFERENT internet company and power area → base image
 already cached → fetch the index → fetch this VPS's own pieces on demand → cold boot.
```

### Make the safe truly safe: S3 is the real record, and the safe gives two receipts

The design says "the hub", but a hub is only as safe as what it stores data on. An ordinary Amazon cloud disk (EBS gp3) is rated at 99.8-99.9% durability per year ([AWS](https://docs.aws.amazon.com/prescriptive-guidance/latest/sql-server-ec2-ha-dr/ebs-storage-types.html)). That is fine for a cache and not fine for "the" copy of every customer's disk. Amazon S3 Standard is "designed to exceed 99.999999999% (11 nines)" durability and keeps data in at least three separate data-centre buildings (availability zones) by default ([AWS S3](https://aws.amazon.com/s3/storage-classes/)). So the improved safe is a **front door, not a vault**. It is a server with a fast local disk that receives bundles, checks them, and every 1-2 seconds bundles *all* VPSs' bundles together into one stored object in S3, in the same region (proposal).

Bundling everything together matters for money. S3 charges per write request: $0.0055 per 1,000 in the UAE ([AWS Price List, S3 me-central-1](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonS3/current/me-central-1/index.json)). If each of 1,000 VPSs wrote its own object every second, the fees would be about **$14,000 a month**. One shared object every second costs about **$14 a month for the whole fleet** (estimate). Litestream's documentation shows the same trap for a single database ([Litestream](https://litestream.io/reference/config/)).

The second fix is **two receipts** (proposal). Receipt 1 says "your bundle is on the safe's local disk". Receipt 2 says "your bundle is in S3". The laptop only throws pages off its list after receipt 2. This costs nothing visible: the list holds pages for 1-2 seconds longer. In return, if the front-door server dies, nothing the laptop deleted is lost. A new front door rebuilds from S3. For customers in "safe save" mode, where each save waits for the safe, receipt 1 is enough to answer, because the window between receipt 1 and receipt 2 is only seconds.

The third fix comes from Fly.io's hard lesson. Its first storage recorded a piece in its index *before* uploading the piece. A machine killed in between left an index pointing at nothing ([Fly.io](https://fly.io/blog/sprites-block-device/)). The safe must **write the index (the manifest) only after every piece it names is stored**. E2B's code has the same rule: "storage cannot get a header without a body" ([E2B PR #3320](https://github.com/e2b-dev/infra/pull/3320)).

Finally, the safe needs protection against its own operators' mistakes, hackers and ransomware. Turn on S3 versioning and Object Lock in "Compliance" mode, which blocks deletes "even for the root account" (secondary sources: [Cloudian](https://cloudian.com/blog/s3-object-lock-protecting-data-for-ransomware-threats-and-compliance.md)). Object Lock has to be chosen when the bucket is created, so it belongs in the first build. Also keep a **daily compacted copy in a second company** (Backblaze B2 with Object Lock, or Cloudflare R2), under separate credentials. Note that R2's locks can be removed by anyone holding a token that can edit the bucket's settings ([Cloudflare R2](https://developers.cloudflare.com/r2/buckets/bucket-locks/)), so that token must stay offline. The second copy should be daily, not continuous, because every byte copied out of AWS costs about $0.11/GB.

Where should the safe be? The team's own test from Lahore measured about 49-72 ms to AWS in the UAE and 75-92 ms to Mumbai, against about 310 ms to the current Sydney server (one laptop, one day). General-purpose servers in Mumbai cost about 40-45% less than in the UAE, while storage and outbound-transfer prices are nearly identical ([AWS Price List, EC2](https://b0.p.awsstatic.com/pricing/2.0/meteredUnitMaps/ec2/USD/current/ec2-ondemand-without-sec-sel/Middle%20East%20(UAE)/Linux/index.json)). **Recommendation:** measure from several Pakistani internet companies (PTCL, Nayatel, StormFiber, Jazz/Zong). If Mumbai is within about 20 ms of the UAE, choose Mumbai. Otherwise choose the UAE. Keep the S3 bucket in the same region as the front door either way (proposal).

### Lock the notebook pages: encryption, tamper checks, and what they cannot do

Today the notebook file on the volunteer's laptop is readable by the volunteer, by anyone who steals the laptop, and by anyone who breaks into the safe. Encryption fixes all three of those. It cannot fix a skilled provider reading the VPS's memory while it runs. No consumer CPU in 2026 has the hardware needed to hide a running VM from its owner. AMD's SEV-SNP needs an EPYC 7003 or newer server chip ([Proxmox](https://lists.proxmox.com/pipermail/pve-devel/2025-April/069945.html)). Intel's TDX is Xeon-only ([Intel](https://cc-enabling.trustedservices.intel.com/intel-tdx-enabling-guide/03/hardware_selection/)). Even on servers, a memory-bus device costing under $1,000 breaks both, and AMD and Intel treat physical attacks as out of scope ([TEE.fail](https://thehackernews.com/2025/10/new-teefail-side-channel-attack.html); [Battering RAM](https://thehackernews.com/2025/10/50-battering-ram-attack-breaks-intel.html)). Firecracker does not support these chips at all ([Firecracker #2332](https://github.qingwei-s.workers.dev/firecracker-microvm/firecracker/issues/2332)).

Encryption creates a real conflict with the courier's savings. The security research suggests encrypting *inside* the VPS (Linux's LUKS/dm-crypt). But encrypted data looks random, so zstd cannot shrink it, and pages can no longer be matched against the shared Ubuntu starting image. Every encrypted VPS then costs its full written size in upload and at the safe. **Our recommendation (proposal, inference):** do the encryption in Meshly's own Go program, *after* coalescing and compressing. The notebook file and the list on the laptop's SSD are encrypted. The bundles the safe stores are encrypted. The key is never written to the laptop's disk. The safe's key service hands the key over at start-up, and only to a VPS holding the current lock number. That adds one more door the old laptop cannot open. The courier keeps its zstd and its "same as the base image" notes, because it compares pages before encrypting them. This protects against a stolen or resold laptop, a volunteer idly browsing files, leftovers on an old laptop after a move, and a breach of S3. It does not protect against a provider who deliberately dumps memory. That is equally true of encryption inside the VPS, because the VPS's memory also sits on the provider's machine. Users who want keys that even Meshly never holds can still switch on LUKS inside their own VPS. They will lose compression, and we should tell them so.

Encryption also helps the volunteers. A provider who holds only scrambled data cannot be accused of having seen it, which is a selling point when recruiting volunteers (inference from the security notes).

Tamper checks are the other half. The courier is the provider's own program, so the safe's "complete bundles only" rule stops network accidents but not a dishonest provider. Three cheap checks close most of the gap (proposal). First, every bundle carries a sequence number and a fingerprint (hash) of the previous bundle, forming a chain. The safe refuses gaps, repeats and reorderings, so nobody can roll the safe's copy back by resending old bundles. Second, now and then the safe asks the laptop for fingerprints of a few random pages and compares them with its own copy at the same point. Storj audits its storage volunteers the same way and disqualifies nodes that fail more than about 4% of audits ([Storj](https://storj.dev/node/faq/why-is-my-node-disqualified)). This mostly catches silently failing cheap SSDs. Third, a restart elsewhere always starts from the safe's copy, never from a provider's local copy. With that rule, a dishonest provider can at worst damage the current session, within the data-loss window. It can never alter saved history (inference from the security notes).

### Outbound traffic: whose internet address does the world see?

The research notes disagree here, and this is a real business decision. Visitors reach a VPS through Meshly's Piko servers, so they never see the volunteer's home address. Traffic the VPS *sends out* to the internet, such as downloads, API calls or email, leaves from the volunteer's home internet address by default. If a VPS sends spam or scans other computers, complaints go to the volunteer's internet company, and the volunteer's address can end up on blocklists. The anti-abuse industry body M3AAWG warns that a few infected home machines can get "a provider's whole IP range" blocklisted ([M3AAWG](https://www.internetsociety.org/wp-content/uploads/2018/01/MAAWG-Managing-Port-25-for-Residential-or-Dynamic-IP-Space-Benefits-of-Adoption-and-Risks-of-Inaction-0511.pdf)).

The security notes recommend sending all VPS outbound traffic through a Meshly "exit" server, over an encrypted tunnel (WireGuard). That protects the volunteer, gives users a fixed address that survives moves, and sends abuse complaints to Meshly. The cost notes show what that does to the bill if the exit runs on AWS. AWS charges about **$0.11 per GB** for traffic leaving it ([AWS Price List, data transfer](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AWSDataTransfer/current/me-central-1/index.json)). An exit pays that on both legs: the VPS's request leaves AWS for the internet, and the downloaded reply enters AWS free and then leaves AWS again on its way to the laptop. At 1,000 VPSs each using 50 GB a month, that is about **$4,600 a month**. A single 10 GB software update costs about $1.10 (estimate). Every outbound connection would also gain the 50-90 ms trip to the UAE. And the volunteer's upload is used either way.

| Option | Protects the volunteer's address | Cost at 1,000 VPSs × 50 GB/month | Extra delay | Verdict |
|---|---|---|---|---|
| A. Direct from the volunteer's address, no rules | No | $0 | None | Unacceptable |
| B. Direct, with guardrails: email port 25 blocked, the volunteer's home network blocked, per-VPS speed and connection limits, scan detection | Partly: stops the worst abuse | About $0 plus engineering | None | **Default** |
| C. Everything through an AWS exit | Yes | About $4,600 (estimate) | +50-90 ms | Too expensive as a default |
| D. An exit on a flat-rate bandwidth host, used only by some VPSs | Yes, for those VPSs | One Karachi listing offers 1 TB for about $21 a month ([LightNode](https://go.lightnode.com/pakistan-vds), secondary), so about $1,000 if *every* VPS used it (estimate) | Small if the exit is in Pakistan | **For new accounts, flagged VPSs and a paid "clean address" plan** |

**Recommendation (proposal):** use option B for everyone from the first day. Golem's volunteer network goes further and allows outbound traffic only to an approved list of sites by default ([Golem](https://docs.golem.network/docs/providers/configuration/outbound)), and cloud companies such as DigitalOcean block outbound email by default. Use option D for three groups: new or unverified accounts on the free tier, any VPS the abuse monitor flags, and customers who pay for a fixed "clean" address. Also let each volunteer choose "only host VPSs that use the exit" as a setting, so a cautious volunteer can trade fewer customers for full address protection. Never run the exit on AWS. Revisit the choice once Meshly has real abuse-complaint numbers. None exist today for volunteer networks in Pakistan, and we found no research on volunteers' legal liability there.

### Smaller changes that matter

**Make time the main limit on the list (proposal).** A list of 8 GiB takes about 3.8 hours to send at 5 Mbps (estimate). The real question for a user is "how much work could I lose?", not "how many gigabytes are waiting?". So the list should be limited by *time to empty*: about 5 minutes in the balanced setting, as the earlier report suggested, with the user's own loss limit on top. The min(8 GiB, 10% of free SSD) ceiling stays as a backstop that protects the volunteer's disk. The 6-hour age trigger stays too.

**Keep the yes/no boxes always on and saved (proposal).** If the boxes record every change all the time, switching from the list to the boxes at the ceiling is instant. A crash then only needs the boxes, not a slow compare of every page's fingerprint. A 20 GB disk at 64 KiB per box needs about 40 KB of boxes (estimate).

**Restart on a different internet company and power area (proposal).** Volunteer machines in the same city are likely to fail together. Daily on-off patterns already link hosts' uptime ([Bhagwan et al.](https://www.sysnet.ucsd.edu/projects/recall/papers/iptps.pdf)), and Pakistani load-shedding plausibly does too (inference; no study found). Prefer a host that already has the base image, and keep a few Meshly or org servers near the safe for paying customers who want the fastest restart.

**Let the safe renew leases too (from the earlier report).** Then a control-plane outage does not freeze every VPS.

**A trust ladder for volunteers (proposal).** Vast.ai starts every machine at a 60% reliability score, and its hosts take "months" to earn verified status ([Vast](https://docs.vast.ai/guides/instances/choosing/find-and-rent); [Vast FAQ](https://cdn.vast.ai/faq/)). Meshly can do the same: new volunteers host free-tier or test VPSs until they build a record. Borrow Akash's grace window as well. A provider who wants to leave must give notice, and the VPS keeps running until it has moved ([Akash](https://akash.network/docs/developers/deployment/akash-sdl/advanced-features/)).

## The changes in order of importance

| # | Change | Why it matters | Rough size |
|---|---|---|---|
| 1 | S3 (same region) is the real record; the safe is a front door that writes one object for all VPSs every 1-2 s | Without it, one cloud-disk failure can lose the whole fleet's copy, and naive uploads can cost $14k a month | Medium |
| 2 | Two receipts; the laptop deletes pages only after "in S3" | Closes the gap where acked pages are lost with the front door | Small |
| 3 | Index only after data; never delete anything on "unknown" | The bugs that hurt Fly.io, Akash and Flux | Small, but needs discipline |
| 4 | Lock number checked at the safe, Piko, the SSH gateway and the key service | One old laptop must never serve, write or unlock anything | Small |
| 5 | Chaos-test harness before the fast path | Replit and Fly.io found corruption only by killing thousands of machines on purpose | Medium |
| 6 | Encrypt notebook, list and bundles in the Go program, after compression; key held by the safe | Protects against stolen laptops, curious volunteers and a breach of the safe, while keeping zstd. The disk format must be decided before the first customer | Medium |
| 7 | Outbound guardrails for everyone, plus an exit on a flat-rate host for risky, new and paying VPSs | Protects volunteers' home addresses without a $4,600 monthly bill | Small to medium |
| 8 | Time-to-empty as the main limit; 8 GiB as a backstop | Turns "gigabytes waiting" into "minutes you could lose" | Small |
| 9 | Yes/no boxes always on and saved | Instant switch at the ceiling; cheap crash recovery | Small |
| 10 | Chained bundles plus random page spot-checks | Stops rollback and catches failing SSDs and dishonest providers | Small |
| 11 | Restart targets on a different network and power area; base images pre-cached | Faster restarts that do not fail together | Medium |
| 12 | Daily locked copy at a second company; S3 Object Lock | Protects against account takeover and ransomware | Small |
| 13 | Trust ladder and leave-notice for volunteers | Fewer surprise losses from new or flaky hosts | Medium |
| 14 | Later: warm standby fed from the safe, managed PostgreSQL streaming, a confidential tier on Meshly-owned EPYC/Xeon servers | Premium tiers | Large |

## What a small Go team should build first

The single most useful idea from the earlier research still holds. **Build the "photograph every 30-60 seconds" version first, because it uses exactly the pieces the seconds-level version needs.** The yes/no boxes, the draft copy at the safe, the lock numbers, the S3 layout and the restart path are all shared. The ordered list then makes the window smaller without changing the rest. Effort figures below are judgment calls for two Go engineers (estimate). Earlier work put the core MVP at about 4-6 calendar months.

| Phase | What gets built | What users get | Rough time |
|---|---|---|---|
| 0. Measure and break things | Write-rate and flush-rate collector on test VPSs; network emulator runs at 5 Mbps / 300 ms / 1% loss; a chaos harness that kills machines, cuts links and sleeps laptops thousands of times and then checks that every safe copy mounts; round-trip measurements to the UAE and Mumbai from several internet companies | Nothing visible, but every later number becomes real | 2-3 weeks |
| 1. Safe, but minutes | `meshly-blk` NBD server (fork `go-nbd` or lift E2B's Apache-2.0 NBD code); local notebook plus always-on boxes; a checkpoint every 30-60 s shipped into a draft and promoted; front door with group commit to S3, index-after-data, two receipts, and lock numbers via a compare-and-swap in Postgres; Piko refuses old lock numbers; freeze at 45 s; restart from the safe after 5 min; encrypted at-rest format and key release; outbound guardrails; S3 bucket created with Object Lock | A VPS that survives its laptop dying, losing about a minute | About 2-2.5 months |
| 2. Seconds | Ordered list cut at flushes; coalescing, blank-page and discard notes, base-image dedup and zstd; heartbeat backlog metrics; time-to-empty limit with throttling; polite pacer | A loss window of a few seconds in normal conditions | About 1.5-2 months |
| 3. Harden for public volunteers | Orphan copies kept 7 days; user presets ("Protect my data", "Balanced", "Keep me fast"); full state machine; bundle chain and spot checks; daily copy to the second company; SSH gateway through Piko; exit server for flagged, new and paid VPSs; trust ladder | The public community launch | About 1.5-2 months |
| 4. Later | Warm standby fed from the safe; managed PostgreSQL streaming; confidential tier on owned servers | Premium tiers | As demand appears |

Reuse at the edges and build the core. No open-source project does ordered, fenced shipping over a slow uplink. Worth borrowing are E2B's NBD and upload code (Apache-2.0) ([E2B](https://github.com/e2b-dev/infra/blob/main/docs/ARCHITECTURE.md)), `go-nbd` (Apache-2.0, quiet since 2024) ([go-nbd](https://github.com/pojntfx/go-nbd)), SlateDB's fencing protocol as a design model ([SlateDB RFC-0030](https://slatedb.io/rfcs/0030-pluggable-wal/)), and the LSVD and epochnbd layouts as references.

## What it costs

| Item | 100 VPSs (2 TB) | 1,000 VPSs (20 TB) | Notes |
|---|---|---|---|
| Front-door server(s) | One m7gd.large: $96/month in the UAE, $52 in Mumbai | Two storage-optimised servers in different zones: about $300-400 | [AWS Price List, EC2](https://b0.p.awsstatic.com/pricing/2.0/meteredUnitMaps/ec2/USD/current/ec2-ondemand-without-sec-sel/Middle%20East%20(UAE)/Linux/index.json) |
| S3 storage for disks | About $50 | About $500 | $0.025/GB-month ([AWS Price List, S3](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonS3/current/me-central-1/index.json)) |
| S3 storage for recent lists (7 days) | About $10-40 | About $100-400 | Depends on writes per VPS (1-5 GB a day assumed) and compaction (estimate) |
| S3 write fees (one shared object every 1-2 s) | About $7-14 | About $15 | Versus about $14,000 at 1,000 VPSs if each VPS writes its own object every second (estimate) |
| Second locked copy (B2) | About $14 plus AWS outbound fees on daily changes | About $139 plus outbound fees | $6.95/TB ([Backblaze](https://www.backblaze.com/cloud-storage/pricing)) |
| Restores out of AWS | About $2.20 per 20 GB restore | About $220 if 10% of disks restore each month | $0 if served from R2 ([R2](https://developers.cloudflare.com/r2/pricing/)) |
| **Storage tier total** | **About $180-260/month in the UAE** | **About $1.3-1.8k/month, or $1.3-1.8 per VPS** | Estimate |
| Exit server, if *everything* went through AWS | About $550 | About $4,600 | Why we recommend against it |
| Engineering | 2 engineers for about 6 months to the public community launch | | Estimate |

Two warnings sit behind these numbers. First, encryption inside the VPS would remove compression and base-image dedup, pushing stored and uploaded bytes toward each VPS's full written size. Encrypting in the Go program after compression avoids most of that (inference). Second, decentralised VPS prices are low: Flux slots start at about $7 a month and Fluence advertises $2.54 ([Flux Hub](https://fluxhub.moltentech.us/hosting), third-party; [Fluence](https://fluence.ai/cpu-cloud), marketing). A storage tier costing $1.3-1.8 per VPS is a large share of a $5-7 price. Keeping the recent-list retention short and compacting it well matters more than the choice of storage company (inference).

## Promises Meshly can honestly make, and ones it cannot

Even data-centre providers promise little about single-server disks. Fly.io says that if the drive fails, "There's no way around that" ([Fly docs](https://docs.fly.io/volumes/overview)). Hetzner says "You as the customer are ultimately responsible for your data" ([Hetzner](https://docs.hetzner.com/storage/general/which-storage-is-right-for-me/)). Meshly can beat that bar honestly. The wording below is a proposal, and the numbers become promises only after phase 0 measurements.

| Meshly can promise | Meshly must not promise |
|---|---|
| "If the computer running your VPS dies, you lose at most the last few seconds of work in normal conditions. Your dashboard always shows exactly how many seconds are not yet in the safe, and we slow your disk rather than let that pass your chosen limit." | A percentage uptime guarantee on volunteer machines. Offer credits for downtime and data loss instead, as TensorDock does ([TensorDock](https://docs.tensordock.com/legal-information/downtime-compensation)) |
| "Your saved copy lives in storage designed for 11 nines of durability, with a second locked copy at another company every day." | "Zero data loss", except in the strict "safe save" mode, which is slower |
| "If the volunteer's computer goes offline, your VPS restarts elsewhere automatically after 5 minutes (you can choose 2 minutes or never). It restarts as if after a power cut; memory is not kept." Total time is roughly 7-10 minutes (estimate, to be measured) | Live migration without downtime |
| "Two copies of your VPS can never both be live." | |
| "Your disk is encrypted on the volunteer's computer and in our storage. Every change is checked before it reaches the safe, so a volunteer cannot quietly alter your saved data or history." | "The volunteer cannot see your data." While your VPS runs, the owner of that computer has technical access to its memory. Do not put secrets on community VPSs that you would not trust to a stranger with physical access. Use an org server for sensitive work |
| "If we had to move your VPS, we keep the old computer's unsent changes for 7 days as a read-only copy you can browse." | That those changes will be merged back automatically |
| "Your VPS's outbound email is blocked, and outbound traffic is limited to protect volunteers." | A fixed outbound address, unless the user buys the "clean address" plan |

## For engineers: the design in detail

This section assumes familiarity with Linux block devices and distributed systems. Every number is a starting proposal unless it is cited.

**Host data path.** There is one `meshly-blk` process per VPS. It serves NBD over a local Unix socket, and `/dev/nbdX` is handed to Firecracker or Cloud Hypervisor as virtio-blk. The device is attached through netlink with an internal socketpair, as GlideFS does ([GlideFS](https://github.com/beyondoss/glidefs)). Use E2B's timeouts as a starting point (I/O 90 s, dead connection 30 s). On-disk state per VPS: (a) a sparse overlay over a shared, read-only, content-addressed base image; (b) a persistent dirty bitmap at 64 KiB granularity covering everything since the hub's last *durable* sequence number, written before the write is acknowledged or recoverable through journal replay; (c) an append-only journal of `(seq, epoch, offset, len, kind=data|zero|discard, payload)`. The epoch advances on each `REQ_PREFLUSH`/FUA. If `meshly-blk` panics, it stops the VM. It never serves stale data (the Fly SBD fail-stop rule) ([Fly.io](https://fly.io/blog/sprites-block-device/)). Confirm that `go-nbd` handles `NBD_CMD_FLUSH`, FUA and TRIM before forking it, because it advertises only the "baseline protocol" ([go-nbd](https://github.com/pojntfx/go-nbd)). Avoid Firecracker's vhost-user-blk, which is a developer preview without snapshots and up to 24% slower page faults ([Firecracker](https://github.com/firecracker-microvm/firecracker/blob/main/docs/api_requests/block-vhost-user.md)).

**Encryption (proposal).** Use a per-VPS data key that is never persisted on the host. The agent fetches it at VM start over mutual TLS from the hub key service, which checks `(vps_id, generation, host_id, lease)` and refuses stale generations. The pipeline per epoch is: coalesce → base-image match and zero detection on plaintext → zstd → AEAD per bundle (XChaCha20-Poly1305 or AES-GCM with a counter-derived nonce, because random 96-bit GCM nonces are "problematic" at disk scale per [cryptsetup 2.0.2 notes](https://cdn.kernel.org/pub/linux/utils/cryptsetup/v2.0/v2.0.2-ReleaseNotes)) → journal. The local overlay is encrypted per 64 KiB extent with AES-XTS or AEAD, with tags stored in a sidecar. Benchmark the AES-NI cost on typical laptops; we have no source for it. Optional user-side LUKS inside the guest works because the guest kernel is Meshly's own build. dm-crypt and dm-integrity being missing from WSL2 does not matter there, but expect a dm-integrity journal double-write if AEAD is used ([dm-integrity](https://kernelsources.org/source/xref/linux/Documentation/admin-guide/device-mapper/dm-integrity.rst)).

**Bundle integrity.** Each bundle header carries `vps_id, generation, seq_first, seq_last, prev_bundle_hash, plaintext_hash_of_blocks, MAC(per-VPS key)`. The hub rejects a bundle unless `generation == current`, `seq_first == last_received+1` and `prev_bundle_hash` matches. Spot checks: every N hours, the hub picks k random extents at a sequence number S, asks the host for their hashes as of S (the host computes them from overlay plus journal), and compares them with its own copy. A mismatch moves the host to probation. This does not prove freshness within a sector against a colluding host. That would need a Merkle tree over the writable disk with the root held at the hub (research-grade, deferred).

**Hub ingest (proposal).**

| Parameter | Value |
|---|---|
| Transport | One long-lived TLS/TCP stream per host for the courier, separate from Piko and the heartbeat; CUBIC, never BBR; `TCP_NOTSENT_LOWAT` about 64-128 KB |
| Receipt 1 (`received`) | After the bundle is appended and fsync'd to the hub's local WAL (gp3 or instance NVMe) |
| Group commit | Every 1-2 s or 128 MiB, whichever comes first; one segment object containing all VPSs' bundles; segments of at least 4 MiB |
| Receipt 2 (`durable`) | After the segment PUT to S3 Standard (same region) succeeds; the host trims its journal only on `durable` |
| Strict ("safe save") mode | Guest FLUSH completes on `received` |
| Apply | Per-VPS, complete bundles only, in sequence order |
| Compaction | Segments → per-VPS chunks of 512 KiB-4 MiB plus a versioned manifest; the manifest is PUT only after its chunks are durable; superseded segments are deleted after the Object Lock period |
| Catch-up (bitmap mode) | Into a draft cloned from the last good manifest; atomic promotion at completion; the draft is discarded if the host dies |
| Fencing | Postgres row `(vps_id, generation, last_durable_seq)` updated by compare-and-swap; the same generation is checked by the hub, Piko, the SSH gateway and the key service; follow SlateDB's model of fencing by conditional create of the next log object ([SlateDB](https://slatedb.io/rfcs/0030-pluggable-wal/)) |
| Hub loss | A new instance replays from S3; RPO 0 for `durable` data; RTO is instance start plus metadata rebuild |
| Retention | Raw segments 7 days; compacted versions per plan; daily compacted copy to B2/R2 under separate credentials; S3 versioning plus Compliance-mode Object Lock (7-14 days) |

**Host limits and timers (changes from the earlier report in bold).**

| Item | Value |
|---|---|
| Primary backlog limit | **`drain_if_paused_s` ≤ preset budget (Balanced 300 s)**; throttle from 70% of budget; write token bucket at 0.8 × goodput |
| Disk-safety backstop | min(8 GiB, 10% of free SSD); host never below 15% free; at 100%, switch to bitmap mode |
| Age trigger | Oldest unacked > 6 h → bitmap mode |
| Bitmap | **Always on and persisted** (64 KiB; about 40 KB per 20 GB disk) |
| Lease | 60 s grants, renewed on each ~10 s long-poll, renewable at the control plane or the hub; freeze at last renewal + 45 s and on any resume-from-sleep signal |
| Auto-restart | 2 min / 5 min (default) / never |
| Restart target | **Different ASN and different city or grid area than the failed host**; prefer hosts with the base image cached; lazy fetch of per-VPS chunks, prioritised by a recorded boot trace, rate-limited |
| Orphans | Uploaded to an orphan namespace; read-only for 7 days |
| Mass-failure brake | Pause auto-moves if ≥ 50% of hosts in one ASN or city degrade within 10 min ([Kubernetes](https://kubernetes.io/docs/concepts/architecture/nodes/)) |

**Networking.** SSH: a Go gateway (`golang.org/x/crypto/ssh`) at `gw.<domain>`. It checks the user's key against org membership (the Members page already stores member keys) and dials the VPS's sshd through the Piko Go SDK, which supports TCP ([Piko](https://github.com/andydunstall/piko)). This mirrors sish's `ssh -J` pattern ([sish](https://github.com/antoniomika/sish)). Private networks between VPSs: Headscale/WireGuard with self-hosted DERP relays in the hub region or Pakistan. Direct NAT traversal succeeds ">90% in typical conditions", but CGNAT on both ends usually needs a relay ([Tailscale](https://tailscale.com/blog/nat-traversal-improvements-pt-1)), so relay traffic belongs on a flat-rate host, not AWS. Egress default: nftables in the host network namespace drops TCP 25, RFC1918, link-local and the provider's gateway, applies per-VPS new-connection-rate and bandwidth caps, and exports flow logs for scan and SYN-flood detection. The exit tier is WireGuard from the VM's tap device to an exit on a flat-rate host, with policy routing per VPS.

**Reuse ranking.** (1) E2B infra NBD, device pool and uploaders (Apache-2.0). (2) `go-nbd` (Apache-2.0). (3) epochnbd as a near-match reference (MIT; days old, AI-written, S3 stubbed). (4) SlateDB fencing as a design model. (5) The LSVD object layout. (6) mirendev/runtime's "accelerator mode" (Apache-2.0) as something to read. Do not adopt ZeroFS, GlideFS or Viperblock on hosts (AGPL, and remote-durable FLUSH semantics in ZeroFS's case) ([ZeroFS](https://github.com/Barre/ZeroFS)). Keep `qemu-storage-daemon` in reserve for bitmap-mode experiments.

**Tests that gate each promise.** (1) Chaos: at least 5,000 cycles of kill -9, link cut, laptop sleep and generation bump, with every hub manifest and orphan image passing fsck and a database consistency check (Fly.io used about 5,000 cycles over 400 machines). (2) A `tc netem` matrix covering 5/10/30 Mbps uplinks, 60/150/310 ms RTTs and 0-2% loss: measure visitor latency, loss window and drain time. (3) NBD plus encryption overhead on typical laptops (fio, plus pgbench with fsync). (4) Restart-time measurement end to end. (5) Fleet logging of write rates, flush rates, per-bundle reduction ratios and offline-episode durations, used to set the timers.

## What the research could not confirm

Several numbers this design depends on do not exist yet. Nobody has published how much a small VPS writes per hour, so list sizes, upload budgets and the log-retention cost at the hub are ranges. No platform publishes failover times for stateful workloads, so the 7-10 minute restart estimate is ours. No study measures uptime, churn or correlated failure (load-shedding, ISP outages) for home machines in Pakistan. The table in this report assumes independent failures, which is optimistic. CGNAT prevalence among Pakistani internet companies is unknown, and it drives relay costs. The cost of software encryption plus NBD on volunteer laptops was not benchmarked, and the Go-program encryption design is our own proposal; no source tested it. The AWS UAE price file had mismatched text and billed prices for outbound transfer, which should be checked in the AWS calculator. Backblaze's page was ambiguous on request fees. Wasabi's official page was not read. Alternative exit hosts (Hetzner, OVH, Pakistani data centres) were priced from a single secondary listing. No data exists on abuse-complaint rates for volunteer hosting, and there was no legal research on volunteer liability in Pakistan. AWS's own Object Lock page was not read; the "even root cannot delete" claim comes from secondary sources. No published system offers rollback-proof (freshness-protected) block storage on stock Linux. The effort estimates are judgment, not data. Finally, the round-trip times from Lahore come from one laptop on one day.

## Glossary

| Term | Plain meaning |
|---|---|
| Notebook (VPS disk) | The VPS's disk, stored on the volunteer's laptop |
| List (write log, journal) | The ordered list of changes waiting to be sent |
| Courier (uploader) | The Go program that carries the list to the safe |
| Safe (hub) | Meshly's central storage in a nearby city; now a front door plus S3 |
| Front door | The hub server that receives, checks and groups bundles before storing them |
| Bundle / batch | A group of changes the safe accepts all-or-nothing, ending at a "make sure this is saved" moment |
| Flush / fsync | A program's request: "make sure everything so far is truly saved" |
| Ack / receipt | The safe's "got it" reply; here there are two: "on our disk" and "in S3" |
| Yes/no boxes (dirty-block bitmap) | One box per disk page, ticked if the page changed and not yet sent |
| Draft copy | A scratch copy at the safe where catch-up happens before it replaces the good copy |
| Lock number (generation number, fencing token) | A counter raised on every move; anything carrying an old number is refused |
| Lease | Time-limited permission for a laptop to run a VPS |
| NBD (network block device) | A Linux feature that lets a normal program act as a disk; ours runs on the same machine |
| microVM | A small, fast-starting virtual machine (Firecracker, Cloud Hypervisor) |
| WSL2 | Windows' built-in Linux, running in a hidden virtual machine |
| S3 | Amazon's object storage service, designed to keep data extremely safely across several buildings |
| Object Lock | An S3 setting that stops anyone deleting stored data for a set period |
| Group commit | Saving many customers' changes together in one storage write to cut fees |
| Manifest (index) | The table saying which stored pieces make up a disk version |
| Durability / availability | Data never lost / data reachable right now |
| Nines | Shorthand for reliability: 99.9% is three nines, and 11 nines is 99.999999999% |
| AFR | Annual failure rate: the chance something fails in a year |
| RPO (data-loss window) | How much recent work can be lost if the laptop dies |
| RTO | How long until the VPS runs again after a failure |
| Coalescing | Sending only the last version of a page that changed many times |
| Dedup | Not sending pages the safe already has, such as unchanged Ubuntu files |
| zstd | A fast compression method |
| Encryption at rest | Data scrambled on disk, readable only with a key |
| AEAD | Encryption that also detects tampering |
| Hash / hash chain | A short fingerprint of data; a chain links each bundle's fingerprint to the previous one so gaps and replays show |
| Spot check (audit) | Asking the provider for fingerprints of random pages and comparing them with the safe's copy |
| TEE / confidential computing (SEV-SNP, TDX, SGX) | CPU features that hide a running VM from the machine's owner; server-only, and breakable with physical access |
| Erasure coding | Splitting data into many pieces so any subset can rebuild it |
| Peer replication | Keeping copies on other volunteers' machines |
| NAT / CGNAT | Home routers and internet companies sharing one public address among many users, so outsiders cannot connect in |
| Egress / exit node | Traffic leaving to the internet / a Meshly server that sends it out under Meshly's address |
| Port 25 | The standard port for sending email between servers; blocking it stops VPS spam |
| WireGuard / Headscale / DERP | An encrypted tunnel / a self-hosted coordinator for such tunnels / relay servers used when direct paths fail |
| Piko | Meshly's tunnel that brings visitors to VPSs behind home NAT |
| ASN | A number identifying an internet company's network |
| Load-shedding | Scheduled area-wide power cuts |
| AGPL | An open-source licence that can require sharing changes if you run modified code as a service |
| Chaos testing | Deliberately killing machines and cutting links thousands of times to find corruption bugs |

## Conclusion

This review changes where Meshly should worry. The courier, the part that felt hardest, is already the design the best teams converged on, and the market's track record says no clever peer-to-peer or coded alternative will beat it on home uplinks. The risk has moved to the boring parts: what the safe actually stores data on, when the laptop is allowed to forget a page, how many storage requests the safe makes, and whether one lock number is checked at *every* door, including the disk key. Those are cheap to get right on day one and very expensive to retrofit. The S3 bucket's Object Lock and the encrypted disk format, for example, cannot be changed later without rewriting every customer's disk.

The second shift is in what Meshly is selling. Platforms that hid the fragility of volunteer storage behind the word "persistent" earned angry users. Platforms that stated the risk plainly kept trust. Meshly can go one better: a live "seconds not yet safe" number on every VPS, an honest privacy statement, and a protected home address for every volunteer. That turns the main weakness of community hardware into a visible, bounded and priced promise, and it lets the product grow from "safe but minutes" to "safe within seconds" without ever having to take a promise back.
