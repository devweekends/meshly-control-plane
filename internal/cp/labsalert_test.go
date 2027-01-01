package cp

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// The labs alert: quiet until labs are in use, quiet for the first half hour
// of a problem, then one message, a reminder each hour, and a message when it
// changes. Labs coming back are not told. A restart keeps what was told.
func TestLabsAlert(t *testing.T) {
	s, base := newTestServer(t)
	root := newWeb(t, base)
	signup(t, root, "root@example.com", roleConsumer, "") // the first account: platform admin
	rootID := ""
	s.db.QueryRow(`SELECT id FROM users WHERE email = 'root@example.com'`).Scan(&rootID)

	var told []string
	s.alertSend = func(subject, text string) { told = append(told, subject+" | "+text) }
	start := time.Now()
	at := func(d time.Duration) time.Time { return start.Add(d) }
	expect := func(when string, n int, has string) {
		t.Helper()
		if len(told) != n {
			t.Fatalf("%s: %d messages, want %d: %q", when, len(told), n, told)
		}
		if has != "" && !strings.Contains(told[n-1], has) {
			t.Fatalf("%s: %q lacks %q", when, told[n-1], has)
		}
	}

	// No lab key: labs aren't used here, so no alert however long.
	s.checkLabsAlert(at(0))
	s.checkLabsAlert(at(time.Hour))
	expect("no lab key", 0, "")

	var key struct{ Key string }
	if c := labCall(t, base, "admin", "POST", "/v1/lab-keys", "", map[string]any{"name": "edorax", "origins": []string{"https://edorax.com"}}, &key); c != 201 {
		t.Fatalf("key: %d", c)
	}
	// A lab machine seen once, now offline.
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, owner_id, os, arch)
VALUES ('m-lab', 'lab-1', 'x', 4000, 4096, 'offline', ?, ?, ?, 'labs', TRUE, ?, 'linux', 'amd64')`, nowMS(), nowMS(), nowMS(), rootID); err != nil {
		t.Fatal(err)
	}

	s.checkLabsAlert(at(2 * time.Hour)) // the problem starts being watched here
	s.checkLabsAlert(at(2*time.Hour + 29*time.Minute))
	expect("down for 29 minutes", 0, "")
	s.checkLabsAlert(at(2*time.Hour + 30*time.Minute))
	expect("down for 30 minutes", 1, "no lab machine online")
	if !strings.Contains(told[0], "lab-1") || !strings.Contains(told[0], "/admin/labs") {
		t.Fatalf("the message names the last machine and the page: %q", told[0])
	}
	s.checkLabsAlert(at(3*time.Hour + 5*time.Minute))
	expect("35 minutes on", 1, "")

	// What was told lives in the database, so a restarted server reminds on
	// time rather than starting over.
	s.checkLabsAlert(at(3*time.Hour + 30*time.Minute))
	expect("an hour after the first message", 2, "Still: Meshly labs are down")

	// It comes back with too little room: a change, told after 30 minutes.
	s.db.Exec(`UPDATE machines SET status = 'online', mem_mb = 1024 WHERE id = 'm-lab'`)
	s.checkLabsAlert(at(3*time.Hour + 40*time.Minute))
	s.checkLabsAlert(at(4*time.Hour + 9*time.Minute))
	expect("low for 29 minutes", 2, "")
	s.checkLabsAlert(at(4*time.Hour + 10*time.Minute))
	expect("low for 30 minutes", 3, "low on room")

	// Room again: nothing is posted, and then quiet.
	s.db.Exec(`UPDATE machines SET mem_mb = 4096 WHERE id = 'm-lab'`)
	s.checkLabsAlert(at(4*time.Hour + 11*time.Minute))
	s.checkLabsAlert(at(6 * time.Hour))
	expect("room again", 3, "")

	// A laptop dropping off for 25 minutes, again and again, is never told.
	for i := 0; i < 3; i++ {
		off := 7*time.Hour + time.Duration(i)*time.Hour
		s.db.Exec(`UPDATE machines SET status = 'offline' WHERE id = 'm-lab'`)
		s.checkLabsAlert(at(off))
		s.checkLabsAlert(at(off + 25*time.Minute))
		s.db.Exec(`UPDATE machines SET status = 'online' WHERE id = 'm-lab'`)
		s.checkLabsAlert(at(off + 26*time.Minute))
	}
	expect("short drops", 3, "")

	// After it was back, a new outage is told afresh, not as "Still".
	s.db.Exec(`UPDATE machines SET status = 'offline' WHERE id = 'm-lab'`)
	s.checkLabsAlert(at(11 * time.Hour))
	s.checkLabsAlert(at(11*time.Hour + 30*time.Minute))
	expect("a new outage", 4, "Meshly labs are down")
	if strings.HasPrefix(told[3], "Still") {
		t.Fatalf("a new outage told as a reminder: %q", told[3])
	}
	s.db.Exec(`UPDATE machines SET status = 'online' WHERE id = 'm-lab'`)
	s.checkLabsAlert(at(12 * time.Hour))

	// A machine in an organization doesn't count: Edorax's labs are the community's.
	s.db.Exec(`INSERT INTO orgs(id, name, invite_code, created_at) VALUES ('o-1', 'acme', 'inv-1', ?)`, nowMS())
	s.db.Exec(`UPDATE machines SET org_id = 'o-1' WHERE id = 'm-lab'`)
	s.checkLabsAlert(at(13 * time.Hour))
	s.checkLabsAlert(at(13*time.Hour + 30*time.Minute))
	expect("only an org's machine", 5, "No machine shares with labs")
}

func TestUpdateTo(t *testing.T) {
	s := &Server{}
	dir := t.TempDir()
	s.cfg.DownloadDir = dir
	if got := s.updateTo(""); got != "" {
		t.Fatalf("no VERSION file: %q", got)
	}
	if err := os.WriteFile(dir+"/"+versionFile, []byte("v0.1.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.latest.at = time.Time{}
	for have, want := range map[string]string{
		"":                 "v0.1.1", // older than v0.1.0: says nothing
		"v0.1.0":           "v0.1.1",
		"v0.1.1":           "",
		"v0.1.1-3-gabc123": "",
		"v0.2.0":           "",
		"v0.0.9-dirty":     "v0.1.1",
		"dev (abc123)":     "", // a build from no release
		"nonsense":         "",
	} {
		if got := s.updateTo(have); got != want {
			t.Errorf("updateTo(%q) = %q, want %q", have, got, want)
		}
	}
	if v := cleanVersion(" v0.1.0\x1b[31m\n"); v != "v0.1.0[31m" {
		t.Fatalf("cleanVersion: %q", v)
	}
}

// An agent's release, from its sync, is kept on its machine (versions.go).
func TestAgentVersionKept(t *testing.T) {
	s, _ := newTestServer(t)
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, created_at, os)
VALUES ('m-1', 'one', 'x', 4000, 4096, 'online', ?, ?, 'linux')`, nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	version := func() string {
		t.Helper()
		ms, err := s.machines(" AND m.id = 'm-1'")
		if err != nil || len(ms) != 1 {
			t.Fatalf("machines: %v %d", err, len(ms))
		}
		return ms[0].agentVersion
	}
	if v := version(); v != "" {
		t.Fatalf("before any sync: %q", v)
	}
	if err := s.applySync("m-1", &proto.SyncRequest{Host: proto.HostReport{AgentVersion: "v0.1.1\n"}}, ""); err != nil {
		t.Fatal(err)
	}
	if v := version(); v != "v0.1.1" {
		t.Fatalf("after a sync from v0.1.1: %q", v)
	}
	// An older agent says nothing: the machine is then shown as older than v0.1.0.
	if err := s.applySync("m-1", &proto.SyncRequest{}, ""); err != nil {
		t.Fatal(err)
	}
	if v := version(); v != "" {
		t.Fatalf("after a sync from an agent that says nothing: %q", v)
	}
}

