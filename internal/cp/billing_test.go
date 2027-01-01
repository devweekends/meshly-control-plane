package cp

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Real billing (decision 0052): balances the database keeps, the admin's
// gifts, sandboxes paying for their CPUs, an hour of credits to start, and
// the stop at zero.

// balances is what the database keeps as a person's balance and what their
// ledger adds up to, in millicredits.
func balances(t *testing.T, s *Server, userID string) (kept, sum int64) {
	t.Helper()
	s.db.QueryRow(`SELECT COALESCE((SELECT balance_mc FROM credit_balances WHERE user_id = ?), 0)`, userID).Scan(&kept)
	s.db.QueryRow(`SELECT COALESCE(SUM(delta_mc), 0) FROM credit_ledger WHERE user_id = ?`, userID).Scan(&sum)
	return kept, sum
}

// give has the admin give (or, below zero, take back) credits.
func give(t *testing.T, admin *client, userID string, amount float64) credits {
	t.Helper()
	var cr credits
	if c := admin.do("POST", "/api/v1/admin/users/"+userID+"/credits", map[string]any{"credits": amount, "reason": "test"}, &cr); c != 200 {
		t.Fatalf("give %v credits: %d", amount, c)
	}
	return cr
}

func billingOf(t *testing.T, cl *client) billingStatus {
	t.Helper()
	var me struct {
		Billing billingStatus `json:"billing"`
	}
	if c := cl.do("GET", "/api/v1/me", nil, &me); c != 200 {
		t.Fatalf("me: %d", c)
	}
	return me.Billing
}

func TestCreditBalancesKeptByTheDatabase(t *testing.T) {
	s, base := newTestServer(t)
	alice, bob := newWeb(t, base), newWeb(t, base)
	a := signup(t, alice, "alice@example.com", roleConsumer, "")
	b := signup(t, bob, "bob@example.com", roleConsumer, "")
	if kept, sum := balances(t, s, a.ID); kept != welcomeMC || sum != welcomeMC {
		t.Fatalf("after signing up: kept %d, ledger %d", kept, sum)
	}
	var kind string
	s.db.QueryRow(`SELECT kind FROM credit_ledger WHERE user_id = ?`, a.ID).Scan(&kind)
	if kind != "welcome" {
		t.Fatalf("the welcome row's kind: %q", kind)
	}
	// Every row counts, several in one statement too.
	now := nowMS()
	if _, err := s.db.Exec(`INSERT INTO credit_ledger(user_id, lease_id, delta_mc, reason, kind, at) VALUES
  (?, 'l-1', -1500, 'ran x (primary)', 'usage', ?), (?, 'l-1', 1500, 'hosted x (primary)', 'earning', ?), (?, '', -250, 'test', 'other', ?)`,
		a.ID, now, b.ID, now, a.ID, now); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, b.ID} {
		if kept, sum := balances(t, s, id); kept != sum {
			t.Fatalf("%s: kept %d, ledger %d", id, kept, sum)
		}
	}
	if kept, _ := balances(t, s, a.ID); kept != welcomeMC-1750 {
		t.Fatalf("alice keeps %d", kept)
	}

	// A database from before: no kept balances and no kinds. Starting the
	// control plane on it adds the balances up from the ledger, once.
	for _, q := range []string{`DROP TRIGGER credit_ledger_balance ON credit_ledger`, `DROP TABLE credit_balances`, `UPDATE credit_ledger SET kind = ''`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.db.Exec(`INSERT INTO credit_ledger(user_id, delta_mc, reason, at) VALUES (?, -100, 'before', ?)`, b.ID, now)
	if _, err := s.db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, b.ID} {
		if kept, sum := balances(t, s, id); kept != sum || sum == 0 {
			t.Fatalf("%s after the upgrade: kept %d, ledger %d", id, kept, sum)
		}
	}
	kinds := map[string]string{}
	rows, err := s.db.Query(`SELECT reason, kind FROM credit_ledger`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var r, k string
		rows.Scan(&r, &k)
		kinds[r] = k
	}
	rows.Close()
	if kinds["welcome credits"] != "welcome" || kinds["ran x (primary)"] != "usage" || kinds["hosted x (primary)"] != "earning" ||
		kinds["test"] != "other" || kinds["before"] != "other" {
		t.Fatalf("kinds after the upgrade: %v", kinds)
	}
	// Starting again counts nothing twice, and new rows count again.
	if _, err := s.db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	s.db.Exec(`INSERT INTO credit_ledger(user_id, delta_mc, reason, kind, at) VALUES (?, 42, 'after', 'other', ?)`, b.ID, now)
	if kept, sum := balances(t, s, b.ID); kept != sum || kept != welcomeMC+1500-100+42 {
		t.Fatalf("after a second start and a new row: kept %d, ledger %d", kept, sum)
	}

	// A kept balance that went wrong is mended from the ledger before
	// anything stops for it.
	s.db.Exec(`UPDATE credit_balances SET balance_mc = -5 WHERE user_id = ?`, a.ID)
	if ok, err := s.ledgerAgrees(a.ID); err != nil || ok {
		t.Fatalf("a wrong kept balance agrees: %v %v", ok, err)
	}
	if kept, sum := balances(t, s, a.ID); kept != sum {
		t.Fatalf("not mended: kept %d, ledger %d", kept, sum)
	}
	if ok, err := s.ledgerAgrees(a.ID); err != nil || !ok {
		t.Fatalf("a mended balance: %v %v", ok, err)
	}
}

