# Usage metering, credit ledger and balance enforcement for a pay-as-you-go cloud (as of December 2026)

Research date: 2026-12-26. Primary sources (vendor docs, engineering blogs, postmortems, GitHub repos) are preferred; secondary sources are flagged. "Inferences" are the researcher's own engineering conclusions for a Go + PostgreSQL control plane with a `leases` table and a `credit_ledger` table, a one-minute meter loop, community machines that report late or twice, and workloads ranging from long-running VPSs/apps to seconds-long Firecracker sandboxes.

## 1. Metering architecture: leases vs usage events, idempotency, late/duplicate/out-of-order reports, clock skew, reserved vs used, rounding

### Takeaway
Event-pipeline engines (Stripe meters, Lago, OpenMeter, Flexprice) all rest on the same three rules: every usage record carries a client-made unique ID, the system accepts records only inside a time window, and handlers never assume arrival order. For workloads priced on *allocated* resources (which is how E2B, Fly.io, Vast.ai, RunPod and AWS price compute), the control plane's own lease start/stop records are a simpler and safer billing source than samples reported by hosts. Rounding drift is avoided by keeping full precision and rounding once (per invoice line, or cumulatively per lease), never per tick.

### Cited Findings
**Usage events, idempotency keys and acceptance windows**
- Stripe meter events carry an `identifier`; Stripe "will enforce uniqueness within a rolling 24 hour period" and rejects repeats with `duplicate_meter_event`. The event timestamp "must be within the past 35 calendar days or up to 5 minutes in the future". The v2 endpoint supports up to 1,000 events/second in live mode, and returns HTTP 409 `too_many_concurrent_requests` ("Cannot create multiple usage events for the same customer, meter concurrently"). Events are "processed asynchronously, so they may not be immediately reflected in aggregates or on upcoming invoices." — [Stripe API: create meter event](https://docs.stripe.com/api/v2/billing/meter-events/create?api-version=2026-12-16.preview); [Stripe API: Meter Events](https://docs.stripe.com/api/v2/meter-events)
- Stripe's high-throughput meter event stream accepts up to 10,000 requests/second, up to 100 events per request, using session tokens valid for 15 minutes. — [Stripe API: async meter events](https://docs.stripe.com/api/v2/billing/meter-event-sessions/create-async); [Stripe API: Meter Event Streams](https://docs.stripe.com/api/v2/meter-event-streams)
- Metronome (now Stripe) requires a unique `transaction_id` per event and a timestamp within the last 34 days. — [Stripe docs: migrate to Metronome, test and deploy](https://docs.stripe.com/billing/subscriptions/usage-based/migrate-to-metronome/test-and-deploy)
- Lago deduplicates usage events by `transaction_id` ("retrying an event does not bill it twice") and rejects a whole batch if one event is invalid. On its ClickHouse event store, dedup is on `transaction_id` + `timestamp`. — [Lago GitHub README](https://github.com/getlago/lago?tab=readme-ov-file); [Lago self-hosted Docker docs](https://getlago.com/docs/guide/lago-self-hosted/docker)
- OpenMeter accepts CloudEvents, publishes them to Kafka, and a Go Kafka consumer "validates events and ensures consistent deduplication and exactly-once inserts into ClickHouse". — [OpenMeter: How it works](https://openmeter.io/docs/metering/events/how-it-works). But in the open-source architecture "Event deduplication is disabled by default and uses an in-process memory store unless the Redis driver is configured." — [OpenMeter: Architecture](https://openmeter.io/docs/open-source/architecture)
- Flexprice treats raw events as the source of truth, keeps them "for replay", stores them twice (an immutable raw table and an enriched table), and is "idempotent on event ID, so retries and replays converge to the same state". — [Flexprice architecture docs](https://docs.flexprice.io/docs/getting-started/architecture). Its contributor rules say: "All event handlers MUST be idempotent", "do not assume arrival order; use event timestamps, not insertion order", every consumer must be "safe to retry", and "any new aggregation must handle historical events correctly". — [Flexprice AGENTS.md](https://github.com/flexprice/flexprice/blob/main/AGENTS.md)
- Modern Treasury: the client generates the idempotency key *outside* the retry loop; the ledger stores keys for 24 hours and returns the stored response on a repeat; "It's the client's responsibility to ensure that no request that moves money is retried past a 24-hour period." — [Modern Treasury: How to Scale a Ledger, Part VI](https://www.moderntreasury.com/journal/how-to-scale-a-ledger-part-vi)
- Brandur Leach (Stripe-style idempotency in Postgres): split a request into "atomic phases" (local DB work in one transaction) between "foreign state mutations" (calls to other systems); upserting the idempotency key is its own phase; every foreign mutation is its own phase; store a "recovery point" on the key row so a retry resumes where it failed. Emitting to Kafka counts as a foreign mutation, not part of a DB transaction. — [brandur.org: Implementing Stripe-like Idempotency Keys in Postgres](https://brandur.org/idempotency-keys)
- Airbnb's Orpheus library: Pre-RPC (record request in DB) / RPC (network call, no DB) / Post-RPC (record response in DB, no network); classify errors as retryable (5xx, network) or non-retryable (4xx, validation); request payloads must never change between retries; each request takes a row lock on its idempotency key as an expiring "lease" whose expiry is longer than the RPC timeout; clients must persist the key before calling. — [Airbnb Engineering: Avoiding Double Payments in a Distributed Payments System](https://medium.com/airbnb-engineering/avoiding-double-payments-in-a-distributed-payments-system-2981f6b070bb)

**Interval (heartbeat/scrape) metering and "settled" windows**
- OpenMeter's Kubernetes collector scrapes the Kubernetes API every 15 s by default (minimum 1 s) and emits one CloudEvent per pod per interval with `duration_seconds` plus CPU/memory/GPU *requests and limits*, normalized "to a second ... similar to how AWS EC2 pricing works". Its preset gives each event a fresh `uuid_v4()` id. The docs note the trade-off: a lower scrape interval is more accurate but produces more events; a higher interval "might lead to less accurate metering". — [OpenMeter: Kubernetes collector](https://openmeter.io/docs/collectors/kubernetes); [OpenMeter collector preset config](https://github.com/openmeterio/openmeter/blob/main/collector/benthos/presets/kubernetes-pod-exec-time/config.yaml)
- Temporal Cloud's pipeline: cells write raw usage to object storage → a worker aggregates hourly → a scheduled workflow "reads deduplicated metering data for an hour that has settled and converts it into billable quantities". — [Temporal: migrating Temporal Cloud's billing store to ClickHouse (Aug 2026)](https://temporal.io/blog/migrating-temporal-clouds-billing-store-to-clickhouse)
- Akash (decentralized compute marketplace): a lease "locks in pricing"; escrow "pays provider per block (~6 seconds)"; escrow accounts exist so time-based payments happen "without block-by-block micropayments". — [Akash: Deployments & Lifecycle](https://akash.network/docs/learn/core-concepts/deployments/); [Akash marketplace spec](https://github.com/akash-network/docs/blob/master/other-resources/marketplace.md)

**Clock skew and ordering**
- TigerBeetle specifies pending-transfer timeouts as intervals, not absolute timestamps, "because this is more robust to clock skew between the cluster and the application". — [TigerBeetle: Transfer reference](https://docs.tigerbeetle.com/reference/transfer/)
- Stripe: "Snapshot events record `created` in seconds, so distinct events can share a timestamp. Don't use `created` to determine event order ... Track event IDs to identify duplicate deliveries instead." — [Stripe: webhooks](https://docs.stripe.com/webhooks)
- pgledger separates `event_at` (when the real-world event happened) from `created_at` (when written), and orders history by a per-account `account_version` rather than timestamps, because entries in one batch share a `created_at`. — [pgledger AGENTS.md](https://github.com/pgr0ss/pgledger/blob/main/AGENTS.md); [pgledger README](https://github.com/pgr0ss/pgledger)

**Reserved (allocated) vs actually used, and billing granularity**
- E2B bills "per second, only while a sandbox is running, based on the vCPU and RAM allocated to it"; "The rate depends on how much compute the sandbox has allocated, not on how much it actually uses"; formula `cost = (vCPU x vCPU_rate + RAM_in_GiB x RAM_rate) x seconds_running`; listed rates $0.000014/vCPU-second and $0.0000045/GiB-second; paused/killed sandboxes are not billed for compute. — [E2B: How do I calculate the price of a sandbox?](https://docs.e2b.dev/faq/calculate-sandbox-price); [E2B: Billing & limits](https://docs.e2b.dev/billing)
- Modal charges `max(request, actual)` for CPU and memory, with a minimum request of 0.125 cores and 128 MiB; "You are charged for requested resources for the lifetime of your Sandbox, regardless of whether the resources are being used." — [Modal: Sandbox resources and pricing](https://modal.com/docs/guide/sandbox-resources); [Modal pricing](https://modal.com/pricing)
- Fly.io: started Machines are "billed per second that they're running" on a CPU/RAM preset plus extra RAM; stopped/suspended Machines pay for root filesystem at $0.15/GB/month, per second; volumes are pro-rated hourly and billed whether attached or not. — [Fly.io Billing](https://docs.fly.io/about/billing)
- AWS EC2 On-Demand: per-second billing with a 60-second minimum for Linux/Windows/RHEL/Ubuntu; per-hour for SUSE. — [AWS Decision Guide: EC2 purchasing options](https://docs.aws.amazon.com/decision-guides/latest/decision-guides/ec2-purchasing-options-aws-how-to-choose.html)
- Vast.ai (host marketplace): GPU rental billed per second while active; storage billed per second whenever the instance exists, including stopped; bandwidth per byte; "You are not charged active rental or storage costs for instances that are currently offline." — [Vast.ai Billing](https://docs.vast.ai/guides/reference/billing)
- RunPod: compute and storage billed per second; "Billing runs every 5 minutes"; "You are not charged for storage when the host machine is unavailable." — [RunPod Billing overview](https://docs.runpod.io/accounts-billing/billing); [RunPod Pods pricing](https://docs.runpod.io/pods/pricing)
- Railway meters sampled actual memory (GB-minutes). In an Aug 2026 support thread, staff said a flat memory line on the graph "is a display artifact: the metrics API repeats the last sample after a stop. Billing didn't use it." — [Railway Central Station thread](https://station.railway.com/questions/railway-platform-technical-failure-causi-6356c6f0)

**Rounding and precision**
- Paid.ai keeps per-unit prices exact, multiplies at full precision, and "rounds only once, when the charge becomes an invoice line" (half up); "rounding each signal's charge would compound the error a million times a month." — [Paid docs: sub-cent pricing](https://docs.paid.ai/documentation/billing/sub-cent-pricing)
- Recurly supports up to 9 decimal places on unit prices and rounds "at the invoice line item total, not the unit price". — [Recurly: decimal pricing](https://docs.recurly.com/recurly-subscriptions/docs/decimal-pricing)
- Stripe `quantity_decimal` on invoice items supports 12 decimal places (API version 2026-03-25). — [Stripe changelog](https://docs.stripe.com/changelog/dahlia/2026-03-25/invoice-items-decimal-quantity). A secondary source quotes Stripe's docs: `unit_amount_decimal` takes up to 12 decimal places *in the minor unit*, and "Rounding occurs on the line item level of your invoices ... after multiplying the quantity by the decimal amount"; it shows a one-cent mismatch between per-line and per-invoice rounding. — [Acodei (secondary) on Stripe sub-cent rounding](https://www.acodei.com/blog/stripe-sub-cent-pricing-unit-amount-decimal-quickbooks)
- Lago's blog warns that rounding per line item instead of per invoice "accumulates errors" and advises defining the rule once and applying it "only at the final step". (Caution: the same post calls "round half up" "banker's rounding", which is wrong; banker's rounding is round-half-to-even, so this source is sloppy on details.) — [Lago blog: rating engine architecture](https://getlago.com/blog/rating-engine-architecture). Lago's billable metrics can apply `ceil`/`floor`/`round` with a chosen precision after aggregation. — [Lago docs: Rounding](https://getlago.com/docs/v2/guide/billable-metrics/rounding)
- Fly.io found its dashboard "truncating amounts rather than rounding (as Stripe does)", so lines could differ from Stripe by one cent (fixed Nov 2026). — [Fly.io changelog: dashboard invoice display bug](https://fly.io/changelog/we-fixed-a-dashboard-invoice-display-bug/)
- Temporal's shadow comparison caught negative usage totals: a 64-bit integer column summed in ClickHouse into an integer accumulator that overflowed for the largest accounts; fix was casting before aggregating plus a test asserting every billing query does so. It also compares floating-point sums only within a tolerance, because float addition order differs between engines. — [Temporal blog](https://temporal.io/blog/migrating-temporal-clouds-billing-store-to-clickhouse)

### Inferences
- **Keep lease (interval) metering as the billing source for everything that is priced on allocation: apps, VPSs, disks/snapshots, cron runs and sandboxes.** The control plane already knows what it allocated; hosts only need to report state *transitions* (started, stopped, gone). This avoids the weakness of scrape/heartbeat metering seen in the OpenMeter collector design: a missed scrape is lost usage, and two collectors double-count. Sandboxes fit the same model (one lease per sandbox); the create API call itself is the "start event".
- **Never bill on usage numbers measured by community hosts.** The host is the payee, so it has a reason to inflate. Allocation pricing (E2B, Fly, Vast, RunPod, Akash all price what was allocated/leased) is verifiable from control-plane records. If CPU is charged, charge allocated vCPU (E2B formula) rather than measured CPU; if "actual usage" pricing is wanted later, use Modal's `max(request, actual)` with measurements from a path the host cannot forge.
- **Agent reports: make them idempotent state transitions.** Give each instance an `epoch` (bumped on every reschedule/move) and a per-epoch monotonic `seq`; store raw reports append-only with primary key `(instance_id, epoch, seq)`; ignore any report whose `(epoch, seq)` is not newer than what is stored. Use the control plane's receive time for billing; keep the agent's own clock only as advisory data (WSL2 home PCs can have bad clocks).
- **Offline machines:** follow Vast.ai/RunPod: when heartbeats stop past a grace, stop charging the consumer *and* stop paying the provider for that period. Record these "unknown" gaps explicitly so support can explain them.
- **Settlement lag for late reports:** bill only up to `now() - lag` (Temporal waits for "an hour that has settled"; a small team could use 1-2 minutes for leases). A stop report that arrives after billing passed the stop time should create a *correction* (refund) transaction, not edit history.
- **Granularity:** per-minute rounding-up is fine for VPSs but badly overcharges sandboxes that live seconds (a 10-second sandbox billed as a full minute pays 6x). Bill sandboxes per second (E2B, Modal, Fly, Vast, RunPod all do), optionally with a small minimum like AWS's 60 s.
- **Rounding without drift (cumulative billing):** store per lease `billable_ms` (sum of online time) and `billed_amount`. Each tick: `billable_ms += online_ms_this_tick`; `due = floor(rate_millicredits_per_hour × billable_ms / 3_600_000)`; post `delta = due − billed_amount`; set `billed_amount = due`. The error over the whole lease is then below one millicredit, no matter how many ticks. Do the provider share the same way (`provider_due = floor(due × share_bps / 10000)`, post the delta), so the split cannot drift either.
- **Idempotent meter loop:** today one transaction moves `billed_until` for everything. Better: one small transaction per lease (or per small batch), each guarded by a unique idempotency key such as `meter:<lease_id>:<tick_end_unix>`; a crash or double-start cannot double-charge, and one hot user account cannot hold locks for the whole loop.
- **Integer types:** keep millicredits (or microcredits for per-second sandbox rates) in `bigint`; compute `rate × ms` with overflow checks in Go (or in SQL `numeric`), since Temporal's overflow shows sums are where integers break.

### Gaps
- No primary source found on how Fly.io, Railway or Render implement their meters internally (lease state vs event streams); only their public billing rules.
- No data found on typical clock drift of WSL2 hosts after sleep/hibernate; not researched here.
- Stripe's exact rounding direction for line amounts below a half cent is not shown in the secondary source; verify in Stripe test mode if Stripe invoicing is used.

## 2. Ledger design: double-entry for credits, immutability and reversals, materialized balances vs SUMs, locking, precision, promo vs paid credits, consumption order, provider earnings

### Takeaway
Use a real double-entry ledger in PostgreSQL: immutable entries grouped into balanced transactions, corrections only by new reversing transactions, and a balance column on each account row updated in the same transaction (locked in a fixed order), with the SUM of entries kept as an audit check. Model credits as "grants/blocks" with expiry and cost basis (Orb/Lago/Stripe all do), spend them in a fixed order (scoped → soonest-expiring → promotional before paid → oldest first), and keep machine-owner earnings in separate accounts that promotions can never reach.

### Cited Findings
**Immutability and double entry**
- Modern Treasury: "While mutating a balance directly is more efficient and simpler to implement, it's more accurate to store immutable" entries; "Mutating balances directly creates a system that is prone to errors, as it becomes non-trivial to detect and reconcile inaccuracies." — [Modern Treasury: Accounting for Developers](https://www.moderntreasury.com/ebooks/accounting-for-developers)
- Modern Treasury's ledger guarantees: built on "an immutable, append-only log" from which "any previous state can be reconstructed" via `effective_at` timestamps and account version numbers; every transaction has "at least two entries, one debit and one credit" and "debits and credits equal each other, per currency". — [Modern Treasury: How to Scale a Ledger, Part V](https://www.moderntreasury.com/journal/how-to-scale-a-ledger-part-v)
- Modern Treasury models posted, pending and available balances from five fields (`posted_debits`, `posted_credits`, `pending_debits`, `pending_credits`, `normal_balance`); for a credit-normal account, available = `posted_credits − pending_debits`. Only *pending* entries can be replaced (via `discarded_at`); posted entries are permanent. — [Modern Treasury: How to Scale a Ledger, Part II](https://www.moderntreasury.com/journal/how-to-scale-a-ledger-part-ii)
- Stripe's internal Ledger is "an immutable log of events. Transactions previously published into Ledger cannot be deleted or modified"; corrections are made by reverting and reprocessing, through tooling with "a two-phase review and commit". — [Stripe: Ledger, Stripe's system for tracking and validating money movement](https://stripe.dev/blog/ledger-stripe-system-for-tracking-and-validating-money-movement)
- TigerBeetle: "Transfers are immutable. They are never modified once they are successfully created"; "There is at most one Transfer with a particular id"; amounts are 128-bit unsigned integers. — [TigerBeetle: Transfer reference](https://docs.tigerbeetle.com/reference/transfer/); [TigerBeetle: Account reference](https://docs.tigerbeetle.com/reference/account/)

**Materialized balances, locking and performance in PostgreSQL**
- Modern Treasury caches account balances because summing entries is O(n); the *current* balance cache "needs to be updated synchronously" when entries are written because "a correct implementation of balance locking relies on a single database row containing the most up-to-date balance"; updates are done as atomic increments by the database to avoid stale reads. — [Modern Treasury: Part VI](https://www.moderntreasury.com/journal/how-to-scale-a-ledger-part-vi)
- Modern Treasury chose optimistic locking (a `lock_version` on a separate one-to-one "ledger account version" row, touched on each new entry) so reads are not blocked by writes; clients may pass the expected version and the write fails if it changed. — [Modern Treasury: Designing the Ledgers API with Concurrency Control](https://www.moderntreasury.com/journal/designing-ledgers-with-optimistic-locking)
- pgledger (pure-PostgreSQL ledger): accounts hold `balance`, `version` and optional balance constraints (`allow_negative_balance`, `allow_positive_balance`); each transfer writes two entries recording previous and current balance and the account version; "Accounts lock in sorted ID order to prevent deadlocks"; idempotency keys are a table with primary key `(idempotency_key, request_index)`. — [pgledger AGENTS.md](https://github.com/pgr0ss/pgledger/blob/main/AGENTS.md); [Paul Gross: Ledger Implementation in PostgreSQL](https://www.pgrs.net/2025/03/24/pgledger-ledger-implementation-in-postgresql/)
- pgledger benchmarks on a laptop with stock PostgreSQL: ~10,600 transfers/s with low contention and ~7,600/s with 10 hot accounts (PG17, May 2025); README figures ~13,600/s and ~9,300/s (PG18); ~743–774 bytes per transfer; ~1,600 transfers/s against a free Neon database over the internet. — [Paul Gross: A Ledger In PostgreSQL Is Fast!](https://www.pgrs.net/2025/05/16/pgledger-in-postgresql-is-fast/); [pgledger README](https://github.com/pgr0ss/pgledger)

**Credits as blocks/grants: expiry, cost basis, consumption order**
- Orb: a credit balance is a set of blocks, each with `amount`, `expiry_date` and optional cost basis; "$0 cost basis" credits are "promotional" with no revenue impact; non-zero cost basis credits "will be recognized as revenue when applied to usage". Deduction order: (1) license allocations, (2) blocks scoped to specific items, (3) soonest-expiring, (4) zero/no cost basis before paid, (5) earliest created (FIFO), so "Free/trial credits are consumed before paid credits". — [Orb: Configure prepaid credits](https://docs.withorb.com/product-catalog/prepurchase)
- Orb ledger entry types: `increment` (always creates a new block), `decrement`, `expiration_change`, credits expiry, `void` (with `void_reason` e.g. `refund`, no revenue impact), `amendment` (undo a decrement). A usage deduction may span blocks, giving one ledger entry per block; daily usage per price/invoice/block is grouped into one entry; "By default, the customer's total credit balance in Orb can be negative as a result of a decrement." — [Orb: Fetch customer credits ledger](https://docs.withorb.com/api-reference/credit/fetch-customer-credits-ledger); [Orb: Create ledger entry](https://docs.withorb.com/api-reference/credit/create-ledger-entry)
- Lago wallets: up to 6 active wallets per customer; priority 1–50 (1 first); within equal priority the soonest-expiring wallet goes first, wallets without expiry after those with one, then oldest first; a wallet has `paid_credits` and `granted_credits`; "Free credits are added to the customer's wallet instantly, while purchased credits are added to the wallet when payment is confirmed"; a credit has a set money value (`rate_amount`, e.g. 1 credit = $5); on expiry "all the remaining credits are automatically voided". — [Lago: Prepaid credits and wallets](https://getlago.com/docs/guide/wallet-and-prepaid-credits/overview). Lago "rounds top-up credits so that their value falls on a whole cent". — [Lago: Top-up and void credits](https://getlago.com/docs/guide/wallet-and-prepaid-credits/wallet-top-up-and-void)
- Stripe credit grants: `category` is `paid` or `promotional` ("for tracking purposes and isn't displayed to the customer"); `priority` 0 (highest) to 100, default 50; optional `expires_at`; applicability limited to metered prices. Billing credits apply "at finalization, after discounts and before taxes"; voiding an invoice reinstates applied credits, a credit note does not. — [Stripe API: create a credit grant](https://docs.stripe.com/api/billing/credit-grant/create); [Stripe: Customer invoice balance](https://docs.stripe.com/billing/customer/balance)
- Flexprice models `Wallet` ("prepaid credit balance") and `CreditGrant` ("prepaid or promotional"), with expiry and threshold top-ups. — [Flexprice AGENTS.md](https://github.com/flexprice/flexprice/blob/main/AGENTS.md); [Flexprice README](https://github.com/flexprice/flexprice/blob/main/README.md)

**Marketplace-side accounts**
- Akash keeps a `DeploymentAccount` per deployment and a `LeaseAccount` per lease; providers "can withdraw anytime"; unused escrow is refunded on close. — [Akash: Application layer (escrow module)](https://akash.network/docs/node-operators/architecture/application-layer/)

### Inferences
- **Today's `credit_ledger` is single-entry per user** (a debit row for the consumer and a credit row for the owner, not tied together, and no platform account). Moving to balanced transactions makes "credits are never created or destroyed" checkable with one query, and lets the platform take a cut (consumer pays X, owner earns Y, platform revenue X − Y).
- **Suggested account kinds** (all in one `CREDIT` currency): `customer_paid` (purchased credits; a liability), `customer_promo` (granted credits), `provider_earned` (owner earnings, payable), `platform_revenue`, `platform_promo_expense` (funds promo grants), `platform_breakage` (expired paid credits), `payment_clearing` (money received but not yet turned into credits; must return to zero), `holds` (reserved), `chargeback_loss`, `payout_clearing`. Money (rupees/dollars in minor units) lives in `payments`/`payouts` tables; the ledger stays in credits with a fixed credit price, like Lago's `rate_amount`.
- **Promotional vs purchased vs earned:** store promo credits as grants with `cost_basis = 0` and `cashable = false`; spend promo first (Orb's order) so paid credits, which are refundable money, are preserved. Owner earnings sit in `provider_earned` and are never spendable by default; if owners may spend earnings, require an explicit transfer transaction (`provider_earned → customer_paid`). Payouts may only debit `provider_earned`, never promo-sourced grants.
- **Balance storage:** keep `posted_balance`, `held_amount` and `version` on the account row (Modern Treasury, pgledger), update them in the same transaction as the entries, lock accounts in ascending ID order (pgledger's deadlock rule), and store `balance_after` + `account_version` on each entry so history is explainable. Keep the SUM only as a nightly audit, not the hot path. pgledger's numbers (thousands of transfers/second on a laptop, ~750 bytes each) suggest PostgreSQL is enough for a small cloud for years, provided the meter writes one transaction per lease per tick rather than per event.
- **Optimistic vs pessimistic:** for balance checks that must never overspend, a conditional atomic `UPDATE ... WHERE posted_balance - held_amount >= :amount` (or `SELECT ... FOR UPDATE`) on the account row is simpler for a small team than optimistic version retries; Modern Treasury's optimistic design mainly serves read-heavy APIs.
- **Reversals:** never UPDATE/DELETE entries (revoke those privileges from the app role and add a trigger). A wrong charge is fixed by a new transaction with `reverses_id` pointing at the original (Stripe's "revert and reprocess"; Orb's `amendment`/`void`).

### Gaps
- Accounting and tax treatment of prepaid credits and marketplace payouts in Pakistan (deferred revenue, withholding tax on payouts to owners, breakage recognition) was not researched; needs a local accountant.
- No benchmark found for PostgreSQL hot-row contention when one user creates hundreds of sandboxes per second (pgledger's 10-hot-account test is the closest data point).

## 3. Real-time enforcement: stopping at zero without running far negative

### Takeaway
Every engine reviewed says the same thing: balance numbers and alerts are not a spending cap, and a hard limit must be enforced in the application's own create/run path. The proven pattern is a reservation ("hold", "pending transfer", "escrow"): reserve the worst-case cost before work starts, check available = balance − holds atomically, settle the actual amount at the end and release the rest, with holds that expire on their own. Long-running workloads add a minimum runway at create time, staged warnings, then stop compute at zero while keeping (and still charging) storage for a grace period before deletion.

### Cited Findings
**Reservation primitives**
- TigerBeetle two-phase transfers: a pending transfer reserves its amount in `debits_pending`; it is later posted (fully or partially; "the remainder is restored"), voided, or it expires after a timeout. It is "pessimistic": if reserving would break the balance rule (`debits_pending + debits_posted + amount > credits_posted`), the pending transfer fails immediately. Posting/voiding is a new transfer referencing `pending_id`, and a pending transfer resolves at most once; expired transfers cannot be posted. — [TigerBeetle: Two-phase transfers](https://docs.tigerbeetle.com/coding/two-phase-transfers/); [TigerBeetle: Account](https://docs.tigerbeetle.com/reference/account/); [TigerBeetle: Transfer](https://docs.tigerbeetle.com/reference/transfer/)
- TigerBeetle's rate-limit recipe uses pending transfers with timeouts that are never posted, so reserved balance returns automatically when they expire. — [TigerBeetle: Rate limiting recipe](https://docs.tigerbeetle.com/coding/recipes/rate-limiting/)
- Akash: the tenant funds an escrow when creating a deployment; the provider is paid per block from it; when escrow "hits zero" the lease closes automatically, "containers stop immediately", lease status `insufficient_funds`; Akash recommends funding a buffer above expected cost; the managed console tops escrow up from account credits. — [Akash: Deployments & Lifecycle](https://akash.network/docs/learn/core-concepts/deployments/)

**What platforms do at zero**
- RunPod: "To deploy a new Pod, your account must have at least one hour's worth of credits for your selected configuration"; billing runs every 5 minutes; "When your balance reaches $0, Runpod automatically stops all of your running Pods" (Pods without a network volume are terminated and their data is lost); storage keeps accruing and volumes may later be terminated; default account spend limit $80/hour; low-balance emails daily; auto-pay attempts "limited to once per hour". — [RunPod: Billing overview](https://docs.runpod.io/accounts-billing/billing); [RunPod: Pods pricing](https://docs.runpod.io/pods/pricing)
- Vast.ai: prepaid credits; at $0 "Your instances are stopped automatically"; disk storage is still billed "even if your balance is negative"; a grace period before deletion whose length "is calculated based on your account's average daily spend"; with a saved card the negative balance is charged automatically, without one "Your instances and stored data will be destroyed"; balances update "about once every few seconds"; Vast recommends a low-balance warning at ~75% of the auto-billing threshold. — [Vast.ai: Billing](https://docs.vast.ai/guides/reference/billing); [Vast.ai: Notifications](https://docs.vast.ai/guides/reference/notifications)
- Railway: optional soft limit (email only) and hard limit; emails at 75% and 90% of the hard limit; at 100% "all your workloads will be taken offline"; stored bucket data is still billed; raising the limit redeploys stopped services automatically. — [Railway docs: Cost Control](https://docs.railway.com/pricing/cost-control); [Railway: Usage limits](https://railway.com/features/usage-limits)
- Vercel checks spend "every few minutes", so actions "can trigger several minutes after your spend reaches the budget amount"; pausing "is not instantaneous"; storage charges continue while paused; paused projects must be resumed manually; alerts at 50%, 75%, 100%. A Dec 12, 2026 update repeats that "spending can exceed your budget". — [Vercel: Spend Management](https://vercel.com/docs/spend-management); [Vercel changelog: hard caps](https://vercel.com/changelog/improved-hard-caps-for-spend-management)

**Engines: balance ≠ cap**
- Lago: "The ongoing balance is not a spending cap. Two concurrent requests can read the same balance and both proceed, and the balance can go below zero. To enforce a hard limit, authorize the work in your application before it starts." Without the premium real-time add-on the ongoing balance refreshes "on a periodic cycle"; with it, "from under a second to a few seconds" after an event, and only for some aggregation types. — [Lago: Real-time usage](https://getlago.com/docs/guide/events/real-time-usage); [Lago: wallets](https://getlago.com/docs/guide/wallet-and-prepaid-credits/overview)
- Flexprice: a per-customer aggregation "fires at most once per customer per minute" and drives low-balance alerts and auto top-ups; "The common pattern is for customers to maintain a simple `has_balance` flag per customer in their own Redis ... Flexprice is never in the critical path"; balance-check objective P95 < 500 ms. — [Flexprice architecture](https://docs.flexprice.io/docs/getting-started/architecture)
- Orb: when credits run out, "excess usage ... will be charged at the end of the month on the invoice"; to block usage instead, configure `customer.credit_balance_depleted` / `credit_balance_dropped` webhooks; if a balance crosses a threshold and quickly recovers, Orb "may emit only the final (recovered) state". — [Orb: prepaid credits](https://docs.withorb.com/product-catalog/prepurchase); [Orb: Balance alerts](https://docs.withorb.com/usage-alerting/balance-alerts)
- Stripe billing credits are applied at invoice finalization, not in real time. — [Stripe: Customer invoice balance](https://docs.stripe.com/billing/customer/balance)

**Failure-mode policy**
- Twilio's 2013 incident: with balances wiped to zero and the store read-only, every billable action triggered an auto-recharge; afterwards Twilio added fail-safes "so that if billing balances don't exist or cannot be written, the system will not suspend accounts or charge credit cards". — [Twilio: Billing incident post-mortem](https://www.twilio.com/en-us/blog/company/communications/billing-incident-post-mortem-breakdown-analysis-and-root-cause-html)
- Netlify's policy (Feb 2024) was "to not shut down free sites during traffic spikes that doesn't match attack patterns, but instead forgiving any bills from legitimate mistakes after the fact"; a Vercel employee replied that a Vercel hobby site over its included usage "will be paused automatically". — [Hacker News: Netlify $104k bill thread](https://news.ycombinator.com/item?id=39520776)
- Fly.io says an open-ended automatic forgiveness policy "is, with iron certainty, going to be used overwhelmingly" by crypto miners, so it rolled forgiveness out only to customers with support contracts. — [Fly.io: Accident Forgiveness](https://fly.io/blog/accident-forgiveness/)

### Inferences
- **Sandboxes (short, bursty, API-created): hold the maximum cost at create time.** `max_cost = rate_per_second × max_lifetime_seconds` (the sandbox's timeout, at most one hour). In one transaction: `UPDATE ledger_accounts SET held_amount = held_amount + :max_cost WHERE id = :acct AND posted_balance - held_amount - :max_cost >= min_balance RETURNING id` (zero rows means "insufficient credits", HTTP 402), insert the hold with `expires_at = now() + max_lifetime + grace`, insert the lease. Because the check and the reservation are one atomic row update, 100 parallel creates can never reserve more than the balance (the conditional UPDATE serializes on the account row; pgledger-style numbers say this is fast enough). At sandbox end: post the actual per-second cost (a partial "post" in TigerBeetle terms) and release the rest. Extending a sandbox's timeout must first extend its hold. A sweeper stops any sandbox whose hold expired and voids the hold.
- **Long-running apps/VPSs: minimum runway + rolling hold.** At create, require available ≥ N hours of the workload's burn rate (RunPod uses one hour). Each meter tick, keep a hold covering the next few minutes of burn (a rolling "escrow", like Akash) so a user cannot start many VPSs on the same small balance. Compute `runway = available / total_burn_rate` and warn at fixed runway points (e.g., 24 h, 1 h) and at percentage points (Railway 75/90/100%, Vercel 50/75/100%).
- **At zero:** stop compute (stop charging compute and stop paying the owner), keep disks and snapshots, keep charging storage into a bounded negative "storage-only overdraft", and delete after a published grace period (Vast sizes it by past spend; a flat 7 days is simpler). Restart automatically when the balance is topped up (Railway) rather than requiring manual resume (Vercel).
- **Bound the overshoot:** worst-case negative ≈ burn rate × (meter interval + stop-command latency). With a one-minute loop this is about one minute of burn for an online host. If the host is offline and does not receive the stop command, the control plane should still *stop charging* at the decision time; the platform eats the cost of the unreachable workload, not the user.
- **Spend-rate cap:** add a per-account maximum burn rate (RunPod: $80/hour default) and a maximum number of concurrent sandboxes per account, raised with payment history. This limits fraud (Fly's crypto-miner point) and runaway agent loops.
- **Fail closed for new spend, fail open for running work:** if the ledger cannot be read or written, refuse new creates and never auto-charge cards or suspend existing workloads (Twilio's fail-safe).
- **Do not put enforcement in an external engine's webhook path:** Lago, Flexprice, Orb and Stripe all leave enforcement to the application and have refresh lags (seconds to minutes) that bursty sandbox creation would race through.

### Gaps
- No primary source found on how E2B or Modal enforce prepaid limits during a running sandbox (they mostly bill postpaid or per plan).
- No public data on what grace period or overdraft floor minimizes both bad debt and churn.

## 4. Payment integration patterns: checkout, webhooks, idempotent fulfillment, reconciliation, refunds/chargebacks, receipts and tax

### Takeaway
Credits should be granted only from a verified, deduplicated payment-provider event (with the success page as a second, idempotent trigger), using one fulfillment function that is safe to run many times and concurrently for the same checkout. Refunds and chargebacks must claw back credits through reversing ledger transactions, which can push a balance negative and should freeze new spending; a daily job must match provider reports against the ledger. A merchant-of-record provider (Paddle, Polar) can take tax, invoices and chargeback handling off a small team.

### Cited Findings
**Webhooks**
- Stripe retries webhook delivery "for up to three days with an exponential back off in live mode"; manual resend works up to 15 days (Dashboard) or 30 days (CLI). Stripe "doesn't guarantee the delivery of events in the order that they're generated"; endpoints "might occasionally receive the same event more than once" (log processed event IDs), and "In some cases, two separate Event objects are generated", detectable by `data.object` ID plus `event.type`. Verify the `Stripe-Signature` HMAC on the *raw* body; the libraries' default timestamp tolerance is 5 minutes; "Don't use a tolerance value of 0" (it disables the recency check); use NTP; optionally allowlist Stripe IPs; "quickly return a successful status code (2xx) before any complex logic". — [Stripe: Receive Stripe events in your webhook endpoint](https://docs.stripe.com/webhooks)
- Stripe: verify the signature before checking whether an event was already processed; if it was, return 200 to stop retries. — [Stripe: Manage webhook endpoints](https://docs.stripe.com/events/manage-webhook-endpoints)
- Paddle: `Paddle-Signature: ts=...;h1=...`; compute HMAC-SHA256 over `ts:rawBody` with the destination's secret; SDKs use a 5-second timestamp tolerance; Paddle guarantees at-least-once delivery and retries if no 200 within five seconds; dedupe on `event_id`; use `occurred_at` (not arrival time) for ordering; `notification_id` identifies each delivery attempt; failed notifications can be replayed for up to 90 days. — [Paddle: Verify webhook signatures](https://developer.paddle.com/webhooks/about/signature-verification/); [Paddle: How webhooks work](https://developer.paddle.com/webhooks/about/how-webhooks-work/); [Paddle: Handle webhook delivery](https://developer.paddle.com/webhooks/about/respond-to-webhooks/)
- Paddle checkout sequence: `transaction.paid` is "the earliest point at which you can be sure payment has been captured"; `transaction.completed` confirms Paddle finished processing. — [Paddle: How webhooks work](https://developer.paddle.com/webhooks/about/how-webhooks-work/)

**Idempotent fulfillment**
- Stripe Checkout: "Webhooks are required for fulfillment" because customers may never reach the landing page; the `fulfill_checkout` function "might be called multiple times, possibly concurrently, for the same Checkout Session" and must accept the session ID, retrieve the session (with `line_items`), check `payment_status`, fulfill, and "record fulfillment status for the provided Checkout Session"; call it from `checkout.session.completed`, `checkout.session.async_payment_succeeded`, and the landing page. — [Stripe: Fulfill orders](https://docs.stripe.com/checkout/fulfillment)
- Stripe's own best-practice guide: fulfill only when `payment_status` isn't `unpaid`, because with delayed payment methods the completed event can arrive while the session is unpaid; also handle `checkout.session.async_payment_failed`. — [Stripe best-practices skill (GitHub)](https://github.com/stripe/ai/blob/main/skills/stripe-best-practices/references/payments.md)
- Lago adds purchased credits only once the top-up invoice's payment status is `succeeded`, while free credits are added immediately. — [Lago: Top-up and void credits](https://getlago.com/docs/guide/wallet-and-prepaid-credits/wallet-top-up-and-void)

**Refunds, disputes (chargebacks)**
- Stripe: when a dispute opens, "Stripe debits the disputed amount and any applicable fee from your balance"; while it is open "you can't issue a separate refund"; customers usually dispute within 120 days of payment; merchants usually have 7–21 days to respond; the initial decision "can take 2-3 months"; late withdrawals and "late wins" can arrive weeks or months later. — [Stripe: How disputes work](https://docs.stripe.com/disputes/how-disputes-work); [Stripe: Respond to disputes](https://docs.stripe.com/disputes/responding)
- Stripe: the dispute received fee "can't be avoided" once a dispute starts, even if a refund was issued. — [Stripe Support: Dispute fees FAQ](https://support.stripe.com/questions/dispute-fees-faq)
- Stripe refund events: `refund.created`, `refund.updated`, `refund.failed`, `charge.refunded`, `charge.dispute.funds_reinstated`. — [Stripe: Refund and cancel payments](https://docs.stripe.com/refunds)
- Stripe Connect (if used for owner payouts): for destination charges, dispute amounts and fees are debited from the platform; the platform can recover by reversing the transfer to the connected account (immediately if accepting the dispute; only after losing if contesting). — [Stripe: Disputes on Connect platforms](https://docs.stripe.com/connect/disputes)
- Paddle (secondary source): a single `adjustment.created` event covers refunds and chargebacks, distinguished by `action` (`refund`, `credit`, `chargeback`, `chargeback_warning`); amounts are strings in minor units; `transaction.billed` carries an `invoice_number` (e.g. "325-10001"); `earnings` (after fees and tax) differs from `total`. — [RevPeek (secondary): Paddle webhook events field guide](https://revpeek.com/paddle-webhook-events)

**Merchant of record, tax and invoices**
- Polar describes itself as merchant of record handling "receipts, customer accounts, dunning" and "sales tax, VAT". — [Polar GitHub README](http://github.com/polarsource/polar)
- Lago does not apply taxes to credit purchases, treating them "as advance payments" (Lago's own design choice, not a legal rule). — [Lago: Top-up and void credits](https://getlago.com/docs/guide/wallet-and-prepaid-credits/wallet-top-up-and-void)

**Auto-recharge risk**
- Twilio's auto-recharge charged one customer $500 per SMS/call until the card stopped accepting charges at $3,500, because balances could not be updated after a charge. — [ACM Queue/CACM: The Network Is Reliable (Bailis & Kingsbury)](https://cacm.acm.org/practice/the-network-is-reliable/); [Twilio post-mortem](https://www.twilio.com/en-us/blog/company/communications/billing-incident-post-mortem-breakdown-analysis-and-root-cause-html)
- RunPod limits auto-pay attempts to once per hour "to prevent excessive charges". — [RunPod: Billing overview](https://docs.runpod.io/accounts-billing/billing)

### Inferences
- **Flow:** (1) user picks a credit pack → insert `payments` row (`status = created`, our `purchase_id`) → create the provider checkout with `purchase_id` in its reference/metadata. (2) Webhook handler: verify the signature on the raw body, insert `(provider, event_id)` into `payment_events` with a unique constraint (duplicate → return 200), return 2xx fast, process from a queue/outbox. (3) `fulfill(purchase_id)`: one DB transaction that re-checks the provider's payment status, moves `payments.status` from `paid` to `fulfilled` with a conditional update, and inserts a ledger transaction with idempotency key `purchase:<purchase_id>` (`payment_clearing → customer_paid` grant). The success page calls the same function. A unique key makes concurrent calls safe (Stripe's "possibly concurrently").
- **Refunds:** refund only unspent purchased credits by default (void the remaining part of that purchase's grant, like Orb's `void` with reason `refund`); if spent credits are refunded as a goodwill gesture, record it as a platform expense.
- **Chargebacks:** on dispute open, immediately debit the full purchased amount from `customer_paid` (balance may go negative), post the dispute fee to `chargeback_loss`, freeze new spending, stop auto-recharge, and keep running workloads only within the normal grace rules. If the dispute is won later (Stripe "funds reinstated"/late win), post a reversing transaction. Because disputes can arrive up to ~120 days later, consider delaying owner payouts (e.g., a hold period on `provider_earned`) for new customers.
- **Reconciliation job (daily):** pull the provider's balance transactions/payouts for the day and match each charge, refund, dispute and fee to exactly one ledger transaction; `payment_clearing` must net to zero; any mismatch pages a human. This is the payments version of Stripe's "clearing" checks.
- **Receipts/invoices:** with a merchant of record, use the MoR's invoices and numbers; if invoicing yourself, assign numbers at finalization from a per-series counter row locked `FOR UPDATE` so numbers are gapless and unique (this is a standard practice; the legal numbering rules for Pakistan were not researched).
- **Auto-recharge (if added):** at most one attempt per time window, idempotency key per attempt, never trigger from a balance read that failed (Twilio).

### Gaps
- Whether Stripe accepts Pakistan-registered businesses, and whether Paddle, Polar or Lemon Squeezy accept Pakistan-based sellers and pay out there, was not verified in this research (likely covered by a separate payment-provider study); local gateways (e.g., JazzCash, Easypaisa, Safepay) were not researched.
- Pakistani sales tax/withholding rules for digital services and for payouts to machine owners were not researched.
- Legal invoice-numbering requirements were not researched.

## 5. Open-source and hosted billing/metering engines (Dec 2026) and build vs embed

### Takeaway
No engine reviewed gives a hard real-time spending cap, and none of the reviewed docs describe a two-sided marketplace that pays machine owners from usage; the open-source ones also bring heavy infrastructure (Kafka, ClickHouse, Temporal, Sidekiq/Redis) or put key prepaid features behind paid editions. For a 2–4 person team the recommendation is to **build** the ledger, holds and lease meter in the existing Go + PostgreSQL control plane, and to **buy** only payments/tax/invoicing (preferably a merchant of record). Revisit an engine (OpenMeter is the best fit for Go and has an Apache license) only if they later meter per-request usage at high volume or need complex contracts and invoices.

### Cited Findings
**Lago**
- License AGPL-3.0 (open source); a commercial Premium edition exists. — [Lago GitHub](https://github.com/getlago/lago?tab=readme-ov-file); [Lago self-hosting overview](https://getlago.com/docs/guide/lago-self-hosted/overview)
- Stack: Rails API, Sidekiq workers and a clock process, PostgreSQL (with `pg_partman`), Redis (job queue and cache), Gotenberg for PDFs; optional ClickHouse + Kafka/Redpanda event store. The PostgreSQL event store is "validated up to ~10K events/sec". Pitfall: an organization switched to the ClickHouse store on an instance without Kafka settings "silently drops every event it receives". — [Lago: Docker self-hosting](https://getlago.com/docs/guide/lago-self-hosted/docker); [Lago: Kubernetes](https://getlago.com/docs/guide/lago-self-hosted/kubernetes); [Lago: Compatibility matrix](https://getlago.com/docs/guide/lago-self-hosted/compatibility-matrix)
- Throughput guidance: ~1,000 events/s for single REST calls, ~10,000 for batches. Premium-only items include credit notes, RBAC/SSO add-ons and activity logs. — [Lago blog: Self-hosted billing](https://getlago.com/blog/self-hosted-billing)
- Wallets with paid/granted credits, priority, expiry are core; the real-time wallet balance is a premium feature and the real-time add-on is "available on Lago Cloud upon request only"; recurring top-ups need Premium; the ongoing balance "is not a spending cap". — [Lago: wallets](https://getlago.com/docs/guide/wallet-and-prepaid-credits/overview); [Lago: Real-time usage](https://getlago.com/docs/guide/events/real-time-usage); [Lago: top-ups](https://getlago.com/docs/guide/wallet-and-prepaid-credits/wallet-top-up-and-void)

**OpenMeter (now Kong)**
- Kong announced the acquisition on Sep 3, 2025; "the project will remain open source under an Apache 2.0 license"; OpenMeter's features will be integrated into Kong Konnect. — [Kong blog: Kong acquires OpenMeter](https://konghq.com/blog/news/kong-acquires-openmeter); [OpenMeter blog: OpenMeter is joining Kong](https://openmeter.io/blog/openmeter-is-joining-kong)
- Kong's press release: Konnect integration "expected to be completed early 2026, with customer migration to the new platform scheduled for completion mid-2026". — [Kong press release](https://konghq.com/company/press-room/press-release/kong-acquires-openmeter-to-unlock-ai-and-api-monetization-for-the-agentic-era)
- OpenMeter's About page: the managed product "is offered as Konnect Metering & Billing"; the project "continues in the open under the Apache 2.0 license"; features include real-time aggregation, subscriptions, prepaid credits, entitlements, usage limits, Stripe integration. — [OpenMeter: About](https://openmeter.io/about)
- Architecture: API server, sink worker, balance worker ("Calculates entitlement and credit balances"), billing worker, notification service; dependencies Kafka, ClickHouse, PostgreSQL (source of truth), optional Redis, Svix for webhooks. Written in Go (the consumer is "written in Go"). — [OpenMeter: Architecture](https://openmeter.io/docs/open-source/architecture); [OpenMeter: How it works](https://openmeter.io/docs/metering/events/how-it-works)

**Flexprice**
- AGPLv3 open core; "the last 1% is covered under a commercial license" (`ee`); ~6,866 GitHub stars; repo created Nov 2024. — [Flexprice GitHub](https://github.com/flexprice/flexprice/); [Flexprice README](https://github.com/flexprice/flexprice/blob/main/README.md)
- Stack: Go (Gin, Ent, Uber FX), PostgreSQL, ClickHouse, Kafka, Temporal, Redis. — [Flexprice contributing architecture](https://docs.flexprice.io/docs/contributing-guide/architechture); [Flexprice AGENTS.md](https://github.com/flexprice/flexprice/blob/main/AGENTS.md)
- Credit grants (prepaid and promotional), auto top-ups, expiry; "Ongoing Balance" computed from wallet balance, current-period usage and pending invoices; recent release v2.1.61 (dated 24 Dec on the releases page) adds "serve the real-time wallet balance from aggregated usage". — [Flexprice architecture](https://docs.flexprice.io/docs/getting-started/architecture); [Flexprice releases](https://github.com/flexprice/flexprice/releases)

**Kill Bill**
- Apache 2.0; Java; MySQL, MariaDB or PostgreSQL; in production since 2010; ~5,914 stars; "no support and no SLA" for the open-source edition. — [Kill Bill GitHub](https://github.com/killbill/killbill); [Kill Bill: about open source](https://killbill.io/about-open-source-software)
- Open source covers catalog, subscriptions, usage, invoices, credits, payments, refunds and chargebacks; the commercial Aviate edition adds "Aviate Wallet" and "Aviate Metering" (prepaid credits and metering). — [Kill Bill: about open source](https://killbill.io/about-open-source-software); [killbill.io](https://killbill.io/)

**UniBee**
- AGPLv3; ~237 stars; community and enterprise editions; subscription-focused (subscriptions, invoices, billable metrics, discounts); deploys with Docker Compose including a database and Redis. — [UniBee GitHub](https://github.com/unibee-billing/unibee); [unibee.dev](https://unibee.dev/)

**Autumn**
- An "open source layer over Stripe" ("We are not a Stripe replacement"), TypeScript-first, Apache 2.0 per a June 2025 Hacker News thread; its founders said few people self-host it. — [Hacker News: Show HN Autumn (June 2025)](https://news.ycombinator.com/item?id=44365620)

**Polar**
- Apache 2.0; merchant of record; usage billing, meters, credits; Python + TypeScript; ~10,581 stars; "not accepting contributions from outside collaborators". — [Polar GitHub](http://github.com/polarsource/polar)

**Lotus**
- MIT; Django + PostgreSQL/TimescaleDB + Redpanda + Redis + Celery + Go; ~1,843 stars; GitHub shows no archive banner but the Releases section is empty and no recent release date is shown. — [Lotus GitHub](http://github.com/uselotus/lotus) (checked via fetch on 2026-12-26)

**Hosted reference points**
- Orb: credit blocks with cost basis and expiry, deterministic deduction order, real-time balance by default, negative balances allowed by default, depletion alerts/webhooks. — [Orb: prepaid credits](https://docs.withorb.com/product-catalog/prepurchase); [Orb: credits ledger](https://docs.withorb.com/api-reference/credit/fetch-customer-credits-ledger)
- Metronome: definitive agreement to join Stripe announced Dec 2, 2025; Stripe completed the acquisition Jan 2026. — [Metronome blog: Important company update](https://metronome.com/blog/important-company-update); [Stripe newsroom: Stripe completes Metronome acquisition](https://stripe.com/newsroom/news/stripe-completes-metronome-acquisition); [Stripe blog: Metronome + Stripe](https://stripe.com/blog/metronome-stripe-building-the-future-of-billing)
- Stripe Billing meters: 24-hour identifier dedup, 35-day backfill window, 1,000 events/s (10,000 req/s via streams); credit grants with paid/promotional category and priority; credits applied at invoice finalization. — [Stripe API: meter events](https://docs.stripe.com/api/v2/meter-events); [Stripe API: credit grants](https://docs.stripe.com/api/billing/credit-grant/create); [Stripe: customer balance](https://docs.stripe.com/billing/customer/balance)

### Inferences
**Recommendation: build the core, buy payments.** Reasons:
1. **The hard requirement is enforcement, and every engine leaves it to you.** Lago says its balance "is not a spending cap"; Flexprice tells users to keep their own `has_balance` flag; Orb blocks only via alerts; Stripe applies credits at invoice time. The hold/reservation check must sit inside the control plane's create path anyway, next to the scheduler, so the ledger it checks should live in the same PostgreSQL database and transaction.
2. **Two-sided marketplace.** The team must credit machine owners per lease and pay them out. The engines model seller → customer invoicing; none of the reviewed docs describe paying third-party suppliers from usage. Akash's escrow-per-lease is the closest pattern, and it is simple to build in SQL.
3. **Low event volume.** Lease metering writes one ledger transaction per lease per tick, not per request; even thousands of sandboxes is well inside pgledger-measured PostgreSQL throughput. Kafka/ClickHouse pipelines solve a volume problem this team does not have.
4. **Operations cost.** Flexprice needs PostgreSQL + ClickHouse + Kafka + Temporal + Redis; OpenMeter needs Kafka + ClickHouse + PostgreSQL (+ Redis/Svix); Lago needs Rails + Sidekiq + Redis + PostgreSQL with `pg_partman` (+ optional ClickHouse/Redpanda). Each is a second distributed system to patch, back up and debug, and a billing bug in someone else's Ruby/TypeScript codebase is hard for a Go team to fix (Autumn's founders said as much about self-hosting billing).
5. **Licensing and paywalls.** Lago, Flexprice and UniBee are AGPL; modifying them and running them as a network service brings source-sharing duties that need a legal read (Lago itself says to "review the license against how you plan to deploy"). Key prepaid features are paywalled in some (Lago real-time balance and recurring top-ups; Kill Bill's wallet and metering in Aviate).
6. **Vendor churn.** Between September 2025 and January 2026 OpenMeter went to Kong (managed product moving into Konnect) and Metronome went to Stripe; Lotus shows no releases and its maintenance is unclear. Owning a small, well-tested core avoids forced migrations.
- **What to buy:** a payment provider for checkout and webhooks, ideally a merchant of record (Paddle or Polar) so tax, receipts, refunds and chargeback handling are outsourced, subject to the Pakistan eligibility gap above.
- **When to revisit:** (a) per-request metering at high volume (e.g., per-token or per-API-call AI billing) → consider OpenMeter (Go, Apache 2.0) as the metering pipeline feeding the internal ledger; (b) enterprise contracts, invoices with tax lines across many countries, or many plan types → consider Lago/Kill Bill or a hosted engine, with the internal ledger still enforcing holds.
- **Steal the designs, not the code:** Orb's deduction order and block model, Lago's paid vs granted credits and "credits only after payment succeeded", TigerBeetle's pending/post/void with timeouts, pgledger's account-row balance + per-entry balance_after + sorted locking + idempotency table, Stripe/Paddle's event-ID dedupe.

### Gaps
- UniBee's implementation language and its prepaid-credit support could not be confirmed from primary sources in this pass.
- Autumn's current repository location, license and status as of Dec 2026 could not be confirmed (its GitHub URL returned 404 on 2026-12-26); details above come from June 2025.
- Lotus's last commit date and maintenance status could not be confirmed.
- No independent benchmarks or production reports comparing Lago, OpenMeter and Flexprice operations cost were found.

## 6. Failure stories and lessons; testing strategies

### Takeaway
Real billing failures cluster around a few causes: a fast cache or external billing system drifting from the source of truth, auto-charging when state is unknown, enforcement that checks only every few minutes, display code recomputing prices, and integer overflow. The working defenses are a double-entry source of truth with "clearing" checks, fail-safe behavior when state is unknown, idempotency everywhere, shadow runs that compare old and new systems on settled data, daily reconciliation, and synthetic production probes.

### Cited Findings
**Incidents**
- **Twilio (July 18, 2013):** a network blip made all Redis replicas resync at once, overloading the primary; a restart with the wrong config made Redis load a non-existent AOF file, drop "all balance data", and boot as a read-only replica of itself. With balances at zero and unwritable, billable actions triggered repeated auto-recharges; 1.1% of customers were hit, then another 0.3% when billing was restarted too early. Recovery used "independent double-bookkeeping ... in a separate relational datastore". Fixes: no Redis primary restarts, fail-safes so missing/unwritable balances never trigger charges or suspensions, and real-time validation against the double-bookkeeping database. — [Twilio post-mortem](https://www.twilio.com/en-us/blog/company/communications/billing-incident-post-mortem-breakdown-analysis-and-root-cause-html); [CACM: The Network Is Reliable](https://cacm.acm.org/practice/the-network-is-reliable/)
- **Fly.io (Nov 2026):** some orgs were billed for two plans at once; root causes were a 2024 trial bug and plan-change code that disabled only the plan "our database said an organisation was on", leaving the plan actually enabled at the billing provider when the two were out of sync; 6 orgs were over-billed and refunded. Fix: disable all other plans on any change, and alert whenever an org has two plans enabled. — [Fly.io changelog: billed for two plans](https://fly.io/changelog/some-organisations-were-billed-for-two-plans-at-once/)
- **Fly.io (May 31, 2024):** during migration "from our old billing system to a new one based on Metronome", a small number of Upstash Redis customers might have been double billed; refunded. — [Fly.io Infra Log 2024-06-01](https://fly.io/infra-log/2024-06-01/)
- **Fly.io (Jan 2024):** surprise dedicated-IPv4 charges; Fly normally waives invoices under $5 but "Our billing code had a bug that let these charges slip through", and the advance notice slipped while the billing change did not; charges reversed. — [Hacker News: Fly IPv4 charges thread (tptacek)](https://news.ycombinator.com/item?id=38829503)
- **Fly.io (Nov 2026):** dashboard invoices used stale hard-coded prices and truncated instead of rounding; display-only, fixed by making the UI a pure projection of invoice data. — [Fly.io changelog: invoice display bug](https://fly.io/changelog/we-fixed-a-dashboard-invoice-display-bug/)
- **Fly.io (Aug 2024):** "meaningful billing alerts were incredibly difficult to do with our previous billing system", and migrating customers to the new one was "a huge lift". — [Fly.io: Accident Forgiveness](https://fly.io/blog/accident-forgiveness/)
- **Netlify (Feb 2024):** a free static site received a $104k bill after a traffic spike; the CEO waived it and explained the policy of forgiving rather than shutting down free sites; Render's CEO said it does not charge for bandwidth classified as DDoS. — [Hacker News thread](https://news.ycombinator.com/item?id=39520776)
- **Railway (Aug 2026):** the API and dashboard reported a sleep setting as enabled while the running container still had the old setting, so the customer paid for a container that never slept; instance status rows also stayed RUNNING after a stop because a STOPPED event was not processed. Staff: "The metering itself was accurate" (the container really ran); a $5 credit was given. — [Railway Central Station thread](https://station.railway.com/questions/railway-platform-technical-failure-causi-6356c6f0)
- **Vercel (2024–2026):** spend checks run every few minutes, so pausing lags and spending "can exceed your budget". — [Vercel: Spend Management](https://vercel.com/docs/spend-management); [Vercel changelog](https://vercel.com/changelog/improved-hard-caps-for-spend-management)
- **Temporal (Aug 2026):** six weeks of shadowing old vs new billing store caught an int64 sum overflow before cutover (see section 1). — [Temporal blog](https://temporal.io/blog/migrating-temporal-clouds-billing-store-to-clickhouse)

**Testing and validation practices**
- Stripe Ledger's data-quality platform measures three things per fund flow: **clearing** ("Did the fund flow complete correctly?"; intermediate "clearing" accounts must be zero at steady state, so "Find the clearing Accounts with nonzero balance" finds missing, late or wrong transactions), **timeliness** (data arrives within a hard threshold), and **completeness** ("every ID in a producer database has a matching Ledger event", plus statistical models of expected arrival). Stripe reports a 99.999% readiness target held while data volume grew 10x. — [Stripe: Ledger](https://stripe.dev/blog/ledger-stripe-system-for-tracking-and-validating-money-movement)
- Temporal's shadowing method: answer every query from both systems, serve the old answer, diff in the background; classify differences as **tolerated** (float sums within tolerance; row counts must match exactly), **expected** (the new store is fresher, so compare only settled windows), or **blocking**; point comparison at the largest, strangest accounts first but cut over the smallest first; cut over in order of reversibility (read APIs first, billing aggregation last), one account at a time, with rollback by config flag. — [Temporal blog](https://temporal.io/blog/migrating-temporal-clouds-billing-store-to-clickhouse)
- Stripe's Metronome migration guide recommends a production parallel run with automated parity checks (invoice totals, line quantities, credit drawdown, contract coverage, event ingestion parity, dimension coverage) and "<1% variance" before cutover. — [Stripe: migrate to Metronome, test and deploy](https://docs.stripe.com/billing/subscriptions/usage-based/migrate-to-metronome/test-and-deploy)
- Lago's migration playbook targets an "Invoice match rate above 98%" and lists common discrepancy causes: "proration differences, tax timing, timezone issues, and rounding". — [Lago: Billing system migration playbook](https://getlago.com/blog/billing-system-migration)
- Flexprice's production probe tops up a wallet, makes a manual debit, sends "a duplicate request that must return HTTP 409 without a second debit", and sends 500 events through Kafka to verify metered usage "reduces the real-time wallet balance by $5". — [Flexprice GitHub](https://github.com/flexprice/flexprice/)
- TigerBeetle's stated guarantees double as test oracles: transfers immutable, at most one transfer per id, a pending transfer resolves at most once, timeouts deterministic. — [TigerBeetle: Transfer](https://docs.tigerbeetle.com/reference/transfer/)

### Inferences
- **Lesson: one source of truth.** Twilio (Redis vs relational books) and Fly.io (own DB vs billing provider) both failed where two stores disagreed. Keep balances in PostgreSQL only; any cache must be rebuildable from the ledger and must never drive charges.
- **Lesson: fail safe.** Unknown or unwritable balance → no card charges, no suspensions, no new spend.
- **Lesson: alert on impossible states**, as Fly.io now does: two open charges for the same lease and period, negative balance below the floor, a lease billed past `now()`, a provider credited more than the consumer was debited, any non-zero clearing account.
- **Lesson: UI must not recompute prices** (Fly.io); show stored ledger and invoice data.
- **Lesson: state reported by APIs can lie** (Railway): bill from what actually ran (control-plane lease state confirmed by the host), not from a desired-state flag.
- **Testing plan for a small team:** (1) SQL invariant queries run nightly and in CI (see section 7); (2) Go property tests that generate random schedules of lease starts/stops, duplicate and reordered agent reports, crashes between steps, and meter double-starts, and assert the final ledger equals a simple reference model; (3) a concurrency test firing many parallel sandbox creates against a balance that covers only some, asserting the exact number succeed and the balance never goes below the floor; (4) a shadow run of the new meter next to the current one for 2–4 weeks, comparing per-lease totals on settled windows with Temporal's three categories; (5) a daily reconciliation against the payment provider; (6) a synthetic production probe account (Flexprice-style) that buys a tiny pack in test mode, runs a fixed-length sandbox, and checks the exact debit and that a replayed webhook adds nothing.

### Gaps
- No public billing postmortem from Render was found; Vercel's issues appear only as documented limitations and surprise-bill threads, not engineering postmortems.
- No public write-up found from a community-hosted compute marketplace (Vast.ai, Akash providers) about billing bugs caused by host-reported data.

## 7. Recommended schema sketch, algorithms, and invariants/tests

### Takeaway
A small set of PostgreSQL tables covers metering, credits, holds, payments and payouts: accounts with materialized balances, balanced immutable transactions with unique idempotency keys, credit grants (blocks) with expiry and cost basis, holds with expiry, leases with cumulative billing fields, raw agent reports keyed by `(instance, epoch, seq)`, and payment/payout/event tables with unique provider references. A fixed list of SQL invariants plus property, concurrency, shadow and reconciliation tests guards it.

### Cited Findings
- Account-row balances + version, per-entry previous/current balance, sorted lock order, idempotency-key table — [pgledger AGENTS.md](https://github.com/pgr0ss/pgledger/blob/main/AGENTS.md)
- Posted / pending / available balances from posted and pending debit/credit totals — [Modern Treasury Part II](https://www.moderntreasury.com/journal/how-to-scale-a-ledger-part-ii)
- Synchronous balance cache for balance locks; 24-hour idempotency keys — [Modern Treasury Part VI](https://www.moderntreasury.com/journal/how-to-scale-a-ledger-part-vi)
- Pending/post/void with timeouts and partial post — [TigerBeetle two-phase transfers](https://docs.tigerbeetle.com/coding/two-phase-transfers/)
- Credit blocks with expiry, cost basis, deduction order, void/amendment entry types — [Orb prepaid credits](https://docs.withorb.com/product-catalog/prepurchase); [Orb create ledger entry](https://docs.withorb.com/api-reference/credit/create-ledger-entry)
- Paid vs granted credits; purchased credits only after payment succeeds — [Lago wallets](https://getlago.com/docs/guide/wallet-and-prepaid-credits/overview); [Lago top-ups](https://getlago.com/docs/guide/wallet-and-prepaid-credits/wallet-top-up-and-void)
- Event ID dedupe and `occurred_at` ordering for provider webhooks — [Paddle: How webhooks work](https://developer.paddle.com/webhooks/about/how-webhooks-work/); [Stripe webhooks](https://docs.stripe.com/webhooks)
- Clearing accounts must be zero at steady state; completeness checks — [Stripe Ledger](https://stripe.dev/blog/ledger-stripe-system-for-tracking-and-validating-money-movement)
- Minimum runway at create (one hour of credits) — [RunPod billing](https://docs.runpod.io/accounts-billing/billing)

### Inferences
**Schema sketch (PostgreSQL; amounts are `bigint` millicredits unless noted)**

```sql
-- 1. Accounts: one row per balance bucket
ledger_accounts (
  id               bigserial primary key,
  owner_type       text not null,          -- 'user' | 'org' | 'provider' | 'platform'
  owner_id         uuid,                   -- null for platform accounts
  kind             text not null,          -- customer_paid | customer_promo | provider_earned | platform_revenue
                                           -- | platform_promo_expense | platform_breakage | payment_clearing
                                           -- | payout_clearing | chargeback_loss | holds
  normal_balance   text not null,          -- 'credit' | 'debit'
  posted_balance   bigint not null default 0,  -- materialized, updated in same tx as entries
  held_amount      bigint not null default 0,  -- sum of active holds (customer accounts)
  min_balance      bigint not null default 0,  -- overdraft floor, e.g. -(1 hour of storage)
  version          bigint not null default 0,
  unique (owner_type, owner_id, kind)
);

-- 2. Transactions: one business event, balanced, idempotent
ledger_transactions (
  id               bigserial primary key,
  idempotency_key  text not null unique,   -- 'meter:<lease>:<tick_end>', 'purchase:<payment_id>',
                                           -- 'hold_post:<hold_id>', 'dispute:<provider_dispute_id>'
  kind             text not null,          -- usage | purchase | promo_grant | expiry | refund | chargeback
                                           -- | dispute_won | payout | transfer | adjustment | reversal
  reverses_id      bigint references ledger_transactions(id),
  lease_id         bigint, payment_id bigint, payout_id bigint,
  effective_at     timestamptz not null,   -- when the usage/money event happened
  created_at       timestamptz not null default now(),
  memo             text
);

-- 3. Entries: immutable; app role has INSERT only; deferred trigger checks SUM(amount)=0 per transaction
ledger_entries (
  id               bigserial primary key,
  transaction_id   bigint not null references ledger_transactions(id),
  account_id       bigint not null references ledger_accounts(id),
  grant_id         bigint references credit_grants(id),  -- which block was drawn/added
  amount           bigint not null check (amount <> 0),  -- signed (+ increases a credit-normal account)
  account_version  bigint not null,
  balance_after    bigint not null,
  unique (account_id, account_version)
);

-- 4. Credit grants ("blocks"): what is spendable, in what order, and whether it is cash
credit_grants (
  id                 bigserial primary key,
  account_id         bigint not null references ledger_accounts(id),  -- customer_paid or customer_promo
  source             text not null,      -- purchase | promo | refund_credit | provider_conversion
  original_amount    bigint not null,
  remaining_amount   bigint not null check (remaining_amount >= 0),
  cost_basis_minor   bigint not null default 0,   -- money paid per 1,000 credits (0 = promotional)
  cashable           boolean not null default false,
  scope              text,               -- null = any product; e.g. 'sandbox'
  priority           int not null default 50,
  effective_at       timestamptz not null default now(),
  expires_at         timestamptz,
  payment_id         bigint
);
-- Draw order: scope match -> expires_at asc nulls last -> cost_basis_minor asc -> priority -> created (Orb)

-- 5. Holds (reservations)
holds (
  id               bigserial primary key,
  account_id       bigint not null references ledger_accounts(id),
  lease_id         bigint,
  amount           bigint not null check (amount > 0),
  posted_amount    bigint not null default 0,
  status           text not null,       -- active | posted | voided | expired
  expires_at       timestamptz not null,
  idempotency_key  text not null unique,
  created_at       timestamptz not null default now()
);

-- 6. Leases (extend the existing table)
leases (
  id, instance_id, consumer_account_id, provider_account_id,
  product              text,           -- app | vps | sandbox | cron | disk | snapshot
  price_id             bigint,         -- versioned price_book row, snapshotted at create
  rate_mc_per_hour     bigint not null,-- millicredits per hour for this lease's allocation
  provider_share_bps   int not null,   -- e.g. 8000 = 80% to the machine owner
  vcpu_milli, mem_mb, disk_gb,         -- allocation actually granted
  started_at, ended_at,
  billed_until         timestamptz,    -- control-plane clock
  billable_ms          bigint not null default 0,   -- online time only
  billed_amount        bigint not null default 0,   -- cumulative consumer charge
  provider_paid_amount bigint not null default 0,   -- cumulative owner credit
  last_heartbeat_at    timestamptz,
  epoch                int not null default 0,  last_seq bigint not null default 0,
  hold_id              bigint references holds(id)
);

-- 7. Raw agent reports (append-only, deduplicated)
agent_reports (
  instance_id, epoch, seq, machine_id,
  kind         text,          -- started | stopped | heartbeat | disk_usage | gone
  agent_time   timestamptz,   -- advisory only
  received_at  timestamptz not null default now(),
  payload      jsonb,
  primary key (instance_id, epoch, seq)
);

-- 8. Prices (versioned, never edited in place)
price_book (id, product, resource, rate_mc_per_unit_hour, effective_from, effective_to);

-- 9. Payments, provider events, receipts, payouts
payments (
  id, account_id, provider, provider_ref text unique,   -- checkout session / transaction id
  amount_minor bigint, currency text, credits bigint, tax_minor bigint,
  status text,  -- created | paid | fulfilled | partially_refunded | refunded | disputed | charged_back
  fulfilled_tx_id bigint unique, created_at, paid_at
);
payment_events (provider, event_id text, type, occurred_at, received_at, payload jsonb,
                processed_at, error, primary key (provider, event_id));
receipts (id, series, number, payment_id, issued_at, lines jsonb, total_minor, unique (series, number));
receipt_counters (series primary key, next_number bigint);   -- locked FOR UPDATE when issuing
payouts (id, provider_account_id, credits bigint, amount_minor bigint, status, provider_ref unique,
         idempotency_key unique, created_at);
reconciliation_runs (id, kind, period_start, period_end, status, diff jsonb, created_at);
```

**Core algorithms**
- *Meter tick (per lease, own transaction):* lock the lease row; `t_end = least(now() - settle_lag, ended_at, last_heartbeat_at + offline_grace)`; if `t_end <= billed_until`, stop; add only online time to `billable_ms`; `due = rate × billable_ms / 3_600_000` (integer floor); `delta = due − billed_amount`; `prov_delta = floor(due × share_bps / 10000) − provider_paid_amount`; insert a transaction with key `meter:<lease>:<t_end>` (`ON CONFLICT DO NOTHING` → already billed); draw `delta` from the consumer's grants in Orb order (one entry per grant); credit `provider_earned` by `prov_delta` and `platform_revenue` by `delta − prov_delta`; update accounts in ascending ID order; set `billed_until`, `billed_amount`, `provider_paid_amount`. For sandboxes with a hold, consume the hold first.
- *Sandbox create:* conditional `UPDATE ... SET held_amount = held_amount + :max_cost WHERE posted_balance - held_amount - :max_cost >= min_balance`; insert hold (`expires_at = now() + timeout + grace`) and lease in the same transaction; zero rows → reject.
- *Sandbox end:* final per-second charge as above with key `hold_post:<hold_id>`; release `amount − posted_amount` from `held_amount`; mark hold `posted`. Sweeper: expired active holds → stop the sandbox, post what ran, void the rest.
- *Long-running guard (every tick):* `available = posted_balance − held_amount − min_balance`; `runway = available / burn_rate`; notify at thresholds; at `available <= 0` → stop compute leases (end their billing), keep disk/snapshot leases billing into the storage-only floor; after the grace period → delete data with notices.
- *Expiry job:* for expired grants with `remaining_amount > 0`, post `expiry` (promo → back to `platform_promo_expense`; paid → `platform_breakage`).
- *Purchase:* webhook → `payment_events` insert (dedupe) → `fulfill(payment_id)` with key `purchase:<payment_id>`: `payment_clearing` → `customer_paid` plus a new grant (`cost_basis_minor > 0`, `cashable` per refund policy).

**Invariants (SQL checks run nightly and in CI)**
1. Every transaction balances: `SELECT transaction_id FROM ledger_entries GROUP BY 1 HAVING SUM(amount) <> 0` returns nothing.
2. The whole ledger sums to zero: `SELECT SUM(amount) FROM ledger_entries` = 0.
3. Materialized balances match: for each account, `posted_balance = SUM(entries.amount)` and equals the `balance_after` of the highest `account_version`; versions are contiguous from 1.
4. Entries are immutable: UPDATE/DELETE on `ledger_entries` fails for the app role (test it).
5. Floors hold: no account with `posted_balance − held_amount < min_balance` except kinds explicitly allowed (chargeback, storage-only grace), and each such case has an open alert.
6. Holds are consistent: `held_amount = SUM(amount − posted_amount)` over active holds; no active hold past `expires_at` + sweeper interval.
7. Grants are consistent: `SUM(remaining_amount)` of unexpired grants per account = that account's spendable balance; no grant below zero; expired grants have zero remaining.
8. Lease math: `billed_amount = floor(rate × billable_ms / 3_600_000)`; `billed_until <= now()`; `billable_ms <= (billed_until − started_at)`; consumer debits for the lease = `billed_amount`; owner credits = `provider_paid_amount`; `provider_paid_amount <= billed_amount`.
9. One charge per lease-period: `idempotency_key` uniqueness (structural) plus an alert if two usage transactions cover overlapping time for one lease.
10. Payments: every `payments.status = 'paid'` older than N minutes is `fulfilled`; every `fulfilled_tx_id` is unique; `payment_clearing` nets to zero after reconciliation.
11. Promotions never become cash: no `payout` transaction draws from a grant with `cashable = false`; `provider_earned` is the only account payouts debit.
12. Daily reconciliation diff against the payment provider's balance report is empty.

**Tests**
- Property tests (Go, against real PostgreSQL in Docker): random lease lifecycles, duplicate/reordered/late agent reports, random tick timings, process crashes between phases, and two meter loops at once → ledger equals a simple reference model; cumulative total equals one-shot computation (no rounding drift).
- Concurrency test: K goroutines create sandboxes against a balance that covers M < K → exactly M succeed and invariant 5 holds; run with `go test -race`.
- Webhook tests: replay the same provider event 10 times, deliver events out of order, send a forged signature, send an old timestamp → exactly one fulfillment, rejects for the bad ones.
- Refund/chargeback tests: refund of partly spent purchase; dispute opened then won; dispute after the credits were spent → correct negative balance, freeze, and reversal on win.
- Fail-safe test: make the ledger unwritable → creates are refused, running workloads keep running, no auto-charge is attempted.
- Shadow run: new meter in parallel with the current one for 2–4 weeks on settled windows; differences sorted into tolerated / expected / blocking (Temporal); largest accounts compared first.
- Synthetic production probe: a test account runs a fixed 60-second sandbox every hour and checks the exact debit; a replayed purchase webhook adds nothing.

### Gaps
- The exact grace periods, overdraft floors, minimum runway and per-account burn caps are product decisions with no authoritative source; values above (1 hour runway, 7-day storage grace) are illustrative, borrowed from RunPod and common practice.
- How the platform's revenue share (`provider_share_bps`) should be set, and whether owners are paid on billed or on collected revenue, was outside this research.
