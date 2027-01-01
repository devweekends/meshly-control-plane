package cp

import (
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func exited(id string, code int, output string) proto.SyncRequest {
	return proto.SyncRequest{Instances: []proto.InstanceReport{{ID: id, State: proto.StateExited, ExitCode: &code, Output: output}}}
}

func getJob(t *testing.T, cl *client, name string) jobView {
	t.Helper()
	var j jobView
	if code := cl.do("GET", "/api/v1/jobs/"+name, nil, &j); code != 200 {
		t.Fatalf("job %s: %d", name, code)
	}
	return j
}

// placed is where the scheduler put a run: the machine and the copy's spec.
func placed(t *testing.T, run string, machines ...*agentClient) (*agentClient, proto.InstanceSpec) {
	t.Helper()
	for _, m := range machines {
		d, _ := m.sync(proto.SyncRequest{})
		if sp, ok := findSpec(d, run); ok {
			return m, sp
		}
	}
	t.Fatalf("run %s is on no machine", run)
	return nil, proto.InstanceSpec{}
}

// The task's "done when": a */2 schedule runs twice, and a run whose machine
// stops runs again on another one.
func TestScheduledJobRunsTwiceAndMovesOffAStoppedMachine(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k1, _ := s.createKey("", "", "", 1, time.Hour)
	k2, _ := s.createKey("", "", "", 1, time.Hour)
	a, b := enroll(t, base, k1.Key, "a"), enroll(t, base, k2.Key, "b")
	a.sync(proto.SyncRequest{})
	b.sync(proto.SyncRequest{})

	var j jobView
	if code := alice.do("POST", "/api/v1/jobs", map[string]any{"name": "backup", "image": "docker.io/library/alpine:3.20",
		"cmd": []string{"sh", "-c", "echo backed up"}, "schedule": "*/2 * * * *", "timezone": "Asia/Karachi"}, &j); code != 200 {
		t.Fatalf("create: %d", code)
	}
	if !j.Enabled || j.Retries != 2 || j.Overlap != overlapSkip || j.MaxMinutes != 60 || j.NextRun == 0 {
		t.Fatalf("defaults: %+v", j)
	}
	first := time.UnixMilli(j.NextRun)
	if first.Second() != 0 || first.Minute()%2 != 0 || time.Until(first) > 2*time.Minute {
		t.Fatalf("next run %s is not the next even minute", first)
	}

	// Nothing is due a second early; at its time one run starts, and only one.
	s.cronOnce(first.Add(-time.Second))
	if getJob(t, alice, "backup").Runs != 0 {
		t.Fatal("a run started before it was due")
	}
	s.cronOnce(first)
	s.cronOnce(first.Add(time.Second))
	j = getJob(t, alice, "backup")
	if j.Runs != 1 || j.Last == nil || j.Last.Trigger != "schedule" || j.Last.Due != first.UnixMilli() {
		t.Fatalf("after the first due time: %+v", j)
	}
	if want := first.Add(2 * time.Minute).UnixMilli(); j.NextRun != want {
		t.Fatalf("next run %d, want %d", j.NextRun, want)
	}
	run1 := j.Last.Name

	// It runs, its machine stops, and it runs again on the other machine.
	s.assignOnce()
	m1, sp := placed(t, run1, a, b)
	if sp.Kind != proto.KindJob || sp.Cmd[2] != "echo backed up" || sp.Endpoint != "" {
		t.Fatalf("spec: %+v", sp)
	}
	m1.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sp.ID, State: proto.StateRunning}}})
	if r := getJob(t, alice, "backup").Last; r.State != runRunning {
		t.Fatalf("want running: %+v", r)
	}
	m1.sync(proto.SyncRequest{Leaving: true})
	if r := getJob(t, alice, "backup").Last; r.State != "retrying" {
		t.Fatalf("want retrying after its machine left: %+v", r)
	}
	s.assignOnce()
	other := a
	if m1 == a {
		other = b
	}
	m2, sp2 := placed(t, run1, other)
	if sp2.Attempt != 2 {
		t.Fatalf("second attempt: %+v", sp2)
	}
	m2.sync(exited(sp2.ID, 0, "backed up\n"))
	var r runView
	alice.do("GET", "/api/v1/jobs/backup/runs/"+run1, nil, &r)
	if r.State != runDone || r.Attempts != 2 || len(r.Tries) != 2 || r.Tries[0].State != proto.StateLost ||
		r.Tries[1].Output != "backed up\n" || r.Machine == "" {
		t.Fatalf("run after the move: %+v", r)
	}

	// Two minutes later, the second run.
	s.cronOnce(first.Add(2 * time.Minute))
	j = getJob(t, alice, "backup")
	if j.Runs != 2 || len(j.History) != 2 || j.History[0].Name == run1 {
		t.Fatalf("after the second due time: %+v", j)
	}
	// Runs are not deployments.
	var deps []deploymentView
	alice.do("GET", "/api/v1/deployments", nil, &deps)
	if len(deps) != 0 {
		t.Fatalf("runs listed as deployments: %+v", deps)
	}
	if code := alice.do("GET", "/api/v1/deployments/"+run1, nil, nil); code != 404 {
		t.Fatalf("a run opened as a deployment: %d", code)
	}
}

