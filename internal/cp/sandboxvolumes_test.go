package cp

import (
	"slices"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func TestVolumePaths(t *testing.T) {
	for _, p := range []string{"/data", "/home/user/work", "/var/lib/postgresql", "/srv/app.cache", "/work"} {
		if msg := checkVolumePath(p); msg != "" {
			t.Errorf("%s refused: %s", p, msg)
		}
	}
	for _, p := range []string{"", "data", "/", "/data/", "/data/../etc", "/etc", "/etc/x", "/proc/1", "/usr/local", "/tmp", "/var", "/a b", "/x;rm"} {
		if msg := checkVolumePath(p); msg == "" {
			t.Errorf("%q taken", p)
		}
	}
	two := []sandboxVolumeRef{{"data", "/data"}, {"cache", "/cache"}}
	if msg := checkVolumeRefs(two); msg != "" {
		t.Fatal(msg)
	}
	for name, refs := range map[string][]sandboxVolumeRef{
		"three":     {{"a", "/a"}, {"b", "/b"}, {"c", "/c"}},
		"twice":     {{"a", "/a"}, {"a", "/b"}},
		"one place": {{"a", "/a"}, {"b", "/a"}},
		"inside":    {{"a", "/data"}, {"b", "/data/cache"}},
		"bad name":  {{"Data", "/data"}},
	} {
		if msg := checkVolumeRefs(refs); msg == "" {
			t.Errorf("%s: taken", name)
		}
	}
}

// Volumes (decision 0066): made empty, kept on the machine where their first
// sandbox ran, one sandbox at a time, later sandboxes only there, deleted
// once no sandbox has them, and paid for while kept on a community machine.
func TestSandboxVolumes(t *testing.T) {
	s, base := newTestServer(t)
	sandboxRegistry(t, s)
	admin, alice, bob := newWeb(t, base), newWeb(t, base), newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	aliceAcct := signup(t, alice, "alice@example.com", roleConsumer, "")
	signup(t, bob, "bob@example.com", roleConsumer, "")
	var k, bk sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &k)
	bob.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &bk)
	for _, m := range []struct {
		id  string
		mem int
	}{{"m-a", 4096}, {"m-b", 16384}} {
		if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted)
