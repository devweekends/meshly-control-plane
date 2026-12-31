package cp

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// sbReport is what a sandbox's agent says about it.
func sbReport(t *testing.T, s *Server, machine string, rep proto.LabReport) {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	applyLabs(tx, machine, []proto.LabReport{rep})
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := syncLabLeases(s.db, nowMS(), ""); err != nil {
		t.Fatal(err)
	}
}

// Pausing and resuming a sandbox (decision 0061): its machine saves it and
// switches it off, nobody pays for its CPUs meanwhile but its payer pays for
// the memory it saved, and a resume carries on on the same machine.
func TestSandboxPause(t *testing.T) {
	s, base := newTestServer(t)
	sandboxRegistry(t, s)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	alice := newWeb(t, base)
	aliceAcct := signup(t, alice, "alice@example.com", roleConsumer, "")
	var k sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &k)
	ak := k.Key
	// A trusted lab machine whose agent can't pause sandboxes yet.
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted)
VALUES ('m-sb', 'trusted-1', 'x', 4000, 4096, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	var e labErr

	// on_timeout is end or pause, and a day is the longest time.
	for _, bad := range []map[string]any{{"on_timeout": "sleep"}, {"timeout_seconds": 86401}} {
		if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", bad, &e); c != 400 {
			t.Fatalf("%v: %d %+v", bad, c, e)
		}
	}
	// No machine can pause yet: a sandbox that wants to pause has nowhere to go.
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{"on_timeout": "pause"}, &e); c != 503 || !strings.Contains(e.Error, "pause") {
		t.Fatalf("on_timeout pause without a machine that pauses: %d %+v", c, e)
	}

	var sb sandboxView
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "python", "timeout_seconds": 300}, &sb); c != 201 || sb.OnTimeout != "end" {
		t.Fatalf("create: %d %+v", c, sb)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/pause", nil, &e); c != 409 || e.Code != "not_ready" {
		t.Fatalf("pause while starting: %d %+v", c, e)
	}
	s.placeLabs()
	sbReady(t, s, "m-sb", sb.ID)
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/pause", nil, &e); c != 409 || e.Code != "not_supported" {
		t.Fatalf("pause on a machine that can't: %d %+v", c, e)
	}

	// Its agent is updated: the sandbox pauses.
	s.db.Exec(`UPDATE machines SET sandbox_pause = TRUE WHERE id = 'm-sb'`)
	before := time.Now()
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/pause", nil, &sb); c != 200 || sb.State != "pausing" || sb.PausedAt == "" {
		t.Fatalf("pause: %d %+v", c, sb)
	}
	if exp, _ := time.Parse(time.RFC3339, sb.ExpiresAt); exp.Before(before.Add(sandboxPausedKeep - time.Minute)) {
		t.Fatalf("a paused sandbox is kept %s: expires %s", sandboxPausedKeep, sb.ExpiresAt)
	}
	want, _ := s.desiredLabs("m-sb")
	if len(want) != 1 || want[0].Power != proto.VPSOff || !want[0].Paused {
		t.Fatalf("its machine is told: %+v", want)
	}
	var open int
	s.db.QueryRow(`SELECT COUNT(*) FROM leases WHERE instance_id = ? AND end_at = 0`, sb.ID).Scan(&open)
	if open != 0 {
		t.Fatal("its CPUs are still billed while it pauses")
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/pause", nil, &sb); c != 200 || sb.State != "pausing" {
		t.Fatalf("pause again: %d %+v", c, sb)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{"command": "true"}, &e); c != 409 || e.Code != "paused" {
		t.Fatalf("exec while paused: %d %+v", c, e)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/timeout", map[string]int{"timeout_seconds": 600}, &e); c != 409 || e.Code != "paused" {
		t.Fatalf("more time while paused: %d %+v", c, e)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/resume", nil, &e); c != 409 || e.Code != "pausing" {
		t.Fatalf("resume while its machine saves it: %d %+v", c, e)
	}

	// Its machine says it is saved.
	sbReport(t, s, "m-sb", proto.LabReport{ID: sb.ID, Generation: 1, State: proto.LabStopped, PausedMB: 520})
	if c := sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+sb.ID, nil, &sb); c != 200 || sb.State != "paused" || sb.PausedMB != 520 {
		t.Fatalf("paused: %d %+v", c, sb)
	}
	var list struct{ Sandboxes []sandboxView }
	if sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes", nil, &list); len(list.Sandboxes) != 1 || list.Sandboxes[0].State != "paused" {
		t.Fatalf("the list has the paused sandbox: %+v", list)
	}
	var said int
	s.db.QueryRow(`SELECT COUNT(*) FROM lab_events WHERE session_id = ? AND what LIKE 'Paused: its machine saved%'`, sb.ID).Scan(&said)
	if said != 1 {
		t.Fatalf("the labs log says it paused %d times", said)
	}
	// What it saved is kept for its payer, at the snapshot rate.
	held, err := storeHoldings(s.db, aliceAcct.ID)
	if err != nil || held[aliceAcct.ID].paused != 1 || held[aliceAcct.ID].pausedMB != 520 {
		t.Fatalf("kept: %+v, %v", held, err)
	}
	if r := storageReason(held[aliceAcct.ID], time.Hour); !strings.Contains(r, "1 paused sandbox (520 MB)") {
		t.Fatalf("the storage line: %q", r)
	}
	if plural(2, "paused sandbox") != "2 paused sandboxes" {
		t.Fatal(plural(2, "paused sandbox"))
	}

	// Its agent restarts: a paused sandbox stays, a running one doesn't.
	var other sandboxView
	sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "node"}, &other)
	s.placeLabs()
	sbReady(t, s, "m-sb", other.ID)
	tx, _ := s.db.Begin()
	if err := endMachineLabs(tx, "m-sb", "its lab machine left", nowMS(), true); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+other.ID, nil, &other)
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+sb.ID, nil, &sb)
	if other.State != "failed" || sb.State != "paused" {
		t.Fatalf("after the agent left: running %s, paused %s", other.State, sb.State)
	}

	// Its machine is offline: it can only resume there.
	s.db.Exec(`UPDATE machines SET status = 'offline' WHERE id = 'm-sb'`)
	res, code := sbCallHeader(t, base, ak, "/sandbox/v1/sandboxes/"+sb.ID+"/resume", &e)
	if code != 503 || e.Code != "unavailable" || res.Get("Retry-After") == "" {
		t.Fatalf("resume on an offline machine: %d %+v", code, e)
	}
	s.db.Exec(`UPDATE machines SET status = 'online' WHERE id = 'm-sb'`)
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/resume", map[string]int{"timeout_seconds": 5}, &e); c != 400 {
		t.Fatalf("resume with too little time: %d %+v", c, e)
	}

	// Resumed, with more time: it carries on from its saved memory.
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/resume", map[string]int{"timeout_seconds": 900}, &sb); c != 200 || sb.State != "starting" || sb.TimeoutSeconds != 900 {
		t.Fatalf("resume: %d %+v", c, sb)
	}
	want, _ = s.desiredLabs("m-sb")
	if len(want) != 1 || want[0].ID != sb.ID || want[0].Power != proto.VPSOn || !want[0].Paused {
		t.Fatalf("its machine is told: %+v", want)
	}
	before = time.Now()
	sbReport(t, s, "m-sb", proto.LabReport{ID: sb.ID, Generation: 1, State: proto.LabReady, Woke: "memory"})
	sb = sandboxView{ID: sb.ID} // decoding leaves fields the answer doesn't have
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+sb.ID, nil, &sb)
	if sb.State != "running" || sb.PausedMB != 0 || sb.PausedAt != "" || sb.Progress != nil {
		t.Fatalf("after resume: %+v", sb)
	}
	if exp, _ := time.Parse(time.RFC3339, sb.ExpiresAt); exp.Before(before.Add(895*time.Second)) || exp.After(time.Now().Add(905*time.Second)) {
		t.Fatalf("its time starts again as it resumes: expires %s", sb.ExpiresAt)
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM leases WHERE instance_id = ? AND end_at = 0`, sb.ID).Scan(&open)
	if open != 1 {
		t.Fatal("it is not billed again once it runs")
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM lab_events WHERE session_id = ? AND what LIKE '%carried on from its saved memory'`, sb.ID).Scan(&said)
	if said != 1 {
		t.Fatal("the labs log doesn't say how it resumed")
	}
	if held, _ := storeHoldings(s.db, aliceAcct.ID); held[aliceAcct.ID].paused != 0 {
		t.Fatalf("a running sandbox is kept as paused: %+v", held)
	}

	// The dashboard pauses it too, and ending a paused sandbox ends it.
	if c := alice.do("POST", "/api/v1/sandboxes/"+sb.ID+"/pause", nil, &sb); c != 200 || sb.State != "pausing" {
		t.Fatalf("the dashboard's pause: %d %+v", c, sb)
	}
	if c := sbCall(t, base, ak, "DELETE", "/sandbox/v1/sandboxes/"+sb.ID, nil, nil); c != 204 {
		t.Fatalf("end a paused sandbox: %d", c)
	}
	sb = sandboxView{ID: sb.ID}
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+sb.ID, nil, &sb)
	if sb.State != "ended" || sb.EndReason != "deleted" || sb.PausedAt != "" {
		t.Fatalf("ended: %+v", sb)
	}

	// on_timeout pause: its time running out pauses it; kept too long, it ends.
	var auto sandboxView
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{"on_timeout": "pause", "timeout_seconds": 60}, &auto); c != 201 || auto.OnTimeout != "pause" {
		t.Fatalf("create with on_timeout pause: %d %+v", c, auto)
	}
	s.placeLabs()
	sbReady(t, s, "m-sb", auto.ID)
	s.db.Exec(`UPDATE lab_sessions SET expires_at = 1 WHERE id = ?`, auto.ID)
	s.reapLabs()
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+auto.ID, nil, &auto)
	if auto.State != "pausing" {
		t.Fatalf("its time ran out: %+v", auto)
	}
	sbReport(t, s, "m-sb", proto.LabReport{ID: auto.ID, Generation: 1, State: proto.LabStopped, PausedMB: 512})
	s.db.Exec(`UPDATE lab_sessions SET last_active_at = 1 WHERE id = ?`, auto.ID) // a lab stopped for a day ends; a paused sandbox doesn't
	s.reapLabs()
	if sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+auto.ID, nil, &auto); auto.State != "paused" {
		t.Fatalf("paused a day: %+v", auto)
	}
	s.db.Exec(`UPDATE lab_sessions SET expires_at = 1 WHERE id = ?`, auto.ID)
	s.reapLabs()
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+auto.ID, nil, &auto)
	if auto.State != "ended" || auto.EndReason != "paused_too_long" {
		t.Fatalf("paused too long: %+v", auto)
	}

	// A machine whose owner stops sharing it ends its paused sandboxes too.
	var last sandboxView
	sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{}, &last)
	s.placeLabs()
	sbReady(t, s, "m-sb", last.ID)
	sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+last.ID+"/pause", nil, &last)
	tx, _ = s.db.Begin()
	if _, err := followLabsShare(tx, "m-sb", false, nowMS()); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	if sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+last.ID, nil, &last); last.State != "failed" {
		t.Fatalf("after its machine stopped sharing: %+v", last)
	}
}

// sbCallHeader sends an empty POST and returns the answer's headers too.
func sbCallHeader(t *testing.T, base, key, path string, out any) (http.Header, int) {
	t.Helper()
	req, _ := http.NewRequest("POST", base+path, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	json.NewDecoder(res.Body).Decode(out)
	return res.Header, res.StatusCode
}