func TestJobOverlapRules(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "m")
	m.sync(proto.SyncRequest{})
	var j jobView
	alice.do("POST", "/api/v1/jobs", map[string]any{"name": "report", "image": "docker.io/library/alpine", "schedule": "* * * * *"}, &j)
	due := time.UnixMilli(j.NextRun)

	// skip: the second due time finds the first run still going and records a skipped run.
	s.cronOnce(due)
	run1 := getJob(t, alice, "report").Last.Name
	s.assignOnce()
	_, sp1 := placed(t, run1, m)
	m.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sp1.ID, State: proto.StateRunning}}})
	s.cronOnce(due.Add(time.Minute))
	j = getJob(t, alice, "report")
	if j.Runs != 2 || j.History[0].State != runSkipped || j.History[0].Note != run1+" was still going" || j.History[1].State != runRunning {
		t.Fatalf("skip: %+v", j.History)
	}
	// By hand, a skip is refused with the reason.
	if code := alice.do("POST", "/api/v1/jobs/report/runs", nil, nil); code != 409 {
		t.Fatalf("run now while one runs (skip): %d", code)
	}

	// replace: the old run is cancelled and its container removed from the machine.
	alice.do("PUT", "/api/v1/jobs/report", map[string]any{"overlap": overlapReplace}, nil)
	var run3 runView
	if code := alice.do("POST", "/api/v1/jobs/report/runs", nil, &run3); code != 200 || run3.Trigger != "manual" {
		t.Fatalf("run now (replace): %d %+v", code, run3)
	}
	d, _ := m.sync(proto.SyncRequest{})
	if _, ok := findSpec(d, run1); ok {
		t.Fatal("the replaced run is still on its machine")
	}
	var r1 runView
	alice.do("GET", "/api/v1/jobs/report/runs/"+run1, nil, &r1)
	if r1.State != runCancelled || r1.Note != "replaced by "+run3.Name {
		t.Fatalf("replaced run: %+v", r1)
	}

	// allow: both go.
	alice.do("PUT", "/api/v1/jobs/report", map[string]any{"overlap": overlapAllow}, nil)
	if code := alice.do("POST", "/api/v1/jobs/report/runs", nil, nil); code != 200 {
		t.Fatalf("run now (allow): %d", code)
	}
	going := 0
	for _, r := range getJob(t, alice, "report").History {
		if r.State == runQueued || r.State == runRunning {
			going++
		}
	}
	if going != 2 {
		t.Fatalf("allow: want 2 runs going, have %d", going)
	}
	// The run-now button works on a job with no schedule too; cancelling stops a run.
	alice.do("PUT", "/api/v1/jobs/report", map[string]any{"schedule": ""}, nil)
	if j := getJob(t, alice, "report"); j.NextRun != 0 {
		t.Fatalf("no schedule, yet a next run: %+v", j)
	}
	var c runView
	if code := alice.do("POST", "/api/v1/jobs/report/runs/"+run3.Name+"/cancel", nil, &c); code != 200 || c.State != runCancelled {
		t.Fatalf("cancel: %d %+v", code, c)
	}
}

