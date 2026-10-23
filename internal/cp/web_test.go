package cp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"fyp/internal/proto"
)

// client is one person: the web app (cookie) or the desktop app (token).
type client struct {
	t       *testing.T
	base    string
	c       *http.Client
	token   string // desktop app: session token sent as Bearer
	desktop bool
}

func newWeb(t *testing.T, base string) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: base, c: &http.Client{Jar: jar}}
}

func newDesktop(t *testing.T, base string) *client {
	return &client{t: t, base: base, c: http.DefaultClient, desktop: true}
}

// do sends in as JSON, decodes the answer into out, and returns the status code.
func (cl *client) do(method, path string, in, out any) int {
	cl.t.Helper()
	body, _ := json.Marshal(in)
	req, _ := http.NewRequest(method, cl.base+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if cl.desktop {
		req.Header.Set(desktopClient, "desktop")
		if cl.token != "" {
			req.Header.Set("Authorization", "Bearer "+cl.token)
		}
	}
	resp, err := cl.c.Do(req)
	if err != nil {
		cl.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

// agentClient is a laptop's agent: it enrolls and syncs.
type agentClient struct {
	t     *testing.T
	base  string
	id    string
	token string
	have  int64
}

func enroll(t *testing.T, base, key, name string) *agentClient {
	t.Helper()
	cl := &client{t: t, base: base, c: http.DefaultClient}
	var er proto.EnrollResponse
	if code := cl.do("POST", "/agent/v1/enroll", proto.EnrollRequest{Key: key, Name: name, CPUMilli: 2000, MemMB: 2048}, &er); code != 200 {
		t.Fatalf("enroll %s: %d", name, code)
	}
	return &agentClient{t: t, base: base, id: er.MachineID, token: er.Token}
}

// sync sends one sync with lots of free room and returns what to run.
func (a *agentClient) sync(req proto.SyncRequest) (proto.SyncResponse, int) {
	a.t.Helper()
	req.HaveVersion = a.have
	if req.Host.MemTotalMB == 0 {
		req.Host = proto.HostReport{MemTotalMB: 8000, MemAvailMB: 6000, FreeCPUMilli: 4000, FreeMemMB: 4000}
	}
	body, _ := json.Marshal(req)
	hr, _ := http.NewRequest("POST", a.base+"/agent/v1/sync", bytes.NewReader(body))
	hr.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out proto.SyncResponse
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode == 200 {
		a.have = out.Version
	}
	return out, resp.StatusCode
}

func report(id, state string) proto.SyncRequest {
	return proto.SyncRequest{Instances: []proto.InstanceReport{{ID: id, State: state}}}
}

func newTestServer(t *testing.T) (*Server, string) {
	dir := t.TempDir()
	s, err := New(Config{DBPath: filepath.Join(dir, "cp.db"), PikoSecret: "test", AdminToken: "admin",
		Hold: time.Millisecond, OfflineAfter: time.Minute, LostAfter: time.Hour, TokenTTL: time.Hour,
		AppURL: "http://{name}.apps.test/"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.Close() })
	return s, ts.URL
}

func TestProviderAndConsumerFlow(t *testing.T) {
	s, base := newTestServer(t)

	// Alice signs up first on the web: she runs this Meshly, so she is its admin.
	alice := newWeb(t, base)
	var r sessionReply
	if code := alice.do("POST", "/api/signup", credentials{Email: "Alice@Example.com", Name: "Alice", Password: "correct horse"}, &r); code != 200 || !r.User.IsAdmin || r.Token != "" {
		t.Fatalf("alice signup: %d %+v", code, r)
	}
	// Bob signs up in the desktop app: no admin, and he gets his token in the reply.
	bob := newDesktop(t, base)
	if code := bob.do("POST", "/api/signup", credentials{Email: "bob@example.com", Name: "Bob", Password: "battery staple"}, &r); code != 200 || r.User.IsAdmin || r.Token == "" {
		t.Fatalf("bob signup: %d %+v", code, r)
	}
	bob.token = r.Token

	// Bob shares his laptop: a one-time key ties it to him.
	var k proto.KeyResponse
	if code := bob.do("POST", "/api/provider/key", nil, &k); code != 200 || k.Key == "" {
		t.Fatalf("provider key: %d", code)
	}
	m1 := enroll(t, base, k.Key, "bobs-laptop")
	cl := &client{t: t, base: base, c: http.DefaultClient}
	if code := cl.do("POST", "/agent/v1/enroll", proto.EnrollRequest{Key: k.Key, Name: "again", CPUMilli: 1, MemMB: 1}, nil); code != 403 {
		t.Fatalf("a one-time key worked twice: %d", code)
	}
	var mine []providerMachine
	if code := bob.do("GET", "/api/provider/machines", nil, &mine); code != 200 || len(mine) != 1 || mine[0].Provider != "bob@example.com" || mine[0].Status != "online" {
		t.Fatalf("bob's laptops: %d %+v", code, mine)
	}

	// The laptop syncs with metrics readings; they land in the metrics store.
	now := nowMS()
	if _, code := m1.sync(proto.SyncRequest{Samples: []proto.Sample{{At: now, Instance: "", CPUPct: 30, MemMB: 3000, MemTotalMB: 8000},
		{At: now, Instance: "*", CPUPct: 5, CPUMilli: 400, MemMB: 200}}}); code != 200 {
		t.Fatalf("sync: %d", code)
	}

	// Alice deploys an app; it is placed on Bob's laptop.
	var app appView
	if code := alice.do("POST", "/api/apps", map[string]any{"name": "shop", "image": "docker.io/traefik/whoami", "port": 80, "size": "small"}, &app); code != 200 || app.URL != "http://shop.apps.test/" {
		t.Fatalf("deploy: %d %+v", code, app)
	}
	if code := alice.do("POST", "/api/apps", map[string]any{"name": "tunnel", "image": "x", "port": 80}, nil); code != 409 {
		t.Fatalf("a reserved name was accepted: %d", code)
	}
	s.assignOnce()
	desired, _ := m1.sync(proto.SyncRequest{})
	if len(desired.Instances) != 1 || desired.Instances[0].Workload != "shop" || desired.Instances[0].Endpoint != "shop" {
		t.Fatalf("desired state: %+v", desired.Instances)
	}
	inst := desired.Instances[0].ID
	m1.sync(report(inst, proto.StateRunning))
	if code := alice.do("GET", "/api/apps/shop", nil, &app); code != 200 || app.Status != "running" || app.Laptop != "bobs-laptop" {
		t.Fatalf("app status: %d %+v", code, app)
	}
	// Only its consumer (and admins) see an app.
	if code := bob.do("GET", "/api/apps/shop", nil, nil); code != 404 {
		t.Fatalf("bob saw alice's app: %d", code)
	}

	// The app's own readings come back as a graph.
	m1.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: inst, State: proto.StateRunning}},
		Samples: []proto.Sample{{At: nowMS(), Instance: inst, CPUPct: 2, CPUMilli: 120, MemMB: 30}}})
	var got struct {
		Usage []point `json:"usage"`
	}
	waitFor(t, "app metrics", func() bool {
		alice.do("GET", "/api/apps/shop/metrics", nil, &got)
		return len(got.Usage) == 1 && got.Usage[0].CPUMilli == 120 && got.Usage[0].MemMB == 30
	})
	var dev struct{ Device, Meshly []point }
	waitFor(t, "laptop metrics", func() bool {
		bob.do("GET", "/api/machines/"+m1.id+"/metrics", nil, &dev)
		return len(dev.Device) == 1 && len(dev.Meshly) == 1 && dev.Meshly[0].CPUMilli == 400
	})
	if code := newDesktopWith(t, base, "").do("GET", "/api/machines/"+m1.id+"/metrics", nil, nil); code != 401 {
		t.Fatalf("metrics without a session: %d", code)
	}

	// A second laptop joins (admin key). An app that cannot start on one laptop
	// is tried on the other; failing on both, it is the app's fault.
	ak, _ := s.createKey("", 1, 1)
	m2 := enroll(t, base, ak.Key, "spare")
	alice.do("POST", "/api/apps", map[string]any{"name": "broken", "image": "docker.io/no/such", "port": 80}, nil)
	s.assignOnce()
	first, second := m1, m2
	d1, _ := m1.sync(proto.SyncRequest{})
	if findSpec(d1, "broken") == "" {
		first, second = m2, m1
	}
	d1, _ = first.sync(proto.SyncRequest{})
	first.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: findSpec(d1, "broken"), State: proto.StateFailed, Error: "image not found"}}})
	alice.do("GET", "/api/apps/broken", nil, &app)
	if app.Status != "retrying" && app.Status != "waiting" {
		t.Fatalf("after one failure: %+v", app)
	}
	s.assignOnce()
	d2, _ := second.sync(proto.SyncRequest{})
	if findSpec(d2, "broken") == "" {
		t.Fatalf("not retried on the other laptop: %+v", d2.Instances)
	}
	second.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: findSpec(d2, "broken"), State: proto.StateFailed, Error: "image not found"}}})
	alice.do("GET", "/api/apps/broken", nil, &app)
	if app.Status != "failed" || app.Detail != "image not found" {
		t.Fatalf("after failing on two laptops: %+v", app)
	}

	// Bob's laptop's runtime breaks: it becomes unhealthy and shop moves to the spare.
	m1.sync(proto.SyncRequest{RuntimeError: "podman: cannot connect"})
	if st := machineStatus(s, m1.id); st != "unhealthy" {
		t.Fatalf("status after a runtime error: %s", st)
	}
	s.assignOnce()
	d2, _ = m2.sync(proto.SyncRequest{})
	if findSpec(d2, "shop") == "" {
		t.Fatalf("shop did not move to the spare laptop: %+v", d2.Instances)
	}
	m1.sync(proto.SyncRequest{})
	if st := machineStatus(s, m1.id); st != "online" {
		t.Fatalf("status after the runtime works again: %s", st)
	}

	// Credits: an hour of a small app (0.25 core) on Bob's laptop.
	s.db.Exec(`UPDATE instances SET started_at = ?, ended_at = ? WHERE id = ?`, now-3_600_000, now, inst)
	var me struct{ Earned, Spent float64 }
	bob.do("GET", "/api/me", nil, &me)
	if me.Earned < 0.24 || me.Earned > 0.26 {
		t.Fatalf("bob earned %.3f credits, want 0.25", me.Earned)
	}
	alice.do("GET", "/api/me", nil, &me)
	if me.Spent < 0.24 {
		t.Fatalf("alice spent %.3f credits, want at least 0.25", me.Spent)
	}

	// Only admins list every laptop and remove one; a removed laptop's token stops working.
	if code := bob.do("GET", "/api/admin/machines", nil, nil); code != 403 {
		t.Fatalf("bob listed every laptop: %d", code)
	}
	var all []providerMachine
	if code := alice.do("GET", "/api/admin/machines", nil, &all); code != 200 || len(all) != 2 {
		t.Fatalf("admin laptops: %d %d", code, len(all))
	}
	if code := alice.do("DELETE", "/api/admin/machines/"+m2.id, nil, nil); code != 200 {
		t.Fatalf("remove laptop: %d", code)
	}
	if _, code := m2.sync(proto.SyncRequest{}); code != 401 {
		t.Fatalf("a removed laptop could still sync: %d", code)
	}
}

func newDesktopWith(t *testing.T, base, token string) *client {
	c := newDesktop(t, base)
	c.token = token
	return c
}

func findSpec(d proto.SyncResponse, workload string) string {
	for _, s := range d.Instances {
		if s.Workload == workload {
			return s.ID
		}
	}
	return ""
}

func machineStatus(s *Server, id string) string {
	var st string
	s.db.QueryRow(`SELECT status FROM machines WHERE id = ?`, id).Scan(&st)
	return st
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 50 {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Pool time counts only time online: going offline closes the stretch.
func TestPoolTime(t *testing.T) {
	s, base := newTestServer(t)
	k, _ := s.createKey("", 1, 1)
	m := enroll(t, base, k.Key, "lap")
	start := nowMS() - 10_000
	s.db.Exec(`UPDATE machines SET online_since = ? WHERE id = ?`, start, m.id)
	tx, _ := s.db.Begin()
	if err := setStatus(tx, m.id, "offline", start+4_000); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	ms, _ := s.machines(` AND m.id = ?`, m.id)
	if got := ms[0].poolTime(nowMS()); got != 4_000 {
		t.Fatalf("pool time %d ms, want 4000", got)
	}
}