// Lab sessions go only to agents of minLabAgent or later (versions.go): an
// older one's lab machines killed Firecracker while a lab's first start saved
// its snapshot. Such a machine takes none, and the Labs page says why.
func TestLabsNeedMinimumAgent(t *testing.T) {
	for have, held := range map[string]bool{
		"":                 true, // older than v0.1.0: says nothing
		"v0.1.0":           true,
		"v0.0.9-dirty":     true,
		"v0.1.1":           false,
		"v0.1.1-3-gabc123": false,
		"v0.2.1":           false,
		"v0.2.2-test":      false,
		"dev (abc123)":     false, // a build from no release
	} {
		if why := labAgentTooOld(have); (why != "") != held {
			t.Errorf("labAgentTooOld(%q) = %q, held back: %v", have, why, held)
		}
	}

	s, _ := newTestServer(t)
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, created_at, os, role)
VALUES ('m-1', 'one', 'x', 4000, 4096, 'online', ?, ?, 'linux', ?)`, nowMS(), nowMS(), proto.RoleLabs); err != nil {
		t.Fatal(err)
	}
	labs := func(have, agentErr string) (bool, string) {
		t.Helper()
		if err := s.applySync("m-1", &proto.SyncRequest{Host: proto.HostReport{Labs: agentErr == "", LabsError: agentErr, LabsShare: true, Arch: "amd64", AgentVersion: have}}, ""); err != nil {
			t.Fatal(err)
		}
		var ok bool
		var why string
		if err := s.db.QueryRow(`SELECT labs, labs_error FROM machines WHERE id = 'm-1'`).Scan(&ok, &why); err != nil {
			t.Fatal(err)
		}
		return ok, why
	}
	if ok, why := labs("", ""); ok || !strings.Contains(why, "older than v0.1.0") {
		t.Fatalf("an agent from before v0.1.0: labs %v, %q", ok, why)
	}
	if ok, why := labs("v0.1.0", ""); ok || !strings.Contains(why, "v0.1.0, and labs need "+minLabAgent) {
		t.Fatalf("v0.1.0: labs %v, %q", ok, why)
	}
	if _, ok := s.labMachineWithRoom(512, "", "amd64", labNeeds{}); ok {
		t.Fatal("a lab session went to an agent too old for labs")
	}
	if ok, why := labs("v0.2.1", ""); !ok || why != "" {
		t.Fatalf("v0.2.1: labs %v, %q", ok, why)
	}
	if id, _ := s.labMachineWithRoom(512, "", "amd64", labNeeds{}); id != "m-1" {
		t.Fatalf("a lab session should go to the updated agent, went to %q", id)
	}
	// The agent's own reason stays when it can't run labs anyway.
	if ok, why := labs("v0.1.0", "/dev/kvm doesn't open here"); ok || why != "/dev/kvm doesn't open here" {
		t.Fatalf("v0.1.0 without /dev/kvm: labs %v, %q", ok, why)
	}
}
