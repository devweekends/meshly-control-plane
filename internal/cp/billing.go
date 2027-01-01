package cp

import (
	"database/sql"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Real billing (decision 0052): credits bought with money, a stop at zero,
// and the admin's hand on a person's balance. The meter itself is leases.go.
//
// The stop at zero. A person pays for what runs on community machines (inside
// an organization nobody pays). After every meter round, billingOnce looks at
// everyone paying for something now:
//   - at or below zero, they are "out": new apps, VPS starts, job runs, lab
//     sessions and sandboxes are refused (402 no_credits), their sandboxes end
//     at once, their scheduled job runs are skipped, and an email says what
//     stops and when;
//   - still out a grace period later (BillingConfig.Grace, an hour), their
//     apps pause, their VPSs power off and their job runs and paid lab
//     sessions stop ("held"); another email says so;
//   - above zero again (a purchase, a gift, a machine's earnings), what was
//     held comes back by itself: paused apps are placed again, and VPSs
//     powered off for it start.
//
// A balance can go a little below zero: by what ran in the round that crossed
// it, and by what apps and VPSs spend in the grace period. A low balance is
// told once a day, by email, when it would run out within lowWarnAhead.

// BillingConfig is how people pay (decision 0052).
type BillingConfig struct {
	// Grace is how long a person may stay at or below zero before their apps
	// pause and their VPSs power off; 0 = an hour. Sandboxes end at once.
	Grace time.Duration
	// Packs are what people can buy (payments.go): "USD 5=5000,
	// USD 10=10000", a price and the credits it buys; empty = none.
	Packs string
	// Bank is the platform's account for bank transfers, as people should see
	// it, lines between | or \n; empty = no bank transfers.
	Bank string
	// Seller is who sells, on receipts; empty = Meshly.
	Seller string
	// Polar is the account cards are paid through (polar.go).
	Polar PolarConfig
	// DiskRate, SnapshotRate and IPRate are what keeping things costs, in
	// credits an hour (storagebill.go): a VPS's disk per GB of its size, on
	// or off; a snapshot per GB it holds; a public address. 0 = free.
	DiskRate, SnapshotRate, IPRate float64
}

const (
	defaultBillingGrace = time.Hour
	// lowWarnAhead: credits that would run out within this long, at what the
	// person spends now, are worth an email (one a day at most).
	lowWarnAhead = 24 * time.Hour
	// heldCredits marks what the stop at zero stopped (workloads.held, vps.held).
	heldCredits = "credits"
	// noCreditsNote is a sandbox's or job run's note when it ended for want of credits.
	noCreditsNote = "no credits left"
	// grantMaxCredits is the most an admin gives or takes in one go: a typo in
	// the amount should not hand someone a fortune.
	grantMaxCredits = 10_000_000
)

func (s *Server) billingGrace() time.Duration {
	if s.cfg.Billing.Grace > 0 {
		return s.cfg.Billing.Grace
	}
	return defaultBillingGrace
}

// balanceMC is a person's balance in millicredits, as the database keeps it.
func (s *Server) balanceMC(userID string) int64 {
	var mc int64
	s.db.QueryRow(`SELECT COALESCE((SELECT balance_mc FROM credit_balances WHERE user_id = ?), 0)`, userID).Scan(&mc)
	return mc
}

// outOfCredits: the person has nothing left to pay with, so nothing new that
// they would pay for may start.
func (s *Server) outOfCredits(userID string) bool { return userID != "" && s.balanceMC(userID) <= 0 }

// refuseNoCredits answers a request that would start something the person
// pays for, when they have no credits left, and says so (402). It reports
// whether it answered.
func (s *Server) refuseNoCredits(w http.ResponseWriter, userID, what string) bool {
	if !s.outOfCredits(userID) {
		return false
	}
	why := "your account has no credits left, so " + what + ": add credits on the Credits page"
	if u, err := s.accountByID(userID); err == nil && u.CreditsHeld {
		why = "confirm your email to get your " + creditWords(welcomeMC) + " free credits first: until then " + what + ". The link is in the email we sent to " + u.Email + "; your Account page can send it again"
	}
	s.noCredits(w, userID, 0, why)
	return true
}

// noCredits answers 402 no_credits in a form a program can act on (decision
// 0052): what is wrong, the balance, what was needed (0: more than zero), and
// where to add credits. Callers are more and more often agents with budgets.
func (s *Server) noCredits(w http.ResponseWriter, userID string, needMC int64, msg string) {
	body := map[string]any{"code": "no_credits", "error": msg, "balance": float64(s.balanceMC(userID)) / 1000,
		"add_credits_url": s.dashboardURL() + "/credits"}
	if needMC > 0 {
		body["needed"] = float64(needMC) / 1000
	}
	writeJSON(w, http.StatusPaymentRequired, body)
}

// startRunway is how much of a new app's or VPS's cost a person needs in
// credits before it starts: the stop at zero's grace period must not be what
// pays for it (RunPod asks the same of a pod).
const startRunway = time.Hour

// refuseRunway answers 402 when a person is about to start something that
// costs spendMC millicredits an hour (an app or a VPS on community machines)
// with fewer credits than an hour of it. It reports whether it answered.
func (s *Server) refuseRunway(w http.ResponseWriter, userID string, spendMC int64, what string) bool {
	if s.refuseNoCredits(w, userID, what) {
		return true
	}
	need := spendMC * int64(startRunway/time.Hour)
	if have := s.balanceMC(userID); have < need {
		s.noCredits(w, userID, need, fmt.Sprintf("%s: it costs %s credits an hour and you have %s; you need at least an hour of it in credits to start it: add credits on the Credits page",
			what, costWords(spendMC), leftWords(have)))
		return true
	}
	return false
}

// spendOf is what an app costs an hour, in millicredits, once every copy it
// wants runs (scheduler.go's wants): its primaries at the app rate and its
// warm standby at the standby rate.
func spendOf(spec workloadSpec) int64 {
	units := spec.Units
	if units <= 0 { // as createWorkload will size it
		units = max(1, (max(spec.CPUMilli, unitCPU)+unitCPU-1)/unitCPU, (max(spec.MemMB, unitMem)+unitMem-1)/unitMem)
	}
	primaries, standbys := workloadRow{mode: spec.Mode, replicas: spec.Replicas}.wants()
	return int64(units) * (int64(primaries)*ratePrimaryMC + int64(standbys)*rateStandbyMC)
}

// refusePaused answers a change to an app the stop at zero paused (409), and
// makes sure it comes back at once if the person has credits again.
func (s *Server) refusePaused(w http.ResponseWriter, rec workloadRec) bool {
	if rec.state != "paused" {
		return false
	}
	if rec.held == heldSuspended {
		fail(w, 409, "this app is paused: "+suspendedNote)
		return true
	}
	s.kickBilling()
	fail(w, 409, "this app is paused because its account ran out of credits: add credits and it starts again by itself within a minute")
	return true
}

// billingStatus is what the dashboard says about the stop at zero.
type billingStatus struct {
	OutSince int64 `json:"out_since,omitempty"` // when the balance reached zero; 0 while above
	HoldAt   int64 `json:"hold_at,omitempty"`   // when apps and VPSs stop, while out and not yet held
	HeldAt   int64 `json:"held_at,omitempty"`   // when they were stopped
}

func (s *Server) billingStatusOf(userID string) billingStatus {
	var b billingStatus
	s.db.QueryRow(`SELECT out_since, held_at FROM billing_status WHERE user_id = ?`, userID).Scan(&b.OutSince, &b.HeldAt)
	// Something stops at the end of the grace period only for someone paying
	// to run something; someone who only keeps things is just out.
	var running bool
	if b.OutSince > 0 && b.HeldAt == 0 {
		s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM leases WHERE consumer_id = ? AND end_at = 0 AND org_id IS NULL AND provider_id != ?)`,
			userID, userID).Scan(&running)
	}
	if running {
		b.HoldAt = b.OutSince + s.billingGrace().Milliseconds()
	}
	return b
}

// payer is one person the stop at zero looks at.
type payer struct {
	id, email, name                        string
	balance, spendHour                     int64 // millicredits; spendHour: what their open leases cost an hour
	storeHour                              int64 // millicredits: what what they keep costs an hour (storagebill.go)
	outSince, heldAt, lowMailed, outMailed int64
}

// perHour is what a payer spends an hour, running and keeping things.
func (p payer) perHour() int64 { return p.spendHour + p.storeHour }

func (s *Server) billingLoop() {
	s.loop(s.cfg.MeterEvery, s.billingKick, func() {
		if err := s.billingOnce(nowMS()); err != nil {
			log.Printf("billing: %v", err)
		}
	})
}

// kickBilling runs the stop at zero now: after a purchase or a gift, what was
// held comes back without waiting for the next meter round.
func (s *Server) kickBilling() {
	select {
	case s.billingKick <- struct{}{}:
	default:
	}
}

// billingOnce charges for what people keep (once an hour) and applies the
// stop at zero to everyone who pays for something now or was stopped for want
// of credits. What runs on a person's own machine costs them nothing (they
// pay and earn the same), so it is not spending. Someone who only keeps
// things (a powered-off VPS's disk, snapshots, an address) is told when their
// credits run out, but nothing of theirs stops: stopping saves them nothing.
func (s *Server) billingOnce(now int64) error {
	s.expirePayments(now)
	s.holdAllSuspended(now) // who is suspended is left out below (suspend.go)
	if err := s.storageOnce(now); err != nil {
		log.Printf("billing: storage: %v", err)
	}
	s.forgetSandboxVolumes() // the rows of volumes deleted long ago (sandboxvolumes.go)
	rate := leaseRateSQL("l.")
	rows, err := s.db.Query(`WITH payers AS (
  SELECT consumer_id AS id FROM leases WHERE end_at = 0 AND org_id IS NULL AND consumer_id != '' AND consumer_id != provider_id
  UNION SELECT user_id FROM billing_status WHERE out_since > 0 OR held_at > 0
  UNION SELECT created_by FROM vps WHERE ` + storeKept + `
  UNION SELECT vps.created_by FROM gateway_ips g JOIN vps ON vps.id = g.vps_id WHERE vps.org_id IS NULL
  UNION SELECT v.owner_id FROM sandbox_volumes v JOIN machines m ON m.id = v.machine_id WHERE v.deleted_at = 0 AND m.org_id IS NULL)
SELECT p.id, u.email, u.name, COALESCE(b.balance_mc, 0),
  COALESCE((SELECT SUM(` + rate + `) FROM leases l WHERE l.consumer_id = p.id AND l.end_at = 0 AND l.org_id IS NULL
    AND l.provider_id != p.id), 0),
  COALESCE(st.out_since, 0), COALESCE(st.held_at, 0), COALESCE(st.low_mailed_at, 0), COALESCE(st.out_mailed_at, 0)
FROM payers p JOIN users u ON u.id = p.id AND u.suspended_at = 0 LEFT JOIN credit_balances b ON b.user_id = p.id
  LEFT JOIN billing_status st ON st.user_id = p.id`)
	if err != nil {
		return err
	}
	var people []payer
	for rows.Next() {
		var p payer
		if err := rows.Scan(&p.id, &p.email, &p.name, &p.balance, &p.spendHour, &p.outSince, &p.heldAt, &p.lowMailed, &p.outMailed); err != nil {
			rows.Close()
			return err
		}
		people = append(people, p)
	}
	rows.Close()
	kept, err := storeHoldings(s.db, "")
	if err != nil {
		return err
	}
	grace := s.billingGrace().Milliseconds()
	for _, p := range people {
		p.storeHour = s.storageMC(kept[p.id], time.Hour)
		var err error
		switch {
		case p.balance > 0:
			if p.outSince > 0 || p.heldAt > 0 {
				err = s.billingBack(p, now)
			}
			if err == nil && p.perHour() > 0 && p.lowMailed < now-lowWarnAhead.Milliseconds() &&
				p.balance < p.perHour()*int64(lowWarnAhead/time.Hour) {
				s.db.Exec(`INSERT INTO billing_status(user_id, low_mailed_at) VALUES (?, ?)
ON CONFLICT (user_id) DO UPDATE SET low_mailed_at = EXCLUDED.low_mailed_at`, p.id, now)
				s.sendMail(s.lowCreditsMail(p))
			}
		case p.spendHour == 0 && p.heldAt == 0:
			// Only keeping things: say so once, stop nothing.
			if p.outSince > 0 || p.storeHour == 0 {
				break
			}
			var agrees bool
			if agrees, err = s.ledgerAgrees(p.id); err != nil || !agrees {
				break
			}
			s.db.Exec(`INSERT INTO billing_status(user_id, out_since, out_mailed_at) VALUES (?, ?, ?)
ON CONFLICT (user_id) DO UPDATE SET out_since = EXCLUDED.out_since, out_mailed_at = EXCLUDED.out_mailed_at`, p.id, now, now)
			s.sendMail(s.keptOutMail(p))
			log.Printf("billing: %s has no credits left and keeps storage", p.email)
		default:
			var agrees bool
			if agrees, err = s.ledgerAgrees(p.id); err != nil || !agrees {
				break // nothing stops on a kept balance the ledger doesn't bear out
			}
			if p.outSince == 0 {
				p.outSince = now
				s.db.Exec(`INSERT INTO billing_status(user_id, out_since, out_mailed_at) VALUES (?, ?, ?)
ON CONFLICT (user_id) DO UPDATE SET out_since = EXCLUDED.out_since, out_mailed_at = EXCLUDED.out_mailed_at`, p.id, now, now)
				s.sendMail(s.outOfCreditsMail(p, now+grace))
				log.Printf("billing: %s has no credits left: sandboxes end, apps and VPSs stop at %s", p.email,
					time.UnixMilli(now+grace).UTC().Format(time.RFC3339))
			}
			err = s.endSandboxesOf(p.id)
			if err == nil && now-p.outSince >= grace {
				err = s.holdForCredits(p, now)
			}
		}
		if err != nil {
			log.Printf("billing: %s: %v", p.email, err)
		}
	}
	return nil
}

// ledgerAgrees reports whether the balance the database keeps for a person
// (credit_balances, which a trigger adds every ledger row to) is what their
// ledger adds up to. The stop at zero asks it before stopping anything: a
// kept balance that went wrong must not stop someone who has credits. When
// the two differ, it mends the kept balance from the ledger and says so; the
// next round goes by the mended one. Holding the person's balance row while it
// adds up the ledger keeps out a ledger row written meanwhile (its trigger
// waits for the row).
func (s *Server) ledgerAgrees(userID string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var kept, sum int64
	if err := tx.QueryRow(`SELECT balance_mc FROM credit_balances WHERE user_id = ? FOR UPDATE`, userID).Scan(&kept); err != nil && err != sql.ErrNoRows {
		return false, err
	}
	if err := tx.QueryRow(`SELECT COALESCE(SUM(delta_mc), 0) FROM credit_ledger WHERE user_id = ?`, userID).Scan(&sum); err != nil {
		return false, err
	}
	if kept == sum {
		return true, nil
	}
	log.Printf("billing: %s's kept balance was %d mc but the ledger adds up to %d mc: mended from the ledger; nothing stopped this round", userID, kept, sum)
	if _, err := tx.Exec(`INSERT INTO credit_balances(user_id, balance_mc) VALUES (?, ?)
ON CONFLICT (user_id) DO UPDATE SET balance_mc = EXCLUDED.balance_mc`, userID, sum); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

// endSandboxesOf ends the sandboxes a person pays for: those on community
// machines, or not yet on any machine.
func (s *Server) endSandboxesOf(userID string) error {
	rows, err := s.db.Query(`SELECT `+labCols+` FROM lab_sessions
WHERE kind = 'sandbox' AND payer_id = ? AND state IN ('starting','ready')
  AND (machine_id = '' OR machine_id IN (SELECT id FROM machines WHERE org_id IS NULL))`, userID)
	if err != nil {
		return err
	}
	var live []labRow
	for rows.Next() {
		l, err := scanLab(rows)
		if err != nil {
			rows.Close()
			return err
		}
		live = append(live, l)
	}
	rows.Close()
	now := nowMS()
	for _, l := range live {
		if err := s.labChange(l, `state = 'ended', ended_at = ?, error = ?`, now, noCreditsNote); err != nil {
			return err
		}
	}
	if len(live) > 0 {
		log.Printf("billing: ended %d sandbox(es) of %s: no credits left", len(live), userID)
	}
	return nil
}

// holdForCredits stops what a person still out of credits pays for after the grace
// period: it pauses their apps, powers off their VPSs, and stops their job
// runs and the lab sessions they pay for. Run again while they stay out, it
// stops whatever came back meanwhile.
func (s *Server) holdForCredits(p payer, now int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var wake, apps, vpss []string
	rows, err := tx.Query(`SELECT id, name FROM workloads WHERE created_by = ? AND org_id IS NULL AND kind = ? AND state = 'active'`,
		p.id, proto.KindService)
	if err != nil {
		return err
	}
	type app struct{ id, name string }
	var stop []app
	for rows.Next() {
		var a app
		rows.Scan(&a.id, &a.name)
		stop = append(stop, a)
	}
	rows.Close()
	for _, a := range stop {
		wake = append(wake, stopCopies(tx, a.id, now)...)
		tx.Exec(`UPDATE workloads SET state = 'paused', held = ? WHERE id = ?`, heldCredits, a.id)
		apps = append(apps, a.name)
	}
	// A VPS on the person's own machine costs them nothing to run: powering
	// it off would save nothing (its disk is kept either way).
	rows, err = tx.Query(`UPDATE vps SET power = 'off', held = ?, updated_at = ?
WHERE created_by = ? AND org_id IS NULL AND power = 'on' AND state NOT IN (?, ?)
  AND machine_id NOT IN (SELECT id FROM machines WHERE owner_id = ?) RETURNING id, name, machine_id`,
		heldCredits, now, p.id, vpsDeleting, vpsLost, p.id)
	if err != nil {
		return err
	}
	type vm struct{ id, name, machine string }
	var off []vm
	for rows.Next() {
		var v vm
		rows.Scan(&v.id, &v.name, &v.machine)
		off = append(off, v)
	}
	rows.Close()
	for _, v := range off {
		vpsEvent(tx, v.id, "powered off: its owner has no credits left", now)
		if v.machine != "" {
			bumpVersion(tx, v.machine)
			wake = append(wake, v.machine)
		}
		vpss = append(vpss, v.name)
	}
	runs := s.idsTx(tx, `SELECT id FROM workloads WHERE created_by = ? AND org_id IS NULL AND kind = ? AND state IN `+runActive,
		p.id, proto.KindJob)
	for _, id := range runs {
		ms, err := endRun(tx, id, runCancelled, "stopped: "+noCreditsNote, now)
		if err != nil {
			return err
		}
		wake = append(wake, ms...)
	}
	first := p.heldAt == 0
	if first {
		tx.Exec(`INSERT INTO billing_status(user_id, out_since, held_at) VALUES (?, ?, ?)
ON CONFLICT (user_id) DO UPDATE SET held_at = EXCLUDED.held_at`, p.id, p.outSince, now)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, m := range wake {
		s.waits.wake(m)
	}
	if len(off) > 0 {
		s.kickAssigner() // powered-off VPSs free room
	}
	// Lab sessions the person pays for, on community machines.
	labs, err := s.db.Query(`SELECT `+labCols+` FROM lab_sessions
WHERE kind = 'lab' AND payer_id = ? AND state IN ('starting','ready')
  AND (machine_id = '' OR machine_id IN (SELECT id FROM machines WHERE org_id IS NULL))`, p.id)
	if err != nil {
		return err
	}
	var live []labRow
	for labs.Next() {
		if l, err := scanLab(labs); err == nil {
			live = append(live, l)
		}
	}
	labs.Close()
	for _, l := range live {
		if err := s.labChange(l, `state = 'ended', ended_at = ?`, now); err != nil {
			return err
		}
	}
	if first || len(apps)+len(vpss)+len(runs)+len(live) > 0 {
		log.Printf("billing: %s still has no credits: paused %d app(s), powered off %d VPS(s), stopped %d job run(s) and %d lab session(s)",
			p.email, len(apps), len(vpss), len(runs), len(live))
	}
	if first {
		s.sendMail(s.heldMail(p, apps, vpss, len(runs), len(live)))
	}
	return nil
}

// billingBack brings back what the stop at zero held, once the person's
// balance is above zero again: paused apps are placed again and VPSs powered
// off for it start.
func (s *Server) billingBack(p payer, now int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	wake, apps, on, err := s.startHeld(tx, p.id, heldCredits, "started again: its owner has credits again", now)
	if err != nil {
		return err
	}
	tx.Exec(`UPDATE billing_status SET out_since = 0, held_at = 0 WHERE user_id = ?`, p.id)
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, m := range wake {
		s.waits.wake(m)
	}
	s.kickAssigner()
	if p.heldAt > 0 {
		log.Printf("billing: %s has credits again: %d app(s) and %d VPS(s) start again", p.email, apps, on)
		s.sendMail(s.backMail(p, apps, on))
	}
	return nil
}

// startHeld starts again, in tx, the apps and VPSs that were stopped for why
// (workloads.held, vps.held). It returns the machines to wake once tx commits
// and how many of each.
func (s *Server) startHeld(tx *sql.Tx, userID, why, event string, now int64) (wake []string, apps, vpss int, err error) {
	res, err := tx.Exec(`UPDATE workloads SET state = 'active', held = '' WHERE created_by = ? AND held = ? AND state = 'paused'`, userID, why)
	if err != nil {
		return nil, 0, 0, err
	}
	n, _ := res.RowsAffected()
	rows, err := tx.Query(`UPDATE vps SET power = 'on', held = '', updated_at = ?,
  state = CASE WHEN machine_id = '' AND state = 'stopped' THEN 'waiting' ELSE state END
WHERE created_by = ? AND held = ? AND power = 'off' AND state NOT IN (?, ?) RETURNING id, machine_id`,
		now, userID, why, vpsDeleting, vpsLost)
	if err != nil {
		return nil, 0, 0, err
	}
	type vm struct{ id, machine string }
	var on []vm
	for rows.Next() {
		var v vm
		rows.Scan(&v.id, &v.machine)
		on = append(on, v)
	}
	rows.Close()
	for _, v := range on {
		vpsEvent(tx, v.id, event, now)
		if v.machine != "" {
			bumpVersion(tx, v.machine)
			wake = append(wake, v.machine)
		}
	}
	tx.Exec(`UPDATE vps SET held = '' WHERE created_by = ? AND held = ?`, userID, why) // any deleted meanwhile
	return wake, int(n), len(on), nil
}

// idsTx is the first column of a query's rows, in tx.
func (s *Server) idsTx(tx *sql.Tx, q string, args ...any) []string {
	rows, err := tx.Query(q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

// The emails of the stop at zero.

func (s *Server) lowCreditsMail(p payer) mail {
	left := time.Duration(float64(p.balance) / float64(max(p.perHour(), 1)) * float64(time.Hour))
	what := "your apps, VPSs and sandboxes spend"
	if p.spendHour == 0 {
		what = "what you keep costs" // only storage
	}
	lines := []string{greeting(p.name),
		fmt.Sprintf("Your Meshly account has %s credits left. At what %s now (%s an hour), they run out in about %s.",
			creditWords(p.balance), what, costWords(p.perHour()), roughly(left))}
	if p.spendHour > 0 {
		lines = append(lines, "When they run out, sandboxes end at once, and "+roughly(s.billingGrace())+" later apps pause and VPSs power off. Add credits before then and nothing stops.")
	} else {
		lines = append(lines, "When they run out, nothing new that costs credits can start until you add some.")
	}
	return s.billingMail(p, "low", "Your Meshly credits run out in about "+roughly(left), "Your credits are running low", lines, "Add credits")
}

func (s *Server) outOfCreditsMail(p payer, holdAt int64) mail {
	lines := []string{greeting(p.name),
		"Your Meshly account has no credits left. Any sandboxes it was running have ended, and nothing new that costs credits can start.",
		fmt.Sprintf("Your apps pause and your VPSs power off at %s, %s from now, unless you add credits before then. Their disks and settings are kept, and they start again by themselves once you add credits.",
			time.UnixMilli(holdAt).UTC().Format("15:04 UTC on 2 January"), roughly(s.billingGrace()))}
	if p.storeHour > 0 {
		lines = append(lines, keptLine(p))
	}
	return s.billingMail(p, "out", "Your Meshly credits have run out", "Your credits have run out", lines, "Add credits")
}

// keptOutMail tells someone who only keeps things (no app, VPS or sandbox
// running) that their credits ran out. Nothing stops.
func (s *Server) keptOutMail(p payer) mail {
	lines := []string{greeting(p.name),
		"Your Meshly account has no credits left, so nothing new that costs credits can start.",
		keptLine(p)}
	return s.billingMail(p, "out", "Your Meshly credits have run out", "Your credits have run out", lines, "Add credits")
}

func keptLine(p payer) string {
	cost := costWords(p.storeHour) + " credits an hour"
	return "What you keep still costs credits while it is kept: VPS disks, snapshots, public addresses and sandbox volumes, " + cost +
		" now. Your balance goes below zero meanwhile; add credits, or delete what you no longer need."
}

func (s *Server) heldMail(p payer, apps, vpss []string, runs, labs int) mail {
	lines := []string{greeting(p.name), "Your Meshly account still has no credits, so what it was paying for has stopped:"}
	if len(apps) > 0 {
		lines = append(lines, "Apps paused: "+strings.Join(apps, ", ")+".")
	}
	if len(vpss) > 0 {
		lines = append(lines, "VPSs powered off: "+strings.Join(vpss, ", ")+".")
	}
	if runs > 0 {
		lines = append(lines, fmt.Sprintf("Job runs stopped: %d. Scheduled runs are skipped until you add credits.", runs))
	}
	if labs > 0 {
		lines = append(lines, fmt.Sprintf("Lab sessions ended: %d.", labs))
	}
	lines = append(lines, "Nothing was deleted. Add credits and your apps and VPSs start again by themselves within a minute.")
	return s.billingMail(p, "held", "Your Meshly apps and VPSs have stopped", "Your apps and VPSs have stopped", lines, "Add credits")
}

func (s *Server) backMail(p payer, apps, vpss int) mail {
	lines := []string{greeting(p.name), fmt.Sprintf("Thanks: your account has credits again, so what stopped is starting again: %d app(s) and %d VPS(s).", apps, vpss)}
	return s.billingMail(p, "back", "Your Meshly apps and VPSs are starting again", "You're running again", lines, "Open Meshly")
}

func (s *Server) billingMail(p payer, kind, subject, heading string, lines []string, button string) mail {
	parts := mailParts{Heading: heading, Lines: lines, Button: button, Link: s.dashboardURL() + "/credits", Site: s.site(),
		Small: []string{"You get these emails because your Meshly account pays for what it runs on others' machines."}}
	html, text := parts.render()
	return mail{ID: newID("bm"), To: p.email, Subject: subject, Text: text, HTML: html, Kind: "billing-" + kind}
}

// creditWords is millicredits in whole credits, as people read them: 1,234.
func creditWords(mc int64) string {
	n := mc / 1000
	neg := n < 0
	if neg {
		n = -n
	}
	digits := fmt.Sprint(n)
	var b strings.Builder
	for i, c := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// costWords is a price in credits, with its part of a credit when it has one:
// "18", "11.25", "0.8". creditWords leaves that part out, which is right for a
// balance but would show a small price as 0.
func costWords(mc int64) string {
	if mc%1000 == 0 || mc < 0 || mc >= 100_000 {
		return creditWords(mc)
	}
	return strconv.FormatFloat(math.Ceil(float64(mc)/10)/100, 'f', -1, 64)
}

// leftWords is a balance beside a small price, never more than there is.
func leftWords(mc int64) string { return costWords(mc / 10 * 10) }

// roughly is a duration as people say it: "3 hours", "45 minutes".
func roughly(d time.Duration) string {
	switch {
	case d >= 2*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	case d >= time.Hour:
		return "an hour"
	case d >= 2*time.Minute:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	}
	return "a minute"
}

// handleGrantCredits: the platform's admin gives a person credits, or takes
// some back with a negative amount, saying why; the person sees the reason in
// their history. POST /api/v1/admin/users/{id}/credits
// {"credits": 1000, "reason": "a refund for Tuesday's outage"}.
func (s *Server) handleGrantCredits(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Credits float64 `json:"credits"`
		Reason  string  `json:"reason"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	mc := int64(math.Round(req.Credits * 1000))
	reason := strings.TrimSpace(req.Reason)
	switch {
	case mc == 0 || math.IsNaN(req.Credits):
		fail(w, 400, "say how many credits to give, or a negative number to take back")
		return
	case math.Abs(req.Credits) > grantMaxCredits:
		fail(w, 400, "at most 10,000,000 credits at once")
		return
	case reason == "" || len(reason) > 200:
		fail(w, 400, "say why, in at most 200 characters: the person sees it in their history")
		return
	}
	id := r.PathValue("id")
	var exists bool
	s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM users WHERE id = ?)`, id).Scan(&exists)
	if !exists {
		fail(w, 404, "no such person")
		return
	}
	what := "given by Meshly: "
	if mc < 0 {
		what = "taken back by Meshly: "
	}
	if _, err := s.db.Exec(`INSERT INTO credit_ledger(user_id, delta_mc, reason, kind, by_user, at) VALUES(?,?,?,'grant',?,?)`,
		id, mc, what+reason, u.ID, nowMS()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.kickBilling()
	writeJSON(w, 200, s.creditsOf(id))
}
