package cp

import (
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Found in the review of 2026-11-22 (decision 0031).

// Live logs put the copies that run first. Newest first hid the serving copy
// of an app whose standby had been replaced more than four times.
func TestLiveLogsPutTheServingCopyFirst(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "m")
	m.sync(proto.SyncRequest{})
	deploy(t, alice, map[string]any{"name": "web", "image": "docker.io/library/nginx", "port": 80})
	s.assignOnce()
	d, _ := m.sync(proto.SyncRequest{})
	web, ok := findSpec(d, "web")
	if !ok {
		t.Fatalf("not placed: %+v", d.Instances)
	}
	r := running(web.ID)
	r.Instances[0].Lines = []proto.LogLine{{At: time.Now().UnixNano(), Text: "serving"}}
	m.sync(r)
	// Six copies that came and went after it, each with its last lines.
	var wid, machine string
	s.db.QueryRow(`SELECT workload_id, machine_id FROM instances WHERE id = ?`, web.ID).Scan(&wid, &machine)
	for i := range 6 {
		at := nowMS() + int64(i+1)*1000
		s.db.Exec(`INSERT INTO instances(id, workload_id, machine_id, role, attempt, state, output, created_at, updated_at)
VALUES (?, ?, ?, 'standby', 1, 'evicted', 'old lines', ?, ?)`, newID("i"), wid, machine, at, at)
	}
	var blocks []struct{ Instance, State, Logs string }
	alice.do("GET", "/api/v1/deployments/web/logs", nil, &blocks)
	if len(blocks) != 7 || blocks[0].Instance != web.ID || blocks[0].Logs != "serving" {
		t.Fatalf("the serving copy should come first, of 7: %+v", blocks)
	}
	// History takes one copy's id, and nothing else in its place.
	if code := alice.do("GET", "/api/v1/deployments/web/logs/history?instance=x%22%7D", nil, nil); code != 400 && code != 501 {
		t.Fatalf("a made-up copy id: %d", code)
	}
}

// The overview's warning counts only failovers whose app can still come back,
// and the list names a deleted app by its own name.
func TestWaitingFailoversCountOnlyAppsThatCanReturn(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base) // the first account: the platform admin
	signup(t, alice, "alice@example.com", roleConsumer, "")
	for _, n := range []string{"live", "broken", "gone"} {
		deploy(t, alice, map[string]any{"name": n, "image": "docker.io/library/nginx", "port": 80})
	}
	s.db.Exec(`UPDATE workloads SET state = 'failed' WHERE name = 'broken'`)
	if code := alice.do("DELETE", "/api/v1/deployments/gone", nil, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	rows, _ := s.db.Query(`SELECT id FROM workloads`)
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	now := nowMS()
	for _, id := range ids {
		for range 2 { // two copies lost: still one app waiting
			s.db.Exec(`INSERT INTO failovers(workload_id, from_instance, from_machine, reason, down_at, detected_at)
VALUES (?, ?, 'm-1', 'lost', ?, ?)`, id, newID("i"), now, now)
		}
	}
	var ov struct{ Failovers int }
	if alice.do("GET", "/api/v1/admin/overview", nil, &ov); ov.Failovers != 1 {
		t.Fatalf("apps waiting: %d, want 1 (only the app that can still run, once)", ov.Failovers)
	}
	var fos []failoverView
	alice.do("GET", "/api/v1/failovers", nil, &fos)
	states := map[string]string{}
	for _, f := range fos {
		states[f.App] = f.AppState
	}
	if len(fos) != 6 || states["live"] != "active" || states["broken"] != "failed" || states["gone"] != "removed" {
		t.Fatalf("failovers: %+v", fos)
	}
}

