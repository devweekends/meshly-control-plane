# 0052. Real billing: credits people buy, a stop at zero, and storage

Status: Accepted · 2026-12-26 · Builds on [0046](0046-agent-sandboxes.md) (sandboxes paid like labs) and [0030](0030-plain-words-and-prices.md) (prices on every choice) · Research: `reports/Sandbox billing and missing features.md` · Code: `internal/cp/billing.go`, `payments.go`, `storagebill.go`, `leases.go`, `sandboxes.go`, `labs.go`; `web/src/pages/credits.tsx`, `admin.tsx`

## Problem

Credits were a score, not money:

- **Nobody could buy them.** A new account got 500 welcome credits; after that, only what its machines earned.
- **Nothing stopped at zero.** Balances went below zero and everything kept running ([roadmap](../roadmap.md)).
- **One credit could start twenty sandboxes.** The only check was "more than zero" when a sandbox started, and each could then run an hour.
- **A sandbox paid for memory only.** One CPU and four cost the same.
- **Keeping things was free.** A powered-off VPS kept its disk (on its machine, and copied to the hub), its snapshots and its public address (which the platform rents) for nothing.
- **The balance was a sum of the whole ledger,** worked out again at every check.
- **The meter billed every lease in one transaction and ignored its errors,** so one bad row would have stopped all billing.
- **An admin had no way to give or take credits back** (sorry for an outage, a mistake).

## Options

**Prepaid or a monthly bill.** Most sellers in the US and Europe bill a saved card after the month. Marketplaces and newer sandbox sellers sell a prepaid balance, like a mobile SIM: load it, and calls stop at zero. SaladCloud's fraud fell from 15–20% of billed usage to under 1% when it moved to prepaid. Safepay asks for a one-time password on every saved-card charge, so silent monthly charges aren't possible here anyway. **Prepaid** (chosen); invoices for verified organizations can come later.

**How money comes in.** Stripe and PayPal don't serve sellers in Pakistan. Safepay (cards, JazzCash, Easypaisa, Raast) needs a registered business; Creem and Polar (for buyers abroad) need written approval for hosting and credits. All of that takes weeks. **A bank transfer, Raast or wallet payment with its own reference, confirmed by an admin** (chosen first): it works today with any bank account. Card and wallet providers plug in later behind one small interface.

**What happens at zero.** RunPod stops pods at zero, Vercel answers 402, VPS hosts block, power off, then delete. **Refuse new things at once, end sandboxes at once, pause apps and power off VPSs after a grace period, and bring them back by themselves** (chosen). Deleting after a long time at zero is for later.

**Sandboxes: stop at zero or hold up front.** Stopping at zero leaves a gap of a meter round (twenty sandboxes, a minute each). **Holding credits for a sandbox's whole time limit when it starts** (chosen) closes it, like a hotel's deposit: what the hold doesn't use is never taken.

**Where the balance lives.** Summing the ledger each time gets slower as it grows; a balance that code updates by hand is wrong the day one path forgets. **A balance table kept by a database trigger, checked against the ledger before anyone is stopped** (chosen).

**Storage: exact clocks or a count each hour.** A clock on every disk, snapshot and address is exact but needs care at every place they come and go. **Counting what each person keeps once an hour** (chosen) is how several clouds bill snapshots, and over a month it comes out even.

**A billing engine.** Lago, OpenMeter, Flexprice and Kill Bill all make invoices; none stops spending at zero or pays machine owners, and each brings more moving parts than the control plane has. **Our own, in PostgreSQL** (chosen).

## Decision

**Every ledger row says what it is** (`credit_ledger.kind`): `usage` (paid for something that ran), `earning` (a machine hosted it), `storage`, `welcome`, `purchase`, `refund`, `grant` (an admin) or `other`. Old rows were labelled once, from their reason. `payment_id` ties purchases and refunds to their payment (unique per payment and kind, so a payment is credited and refunded at most once); `by_user` says which admin.

**The balance** is `credit_balances`, kept by an `AFTER INSERT` trigger on the ledger and filled from it once, with the ledger locked against writes meanwhile, when the trigger is first made. Before stopping anyone, `ledgerAgrees` locks their balance row and adds up their ledger. If the two differ it mends the balance, logs it, and stops nothing that round: a broken balance must never stop someone who has credits.

**What things cost:**

- **Apps and VPSs:** as before, 1 credit a minute per unit (a quarter core or 256 MB, whichever is more); a warm standby a quarter of that.
- **Sandboxes:** by CPU too: units = max(1, MB/256, millicores/250), each rounded up. The `python` template (512 MB, 1 CPU) is 4 units, 4 credits a minute (it was 2). Labs still pay by memory.
- **Keeping things** (`storagebill.go`), credits an hour, set by the operator: a VPS's disk per GB of its size, on or off (`BILLING_DISK_RATE`, default 1); a snapshot per GB it holds (`BILLING_SNAPSHOT_RATE`, 0.5); a public address given to a VPS (`BILLING_IP_RATE`, 60). A VPS still waiting for a machine has no disk yet; lost and deleted ones and organizations' cost nothing. Once an hour each person gets one `storage` row: "kept for an hour: 1 VPS disk (10 GB), 1 snapshot (1 GB), 1 public address". A late round (the control plane was down) charges a day at most. The platform keeps these credits: it pays for the hub, the gateways and the addresses.
- **What runs on a person's own machine** costs them nothing (they pay and earn the same). It never counts as spending, and the stop at zero leaves a VPS on their own machine running.

