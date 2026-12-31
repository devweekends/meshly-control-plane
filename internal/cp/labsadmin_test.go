package cp

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// The admin's Labs page: only the platform admin opens it; it counts the
// sessions, learners and lab machines, judges each part, and shows the labs
// log that sessions, machines, terminals and the API write.
func TestLabsDashboard(t *testing.T) {
	s, base := newTestServer(t)
	root := newWeb(t, base)
	signup(t, root, "root@example.com", roleConsumer, "") // the first account: platform admin
	rootID := ""
	s.db.QueryRow(`SELECT id FROM users WHERE email = 'root@example.com'`).Scan(&rootID)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")

	if c := alice.do("GET", "/api/v1/admin/labs", nil, nil); c != 403 {
		t.Fatalf("someone who isn't the platform admin: %d", c)
	}
	look := func(query string) labsPage {
		t.Helper()
		var p labsPage
		if c := root.do("GET", "/api/v1/admin/labs"+query, nil, &p); c != 200 {
			t.Fatalf("labs page %q: %d", query, c)
		}
		return p
	}
	check := func(p labsPage, id string) labCheck {
		t.Helper()
		for _, c := range p.Checks {
			if c.ID == id {
				return c
			}
		}
		t.Fatalf("no %s check in %+v", id, p.Checks)
		return labCheck{}
	}
	find := func(p labsPage, what string) *labEventInfo {
		for i := range p.Events {
			if strings.HasPrefix(p.Events[i].What, what) {
				return &p.Events[i]
			}
		}
		return nil
	}
	if p := look(""); check(p, "machines").Status != "bad" || check(p, "api").Status != "idle" || len(p.Events) != 0 || len(p.Machines) != 0 {
		t.Fatalf("an empty platform: %+v", p)
	}

	// The learning platform's key; with no lab machine, a create is refused,
	// and the same refusal is written once a minute, not each time.
	var key struct{ Key, Prefix string }
	if c := labCall(t, base, "admin", "POST", "/v1/lab-keys", "", map[string]any{"name": "edorax", "origins": []string{"https://edorax.com"}}, &key); c != 201 {
		t.Fatalf("key: %d", c)
	}
	for i := 0; i < 3; i++ {
		if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0001", labRequest("u1", "linux-basics"), nil); c != 503 {
			t.Fatalf("no lab machine: %d", c)
		}
	}
	p := look("")
	if n := len(p.Events); n != 1 || p.Events[0].Topic != "api" || p.Events[0].Level != "error" || !strings.Contains(p.Events[0].What, "answered 503") {
		t.Fatalf("three refusals, one line: %+v", p.Events)
	}
	if len(p.Keys) != 1 || p.Keys[0].Prefix != key.Prefix || p.Keys[0].LastUsed == 0 || check(p, "api").Status != "warn" {
		t.Fatalf("the key's last call: %+v %+v", p.Keys, p.Checks)
	}

	// A lab machine, shared by root: a session starts, is placed and is ready.
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, owner_id, os, arch)
VALUES ('m-lab', 'lab-1', 'x', 4000, 2048, 'online', ?, ?, ?, 'labs', TRUE, ?, 'linux', 'amd64')`, nowMS(), nowMS(), nowMS(), rootID); err != nil {
		t.Fatal(err)
	}
	var sess labSessionView
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0002", labRequest("u1", "linux-basics"), &sess); c != 201 {
		t.Fatalf("create: %d", c)
	}
	s.placeLabs()
	tx, _ := s.db.Begin()
	applyLabs(tx, "m-lab", []proto.LabReport{{ID: sess.ID, Generation: 1, State: proto.LabReady}})
	tx.Commit()
	p = look("")
	for _, what := range []string{"Started: waiting for a lab machine", "Placed on a lab machine", "Ready after "} {
		if e := find(p, what); e == nil || e.SessionID != sess.ID || e.Lab != "linux-basics" || e.Learner != "u1" || e.Level != "info" {
			t.Fatalf("no %q line for the session: %+v", what, p.Events)
		}
	}
	if !strings.HasPrefix(p.Events[0].What, "Ready after ") || find(p, "Placed on").Machine != "lab-1" {
		t.Fatalf("newest first, with the machine's name: %+v", p.Events)
	}
	c := p.Counts
	if c.Ready != 1 || c.Starting != 0 || c.LearnersNow != 1 || c.LearnersAll != 1 || c.StartedDay != 1 || c.Machines != 1 ||
		c.Online != 1 || c.Connected != 0 || c.Sharers != 1 || c.MemFreeMB != 2048-512 {
		t.Fatalf("counts: %+v", c)
	}
	if len(p.Machines) != 1 || p.Machines[0].Owner != "root" || p.Machines[0].UsedMB != 512 || p.Machines[0].Sessions != 1 || p.Machines[0].Connected {
		t.Fatalf("machines: %+v", p.Machines)
	}
	if len(p.Sessions) != 1 || p.Sessions[0].ID != sess.ID || p.Sessions[0].Machine != "lab-1" || p.Sessions[0].State != "ready" {
		t.Fatalf("sessions: %+v", p.Sessions)
	}
	// Without the agent's tunnel, nothing reaches the machine.
	if check(p, "machines").Status != "ok" || check(p, "connections").Status != "bad" || check(p, "sessions").Status != "ok" {
		t.Fatalf("checks: %+v", p.Checks)
	}

	// The problems only; another cloud sees none of it.
	for _, e := range look("?level=problems").Events {
		if e.Level == "info" {
			t.Fatalf("an info line among the problems: %+v", e)
		}
	}
	if p := look("?org=community"); p.Counts.Ready != 1 || len(p.Events) == 0 {
		t.Fatalf("the community cloud: %+v", p.Counts)
	}
	if p := look("?org=o-none"); p.Counts.Ready != 0 || len(p.Events) != 0 || len(p.Machines) != 0 || len(p.Sessions) != 0 || len(p.Keys) != 0 {
		t.Fatalf("another organization: %+v", p)
	}
	// A bad key's refusal names no session: anyone can type an id.
	if c := labCall(t, base, "cck_notakey", "GET", "/labs/v1/sessions/"+sess.ID, "", nil, nil); c != 401 {
		t.Fatalf("a bad key: %d", c)
	}
	if e := find(look(""), "GET /labs/v1/sessions/{id} answered 401"); e == nil || e.SessionID != "" || e.Lab != "" {
		t.Fatalf("a bad key's refusal: %+v", e)
	}

	// The terminal's refusals.
	var term struct{ URL string }
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions/"+sess.ID+"/terminals", "", map[string]any{}, &term); c != 200 {
		t.Fatalf("terminal: %d", c)
	}
	ticket := term.URL[strings.Index(term.URL, "ticket="):]
	req, _ := http.NewRequest("GET", base+"/labs/v1/terminal?"+ticket, nil)
	req.Header.Set("Origin", "http://localhost:3000")
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 403 {
		t.Fatalf("terminal from another page: %v %v", res, err)
	} else {
		res.Body.Close()
	}
	labCall(t, base, "", "GET", "/labs/v1/terminal?"+ticket, "", nil, nil) // used already
	p = look("")
	if e := find(p, "Terminal refused: "); e == nil || e.Level != "warn" || e.SessionID != sess.ID || !strings.Contains(e.What, "localhost:3000") {
		t.Fatalf("the refused page: %+v", p.Events)
	}
	if find(p, "A terminal address was refused") == nil || check(p, "terminals").Status != "warn" {
		t.Fatalf("the used ticket: %+v %+v", p.Events, p.Checks)
	}

	// The machine goes offline; after the grace, its session fails.
	tx, _ = s.db.Begin()
	if err := setStatus(tx, "m-lab", "offline", nowMS()); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	s.db.Exec(`UPDATE machines SET last_seen = ? WHERE id = 'm-lab'`, nowMS()-labOfflineGrace.Milliseconds()-1000)
	s.reapLabs()
	p = look("")
	if e := find(p, "Went offline"); e == nil || e.Topic != "machine" || e.Machine != "lab-1" || e.Level != "warn" {
		t.Fatalf("the machine's line: %+v", p.Events)
	}
	if e := find(p, "Failed: its lab machine went offline"); e == nil || e.Level != "error" || e.SessionID != sess.ID {
		t.Fatalf("the session's failure: %+v", p.Events)
	}
	if p.Counts.FailedDay != 1 || p.Counts.Ready != 0 || check(p, "machines").Status != "bad" || check(p, "sessions").Status != "warn" {
		t.Fatalf("after the failure: %+v %+v", p.Counts, p.Checks)
	}

	// Back online; a session ended through the API; the log keeps two weeks.
	tx, _ = s.db.Begin()
	s.db.Exec(`UPDATE machines SET last_seen = ? WHERE id = 'm-lab'`, nowMS())
	if err := setStatus(tx, "m-lab", "online", nowMS()); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	var next labSessionView
	if c := labCall(t, base, key.Key, "POST", "/labs/v1/sessions", "idem-0003", labRequest("u2", "networking"), &next); c != 201 {
		t.Fatalf("create after the machine came back: %d", c)
	}
	if c := labCall(t, base, key.Key, "DELETE", "/labs/v1/sessions/"+next.ID, "", nil, nil); c != 204 {
		t.Fatalf("delete: %d", c)
	}
	p = look("")
	if e := find(p, "Came online"); e == nil || e.Machine != "lab-1" || e.Level != "info" {
		t.Fatalf("the machine's return: %+v", p.Events)
	}
	if e := find(p, "Ended through the API"); e == nil || e.SessionID != next.ID || e.Learner != "u2" {
		t.Fatalf("no line for the delete: %+v", p.Events)
	}
	if p.Counts.LearnersAll != 2 || p.Counts.LearnersDay != 2 || p.Counts.LearnersNow != 0 {
		t.Fatalf("learners: %+v", p.Counts)
	}
	labEvent(s.db, "", "", "", "machine", "info", "long ago")
	s.db.Exec(`UPDATE lab_events SET at = ? WHERE what = 'long ago'`, nowMS()-labEventsKeep.Milliseconds()-1000)
	s.reapLabs()
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM lab_events WHERE what = 'long ago'`).Scan(&n)
	if n != 0 {
		t.Fatal("a line older than two weeks is kept")
	}
}