// A machine's runtime error says "the container runtime is not working" once.
func TestRuntimeProblemSaysItOnce(t *testing.T) {
	for in, want := range map[string]string{
		"the container runtime is not working: podman ps: fork/exec /usr/bin/podman: input/output error:": "the container runtime is not working: podman ps: fork/exec /usr/bin/podman: input/output error",
		"podman ps: exit status 125": "the container runtime is not working: podman ps: exit status 125",
		"":                           "the container runtime is not working",
	} {
		if got := runtimeProblem(in); got != want {
			t.Errorf("runtimeProblem(%q) = %q, want %q", in, got, want)
		}
	}
	if got := runtimeDetail("the container runtime is not working: podman ps: boom:"); got != "podman ps: boom" {
		t.Errorf("runtimeDetail: %q", got)
	}
}

// A failover whose new copy ends before it serves follows the next copy, and
// is complete once that one serves. Tied to the dead copy, it said "not yet"
// for ever while the app served again.
func TestFailoverFollowsTheNextCopy(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k1, _ := s.createKey("", "", "", 1, time.Hour)
	k2, _ := s.createKey("", "", "", 1, time.Hour)
	a, b := enroll(t, base, k1.Key, "a"), enroll(t, base, k2.Key, "b")
	a.sync(proto.SyncRequest{})
	b.sync(proto.SyncRequest{})
	deploy(t, alice, map[string]any{"name": "web", "image": "docker.io/library/nginx", "port": 80})
	s.assignOnce()
	first, other := a, b
	d, _ := a.sync(proto.SyncRequest{})
	spec, ok := findSpec(d, "web")
	if !ok {
		first, other = b, a
		d, _ = b.sync(proto.SyncRequest{})
		spec, _ = findSpec(d, "web")
	}
	first.sync(running(spec.ID))

	// Its machine leaves: a new copy goes on the other one, and dies there
	// before it ever serves.
	first.sync(proto.SyncRequest{Leaving: true})
	s.assignOnce()
	d, _ = other.sync(proto.SyncRequest{})
	x, ok := findSpec(d, "web")
	if !ok {
		t.Fatalf("no new copy: %+v", d.Instances)
	}
	s.db.Exec(`UPDATE instances SET state = 'lost', ended_at = ? WHERE id = ?`, nowMS(), x.ID)
	s.assignOnce()
	d, _ = other.sync(proto.SyncRequest{})
	y, ok := findSpec(d, "web")
	if !ok || y.ID == x.ID {
		t.Fatalf("no copy after the first new one died: %+v", d.Instances)
	}
	var to string
	s.db.QueryRow(`SELECT to_instance FROM failovers`).Scan(&to)
	if to != y.ID {
		t.Fatalf("the failover should follow the next copy %s, not %s", y.ID, to)
	}
	other.sync(running(y.ID))
	if fos := s.failoversOf(``); len(fos) != 1 || fos[0].ServingAt == 0 {
		t.Fatalf("the app serves again, so the failover is over: %+v", fos)
	}

	// One left open from before, tied to a copy that is gone: it is over too,
	// as of when the serving copy started, not as of now.
	var wid string
	s.db.QueryRow(`SELECT workload_id FROM instances WHERE id = ?`, y.ID).Scan(&wid)
	hourAgo, twoDaysAgo := nowMS()-3_600_000, nowMS()-2*86_400_000
	s.db.Exec(`UPDATE instances SET started_at = ? WHERE id = ?`, hourAgo, y.ID)
	s.db.Exec(`INSERT INTO failovers(workload_id, from_instance, from_machine, to_instance, reason, down_at, detected_at)
VALUES (?, 'i-old', 'm-old', ?, 'lost', ?, ?)`, wid, x.ID, twoDaysAgo, twoDaysAgo)
	other.sync(running(y.ID))
	var servedAt int64
	s.db.QueryRow(`SELECT serving_at FROM failovers WHERE from_instance = 'i-old'`).Scan(&servedAt)
	if servedAt != hourAgo {
		t.Fatalf("an old open failover should end when the serving copy started (%d), got %d", hourAgo, servedAt)
	}
}