func TestJobRetriesAndTimeLimit(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "m")
	m.sync(proto.SyncRequest{})
	alice.do("POST", "/api/v1/jobs", map[string]any{"name": "flaky", "image": "docker.io/library/alpine", "retries": 1, "max_minutes": 1}, nil)

	// An error exit runs again while retries last, then the run fails.
	var r runView
	alice.do("POST", "/api/v1/jobs/flaky/runs", nil, &r)
	s.assignOnce()
	_, sp := placed(t, r.Name, m)
	// Placed but not running yet: still waiting, not a retry.
	alice.do("GET", "/api/v1/jobs/flaky/runs/"+r.Name, nil, &r)
	if r.State != runQueued || r.Attempts != 1 {
		t.Fatalf("first attempt placed: %+v", r)
	}
	m.sync(exited(sp.ID, 1, "boom\n"))
	alice.do("GET", "/api/v1/jobs/flaky/runs/"+r.Name, nil, &r)
	if r.State != "retrying" {
		t.Fatalf("after the first failure: %+v", r)
	}
	s.assignOnce()
	_, sp = placed(t, r.Name, m)
	m.sync(exited(sp.ID, 1, "boom again\n"))
	alice.do("GET", "/api/v1/jobs/flaky/runs/"+r.Name, nil, &r)
	if r.State != runFailed || r.Attempts != 2 || r.ExitCode == nil || *r.ExitCode != 1 {
		t.Fatalf("after retries ran out: %+v", r)
	}

	// A run past its limit is stopped, and its machine drops it.
	alice.do("POST", "/api/v1/jobs/flaky/runs", nil, &r)
	s.assignOnce()
	_, sp = placed(t, r.Name, m)
	m.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sp.ID, State: proto.StateRunning}}})
	s.endLongRuns(nowMS() + 30_000) // half a minute in: fine
	alice.do("GET", "/api/v1/jobs/flaky/runs/"+r.Name, nil, &r)
	if r.State != runRunning {
		t.Fatalf("stopped too early: %+v", r)
	}
	s.endLongRuns(nowMS() + 61_000)
	alice.do("GET", "/api/v1/jobs/flaky/runs/"+r.Name, nil, &r)
	if r.State != runTimedOut || r.Note != "ran longer than its limit of 1 minute" {
		t.Fatalf("past its limit: %+v", r)
	}
	if d, _ := m.sync(proto.SyncRequest{}); len(d.Instances) != 0 {
		t.Fatalf("the timed-out run is still on its machine: %+v", d.Instances)
	}
}

// A run is billed for every minute it started: 61 seconds cost 2 minutes,
// however many times the meter billed it on the way.
func TestRunBilledPerMinute(t *testing.T) {
	s, base := newTestServer(t)
	alice, bob := newWeb(t, base), newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "laptop")
	m := enroll(t, base, key, "laptop")
	m.sync(proto.SyncRequest{})
	alice.do("POST", "/api/v1/jobs", map[string]any{"name": "nightly", "image": "docker.io/library/alpine"}, nil)
	var r runView
	alice.do("POST", "/api/v1/jobs/nightly/runs", nil, &r)
	s.assignOnce()
	_, sp := placed(t, r.Name, m)
	m.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sp.ID, State: proto.StateRunning}}})
	// It started 61 s ago.
	ago := nowMS() - 61_000
	s.db.Exec(`UPDATE instances SET started_at = ? WHERE id = ?`, ago, sp.ID)
	s.db.Exec(`UPDATE leases SET start_at = ?, billed_until = ? WHERE instance_id = ?`, ago, ago, sp.ID)
	// The meter bills it twice while it runs, at times that don't fall on a
	// whole millicredit: those partial bills must still add up exactly.
	s.meterOnce(ago + 20_005)
	s.meterOnce(ago + 40_010)
	m.sync(exited(sp.ID, 0, "ok\n"))
	if err := s.meterOnce(nowMS()); err != nil {
		t.Fatal(err)
	}
	if err := s.meterOnce(nowMS() + 5*60_000); err != nil { // later meters add nothing
		t.Fatal(err)
	}
	j := getJob(t, alice, "nightly")
	if j.Credits != 0.6 || j.Last.Credits != 0.6 {
		t.Fatalf("want 0.6 credits (2 minutes × 2 units): job %v, run %v", j.Credits, j.Last.Credits)
	}
	var earned int64
	s.db.QueryRow(`SELECT COALESCE(SUM(delta_mc), 0) FROM credit_ledger x JOIN users u ON u.id = x.user_id WHERE u.email = 'bob@example.com' AND x.lease_id <> ''`).Scan(&earned)
	if earned != 600 {
		t.Fatalf("the provider earned %d mc, want 600", earned)
	}
	if wholeMinutes(0, 60_000) != 60_000 || wholeMinutes(0, 60_001) != 120_000 || wholeMinutes(5, 5) != 5 {
		t.Fatal("wholeMinutes")
	}
}

