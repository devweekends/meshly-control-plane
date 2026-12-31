# Sandbox, compute and VPS billing mechanics: what is metered, how money comes in, what happens at zero (checked 26 Dec 2026)

All pages below were opened on 26 Dec 2026 unless a line says otherwise. "(calc)" marks my own arithmetic from the cited prices. "(search summary)" marks a fact taken from a search-result summary whose page I did not open myself; treat those as weaker. Payment processors for a Pakistan-based business are covered in the sibling note `payments_pakistan.md`, and metering pipelines in `metering_engineering.md`.

## 1. What each vendor meters, billing granularity and minimums, free tiers, plan fees vs pure usage, and current list prices

### Takeaway
Almost every sandbox vendor charges CPU and memory as two separate meters, per second, either as pure usage or on top of a monthly plan fee that includes some credit. Disk is often free up to a size. Snapshots, paused-sandbox storage and egress are where vendors differ most. Memory-only pricing with CPU included exists (Blaxel), but it is the exception.

### Cited Findings

**E2B (sandboxes)**
- Billed per second "for provisioned CPU and RAM": $0.000014 per vCPU-second (≈$0.0504/vCPU-h, calc) and $0.0000045 per GiB-second (≈$0.0162/GiB-h, calc). "Sandbox disk is included with every plan at no extra cost." — [E2B pricing](https://e2b.dev/pricing)
- Plans: Hobby $0 with a one-time $100 usage credit and "No credit card required to start"; Pro $150/month plus usage; Enterprise from a $2,000/month commit. Concurrency: Hobby 10, Pro 100; add-ons give 600 sandboxes for $650/month or 1,100 for $1,150/month, and "Usage charges are separate from these monthly fees." Session length: Hobby 1 h, Pro 24 h. Disk: Hobby 10 GiB, Pro 20 GiB. — [E2B pricing](https://e2b.dev/pricing)
- "Once a sandbox is paused, killed or times out, compute billing stops immediately." Paused sandboxes are kept indefinitely on all plans; the docs do not say whether paused storage is charged. "Upgrading to the Pro tier does not grant additional credits." — [E2B billing docs](https://e2b.dev/docs/billing)
- Snapshot, egress and per-sandbox fees are not listed. — [E2B pricing](https://e2b.dev/pricing)

**Daytona (sandboxes)**
- vCPU $0.0504/h; memory $0.0162/GiB-h; storage $0.000108/GiB-h "after first 5 free" (≈$0.079/GiB-month, calc); Windows $0.0858/vCPU-h; preemptible GPUs, e.g. H100 $2.47/h and RTX 4090 $0.57/h. "All billing is calculated per second." "$200 in free compute included" with "no credit card required"; startups can get up to $50k in credits. — [Daytona pricing](https://www.daytona.io/pricing)
- Billing by sandbox state: started = vCPU + RAM + disk; stopped = disk only; paused (VM sandboxes) = disk only; archived = not billed; deleted = not billed, but snapshots made from it "remain billed for storage". Ephemeral and GPU sandboxes "are automatically deleted when stopped". — [Daytona billing docs](https://www.daytona.io/docs/en/billing/)
- Snapshot price, egress price and region multipliers are not on the pricing page. — [Daytona pricing](https://www.daytona.io/pricing)

**Modal (sandboxes)**
- Sandbox CPU $0.00003942 per physical core-second (≈$0.142/core-h; ≈$0.071/vCPU-h, since a physical core is "2 vCPU equivalent", calc); memory $0.00000667/GiB-s (≈$0.024/GiB-h, calc). "Modal Sandboxes are priced at the rate of non-preemptible Functions", which carry "a 3x multiplier". Minimum 0.125 cores and 128 MiB. Region selection costs "1.15 - 1.75x base prices". — [Modal pricing](https://modal.com/pricing)
- Contradiction on the same page: sandboxes have "Active billing on CPU and memory, only pay for what you use", but the table also says "Request: Guaranteed. Billed even when idle", and the FAQ says max(request, usage). — [Modal pricing](https://modal.com/pricing)
- Plans: Starter $0 with $30/month compute credit and 1 TiB egress; Team $250/month with $100/month credit and 10 TiB egress; Enterprise custom. Volumes $0.09/GiB-month (1 TiB free); egress $0.04/GiB beyond the included amount. No separate snapshot charge is listed. — [Modal pricing](https://modal.com/pricing)

**Vercel Sandbox (docs last updated 16 Dec 2026)**
- Meters billed separately: Active CPU $0.128/h ("Time spent waiting for I/O ... does not count"); Provisioned Memory $0.0212/GB-h, "billed in 1 minute minimum increments"; Sandbox Creations $0.60 per 1M; Data Transfer $0.15/GB on Enterprise and "Included in Flat Rate CDN" on Pro (only data sent out and traffic to exposed ports is billable; downloads are free); Snapshot Storage $0.08/GB-month; Drive Storage $0.05/GB-month; Drive reads $0.0015/GB and writes $0.004/GB. These are iad1 prices; Mumbai (bom1) is $0.14/h CPU, $0.0232/GB-h memory and $0.20/GB transfer. — [Vercel Sandbox pricing](https://vercel.com/docs/sandbox/pricing)
- Hobby gets per month: 5 h Active CPU, 420 GB-h memory, 5,000 creations, 20 GB transfer, plus 15 GB snapshot storage (lifetime). Pro draws on the $20/month plan credit, then the rates above. Limits: Hobby 45-minute sessions and 10 concurrent; Pro 24 h and 10,000 concurrent. Snapshots "expire 30 days after their last use by default". — [Vercel Sandbox pricing](https://vercel.com/docs/sandbox/pricing)

**Cloudflare Containers / Sandbox (page modified 7 Dec 2026)**
- Requires Workers Paid ($5/month), which includes 25 GiB-h memory, 375 vCPU-minutes and 200 GB-h disk. Above that: memory $0.0000025/GiB-s (≈$0.009/GiB-h, calc), CPU $0.000020/vCPU-s (≈$0.072/vCPU-h, calc), disk $0.00000007/GB-s (≈$0.18/GB-month, calc). Memory and disk are billed on what is provisioned; "CPU is based only on active usage". Billed "for every 10ms" while actively running; charges stop when the instance sleeps. Egress $0.025/GB in North America/Europe (1 TB included), $0.05 in Oceania/Korea/Taiwan, $0.04 elsewhere (500 GB included). Snapshots free during beta. Workers requests and Durable Objects are billed separately. — [Cloudflare Containers pricing](https://developers.cloudflare.com/containers/pricing/)

**Fly.io Machines**
- "Billed by the second while a Machine runs." shared-cpu-1x 256 MB $0.0030/h ($2.19/month); performance-1x 2 GB $0.0458/h ($33/month); extra RAM $6/GB-month. "A stopped Machine costs only its root filesystem, $0.15 per GB a month." Volumes $0.15/GB-month on provisioned size; snapshots $0.08/GB-month with "First 10GB of snapshots free each month"; egress $0.02/GB (North America/Europe), $0.04 (Asia-Pacific/Oceania/South America), $0.12 (Africa/India); dedicated IPv4 $2/month. — [Fly pricing (full view)](https://fly.io/pricing?view=full)
- Free plan: "$1 of welcome credit, no credit card required"; "$5 of usage every month after you add a card"; when that runs out, "you move to Developer and keep running" (Developer = $0/month + usage). — [Fly pricing (full view)](https://fly.io/pricing?view=full)

**Fly.io Sprites**
- CPU time $0.0385/CPU-h; memory $0.021875/GiB-h; hot storage $0.000683/GiB-h ($0.50/GiB-month) while awake; cold storage $0.000027/GiB-h ($0.02/GiB-month) while the data exists; "a Sprite that exists but does nothing costs nothing beyond its stored data." — [Fly pricing (full view)](https://fly.io/pricing?view=full)
- Older or secondary pages quote $0.07/CPU-h and $0.04375/GB-h; the live pricing page shows the lower rates above. Sprites pause about 30 s after activity stops, and compute is billed per second with no minimum (search summary). — [Fly 2026 pricing update (search summary)](https://fly.io/pricing-update/); [Fly blog (search summary)](https://fly.io/blog/a-penny-for-your-bots/)

**Runloop**
- Winding down. Third-party pages say transition support for existing customers ran through 13 Nov 2026; I found no official Runloop notice (search summary). — [TestMu](https://www.testmuai.com/runloop-alternative/); [Blaxel blog](https://blaxel.ai/blog/runloop-alternatives)
- Older pricing, from earlier team notes and not rechecked: $0.108/CPU-h + $0.0252/GB-h with a $50 trial. — [Upstash comparison](https://upstash.com/blog/ai-agent-sandbox-providers-compared-2026)

**Morph Cloud**
- Bills in Morph Compute Units (MCU). "One MCU represents" 1 vCPU-hour plus 4 GB RAM-hours and 16 GB disk-hours, or 5 TB snapshot-hours, "Based on standard MCU rate of $0.05". A devbox uses MCUs per hour = max(vCPUs, ceil(RAM/4 GiB), ceil(disk/16 GiB)). Plans: Developer $0 with 0 MCUs ("Purchase MCUs to use compute"); Team $40/month with 1,000 MCUs; Scale $250/month with 7,500 MCUs; "Additional credits billed pay-as-you-go". Example: an 8 vCPU / 8 GB / 8 GB-disk VM kept as a snapshot costs $0.12/month. — [Morph subscribe page](https://cloud.morph.so/web/subscribe)
- The docs say "MCUs account for resource consumption; they are not a fixed number of instance hours" and point to the logged-in billing console for prices. — [Morph plans docs](https://cloud.morph.so/docs/documentation/setup/plans)

**Blaxel**
- "$0.0000115 / GB RAM · second" (≈$0.0414/GB-h, calc) with CPU "Included" ("billed by its allocated memory (CPU scales automatically)"); "$0 compute costs on standby"; snapshots $0.20/GB-month; volumes $0.12/GB-month on provisioned size; images $0.045/GB-month; egress "Included". "Up to $200 in free credits." — [Blaxel pricing](https://blaxel.ai/pricing)
- Blaxel's engineering post (3 Dec 2025): prices range "0.000006 to 0.0000115 per GB-s" across products; the meter is memory-seconds built from VM lifecycle events plus heartbeats. — [Blaxel metering blog](https://blaxel.ai/blog/stop-paying-for-idle-how-we-built-per-second-metering-for-blaxel-sandboxes)

**Northflank**
- $0.01667/vCPU-h; $0.00833/GB-h; persistent disk $0.11657/GiB-month; egress $0.06/GB (ingress free); egress gateway $15/month; extra IOPS $7.37 per 1,000 IOPS-month; BYOC $0.02083 per node vCPU-h. Prorated to the second; billed monthly in arrears. Free "Sandbox" plan gives up to $20/month of resources, and "A valid payment method is required to help prevent abuse." Build minutes are not priced on the page. — [Northflank pricing](https://northflank.com/pricing)

**Render**
- Workspace plans: Hobby "$0/month + compute", Pro $25/month, Scale $499/month, Enterprise custom. Instances are "prorated to the second" (e.g. $7/month for 512 MB; $25/month for 1 CPU / 2 GB). Sandboxes "$0.12 / active CPU hour" plus provisioned memory. Bandwidth 5 GB / 25 GB / 1 TB included, "then $0.15 per GB". Build minutes 500 / 1K / 5K, then $5 per 1K minutes. Disk $0.25/GB-month. Cron jobs from $0.00016/minute. Pro and Scale fees are waived in months with no services or activity. — [Render pricing](https://render.com/pricing)
- Free tier: "Render grants 750 Free instance hours to each workspace per calendar month"; a service spins down after 15 minutes with no inbound traffic. — [Render free docs](https://render.com/docs/free)

**Railway**
- Plans: Free $0 with "$5 of free usage per month and no credit card"; Hobby $5/month including $5 of usage; Pro $20/month including $20; Trial = a one-time $5 that expires in 30 days. Included usage "is reset at the end of every billing cycle and does not accumulate". — [Railway plans](https://docs.railway.com/reference/pricing/plans); [Railway free trial](https://docs.railway.com/reference/pricing/free-trial)
- Containers: CPU $0.000463/vCPU-minute ($20/vCPU-month), RAM $0.000231/GB-minute ($10/GB-month), volumes $0.15/GB-month, egress $0.05/GB. Separate, higher VM rates "for sandboxes and cloud agents": CPU $0.000926/vCPU-minute ($40/month), RAM $0.000463/GB-minute ($20/month). Usage is metered per minute. — [Railway plans](https://docs.railway.com/reference/pricing/plans)

**CodeSandbox SDK**
- "VM credits ... are priced at $0.015 each"; more credits are bought as add-ons to a plan. The FAQ asks "Can I define a spending limit for credits?" but the answer was not readable. — [CodeSandbox pricing](https://codesandbox.io/pricing)
- From earlier team notes, not rechecked: the new SDK is sold by Together on custom plans; legacy self-serve was $0.01486 per credit, e.g. Nano (2 cores / 4 GB) $0.1486/h, billed per minute. — [Together docs](https://docs.together.ai/docs/together-code-sandbox); [Together legacy docs](https://docs.together.ai/docs/together-code-sandbox-legacy)

**Browserbase**
- Free $0 (1 browser hour, 3 concurrent, 15 min/session); Developer $20/month (100 h, "then $0.12/browser hr, billed per ms", 1 GB of proxy then $12/GB, 25 concurrent); Startup $99/month (500 h, then $0.10/h, 5 GB proxy then $10/GB, 100 concurrent); Scale custom. — [Browserbase pricing](https://www.browserbase.com/pricing)

**Hyperbrowser**
- "1,000 credits = $1 in usage". Browser 100 credits/h ($0.10/h); proxy 10,000 credits/GB ($10/GB); sandboxes 45 credits/vCPU-h ($0.045) and 15 credits/GiB-h ($0.015); fetch 1 credit/page. Free = 5,000 credits; Startup $30/month (30,000 credits, 25 concurrent); Scale $100/month (100,000 credits, 100 concurrent). — [Hyperbrowser pricing](https://www.hyperbrowser.ai/pricing)

**Same workload everywhere: 2 vCPU + 4 GiB for one hour at list price (calc from the pages cited above)**

| Vendor | $/hour | Basis |
|---|---|---|
| Northflank | 0.067 | provisioned |
| Morph | 0.10 | 2 MCU, if disk ≤ 32 GB |
| Vercel at 10% CPU use | 0.110 | active CPU + provisioned memory, iad1 |
| Railway (container rate) | 0.111 | per minute |
| Hyperbrowser sandbox | 0.150 | |
| Fly Sprites (fully busy) | 0.165 | |
| E2B / Daytona | 0.166 | provisioned |
| Blaxel | 0.166 | memory only, CPU included |
| Cloudflare (fully busy) | 0.180 | plus disk |
| Railway (VM / sandbox rate) | 0.222 | per minute |
| Modal | 0.238 | 1 physical core = 2 vCPU |
| Vercel at 100% CPU use | 0.341 | iad1 |

### Inferences
- The market standard is two meters: vCPU-time and GiB-time. The team's current "per 256 MB per minute, CPU free" sandbox model matches only Blaxel, and Blaxel ties CPU to memory automatically, so nobody can ask for lots of CPU with little memory. If the team keeps memory-only pricing, it must also tie vCPU count to memory size, or CPU-heavy agents ride free.
- "Active CPU" billing (Vercel, Cloudflare, Render sandboxes) is a selling point for agents that mostly wait on LLM calls; Vercel's own examples assume 10% CPU use. It needs per-VM CPU accounting. Provisioned billing (E2B, Daytona, Northflank) is simpler and more predictable.
- Storage is the quiet profit line. Vercel, Fly, Blaxel and Daytona charge for snapshots or stopped disks; E2B and Daytona give some disk free. Charging nothing for snapshots, as the team does today, invites unbounded storage growth on community disks.
- Per-minute metering is acceptable: Railway meters per minute and Vercel bills memory in 1-minute minimums. Per-second is a marketing point, not a requirement.

### Gaps
- E2B publishes no rule or price for paused-sandbox storage or egress.
- Daytona publishes no snapshot or egress price.
- Morph's docs defer to a logged-in console; the $0.05 MCU rate comes only from the subscribe page.
- CodeSandbox SDK's current plan table could not be read (403 to one fetcher, fragments from another).
- Fly's dedicated Sprites billing doc returned 404; Sprites rates come from the main pricing page.

## 2. How money comes in: prepaid credits vs postpaid invoicing, threshold billing, auto top-up, minimums, expiry, refunds

### Takeaway
There are two camps. Sandbox and PaaS vendors billing from the US/EU (E2B, Modal, Vercel, Fly, Northflank, Render, Cloudflare, DigitalOcean, Linode) mostly bill postpaid to a card on file, and more and more add mid-month "threshold" charges. Marketplaces and several newer sandbox vendors (RunPod, Vast.ai, SaladCloud, Daytona, Blaxel, Hyperbrowser, Morph, Akash) use a prepaid wallet with optional auto top-up. SaladCloud's move from postpaid to prepaid cut fraud from 15–20% of billed usage to under 1%.

### Cited Findings

**Postpaid with a card on file, sometimes with mid-month thresholds**
- E2B invoices "Automatically at the start of the month for the previous month's usage." — [E2B billing docs](https://e2b.dev/docs/billing)
- Modal: "you must have a payment method on file in order to use Modal"; it charges at the end of each cycle and is "auto-charged for incremental usage the first time you exceed certain thresholds"; "The maximum budget you can set depends on prior successful charges for the Workspace." Starter and Team are "pay-as-you-go and does not require pre-purchasing". Invoiced billing and bank transfer are only for Enterprise with a commitment. — [Modal billing](https://modal.com/docs/guide/billing); [Modal budgets](https://modal.com/docs/guide/budgets); [Modal pricing](https://modal.com/pricing)
- Fly.io: "Billing for Fly.io is monthly per organization." Organizations created since 9 Dec 2026 "can also be charged mid-month through usage threshold charges", issued as separate invoices; the month-end invoice covers only what those have not paid. Prepaid credits are optional, minimum $25, and are subtracted from monthly usage; no auto-recharge is described. — [Fly billing](https://docs.fly.io/about/billing)
- Fly's card rule: "We require an active, valid credit card on file for most Fly.io accounts", "primarily a means to prevent abuse"; a pre-authorization hold "usually under US $10" right after signup; prepaid cards can buy credits but cannot be the default method; "AI agents can also buy credit through the Machine Payments Protocol". — [Fly credit cards](https://docs.fly.io/about/credit-cards/)
- Northflank: cards are "verified on entry and charged only at the end of the billing cycle"; billed monthly in arrears; no prepaid credits mentioned. — [Northflank pricing](https://northflank.com/pricing)
- Vercel Pro: usage draws down a $20/month credit, then is billed. — [Vercel Sandbox pricing](https://vercel.com/docs/sandbox/pricing)
- Cloudflare: the $5/month Workers Paid fee includes some usage; the rest is billed. — [Cloudflare Containers pricing](https://developers.cloudflare.com/containers/pricing/)
- DigitalOcean charges on the 1st for the previous month and mid-month "when your balance reaches your tier's auto-charge amount"; "DigitalOcean requires prepayment for PayPal". — [DigitalOcean billing](https://docs.digitalocean.com/platform/billing/)
- Linode/Akamai: invoice on the 1st; a mid-month bill when usage reaches a threshold that starts at $50 and "can rise over time with a history of on-time payments"; prepayment is allowed and kept as a positive balance. — [Akamai billing](https://techdocs.akamai.com/cloud-computing/docs/understanding-how-billing-works)
- Render charges a plan fee, metered bandwidth and compute to a card through Stripe. — [Render pricing](https://render.com/pricing)

**Prepaid wallets**
- RunPod: "add funds to your account and charges are deducted as you use resources"; you can "start with as little as $10"; prepaid cards must deposit at least $100; deploying a Pod needs "at least one hour's worth of credits"; auto-pay reloads below a threshold and is limited to "once per hour"; crypto needs KYC before the first payment; invoicing (ACH/wire) only above $5,000. — [RunPod billing](https://docs.runpod.io/references/billing-information)
- Vast.ai: prepaid credit; autobilling charges the saved card when the balance falls to a threshold; suggested threshold ≈ daily or weekly spend, with an email at about 75% of it; cards via Stripe, crypto via BitPay and Crypto.com, no PayPal. — [Vast billing FAQ](https://docs.vast.ai/guides/reference/faq/billing.md); [Vast billing reference](https://docs.vast.ai/guides/reference/billing.md)
- SaladCloud: prepaid per organization; manual top-ups "between $5 and $10,000"; auto recharge uses a threshold and an amount ("We recommend setting this to 10% of your recharge amount"; "setting your threshold to $0 is not recommended"); crypto (USDC, USDT, RENDER on Solana) only for manual purchases. — [Salad billing](https://docs.salad.com/general/explanation/billing.md)
- Daytona: a wallet with separate free and paid balances; "Daytona consumes free credits before paid credits"; free credit cannot pay for GPU sandboxes; automatic top-up uses a "when balance is low" value and a "bring balance to" value; charges can post "up to 48 hours after usage". — [Daytona billing docs](https://www.daytona.io/docs/en/billing/)
- Blaxel: users draw down a prepaid credit balance; Stripe handles payments and OpenMeter handles usage and balance alerts. Tiers rise with the "30-day top-up volume", and promotional credits do not count. — [Blaxel metering blog](https://blaxel.ai/blog/stop-paying-for-idle-how-we-built-per-second-metering-for-blaxel-sandboxes); [Blaxel quotas](https://docs.blaxel.ai/Security/Quotas)
- Hyperbrowser: plan credits reset at each renewal ("unused plan credits don't carry over"); extra credits by one-time purchase or "auto-reload when your balance falls below a set threshold". — [Hyperbrowser pricing](https://www.hyperbrowser.ai/pricing)
- Akash Console: credits are in US dollars, from free trial credits ("no card required"), card payments or coupons; Console converts them to the chain token and keeps "roughly two days of that deployment's cost" in escrow; Auto Top-Up is off by default, "needs a default payment method", and has a fixed-threshold mode or a predicted-spend mode (next week, checked daily). — [Akash funding](https://akash.network/docs/getting-started/how-funding-works/)
- Railway: new Hobby and Pro plans need a card; older prepaid Hobby balances still work, but "When your prepaid Hobby balance runs out, Railway cancels your subscription and stops your workloads"; trial credit is used before purchased credit. — [Railway plans](https://docs.railway.com/reference/pricing/plans)

**Why SaladCloud switched to prepaid (case study by its billing vendor, 13 Jun 2025)**
- Under postpaid, "Fraud reached 15–20% of billed usage in early months" and a three-person ops team spent half of each month on billing. After prepaid with auto-recharge: fraud under 1%, 75% of customers turned auto-recharge on, 20–30 hours of ops time saved each month, and large customers prepay 3–6 months. — [Metronome case study](https://metronome.com/blog/scaling-plg-how-salad-uses-prepaid-credits-with-auto-recharge-to-grow-and-protect-revenue)

**Credit expiry**
- SaladCloud: "All credit purchases are final, non-transferable between organizations, and expire 12 months from the purchase date." — [Salad billing](https://docs.salad.com/general/explanation/billing.md)
- Hyperbrowser: purchased credits "expire after 12 months". — [Hyperbrowser pricing](https://www.hyperbrowser.ai/pricing)
- Railway: Trial credit expires in 30 days; monthly included usage does not roll over. — [Railway free trial](https://docs.railway.com/reference/pricing/free-trial)
- Fly: the welcome credit can be "used up or expires". — [Fly pricing (full view)](https://fly.io/pricing?view=full)
- Daytona shows a credit "breakdown and expiration" but publishes no terms. — [Daytona billing docs](https://www.daytona.io/docs/en/billing/)

**Refund rules**
- RunPod: "Runpod credits are non-refundable and cannot be withdrawn once deposited." — [RunPod billing](https://docs.runpod.io/references/billing-information)
- SaladCloud: purchases are final; crypto payments "can't be reversed or refunded". — [Salad billing](https://docs.salad.com/general/explanation/billing.md)
- Vast.ai: "After spending credits, there are absolutely no refunds"; for unspent card credits, "In most cases we can refund unspent credits". On crypto the reference page excludes only legacy Coinbase Commerce, while the FAQ says "We do not refund Vast credits bought with crypto" — contradictory. — [Vast billing reference](https://docs.vast.ai/guides/reference/billing.md); [Vast billing (search summary)](https://docs.vast.ai/billing)
- E2B: the one-time $5 verification payment "is added to your project as usage credits and is non-refundable." — [E2B pricing](https://e2b.dev/pricing)
- Linode: a positive balance is refundable for payments made in the last 180 days, minus a $5 fee (full refund when cancelling in the first 7 days); promotion credits are excluded. — [Akamai billing](https://techdocs.akamai.com/cloud-computing/docs/understanding-how-billing-works)
- DigitalOcean offers no refunds or payment extensions. — [DigitalOcean late payments](https://docs.digitalocean.com/platform/billing/late-payments/)
- Hetzner: to get account credit back you must pay open invoices, cancel your products and close the account. — [Hetzner payment overview](https://docs.hetzner.com/general/billing-and-account-management/billing-at-hetzner/payment-overview)

### Inferences
- For a small team that cannot chase unpaid bills across borders, prepaid is the safer default. SaladCloud's numbers are the clearest public evidence that postpaid self-serve compute attracts fraud.
- Postpaid vendors protect themselves in three ways: a card is required (Fly, Modal, Northflank); mid-month threshold charges (Modal, Fly, DigitalOcean, Linode); and caps that grow with payment history (Modal's budget maximum, Linode's threshold). Fly added threshold charges only in December 2026, which suggests pure arrears billing was costing it money.
- Common prepaid settings: minimum top-up $5–$25; auto top-up = a threshold plus an amount; retries capped (RunPod: once per hour); purchased credit expires after 12 months; free credit is spent first and barred from some products (Daytona: no GPUs).
- Abstract credits with a fixed money value are common (Hyperbrowser 1,000 = $1; Morph MCU = $0.05; CodeSandbox credit = $0.015; Akash credits in US dollars). The team can keep its internal "credits" if it pegs them to a fixed money value.
- Fly letting AI agents buy credit through a machine payment protocol hints that the API, SDK or MCP server could one day top up on its own.

### Gaps
- Daytona, Blaxel and Vast.ai publish no minimum top-up amount.
- Payment processors for a Pakistan-registered business are outside this note (see `payments_pakistan.md`). One search summary says Stripe does not onboard Pakistan-registered businesses. — [WorldFirst guide (search summary)](https://www.worldfirst.com/sasia/blog/business-banking-insights/stripe-guide-south-asia/)

## 3. What happens when credits run out or a payment fails: behavior, timelines, warnings, spend limits, budgets, negative balances

### Takeaway
Prepaid vendors stop work at or near zero: RunPod and SaladCloud shut usage down, and RunPod even deletes pods that have no network volume. Vast.ai stops machines but keeps them for a buffer sized by average daily spend. Postpaid vendors rarely cap spend by default: Fly's alerts only warn, Vercel pauses only if you opt in, and both lag by minutes. Hard caps that users switch on (Railway, E2B, Modal) take workloads offline. Balances can go negative at SaladCloud (invoiced next month), Vast.ai (buffer), and anywhere balances are checked only every few minutes.

### Cited Findings

**Sandbox vendors**
- E2B: "If you have no payment method, your workspace is blocked once your credits run out." There is a monthly spending limit per project: "When a project's usage for the month reaches it, the project is blocked the same way." No usage alerts are mentioned; webhooks cover sandbox lifecycle only. — [E2B billing docs](https://e2b.dev/docs/billing)
- Daytona: a support article is titled "Resolving 'Organization Suspended (Depleted Credits)' Error", and its snippet says "The most common solution is to connect your credit card to receive free onboarding credits" (page body would not load; search summary). This conflicts with the pricing page's "no credit card required". — [Daytona support (search summary)](https://support.daytona.io/articles/6597843918-resolving-organization-suspended-depleted-credits-error); [Daytona pricing](https://www.daytona.io/pricing)
- Modal has two caps. The workspace budget ("usage limit") counts usage before credits; the spend limit counts net charges and defaults to usage limit minus credits. "When the spend limit is reached, Modal stops workloads that would incur additional out-of-pocket charges." Environment budgets (Team/Enterprise) cap compute only. — [Modal budgets](https://modal.com/docs/guide/budgets)
- Vercel Sandbox, Hobby: "You will not be charged for any additional usage. Once you exceed the quotas, sandbox creation is paused until 30 days have passed since you first used the feature." Pro trial: "new sandbox creation requests return HTTP 402". — [Vercel Sandbox pricing](https://vercel.com/docs/sandbox/pricing)
- Vercel Spend Management (Pro): budgets per team, project, product or organization. "Setting a budget does not stop usage on its own"; pausing is an opt-in for team and project budgets. Alerts at 50%, 75% and 100% by web and email, SMS at 100%, and a webhook at each threshold and again at every extra 100% up to 1,000%. Spend is checked "every few minutes", so pausing "can trigger several minutes after"; visitors then see 503 DEPLOYMENT_PAUSED; storage keeps billing; each project must be resumed by hand; raising the budget does not unpause. — [Vercel Spend Management](https://vercel.com/docs/spend-management)
- Blaxel: services are blocked when the credit balance reaches zero, "critical on our end to prevent accidental overages"; "low balance" and "zero balance" alerts go out by webhook; "Any internal failure in our logging or heartbeat chain can only result in under-billing, never over-billing." (post dated 3 Dec 2025) — [Blaxel metering blog](https://blaxel.ai/blog/stop-paying-for-idle-how-we-built-per-second-metering-for-blaxel-sandboxes)
- Blaxel tiers: if 30-day top-up volume drops, "your workspace will be downgraded, which may result in blocked resource creation"; admins get an email at 90% of the tier quota. — [Blaxel quotas](https://docs.blaxel.ai/Security/Quotas)
- Hyperbrowser: Free users must upgrade to continue; paid users buy more credits or use auto-reload. — [Hyperbrowser pricing](https://www.hyperbrowser.ai/pricing)
- Browserbase: "Every plan scales past its included usage, so no caps or throttling as you build". — [Browserbase pricing](https://www.browserbase.com/pricing)

**PaaS vendors**
- Railway hard limit: "all your workloads will be taken offline"; emails at 75%, 90% and 100%; the soft limit only emails ("Your resources will remain unaffected"). Compute and agent limits are separate; the agent hard limit defaults to $5 (Hobby) or $20 (Pro) and "cannot be removed". — [Railway usage limits](https://docs.railway.com/reference/usage-limits)
- Railway Free: "When the $5 runs out, your services stop until the next billing cycle or until you upgrade. Volumes and bucket files are kept." Trial: "After 30 days pass or the $5 is spent, the trial ends and your services stop"; trial volumes are deleted "30 days after the expiration of your credits". — [Railway free trial](https://docs.railway.com/reference/pricing/free-trial)
- Railway volume deletion after expiry or cancellation: Free/Trial 30 days, Hobby 60 days, Pro 90 days. — [Railway plans](https://docs.railway.com/reference/pricing/plans)
- Render Free: when free hours run out, "Render suspends all of your Free web services until the start of the next month"; free Postgres expires after 30 days, gets a 14-day grace period, then "Render deletes the database (along with all of its data)"; with no payment method, a bandwidth overage suspends all Free services for the month; at the spend limit or with no card, new builds are disabled for the month. — [Render free docs](https://render.com/docs/free)
- Fly.io: a spend alert emails at 90% and 100%. "A spend alert only warns you. It doesn't stop your Machines or other resources, and it doesn't cap your bill." "Neither a usage threshold nor a spend alert caps your bill." A declined threshold charge is "overdue straight away". — [Fly billing](https://docs.fly.io/about/billing); [Fly credit cards](https://docs.fly.io/about/credit-cards/)
- Fly community, 19–20 Jul 2026: a user's Sprite stopped responding when the credit balance hit $0. Staff said "Sprites usage is billed in arrears, so currently, you would not be blocked mid-month"; asked whether an email is sent when credit runs out: "No, we don't send an email currently." The cause was never confirmed. — [Fly community thread](https://community.fly.io/t/sprites-suspended-with-zero-warning-and-no-clarity-on-how-when-they-are-unblocked-via-an-auto-charge/28312)
- Fly staff elsewhere say an unpaid, due invoice marks the account past due and blocks "certain actions"; one user reported an organization "disabled" over unpaid months (anecdotal, search summary). — [Fly community (search summary)](https://community.fly.io/t/organization-disabled/24139)

**Marketplaces**
- RunPod: "When your balance reaches $0, Runpod automatically stops all of your running Pods." Pods with a network volume keep their data; "Pods without a network volume are terminated, and their data can't be recovered." Network volumes keep billing and "may eventually be terminated" (no day count). A daily email goes out while the balance is below a threshold, and the console warns "when Pods are about to be force-stopped". Default spend limit $80/hour, raised to at least $100/hour at the $250 tier and $200/hour at the $750 tier. — [RunPod billing](https://docs.runpod.io/references/billing-information)
- Vast.ai: "Whenever your credit balance hits zero or below, your instances will be stopped automatically, but not destroyed." There is "a short grace period where your balance may go negative before deletion occurs", and "the length of this buffer is calculated based on your account's average daily spend". With no saved card, instances are destroyed; with a card, it is charged periodically to clear the negative balance. Storage keeps billing in every state except offline. — [Vast billing reference](https://docs.vast.ai/guides/reference/billing.md); [Vast billing FAQ](https://docs.vast.ai/guides/reference/faq/billing.md)
- SaladCloud: "If your balance reaches $0.00, usage will be shut down as soon as possible." "If charges are incurred beyond your available balance, you will receive an invoice at the start of the following month." On a payment-method error Salad emails and shuts usage down; "your instances may pause briefly before new credits are applied". — [Salad billing](https://docs.salad.com/general/explanation/billing.md)
- Akash: running deployments "spend down the escrow they hold and then close"; closing "stops its services"; unspent escrow "returns to available when it closes". Search summaries add that a provider may close a lease once the deposit reaches zero, and such a lease cannot restart without a new deployment. — [Akash funding](https://akash.network/docs/getting-started/how-funding-works/); [Akash providers and leases (search summary)](https://akash.network/docs/learn/core-concepts/providers-leases/); [Akash Console FAQ (search summary)](https://console.akash.network/faq)

**Can usage go negative?**
- Yes at SaladCloud (overage invoiced next month), Vast.ai (buffer by average daily spend; a search summary also mentions an optional "debit mode" for older accounts that was not on the fetched page), Vercel (minutes of lag) and Fly (postpaid). No by design at Akash (escrow), RunPod (one hour of credit needed to start; stops at $0) and Blaxel (blocks at zero). — sources as cited above; [Vast billing (search summary)](https://docs.vast.ai/billing)

### Inferences
- The split follows the workload. Throwaway things (sandboxes, browser sessions) are stopped or refused at once. Stateful things (volumes, VPS disks) get a keep period of 30–90 days (Railway) before deletion. RunPod's "terminate pods without a network volume" is the harshest rule found; stopping and keeping disks for a while is kinder and still safe.
- Refusing new work is the cheapest first step, and it has a standard signal: HTTP 402 (Vercel). Agents calling an API or MCP server cannot read emails, so a machine-readable 402 with a clear error code matters more than email for sandboxes.
- Any system that checks balances on a timer will overshoot zero; Vercel admits minutes of lag. A small buffer (Vast.ai ties it to average daily spend) plus a reservation at start (RunPod's one hour; Akash's two days of escrow) handles this without surprise debt.
- Warning thresholds are usually 50/75/100% (Vercel), 75/90/100% (Railway) or 90/100% (Fly), by email, with webhooks for automation. Fly's July 2026 thread shows the cost of not sending a "you hit zero" email.
- Budgets come in three shapes: per project (E2B, Vercel), per environment (Modal), and a separate budget for agent spend (Railway). The default is usually "no cap" on postpaid platforms and "cap = balance" on prepaid ones.

### Gaps
- No public zero-balance or failed-payment behavior found for Cloudflare, Northflank, Render paid plans, Morph or CodeSandbox.
- E2B does not say whether running sandboxes are killed or only new ones refused when a workspace is blocked.
- Daytona's zero-balance behavior is visible only through an article title and snippet.
- RunPod gives no day count for deleting network volumes at zero balance.

## 4. Abuse and fraud controls tied to billing

### Takeaway
The common controls are a card check before free credits or bigger limits, limits that grow with real money paid, restricted networking for unverified accounts, per-hour spend caps, bans on crypto mining, and "no chargebacks for correctly billed usage" rules. Free credits with no check at all are what attackers farm.

### Cited Findings
- Payment method required before use: Fly requires a card for most accounts and places a hold under $10 ([Fly credit cards](https://docs.fly.io/about/credit-cards/)); Northflank's free plan says "A valid payment method is required to help prevent abuse" ([Northflank pricing](https://northflank.com/pricing)); Modal requires a payment method to use the platform ([Modal billing](https://modal.com/docs/guide/billing)); Railway requires a card for new Hobby/Pro plans ([Railway plans](https://docs.railway.com/reference/pricing/plans)).
- Card check only for some accounts: E2B says "Some accounts may be asked to verify with a one-time $5 card payment", added as non-refundable credit. — [E2B pricing](https://e2b.dev/pricing)
- Limits that grow with money paid: Daytona Tier 1 "Email verified" (10 vCPU, 10 GiB RAM, 30 GiB disk); Tier 2 "Credit card linked, $25 top-up" (100 / 200 GiB / 300 GiB); Tier 3 "$500 top-up" (250 / 500 / 2,000); Tier 4 "$2000 top-up every 30 days" (500 / 1,000 / 5,000). The page's two tables disagree on Tier 1 memory (10 vs 20 GiB). Sandbox-creation rate limits also rise by tier (300 to 600 per minute). — [Daytona limits](https://www.daytona.io/docs/en/limits/)
- Blaxel tiers count only "real funds added" over the last 30 days; promotional credits do not unlock tiers. — [Blaxel quotas](https://docs.blaxel.ai/Security/Quotas)
- Modal's maximum budget depends on prior successful charges; Linode's mid-month threshold starts at $50 and rises with on-time payments; DigitalOcean's auto-charge amount depends on the account's tier. — [Modal budgets](https://modal.com/docs/guide/budgets); [Akamai billing](https://techdocs.akamai.com/cloud-computing/docs/understanding-how-billing-works); [DigitalOcean billing](https://docs.digitalocean.com/platform/billing/)
- Per-hour spend cap: RunPod defaults to $80/hour across all resources, raised by usage tier. — [RunPod billing](https://docs.runpod.io/references/billing-information)
- Rate ramps: Vercel starts Hobby teams at 20 vCPUs per minute of sandbox allocation and Pro teams at 150, ramping to 40 and 5,000. — [Vercel Sandbox pricing](https://vercel.com/docs/sandbox/pricing)
- Restricted network until verified: Railway verification depends on "the age and activity of your GitHub account" and is "a fully automated process"; on the Limited Trial "services ... have restricted outbound network access and only a limited set of ports are available"; anonymous "Try without an account" boxes are limited to 3 per IP address per day; verification exists "to prevent abuse of the free Trial", including multiple accounts. — [Railway free trial](https://docs.railway.com/reference/pricing/free-trial)
- Render "may suspend a Free web service that initiates an uncommonly high volume of traffic over the public internet" and blocks outbound port 25 for all services. — [Render free docs](https://render.com/docs/free)
- Crypto mining bans: Railway bans "Running cryptocurrency miners on Railway, including miners bundled inside another application"; enforcement ranges from narrow "restrictions" to bans that take every service in the workspace offline, with generally one appeal. — [Railway trust and safety](https://docs.railway.com/platform/trust-and-safety). Render: you may not "use the Service for cryptocurrency mining or other unauthorized commercial purposes", and Render may "warn you, take down your User Content, or suspend or terminate your account" (modified 22 Aug 2025). — [Render AUP](https://render.com/acceptable-use)
- Chargebacks and repeat accounts: Railway prohibits "Filing a chargeback or payment dispute for usage you incurred and were billed for correctly" and creating extra accounts to reuse the Trial or keep going after a ban. — [Railway trust and safety](https://docs.railway.com/platform/trust-and-safety)
- Crypto payments: RunPod requires KYC before the first crypto payment; SaladCloud accepts crypto only for manual top-ups and never refunds it. — [RunPod billing](https://docs.runpod.io/references/billing-information); [Salad billing](https://docs.salad.com/general/explanation/billing.md)
- New accounts get stricter collection: Hetzner says "For new accounts, we usually react more quickly to late payments" and "we may lock your Hetzner servers and other products at an early stage". — [Hetzner payment overview](https://docs.hetzner.com/general/billing-and-account-management/billing-at-hetzner/payment-overview)
- Host-side identity checks: Vast.ai hosts need a "fully verified" account and any "required identity, tax, or business verification"; Akash Homenode payouts are withheld until payout account or identity verification is finished. — [Vast host payment](https://docs.vast.ai/host/payment.md); [Akash Homenode earnings](https://homenode.akash.network/docs/earnings)
- Measured effect of prepaid: SaladCloud's fraud fell from 15–20% of billed usage to under 1%. — [Metronome case study](https://metronome.com/blog/scaling-plg-how-salad-uses-prepaid-credits-with-auto-recharge-to-grow-and-protect-revenue)

### Inferences
- On a platform whose machines sit on volunteers' home internet, outbound network is the most abusable resource. Railway's pattern fits: unverified accounts get restricted outbound access and few ports; full internet comes after a card check or a paid top-up.
- Free credits should be spent first and kept apart from paid credits (Daytona), should not unlock limits (Blaxel), and should not pay for the riskiest products (Daytona bars GPUs; the equivalent here would be VPSs, public IPs and gateways).
- Tie concurrency and per-hour spend caps to money actually paid, as Daytona, Blaxel, RunPod and Modal do.

### Gaps
- No vendor publishes how it detects miners (CPU patterns, pool domains, etc.) or how it handles card dispute fees.
- Fly's acceptable-use policy was not checked for an explicit mining clause.
- None of the vendors checked mentions phone verification.

## 5. Marketplace and community compute: billing renters and paying hosts

### Takeaway
Renters are almost always prepaid. Hosts get 70–80% of what renters pay, or the full price they set while the platform adds a surcharge on top. Payouts are weekly or per period, have a minimum (Vast.ai $20), go out through Wise/PayPal/Stripe or crypto, and are held until identity checks pass. None of the platforms checked documents how renter refunds or chargebacks are clawed back from hosts.

### Cited Findings
- **Vast.ai renters**: prepaid; GPU rental per second while active; storage per second in all states except offline ("Stopping an instance does not avoid storage costs"); bandwidth "for every byte sent or received ... regardless of what state it is in"; stop at zero, a buffer sized by average daily spend, destroyed if no saved card. — [Vast billing reference](https://docs.vast.ai/guides/reference/billing.md); [Vast billing FAQ](https://docs.vast.ai/guides/reference/faq/billing.md)
- **Vast.ai hosts**: on 30 Jun 2024 the host fee became 0% ("Changed the hosting fees to 0%"), "replaced with a more flexible internal surcharge model"; the prices hosts set are what they earn. — [Vast June 2024 update](https://vast.ai/article/june-2024-product-update). A third-party guide says renters pay about 25% above the host's price, so hosts keep roughly 80% of what renters pay (search summary). — [AMCompute guide](https://www.amcompute.com/managedgpus/guides/rent-out-gpus)
- Vast.ai payouts: weekly invoices on Fridays; "Your account must accumulate at least $20 USD before an invoice can be generated"; usually paid the following Friday; the first payout can take up to two weeks; payouts only through Wise, PayPal and Stripe, with no bank wire, ACH or SWIFT; "earnings cannot be guaranteed". No holding period, refund or chargeback rule is stated. — [Vast host payment](https://docs.vast.ai/host/payment.md)
- **SaladCloud renters**: prepaid credits; usage "tracked per second"; "No charges are incurred while your container group is allocating or downloading"; you "will never pay for Cold Boot time". — [Salad SCE billing](https://docs.salad.com/container-engine/explanation/billing-pricing/billing.md); [Salad billing](https://docs.salad.com/general/explanation/billing.md)
- **SaladCloud hosts ("chefs")**: paid in "Salad Balance", redeemed in a storefront for gift cards, game codes, PayPal or prepaid cards; a daily redemption cap; the balance expires after 12 months without logging in or running work (search summary of Salad support pages). Host share and pay per hour are not published. — [Salad withdrawal limit (search summary)](https://support.salad.com/faq/your-account/is-there-a-withdrawal-limit); [Salad PayPal (search summary)](https://support.salad.com/article/227-how-to-connect-your-paypal-account)
- **RunPod**: renter rules as in section 3. "Runpod is no longer accepting new hosts for Community Cloud" (from earlier team notes; docs modified 23 Oct 2026; not rechecked). — [RunPod choose a Pod](https://docs.runpod.io/pods/choose-a-pod)
- **Akash renters**: escrow holds about two days of cost; deployments close when escrow is spent; unspent escrow is returned. — [Akash funding](https://akash.network/docs/getting-started/how-funding-works/)
- **Akash Homenode hosts**: operators get "70%" of cluster revenue; a "30%" network fee pays for the Kubernetes control plane, the coordination server, monitoring and security, and the dashboard, API and payout systems. Shares are figured in US dollars and paid in AKT "converted at the market rate at the time of distribution". A cycle counts only if the node was online at least 80% of it; "an outage longer than 10 minutes breaks the cycle"; each cycle must run at least 12 hours. No payout minimum or holding period is published. — [Akash Homenode earnings](https://homenode.akash.network/docs/earnings)
- **TensorDock**: its host page now says "TensorDock is now Lightning AI". — [TensorDock host page](https://marketplace.tensordock.com/host.html). Older TensorDock pages described a 25% revenue share, prices set by hosts, and Stripe withdrawals (search summary; historical). — [TensorDock host (search summary)](https://www.tensordock.com/host)
- **io.net**: customers pay in USDC; "All worker earnings are paid in IO Coin"; block rewards are "distributed hourly in $IO"; withdrawals need a linked wallet; suppliers must stake IO, which can be used to "penalize malicious actions". — [io.net rewards and wallets](https://io.net/docs/guides/workers/rewards-wallets). Fee figures conflict across io.net pages: 2% on compute earnings paid in USDC and none in IO, plus a 0.25% reservation fee on some pages (search summary). — [io.net IO coin (search summary)](https://developers.io.net/docs/io-coin-1)

### Inferences
- A 20–30% platform take is the norm: Akash 30%, TensorDock historically 25%, Vast.ai about 20% through a renter surcharge.
- Weekly payouts with a one-week lag and a $20 minimum (Vast.ai) give the platform a window to catch fraud before money leaves. A platform whose renters pay by card should hold host earnings at least as long as its main dispute window. This is inference; no vendor states it.
- Hosts should earn only from paid credit. Paying hosts real money for usage bought with free credits turns every free-credit farm into a cash leak. This is inference, consistent with Daytona keeping free and paid balances apart.
- Akash's uptime rules (80% per cycle; a 10-minute outage breaks the cycle) show a simple way to tie host pay to reliability without a separate penalty system.

### Gaps
- No platform documents how renter refunds, disputes or chargebacks reduce host earnings.
- RunPod's host payout terms and SaladCloud's host share were not found.
- io.net's current fee schedule is unclear.

## 6. VPS providers: unpaid bills, suspension and deletion timelines, hourly billing with a monthly cap

### Takeaway
VPS providers bill postpaid by the hour or second with a monthly cap, and keep billing powered-off servers. On non-payment they follow a ladder: block new resources, then power off, then delete. Only AWS publishes exact day counts (closure 30 days after suspension, then a 60-day post-closure period). The others say timing "varies" and promise no data recovery.

### Cited Findings
- **DigitalOcean billing granularity**: per second with "a minimum charge of 60 seconds or $0.01, whichever is higher"; bundled CPU Droplets: "Usage is capped at 672 hours (28 days) per month"; v5 Droplets have no cap; powered-off bundled Droplets are still billed because resources stay reserved (page last verified 21 Dec 2026). — [DigitalOcean Droplet pricing](https://docs.digitalocean.com/products/droplets/details/pricing/). Per-second billing started 1 Jan 2026 (search summary). — [DigitalOcean blog (search summary)](https://www.digitalocean.com/blog/dropletplans-persecbilling-byoip-natgateway)
- **DigitalOcean late payments** (last verified 15 Jul 2026): past due → the account is "on hold", no new resources, existing ones keep running, Spaces may be unreachable → suspended: "We power down the account's resources" and logins are sent to the payment page → permanent deletion, with timing that varies by account; deleted resources cannot be recovered. After paying, Droplets must be turned back on by hand. — [DigitalOcean late payments](https://docs.digitalocean.com/platform/billing/late-payments/)
- **Hetzner**: "Invoices are due immediately"; "You must pay within ten days for all your invoices", then email reminders; a failed card charge can be retried up to five times; possible steps include "Lock one or more of your Hetzner servers or services" and cancellation; "We do not guarantee that you will be able to restore your data"; debt collection adds fees. Cloud servers are billed by the hour, rounded up, and switch to the monthly price once the cap is reached. The page says "You cannot pay in advance" but also mentions topping up account credit by card (unclear). No crypto or Apple Pay. — [Hetzner payment overview](https://docs.hetzner.com/general/billing-and-account-management/billing-at-hetzner/payment-overview)
- **Linode/Akamai**: hourly, rounded up, capped at the monthly price (network transfer overage excluded); from 1 Jul 2026, G8 dedicated, GPU and extra IPv4 have no cap; "Charges accrue for any service present on an account, even if it's powered off". — [Akamai billing](https://techdocs.akamai.com/cloud-computing/docs/understanding-how-billing-works). Staff on the community forum say suspension for non-payment powers Linodes down, they stay off after payment, and a warning is sent by support ticket before suspension or deletion; an older terms quote says service may be interrupted at 10 days past due (unverified). — [Akamai community](https://www.akamai.com/cloud/community/questions/20728/delinquent-account-deleted-linodes); [Akamai community 2](https://www.akamai.com/community/questions/21955/what-happens-to-your-linodesservices-if-you-dont-pay-for-a-long-time)
- **Vultr**: "Vultr may suspend or terminate your subscription, access to services, or account"; paying "will automatically restore access in most cases"; no day counts. — [Vultr unpaid invoice](https://docs.vultr.com/support/platform/billing/what-if-im-unable-to-pay-my-invoice.md). Stopped instances keep billing (search summary); one reviewer reports an instance removed at a $10 balance without warning (anecdote). — [Vultr stopped instances (search summary)](https://docs.vultr.com/support/platform/billing/are-stopped-instances-still-billed-on-vultr.md); [Trustpilot review](https://uk.trustpilot.com/review/vultr.com?page=3)
- **AWS, which covers Lightsail** (terms published 30 Oct 2026): on notice AWS may "limit new or existing resource usage, suspend access to your AWS account, or both"; if not paid within 30 days of suspension, the account can be closed; a 60-day post-closure period follows, and full payment must arrive by "the 30th day of the post-closure period" to reopen; after that the account is permanently closed and data deleted. Active resources may be terminated on notice, and non-persistent data "will be permanently lost". — [AWS non-payment terms](https://aws.amazon.com/legal/non-payment-and-service-continuity-terms/). An AWS knowledge-center page gives a different, 150-day termination figure (search summary). — [AWS knowledge center (search summary)](https://aws.amazon.com/premiumsupport/knowledge-center/reactivate-suspended-account/)
- For comparison, Fly.io bills stopped Machines only for their root filesystem at $0.15/GB-month. — [Fly billing](https://docs.fly.io/about/billing)

### Inferences
- The ladder is the same everywhere: (1) block new resources, (2) power off but keep disks, (3) delete after a period, with a notice at each step. DigitalOcean's "on hold" stage, where running servers keep going, is a gentle first step that suits a VPS.
- A monthly cap (672 hours at DigitalOcean; the monthly price at Hetzner and Linode) makes hourly billing feel like a fixed price. Billing a stopped VPS for disk only (like Fly) rather than full price (DigitalOcean, Linode, Vultr) fits community hardware, where a stopped VPS frees CPU and RAM.
- New-account caution (Hetzner) and no automatic power-on after payment (DigitalOcean, Linode) are deliberate: they slow down "pay, run, dispute" cycles.

### Gaps
- No official suspension or deletion day counts for DigitalOcean, Hetzner, Linode or Vultr.
- Lightsail-specific billing pages were not opened.

## 7. Common patterns and a recommended design for a small platform

### Takeaway
Copy the prepaid-marketplace model (RunPod, SaladCloud, Vast.ai) for money flow, the E2B/Daytona model for meters, Vercel and Railway for warnings and budgets, and the DigitalOcean ladder for VPSs. Start prepaid-only; add postpaid later for trusted organizations.

### Cited Findings
- Prepaid with auto-recharge cut fraud from 15–20% to under 1% at SaladCloud. — [Metronome case study](https://metronome.com/blog/scaling-plg-how-salad-uses-prepaid-credits-with-auto-recharge-to-grow-and-protect-revenue)
- Two meters (vCPU-time + GiB-time, per second, provisioned) at E2B and Daytona: $0.0504/vCPU-h + $0.0162/GiB-h. — [E2B pricing](https://e2b.dev/pricing); [Daytona pricing](https://www.daytona.io/pricing)
- A reservation before start: RunPod needs one hour of credit to deploy; Akash holds about two days of cost in escrow. — [RunPod billing](https://docs.runpod.io/references/billing-information); [Akash funding](https://akash.network/docs/getting-started/how-funding-works/)
- New work refused with HTTP 402. — [Vercel Sandbox pricing](https://vercel.com/docs/sandbox/pricing)
- A negative buffer sized by average daily spend. — [Vast billing reference](https://docs.vast.ai/guides/reference/billing.md)
- A hard limit takes workloads offline; warnings at 75/90/100%. — [Railway usage limits](https://docs.railway.com/reference/usage-limits)
- Metering built so errors favor the customer: "can only result in under-billing, never over-billing". — [Blaxel metering blog](https://blaxel.ai/blog/stop-paying-for-idle-how-we-built-per-second-metering-for-blaxel-sandboxes)
- Storage keep periods: 30/60/90 days by plan (Railway); snapshots expire 30 days after last use by default (Vercel). — [Railway plans](https://docs.railway.com/reference/pricing/plans); [Vercel Sandbox pricing](https://vercel.com/docs/sandbox/pricing)
- VPS ladder: hold → power off → delete. — [DigitalOcean late payments](https://docs.digitalocean.com/platform/billing/late-payments/)
- Host payouts: weekly, $20 minimum, verified identity. — [Vast host payment](https://docs.vast.ai/host/payment.md)

### Inferences
Recommended design (all inference, built from the findings above):

1. **Meters to charge**
   - Sandboxes: vCPU-minutes and GiB-minutes on what is provisioned. Keep the existing per-minute ledger; per-second is not needed. Later, "active CPU" pricing could be a selling point for agents that mostly wait.
   - Apps: keep the "unit" bundle (Render and Fly sell presets too), but derive its price from the same vCPU and GiB rates so the products match.
   - VPS: hourly with a monthly cap (for example 672 hours, like DigitalOcean). A stopped VPS pays for disk only.
   - Storage: snapshots and stopped or paused disks per GB-month, with a small free allowance (Fly: first 10 GB of snapshots free; Daytona: first 5 GiB of disk free) and a default snapshot expiry (Vercel: 30 days after last use).
   - Egress: per GB above a free allowance. Home internet links make egress the scarcest thing a host gives, so pass part of the egress charge to hosts.
   - Public IPs and gateways: a flat monthly fee (Fly charges $2/month for a dedicated IPv4; Northflank $15/month per egress gateway).
2. **Money in**
   - A prepaid wallet; credits pegged to money (for example 1,000 credits = $1, as at Hyperbrowser).
   - Minimum top-up about $5–10 (SaladCloud $5; RunPod "as little as $10").
   - Auto-recharge with a threshold and an amount, retried at most once an hour (RunPod).
   - Free credit kept in its own balance, spent first, not usable for VPSs, public IPs or gateways, and never paid out to hosts.
   - Purchased credit expires after 12 months (SaladCloud, Hyperbrowser). Spent credit is not refunded; unspent card credit can be refunded on request (Vast.ai, Linode).
   - Choice of payment processor: see `payments_pakistan.md`.
3. **Zero-balance rules by workload**
   - Before start: require a reserve (for example one hour of the requested size), or refuse with HTTP 402 and a machine-readable code that the SDK and MCP server pass through.
   - Sandboxes at zero: stop at once (they are throwaway and restore from snapshots in about 0.5 s); keep the last snapshot for 7–30 days.
   - Apps at zero: stop serving after a small buffer and show a "paused for billing" page (like Vercel's 503); keep volumes for 30 days.
   - VPS at zero: hold (no new resources) → after a buffer of about one day's average spend, power off → keep disks 14–30 days with an email at each step → delete. Do not power back on automatically after payment.
   - Hosts: stop earning on a lease the moment it stops.
4. **Warnings**: email and in-app notices at 50/75/90/100% of any budget, and when the balance drops below about 3 days and 1 day of average spend; a webhook on the same events; a final email when work is stopped.
5. **Budgets**: a monthly cap per project with a hard-stop switch, plus a separate cap for agent and sandbox spend (Railway keeps agent caps separate).
6. **Abuse checks**
   - New accounts: small free credit, no outbound internet or only a narrow allow-list, low concurrency, a per-hour spend cap.
   - After a card check or the first paid top-up: full internet and higher limits.
   - Limits grow with real money paid in the last 30 days; promotional credit does not count.
   - Ban crypto mining in the terms, and watch for long runs at full CPU on free accounts.
   - Ban chargebacks for correctly billed usage, and ban repeat accounts.
   - Hosts: identity check before the first payout, weekly payouts, a $20 minimum, and earnings held long enough to absorb card disputes.

### Gaps
- No public data on what share of sandbox revenue comes from storage or egress, so the right free allowances are guesses.
- No source compares dispute or refund rates between platforms that charge for CPU and those that do not.
- Payment processing for a Pakistan-based company is outside this note (see `payments_pakistan.md`).
