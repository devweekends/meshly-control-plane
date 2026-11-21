# Peer replication and erasure coding across volunteer machines vs one central hub (for Meshly VPS disks)

Scope: can copying a VPS disk's write log to other volunteer laptops (replication), or spreading it in erasure-coded pieces across many volunteers, replace or add to shipping it to ONE regional hub (e.g. AWS UAE)? Meshly's numbers from the brief: home uplinks of 5-30 Mbps, 50-310 ms to central servers, providers on WSL2/Linux laptops and home servers. The earlier reports in `reports/` already cover the log/batch design, slow-link behaviour, fencing and freeze timers, so these notes do not repeat them.

Method note: some numbers below are my own arithmetic (binomial availability, link-time maths). They are marked **[calc]** and use only the inputs stated. Everything else has a citation.

---

## 1. How do volunteer and decentralised storage networks work and perform, and is any of them used as a live VM block device?

### Takeaway
Storj, Sia and Tahoe-LAFS all encrypt on the client, erasure-code into k-of-n pieces (about 2.7x to 3.3x expansion) and spread the pieces over many independent hosts. Each depends on a central or semi-central coordinator (Storj satellites, Sia contracts, the Tahoe introducer), and each is an object, file or backup store. I found no evidence that any of them is used as a live VM block device. Ceph does support erasure-coded block devices inside data centres, but its own vendors advise against using them for latency-sensitive block storage.