func TestAdminGivesAndTakesCredits(t *testing.T) {
	s, base := newTestServer(t)
	admin, alice := newWeb(t, base), newWeb(t, base)
	ad := signup(t, admin, "admin@example.com", roleConsumer, "") // the first account is the platform's admin
	a := signup(t, alice, "alice@example.com", roleConsumer, "")
	path := "/api/v1/admin/users/" + a.ID + "/credits"
	if c := alice.do("POST", path, map[string]any{"credits": 1000, "reason": "please"}, nil); c != 403 {
		t.Fatalf("alice gives herself credits: %d", c)
	}
	for _, bad := range []map[string]any{
		{"credits": 0, "reason": "nothing"},
		{"credits": 100},
		{"credits": 100, "reason": "   "},
		{"credits": 100, "reason": strings.Repeat("x", 201)},
		{"credits": 10_000_001, "reason": "a typo"},
		{"credits": -10_000_001, "reason": "a typo"},
	} {
		if c := admin.do("POST", path, bad, nil); c != 400 {
			t.Fatalf("%v: %d", bad, c)
		}
	}
	if c := admin.do("POST", "/api/v1/admin/users/u-nobody/credits", map[string]any{"credits": 5, "reason": "x"}, nil); c != 404 {
		t.Fatalf("nobody: %d", c)
	}
	var cr credits
	if c := admin.do("POST", path, map[string]any{"credits": 1000, "reason": "sorry about Tuesday's outage"}, &cr); c != 200 || cr.Balance != 2000 {
		t.Fatalf("give: %d %+v", c, cr)
	}
	if c := admin.do("POST", path, map[string]any{"credits": -200.5, "reason": "a refund paid twice"}, &cr); c != 200 || cr.Balance != 1799.5 {
		t.Fatalf("take back: %d %+v", c, cr)
	}
	// Alice sees both, and why; the ledger keeps who.
	var hist struct {
		Ledger []ledgerEntry `json:"ledger"`
	}
	alice.do("GET", "/api/v1/credits", nil, &hist)
	if len(hist.Ledger) != 3 || hist.Ledger[0].Kind != "grant" || hist.Ledger[0].Delta != -200.5 ||
		hist.Ledger[0].Reason != "taken back by Meshly: a refund paid twice" || hist.Ledger[1].Reason != "given by Meshly: sorry about Tuesday's outage" ||
		hist.Ledger[2].Kind != "welcome" {
		t.Fatalf("alice's history: %+v", hist.Ledger)
	}
	var by string
	s.db.QueryRow(`SELECT by_user FROM credit_ledger WHERE user_id = ? AND kind = 'grant' LIMIT 1`, a.ID).Scan(&by)
	if by != ad.ID {
		t.Fatalf("given by %q, want the admin %q", by, ad.ID)
	}
	if kept, sum := balances(t, s, a.ID); kept != sum || kept != 1_799_500 {
		t.Fatalf("kept %d, ledger %d", kept, sum)
	}
}

