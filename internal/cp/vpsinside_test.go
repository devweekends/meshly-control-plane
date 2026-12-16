package cp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Inside a VPS (decision 0037): a setup script and a startup command given
// at create reach its machine; rescue mode does too, and is refused while
// its machine's agent can't do it; what the machine says of the setup script
// shows, and its end goes in the activity once; the metadata a VPS reads
// holds its links and a planned move.
func TestVPSInside(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.VPSLinkURL = "http://{port}-{name}.links.test/" })
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	old := proto.HostReport{MemTotalMB: 8000, MemAvailMB: 6000, FreeCPUMilli: 4000, FreeMemMB: 4000, HWCPUMilli: 8000, HWMemMB: 16000,
		VPSStore: true, VPSRoomMB: 100_000, VPSSystemd: true}
	m.sync(proto.SyncRequest{Host: old})
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	dave := newDesktop(t, base)
	signup(t, dave, "dave@example.com", roleConsumer, "")

	var v vpsView
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "image": "ubuntu-24.04", "size": "medium",
		"setup": "apt-get install -y nginx\r\n", "startup": " nginx -g 'daemon off;' "}, &v); code != 200 ||
		v.Boot.Setup != "apt-get install -y nginx" || v.Boot.Startup != "nginx -g 'daemon off;'" || v.Boot.SetupState != proto.SetupWaiting {
		t.Fatalf("create: %d %+v", code, v.Boot)
	}
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box2", "image": "ubuntu-24.04",
		"setup": strings.Repeat("x", maxSetup+1)}, nil); code != 400 {
		t.Fatalf("a setup script too long: %d", code)
	}
	s.assignOnce()
	var id, machine string
	s.db.QueryRow(`SELECT id, machine_id FROM vps WHERE name = 'box'`).Scan(&id, &machine)
	d, _ := m.sync(proto.SyncRequest{Host: old})
	sp, ok := vpsSpecOf(d, "box")
	if !ok || sp.Setup != "apt-get install -y nginx" || sp.Startup != "nginx -g 'daemon off;'" || sp.Rescue {
		t.Fatalf("spec: %+v", sp)
	}
	var meta vpsMetadata
	if err := json.Unmarshal(sp.Metadata, &meta); err != nil || meta.ID != id || meta.Name != "box" || meta.Size != "medium" ||
		meta.Generation != 1 || meta.MemMB != v.MemMB || meta.Links == nil || len(meta.Links) != 0 || meta.Maintenance != nil {
		t.Fatalf("metadata: %s %v", sp.Metadata, err)
	}
	running := func(host proto.HostReport, r proto.VPSReport) {
		t.Helper()
		r.ID, r.Generation, r.State = id, 1, proto.VPSRunning
		m.sync(proto.SyncRequest{Host: host, VPS: []proto.VPSReport{r}})
	}

	// Rescue mode: refused while its machine's agent can't do it.
	running(old, proto.VPSReport{Boot: proto.BootSystemd})
	var e struct {
		Error string `json:"error"`
	}
	if code := carol.do("POST", "/api/v1/vps/box/rescue", map[string]any{"on": true}, &e); code != 409 || !strings.Contains(e.Error, "older Meshly") {
		t.Fatalf("rescue on an old machine: %d %q", code, e.Error)
	}
	updated := old
	updated.VPSCan = []string{proto.VPSCanRescue, proto.VPSCanSetup, proto.VPSCanMetadata}
	running(updated, proto.VPSReport{Boot: proto.BootSystemd, Setup: proto.SetupRunning})
	if code := carol.do("POST", "/api/v1/vps/box/rescue", map[string]any{"on": true}, &v); code != 200 || !v.Boot.Rescue ||
		!slices.Contains(v.Boot.MachineCan, proto.VPSCanRescue) {
		t.Fatalf("rescue: %d %+v", code, v.Boot)
	}
	if code := carol.do("POST", "/api/v1/vps/box/rescue", map[string]any{"on": true}, nil); code != 409 {
		t.Fatalf("rescue twice: %d", code)
	}
	if code := dave.do("POST", "/api/v1/vps/box/rescue", map[string]any{"on": false}, nil); code != 404 {
		t.Fatalf("someone else's VPS: %d", code)
	}
	if d, _ = m.sync(proto.SyncRequest{Host: updated}); func() bool { sp, _ := vpsSpecOf(d, "box"); return sp.Rescue }() != true {
		t.Fatalf("spec in rescue mode: %+v", d.VPS)
	}
	running(updated, proto.VPSReport{Boot: proto.BootRescue})
	if v, _ = vpsOf(t, carol, "box"); v.Boot.Mode != proto.BootRescue {
		t.Fatalf("its machine said rescue: %+v", v.Boot)
	}
	var out vpsView // a fresh one: false and empty fields are left out of the answer
	if code := carol.do("POST", "/api/v1/vps/box/rescue", map[string]any{"on": false}, &out); code != 200 || out.Boot.Rescue {
		t.Fatalf("out of rescue: %d %+v", code, out.Boot)
	}
	if d, _ = m.sync(proto.SyncRequest{Host: updated}); func() bool { sp, _ := vpsSpecOf(d, "box"); return sp.Rescue }() {
		t.Fatalf("spec out of rescue mode: %+v", d.VPS)
	}
	// Rescue mode switches on a VPS that is off.
	carol.do("POST", "/api/v1/vps/box/power", map[string]any{"action": "stop"}, nil)
	if code := carol.do("POST", "/api/v1/vps/box/rescue", map[string]any{"on": true}, &v); code != 200 || v.Power != proto.VPSOn {
		t.Fatalf("rescue from off: %d %s", code, v.Power)
	}
	carol.do("POST", "/api/v1/vps/box/rescue", map[string]any{"on": false}, nil)

	// The setup script: what its machine says shows, and how it ended goes in
	// its activity once.
	running(updated, proto.VPSReport{Boot: proto.BootSystemd, Setup: proto.SetupFailed, SetupExit: 2})
	running(updated, proto.VPSReport{Boot: proto.BootSystemd, Setup: proto.SetupFailed, SetupExit: 2})
	v, _ = vpsOf(t, carol, "box")
	if v.Boot.SetupState != proto.SetupFailed || v.Boot.SetupExit != 2 {
		t.Fatalf("setup failed: %+v", v.Boot)
	}
	events := ""
	for _, e := range v.Events {
		events += e.What + "\n"
	}
	if n := strings.Count(events, "its setup script failed (exit code 2)"); n != 1 {
		t.Fatalf("told %d times:\n%s", n, events)
	}
	for _, want := range []string{"rescue mode, asked by carol@example.com", "back to its usual start, asked by carol@example.com"} {
		if !strings.Contains(events, want) {
			t.Fatalf("no %q in its activity:\n%s", want, events)
		}
	}
	// Changed: it waits again, and its machine is told.
	if code := carol.do("PUT", "/api/v1/vps/box/settings", map[string]any{"setup": "echo hi"}, &v); code != 200 ||
		v.Boot.Setup != "echo hi" || v.Boot.SetupState != proto.SetupWaiting {
		t.Fatalf("change setup: %d %+v", code, v.Boot)
	}
	if d, _ = m.sync(proto.SyncRequest{Host: updated}); func() string { sp, _ := vpsSpecOf(d, "box"); return sp.Setup }() != "echo hi" {
		t.Fatalf("spec after the change: %+v", d.VPS)
	}
	running(updated, proto.VPSReport{Boot: proto.BootSystemd}) // a report with no word on it changes nothing
	if v, _ = vpsOf(t, carol, "box"); v.Boot.SetupState != proto.SetupWaiting {
		t.Fatalf("a silent report changed its state: %+v", v.Boot)
	}
	if code := dave.do("PUT", "/api/v1/vps/box/settings", map[string]any{"setup": "rm -rf /"}, nil); code != 404 {
		t.Fatalf("someone else set its setup script: %d", code)
	}
	var removed vpsView
	if code := carol.do("PUT", "/api/v1/vps/box/settings", map[string]any{"setup": ""}, &removed); code != 200 ||
		removed.Boot.Setup != "" || removed.Boot.SetupState != "" {
		t.Fatalf("remove setup: %d %+v", code, removed.Boot)
	}

	// Its metadata: a shared port's link, and a planned move.
	if code := carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 8080}, nil); code != 200 {
		t.Fatalf("share: %d", code)
	}
	d, _ = m.sync(proto.SyncRequest{Host: updated})
	sp, _ = vpsSpecOf(d, "box")
	if err := json.Unmarshal(sp.Metadata, &meta); err != nil || len(meta.Links) != 1 || meta.Links[0].URL != "http://8080-box.links.test/" {
		t.Fatalf("metadata with a link: %s %v", sp.Metadata, err)
	}
	s.db.Exec(`UPDATE vps SET move_to = ?, move_asked_at = 1700000000000 WHERE id = ?`, machine, id)
	s.tellMachine(vpsRow{machineID: machine})
	d, _ = m.sync(proto.SyncRequest{Host: updated})
	sp, _ = vpsSpecOf(d, "box")
	meta = vpsMetadata{}
	if err := json.Unmarshal(sp.Metadata, &meta); err != nil || meta.Maintenance == nil ||
		meta.Maintenance.Kind != "planned_move" || meta.Maintenance.At != "2023-11-14T22:13:20Z" {
		t.Fatalf("metadata in a planned move: %s %v", sp.Metadata, err)
	}
}