### Cited Findings
**Storj**
- Storj's concept docs describe k-of-n erasure coding where "only any k of them are required to recover the original block". They work examples (10/20, 20/40, a 4/8 toy network, a 30/80 scheme) and say each extra "9" of durability is 10x more durable. — [Storj docs: File redundancy](https://storj.dev/learn/concepts/file-redundancy)
- The same page has a repair example. For 18-of-36 coding, the repairer downloads eighteen 1 MB pieces and rebuilds twelve missing pieces, using at most 30 MB of traffic. Replacing the same loss under 9x replication would need 54 MB. — [Storj docs](https://storj.dev/learn/concepts/file-redundancy)
- At 10% churn, 9x replication gives six 9s of durability and 18-of-36 erasure coding gives seven. Reaching eleven 9s would take 17 replicas. At 25% churn, replication would need a "1,400% expansion factor". — [Storj docs](https://storj.dev/learn/concepts/file-redundancy)
- For a 30/80 scheme with a 9-month node MTTF, Storj says you would need to "repair 35% of your data every month" to hold 11 nines. This shows churn turning directly into repair bandwidth. — [Storj docs](https://storj.dev/learn/concepts/file-redundancy)
- Production parameters, as reported by the community and Storj staff on the forum (not in current official docs):
  - The long-standing setting is k=29 (pieces needed), o=80 (pieces kept after upload) and n=110 (upload connections attempted). The extra 30 connections exist to cut off slow nodes ("long-tail cancellation").
  - The repair threshold was later reported at 50-52 pieces.
  - A moderator said that at some point 29/65 was configured, about a 2.2x expansion.
  - Upload expansion is reported as "80/29 * 110/80", which gives a 2.76-3.79x range.
  — [Storj forum: Understanding Storj](https://forum.storj.io/t/understanding-storj/28862), [Storj forum: Future changes to RS numbers](https://forum.storj.io/t/future-changes-to-reed-solomon-numbers/9921), [Storj forum: File expansion overhead](https://forum.storj.io/t/file-expansion-overhead-much-higher-than-expected/14274). Caveat: these are forum posts and are partly dated.
- A Storj representative states that with the native client, "encryption and erasure coding occurs client side … and results in a 2.68x upload multiplier". The hosted Gateway MT (S3) does the erasure coding server-side, so only the raw bytes leave the client. — [rclone forum, Storj native vs S3 gateway](https://forum.rclone.org/t/need-clarification-on-the-storj-native-backend-and-s3-gateway/31709)

**Sia**
- renterd's default redundancy is MinShards 10, TotalShards 30 (10-of-30, a 3x expansion). It can be overridden per upload. — [renterd API Go docs](https://pkg.go.dev/go.sia.tech/renterd/api)
- The default needs 30 contracts (hosts), so small setups have to lower it. — [renterd Workshop](https://docs.sia.tech/legacy/renting/renterd/renterd-workshop)
- Sia's own docs now say renterd is "no longer the preferred option" and point to Sia Storage / indexd. — [Sia docs: Setting up renterd](https://docs.sia.tech/renting/setting-up-renterd)
- Historically, the older Sia renter cut redundancy from 6x to 4x once it could replace offline hosts, in order to speed up uploads. — [Sia GitLab MR 1528](https://gitlab.com/NebulousLabs/Sia/-/merge_requests/1528)

**Tahoe-LAFS**
- The defaults are k=3, servers_of_happiness=7, N=10. "N = 10 and k = 3 means there is a 3.3x expansion factor." — [Tahoe-LAFS architecture](https://tahoe-lafs.readthedocs.io/en/latest/architecture.html)
- Tahoe's docs note that uploads are slower than downloads on asymmetric connections because the encoded shares are larger than the original data. Smaller segments improve "alacrity" at the cost of overhead. — [Tahoe-LAFS architecture](https://tahoe-lafs.readthedocs.io/en/latest/architecture.html)

**Filecoin / IPFS**
- ProbeLab tracks Filecoin retrieval time-to-first-byte and time-to-last-byte at p50/p90/p95 for each storage provider. It warns that latency depends on the distance between probe and provider, and that the check tests retrievability, not latency. — [ProbeLab Filecoin retrieval methodology](https://probelab.io/filecoin/foc/methodology/retrievals/)
- In the peer-reviewed IPFS evaluation, gateway caching serves 76% of requests in under 250 ms, and IPFS retrieval is slower than direct HTTP. — [Trautwein et al. 2022, Design and Evaluation of IPFS](https://research.protocol.ai/publications/design-and-evaluation-of-ipfs-a-storage-layer-for-the-decentralized-web/trautwein2022.pdf)
- The BFT-DSN paper measures replica-Filecoin "get" latency growing linearly with file size. — [BFT-DSN, arXiv 2402.12889](https://arxiv.org/pdf/2402.12889)

**Ceph erasure coding (data-centre comparison)**
- RBD block images on an EC pool need `allow_ec_overwrites` (BlueStore OSDs only) and a separate replicated pool for metadata. — [OpenStack Glance spec: RBD EC pools](https://specs.openstack.org/openstack/glance-specs/specs/2026.1/approved/glance_store/rbd-erasure-coded-pools.html)
- Canonical's testing found that "erasure-coded pools perform much worse than replicated pools" on the same hardware. Canonical recommends replicated pools for performance- and latency-sensitive workloads. — [Canonical Ceph: Replication vs erasure coding](https://canonical.com/ceph/docs/latest/snap/explanation/canonical-ceph-reference-architecture/replication-vs-erasure-coding/)
- The Glance spec expects reads and writes on EC pools to be slower than on replicated pools because of the erasure-coding CPU overhead. — [OpenStack Glance spec](https://specs.openstack.org/openstack/glance-specs/specs/2026.1/approved/glance_store/rbd-erasure-coded-pools.html)

### Inferences
- Every production volunteer-storage network stores immutable or append-style objects with a coordinator (satellite, contract set or introducer) as the source of truth for metadata. None runs a mutable block device across volunteers. Meshly's design already turns the disk into an ordered stream of complete batches, so an erasure-coded store fits that stream (append-only objects). It does not fit the live disk image.
- If even data-centre Ceph is slow for block devices on EC pools, then per-write erasure coding across home laptops 50-300 ms apart would be far worse. Erasure coding belongs at most on the hub's at-rest layer or on whole batches, never on the guest write path.

### Gaps
- I found no published write or read throughput benchmarks for Storj, Sia or Tahoe from Pakistani home links. I also found no official current Storj RS numbers in the docs; production values come from the forum.
- I found no example of a VPS or VM using Storj, Sia, Tahoe or Filecoin as its live root disk.
- I did not retrieve primary Filecoin docs on proof-of-replication sealing time or retrieval SLAs, so no Filecoin latency number is given here beyond the ProbeLab methodology.

---

## 2. Durability and availability maths: with volunteer nodes online 50-90% of the time, how many copies or what code gives 99.9%+?

### Takeaway
Holding 99.9% availability from volunteer peers needs about 10 full replicas at 50% node uptime, 6 at 70%, 4-5 at 80% and 3 at 90%. Erasure codes need about 3x expansion with many pieces (10-of-30 or 29-of-80) and still need repair traffic. Measured volunteer uptime sits at the bad end: 30-80% online, several joins and leaves per day, and 20% daily turnover in classic P2P studies. A single peer copy therefore adds only modest availability, while a hub adds a lot.

### Cited Findings
- Replication formula: P(object unavailable) = (1 − a)^k, where a is host availability and k is the number of replicas. — [Blake & Rodrigues, HotOS 2003](https://www.usenix.org/legacy/events/hotos03/tech/full_papers/blake/blake.pdf)
- With 33,000 Gnutella hosts, 6 nines of availability needed a replication factor of about 120, or 15x expansion with erasure coding (b=15 fragments), an 8-fold saving. Even so, 1 TB of unique data needed about 75 Kbps of maintenance bandwidth per node. — [Blake & Rodrigues](https://www.usenix.org/legacy/events/hotos03/tech/full_papers/blake/blake.pdf)
- "Only 5,000 of the 33,000 Gnutella hosts were usually available." — [Blake & Rodrigues](https://www.usenix.org/legacy/events/hotos03/tech/full_papers/blake/blake.pdf)
- The most available 5% of hosts gave 40% of all service time, yet averaged only about 40% availability. Stricter admission control left 967 hosts at 99.5% availability. — [Blake & Rodrigues](https://www.usenix.org/legacy/events/hotos03/tech/full_papers/blake/blake.pdf)
- Using delayed response, coding and admission control together cuts maintenance bandwidth 1000-fold, to 30 Kbps per node per unique TB. — [Blake & Rodrigues](https://www.usenix.org/legacy/events/hotos03/tech/full_papers/blake/blake.pdf)
- The authors' conclusion: "when redundancy, data scale, and dynamics are all high, the needed cross-system bandwidth is unreasonable". The same service "could be provided by five reliable, dedicated PCs … 50 Mbps connections up 99% of the time". — [Blake & Rodrigues](https://www.usenix.org/legacy/events/hotos03/tech/full_papers/blake/blake.pdf)
- Bhagwan et al. on Overnet:
  - 50% of hosts had availability of 0.3 or less, even after correcting for IP aliasing. Probing by IP had suggested 0.07.
  - Each host joined and left 6.4 times a day on average.
  - More than 20% of hosts arrive and leave permanently every day.
  - Availability follows a diurnal pattern.
  - Host pairs are largely independent, with 80% of pairs within ±0.2 of each other.
  — [Bhagwan, Savage & Voelker, Understanding Availability, IPTPS 2003](https://www.sysnet.ucsd.edu/projects/recall/papers/iptps.pdf)
- The same paper shows that modelling at availability 0.07 instead of 0.3 gives five times the replica storage for 99% availability. — [Bhagwan et al.](https://www.sysnet.ucsd.edu/projects/recall/papers/iptps.pdf)
- BOINC volunteer hosts (a better match for "people who chose to donate a machine") had a mean on-fraction of 0.81, connected-fraction of 0.83 and active-fraction of 0.84. — [Anderson & Fedak 2006, arXiv cs/0602061](https://arxiv.org/pdf/cs/0602061)
- BOINC CPU availability had a mean of 62% and a median of 67%. Availability intervals had a mean of 20 h and a median of 8 h. — [Kondo, Andrzejak & Anderson, Grid 2008](https://aip.ifi.uni-heidelberg.de/fileadmin/papers/2008/Grid_2008_-_Kondo__Andrzejak__Anderson.pdf)
- In about 230,000 SETI@home host traces, only 34% of hosts showed independent, identically distributed (iid) availability. — [Javadi et al., MASCOTS 2009](https://staff.cdms.westernsydney.edu.au/~bjavadi/papers/javadi_mascots09.pdf)
- Storj disqualifies a node whose audit failure rate exceeds about 4% over time. Failures do not have to be consecutive. — [Storj: Why is my node disqualified](https://storj.dev/node/faq/why-is-my-node-disqualified)

**[calc] Probability that a block is readable (at least k of n holders online), assuming independent nodes with uptime a:**

| Scheme (expansion) | a=0.5 | a=0.6 | a=0.7 | a=0.8 | a=0.9 |
|---|---|---|---|---|---|
| 1 copy (1x) | 0.500 | 0.600 | 0.700 | 0.800 | 0.900 |
| 2 replicas (2x) | 0.750 | 0.840 | 0.910 | 0.960 | 0.990 |
| 3 replicas (3x) | 0.875 | 0.936 | 0.973 | 0.992 | 0.999 |
| 4 replicas (4x) | 0.938 | 0.974 | 0.992 | 0.998 | 0.9999 |
| 6 replicas (6x) | 0.984 | 0.996 | 0.9993 | 0.99994 | ~1 |
| 10 replicas (10x) | 0.9990 | 0.9999 | ~1 | ~1 | ~1 |
| Tahoe 3-of-10 (3.3x) | 0.945 | 0.988 | 0.998 | 0.99992 | ~1 |
| Sia 10-of-30 (3x) | 0.979 | 0.9991 | ~1 | ~1 | ~1 |
| Storj 29-of-65 (2.2x) | 0.839 | 0.996 | ~1 | ~1 | ~1 |
| Storj 29-of-80 (2.76x) | 0.995 | ~1 | ~1 | ~1 | ~1 |
| 4-of-8 (2x) | 0.637 | 0.826 | 0.942 | 0.990 | 0.9996 |

### Inferences
- At the 50-90% uptime Meshly expects, the minimum for 99.9% is 10 replicas at a=0.5, 6 at a=0.7, 5 at a=0.8 (0.9997; 4 gives only 0.998) and 3 at a=0.9 (0.999). [calc from table above]
- Wide codes (many pieces, about 3x) reach 3-4 nines at a≥0.6. Narrow codes do not: 4-of-8 at a=0.7 is only 0.94.
- Large k only pays off with dozens of distinct nodes per VPS, and each piece holder needs its own connection.
- Independence is the weak assumption. Bhagwan found that diurnal patterns already correlate hosts. In Pakistan, area-wide power cuts (load-shedding) and ISP outages would likely take down peers in the same city at the same time. This is my inference; I found no source measuring it.
- So a "nearby same-ISP/same-city peer" is the peer *most* likely to fail together with the primary.
- Durability (data never lost) differs from availability (data reachable now). A peer laptop that is offline for 8 hours still holds the data. For a VPS that must restart *now*, though, the availability figure is what counts.
- An authoritative hub plus one peer turns the question into "hub up OR peer up". The hub dominates that, and the peer mainly adds speed and a fallback copy. It does not add meaningful nines.
- Repair is the hidden cost. Overnet showed 20% of hosts leaving permanently each day, and Storj's own example repairs 35% of data per month at a 9-month MTTF. Every departed peer forces its whole share of every VPS disk to be re-sent over someone's home uplink. Blake & Rodrigues show this bandwidth, not disk space, is the binding limit.

### Gaps
- I found no published uptime or churn data for Storj storage nodes, and none for home machines in Pakistan or South Asia.
- I found no study of correlated failure from load-shedding or ISP outages in a P2P system. The independence assumption in the table is optimistic.

---

## 3. Bandwidth cost: is 2-3x upload expansion affordable on a 5-30 Mbps home uplink?

### Takeaway
No, not as the main path. Any expansion divides the provider's already scarce uplink. At 2.68x (Storj-style) a 5 Mbps line keeps only 1.87 Mbps for VPS writes. Visitors' traffic and repair traffic on top of that make it worse. The hub path is 1x. Expansion should happen inside the data centre (as Storj Gateway MT does), not on the laptop.

### Cited Findings
- Storj's native client "results in a 2.68x upload multiplier": "a 1gb upload will result in 2.68gb of data being uploaded". Gateway MT moves the erasure coding server-side, so only the raw data leaves the client. — [rclone forum (Storj staff)](https://forum.rclone.org/t/need-clarification-on-the-storj-native-backend-and-s3-gateway/31709)
- Storj staff on the forum advise native upload only "if you have enough compute and bandwidth" for the expansion. — [Storj forum: Upload/Download speeds](https://forum.storj.io/t/upload-download-speeds/16789)
- Forum users report effective upload traffic of up to about 3.5x the data size once long-tail connections are counted. — [Storj forum: uplink upload traffic is factor 3.5 larger](https://forum.storj.io/t/uplink-upload-traffic-is-factor-3-5-larger-than-data-amount/10412)
- Tahoe's docs say uploads are slower than downloads on asymmetric links because the encoded shares are larger than the data (3.3x by default). — [Tahoe-LAFS architecture](https://tahoe-lafs.readthedocs.io/en/latest/architecture.html)
- Blake & Rodrigues: maintenance should be kept below half of link capacity. At their 2003 parameters, cable modems were "just at the limit". — [Blake & Rodrigues](https://www.usenix.org/legacy/events/hotos03/tech/full_papers/blake/blake.pdf)

**[calc] Uplink left for VPS writes, and the most data that could be protected per day at 100% link use:**

| Uplink | 1x (hub) | 2x (2 peers) | 2.68x (Storj native) | 3x (Sia 10/30) | 3.33x (Tahoe 3/10) |
|---|---|---|---|---|---|
| 5 Mbps | 5.0 Mbps / 54 GB/day | 2.5 / 27 | 1.87 / 20 | 1.67 / 18 | 1.50 / 16 |
| 10 Mbps | 10 / 108 | 5 / 54 | 3.73 / 40 | 3.33 / 36 | 3.0 / 32 |
| 30 Mbps | 30 / 324 | 15 / 162 | 11.2 / 121 | 10 / 108 | 9.0 / 97 |

### Inferences
- Under the earlier reports' design the uplink is shared with visitors and the heartbeat, and batches are cut at guest flushes. Multiplying upload by 2-3x roughly doubles or triples how far behind the log falls during a write burst. It also roughly doubles or triples how long a migration catch-up takes.
- On a 5 Mbps line, a 2.68x scheme means a 1 GB write burst takes about 72 minutes to protect instead of about 27. [calc: 1 GB × 8 / 1.87 Mbps ≈ 4,280 s; at 5 Mbps ≈ 1,600 s]
- Repair traffic (re-creating pieces when a peer leaves) also lands on volunteers' home uplinks. With the hub, repair happens inside the data centre.
- Peer replication also costs the receiving peer's downlink and disk. The peer must later spend its own uplink on any restore, which is scarce for the same reason.
- An exception is a provider's own LAN or a second machine at the same home, where the copy costs no uplink at all. That is a "local mirror", not peer storage across the internet.

### Gaps
- I found no measurement of Storj or Sia upload throughput from 5-30 Mbps asymmetric links. I also found no figure for Pakistani ISP data caps or fair-use policies, which would add a money cost to 2-3x upload.

---

## 4. Hybrids: hub as authority plus a nearby peer as hot standby, or erasure coding behind the hub. Do real systems do this?

### Takeaway
Real systems that mixed peers with servers kept the server as the truth and treated peers as optional caches or extra backup destinations. Wuala did this and later dropped peers entirely. CrashPlan let users back up to a friend's computer and to its cloud in parallel. Storj Gateway MT puts the expansion server-side. The pattern that has survived is "client sends 1x to a central service, and the central service handles redundancy". Volunteer peers survive as an optional extra copy.

### Cited Findings
- From its 2008 launch, Wuala used data-centre servers as well as peers' resources. — [Wikipedia: Wuala](https://en.wikipedia.org/wiki/Wuala)
- A 2012 measurement study found Wuala had "evolved towards a pure client-server model: peer resources are no longer used". It found that peers had only ever been distributed caches off-loading the servers. Reasons given:
  - lower client resource use (important for mobile)
  - "a much simpler software architecture"
  - "a drastic reduction in the cost of data transfers originating at the data center"
  The findings are backed by an interview with a co-founder. — [Mager, Biersack & Michiardi, A measurement study of the Wuala on-line storage service (EURECOM)](https://www.eurecom.fr/en/publication/3772)
- Wuala discontinued its "trade storage" (donate disk for space) feature in 2011 and later shut down entirely. — [Wikipedia: Wuala](https://en.wikipedia.org/wiki/Wuala); [CIO Dive](https://ciodive.com/news/cloud-storage-provider-wuala-shutting-down/404201)
- CrashPlan let users back up to several destinations at once: locally, to its cloud, and to a friend's computer. Friend backups were encrypted before leaving the source. — [9to5Mac 2009](https://9to5mac.com/2009/10/22/crashplan-a-cross-platform-affordable-powerful-backup-solution/)
- CrashPlan Central was the consumer cloud destination from the now-retired CrashPlan for Home product. — [CrashPlan support](https://support.crashplan.com/hc/en-us/articles/39328632725773-What-s-the-difference-between-CrashPlan-Central-and-CrashPlan-PRO-Online)
- Storj Gateway MT accepts raw bytes over S3 and erasure-codes them on the gateway. This is a hub doing EC across volunteer nodes on the client's behalf. — [rclone forum (Storj staff)](https://forum.rclone.org/t/need-clarification-on-the-storj-native-backend-and-s3-gateway/31709)
- Blake & Rodrigues note that admission control or shifting load to stable hosts "converts the problem into a garden variety distributed systems problem -- building a larger storage from a small number of highly available collaborators". — [Blake & Rodrigues](https://www.usenix.org/legacy/events/hotos03/tech/full_papers/blake/blake.pdf)

### Inferences
- **Hub-authoritative plus one "warm peer" is workable as an optional add-on.** It must follow strict rules:
  - The peer receives the same complete batches only after the hub acknowledges them, or in parallel but marked unconfirmed.
  - The peer is never treated as authoritative.
  - Restart elsewhere always verifies the hub's last committed batch or sequence number and the generation or fencing token from the earlier reports.
  - The peer can then supply bulk bytes up to that point, with the hub filling the tail.
  - This mirrors Wuala's "peers as caches, servers as truth".
- Cost: +1x uplink on the provider for every write (table in Q3), on links the earlier reports already flag as the bottleneck.
- A cheaper variant needs no extra provider uplink: the hub or a regional relay pushes the committed image to a standby peer. This spends hub egress (money) and the peer's downlink instead of the primary's uplink.
- **Erasure coding behind the hub** (hub stores batches or snapshots in EC object storage, such as cloud S3, or Storj via Gateway MT) is a sound, standard choice for at-rest durability and cost. It is invisible to the provider and does not touch the write path.
- Using volunteer nodes for that at-rest layer is possible (Storj's model) but adds the satellite-style audit and repair machinery. It only makes economic sense at large scale.

### Gaps
- I found no production system that uses "nearby peer as hot standby for a live VM disk plus central store as truth". The closest analogues are backup products (CrashPlan) and Wuala's caching. Both handled files, not live block devices, and Wuala abandoned the peer part.

---

## 5. Restart speed: restoring a 10-50 GB disk from a nearby peer vs from a data-centre hub

### Takeaway
A full copy from one home peer is limited by that peer's uplink (5-30 Mbps). That means about 0.7-4.4 h for 10 GB and 3.7-22 h for 50 GB. A data-centre hub can usually saturate the new laptop's downlink. Low peer latency (5-20 ms) barely matters for bulk transfer. Erasure-coded restore from many peers adds their uplinks together and can match the hub, but only if enough peers are online and fast. For restart time the hub wins unless the peer sits on the same LAN.

### Cited Findings
- Tahoe-LAFS: downloads only need any k of N shares, and are faster than uploads on asymmetric links. — [Tahoe-LAFS architecture](https://tahoe-lafs.readthedocs.io/en/latest/architecture.html)
- Storj's repair and download path pulls k pieces from k different nodes in parallel (18 pieces for 18-of-36). Downloads are reported as 39 connections for 29 needed. — [Storj docs](https://storj.dev/learn/concepts/file-redundancy); [Storj forum: Understanding Storj](https://forum.storj.io/t/understanding-storj/28862)
- In BOINC, availability intervals have a median of 8 h (mean 20 h). A peer chosen for a long restore may go offline partway through. — [Kondo, Andrzejak & Anderson 2008](https://aip.ifi.uni-heidelberg.de/fileadmin/papers/2008/Grid_2008_-_Kondo__Andrzejak__Anderson.pdf)

**[calc] Time to transfer a whole disk at a given bottleneck rate (protocol overhead ignored):**

| Bottleneck | 10 GB | 50 GB |
|---|---|---|
| 5 Mbps (single peer uplink, low end) | 4.4 h | 22.2 h |
| 10 Mbps | 2.2 h | 11.1 h |
| 30 Mbps (single peer uplink, high end) | 0.74 h | 3.7 h |
| 50 Mbps (new laptop's downlink from hub) | 0.44 h | 2.2 h |
| 100 Mbps | 0.22 h | 1.1 h |
| 300 Mbps | 0.07 h | 0.37 h |

### Inferences
- With a single-peer replica, restore speed equals that peer's upload speed. In Meshly's 5-30 Mbps range this is 2-10x slower than pulling from a hub at the new laptop's full downlink.
- Latency (5-20 ms vs 50-310 ms) matters for lazy, on-demand block fetches when the VM boots before the full copy arrives. It does not matter for bulk transfer. A same-city peer therefore helps only a "boot now, fetch blocks on demand" scheme, where round-trip time dominates each cold read, and even then its uplink caps throughput.
- **Best restart path:** pick the new host first. Prefer a host that already holds a recent base image (the peer standby or a previous host) and fetch only the delta batches from the hub. Otherwise pull from the hub at full downlink, using lazy fetch if that is already in the design.
- A peer is a good *restart target* (it already has the bytes, so restart takes minutes). It is a poor *restore source* for a different laptop.
- EC restore from many peers only beats the hub when roughly 10+ fast peers are online at once. That runs into the availability numbers in Q2.

### Gaps
- I found no measured restore times for Storj, Sia or Tahoe over home links, and no download-speed distribution for Pakistani home broadband. The 50-300 Mbps downlink rows are illustrative bottlenecks, not measured Meshly values.

---

## 6. Trust: what stops a malicious peer from reading, dropping or corrupting data?

### Takeaway
All the mature systems encrypt on the client and verify integrity with hashes or Merkle trees. Storj and Sia also check that hosts still hold data: Storj with random audits and disqualification, Sia with storage contracts and proofs. Tahoe's basic checker trusts hosts and only a costly verifier actually checks. Any Meshly peer copy would need client-side encryption with per-VPS keys, per-batch hashes chained to a hub-signed sequence, and periodic spot checks. Even then a peer can still deny service by going offline or deleting data.

### Cited Findings
- Tahoe-LAFS encrypts files before segmenting and erasure coding. The key is part of the capability.
  - Integrity uses SHA-256 Merkle trees over the ciphertext and shares, so partial verification is possible.
  - Mutable files are checked with a digital signature.
  - Design goal: an attacker "may deny service but cannot violate confidentiality, integrity, or unforgeability".
  - The Checker "does nothing to try to verify that they aren't lying". Only the costly Verifier downloads and checks everything.
  - Sybil attacks (one party posing as many servers) create a hidden single point of failure.
  — [Tahoe-LAFS architecture](https://tahoe-lafs.readthedocs.io/en/latest/architecture.html)
- Storj runs random audits. Failing more than about 4% of audits over time leads to disqualification, after which the node's pieces are repaired elsewhere. — [Storj: Why is my node disqualified](https://storj.dev/node/faq/why-is-my-node-disqualified)
- Storj's docs note that a repair node in an untrusted environment needs added hashes, signatures and retries. — [Storj docs](https://storj.dev/learn/concepts/file-redundancy)
- Sia hosts store data under contracts: renterd forms 30 contracts by default to place 10-of-30 shards. — [renterd Workshop](https://docs.sia.tech/legacy/renting/renterd/renterd-workshop); [renterd API](https://pkg.go.dev/go.sia.tech/renterd/api)
- CrashPlan friend backups are encrypted before leaving the source computer, so the friend cannot read the files. — [9to5Mac 2009](https://9to5mac.com/2009/10/22/crashplan-a-cross-platform-affordable-powerful-backup-solution/)

### Inferences
- With full replication to one or two peers, each peer holds a complete encrypted copy of the disk. Confidentiality then rests entirely on key management. With erasure coding, no single peer holds enough to rebuild the disk even if the key leaked. That is a real advantage of EC, but it comes with the bandwidth cost in Q3.
- Meshly would need an audit, reputation and replacement loop like Storj's. That is significant engineering the hub-only design avoids, because the hub is trusted infrastructure.
- Meshly already trusts the *provider* laptop with the plaintext of a running VPS. Adding a peer copy (encrypted at rest with a key the peer never sees) widens the attack surface less than one might think. The main new risks are silent data loss and Sybil peers (one person running "independent" peers), not confidentiality.

### Gaps
- I did not fetch primary Sia docs on storage-proof frequency, or Storj whitepaper text on audit sampling rates. The numbers here are limited to Storj's 4% disqualification threshold and the protocol shapes.

---

## 7. Overall verdict: replicate to peers, erasure-code across volunteers, or keep one hub?

### Takeaway
Keep the single regional hub as the only authoritative copy and the default restore source. Do not erasure-code live VPS writes across volunteers, and do not make peers authoritative: that costs 2-3x scarce home uplink, needs 6-10 replicas or wide codes for 99.9% at realistic uptimes, and adds repair and audit machinery. Two complements are worth considering. First, erasure-coded or multi-AZ object storage *behind* the hub. Second, later, an optional warm standby peer used as a fast *restart target*, never as the truth.

### Cited Findings
- Bandwidth, not disk, limits P2P storage. "Five reliable, dedicated PCs" with good links match a 33,000-host Gnutella-scale system. — [Blake & Rodrigues](https://www.usenix.org/legacy/events/hotos03/tech/full_papers/blake/blake.pdf)
- Volunteer and P2P availability is about 0.3 median in Overnet, with 6.4 joins and leaves per host per day and 20% daily turnover — [Bhagwan et al.](https://www.sysnet.ucsd.edu/projects/recall/papers/iptps.pdf). It is about 0.6-0.8 in BOINC — [Anderson & Fedak](https://arxiv.org/pdf/cs/0602061); [Kondo et al.](https://aip.ifi.uni-heidelberg.de/fileadmin/papers/2008/Grid_2008_-_Kondo__Andrzejak__Anderson.pdf)
- Native client-side EC costs 2.68x upload. Storj's own hosted gateway exists to move that cost off the client. — [rclone forum (Storj staff)](https://forum.rclone.org/t/need-clarification-on-the-storj-native-backend-and-s3-gateway/31709)
- Wuala dropped peer storage for client-server, citing simplicity and cheaper data-centre transfer. — [EURECOM Wuala study](https://www.eurecom.fr/en/publication/3772)
- EC block devices are slow even inside data centres. — [Canonical Ceph](https://canonical.com/ceph/docs/latest/snap/explanation/canonical-ceph-reference-architecture/replication-vs-erasure-coding/)

### Inferences
**Scorecard**

| Option | Uplink cost per written byte | Availability for restart (a = peer uptime 0.5-0.9) | Restore of 50 GB | Engineering |
|---|---|---|---|---|
| Hub only (current) | 1x | Data-centre availability (not measured here) | ~1-2 h at 50-100 Mbps downlink [calc] | Lowest |
| Hub + 1 nearby peer (warm standby) | 2x | Hub OR peer, with peer failures likely correlated with the primary's | Minutes if restarted *on* the peer; 3.7-22 h if pulled *from* the peer [calc] | Medium (fencing, encryption, audits) |
| 2-3 peer replicas, no hub | 2-3x | 0.75-0.99 for 2 replicas and 0.875-0.999 for 3 [calc] (needs 6-10 replicas for 99.9% at a ≤ 0.7) | Limited by one peer's uplink | High, and below target |
| Volunteer EC (10/30, 29/80) from laptop | 2.7-3.3x plus repair | 3-4+ nines if a ≥ 0.6 and 30-80 distinct peers | Parallel; can match hub if many peers online | Very high (satellite, audits, repair) |
| Hub stores in EC or multi-AZ object storage | 1x (EC done server-side) | Hub-grade | Hub-grade | Low (buy it) |

- **Recommended order:**
  1. Ship the hub-only design as built.
  2. Back the hub with durable object storage (EC'd by the provider) for at-rest durability.
  3. Later, add an opt-in "standby peer" that receives already-committed batches **from the hub**, not from the primary's uplink. Prefer peers on a *different* ISP and power grid area, so restart can land on a host that already has most of the disk.
  4. Never let a peer's copy count as committed. The hub's sequence number and generation stay the truth (per the earlier fencing design).
- The "same ISP/city peer" idea mainly saves latency. Latency barely matters for bulk restore and matters only somewhat for lazy block fetch. It also raises correlated-failure risk from shared power or ISP outages, which is an inference without measured data.
- Revisit volunteer EC only if Meshly reaches hundreds of always-on, high-uptime home servers (not laptops) and hub egress or storage cost becomes the main expense. Even then it would follow the Storj Gateway MT shape: hub-side encoding, with volunteers as an at-rest tier.

### Gaps
- I found no data on Meshly providers' actual uptime distribution, on regional correlated outages, or on hub availability SLAs. Collecting provider uptime from heartbeats would let the table above be re-run with real values of a.
- I found no cost figures (hub storage and egress vs a volunteer storage payout) to set the scale at which volunteer EC would become worthwhile.
