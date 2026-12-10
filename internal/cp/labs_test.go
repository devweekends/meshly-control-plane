package cp

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"fyp/internal/labguest"
	"fyp/internal/proto"
)

// labCall sends one request with a bearer token and decodes the answer.
func labCall(t *testing.T, base, token, method, path, idem string, in any, out any) int {
	t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, base+path, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if out != nil {
		json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode
}

func labRequest(learner, slug string) map[string]any {
	return map[string]any{
		"lab":      map[string]any{"slug": slug, "version": "v1"},
		"learner":  learner,
		"machines": []any{map[string]any{"name": "main", "main": true, "image": "docker.io/library/ubuntu:24.04", "setup": "useradd deploy", "memory_mb": 512}},
	}
}

type labErr struct {
	Error, Code, Field string
}

func TestLabsAPI(t *testing.T) {
	s, base := newTestServer(t)
	var key struct{ Key, Prefix string }
	if c := labCall(t, base, "admin", "POST", "/v1/lab-keys", "", map[string]any{"name": "edorax", "origins": []string{"https://edorax.com"}}, &key); c != 201 || !strings.HasPrefix(key.Key, "cck_") {
		t.Fatalf("key: %d %+v", c, key)
	}
	var e labErr
	if c := labCall(t, base, "", "POST", "/labs/v1/sessions", "idem-0001", labRequest("u1", "linux-basics"), &e); c != 401 || e.Code != "unauthorized" {
		t.Fatalf("no key: %d %+v", c, e)
	}
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "", labRequest("u1", "linux-basics"), &e); c != 400 || e.Field != "Idempotency-Key" {
		t.Fatalf("no idempotency key: %d %+v", c, e)
	}
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0001", labRequest("u1", "linux-basics"), &e); c != 503 || e.Code != "no_capacity" {
		t.Fatalf("no lab machine: %d %+v", c, e)
	}

	// A lab machine: online, synced, the labs role, able to run labs, 2 GB.
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs)
VALUES ('m-lab', 'lab-1', 'x', 4000, 2048, 'online', ?, ?, ?, 'labs', TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	twins := labRequest("u1", "linux-basics")
	twins["machines"] = append(twins["machines"].([]any), map[string]any{"name": "main", "image": "debian:12"})
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0002", twins, &e); c != 400 || e.Field != "machines[1].name" {
		t.Fatalf("two machines with one name: %d %+v", c, e)
	}
	six := labRequest("u1", "linux-basics")
	for i := 0; i < 5; i++ {
		six["machines"] = append(six["machines"].([]any), map[string]any{"name": fmt.Sprintf("web%d", i), "image": "debian:12"})
	}
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0006", six, &e); c != 400 || e.Field != "machines" {
		t.Fatalf("six machines: %d %+v", c, e)
	}
	big := labRequest("u1", "linux-basics")
	big["machines"].([]any)[0].(map[string]any)["memory_mb"] = 3000
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0003", big, &e); c != 400 || e.Field != "machines[0].memory_mb" {
		t.Fatalf("too much memory: %d %+v", c, e)
	}

	var sess labSessionView
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0001", labRequest("u1", "linux-basics"), &sess); c != 201 || sess.State != "starting" || !strings.HasPrefix(sess.ID, "lab_") {
		t.Fatalf("create: %d %+v", c, sess)
	}
	var again labSessionView
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0001", labRequest("u1", "linux-basics"), &again); c != 201 || again.ID != sess.ID {
		t.Fatalf("replay: %d %+v", c, again)
	}
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0001", labRequest("u1", "other-lab"), &e); c != 409 || e.Code != "conflict" {
		t.Fatalf("idempotency conflict: %d %+v", c, e)
	}
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0004", labRequest("u1", "linux-basics"), &again); c != 200 || again.ID != sess.ID {
		t.Fatalf("live session: %d %+v", c, again)
	}

	// An exclusive start ends the learner's live sessions of other labs first,
	// and nobody else's.
	var first labSessionView
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0007", labRequest("u2", "networking"), &first); c != 201 {
		t.Fatalf("u2's first lab: %d %+v", c, first)
	}
	exclusive := labRequest("u2", "firewalls")
	exclusive["exclusive"] = true
	var second labSessionView
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0008", exclusive, &second); c != 201 || second.ID == first.ID {
		t.Fatalf("exclusive create: %d %+v", c, second)
	}
	for id, want := range map[string]string{first.ID: "ended", second.ID: "starting", sess.ID: "starting"} {
		var v labSessionView
		if c := labCall(t, base, key.Key, "GET", "/labs/v1/sessions/"+id, "", nil, &v); c != 200 || v.State != want {
			t.Fatalf("after an exclusive create, %s is %d %q, want %q", id, c, v.State, want)
		}
	}
	if c := labCall(t, base, key.Key, "DELETE", "/labs/v1/sessions/"+second.ID, "", nil, nil); c != 204 {
		t.Fatalf("delete: %d", c)
	}

	// Placement and the machine's desired state.
	s.placeLabs()
	want, err := s.desiredLabs("m-lab")
	if err != nil || len(want) != 1 || want[0].ID != sess.ID || want[0].Power != proto.VPSOn || want[0].Generation != 1 ||
		want[0].Machines[0].Setup != "useradd deploy" || want[0].Machines[0].MemMB != 512 || want[0].Machines[0].CPUs != 1 {
		t.Fatalf("desired: %+v %v", want, err)
	}
	report := func(rep proto.LabReport) {
		tx, _ := s.db.Begin()
		applyLabs(tx, "m-lab", []proto.LabReport{rep})
		tx.Commit()
	}
	get := func() labSessionView {
		var v labSessionView
		if c := labCall(t, base, key.Key, "GET", "/labs/v1/sessions/"+sess.ID, "", nil, &v); c != 200 {
			t.Fatalf("get: %d", c)
		}
		return v
	}
	report(proto.LabReport{ID: sess.ID, Generation: 1, State: proto.LabPreparing, Step: "setup", Percent: 65, Detail: "running the lab's setup"})
	if v := get(); v.State != "starting" || v.Progress == nil || v.Progress.Step != "setup" || v.Progress.Percent != 65 {
		t.Fatalf("preparing: %+v", v)
	}
	report(proto.LabReport{ID: sess.ID, Generation: 7, State: proto.LabFailed, Error: "stale"}) // another generation: ignored
	report(proto.LabReport{ID: sess.ID, Generation: 1, State: proto.LabReady})
	if v := get(); v.State != "ready" || len(v.Machines) != 1 || v.Machines[0].State != "running" {
		t.Fatalf("ready: %+v", v)
	}

	// Without the agent's tunnel, exec can't reach the machine.
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions/"+sess.ID+"/exec", "", map[string]any{"runs": []any{map[string]any{"script": "true"}}}, &e); c != 409 {
		t.Fatalf("exec without a tunnel: %d %+v", c, e)
	}
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions/"+sess.ID+"/exec", "", map[string]any{"runs": []any{map[string]any{"script": "true", "machine": "nope"}}}, &e); c != 400 || e.Field != "runs[0].machine" {
		t.Fatalf("exec on no such machine: %d %+v", c, e)
	}
	var term struct{ URL string }
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions/"+sess.ID+"/terminals", "", map[string]any{"cols": 100, "rows": 30}, &term); c != 200 || !strings.HasPrefix(term.URL, "wss://cc.test/labs/v1/terminal?ticket=") {
		t.Fatalf("terminal: %d %+v", c, term)
	}
	ticket := term.URL[strings.Index(term.URL, "ticket="):]
	if c := labCall(t, base, "", "GET", "/labs/v1/terminal?"+ticket, "", nil, &e); c != 403 || e.Code != "forbidden" {
		t.Fatalf("terminal from no origin, the key allows edorax.com only: %d %+v", c, e)
	}
	if c := labCall(t, base, "", "GET", "/labs/v1/terminal?"+ticket, "", nil, &e); c != 403 {
		t.Fatalf("a used ticket: %d %+v", c, e)
	}

	// Another organization's key sees nothing of it.
	s.db.Exec(`INSERT INTO orgs(id, name, invite_code, created_at) VALUES ('o-other', 'other', 'inv-other', 0)`)
	var other struct{ Key string }
	labCall(t, base, "admin", "POST", "/v1/lab-keys", "", map[string]any{"name": "other", "org_id": "o-other"}, &other)
	if c := labCall(t, base, other.Key, "GET", "/labs/v1/sessions/"+sess.ID, "", nil, &e); c != 404 {
		t.Fatalf("another organization: %d %+v", c, e)
	}

	// Stop, start, reset, delete.
	var v labSessionView
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions/"+sess.ID+"/stop", "", nil, &v); c != 200 || v.State != "stopped" {
		t.Fatalf("stop: %d %+v", c, v)
	}
	if want, _ := s.desiredLabs("m-lab"); len(want) != 1 || want[0].Power != proto.VPSOff {
		t.Fatalf("stopped desired: %+v", want)
	}
	// Until the lab machine says its machines stopped, a start waits: the
	// machine may not have seen the stop yet, and its last word is "ready".
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions/"+sess.ID+"/start", "", nil, &e); c != 503 || e.Code != "not_ready" {
		t.Fatalf("start before the machine stopped: %d %+v", c, e)
	}
	report(proto.LabReport{ID: sess.ID, Generation: 1, State: proto.LabReady}) // late: changes nothing
	if v := get(); v.State != "stopped" {
		t.Fatalf("a late ready report: %+v", v)
	}
	report(proto.LabReport{ID: sess.ID, Generation: 1, State: proto.LabStopped})
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions/"+sess.ID+"/start", "", nil, &v); c != 200 || v.State != "starting" {
		t.Fatalf("start: %d %+v", c, v)
	}
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions/"+sess.ID+"/reset", "", nil, &v); c != 200 || v.State != "starting" {
		t.Fatalf("reset: %d %+v", c, v)
	}
	if want, _ := s.desiredLabs("m-lab"); len(want) != 1 || want[0].Generation != 2 || want[0].Power != proto.VPSOn {
		t.Fatalf("reset desired: %+v", want)
	}
	if c := labCall(t, base, key.Key, "DELETE", "/labs/v1/sessions/"+sess.ID, "", nil, nil); c != 204 {
		t.Fatalf("delete: %d", c)
	}
	if v := get(); v.State != "ended" {
		t.Fatalf("after delete: %+v", v)
	}
	if want, _ := s.desiredLabs("m-lab"); len(want) != 0 {
		t.Fatalf("an ended session is still desired: %+v", want)
	}
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions/"+sess.ID+"/exec", "", map[string]any{"runs": []any{map[string]any{"script": "true"}}}, &e); c != 410 || e.Code != "gone" {
		t.Fatalf("exec after delete: %d %+v", c, e)
	}

	// The learner may start the lab again; the reaper ends it when its time is up.
	var next labSessionView
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0005", labRequest("u1", "linux-basics"), &next); c != 201 || next.ID == sess.ID {
		t.Fatalf("a new session after the old ended: %d %+v", c, next)
	}
	s.db.Exec(`UPDATE lab_sessions SET expires_at = 1 WHERE id = ?`, next.ID)
	s.reapLabs()
	var reaped labSessionView
	labCall(t, base, key.Key, "GET", "/labs/v1/sessions/"+next.ID, "", nil, &reaped)
	if reaped.State != "expired" {
		t.Fatalf("expired: %+v", reaped)
	}

	// A revoked key stops working.
	if c := labCall(t, base, "admin", "DELETE", "/v1/lab-keys/"+key.Prefix, "", nil, nil); c != 204 {
		t.Fatalf("revoke: %d", c)
	}
	if c := labCall(t, base, key.Key, "GET", "/labs/v1/sessions/"+next.ID, "", nil, &e); c != 401 {
		t.Fatalf("revoked key: %d", c)
	}
}

