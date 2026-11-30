package cp

import (
	"strings"
	"testing"

	"fyp/internal/proto"
)

// Resizing (decision 0038): a bigger size where its machine has room, sent
// to the machine and billed from then; refused where there is none, and for
// sizes that aren't sizes; smaller sizes need no room.
func TestVPSResize(t *testing.T) {
	s, base := newTestServer(t)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop") // offers 2 cores and 2 GB
	m.sync(proto.SyncRequest{})
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	dave := newDesktop(t, base)
	signup(t, dave, "dave@example.com", roleConsumer, "")
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "image": "ubuntu-24.04", "size": "medium"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	s.assignOnce()
	var id string
	s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning}}})

	var v vpsView
	if code := carol.do("POST", "/api/v1/vps/box/resize", map[string]any{"size": "large"}, &v); code != 200 ||
		v.CPUMilli != 1000 || v.MemMB != 1024 || v.Units != 4 || v.Size != "large" {
		t.Fatalf("resize: %d %+v", code, v)
	}
	d, _ := m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning}}})
	if sp, ok := vpsSpecOf(d, "box"); !ok || sp.CPUMilli != 1000 || sp.MemMB != 1024 {
		t.Fatalf("spec: %+v", sp)
	}
	// Billed at the new size from now: its lease ended, a new one runs.
	var leases, openUnits int
	s.db.QueryRow(`SELECT COUNT(*) FROM leases WHERE instance_id = ?`, id).Scan(&leases)
	s.db.QueryRow(`SELECT units FROM leases WHERE instance_id = ? AND end_at = 0`, id).Scan(&openUnits)
	if leases != 2 || openUnits != 4 {
		t.Fatalf("leases: %d, the open one %d units", leases, openUnits)
	}

	var e struct {
		Error string `json:"error"`
	}
	if code := carol.do("POST", "/api/v1/vps/box/resize", map[string]any{"size": "custom", "cpu_milli": 4000, "mem_mb": 1024}, &e); code != 409 ||
		!strings.Contains(e.Error, "bob-laptop has room for 1 core and 1 GB more now") {
		t.Fatalf("no room: %d %q", code, e.Error)
	}
	for _, bad := range []map[string]any{{"size": "huge"}, {"size": "small"}, {"size": "custom", "cpu_milli": 50, "mem_mb": 1024}} {
		if code := carol.do("POST", "/api/v1/vps/box/resize", bad, nil); code != 400 {
			t.Fatalf("%v: %d", bad, code)
		}
	}
	if code := carol.do("POST", "/api/v1/vps/box/resize", map[string]any{"size": "large"}, nil); code != 409 {
		t.Fatalf("the size it has: %d", code)
	}
	if code := dave.do("POST", "/api/v1/vps/box/resize", map[string]any{"size": "medium"}, nil); code != 404 {
		t.Fatalf("someone else's VPS: %d", code)
	}
	// Smaller: no room needed.
	if code := carol.do("POST", "/api/v1/vps/box/resize", map[string]any{"size": "custom", "cpu_milli": 750, "mem_mb": 768}, &v); code != 200 ||
		v.CPUMilli != 750 || v.MemMB != 768 || v.Units != 3 || v.Size != "custom" {
		t.Fatalf("smaller: %d %+v", code, v)
	}
	v, _ = vpsOf(t, carol, "box")
	events := ""
	for _, e := range v.Events {
		events += e.What + "\n"
	}
	if !strings.Contains(events, "resized by carol@example.com from 0.5 cores and 512 MB to 1 core and 1 GB") {
		t.Fatalf("activity:\n%s", events)
	}
}
