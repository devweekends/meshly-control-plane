package cp

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Leases and credits. A lease is one copy of an app holding units of a
// provider's capacity, from the moment it runs until it stops (or, for a
// standby that is promoted, until its role changes). Every MeterEvery the meter
// bills each lease for the time since it was last billed: the consumer pays,
// the provider earns, as two rows of the credit ledger. Balances are sums.
// Inside an organization nobody pays: its leases only record usage.
//
// A job's run is billed per run-minute: while it runs it is billed like any
// copy, and when it ends its lease is rounded up to a whole minute, so a run
// of 61 seconds pays for 2 minutes. A service is billed to the millisecond.
//
// Credits are kept as millicredits (1 credit = 1000).

const (
	// ratePrimaryMC is what one unit costs for an hour while it serves: an
	// app's copy, a job's run, a lab session or a sandbox. Time is still
	// billed by the minute or finer; an hour keeps the rates whole numbers.
	ratePrimaryMC = 9000
	// rateStandbyMC: a warm standby holds capacity but serves nobody.
	rateStandbyMC = ratePrimaryMC / 4
	// rateVPSMC: a VPS runs for weeks, so an hour of it costs less. Its disk,
	// snapshots and address are charged apart (storagebill.go).
	rateVPSMC = 2100
	// welcomeMC is given to every new account, so a consumer can deploy at once.
	welcomeMC = 1_000_000
	// ledgerDays is how far back a person's history shows what ran, by the day.
	ledgerDays = 30

	hourMS = int64(time.Hour / time.Millisecond)
)

// rateMC is what one unit of a lease with this role costs an hour, in
// millicredits.
func rateMC(role string) int64 {
	switch role {
	case "standby":
		return rateStandbyMC
	case "vps":
		return rateVPSMC
	}
	return ratePrimaryMC
}

// leaseRateSQL is rateMC times a lease's units, in SQL: what a lease costs an
// hour. prefix is the leases table's alias with its dot, or "".
func leaseRateSQL(prefix string) string {
	return fmt.Sprintf(`%[1]sunits * CASE %[1]srole WHEN 'standby' THEN %[2]d WHEN 'vps' THEN %[3]d ELSE %[4]d END`,
		prefix, rateStandbyMC, rateVPSMC, ratePrimaryMC)
}

// openLease starts billing an instance that has started running (or has just
// changed role). It does nothing if the instance already has an open lease.
func openLease(tx *sql.Tx, instanceID string, now int64) error {
	_, err := tx.Exec(`INSERT INTO leases(id, instance_id, workload_id, machine_id, consumer_id, provider_id, org_id, units, role, start_at, billed_until)
SELECT ?, i.id, i.workload_id, i.machine_id, w.created_by, m.owner_id, w.org_id, w.units, i.role, ?, ?
FROM instances i JOIN workloads w ON w.id = i.workload_id JOIN machines m ON m.id = i.machine_id
WHERE i.id = ? AND NOT EXISTS (SELECT 1 FROM leases l WHERE l.instance_id = i.id AND l.end_at = 0)`,
		newID("l"), now, now, instanceID)
	return err
}

func (s *Server) meterLoop() {
	s.loop(s.cfg.MeterEvery, nil, func() {
		if err := s.meterOnce(nowMS()); err != nil {
			log.Printf("meter: %v", err)
		}
	})
}

