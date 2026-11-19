# Hub reliability, cost, and VPS networking through home NAT

Research date: 2026-11-10. AWS prices below come from AWS's public Price List API files, downloaded on 2026-11-10. These are the machine-readable files behind the pricing pages:
- S3 me-central-1: https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonS3/current/me-central-1/index.json
- S3 ap-south-1: https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonS3/current/ap-south-1/index.json
- S3 us-east-1: https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonS3/current/us-east-1/index.json
- Data transfer: https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AWSDataTransfer/current/me-central-1/index.json and .../ap-south-1/index.json
- EC2 and EBS: https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonEC2/current/me-central-1/index.json and .../ap-south-1/index.json
- EC2 Linux on-demand instance maps: https://b0.p.awsstatic.com/pricing/2.0/meteredUnitMaps/ec2/USD/current/ec2-ondemand-without-sec-sel/Middle%20East%20(UAE)/Linux/index.json and .../Asia%20Pacific%20(Mumbai)/Linux/index.json

Below, these are cited as "[AWS Price List, region]". All dollar amounts are USD. Monthly figures assume 730 hours per month. Every calculation is marked "(calc)".

## 1. The hub as a single point of failure: storage options and their durability and availability

### Takeaway
Do not use a single EBS volume or a single instance's NVMe as the authoritative copy. gp3 is rated at only 99.8-99.9% durability per year (0.1-0.2% AFR), and instance-store NVMe is lost if the instance fails. Keep the hub's hot copy on local NVMe or gp3, and make S3 Standard the durable store. S3 Standard is designed for 11 nines and spans at least 3 AZs. Under this design, the hub acknowledges a bundle only once it is in S3, or once it is on EBS with S3 upload seconds behind. Then add a locked copy in a second provider (R2 or B2) to protect against account compromise and ransomware.