// Starting an app or a VPS someone pays for takes an hour of it in credits;
// inside an organization nobody pays, so nothing is asked.
func TestStartNeedsAnHourOfCredits(t *testing.T) {
	_, base := newTestServer(t)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	carol := newWeb(t, base)
	c := signup(t, carol, "carol@example.com", roleConsumer, "")
	app := func(name, size string, more map[string]any) map[string]any {
		body := map[string]any{"name": name, "image": "docker.io/traefik/whoami", "port": 80, "size": size}
		for k, v := range more {
			body[k] = v
		}
		return body
	}

	// 100 credits. Three large copies cost 108 an hour.
	give(t, admin, c.ID, -900)
	var e map[string]string
	if code := carol.do("POST", "/api/v1/deployments", app("big", "large", map[string]any{"mode": "active", "replicas": 3}), &e); code != 402 ||
		e["code"] != "no_credits" || !strings.Contains(e["error"], "costs 108 credits an hour and you have 100") {
		t.Fatalf("three large copies: %d %v", code, e)
	}
	// A large app with a warm standby: 4 units at 9 + 2.25, 45 an hour.
	if code := carol.do("POST", "/api/v1/deployments", app("big", "large", map[string]any{"mode": "standby"}), nil); code != 200 {
		t.Fatalf("a large app with a standby: %d", code)
	}

	// 3.5 credits: not an hour of the smallest app (9) or a medium VPS (4.2).
	give(t, admin, c.ID, -96.5)
	if code := carol.do("POST", "/api/v1/deployments", app("small", "small", nil), &e); code != 402 || !strings.Contains(e["error"], "costs 9 credits an hour and you have 3.5") {
		t.Fatalf("a small app with 3.5 credits: %d %v", code, e)
	}
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "image": "ubuntu-24.04", "size": "medium"}, &e); code != 402 ||
		!strings.Contains(e["error"], "costs 4.2 credits an hour and you have 3.5") {
		t.Fatalf("a VPS with 3.5 credits: %d %v", code, e)
	}
	// None at all: refused before anything else is weighed.
	give(t, admin, c.ID, -60)
	if code := carol.do("POST", "/api/v1/deployments", app("small", "small", nil), &e); code != 402 || !strings.Contains(e["error"], "no credits left") {
		t.Fatalf("an app with no credits: %d %v", code, e)
	}

	// In an organization: no credits, and no need of them.
	dave := newWeb(t, base)
	signup(t, dave, "dave@example.com", roleConsumer, "create:Acme")
	if code := dave.do("POST", "/api/v1/deployments", app("intranet", "large", nil), nil); code != 200 {
		t.Fatalf("an organization's app: %d", code)
	}
}