**Starting needs credits for it.** An app or a VPS on the community cloud needs an hour of its cost to start. A sandbox **holds** credits for its whole time limit, on top of the time left on the person's other sandboxes: their balance row is locked while it checks and adds the sandbox, so of K started at once that the balance covers M of, exactly M start. Giving a sandbox more time holds more. At zero nothing new starts: apps, VPS starts, job runs, lab sessions, sandboxes, taking a public address.

**A 402 a program can act on.** `no_credits` answers carry `balance`, `needed` (when there was a figure) and `add_credits_url`, because more and more callers are agents with budgets.

**The stop at zero** (`billingOnce`, every meter round):

- **Low:** when the balance would run out within a day at what the person spends now (running and keeping), an email, once a day at most.
- **Out** (at or below zero): sandboxes end at once (`end_reason: no_credits`), scheduled job runs are skipped, and an email says what stops and when.
- **Held** (still out after `BILLING_GRACE`, an hour): apps pause (`state paused`, `held = credits`), VPSs power off, job runs are cancelled, and paid lab sessions end; an email lists them. Nothing is deleted. A paused app shows as paused with the reason, and redeploys and config changes answer 409 until it is back.
- **Back:** once the balance is above zero (a purchase, a gift, a machine's earnings), what was held starts again by itself within a minute, and an email says so.
- **Only keeping things** (no app, VPS or sandbox running): they are warned and told when they run out, and nothing of theirs stops, since stopping would save nothing. Their balance goes below zero meanwhile.

**Buying credits** (`payments.go`):

- `BILLING_PACKS` is what is on sale: `PKR 1000=40000, PKR 5000=220000` (a price, and the credits it buys). Organizations' members can't buy: their organization runs its own servers.
- **Bank transfer, Raast or a wallet** (`BILLING_BANK`, the account as people should see it). Each payment gets a reference, `MSH-XXXXXX` (no letters that look alike), to write on the transfer. Three can wait at once; a waiting one expires after 14 days.
- The buyer presses **I've sent it**, with the transfer's id if they like. The platform's admins get an email.
- An admin **confirms** on the Payments page once the money is in: the credits are added as a `purchase` row, the payment gets the next receipt number (`R-000001`, from a sequence), the buyer gets a receipt by email, and anything held comes back. Money that came after a payment expired or was cancelled can still be confirmed.
- An admin can **cancel** a payment that isn't coming, or **refund** one with a note: its credits go back as a `refund` row; the money goes back by hand, the way it came.
- **Card and wallet providers** implement `paymentProvider`: `checkout` (a page to send the buyer to) and `event` (read and verify a webhook). `POST /api/v1/payments/webhook/{provider}` checks the signature on the raw body (401), acts on each event once (`payment_events`), and credits a payment once however often it is told. None is switched on yet.
- `BILLING_SELLER` names the seller on receipts.

**Admins give and take credits:** `POST /api/v1/admin/users/{id}/credits` `{credits, reason}`, up to 10 million at once, negative to take back; the person sees the reason in their history (`grant`).

**The meter** bills each lease in a transaction of its own, checking every write, and moves `billed_until` from exactly where it read it: one lease that fails is billed next round without holding up the rest, and a bill two rounds made at once counts once.

**Prices people see:** the deploy and VPS forms show credits an hour, the VPS form the disk's price, the network tab the address's, and the Credits page what keeping things costs. A bar on every page says when credits are low, out, or things are held, with **Add credits**.

## Measured

`internal/cp/billing_test.go`: the balance kept by the database and mended from the ledger, admin grants, an hour of credits to start, the stop at zero from low to held to back (with each email), a person's own machine never spending, job runs skipped at zero, sandboxes paying for CPUs and ending at zero, storage charged by the hour (organizations', waiting and deleted VPSs free; a late round capped at a day; told once, nothing stopped), and the sandbox hold (five created at once on credits for one: one starts). `payments_test.go`: packs, the whole bank-transfer flow with receipts, refunds, cancels and late money, and provider webhooks (forged, unknown, repeated, refunded).

## Not yet

From the research, in about this order:

- **Card and wallet payments:** Safepay for Pakistan (cards 2.9% + Rs 30, wallets 1.5%, Raast 1%; it needs a registered business), and Creem or Polar for buyers abroad once they agree in writing to sell compute credits. Each is one `paymentProvider`.
- **Free credit kept apart from bought credit:** spent first, not for VPSs or addresses, never paid out.
- **Limits that grow with money paid:** an account that hasn't paid gets a few sandboxes, a short list of websites, and no VPS or address; a first top-up unlocks the rest.
- **Owners paid in money:** today they keep credits. Monthly payouts need identity checks, a payout provider, and a part held back for the chargeback window; owners earn only from bought credit.
- **Deleting what is kept after a long time at zero** (30 days, with notices), and giving addresses back sooner.
- **Warnings at 3 days and 1 day; spending limits per person and per key.**
- **Invoices with tax** once the business is registered (provincial sales tax on services; PSEB registration for the 0.25% export rate).
- **A share of storage for owners** whose machines keep VPS disks.

## Consequences

- The `python` sandbox costs twice what it did; the 500 welcome credits last about two hours of it.
- A powered-off VPS is no longer free: at the default rates its 10 GB cost 10 credits an hour.
- A sandbox with a long time limit needs that much credit to start: a 1-hour `python` sandbox needs 240.
- Balances can still go a little below zero: by what ran in the round that crossed zero, by the grace period, and by storage.
- People can buy credits only once the operator sets `BILLING_PACKS` and `BILLING_BANK`; until then the Credits page says buying isn't set up.