VALUES (?, ?, 'x', 4000, ?, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE)`, m.id, m.id, m.mem, nowMS(), nowMS(), nowMS()); err != nil {
			t.Fatal(err)
		}
	}
	checkIn := func(machine string, volumes bool) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		req := &proto.SyncRequest{Host: proto.HostReport{Labs: true, Arch: "amd64", AgentVersion: "v0.2.1", Sandboxes: true, SandboxVolumes: volumes}}
		if _, _, err := recordCheckIn(tx, machine, req, "", nowMS()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	specOf := func(machine, id string) (proto.LabSpec, bool) {
		t.Helper()
		want, err := s.desiredLabs(machine)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range want {
			if l.ID == id {
				return l, true
			}
		}
		return proto.LabSpec{}, false
	}
	vol := func(name string) sandboxVolumeView {
		t.Helper()
		var v sandboxVolumeView
		if c := sbCall(t, base, k.Key, "GET", "/sandbox/v1/volumes/"+name, nil, &v); c != 200 {
			t.Fatalf("get %s: %d", name, c)
		}
		return v
	}
	create := func(body map[string]any, out any) int {
		t.Helper()
		return sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", body, out)
	}
	withData := map[string]any{"volumes": []map[string]string{{"name": "data", "path": "/data"}}}
	var e labErr

	// Made, it is empty and kept nowhere yet.
	var v sandboxVolumeView
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/volumes", map[string]any{"name": "data", "size_gb": 2}, &v); c != 201 || v.State != "new" || v.SizeGB != 2 {
		t.Fatalf("make: %d %+v", c, v)
	}
	for _, bad := range []map[string]any{{"name": "Data"}, {"name": "x", "size_gb": 21}, {"name": "x", "size_gb": -1}, {"name": "x", "size": 1}} {
		if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/volumes", bad, &e); c != 400 || e.Code != "invalid_request" {
			t.Errorf("%v: %d %+v", bad, c, e)
		}
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/volumes", map[string]any{"name": "data"}, &e); c != 409 || e.Code != "conflict" {
		t.Fatalf("a second data: %d %+v", c, e)
	}
	var list struct{ Volumes []sandboxVolumeView }
	if c := sbCall(t, base, bk.Key, "GET", "/sandbox/v1/volumes", nil, &list); c != 200 || len(list.Volumes) != 0 {
		t.Fatalf("bob sees alice's volumes: %d %+v", c, list)
	}
	if c := sbCall(t, base, bk.Key, "POST", "/sandbox/v1/sandboxes", withData, &e); c != 400 || e.Field != "volumes" {
		t.Fatalf("bob uses alice's volume: %d %+v", c, e)
	}

	// A sandbox with it needs a machine that gives volumes.
	checkIn("m-a", false)
	checkIn("m-b", false)
	if c := create(withData, &e); c != 503 || !strings.Contains(e.Error, "volumes") {
		t.Fatalf("no machine gives volumes: %d %+v", c, e)
	}
	checkIn("m-a", true)
	checkIn("m-b", true)
	if c := create(map[string]any{"volumes": []map[string]string{{"name": "data", "path": "/etc"}}}, &e); c != 400 || e.Field != "volumes" {
		t.Fatalf("a system folder: %d %+v", c, e)
	}
	var a sandboxView
	if c := create(withData, &a); c != 201 || len(a.Volumes) != 1 || a.Volumes[0] != (sandboxVolumeRef{"data", "/data"}) {
		t.Fatalf("a sandbox with data: %d %+v", c, a)
	}
	if v := vol("data"); v.State != "in_use" || v.Sandbox != a.ID {
		t.Fatalf("in use: %+v", v)
	}
	if c := create(withData, &e); c != 409 || e.Code != "conflict" || !strings.Contains(e.Error, a.ID) {
		t.Fatalf("a second sandbox with it: %d %+v", c, e)
	}
	if c := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/volumes/data", nil, &e); c != 409 || e.Code != "conflict" {
		t.Fatalf("deleting it in use: %d %+v", c, e)
	}

	// Placed, it is kept where the sandbox runs; its machine makes it.
	s.placeLabs()
	var keeper string
	s.db.QueryRow(`SELECT machine_id FROM lab_sessions WHERE id = ?`, a.ID).Scan(&keeper)
	if keeper != "m-b" { // the one with more room
		t.Fatalf("placed on %q", keeper)
	}
	spec, ok := specOf(keeper, a.ID)
	if !ok || len(spec.Volumes) != 1 || spec.Machines[0].VolumeSlots != proto.LabVolumeSlotsMax {
		t.Fatalf("its spec: %+v", spec)
	}
	if lv := spec.Volumes[0]; !strings.HasPrefix(lv.ID, sandboxVolumeIDPrefix) || lv.Slot != 1 || lv.Path != "/data" || lv.SizeMB != 2048 || !lv.New {
		t.Fatalf("its volume: %+v", lv)
	}
	held, _ := storeHoldings(s.db, aliceAcct.ID)
	if h := held[aliceAcct.ID]; h.volumes != 1 || h.volumeMB != 2048 {
		t.Fatalf("what alice keeps: %+v", h)
	}
	sbReady(t, s, keeper, a.ID)
	if spec, _ := specOf(keeper, a.ID); spec.Volumes[0].New {
		t.Fatal("a volume its sandbox had ready is made afresh again")
	}
	if c := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/sandboxes/"+a.ID, nil, nil); c != 204 {
		t.Fatalf("end: %d", c)
	}
	if v := vol("data"); v.State != "ready" || v.Sandbox != "" || v.LastUsedAt == "" {
		t.Fatalf("after its sandbox: %+v", v)
	}

	// Later sandboxes go only to its machine, and none while it is offline.
	s.db.Exec(`UPDATE machines SET status = 'offline' WHERE id = ?`, keeper)
	if c := create(withData, &e); c != 503 || !strings.Contains(e.Error, "offline") {
		t.Fatalf("its machine offline: %d %+v", c, e)
	}
	if v := vol("data"); !strings.Contains(v.Unavailable, "offline") {
		t.Fatalf("unavailable: %+v", v)
	}
	s.db.Exec(`UPDATE machines SET status = 'online' WHERE id = ?`, keeper)
	s.db.Exec(`UPDATE machines SET mem_mb = 32768 WHERE id = 'm-a'`) // more room elsewhere changes nothing
	var b sandboxView
	if c := create(withData, &b); c != 201 {
		t.Fatalf("again: %d", c)
	}
	s.placeLabs()
	var again string
	s.db.QueryRow(`SELECT machine_id FROM lab_sessions WHERE id = ?`, b.ID).Scan(&again)
	if again != keeper {
		t.Fatalf("the second sandbox went to %q, not where its volume is (%s)", again, keeper)
	}
	s.db.Exec(`UPDATE lab_sessions SET state = 'ended' WHERE id = ?`, b.ID)

	// Two volumes kept on two machines can't go together.
	sbCall(t, base, k.Key, "POST", "/sandbox/v1/volumes", map[string]any{"name": "cache", "size_gb": 1}, nil)
	s.db.Exec(`UPDATE sandbox_volumes SET machine_id = 'm-a', formatted = true WHERE name = 'cache'`)
	both := map[string]any{"volumes": []map[string]string{{"name": "data", "path": "/data"}, {"name": "cache", "path": "/cache"}}}
	if c := create(both, &e); c != 409 || !strings.Contains(e.Error, "different machines") {
		t.Fatalf("volumes on two machines: %d %+v", c, e)
	}

	// Deleted, its machine is told to remove its file.
	var id string
	s.db.QueryRow(`SELECT id FROM sandbox_volumes WHERE name = 'data'`).Scan(&id)
	if c := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/volumes/data", nil, nil); c != 204 {
		t.Fatalf("delete: %d", c)
	}
	if c := sbCall(t, base, k.Key, "GET", "/sandbox/v1/volumes/data", nil, &e); c != 404 {
		t.Fatalf("a deleted volume: %d", c)
	}
	resp, err := s.desired(keeper)
	if err != nil || !slices.Contains(resp.VolumesGone, id) {
		t.Fatalf("its machine isn't told: %v %+v", err, resp.VolumesGone)
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/volumes", map[string]any{"name": "data", "size_gb": 20}, nil); c != 201 {
		t.Fatalf("its name again: %d", c)
	}

	// The limits: 50 GB in all.
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/volumes", map[string]any{"name": "big", "size_gb": 20}, nil); c != 201 {
		t.Fatalf("big: %d", c)
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/volumes", map[string]any{"name": "more", "size_gb": 10}, &e); c != 409 || !strings.Contains(e.Error, "50 GB") {
		t.Fatalf("past 50 GB: %d %+v", c, e)
	}
	// The dashboard sees them too.
	var mine struct{ Volumes []sandboxVolumeView }
	if c := alice.do("GET", "/api/v1/sandbox-volumes", nil, &mine); c != 200 || len(mine.Volumes) != 3 {
		t.Fatalf("the dashboard: %d %+v", c, mine)
	}
	if c := alice.do("DELETE", "/api/v1/sandbox-volumes/big", nil, nil); c != 200 {
		t.Fatalf("delete on the dashboard: %d", c)
	}
}