// The stop at zero for apps, VPSs and job runs: a warning while credits run
// low, an email at zero, everything stopped after the grace period, and
// everything back by itself once there are credits again.
func TestStopAtZero(t *testing.T) {
	s, base, mails := withMail(t, nil)
	admin := newWeb(t, base)
	welcomed(t, s, admin, "admin@example.com", roleConsumer)
	bob := newDesktop(t, base)
	welcomed(t, s, bob, "bob@example.com", roleProvider)
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	m.sync(proto.SyncRequest{})
	carol := newWeb(t, base)
	c := welcomed(t, s, carol, "carol@example.com", roleConsumer)

	// An app, a VPS and a job run, all on Bob's machine and paid by Carol.
	if code := carol.do("POST", "/api/v1/deployments", map[string]any{"name": "shop", "image": "docker.io/traefik/whoami", "port": 80, "size": "medium"}, nil); code != 200 {
		t.Fatalf("deploy: %d", code)
	}
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "image": "ubuntu-24.04", "size": "medium"}, nil); code != 200 {
		t.Fatalf("vps: %d", code)
	}
	if code := carol.do("POST", "/api/v1/jobs", map[string]any{"name": "report", "image": "docker.io/library/alpine"}, nil); code != 200 {
		t.Fatalf("job: %d", code)
	}
	if code := carol.do("POST", "/api/v1/jobs/report/runs", nil, nil); code != 200 {
		t.Fatalf("run: %d", code)
	}
	s.assignOnce()
	var vpsID string
	s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&vpsID)
	d, _ := m.sync(proto.SyncRequest{})
	shop, ok1 := findSpec(d, "shop")
	run := getJob(t, carol, "report").Last
	runSpec, ok2 := findSpec(d, run.Name)
	if _, ok3 := vpsSpecOf(d, "box"); !ok1 || !ok2 || !ok3 {
		t.Fatalf("placed: %+v %+v", d.Instances, d.VPS)
	}
	report := running(shop.ID, runSpec.ID)
	report.VPS = []proto.VPSReport{{ID: vpsID, Generation: 1, State: proto.VPSRunning}}
	m.sync(report)
	var open int
	s.db.QueryRow(`SELECT COUNT(*) FROM leases WHERE consumer_id = ? AND end_at = 0`, c.ID).Scan(&open)
	if open != 3 {
		t.Fatalf("%d open leases, want 3", open)
	}

	// 50 credits at 31.2 an hour (an app of 2 units at 9, a VPS of 2 at 2.1, a
	// run of 1 at 9): gone within a day, so a warning, and only one a day.
	give(t, admin, c.ID, -950)
	t0 := nowMS()
	if err := s.billingOnce(t0); err != nil {
		t.Fatal(err)
	}
	low := mails.next(t, "billing-low")
	if low.To != "carol@example.com" || !strings.Contains(low.Subject, "about an hour") || !strings.Contains(low.Text, "31.2 an hour") {
		t.Fatalf("the warning: %s / %s", low.Subject, low.Text)
	}
	s.billingOnce(t0 + 60_000)
	mails.none(t, "a second warning within a day")
	if b := billingOf(t, carol); b != (billingStatus{}) {
		t.Fatalf("with credits: %+v", b)
	}

	// No credits left: nothing new starts, and an email says when what runs stops.
	give(t, admin, c.ID, -600)
	var e map[string]string
	if code := carol.do("POST", "/api/v1/deployments", map[string]any{"name": "blog", "image": "docker.io/traefik/whoami", "port": 80}, &e); code != 402 || e["code"] != "no_credits" {
		t.Fatalf("a new app at zero: %d %v", code, e)
	}
	if code := carol.do("POST", "/api/v1/jobs/report/runs", nil, &e); code != 402 || e["code"] != "no_credits" {
		t.Fatalf("a job run at zero: %d %v", code, e)
	}
	t1 := t0 + 120_000
	if err := s.billingOnce(t1); err != nil {
		t.Fatal(err)
	}
	out := mails.next(t, "billing-out")
	if !strings.Contains(out.Text, "an hour from now") {
		t.Fatalf("the email at zero: %s", out.Text)
	}
	if b := billingOf(t, carol); b.OutSince != t1 || b.HoldAt != t1+time.Hour.Milliseconds() || b.HeldAt != 0 {
		t.Fatalf("out of credits: %+v", b)
	}
	var state string
	s.db.QueryRow(`SELECT state FROM workloads WHERE name = 'shop'`).Scan(&state)
	if v, _ := vpsOf(t, carol, "box"); state != "active" || v.Power != proto.VPSOn {
		t.Fatalf("stopped during the grace period: app %s, VPS %s", state, v.Power)
	}
	s.billingOnce(t1 + 59*60_000)
	mails.none(t, "still within the grace period")

	// The grace period over: the app pauses, the VPS powers off and the run stops.
	if err := s.billingOnce(t1 + time.Hour.Milliseconds()); err != nil {
		t.Fatal(err)
	}
	held := mails.next(t, "billing-held")
	if !strings.Contains(held.Text, "Apps paused: shop.") || !strings.Contains(held.Text, "VPSs powered off: box.") || !strings.Contains(held.Text, "Job runs stopped: 1.") {
		t.Fatalf("the email when they stop: %s", held.Text)
	}
	var dep deploymentView
	carol.do("GET", "/api/v1/deployments/shop", nil, &dep)
	if dep.Status != "paused" || !strings.Contains(dep.Detail, "credits") {
		t.Fatalf("the paused app: %s %s", dep.Status, dep.Detail)
	}
	if v, _ := vpsOf(t, carol, "box"); v.Power != proto.VPSOff {
		t.Fatalf("the VPS: %+v", v)
	}
	if r := getJob(t, carol, "report").Last; r.State != runCancelled || !strings.Contains(r.Note, noCreditsNote) {
		t.Fatalf("the run: %+v", r)
	}
	d, _ = m.sync(proto.SyncRequest{})
	sp, _ := vpsSpecOf(d, "box")
	if _, still := findSpec(d, "shop"); still || sp.Power != proto.VPSOff {
		t.Fatalf("the machine still runs them: %+v, VPS %+v", d.Instances, sp)
	}
	if b := billingOf(t, carol); b.HeldAt != t1+time.Hour.Milliseconds() || b.HoldAt != 0 {
		t.Fatalf("held: %+v", b)
	}
	// A paused app isn't changed or placed until there are credits again.
	if code := carol.do("POST", "/api/v1/deployments/shop/redeploy", nil, &e); code != 409 {
		t.Fatalf("redeploy a paused app: %d", code)
	}
	if code := carol.do("PUT", "/api/v1/deployments/shop/config", map[string]any{"env": map[string]string{"A": "b"}}, &e); code != 409 {
		t.Fatalf("change a paused app's variables: %d", code)
	}
	s.assignOnce()
	if d, _ = m.sync(proto.SyncRequest{}); len(d.Instances) != 0 {
		t.Fatalf("placed while paused: %+v", d.Instances)
	}
	s.billingOnce(t1 + time.Hour.Milliseconds() + 60_000)
	mails.none(t, "held already")

	// Credits again: back by themselves.
	give(t, admin, c.ID, 1000)
	if err := s.billingOnce(t1 + 2*time.Hour.Milliseconds()); err != nil {
		t.Fatal(err)
	}
	back := mails.next(t, "billing-back")
	if !strings.Contains(back.Text, "1 app(s) and 1 VPS(s)") {
		t.Fatalf("the email when they're back: %s", back.Text)
	}
	if b := billingOf(t, carol); b != (billingStatus{}) {
		t.Fatalf("back: %+v", b)
	}
	if v, _ := vpsOf(t, carol, "box"); v.Power != proto.VPSOn {
		t.Fatalf("the VPS is not on again: %+v", v)
	}
	var heldLeft int
	s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM workloads WHERE held != '') + (SELECT COUNT(*) FROM vps WHERE held != '')`).Scan(&heldLeft)
	if heldLeft != 0 {
		t.Fatalf("%d still marked held", heldLeft)
	}
	s.assignOnce()
	d, _ = m.sync(proto.SyncRequest{})
	sp, _ = vpsSpecOf(d, "box")
	if _, ok := findSpec(d, "shop"); !ok || sp.Power != proto.VPSOn {
		t.Fatalf("not running again: %+v, VPS %+v", d.Instances, sp)
	}
}

// What runs on a person's own machine costs them nothing, so it never stops
// for want of credits.
func TestOwnMachineIsNotSpending(t *testing.T) {
	s, base, mails := withMail(t, nil)
	admin := newWeb(t, base)
	welcomed(t, s, admin, "admin@example.com", roleConsumer)
	bob := newDesktop(t, base)
	b := welcomed(t, s, bob, "bob@example.com", roleProvider)
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	m.sync(proto.SyncRequest{})
	if code := bob.do("POST", "/api/v1/deployments", map[string]any{"name": "mine", "image": "docker.io/traefik/whoami", "port": 80}, nil); code != 200 {
		t.Fatalf("deploy: %d", code)
	}
	s.assignOnce()
	d, _ := m.sync(proto.SyncRequest{})
	sp, _ := findSpec(d, "mine")
	m.sync(running(sp.ID))
	give(t, admin, b.ID, -1100)
	start := nowMS()
	s.billingOnce(start)
	s.billingOnce(start + 2*time.Hour.Milliseconds())
	mails.none(t, "only his own machine runs his app")
	var state string
	s.db.QueryRow(`SELECT state FROM workloads WHERE name = 'mine'`).Scan(&state)
	if state != "active" {
		t.Fatalf("his own app on his own machine: %s", state)
	}
}

// A scheduled run is skipped while its job's creator has no credits, and runs
// again once they do.
func TestJobRunsSkippedAtZero(t *testing.T) {
	s, base := newTestServer(t)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	alice := newWeb(t, base)
	a := signup(t, alice, "alice@example.com", roleConsumer, "")
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "m")
	m.sync(proto.SyncRequest{})
	var j jobView
	if code := alice.do("POST", "/api/v1/jobs", map[string]any{"name": "report", "image": "docker.io/library/alpine", "schedule": "* * * * *"}, &j); code != 200 {
		t.Fatalf("job: %d", code)
	}
	due := time.UnixMilli(j.NextRun)
	give(t, admin, a.ID, -1000)
	s.cronOnce(due)
	if r := getJob(t, alice, "report").Last; r == nil || r.State != runSkipped || r.Note != noCreditsNote {
		t.Fatalf("a run due at zero: %+v", r)
	}
	give(t, admin, a.ID, 100)
	s.cronOnce(due.Add(time.Minute))
	if r := getJob(t, alice, "report").Last; r == nil || r.State == runSkipped {
		t.Fatalf("a run due with credits: %+v", r)
	}
}

// Sandboxes pay for their memory or their CPUs, whichever is more, and end at
// once at zero, saying why.
func TestSandboxesAtZero(t *testing.T) {
	s, base, mails := withMail(t, nil)
	sandboxRegistry(t, s)
	admin := newWeb(t, base)
	welcomed(t, s, admin, "admin@example.com", roleConsumer)
	alice := newWeb(t, base)
	a := welcomed(t, s, alice, "alice@example.com", roleConsumer)
	var k sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "x"}, &k)
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted)
VALUES ('m-com', 'm-com', 'x', 8000, 8192, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	units := func(id string) int {
		var n int
		s.db.QueryRow(`SELECT units FROM leases WHERE instance_id = ? AND end_at = 0`, id).Scan(&n)
		return n
	}
	var one, two sandboxView
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "python"}, &one); c != 201 {
		t.Fatalf("one: %d", c)
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"memory_mb": 1024, "cpus": 2}, &two); c != 201 {
		t.Fatalf("two: %d", c)
	}
	s.placeLabs()
	sbReady(t, s, "m-com", one.ID)
	sbReady(t, s, "m-com", two.ID)
	if u1, u2 := units(one.ID), units(two.ID); u1 != 4 || u2 != 8 { // a core is 4 units, more than 512 MB's 2; two cores 8
		t.Fatalf("units: %d and %d, want 4 and 8", u1, u2)
	}

	give(t, admin, a.ID, -1000)
	if err := s.billingOnce(nowMS()); err != nil {
		t.Fatal(err)
	}
	mails.next(t, "billing-out")
	for _, id := range []string{one.ID, two.ID} {
		var sb sandboxView
		if c := sbCall(t, base, k.Key, "GET", "/sandbox/v1/sandboxes/"+id, nil, &sb); c != 200 || sb.State != "ended" || sb.EndReason != "no_credits" {
			t.Fatalf("at zero: %d %+v", c, sb)
		}
		if openLeases(s, id) != 0 {
			t.Fatalf("%s is still billed", id)
		}
	}
	var e labErr
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{}, &e); c != 402 || e.Code != "no_credits" {
		t.Fatalf("a new sandbox at zero: %d %+v", c, e)
	}
	// Nothing else ran, so nothing more is held later, and no more email goes.
	s.billingOnce(nowMS() + 2*time.Hour.Milliseconds())
	mails.none(t, "nothing else to stop")
}

// Keeping things costs credits by the hour (decision 0052): a VPS's disk, on
// or off; its snapshots; a public address. A VPS still waiting for a machine,
// a deleted one and an organization's cost nothing. Someone who only keeps
// things is warned and told when they run out, and nothing of theirs stops.
func TestStorageIsCharged(t *testing.T) {
	s, base, mails := withMail(t, func(c *Config) {
		c.Billing.DiskRate, c.Billing.SnapshotRate, c.Billing.IPRate = 1, 0.5, 140
	})
	admin := newWeb(t, base)
	welcomed(t, s, admin, "admin@example.com", roleConsumer)
	amy := newWeb(t, base)
	a := welcomed(t, s, amy, "amy@example.com", roleConsumer)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	now := nowMS()
	vps := func(id, state string, diskMB int, org any) {
		t.Helper()
		exec(`INSERT INTO vps(id, name, image, cpu_milli, mem_mb, units, created_by, org_id, power, state, disk_mb, created_at, updated_at)