### Cited Findings
- **EBS io2 Block Express**: designed for 99.999% durability, with an AFR no higher than 0.001%, "a single volume failure per 100,000 running volumes over a one-year period". Failure means complete or partial loss of the volume. — [AWS EBS Provisioned IOPS docs](https://docs.aws.amazon.com/ebs/latest/userguide/provisioned-iops.html)
- **EBS gp3**: 99.8-99.9% durability, which is a 0.1-0.2% annual failure rate. — [AWS Prescriptive Guidance, EBS SSD storage types](https://docs.aws.amazon.com/prescriptive-guidance/latest/sql-server-ec2-ha-dr/ebs-storage-types.html). AWS says io2 Block Express has "100 times better durability than EBS gp3" — [AWS Storage Blog](https://aws.amazon.com/blogs/storage/running-i-o-intensive-workloads-on-postgresql-with-amazon-ebs-io2-block-express)
- **S3 Standard**: "designed to exceed 99.999999999% (11 nines) data durability" and "99.99% availability", with a 99.9% availability SLA. Data is stored across "a minimum of 3 Availability Zones by default." — [AWS S3 storage classes](https://aws.amazon.com/s3/storage-classes/)
- **S3 Express One Zone**: designed for 99.95% availability (99.9% SLA), with "consistent single-digit millisecond request latency", in a single AZ. One Zone classes are designed for 11 nines durability, but "data in a One Zone storage class may be lost" if an AZ is lost or damaged. — [AWS S3 storage classes](https://aws.amazon.com/s3/storage-classes/)
- **S3 One Zone-IA**: 99.5% availability design (99% SLA), single AZ. — [AWS S3 storage classes](https://aws.amazon.com/s3/storage-classes/)
- **S3 Object Lock**: Compliance mode blocks deletes of locked object versions "even for the root account". Governance mode can be bypassed by anyone with `s3:BypassGovernanceRetention`. Object Lock needs versioning and is normally enabled when the bucket is created. — [Cloudian on S3 Object Lock](https://cloudian.com/blog/s3-object-lock-protecting-data-for-ransomware-threats-and-compliance.md); [DoiT on Object Lock risks](https://www.doit.com/de/blog/the-risks-of-s3-object-lock-why-you-should-block-it-if-you-dont-need-it). These are secondary sources; AWS's own Object Lock page was not fetched.
- **Cloudflare R2 bucket locks**: these prevent "deletion and overwriting of objects" for a set age (e.g. `maxAgeSeconds` 604800 = 7 days), until a date, or indefinitely. Rules are scoped by prefix, with up to 1,000 rules per bucket. The strictest overlapping rule wins, and locks take precedence over lifecycle rules. A blocked write returns HTTP 409 `ObjectLockedByBucketPolicy`. **However, lock rules can be removed via dashboard, Wrangler or API by a token with bucket-config edit permission.** So R2 locks are closer to S3 Governance mode than to Compliance mode. — [Cloudflare R2 bucket locks](https://developers.cloudflare.com/r2/buckets/bucket-locks/)
- **Backblaze B2** supports Object Lock — [Backblaze docs: Enable and Manage Lock Features](https://www.backblaze.com/docs/cloud-storage-enable-and-manage-lock-features)
- **EBS snapshots** are stored at $0.055/GB-month in me-central-1 and $0.05/GB-month in ap-south-1. Snapshot archive costs $0.01375/GB-month in me-central-1 and $0.0125 in ap-south-1. Time-based snapshot copy costs $0.005-0.020/GB depending on the completion window (15 min = $0.020/GB; 960+ min = $0.005/GB). — [AWS Price List, EC2 me-central-1 / ap-south-1]
- **ZeroFS** is an existing "keep it in object storage, cache locally" block device. It serves S3-compatible storage as NFS, 9P or **NBD block devices**, on top of SlateDB, an LSM tree that writes to S3, with memory and local-disk caching to hide object-storage latency. It supports TRIM/discard. Its docs say NBD volumes can hold "VM boot disks". It also has a tunable WAL for fsync-heavy workloads. The project claims it compiles the Linux kernel in 16 s on a ZeroFS NBD + ZFS volume; this is a vendor claim. — [ZeroFS GitHub](https://github.com/Barre/ZeroFS); [docs.rs zerofs](https://docs.rs/zerofs); [Linuxiac](https://linuxiac.com/zerofs-turns-s3-buckets-into-linux-filesystems-and-block-devices/)

### Inferences
- **What the AFR numbers mean (calc).** With 1 hub on one gp3 volume, there is about a 0.1-0.2% chance per year of losing the whole authoritative fleet copy. That is acceptable for a cache and unacceptable for "the" copy. io2 cuts this to 0.001% but costs about $0.15/GB-month in me-central-1 (see Q2). S3 Standard's 11 nines is roughly seven orders of magnitude better than gp3.
- **Proposed tiering pattern**, the same idea as Neon's pageserver, SlateDB/ZeroFS and LSVD:
  1. Laptops stream ordered bundles over one long-lived TCP connection to an EC2 hub. There are no per-request fees on this path.
  2. The hub writes bundles to a local NVMe or gp3 write-ahead log.
  3. The hub **group-commits across all VPSs** into one segment object every ~1-2 s, or every N MB, and PUTs it to S3 Standard.
  4. The hub acks bundles to laptops only after the segment PUT succeeds. Laptops already keep the pile until the ack, so the extra ~1-2 s of ack delay only enlarges the pile slightly.
  5. A background compactor folds segments into per-VPS base images and deltas.

  With this design, losing the hub instance (or its AZ) loses nothing that was acked. A new hub rebuilds state from S3. RPO for hub loss is 0; RTO is the time to start an instance and rehydrate metadata.
- If acking only after the S3 PUT adds too much latency, a weaker variant is to ack after an fsync to gp3 and upload to S3 within seconds. Exposure is then gp3's 0.1-0.2% AFR times a seconds-wide window, which is negligible.
- S3 Express One Zone could serve as a low-latency WAL tier in ap-south-1, but **it is single-AZ and does not exist in me-central-1** (see Q3). It adds little over group-committing to S3 Standard.
- **Second provider for ransomware and account loss.** Keep a daily compacted copy (images plus deltas) in a **different provider under different credentials**, e.g. B2 with Object Lock, or R2 with a bucket lock whose config-edit permission is held only by an offline break-glass account. Also enable S3 versioning plus Object Lock (Compliance mode, 7-30 days) on the primary bucket.

### Gaps
- No source found for actual (measured) EBS or S3 loss rates; all figures are design targets.
- No official durability figure was found for Cloudflare R2, Backblaze B2 or Wasabi. None of the fetched pages state one.
- Neon pageserver and LSVD were not researched directly in this pass; the search returned nothing on LSVD.
- AWS's own Object Lock documentation was not fetched. The Compliance-mode root-account claim comes from secondary sources.

## 2. Costs at Meshly scale (100 and 1,000 VPSs, 20 GB each, 1-5 GB/day of writes each)

### Takeaway
Storage is cheap; the risks are **per-request PUT fees if bundles are PUT per VPS on a timer**, and **AWS egress (about $0.11/GB in both regions)** for restores and for any traffic relayed or exited through AWS.

At 1,000 VPSs (20 TB), monthly storage runs:

| Option | Monthly storage cost, 20 TB |
|---|---|
| Backblaze B2 | ~$139 |
| Cloudflare R2 | ~$300 |
| S3 Standard (UAE / Mumbai) | ~$500 |
| EBS gp3 | ~$1,800-1,940 |
| S3 Express One Zone (Mumbai) | ~$2,480 |

PUT costs stay at a few dollars a month if the hub group-commits across VPSs. They reach about **$14,000/month** if each of 1,000 VPSs PUTs one object per second.

### Cited Findings

**Per-unit prices**

| Item | us-east-1 | ap-south-1 (Mumbai) | me-central-1 (UAE) | Source |
|---|---|---|---|---|
| S3 Standard storage, first 50 TB | $0.023/GB-mo | $0.025 | $0.025 | [AWS Price List, S3] |
| S3 Standard storage, next 450 TB | $0.022 | $0.024 | $0.024 | [AWS Price List, S3] |
| S3 Standard-IA | $0.0125 | $0.0138 | $0.0138 | [AWS Price List, S3] |
| S3 One Zone-IA | $0.01 | $0.0110 | $0.01104 | [AWS Price List, S3] |
| S3 Glacier Instant Retrieval | $0.004 | $0.005 | $0.005 | [AWS Price List, S3] |
| S3 PUT/COPY/POST/LIST | $0.005 per 1,000 | $0.005 per 1,000 | **$0.0055 per 1,000** | [AWS Price List, S3] |
| S3 GET | $0.004 per 10,000 | $0.004 per 10,000 | $0.0044 per 10,000 | [AWS Price List, S3] |
| S3 Express One Zone storage | $0.11/GB-mo | $0.124/GB-mo | not offered | [AWS Price List, S3] |
| S3 Express One Zone PUT | $0.00113 per 1,000 | $0.00113 per 1,000 | not offered | [AWS Price List, S3] |
| S3 Express One Zone upload / retrieval | $0.0032/GB / $0.0006/GB | $0.0032/GB / $0.0006/GB | not offered | [AWS Price List, S3] |
| EBS gp3 storage | – | $0.0912/GB-mo | $0.0968/GB-mo | [AWS Price List, EC2] |
| EBS gp3 provisioned IOPS | – | $0.0057 per IOPS-mo | $0.0061 per IOPS-mo | [AWS Price List, EC2] |
| EBS gp3 provisioned throughput | – | $0.0456 per MiBps-mo | $0.0484 per MiBps-mo | [AWS Price List, EC2] |
| EBS io2 storage | – | $0.131/GB-mo | $0.1518/GB-mo | [AWS Price List, EC2] |
| EBS io2 IOPS, first tier | – | $0.068 per IOPS-mo | $0.0792 per IOPS-mo | [AWS Price List, EC2] |
| EBS st1 / sc1 | – | $0.051 / $0.0174 | $0.055 / $0.01848 | [AWS Price List, EC2] |
| EBS snapshots | – | $0.05/GB-mo | $0.055/GB-mo | [AWS Price List, EC2] |

**AWS internet egress (EC2 and S3, "AWS Outbound" to External), first 10 TB/month**

| Tier | ap-south-1 | me-central-1 |
|---|---|---|
| First 10 TB | $0.1093/GB | $0.11/GB |
| Next 40 TB | $0.085 | $0.085 |
| Next 100 TB | $0.082 | $0.077 |
| Above 150 TB | $0.080 | $0.055 |

- 100 GB/month of egress is free, aggregated globally. — [AWS Price List, DataTransfer me-central-1 / ap-south-1]
- **Note:** In the me-central-1 file, the text descriptions ("USD0.1170", "USD0.1105", "USD0.0910", "USD0.0650") do not match the billed `pricePerUnit` values (0.11, 0.085, 0.077, 0.055). The `pricePerUnit` values are reported above. Verify with the AWS calculator.
- Inter-region transfer out costs $0.086/GB from Mumbai, and pricePerUnit $0.085/GB from UAE. — [AWS Price List, DataTransfer]
- Data transfer **in** to EC2 from the internet is $0.00/GB — [AWS EC2 on-demand pricing](https://aws.amazon.com/ec2/pricing/on-demand/)
- S3 Transfer Acceleration out costs $0.04/GB in both regions. — [AWS Price List, DataTransfer]

**Cloudflare R2**
- Standard storage $0.015/GB-month.
- Class A (writes, lists) $4.50 per million; Class B (reads) $0.36 per million.
- **Egress free.**
- Free tier per month: 10 GB-month, 1M Class A, 10M Class B.
- Infrequent Access: $0.01/GB-month, Class A $9.00 per million, $0.01/GB retrieval, 30-day minimum.
- The first 100,000 buckets are included; $0.10 per bucket per month after that.
- — [Cloudflare R2 pricing](https://developers.cloudflare.com/r2/pricing/)

**Backblaze B2**
- "$6.95/TB/30-days", with the first 10 GB free and "No minimum storage duration fees".
- Egress free up to "3x their average monthly storage", then $0.01/GB.
- "Class A, B, and C API calls are free for pay-as-you-go customers", but "Class D transactions cost $0.004 per 10,000 calls" after 2,500/day free. The page is internally ambiguous on this point.
- Pricing applies to the "U.S. West region".
- — [Backblaze pricing](https://www.backblaze.com/cloud-storage/pricing). The fetched page showed a staging notice, so treat it with some caution.
- A secondary source says the $6.95 rate took effect May 1, 2026 — [Akave blog (vendor)](https://akave.com/blog/wasabi-vs-backblaze-vs-akave-backup-pricing-2026). Other 2026 articles still list $0.004 per 10K transactions — [tech-insider.org](https://tech-insider.org/backblaze-b2-vs-wasabi-vs-s3-2026/)

**Wasabi**
- $7.99/TB-month from July 1, 2026 (previously $6.99). No egress or API fees, but egress is limited by a fair-use policy to roughly stored capacity.
- 90-day minimum storage duration per object; 1 TB minimum billing.
- — [Akave blog (vendor, secondary)](https://akave.com/blog/wasabi-vs-backblaze-vs-akave-backup-pricing-2026); [cloudslinker](https://www.cloudslinker.com/projects/blackblaze-b2-vs-wasabi-s3/). Wasabi's official pricing page was not fetched.

**Hub EC2 instances (Linux on-demand, $/hour → $/month)**

| Instance | Spec | ap-south-1 | me-central-1 |
|---|---|---|---|
| t4g.medium | 2 vCPU / 4 GiB | $0.0224 → $16 | $0.0408 → $30 |
| m7g.large | 2 vCPU / 8 GiB | $0.0583 → $43 | $0.10 → $73 |
| m7gd.large | 2 vCPU / 8 GiB, 118 GB NVMe | $0.071 → $52 | $0.131 → $96 |
| m7gd.xlarge | 4 vCPU / 16 GiB, 237 GB NVMe | $0.142 → $104 | $0.262 → $191 |
| i4i.large | 2 vCPU / 16 GiB, 468 GB NVMe | $0.195 → $142 | $0.208 → $152 |
| i4i.xlarge | 937 GB NVMe | $0.389 → $284 | $0.416 → $304 |
| i3en.large | 1,250 GB NVMe | $0.257 → $188 | $0.275 → $201 |
| i3en.xlarge | 2,500 GB NVMe | $0.514 → $375 | $0.55 → $402 |
| is4gen.large | 1,875 GB SSD | $0.3275 → $239 | not listed |
| i8g.large | 468 GB | $0.1947 → $142 | not listed |
| i7ie.large | 1,250 GB NVMe | $0.2956 → $216 | not listed |

— [AWS Price List, EC2 Linux on-demand maps, UAE / Mumbai] (calc for the $/month column)

### Inferences (all calc; storage counts provisioned 20 GB per VPS, before compression or dedup)

**Fleet size:** 100 VPSs = 2 TB; 1,000 VPSs = 20 TB.

**Monthly storage cost for the authoritative images**

| Option | 2 TB (100 VPSs) | 20 TB (1,000 VPSs) |
|---|---|---|
| S3 Standard, UAE or Mumbai ($0.025) | $50 | $500 |
| S3 Standard, us-east-1 ($0.023) | $46 | $460 |
| Cloudflare R2 ($0.015) | $30 | $300 |
| Backblaze B2 ($6.95/TB) | $14 | $139 |
| Wasabi ($7.99/TB) | $16 | $160 |
| EBS gp3, UAE ($0.0968) | $194 | $1,936 |
| EBS gp3, Mumbai ($0.0912) | $182 | $1,824 |
| EBS io2, UAE ($0.1518 + IOPS) | $304 | $3,036 |
| S3 Express One Zone, Mumbai ($0.124) | $248 | $2,480 |

- **Write-log retention is the hidden storage cost.** At 1-5 GB/day per VPS, keeping 7 days of raw log adds 7-35 GB per VPS, i.e. 0.35-1.75× more than the disk itself. Compaction into base plus deltas, and short log retention, matter more than the choice of provider. The prior report's zstd figure of roughly a third of the size would cut this to about 2.3-12 GB per VPS.

**PUT cost vs batch design** (S3 me-central-1, $5.50 per million PUTs)
- **Size-based batching, per VPS.** PUT cost per GB written is $0.0055 / 1,000 × objects per GB:
  - 64 KiB objects: 16,384 PUTs/GB = **$0.090/GB**, as much as internet egress.
  - 1 MiB objects: $0.0056/GB.
  - 4 MiB objects: $0.0014/GB.
  - 64 MiB objects: $0.00009/GB.
- **4 MiB objects per VPS, 1-5 GB/day.** That is 7,680-38,400 PUTs/month per VPS. 100 VPSs: $4-21/month. 1,000 VPSs: $42-211/month on S3 UAE, or $35-173 on R2.
- **Time-based batching, one PUT per VPS per interval.** This is the dangerous design:
  - Every 1 s: 2.59M PUTs per VPS per month = **$14.26 per VPS per month**, or **$14,256/month for 1,000 VPSs**.
  - Every 10 s: $1.43 per VPS ($1,426 for 1,000).
  - Every 60 s: $0.24 per VPS ($238 for 1,000).
- **Hub group commit across all VPSs** (recommended): one segment object every 1 s = 2.6M PUTs/month = **$14/month for the whole fleet**. Every 2 s = $7. Size triggers add a few more: 1,000 VPSs × 5 GB/day = 5 TB/day, and at 128 MB segments that is about 39k PUTs/day, or about $6.4/month. **The request cost becomes independent of VPS count.**
- **Laptops PUTting directly to object storage** would also lose the hub's ordering and fencing (generation check). It is not recommended.

**Restore egress (20 GB VPS to a laptop)**
- About $2.20 per restore from S3 or EC2 in UAE or Mumbai; $0 from R2; $0 from B2 within the 3× allowance.
- At 1,000 VPSs, if 10% are restored or evacuated per month (2 TB): about $220/month on AWS, $0 on R2.
- Lazy or on-demand block fetch, plus base images cached on providers, would cut the bytes sent.

**Cross-provider replication**
- Copying from AWS to R2 or B2 pays AWS egress on every byte sent. Seeding 20 TB costs about $1,956 one-time (10,240 GB × $0.11 + 9,760 GB × $0.085). Continuous replication of 1-5 GB/day raw per VPS (30-150 TB/month at 1,000 VPSs) would cost thousands per month.
- So the second-provider copy should be **daily compacted deltas only**. Alternatively, run the hub outside AWS and write to R2 or B2 directly; ingress to them is free.

**Hub compute**
- 100 VPSs: one m7gd.large (118 GB NVMe cache) is $52/month in Mumbai or $96 in UAE.
- 1,000 VPSs: ingest is 1-5 TB/day ≈ 93-463 Mbps average (calc). i4i.large/xlarge or i3en.large ($142-402/month) plus the S3 costs above.
- Two hubs in different AZs for availability would double compute.

**Ingest bandwidth from laptops to the hub is free** (EC2 inbound $0).

### Gaps
- No data on real per-VPS unique-block write rates or compaction ratios, so log-retention storage is a range.
- Wasabi's official pricing page was not fetched. B2's page was ambiguous on transaction fees.
- The me-central-1 egress description and price mismatch should be verified with the AWS calculator.
- EC2 regional bandwidth beyond egress (e.g. NAT gateway or public IPv4 charges at $0.005/hr per IP) was not re-verified in this pass.

## 3. Hub regions: AWS me-central-1 vs ap-south-1, and nearby alternatives

### Takeaway
**ap-south-1 (Mumbai)** is markedly cheaper for general-purpose compute. Graviton instances cost about 40-45% less than in UAE (UAE is 70-80% more). It also has S3 Express One Zone and more storage-optimized families. S3, EBS and egress prices are nearly identical between the two (within about 10%). me-central-1 (UAE) mostly wins on network path from Pakistan, which the earlier report put at roughly 50-90 ms. No hyperscaler has a region in Pakistan, and Cloudflare R2 location hints have no Middle East or South Asia option finer than "apac".

### Cited Findings
- **S3 Express One Zone** is in Asia Pacific (Mumbai) since November 2024 — [AWS What's New, Nov 2024](https://aws.amazon.com/about-aws/whats-new/2024/11/amazon-s3-express-one-zone-three-aws-regions). Europe (Frankfurt) was added on July 7, 2026, bringing it to 8 regions — [AWS What's New, Jul 2026](https://aws.amazon.com/about-aws/whats-new/2026/07/s3-express-one-zone-europe-frankfurt/). The ap-south-1 price file includes Express One Zone SKUs ($0.124/GB-month); **the me-central-1 price file contains no Express One Zone SKUs**. — [AWS Price List, S3 ap-south-1 / me-central-1]
- me-central-1 offers gp3, io2 (including tiered io2 IOPS), io1, gp2, st1, sc1 and snapshot archive. — [AWS Price List, EC2 me-central-1]
- **Compute price gap, UAE vs Mumbai (Linux on-demand):**
  - m7g.large $0.10 vs $0.0583 (+72%)
  - t4g.medium $0.0408 vs $0.0224 (+82%)
  - m7gd.large $0.131 vs $0.071 (+85%)
  - i4i.large $0.208 vs $0.195 (+7%)
  - i3en.large $0.275 vs $0.257 (+7%)
  - is4gen, im4gn, i8g, i7ie and c7g/c8g appear in the Mumbai map but not the UAE map.
  - — [AWS Price List, EC2 Linux maps]
- **Storage and egress, UAE vs Mumbai:** S3 Standard is identical ($0.025 first 50 TB). UAE PUT is 10% higher ($0.0055 vs $0.005 per 1,000). gp3 is $0.0968 vs $0.0912. First-10-TB egress is $0.11 vs $0.1093. — [AWS Price List]
- **R2 location hints:** wnam, enam, weur, eeur, apac (plus oc). Hints are best effort and set only at bucket creation (honored the first time a bucket name is created). Jurisdictions (eu, fedramp) are separate. — [Cloudflare R2 data location](https://developers.cloudflare.com/r2/reference/data-location/index.md); [Pulumi R2 bucket](https://www.pulumi.com/registry/packages/cloudflare/api-docs/r2bucket/)
- **Pakistan-local options (all from affiliate-style or secondary listings):**
  - LightNode: Karachi VDS from $21.2/month (1 vCPU, 2 GB RAM, 50 GB NVMe, 1 TB bandwidth) — [LightNode](https://go.lightnode.com/pakistan-vds); [vpssos](https://vpssos.com/vds/pakistan-vds)
  - HostBreak: Lahore and Karachi from about PKR 3,000/month
  - CreativeON: Karachi, Lahore and Islamabad, about PKR 2,999-3,500/month
  - Million Web Services: data centre in Lahore, no prices found — [datacentermap](https://datacentermap.com/c/million-web-services-pvt-ltd)
  - Zenlayer: bare metal in Islamabad — [Zenlayer](https://cloud.zenlayer.com/zh/datacenters/islamabad)
  - Bunny CDN has 3 Pakistan PoPs (Islamabad, Karachi, Lahore) — [getdeploying](https://getdeploying.com/datacenters-in-pakistan)
  - Lahore is described as Pakistan's #2 data centre market — [cloudscene](https://cloudscene.com/market/data-centers-in-pakistan/lahore)

### Inferences
- A sensible split, given the prices:
  - **Hub compute** in whichever region measures lower RTT and loss from Pakistani ISPs (PTCL, Nayatel, StormFiber, Jazz/Zong). UAE is likely closer.
  - **Durable S3 bucket in the same region**, so hub-to-S3 transfer is free and in-region.
  - **Daily locked compacted copy** in a second provider.
- Because UAE compute is about 1.7-1.9× Mumbai for general-purpose instances, but storage-optimized i4i/i3en are only about 7% more, a UAE hub should use storage-optimized or small general-purpose instances.
- A Pakistan-local DC (Karachi/Lahore) could host a cheap **hot cache or relay**, with sub-10 ms RTT for many users, which is an unverified vendor claim. It should not be the durable copy without known durability and SLA. Keep authoritative data in S3 or R2.

### Gaps
- Measured RTT and loss from Pakistani ISPs to me-central-1 vs ap-south-1 were not found here. Run `mtr` from several ISPs.
- Not researched in this pass: Azure UAE North / Qatar, Google Cloud Doha / Delhi pricing, and Hetzner/OVH nearest locations and bandwidth allowances.
- Official prices for Pakistani DCs were not verified on vendor sites.
- No R2 durability or physical location for "apac" was found.

## 4. VPS networking through home NAT: SSH, exposed ports, private networks

### Takeaway
Keep everything outbound-only from the provider. Use the existing Piko connection for:
- **HTTP(S)**: already done.
- **SSH**: a platform SSH gateway (ProxyJump, sish-style) that authenticates the user's registered keys and dials the VPS over Piko's TCP support.
- **Arbitrary TCP**: either `piko forward`-style CLI forwarding or a per-service public port on the gateway.

For private networks between a user's VPSs, use a WireGuard overlay (Headscale or NetBird self-hosted, with a regional relay). Direct paths succeed ">90% in typical conditions" per Tailscale, but CGNAT on both ends often falls back to relays. IPv6 (about 20-23% in Pakistan) cannot be relied on for inbound reachability.

### Cited Findings

**Piko**
- "Piko supports proxying TCP traffic". Upstream runs `piko agent tcp my-endpoint 3000`. Clients connect with `piko forward 3000 my-endpoint` or the Go SDK dialer, because "there is no way to identify the target endpoint when connecting with raw TCP".
- Forward can "authenticate with the server and forward connections via TLS".
- The Piko server runs "as a cluster of nodes", and upstreams reconnect to another node on failure.
- — [Piko GitHub](https://github.com/andydunstall/piko)

**sish**
- An open-source SSH server that forwards HTTP(S), WebSocket and TCP using plain `ssh -R`.
- Supports "TCP forwarding, and multiplexing", SNI routing of TLS without termination, and "private TCP aliases that are only reachable through authenticated SSH". Example: `ssh -R mylaptop:22:localhost:22 tuns.sh`, then `ssh -J tuns.sh mylaptop`.
- — [sish GitHub](https://github.com/antoniomika/sish)

**Cloudflare Tunnel / Access**
- SSH through `cloudflared access ssh` needs no public SSH port.
- The free Zero Trust plan is commonly cited at 50 users, then $7/user/month.
- Free-plan TLS certificates do not cover multi-level subdomains.
- — [DevGenius](https://blog.devgenius.io/ssh-over-the-internet-without-exposing-your-server-cloudflare-tunnels-zero-trust-access-0cc2dbc6cd85); [cubepath](https://cubepath.com/docs/cloud-integration/cloudflare-tunnels-for-secure-server-access). These are secondary sources; Cloudflare's plans page was not fetched.

**Tailscale NAT traversal** (blog post dated Oct 15, 2025)
- "Internal metrics have indicated success rates for direct NAT traversal well north of 90% in typical conditions"; "the vast majority of Tailscale traffic flows directly between peers".
- Every connection starts via DERP and upgrades to direct if possible.
- **Hard (symmetric) NAT** on both sides "will almost always need a relay".
- With double NAT, "the odds rise that no direct path forms quickly enough, and DERP takes over".
- For CGNAT (e.g. two phones on different cellular networks) "there's a good chance they'll have to use DERP".
- Strict firewalls that block unsolicited UDP, or hosts without UDP, are DERP-only (over TCP).
- — [Tailscale, NAT traversal improvements pt. 1](https://tailscale.com/blog/nat-traversal-improvements-pt-1)

**DERP and Tailscale Peer Relays**
- DERP throughput can be limited by rate limits and fair-use. Tailscale Peer Relays (a tailnet node acting as relay) are usually faster than distant DERP servers.
- — [Tailscale Peer Relays](https://tailscale.com/blog/peer-relays-beta); [Tailscale connection types](https://tailscale.com/docs/reference/connection-types)

**Headscale vs NetBird**
- **Headscale** (self-hosted Tailscale control server) uses DERP relays, embedded or external. Server-side open source only.
- **NetBird** uses ICE/STUN plus its own relay (moving from Coturn to a WebSocket/QUIC relay, with legacy TURN support). Self-hosting needs about 5-7 containers (management, signal, relay, dashboard, Coturn, reverse proxy, optional Zitadel). Client and server are both open source.
- No shared NAT-traversal benchmark exists.
- — [serverside.com](https://serverside.com/blog/wireguard-vs-tailscale-vs-headscale-vs-netbird); [selfhosting.sh](https://selfhosting-sh.pages.dev/compare/headscale-vs-netbird/); [bitdoze](https://www.bitdoze.com/netbird-vs-headscale-vs-tailscale/)

**IPv6 in Pakistan**
- APNIC (about April 2025): about 20.59% IPv6-capable (of about 40.5M users) — [IPTP summarizing APNIC Labs](https://www.iptp.net/blog/ipv6-asia-pacific-region-report/)
- Internet Society Pulse: about 23% of users can reach resources over IPv6 vs a 40% Asia average. The date on the page is unclear. — [ISOC Pulse PK](https://pulse.internetsociety.org/en/reports/PK/)
- Earlier: about 18% — [IPXO](https://www.ipxo.com/blog/ipv6-adoption/)

### Inferences
- **SSH design.** Build a Go SSH gateway (`golang.org/x/crypto/ssh`) at e.g. `ssh.<domain>:22`:
  - Users run `ssh -J gw.<domain> root@vps-<id>`, or `ssh vps-<id>@gw.<domain>` with username routing.
  - The gateway checks the user's public key against org membership. The repo's latest commit already stores every member's key on the Members page.
  - It dials the VPS's sshd through the Piko Go SDK. The gateway never needs inbound reachability to the laptop.
  - This mirrors sish's "TCP alias + `ssh -J`" pattern. It is better than Cloudflare Access for Meshly because it needs no Cloudflare account per user and no client install beyond OpenSSH.
- **Exposed ports.**
  - HTTP(S): Piko HTTP with Host routing (existing).
  - TLS services (e.g. Postgres with TLS, custom TLS): SNI passthrough on the edge.
  - Raw TCP (databases, game servers): either `meshly forward <vps> <port>` (wrapping `piko forward`, needs a client) or a public port allocated per service on an edge node (`edge.<domain>:3xxxx`). The second is like ngrok TCP addresses; it is a scarce resource and needs abuse controls.
- **Private networking between a user's VPSs.**
  - VPSs on the *same* provider host should talk over a local bridge (no WAN).
  - Across hosts: a WireGuard overlay with one network per org/project and ACLs. Headscale is simplest (fewer services). Self-host DERP relays near Pakistan (UAE/Mumbai EC2, or a Karachi/Lahore VPS) so relayed traffic avoids distant default DERP servers.
  - With home CGNAT common in Pakistan, assume a meaningful share of laptop-to-laptop pairs will be relayed. A relay on AWS pays $0.11/GB egress for relayed bytes (see Q5). A relay on a flat-bandwidth Pakistani VPS (e.g. a 1 TB/month plan at about $21) is cheaper.
  - Overlay traffic between VPSs uses providers' scarce upload (5-30 Mbps), so per-VPS shaping is needed.
- **IPv6.** At about 20-23% capability, IPv6 is an opportunistic direct path (WireGuard can use it when both ends have it), not a reachability plan.

### Gaps
- No measured CGNAT prevalence or NAT-type mix for Pakistani ISPs (PTCL, StormFiber, Nayatel, Jazz/Zong 4G) was found. It is the key unknown for direct-connection rates.
- No independent (non-vendor) Tailscale direct-rate statistic was found. No Nebula, Netmaker or ngrok TCP pricing data was gathered in this pass.
- Teleport was not researched.
- No IPv6 data by operator was found.

## 5. Should VPS outbound traffic exit through a platform exit node, and what does it cost?

### Takeaway
An exit node shields providers' home IPs from abuse complaints and blocklisting. But on AWS it bills about **$0.11/GB on every payload byte in both directions**:
- outbound requests leave AWS to the internet;
- downloads come into AWS free, then leave AWS again to the laptop.

It also adds a UAE/Mumbai round trip. **1,000 VPSs × 50 GB/month = about $4,500/month on AWS.** Exit nodes, if used, belong on flat-rate-bandwidth hosts, with egress controls (port-25 block, rate limits) as the cheap baseline.

### Cited Findings
- AWS egress to the internet: $0.11/GB (me-central-1) and $0.1093/GB (ap-south-1) for the first 10 TB/month, then $0.085/GB for the next 40 TB. Ingress is free. — [AWS Price List, DataTransfer]; [AWS EC2 on-demand pricing](https://aws.amazon.com/ec2/pricing/on-demand/)
- Tailscale-style overlays relay through DERP when NAT blocks direct paths. Relayed throughput is lower and subject to rate limits. — [Tailscale connection types](https://tailscale.com/docs/reference/connection-types); [Tailscale Peer Relays](https://tailscale.com/blog/peer-relays-beta)
- Pakistani VDS with 1 TB/month bandwidth: about $21/month — [LightNode](https://go.lightnode.com/pakistan-vds) (secondary)

### Inferences (calc)
- **Through an AWS UAE exit:**
  - 100 VPSs × 50 GB/month = 5 TB → about $550/month.
  - 1,000 VPSs × 50 GB = 50 TB → 10,240 GB × $0.11 + 40,960 GB × $0.085 ≈ $1,126 + $3,482 = **about $4,600/month**.
  - A single 10 GB `docker pull` or `apt` upgrade costs about $1.10 in egress.
- **Latency.** Every outbound flow gains the Pakistan↔hub RTT (about 50-90 ms to UAE per the earlier report).
- **Middle ground:**
  - Default: direct egress from the provider's IP with SMTP/25 blocked, per-VPS rate limits and connection caps, and abuse monitoring via flow logs.
  - Optional or "clean IP" plan: egress via an exit node on a flat-bandwidth host.
  - Force-route only high-risk ports or flagged VPSs through the exit.
- Providers' upload is consumed either way. The exit node only changes which IP the world sees and adds hub-side bandwidth cost.

### Gaps
- Not gathered: Hetzner, OVH or Pakistani DC bandwidth prices beyond one listing; data on abuse complaint rates for residential-IP hosting; PTA rules on running servers or resale on home connections.

## 6. Recommendation: concrete hub and networking design with numbers

### Takeaway
Run a group-committing hub on EC2 with local NVMe as a cache and **S3 Standard (same region) as the system of record**. The hub acks after the segment PUT. Add versioning plus Object Lock, and a daily compacted, locked copy to Backblaze B2 or R2 under separate credentials. For networking, everything rides outbound Piko connections: HTTP (existing), SSH via a key-checking ProxyJump gateway, and TCP via forward or allocated ports. Private networks use Headscale/WireGuard with self-hosted regional DERP. Do not put default exit traffic through AWS.

### Cited Findings
- Durability and availability: S3 Standard is 11 nines across 3 or more AZs at 99.99% design availability — [AWS S3 storage classes](https://aws.amazon.com/s3/storage-classes/). gp3 is 99.8-99.9% — [AWS Prescriptive Guidance](https://docs.aws.amazon.com/prescriptive-guidance/latest/sql-server-ec2-ha-dr/ebs-storage-types.html)
- Prices used: [AWS Price List] (S3, EBS, EC2, egress per region as above); [R2 pricing](https://developers.cloudflare.com/r2/pricing/); [B2 pricing](https://www.backblaze.com/cloud-storage/pricing)
- Prior art for object-storage-backed block devices with a local cache: ZeroFS/SlateDB — [ZeroFS](https://github.com/Barre/ZeroFS)
- Piko TCP and clustering — [Piko](https://github.com/andydunstall/piko). sish TCP aliases with `ssh -J` — [sish](https://github.com/antoniomika/sish). Tailscale direct rate above 90% and CGNAT fallback — [Tailscale](https://tailscale.com/blog/nat-traversal-improvements-pt-1)

### Inferences (proposed design; all costs are calc)

**Hub v1 (100 VPSs, 2 TB)**

| Component | Choice | Approx. monthly cost |
|---|---|---|
| Hub instance | 1 × m7gd.large (118 GB NVMe WAL/cache) | UAE $96 / Mumbai $52 |
| Durable store | S3 Standard, same region, versioning + Object Lock (Compliance, 7-14 days) on segment and compacted prefixes, lifecycle to delete superseded segments after the lock | 2 TB images ≈ $50, + logs ≈ $10-40 |
| PUTs | group commit every 1-2 s across all VPSs | $7-14 |
| Second copy | daily compacted deltas to Backblaze B2 with Object Lock, separate account | 2 TB ≈ $14 + AWS egress on deltas (about $0.11/GB) |
| **Total** | | **about $180-260/month in UAE**, with no fleet data lost if the hub instance dies |

**Hub v2 (1,000 VPSs, 20 TB)**
- 2 hubs (active + warm standby in another AZ) on i4i.large or i3en.large: $300-400/month.
- S3: about $500 images + $100-400 logs; PUTs about $15.
- B2 copy: about $139 + egress on compacted deltas.
- Restore egress: about $220 per 2 TB restored.
- **Total: about $1.3-1.8k/month**, i.e. **$1.3-1.8 per VPS per month** for the storage tier.

**Rules for the hub design**
- Never PUT per VPS per bundle on a timer: that costs about $14,000/month at 1,000 VPSs with 1 s bundles.
- Keep segments ≥ 4 MiB.
- Keep authoritative and log data off single gp3 volumes.
- If restores dominate costs, serve restores from the B2/R2 copy (free egress), or lazily fetch blocks.

**Region choice**
- Pick the hub region by measured RTT and loss from Pakistani ISPs.
- If UAE and Mumbai are within about 20 ms, prefer Mumbai: compute is 40-45% cheaper, S3 Express is available, and there are more instance families.
- Whichever is chosen, keep the S3 bucket in the same region as the hub.

**Networking**

| Need | Design |
|---|---|
| SSH | `ssh -J gw.meshly… root@vps-ID`; Go SSH gateway checks member keys and dials the VPS via the Piko Go SDK |
| HTTP | Piko HTTP (existing) + automatic TLS |
| Raw TCP | `meshly forward` (wraps `piko forward`), or paid allocated public ports on the edge |
| Private network | Headscale + per-org ACLs; same-host VPSs over a local bridge; self-hosted DERP in the hub region and optionally a Karachi/Lahore VPS |
| Overlay capacity planning | Assume a significant relayed share under CGNAT; relayed bytes on AWS cost $0.11/GB |
| Outbound | Direct from the provider with port 25 blocked, rate limits and abuse monitoring; optional exit node on a flat-bandwidth host, not AWS |

### Gaps
- All throughput and sizing numbers for hubs are estimates until the fleet's real write rates and dedup/compression ratios are measured.
- Not verified: S3 PUT-to-ack latency from me-central-1 and ap-south-1 for 1-2 s group commits; Pakistani CGNAT prevalence; and whether Headscale's DERP handles Meshly's relay share at acceptable throughput.