func TestJobSettingsAndAccess(t *testing.T) {
	s, base := newTestServer(t)
	alice, eve := newWeb(t, base), newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	signup(t, eve, "eve@example.com", roleConsumer, "")
	for _, bad := range []map[string]any{
		{"name": "x", "image": "alpine", "schedule": "every day"},
		{"name": "x", "image": "alpine", "schedule": "* * * * *", "timezone": "Mars/Base"},
		{"name": "x", "image": "alpine", "overlap": "queue"},
		{"name": "x", "image": "alpine", "retries": 9},
		{"name": "x", "image": "alpine", "max_minutes": 2000},
		{"name": "x", "image": "-rm"},
		{"name": "Bad Name", "image": "alpine"},
		{"name": "x", "image": "alpine", "env": map[string]string{"1X": "y"}},
	} {
		if code := alice.do("POST", "/api/v1/jobs", bad, nil); code != 400 {
			t.Errorf("%v: %d, want 400", bad, code)
		}
	}
	var next struct {
		Next []int64 `json:"next"`
	}
	if code := alice.do("GET", "/api/v1/schedules/next?schedule=0+3+*+*+*&timezone=UTC", nil, &next); code != 200 || len(next.Next) != 5 ||
		next.Next[1]-next.Next[0] != 24*3600*1000 {
		t.Fatalf("preview: %d %+v", code, next)
	}
	if code := alice.do("GET", "/api/v1/schedules/next?schedule=nope", nil, nil); code != 400 {
		t.Fatalf("bad preview: %d", code)
	}

	alice.do("POST", "/api/v1/jobs", map[string]any{"name": "sync", "image": "alpine", "schedule": "@hourly",
		"env": map[string]string{"A": "1", "B": "2"}}, nil)
	if code := alice.do("POST", "/api/v1/jobs", map[string]any{"name": "sync", "image": "alpine"}, nil); code != 409 {
		t.Fatalf("same name twice: %d", code)
	}
	// Only its owner sees it.
	if code := eve.do("GET", "/api/v1/jobs/sync", nil, nil); code != 404 {
		t.Fatalf("eve opened alice's job: %d", code)
	}
	if code := eve.do("POST", "/api/v1/jobs/sync/runs", nil, nil); code != 404 {
		t.Fatalf("eve ran alice's job: %d", code)
	}
	var list []jobView
	eve.do("GET", "/api/v1/jobs", nil, &list)
	if len(list) != 0 {
		t.Fatalf("eve sees: %+v", list)
	}

	// Off: no next run, and a due tick starts nothing. Variables sent replace the old ones.
	var j jobView
	alice.do("PUT", "/api/v1/jobs/sync", map[string]any{"enabled": false, "env": map[string]string{"C": "3"}}, &j)
	if j.Enabled || j.NextRun != 0 || len(j.Env) != 1 || j.Env["C"] != "3" || j.Schedule != "@hourly" {
		t.Fatalf("switched off: %+v", j)
	}
	s.cronOnce(time.Now().Add(2 * time.Hour))
	if getJob(t, alice, "sync").Runs != 0 {
		t.Fatal("a job switched off ran")
	}
	alice.do("PUT", "/api/v1/jobs/sync", map[string]any{"enabled": true}, &j)
	if !j.Enabled || j.NextRun == 0 || len(j.Env) != 1 {
		t.Fatalf("switched on: %+v", j)
	}

	// Removing a job stops its run and frees its name.
	alice.do("POST", "/api/v1/jobs/sync/runs", nil, nil)
	if code := alice.do("DELETE", "/api/v1/jobs/sync", nil, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	var going int
	s.db.QueryRow(`SELECT COUNT(*) FROM workloads WHERE job_id <> '' AND state IN ` + runActive).Scan(&going)
	if going != 0 {
		t.Fatalf("%d runs still going after the job was removed", going)
	}
	if code := alice.do("POST", "/api/v1/jobs", map[string]any{"name": "sync", "image": "alpine"}, nil); code != 200 {
		t.Fatalf("name not freed: %d", code)
	}
}