VALUES (?, ?, 'ubuntu', 500, 512, 2, ?, ?, 'off', ?, ?, ?, ?)`, id, id, a.ID, org, state, diskMB, now, now)
	}
	exec(`INSERT INTO orgs(id, name, invite_code, created_at) VALUES ('o-uni', 'uni', 'inv-uni', 0)`)
	vps("v-kept", vpsStopped, 10240, nil) // powered off: its 10 GB still cost 10 credits an hour
	vps("v-wait", vpsWaiting, 20480, nil) // no disk yet
	vps("v-gone", vpsDeleted, 20480, nil)
	vps("v-uni", vpsStopped, 20480, "o-uni")
	exec(`INSERT INTO vps_snapshots(id, vps_id, state, copy_now, blocks, created_at) VALUES
  ('s-1', 'v-kept', 'ready', 0, 16384, ?), ('s-2', 'v-kept', 'pending', 0, 16384, ?), ('s-3', 'v-uni', 'ready', 0, 16384, ?)`, now, now, now)
	exec(`INSERT INTO gateway_ips(ip, gateway_id, vps_id, given_at, created_at) VALUES
  ('203.0.113.7', 'gw-1', 'v-kept', ?, ?), ('203.0.113.8', 'gw-1', 'v-uni', ?, ?), ('203.0.113.9', 'gw-1', '', 0, ?)`, now, now, now, now, now)
	rows := func() (n int, mc int64, reason string) {
		t.Helper()
		s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(delta_mc), 0), COALESCE(MAX(reason), '') FROM credit_ledger WHERE kind = 'storage' AND user_id = ?`, a.ID).
			Scan(&n, &mc, &reason)
		return
	}
	hour := time.Hour.Milliseconds()

	// The first round starts the clock and warns her: 1,000 credits, at 150.5
	// an hour, last about 6 hours.
	if err := s.billingOnce(now); err != nil {
		t.Fatal(err)
	}
	if low := mails.next(t, "billing-low"); !strings.Contains(low.Text, "what you keep costs now (150 an hour)") || !strings.Contains(low.Text, "about 6 hours") ||
		strings.Contains(low.Text, "apps pause") {
		t.Fatalf("low credits for keeping things:\n%s", low.Text)
	}
	if n, _, _ := rows(); n != 0 {
		t.Fatalf("the first round only starts the clock: %d rows", n)
	}
	s.storageOnce(now + hour/2)
	if n, _, _ := rows(); n != 0 {
		t.Fatalf("half an hour in: %d rows", n)
	}
	// An hour in: 10 GB of disk (10), a 1 GB snapshot (0.5), an address (140).
	s.storageOnce(now + hour)
	s.storageOnce(now + hour)
	if n, mc, reason := rows(); n != 1 || mc != -150_500 || reason != "kept for an hour: 1 VPS disk (10 GB), 1 snapshot (1 GB), 1 public address" {
		t.Fatalf("an hour of storage: %d rows, %d mc, %q", n, mc, reason)
	}
	// A round 30 hours late charges a day at most.
	s.storageOnce(now + 31*hour)
	if n, mc, _ := rows(); n != 2 || mc != -150_500*25 {
		t.Fatalf("a late round: %d rows, %d mc", n, mc)
	}
	if kept, sum := balances(t, s, a.ID); kept != sum || kept != welcomeMC-150_500*25 {
		t.Fatalf("balance %d, ledger %d", kept, sum)
	}

	// Out of credits: she is told, and nothing of hers stops.
	s.billingOnce(now + 31*hour + 60_000)
	if out := mails.next(t, "billing-out"); !strings.Contains(out.Text, "VPS disks, snapshots, public addresses and sandbox volumes, 150 credits an hour") ||
		strings.Contains(out.Text, "power off") {
		t.Fatalf("out of credits for keeping things:\n%s", out.Text)
	}
	if b := billingOf(t, amy); b.OutSince == 0 || b.HoldAt != 0 {
		t.Fatalf("she is out, and nothing is set to stop: %+v", b)
	}
	s.billingOnce(now + 33*hour)
	mails.none(t, "she was told once")
	var held string
	s.db.QueryRow(`SELECT held FROM vps WHERE id = 'v-kept'`).Scan(&held)
	if held != "" || billingOf(t, amy).HeldAt != 0 {
		t.Fatalf("nothing of hers stops: held %q", held)
	}
	// Credits again: she is back, with no email (nothing had stopped).
	give(t, admin, a.ID, 10_000)
	s.billingOnce(now + 33*hour + 60_000)
	mails.none(t, "nothing starts again")
	if b := billingOf(t, amy); b.OutSince != 0 {
		t.Fatalf("back above zero: %+v", b)
	}
}

