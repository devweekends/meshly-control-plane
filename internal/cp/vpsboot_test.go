package cp

import (
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// A VPS's CPU and memory, as its machine reports them under its id, show on
// its page, and only to those who may see it.
func TestVPSMetrics(t *testing.T) {
	s, base := newTestServer(t)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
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
	now := time.Now().UnixMilli()
	m.sync(proto.SyncRequest{Samples: []proto.Sample{{At: now - 5000, Instance: id, CPUPct: 3, CPUMilli: 120, MemMB: 300},
		{At: now, Instance: id, CPUPct: 4, CPUMilli: 160, MemMB: 310}}})
	var got struct {
		Usage    []point `json:"usage"`
		CPUMilli int     `json:"cpu_milli"`
		MemMB    int     `json:"mem_mb"`
	}
	for i := 0; i < 100 && len(got.Usage) == 0; i++ { // readings are written in the background
		if code := carol.do("GET", "/api/v1/vps/box/metrics?minutes=30", nil, &got); code != 200 {
			t.Fatalf("metrics: %d", code)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(got.Usage) == 0 || got.Usage[len(got.Usage)-1].MemMB < 300 || got.CPUMilli != 500 || got.MemMB != 512 {
		t.Fatalf("metrics: %+v", got)
	}
	if code := dave.do("GET", "/api/v1/vps/box/metrics", nil, nil); code != 404 {
		t.Fatalf("someone else's VPS's metrics: %d", code)
	}
}

// A VPS's boot (decision 0035): its owner sets the command its machine keeps
// running, which reaches the machine at once; turns systemd on, once, which
// the machine is asked to do; and what the machine says (systemd on, failed
// services, why it boots basic) shows on its page and in its activity.
func TestVPSBoot(t *testing.T) {
	s, base := newTestServer(t)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	host := proto.HostReport{MemTotalMB: 8000, MemAvailMB: 6000, FreeCPUMilli: 4000, FreeMemMB: 4000, HWCPUMilli: 8000, HWMemMB: 16000,
		VPSStore: true, VPSRoomMB: 100_000, VPSSystemd: true}
	m.sync(proto.SyncRequest{Host: host})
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
	running := func(boot string, failed []string, note string) {
		t.Helper()
		m.sync(proto.SyncRequest{Host: host, VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning,
			Boot: boot, FailedUnits: failed, Note: note}}})
	}
	running(proto.BootBasic, nil, "")
	v, _ := vpsOf(t, carol, "box")
	if v.Boot.Mode != proto.BootBasic || !v.Boot.MachineSystemd || v.Boot.Startup != "" || len(v.Boot.FailedUnits) != 0 {
		t.Fatalf("boot: %+v", v.Boot)
	}

	// The startup command: kept trimmed, sent to its machine with the next sync.
	if code := carol.do("PUT", "/api/v1/vps/box/settings", map[string]any{"startup": "  cd /root/app && npm start \r\n"}, &v); code != 200 ||
		v.Boot.Startup != "cd /root/app && npm start" {
		t.Fatalf("set startup: %d %+v", code, v.Boot)
	}
	d, _ := m.sync(proto.SyncRequest{Host: host})
	if sp, ok := vpsSpecOf(d, "box"); !ok || sp.Startup != "cd /root/app && npm start" {
		t.Fatalf("spec: %+v", d.VPS)
	}
	if code := carol.do("PUT", "/api/v1/vps/box/settings", map[string]any{"startup": strings.Repeat("x", maxStartup+1)}, nil); code != 400 {
		t.Fatalf("a startup command too long: %d", code)
	}
	if code := dave.do("PUT", "/api/v1/vps/box/settings", map[string]any{"startup": "rm -rf /"}, nil); code != 404 {
		t.Fatalf("someone else set its startup command: %d", code)
	}

	// Turning systemd on: once per request, sent to its machine.
	if code := carol.do("POST", "/api/v1/vps/box/systemd", nil, &v); code != 200 {
		t.Fatalf("turn on: %d", code)
	}
	if d, _ = m.sync(proto.SyncRequest{Host: host}); func() int64 { sp, _ := vpsSpecOf(d, "box"); return sp.Systemd }() != 1 {
		t.Fatalf("spec after turn on: %+v", d.VPS)
	}
	if code := dave.do("POST", "/api/v1/vps/box/systemd", nil, nil); code != 404 {
		t.Fatalf("someone else turned systemd on: %d", code)
	}
	// While its machine installs it, its page says so (it is stopped meanwhile).
	m.sync(proto.SyncRequest{Host: host, VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSCreating,
		Boot: proto.BootBasic, Doing: proto.DoingSystemd}}})
	if v, _ = vpsOf(t, carol, "box"); !v.Boot.Installing || v.Status != vpsCreating {
		t.Fatalf("installing: %s %+v", v.Status, v.Boot)
	}

	// Its machine says it boots with systemd now, and a service failed.
	running(proto.BootSystemd, []string{"nginx.service"}, "")
	v, _ = vpsOf(t, carol, "box")
	if v.Boot.Mode != proto.BootSystemd || strings.Join(v.Boot.FailedUnits, ",") != "nginx.service" {
		t.Fatalf("boot after: %+v", v.Boot)
	}
	events := ""
	for _, e := range v.Events {
		events += e.What + "\n"
	}
	for _, want := range []string{"startup command set by carol@example.com", "turning systemd on, asked by carol@example.com",
		"it starts with systemd now", "these services failed: nginx.service"} {
		if !strings.Contains(events, want) {
			t.Fatalf("no %q in its activity:\n%s", want, events)
		}
	}
	if code := carol.do("POST", "/api/v1/vps/box/systemd", nil, nil); code != 409 {
		t.Fatalf("turning it on when it is on: %d", code)
	}
	// The same report again adds nothing to its activity.
	running(proto.BootSystemd, []string{"nginx.service"}, "")
	v, _ = vpsOf(t, carol, "box")
	if n := strings.Count(func() string {
		all := ""
		for _, e := range v.Events {
			all += e.What + "\n"
		}
		return all
	}(), "these services failed"); n != 1 {
		t.Fatalf("the same failed service told %d times", n)
	}
	// A note on why it boots basic shows, and clears.
	running(proto.BootBasic, nil, "systemd couldn't be installed (no mirror), so it runs as before.")
	if v, _ = vpsOf(t, carol, "box"); !strings.Contains(v.Boot.Note, "no mirror") || len(v.Boot.FailedUnits) != 0 {
		t.Fatalf("note: %+v", v.Boot)
	}
	running(proto.BootBasic, nil, "")
	if v, _ = vpsOf(t, carol, "box"); v.Boot.Note != "" {
		t.Fatalf("note not cleared: %+v", v.Boot)
	}
	// Removing the startup command.
	var after vpsView
	if code := carol.do("PUT", "/api/v1/vps/box/settings", map[string]any{"startup": ""}, &after); code != 200 || after.Boot.Startup != "" {
		t.Fatalf("remove startup: %d %+v", code, after.Boot)
	}
	if d, _ = m.sync(proto.SyncRequest{Host: host}); func() string { sp, _ := vpsSpecOf(d, "box"); return sp.Startup }() != "" {
		t.Fatalf("spec after removing the startup command: %+v", d.VPS)
	}
}