func TestLabChecks(t *testing.T) {
	now := int64(10 * 24 * time.Hour / time.Millisecond)
	status := func(in labCheckInput) map[string]string {
		in.now = now
		out := map[string]string{}
		for _, c := range labChecks(in) {
			out[c.ID] = c.Status
		}
		return out
	}
	healthy := labCheckInput{
		counts:   labCounts{Machines: 2, Online: 2, Connected: 2, MemFreeMB: 4096, StartedDay: 10, FailedDay: 1, Terminals: 3},
		keys:     1,
		lastCall: now - time.Minute.Milliseconds(),
	}
	for id, want := range map[string]string{"machines": "ok", "connections": "ok", "api": "ok", "sessions": "ok", "terminals": "ok"} {
		if got := status(healthy)[id]; got != want {
			t.Errorf("healthy %s: %s, want %s", id, got, want)
		}
	}
	cases := []struct {
		name, id, want string
		change         func(*labCheckInput)
	}{
		{"no machine", "machines", "bad", func(in *labCheckInput) { in.counts.Machines, in.counts.Online, in.counts.Connected = 0, 0, 0 }},
		{"none online", "machines", "bad", func(in *labCheckInput) { in.counts.Online, in.counts.Connected = 0, 0 }},
		{"one broken", "machines", "warn", func(in *labCheckInput) { in.broken = 1 }},
		{"no room", "machines", "warn", func(in *labCheckInput) { in.counts.MemFreeMB = 100 }},
		{"all still downloading the labs", "machines", "warn", func(in *labCheckInput) { in.counts.Downloading = 2 }},
		{"one still downloading the labs", "machines", "ok", func(in *labCheckInput) { in.counts.Downloading = 1 }},
		{"one tunnel down", "connections", "warn", func(in *labCheckInput) { in.counts.Connected = 1 }},
		{"all tunnels down", "connections", "bad", func(in *labCheckInput) { in.counts.Connected = 0 }},
		{"nothing online", "connections", "idle", func(in *labCheckInput) { in.counts.Online, in.counts.Connected = 0, 0 }},
		{"no key", "api", "idle", func(in *labCheckInput) { in.keys = 0 }},
		{"refusals", "api", "warn", func(in *labCheckInput) { in.apiProblems, in.apiLatest = 2, "POST /labs/v1/sessions answered 401" }},
		{"quiet", "api", "idle", func(in *labCheckInput) { in.lastCall = now - time.Hour.Milliseconds() }},
		{"half failed", "sessions", "bad", func(in *labCheckInput) { in.counts.FailedDay = 5 }},
		{"stuck", "sessions", "warn", func(in *labCheckInput) { in.stuck = 1 }},
		{"a failure this hour", "sessions", "warn", func(in *labCheckInput) { in.failedHour = 1 }},
		{"no session today", "sessions", "idle", func(in *labCheckInput) { in.counts.StartedDay, in.counts.FailedDay = 0, 0 }},
		{"terminal problem", "terminals", "warn", func(in *labCheckInput) { in.termProblems = 1 }},
		{"no terminal", "terminals", "idle", func(in *labCheckInput) { in.counts.Terminals = 0 }},
	}
	for _, tc := range cases {
		in := healthy
		tc.change(&in)
		if got := status(in)[tc.id]; got != tc.want {
			t.Errorf("%s: %s is %s, want %s", tc.name, tc.id, got, tc.want)
		}
	}
}

func TestLabDuration(t *testing.T) {
	for ms, want := range map[int64]string{
		-5:                                "0 s",
		42_000:                            "42 s",
		3 * 60_000:                        "3 min",
		2 * 3_600_000:                     "2 h",
		2*3_600_000 + 5*60_000:            "2 h 5 min",
		26*3_600_000 + 59*60_000 + 59_999: "26 h 59 min",
	} {
		if got := labDuration(ms); got != want {
			t.Errorf("labDuration(%d) = %q, want %q", ms, got, want)
		}
	}
	if got := labClip(strings.Repeat("é", 50), 5); got != "éé..." {
		t.Errorf("labClip keeps whole letters: %q", got)
	}
}