// A sandbox holds credits for its whole time limit (decision 0052): one
// credit can't start twenty sandboxes that run an hour each. Of K started at
// once that the balance covers M of, exactly M start; more time needs credits
// too; and the 402 says, for a program, what it had and needed.
func TestSandboxesHoldTheirTime(t *testing.T) {
	s, base := newTestServer(t)
	sandboxRegistry(t, s)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	alice := newWeb(t, base)
	a := signup(t, alice, "alice@example.com", roleConsumer, "")
	var k sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "x"}, &k)
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted)
VALUES ('m-com', 'm-com', 'x', 16000, 16384, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	give(t, admin, a.ID, -985) // 15 credits left

	// python is 4 units: an hour is 36 credits, ten minutes 6.
	var no struct {
		labErr
		Balance float64 `json:"balance"`
		Needed  float64 `json:"needed"`
		URL     string  `json:"add_credits_url"`
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "python", "timeout_seconds": 3600}, &no); c != 402 ||
		no.Code != "no_credits" || no.Balance != 15 || no.Needed != 36 || !strings.HasSuffix(no.URL, "/credits") || !strings.Contains(no.Error, "up to 36 credits (an hour at 36 an hour)") {
		t.Fatalf("an hour on 15 credits: %d %+v", c, no)
	}
	var first sandboxView
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "python", "timeout_seconds": 600}, &first); c != 201 {
		t.Fatalf("ten minutes: %d", c)
	}
	// 9 credits are left once its 6 are held: of five more at once, one starts.
	var wg sync.WaitGroup
	codes := make(chan int, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "python", "timeout_seconds": 600}, nil)
		}()
	}
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for c := range codes {
		got[c]++
	}
	if got[201] != 1 || got[402] != 4 {
		t.Fatalf("five at once on 9 credits: %v", got)
	}
	// More time holds more: the other sandbox's 6 are set aside.
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes/"+first.ID+"/timeout", map[string]any{"timeout_seconds": 3600}, &no); c != 402 ||
		!strings.Contains(no.Error, "1 other sandbox") {
		t.Fatalf("an hour for the first: %d %+v", c, no)
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes/"+first.ID+"/timeout", map[string]any{"timeout_seconds": 900}, nil); c != 200 {
		t.Fatalf("fifteen minutes (9 credits) for the first: %d", c)
	}
}