// meterOnce closes the leases of copies that stopped, then bills every lease
// up to now (or up to its end). Each lease's bill is a transaction of its own
// (billLease), so one that fails can't hold up the others' (it is billed in a
// later round), and no minute is billed twice.
func (s *Server) meterOnce(now int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE leases l SET end_at = i.ended_at FROM instances i
WHERE i.id = l.instance_id AND l.end_at = 0 AND i.ended_at > 0`); err != nil {
		return err
	}
	if err := syncLabLeases(tx, now, ""); err != nil { // a change of a lab session not yet followed (labs.go)
		return err
	}
	// A VPS's lease points at the VPS (vps.go), a lab session's at the session
	// (labs.go), an app copy's at its workload. A sandbox (sandboxes.go) is
	// named by its id: "ran sandbox sbx_… (lab)".
	rows, err := tx.Query(`SELECT l.id, l.consumer_id, l.provider_id, l.units, l.role, l.billed_until, l.end_at,
  COALESCE(w.name, v.name, CASE WHEN ls.kind = 'sandbox' THEN 'sandbox ' || ls.id ELSE ls.lab_slug END, ''), l.org_id IS NOT NULL, l.start_at, COALESCE(w.kind, CASE WHEN ls.id IS NULL THEN 'vps' ELSE 'lab' END)
FROM leases l LEFT JOIN workloads w ON w.id = l.workload_id LEFT JOIN vps v ON v.id = l.workload_id
  LEFT JOIN lab_sessions ls ON ls.id = l.workload_id
WHERE l.billed_until < CASE WHEN l.end_at > 0 THEN l.end_at ELSE ? END`, now)
	if err != nil {
		return err
	}
	var bills []leaseBill
	for rows.Next() {
		var b leaseBill
		var end int64
		var kind string
		rows.Scan(&b.id, &b.consumer, &b.provider, &b.units, &b.role, &b.from, &end, &b.app, &b.inOrg, &b.start, &kind)
		b.to = now
		if end > 0 {
			b.to = end
			if kind == proto.KindJob {
				b.to = wholeMinutes(b.start, end)
			}
		}
		bills = append(bills, b)
	}
	rows.Close()
	if err := tx.Commit(); err != nil {
		return err
	}
	var failed []string
	for _, b := range bills {
		if err := s.billLease(b, now); err != nil {
			failed = append(failed, b.id+": "+err.Error())
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d lease(s) not billed this round: %s", len(failed), strings.Join(failed, "; "))
	}
	return nil
}

// leaseBill is what one lease owes since its last bill.
type leaseBill struct {
	id, consumer, provider, role, app string
	units                             int64
	start, from, to                   int64
	inOrg                             bool
}

// billLease writes one lease's bill: the consumer's usage row and the
// provider's earning row, and billed_until moved from exactly where the
// round read it, all in one transaction. A bill another round already wrote
// (billed_until moved meanwhile) is not written again.
func (s *Server) billLease(b leaseBill, now int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE leases SET billed_until = ? WHERE id = ? AND billed_until = ?`, b.to, b.id, b.from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	// What the lease owes from its start to `to`, less what it owed at the
	// last bill: each bill rounds down, but the roundings don't add up, so a
	// lease's bills always sum to its whole time.
	owed := func(t int64) int64 { return b.units * rateMC(b.role) * (t - b.start) / hourMS }
	if mc := owed(b.to) - owed(b.from); mc > 0 && !b.inOrg {
		if b.consumer != "" {
			if _, err := tx.Exec(`INSERT INTO credit_ledger(user_id, lease_id, delta_mc, reason, kind, at) VALUES(?,?,?,?,'usage',?)`,
				b.consumer, b.id, -mc, "ran "+b.app+" ("+b.role+")", now); err != nil {
				return err
			}
		}
		if b.provider != "" {
			if _, err := tx.Exec(`INSERT INTO credit_ledger(user_id, lease_id, delta_mc, reason, kind, at) VALUES(?,?,?,?,'earning',?)`,
				b.provider, b.id, mc, "hosted "+b.app+" ("+b.role+")", now); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// wholeMinutes is end moved forward so that start to end is a whole number of
// minutes: a job's run is billed for every minute it started.
func wholeMinutes(start, end int64) int64 {
	const minute = 60_000
	return start + (end-start+minute-1)/minute*minute
}

// credits is a person's balance and what they earned and spent, in credits,
// and what their open leases cost and earn an hour right now: the dashboard
// says from these how long a balance lasts (decision 0030).
type credits struct {
	Balance      float64 `json:"balance"`
	Earned       float64 `json:"earned"`
	Spent        float64 `json:"spent"`
	SpendPerHour float64 `json:"spend_per_hour"`
	EarnPerHour  float64 `json:"earn_per_hour"`
}

func (s *Server) creditsOf(userID string) credits {
	var bal, earned, spent, spendHour, earnHour int64
	s.db.QueryRow(`SELECT COALESCE(SUM(delta_mc), 0),
  COALESCE(SUM(delta_mc) FILTER (WHERE lease_id != '' AND delta_mc > 0), 0),
  COALESCE(SUM(-delta_mc) FILTER (WHERE lease_id != '' AND delta_mc < 0), 0)
FROM credit_ledger WHERE user_id = ?`, userID).Scan(&bal, &earned, &spent)
	// The rates the meter bills (rateMC), for the open leases: an app copy's
	// or a VPS's. Inside an organization (org_id set) nobody pays.
	rate := leaseRateSQL("")
	if err := s.db.QueryRow(`SELECT
  COALESCE(SUM(`+rate+`) FILTER (WHERE consumer_id = ?), 0),
  COALESCE(SUM(`+rate+`) FILTER (WHERE provider_id = ?), 0)
FROM leases WHERE end_at = 0 AND org_id IS NULL AND (consumer_id = ? OR provider_id = ?)`,
		userID, userID, userID, userID).Scan(&spendHour, &earnHour); err != nil {
		log.Printf("credits: rates for %s: %v", userID, err)
	}
	return credits{Balance: float64(bal) / 1000, Earned: float64(earned) / 1000, Spent: float64(spent) / 1000,
		SpendPerHour: float64(spendHour) / 1000, EarnPerHour: float64(earnHour) / 1000}
}

type ledgerEntry struct {
	At     int64   `json:"at"`
	Since  int64   `json:"since,omitempty"` // a day's line: its first charge (at is its last)
	Delta  float64 `json:"delta"`
	Reason string  `json:"reason"`
	Kind   string  `json:"kind"` // usage, earning, storage, welcome, purchase, refund, grant, other
}

// handleCredits: the person's balance and their last ledger rows.
func (s *Server) handleCredits(w http.ResponseWriter, r *http.Request, u account) {
	// What runs adds a row a minute, so it is shown as one line a day for each
	// app (its warm standby included) or thing kept, for the last ledgerDays;
	// purchases, refunds, gifts and welcome credits keep their own lines.
	zone := r.URL.Query().Get("tz") // whose days: the reader's
	if _, err := time.LoadLocation(zone); err != nil || zone == "" || zone == "Local" {
		zone = "UTC"
	}
	rows, err := s.db.Query(`SELECT at, since, delta, reason, kind FROM (
  SELECT MAX(at) AS at, MIN(at) AS since, SUM(delta_mc)::bigint AS delta, what AS reason, kind, MAX(id) AS id FROM (
    SELECT id, at, delta_mc, kind, regexp_replace(reason, ' \((primary|standby)\)$', '') AS what,
      (to_timestamp(at / 1000.0) AT TIME ZONE CAST(? AS TEXT))::date AS day
    FROM credit_ledger WHERE user_id = ? AND kind IN ('usage', 'earning', 'storage') AND at > ?) r
  GROUP BY what, kind, day
  UNION ALL
  SELECT at, 0, delta_mc, reason, kind, id FROM credit_ledger WHERE user_id = ? AND kind NOT IN ('usage', 'earning', 'storage')) l
ORDER BY at DESC, id DESC LIMIT 200`, zone, u.ID, time.Now().AddDate(0, 0, -ledgerDays).UnixMilli(), u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []ledgerEntry{}
	for rows.Next() {
		var e ledgerEntry
		var mc int64
		rows.Scan(&e.At, &e.Since, &mc, &e.Reason, &e.Kind)
		e.Delta = float64(mc) / 1000
		out = append(out, e)
	}
	writeJSON(w, 200, map[string]any{"credits": s.creditsOf(u.ID), "ledger": out,
		"rates": map[string]any{"unit": map[string]int{"cpu_milli": unitCPU, "mem_mb": unitMem},
			"per_unit_hour": float64(ratePrimaryMC) / 1000, "standby_per_unit_hour": float64(rateStandbyMC) / 1000, "vps_per_unit_hour": float64(rateVPSMC) / 1000,
			"per_unit_minute": float64(ratePrimaryMC) / 60_000, "standby_per_unit_minute": float64(rateStandbyMC) / 60_000, // for an older dashboard
			"disk_gb_hour": s.cfg.Billing.DiskRate, "snapshot_gb_hour": s.cfg.Billing.SnapshotRate, "public_ip_hour": s.cfg.Billing.IPRate}})
}

type leaseView struct {
	ID       string  `json:"id"`
	App      string  `json:"app"`
	Role     string  `json:"role"`
	Machine  string  `json:"machine"`
	Consumer string  `json:"consumer"`
	Provider string  `json:"provider"`
	Org      string  `json:"org,omitempty"`
	Units    int     `json:"units"` // what it is billed for
	CPUMilli int     `json:"cpu_milli"`
	MemMB    int     `json:"mem_mb"`
	Start    int64   `json:"start"`
	End      int64   `json:"end,omitempty"` // 0 while open
	Credits  float64 `json:"credits"`       // billed so far
}

// handleLeases lists leases in the scope (admins), or the person's own as
// consumer or provider.
func (s *Server) handleLeases(w http.ResponseWriter, r *http.Request, u account) {
	sc := s.scopeOf(r, u)
	cond, args := sc.cond("l.org_id")
	if !u.IsAdmin && !u.runsOrg() {
		cond += ` AND (l.consumer_id = ? OR l.provider_id = ?)`
		args = append(args, u.ID, u.ID)
	}
	rows, err := s.db.Query(`SELECT l.id, w.name, l.role, COALESCE(m.name, l.machine_id), COALESCE(c.email, ''), COALESCE(p.email, ''),
  COALESCE(o.name, ''), l.units, w.cpu_milli, w.mem_mb, l.start_at, l.end_at,
  COALESCE((SELECT SUM(-delta_mc) FROM credit_ledger x WHERE x.lease_id = l.id AND x.delta_mc < 0), 0)
FROM leases l JOIN workloads w ON w.id = l.workload_id LEFT JOIN machines m ON m.id = l.machine_id
LEFT JOIN users c ON c.id = l.consumer_id LEFT JOIN users p ON p.id = l.provider_id LEFT JOIN orgs o ON o.id = l.org_id
WHERE `+cond+` ORDER BY l.start_at DESC LIMIT 300`, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []leaseView{}
	for rows.Next() {
		var v leaseView
		var mc int64
		rows.Scan(&v.ID, &v.App, &v.Role, &v.Machine, &v.Consumer, &v.Provider, &v.Org, &v.Units, &v.CPUMilli, &v.MemMB, &v.Start, &v.End, &mc)
		v.Credits = float64(mc) / 1000
		out = append(out, v)
	}
	writeJSON(w, 200, out)
}

// usageView is what one app used, summed over its leases: how long its copies
// ran and how much CPU and memory they held meanwhile. In an organization this
// is the record of who used what, since nobody pays credits there.
type usageView struct {
	App       string  `json:"app"`
	Removed   bool    `json:"removed,omitempty"`
	Owner     string  `json:"owner"` // email; empty once the person was removed
	Org       string  `json:"org,omitempty"`
	CPUMilli  int     `json:"cpu_milli"`
	MemMB     int     `json:"mem_mb"`
	Copies    int     `json:"copies"`  // leases: one per copy and role
	Running   int     `json:"running"` // of them, open now
	Minutes   float64 `json:"minutes"` // copy-minutes
	CoreHours float64 `json:"core_hours"`
	GBHours   float64 `json:"gb_hours"`
}

// handleUsage sums leases by app: in the scope for admins (an organization's
// admin: every member's apps), the person's own apps otherwise or with ?mine=1.
func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request, u account) {
	cond, args := s.scopeOf(r, u).cond("l.org_id")
	if (!u.IsAdmin && !u.runsOrg()) || r.URL.Query().Get("mine") != "" {
		cond += ` AND l.consumer_id = ?`
		args = append(args, u.ID)
	}
	now := nowMS()
	rows, err := s.db.Query(`SELECT w.name, w.state = 'removed', COALESCE(c.email, ''), COALESCE(o.name, ''), w.cpu_milli, w.mem_mb,
  COUNT(*), COUNT(*) FILTER (WHERE l.end_at = 0),
  COALESCE(SUM((CASE WHEN l.end_at > 0 THEN l.end_at ELSE ? END) - l.start_at), 0)
FROM leases l JOIN workloads w ON w.id = l.workload_id LEFT JOIN users c ON c.id = l.consumer_id LEFT JOIN orgs o ON o.id = l.org_id
WHERE `+cond+`
GROUP BY w.id, w.name, w.state, c.email, o.name, w.cpu_milli, w.mem_mb ORDER BY 9 DESC`, append([]any{now}, args...)...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []usageView{}
	for rows.Next() {
		var v usageView
		var ms int64
		rows.Scan(&v.App, &v.Removed, &v.Owner, &v.Org, &v.CPUMilli, &v.MemMB, &v.Copies, &v.Running, &ms)
		if i := strings.IndexByte(v.App, '~'); i > 0 { // a removed app's name was freed
			v.App = v.App[:i]
		}
		hours := float64(ms) / 3_600_000
		v.Minutes = hours * 60
		v.CoreHours = hours * float64(v.CPUMilli) / 1000
		v.GBHours = hours * float64(v.MemMB) / 1024
		out = append(out, v)
	}
	writeJSON(w, 200, out)
}