// A community machine whose owner shares it with labs takes the labs role,
// runs sessions of keys without an organization (never another
// organization's), and its owner earns for every minute a session is ready,
// paid by the key's payer. Stopping sharing, or leaving, ends its sessions.
func TestLabsSharedMachines(t *testing.T) {
	s, base := newTestServer(t)
	now := nowMS()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id, email, name, pass_hash, created_at) VALUES ('u-prov', 'prov@test', 'Provider', 'x', 0), ('u-pay', 'pay@test', 'Payer', 'x', 0)`)
	exec(`INSERT INTO orgs(id, name, invite_code, created_at) VALUES ('o-other', 'other', 'inv-other', 0)`)
	// A laptop in the community pool that can run labs, not shared yet, and
	// another organization's own lab server.
	exec(`INSERT INTO machines(id, name, token_hash, owner_id, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, labs)
VALUES ('m-lap', 'laptop', 'x1', 'u-prov', 4000, 2048, 'online', ?, ?, ?, TRUE)`, now, now, now)
	exec(`INSERT INTO machines(id, name, token_hash, owner_id, org_id, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, labs, role)
VALUES ('m-org', 'other-server', 'x2', 'u-pay', 'o-other', 4000, 4096, 'online', ?, ?, ?, TRUE, 'labs')`, now, now, now)
	sync := func(machine string, req proto.SyncRequest) {
		t.Helper()
		req.Host.Labs = true
		if err := s.applySync(machine, &req, "127.0.0.1"); err != nil {
			t.Fatal(err)
		}
	}
	role := func(machine string) (r string) {
		s.db.QueryRow(`SELECT role FROM machines WHERE id = ?`, machine).Scan(&r)
		return r
	}
	session := func(id string) (l labRow) {
		l, err := scanLab(s.db.QueryRow(`SELECT `+labCols+` FROM lab_sessions WHERE id = ?`, id))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	var e labErr
	if c := labCall(t, base, "admin", "POST", "/v1/lab-keys", "", map[string]any{"name": "edorax", "payer": "nobody@test"}, &e); c != 404 {
		t.Fatalf("a payer with no account: %d %+v", c, e)
	}
	var key, free, other struct{ Key string }
	labCall(t, base, "admin", "POST", "/v1/lab-keys", "", map[string]any{"name": "edorax", "payer": "PAY@test"}, &key)
	labCall(t, base, "admin", "POST", "/v1/lab-keys", "", map[string]any{"name": "sponsored"}, &free)
	labCall(t, base, "admin", "POST", "/v1/lab-keys", "", map[string]any{"name": "other", "org_id": "o-other"}, &other)

	// Not shared yet: the only lab server is another organization's.
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-s001", labRequest("u1", "linux-basics"), &e); c != 503 || e.Code != "no_capacity" {
		t.Fatalf("before the laptop is shared: %d %+v", c, e)
	}
	sync("m-lap", proto.SyncRequest{Host: proto.HostReport{LabsShare: true}})
	if r := role("m-lap"); r != proto.RoleLabs {
		t.Fatalf("a shared laptop's role: %q", r)
	}

	var sess, theirs labSessionView
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-s001", labRequest("u1", "linux-basics"), &sess); c != 201 {
		t.Fatalf("create: %d %+v", c, sess)
	}
	if c := labCall(t, base, other.Key, "POST", "/labs/v1/sessions", "idem-s002", labRequest("u9", "linux-basics"), &theirs); c != 201 {
		t.Fatalf("the other organization's create: %d %+v", c, theirs)
	}
	s.placeLabs()
	if m := session(sess.ID).machine; m != "m-lap" {
		t.Fatalf("a community key's session went to %q", m)
	}
	if m := session(theirs.ID).machine; m != "m-org" {
		t.Fatalf("an organization's session should go to its own server first, went to %q", m)
	}

	// Ready: billing starts. A minute later the owner has earned 2 credits
	// (512 MB is 2 units) and the payer has paid them.
	sync("m-lap", proto.SyncRequest{Host: proto.HostReport{LabsShare: true},
		Labs: []proto.LabReport{{ID: sess.ID, Generation: 1, State: proto.LabReady}}})
	var lease struct {
		consumer, provider, role string
		org                      sql.NullString
		units                    int
		start                    int64
	}
	if err := s.db.QueryRow(`SELECT consumer_id, provider_id, role, org_id, units, start_at FROM leases WHERE instance_id = ? AND end_at = 0`, sess.ID).
		Scan(&lease.consumer, &lease.provider, &lease.role, &lease.org, &lease.units, &lease.start); err != nil {
		t.Fatalf("no open lease for a ready session: %v", err)
	}
	if lease.consumer != "u-pay" || lease.provider != "u-prov" || lease.role != "lab" || lease.org.Valid || lease.units != 2 {
		t.Fatalf("lease: %+v", lease)
	}
	if c := s.creditsOf("u-prov"); c.EarnPerHour != 120 {
		t.Fatalf("earning an hour: %+v", c)
	}
	if err := s.meterOnce(lease.start + 60_000); err != nil {
		t.Fatal(err)
	}
	ledger := func(user string) (sum int64, reasons string) {
		s.db.QueryRow(`SELECT COALESCE(SUM(delta_mc), 0), COALESCE(string_agg(reason, '; '), '') FROM credit_ledger WHERE user_id = ? AND lease_id != ''`, user).Scan(&sum, &reasons)
		return
	}
	if mc, why := ledger("u-prov"); mc != 2000 || why != "hosted linux-basics (lab)" {
		t.Fatalf("the owner's ledger: %d %q", mc, why)
	}
	if mc, why := ledger("u-pay"); mc != -2000 || why != "ran linux-basics (lab)" {
		t.Fatalf("the payer's ledger: %d %q", mc, why)
	}

	// The owner stops sharing: the role goes back, the session fails, billing stops.
	sync("m-lap", proto.SyncRequest{Host: proto.HostReport{LabsShare: false}})
	if r := role("m-lap"); r != "" {
		t.Fatalf("an unshared laptop's role: %q", r)
	}
	if l := session(sess.ID); l.state != "failed" || !strings.Contains(l.errMsg, "stopped sharing") {
		t.Fatalf("after the owner stopped sharing: %s %q", l.state, l.errMsg)
	}
	var open int
	s.db.QueryRow(`SELECT COUNT(*) FROM leases WHERE instance_id = ? AND end_at = 0`, sess.ID).Scan(&open)
	if open != 0 {
		t.Fatal("billing goes on after the session failed")
	}
	if want, _ := s.desiredLabs("m-lap"); len(want) != 0 {
		t.Fatalf("a failed session is still desired: %+v", want)
	}

	// Shared again, a sponsored key's session: the owner earns, nobody pays.
	// Then a pause (a leaving sync) ends it at once.
	sync("m-lap", proto.SyncRequest{Host: proto.HostReport{LabsShare: true}})
	var next labSessionView
	if c := labCall(t, base, free.Key, "POST", "/labs/v1/sessions", "idem-s003", labRequest("u2", "networking"), &next); c != 201 {
		t.Fatalf("sponsored create: %d %+v", c, next)
	}
	s.placeLabs()
	sync("m-lap", proto.SyncRequest{Host: proto.HostReport{LabsShare: true},
		Labs: []proto.LabReport{{ID: next.ID, Generation: 1, State: proto.LabReady}}})
	var consumer string
	s.db.QueryRow(`SELECT consumer_id FROM leases WHERE instance_id = ? AND end_at = 0`, next.ID).Scan(&consumer)
	if consumer != "" {
		t.Fatalf("a sponsored session's payer: %q", consumer)
	}
	sync("m-lap", proto.SyncRequest{Host: proto.HostReport{LabsShare: true}, Leaving: true})
	if l := session(next.ID); l.state != "failed" || !strings.Contains(l.errMsg, "left") {
		t.Fatalf("after a pause: %s %q", l.state, l.errMsg)
	}

	// A builder stays a builder, whatever its agent says.
	exec(`UPDATE machines SET role = 'builder' WHERE id = 'm-lap'`)
	sync("m-lap", proto.SyncRequest{Host: proto.HostReport{LabsShare: true}})
	if r := role("m-lap"); r != "builder" {
		t.Fatalf("a builder's role: %q", r)
	}
}

// An exec call starts a run only with its whole time limit left, so slow
// checks never leave a later one a second: it waits for a new call.
func TestLabRunTime(t *testing.T) {
	for _, c := range []struct {
		first bool
		limit int
		left  time.Duration
		secs  int
		ok    bool
	}{
		{true, 12, 25 * time.Second, 12, true},
		{true, 60, 25 * time.Second, 25, true}, // the first run gets what the call has
		{false, 12, 12900 * time.Millisecond, 12, true},
		{false, 12, 11900 * time.Millisecond, 0, false}, // waits for a new call
		{false, 2, 900 * time.Millisecond, 0, false},
		{true, 12, 500 * time.Millisecond, 0, false},
	} {
		if secs, ok := labRunTime(c.first, c.limit, c.left); secs != c.secs || ok != c.ok {
			t.Errorf("labRunTime(%v, %d, %v) = %d, %v; want %d, %v", c.first, c.limit, c.left, secs, ok, c.secs, c.ok)
		}
	}
	b, _ := json.Marshal(labExecResult{ExecResult: labguest.ExecResult{ExitCode: -1, Output: labNotRunOutput}, NotRun: true})
	if s := string(b); !strings.Contains(s, `"not_run":true`) || !strings.Contains(s, `"exit_code":-1`) || !strings.Contains(s, `"timed_out":false`) || strings.Contains(s, `"error"`) {
		t.Fatalf("a run that waits, as the API answers it: %s", b)
	}
	b, _ = json.Marshal(labExecResult{ExecResult: labguest.ExecResult{Output: "ok"}})
	if strings.Contains(string(b), "not_run") {
		t.Fatalf("a run that ran says not_run: %s", b)
	}
}