// Each kind of lease has its own price for a unit: a VPS less than an app, a
// warm standby a quarter. What someone is told they spend (the rate in SQL) is
// what the meter then takes, and what the machine's owner earns.
func TestUnitPrices(t *testing.T) {
	s, base := newTestServer(t)
	cl := newWeb(t, base)
	payer := signup(t, cl, "payer@example.com", roleConsumer, "")
	owner := signup(t, newWeb(t, base), "owner@example.com", roleProvider, "")
	start := nowMS()
	for _, c := range []struct {
		role string
		want float64 // credits an hour for 4 units
	}{{"primary", 36}, {"lab", 36}, {"standby", 9}, {"vps", 8.4}} {
		if _, err := s.db.Exec(`INSERT INTO leases(id, instance_id, workload_id, machine_id, consumer_id, provider_id, units, role, start_at, billed_until)
VALUES (?, ?, 'x', 'm', ?, ?, 4, ?, ?, ?)`, "l-"+c.role, "i-"+c.role, payer.ID, owner.ID, c.role, start, start); err != nil {
			t.Fatal(err)
		}
		if p, o := s.creditsOf(payer.ID), s.creditsOf(owner.ID); p.SpendPerHour != c.want || o.EarnPerHour != c.want {
			t.Fatalf("%s: costs %v and earns %v an hour, want %v", c.role, p.SpendPerHour, o.EarnPerHour, c.want)
		}
		// The bills of an hour, a third of a minute at a time, sum to its price.
		b := leaseBill{id: "l-" + c.role, consumer: payer.ID, provider: owner.ID, units: 4, role: c.role, app: "x", start: start, from: start}
		for b.from < start+hourMS {
			b.to = min(b.from+20_005, start+hourMS)
			if err := s.billLease(b, b.to); err != nil {
				t.Fatal(err)
			}
			b.from = b.to
		}
		var paid, earned int64
		s.db.QueryRow(`SELECT COALESCE(SUM(delta_mc) FILTER (WHERE user_id = ?), 0), COALESCE(SUM(delta_mc) FILTER (WHERE user_id = ?), 0) FROM credit_ledger WHERE lease_id = ?`,
			payer.ID, owner.ID, b.id).Scan(&paid, &earned)
		if want := int64(c.want * 1000); paid != -want || earned != want {
			t.Fatalf("%s: an hour took %d and gave %d mc, want %d", c.role, paid, earned, want)
		}
		s.db.Exec(`UPDATE leases SET end_at = ? WHERE id = ?`, start+hourMS, b.id)
	}
	// The dashboard gets the same prices.
	var r struct {
		Rates struct {
			Unit    float64 `json:"per_unit_hour"`
			Standby float64 `json:"standby_per_unit_hour"`
			VPS     float64 `json:"vps_per_unit_hour"`
		} `json:"rates"`
	}
	if c := cl.do("GET", "/api/v1/credits", nil, &r); c != 200 || r.Rates.Unit != 9 || r.Rates.Standby != 2.25 || r.Rates.VPS != 2.1 {
		t.Fatalf("the dashboard's prices: %d %+v", c, r.Rates)
	}
}

// Small prices keep their part of a credit and round up; a balance beside one
// rounds down, so nobody reads that they have enough when they don't.
func TestPricesInWords(t *testing.T) {
	for mc, want := range map[int64][2]string{
		0: {"0", "0"}, 4200: {"4.2", "4.2"}, 9000: {"9", "9"}, 880: {"0.88", "0.88"}, 2250: {"2.25", "2.25"},
		8996: {"9", "8.99"}, 3: {"0.01", "0"}, 1_234_567: {"1,234", "1,234"},
	} {
		if c, l := costWords(mc), leftWords(mc); c != want[0] || l != want[1] {
			t.Errorf("%d mc: a price of %q and a balance of %q, want %q and %q", mc, c, l, want[0], want[1])
		}
	}
}
