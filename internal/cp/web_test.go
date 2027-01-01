package cp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Tests run against PostgreSQL: TEST_DATABASE_URL, or the local test container
// (podman run -p 127.0.0.1:5433:5432 -e POSTGRES_USER=cc -e POSTGRES_PASSWORD=cc
// postgres:16-alpine). Each test gets its own schema, dropped afterwards.
func testDatabaseURL(t *testing.T) string {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = "postgres://cc:cc@127.0.0.1:5433/cc"
	}
	db, err := openPostgres(base)
	if err == nil {
		err = db.Ping()
	}
	if err != nil {
		t.Skipf("no PostgreSQL for tests (%v)", err)
	}
	name := "t_" + strings.ReplaceAll(newID("s"), "-", "_")
	if _, err := db.Exec(`CREATE SCHEMA ` + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec(`DROP SCHEMA ` + name + ` CASCADE`); db.Close() })
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + "search_path=" + name
}

func newTestServerWith(t *testing.T, edit func(*Config)) (*Server, string) {
	cfg := Config{DatabaseURL: testDatabaseURL(t), MetricsPath: t.TempDir() + "/metrics.db", PikoSecret: "test",
		AdminToken: "admin", Hold: time.Millisecond, OfflineAfter: time.Minute, LostAfter: time.Hour,
		FastDownAfter: 15 * time.Second, TokenTTL: time.Hour, AppURL: "http://{name}.apps.test/", PublicURL: "https://cc.test",
		SecretsKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=", VPSPublicIPs: 2}
	if edit != nil {
		edit(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// No registry in tests: apps run their tag unless a test sets a fake one.
	s.digestOf = func(context.Context, string) (string, error) { return "", errors.New("no registry in tests") }
	s.imageInfoOf = func(context.Context, string, string) (imageInfo, error) {
		return imageInfo{}, errors.New("no registry in tests")
	}
	// No Have I Been Pwned in tests: one known password stands for a leaked one.
	s.breached = func(_ context.Context, pw string) bool { return pw == leakedPassword }
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.Close() })
	return s, ts.URL
}

func newTestServer(t *testing.T) (*Server, string) { return newTestServerWith(t, nil) }

// client is one person: the web app (cookie) or the desktop app / CLI (token).
type client struct {
	t      *testing.T
	base   string
	c      *http.Client
	token  string
	native bool              // desktop app or CLI
	header map[string]string // sent with every request, such as X-Real-IP
}

func newWeb(t *testing.T, base string) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: base, c: &http.Client{Jar: jar}}
}

func newDesktop(t *testing.T, base string) *client {
	return &client{t: t, base: base, c: http.DefaultClient, native: true}
}

// do sends in as JSON, decodes the answer into out, and returns the status code.
func (cl *client) do(method, path string, in, out any) int {
	cl.t.Helper()
	body, _ := json.Marshal(in)
	req, _ := http.NewRequest(method, cl.base+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range cl.header {
		req.Header.Set(k, v)
	}
	if cl.native {
		req.Header.Set(clientHeader, "desktop")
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

// signup makes an account; org is "" (community), "create:Name" or
// "invite:URL" (an organization's invite link).
func signup(t *testing.T, cl *client, email, role, org string) account {
	t.Helper()
	var r sessionReply
	if code := cl.do("POST", "/api/v1/auth/signup", signupBody(email, role, org), &r); code != 200 {
		t.Fatalf("signup %s: %d", email, code)
	}
	cl.token = r.Token
	return r.User
}

func signupBody(email, role, org string) map[string]any {
	body := map[string]any{"email": email, "name": strings.Split(email, "@")[0], "password": "long enough", "role": role}
	switch {
	case strings.HasPrefix(org, "create:"):
		body["org"] = map[string]string{"mode": "create", "name": strings.TrimPrefix(org, "create:")}
	case strings.HasPrefix(org, "invite:"):
		_, code, _ := strings.Cut(org, "invite=")
		body["org"] = map[string]string{"mode": "invite", "invite": code}
	}
	return body
}

// orgOf is an organization's admin's view of it: its invite links.
func orgOf(t *testing.T, admin *client) orgDetail {
	t.Helper()
	var d orgDetail
	if code := admin.do("GET", "/api/v1/org", nil, &d); code != 200 || !strings.Contains(d.InviteURL, "/signup?invite=") ||
		!strings.Contains(d.MaintainerURL, "/signup?invite=") || d.MaintainerURL == d.InviteURL {
		t.Fatalf("org: %d %+v", code, d)
	}
	return d
}

// serverKey is the own server key of an organization's admin or server maintainer.
func serverKey(t *testing.T, cl *client) string {
	t.Helper()
	var k serverKeyView
	if code := cl.do("GET", "/api/v1/org/server-key", nil, &k); code != 200 || !strings.HasPrefix(k.ServerKey, "sk_") ||
		!strings.HasSuffix(k.JoinCommand, " --key "+k.ServerKey) {
		t.Fatalf("server key: %d %+v", code, k)
	}
	return k.ServerKey
}

// agentClient is a machine's agent: it enrolls and syncs.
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
	if code := cl.do("POST", "/agent/v1/enroll", proto.EnrollRequest{Key: key, Name: name, CPUMilli: 2000, MemMB: 2048,
		OS: "linux", HWCPUMilli: 8000, HWMemMB: 16000}, &er); code != 200 {
		t.Fatalf("enroll %s: %d", name, code)
	}
	return &agentClient{t: t, base: base, id: er.MachineID, token: er.Token}
}

// sync sends one sync with lots of free room and returns what to run.
func (a *agentClient) sync(req proto.SyncRequest) (proto.SyncResponse, int) {
	a.t.Helper()
	req.HaveVersion = a.have
	if req.Host.MemTotalMB == 0 {
		req.Host = proto.HostReport{MemTotalMB: 8000, MemAvailMB: 6000, FreeCPUMilli: 4000, FreeMemMB: 4000, HWCPUMilli: 8000, HWMemMB: 16000,
			VPSStore: true, VPSRoomMB: 100_000}
	}
	body, _ := json.Marshal(req)
	hr, _ := http.NewRequest("POST", a.base+"/agent/v1/sync", bytes.NewReader(body))
	hr.Header.Set("Authorization", "Bearer "+a.token)
	hr.Header.Set("X-Forwarded-For", "203.0.113."+a.id[len(a.id)-1:])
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

func running(ids ...string) proto.SyncRequest {
	var r proto.SyncRequest
	for _, id := range ids {
		r.Instances = append(r.Instances, proto.InstanceReport{ID: id, State: proto.StateRunning, Tunnel: true})
	}
	return r
}

func findSpec(d proto.SyncResponse, workload string) (proto.InstanceSpec, bool) {
	for _, s := range d.Instances {
		if s.Workload == workload {
			return s, true
		}
	}
	return proto.InstanceSpec{}, false
}

// promise has a provider promise capacity and returns its id and join key.
func promise(t *testing.T, cl *client, name string) (string, string) {
	t.Helper()
	var out struct {
		Capacity capacityView `json:"capacity"`
		Join     joinInfo     `json:"join"`
	}
	if code := cl.do("POST", "/api/v1/capacity", map[string]any{"name": name, "cpu_milli": 2000, "mem_mb": 2048}, &out); code != 200 {
		t.Fatalf("promise %s: %d", name, code)
	}
	if out.Capacity.Status != capPromised || !strings.Contains(out.Join.CLI, "meshly join --server https://cc.test --key ek_") {
		t.Fatalf("promise %s: %+v", name, out)
	}
	return out.Capacity.ID, out.Join.Key
}

func capStatus(t *testing.T, cl *client, id string) capacityView {
	t.Helper()
	var all []capacityView
	cl.do("GET", "/api/v1/capacity?mine=1", nil, &all)
	for _, c := range all {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("capacity %s not listed", id)
	return capacityView{}
}

// The mentor's demo flow: people sign up into the community cloud or an
// organization, providers promise capacity that moves through its statuses,
// and apps run only in their own cloud.
func TestCommunityAndOrgClouds(t *testing.T) {
	s, base := newTestServer(t)

	alice := newWeb(t, base) // first: the platform admin
	if u := signup(t, alice, "Alice@Example.com", roleConsumer, ""); !u.IsAdmin || u.OrgID != "" {
		t.Fatalf("alice: %+v", u)
	}
	bob := newDesktop(t, base)
	if u := signup(t, bob, "bob@example.com", roleProvider, ""); u.IsAdmin || u.Role != roleProvider || bob.token == "" {
		t.Fatalf("bob: %+v", u)
	}
	carol := newDesktop(t, base)
	cu := signup(t, carol, "carol@acme.test", roleProvider, "create:Acme")
	if cu.OrgName != "Acme" || cu.OrgID == "" || cu.OrgRole != orgAdmin {
		t.Fatalf("carol: %+v", cu)
	}
	if code := newWeb(t, base).do("GET", "/api/v1/orgs", nil, nil); code != 401 {
		t.Fatalf("the list of organizations is public: %d", code)
	}
	acme := orgOf(t, carol)
	dave := newWeb(t, base)
	if u := signup(t, dave, "dave@acme.test", roleConsumer, "invite:"+acme.InviteURL); u.OrgID != cu.OrgID || u.OrgRole != orgMember {
		t.Fatalf("dave: %+v", u)
	}
	var me struct {
		Credits credits `json:"credits"`
	}
	if alice.do("GET", "/api/v1/me", nil, &me); me.Credits.Balance != 1000 {
		t.Fatalf("welcome credits: %+v", me.Credits)
	}
	if dave.do("GET", "/api/v1/me", nil, &me); me.Credits.Balance != 0 {
		t.Fatalf("credits in an organization: %+v", me.Credits)
	}

	// Bob's laptop: promised -> provisioned (joined) -> usable (first sync).
	bobCap, bobKey := promise(t, bob, "bobs-laptop")
	m1 := enroll(t, base, bobKey, "bobs-laptop")
	if c := capStatus(t, bob, bobCap); c.Status != capProvisioned || c.MachineID != m1.id {
		t.Fatalf("after joining: %+v", c)
	}
	if code := (&client{t: t, base: base, c: http.DefaultClient}).do("POST", "/agent/v1/enroll",
		proto.EnrollRequest{Key: bobKey, Name: "again", CPUMilli: 1, MemMB: 1}, nil); code != 403 {
		t.Fatalf("a one-time key worked twice: %d", code)
	}
	m1.sync(proto.SyncRequest{})
	if c := capStatus(t, bob, bobCap); c.Status != capUsable || c.AllocMem != 2048 || c.FreeMem != 2048 {
		t.Fatalf("after the first sync: %+v", c)
	}
	// Acme's server joins with the organization's server key.
	if code := carol.do("POST", "/api/v1/capacity", map[string]any{"name": "x", "cpu_milli": 2000, "mem_mb": 2048}, nil); code != 403 {
		t.Fatalf("an organization promised capacity in the portal: %d", code)
	}
	m2 := enroll(t, base, serverKey(t, carol), "acme-server")
	m2.sync(proto.SyncRequest{})
	var acmeCaps []capacityView
	if carol.do("GET", "/api/v1/capacity", nil, &acmeCaps); len(acmeCaps) != 1 || acmeCaps[0].MachineID != m2.id || acmeCaps[0].Status != capUsable {
		t.Fatalf("acme's servers: %+v", acmeCaps)
	}
	carolCap := acmeCaps[0].ID

	// Each consumer sees and uses only their own cloud, whatever ?org= says.
	var pool poolView
	if dave.do("GET", "/api/v1/pool?org=community", nil, &pool); pool.Machines != 1 || pool.MemTotal != 2048 || pool.Fits["large"] != 1 || pool.Fits["small"] != 4 ||
		len(pool.Free) != 1 || pool.Free[0].MemMB != 2048 {
		t.Fatalf("dave's pool: %+v", pool)
	}
	if bob.do("GET", "/api/v1/pool?org="+cu.OrgID, nil, &pool); pool.Machines != 1 {
		t.Fatalf("bob's pool: %+v", pool)
	}
	var bobCaps []capacityView
	if bob.do("GET", "/api/v1/capacity?org="+cu.OrgID, nil, &bobCaps); len(bobCaps) != 1 || bobCaps[0].ID != bobCap {
		t.Fatalf("bob's capacity: %+v", bobCaps)
	}
	var dep deploymentView
	if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "shop", "image": "docker.io/traefik/whoami", "port": 80,
		"size": "small", "env": map[string]string{"MONGO_URI": "mongodb+srv://x"}}, &dep); code != 200 || dep.URL != "http://shop.apps.test/" || dep.Units != 2 {
		t.Fatalf("deploy shop: %d %+v", code, dep)
	}
	if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "bad", "image": "x", "port": 80, "env": map[string]string{"1X": "y"}}, nil); code != 400 {
		t.Fatalf("a bad env name was accepted: %d", code)
	}
	if code := dave.do("POST", "/api/v1/deployments", map[string]any{"name": "intranet", "image": "docker.io/library/nginx", "port": 80}, &dep); code != 200 || dep.OrgName != "Acme" {
		t.Fatalf("deploy intranet: %d %+v", code, dep)
	}
	s.assignOnce()
	d1, _ := m1.sync(proto.SyncRequest{})
	d2, _ := m2.sync(proto.SyncRequest{})
	shop, ok1 := findSpec(d1, "shop")
	intranet, ok2 := findSpec(d2, "intranet")
	if !ok1 || !ok2 || len(d1.Instances) != 1 || len(d2.Instances) != 1 {
		t.Fatalf("placement: community %+v, org %+v", d1.Instances, d2.Instances)
	}
	if shop.Env["MONGO_URI"] != "mongodb+srv://x" || shop.Role != proto.RolePrimary || shop.Endpoint != "shop" {
		t.Fatalf("shop's spec: %+v", shop)
	}
	m1.sync(running(shop.ID))
	m2.sync(running(intranet.ID))
	if c := capStatus(t, bob, bobCap); c.Status != capUsed || c.FreeMem != 2048-512 {
		t.Fatalf("bob's capacity while shop runs: %+v", c)
	}
	if code := alice.do("GET", "/api/v1/deployments/shop", nil, &dep); code != 200 || dep.Status != "serving" || len(dep.Copies) != 1 || dep.Copies[0].Machine != "bobs-laptop" {
		t.Fatalf("shop: %d %+v", code, dep)
	}
	if code := dave.do("GET", "/api/v1/deployments/shop", nil, nil); code != 404 {
		t.Fatalf("dave saw alice's app: %d", code)
	}

	// The admin's overview: both clouds, capacity by status.
	var ov struct {
		Clouds []cloudSummary `json:"clouds"`
	}
	if code := alice.do("GET", "/api/v1/admin/overview", nil, &ov); code != 200 || len(ov.Clouds) != 2 {
		t.Fatalf("overview: %d %+v", code, ov)
	}
	for _, c := range ov.Clouds {
		if c.Capacity[capUsed] != 1 || c.Machines != 1 {
			t.Fatalf("cloud %s: %+v", c.Cloud, c)
		}
	}
	if code := bob.do("GET", "/api/v1/admin/overview", nil, nil); code != 403 {
		t.Fatalf("bob saw the admin overview: %d", code)
	}
	if code := carol.do("GET", "/api/v1/admin/overview?org=all", nil, &ov); code != 200 || len(ov.Clouds) != 1 || ov.Clouds[0].Cloud != "Acme" {
		t.Fatalf("carol's overview: %d %+v", code, ov)
	}
	// The org dropdown: ?org= narrows what an admin sees.
	var caps []capacityView
	alice.do("GET", "/api/v1/capacity?org="+cu.OrgID, nil, &caps)
	if len(caps) != 1 || caps[0].ID != carolCap {
		t.Fatalf("capacity in Acme: %+v", caps)
	}

	// The meter bills a minute: the consumer pays, the provider earns.
	s.db.Exec(`UPDATE leases SET start_at = start_at - 60000, billed_until = billed_until - 60000`)
	if err := s.meterOnce(nowMS()); err != nil {
		t.Fatal(err)
	}
	var cr struct {
		Credits credits `json:"credits"`
	}
	bob.do("GET", "/api/v1/credits", nil, &cr)
	if cr.Credits.Earned < 0.29 || cr.Credits.Earned > 0.32 { // a medium app is 2 units
		t.Fatalf("bob earned %+v", cr.Credits)
	}
	// What the open lease earns and costs an hour, for how long a balance lasts.
	if cr.Credits.EarnPerHour != 18 || cr.Credits.SpendPerHour != 0 {
		t.Fatalf("bob's rates: %+v", cr.Credits)
	}
	alice.do("GET", "/api/v1/credits", nil, &cr)
	if cr.Credits.Spent < 0.29 || cr.Credits.Balance > 999.71 || cr.Credits.SpendPerHour != 18 || cr.Credits.EarnPerHour != 0 {
		t.Fatalf("alice spent %+v", cr.Credits)
	}
	// Inside an organization nobody pays; the usage is still recorded.
	dave.do("GET", "/api/v1/credits", nil, &cr)
	if cr.Credits.Spent != 0 || cr.Credits.Balance != 0 || cr.Credits.SpendPerHour != 0 {
		t.Fatalf("dave paid credits: %+v", cr.Credits)
	}
	var usage []usageView
	if dave.do("GET", "/api/v1/usage", nil, &usage); len(usage) != 1 || usage[0].App != "intranet" || usage[0].Minutes < 0.99 || usage[0].Running != 1 {
		t.Fatalf("dave's usage: %+v", usage)
	}
	var leases []leaseView
	if alice.do("GET", "/api/v1/leases", nil, &leases); len(leases) != 2 {
		t.Fatalf("leases: %+v", leases)
	}

	// An organization's lease ends: its app stops.
	dave.do("POST", "/api/v1/deployments", map[string]any{"name": "report", "image": "docker.io/library/nginx", "port": 80, "lease_minutes": 60}, nil)
	s.db.Exec(`UPDATE workloads SET lease_until = ? WHERE name = 'report'`, nowMS()-1)
	s.livenessOnce()
	if dave.do("GET", "/api/v1/deployments/report", nil, &dep); dep.Status != "expired" {
		t.Fatalf("after its lease: %+v", dep)
	}

	// Withdrawing capacity takes the machine out; its token stops working.
	if code := carol.do("DELETE", "/api/v1/capacity/"+carolCap, nil, nil); code != 200 {
		t.Fatalf("withdraw: %d", code)
	}
	if _, code := m2.sync(proto.SyncRequest{}); code != 401 {
		t.Fatalf("a withdrawn machine could still sync: %d", code)
	}
}

// A standby copy runs warm on another machine and takes over when the
// primary's machine leaves; the failover is recorded with its timings.
func TestStandbyFailover(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k1, _ := s.createKey("", "", "", 1, time.Hour)
	k2, _ := s.createKey("", "", "", 1, time.Hour)
	a, b := enroll(t, base, k1.Key, "a"), enroll(t, base, k2.Key, "b")
	a.sync(proto.SyncRequest{})
	b.sync(proto.SyncRequest{})
	alice.do("POST", "/api/v1/deployments", map[string]any{"name": "web", "image": "docker.io/library/nginx", "port": 80, "mode": "standby"}, nil)
	s.assignOnce()
	da, _ := a.sync(proto.SyncRequest{})
	db, _ := b.sync(proto.SyncRequest{})
	pa, okA := findSpec(da, "web")
	pb, okB := findSpec(db, "web")
	if !okA || !okB || pa.Role == pb.Role {
		t.Fatalf("want a primary and a standby on different machines: %+v / %+v", da.Instances, db.Instances)
	}
	primary, standby := a, b
	pID, sID := pa.ID, pb.ID
	if pa.Role == proto.RoleStandby {
		primary, standby, pID, sID = b, a, pb.ID, pa.ID
	}
	primary.sync(running(pID))
	standby.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sID, State: proto.StateRunning}}})

	// The primary's machine leaves: the standby is promoted at once.
	primary.sync(proto.SyncRequest{Leaving: true})
	s.assignOnce()
	ds, _ := standby.sync(proto.SyncRequest{})
	if sp, ok := findSpec(ds, "web"); !ok || sp.Role != proto.RolePrimary || sp.ID != sID {
		t.Fatalf("standby not promoted: %+v", ds.Instances)
	}
	standby.sync(running(sID)) // its tunnel is up: serving again
	fos := s.failoversOf(``)
	if len(fos) != 1 || fos[0].How != "standby promoted" || fos[0].ServingAt == 0 || fos[0].Seconds < 0 {
		t.Fatalf("failover record: %+v", fos)
	}
	var dep deploymentView
	if alice.do("GET", "/api/v1/deployments/web", nil, &dep); dep.Status != "serving" || len(dep.Failovers) != 1 {
		t.Fatalf("web after failover: %+v", dep)
	}
}

// Piko's status shows a quiet machine's tunnels gone: it is down at once,
// without waiting for LostAfter.
func TestPikoHealthFastDown(t *testing.T) {
	piko := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`)) // no endpoints connected
	}))
	defer piko.Close()
	s, base := newTestServerWith(t, func(c *Config) { c.PikoAdmin = piko.URL })
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "lap")
	m.sync(proto.SyncRequest{})
	alice.do("POST", "/api/v1/deployments", map[string]any{"name": "web", "image": "docker.io/library/nginx", "port": 80}, nil)
	s.assignOnce()
	d, _ := m.sync(proto.SyncRequest{})
	spec, _ := findSpec(d, "web")
	m.sync(running(spec.ID))
	s.livenessOnce()
	if st := machineStatus(s, m.id); st != "online" {
		t.Fatalf("a machine that just synced went %s", st)
	}
	s.db.Exec(`UPDATE machines SET last_seen = ? WHERE id = ?`, nowMS()-20_000, m.id)
	s.livenessOnce()
	if st := machineStatus(s, m.id); st != "offline" {
		t.Fatalf("status with no sync and no tunnel: %s", st)
	}
	var state string
	s.db.QueryRow(`SELECT state FROM instances WHERE id = ?`, spec.ID).Scan(&state)
	if state != proto.StateLost {
		t.Fatalf("its copy is %s, want lost", state)
	}
}

// An offer above what the hardware has is capped.
func TestOfferCappedByHardware(t *testing.T) {
	s, base := newTestServer(t)
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "lap")
	m.sync(proto.SyncRequest{OfferCPUMilli: 64_000, OfferMemMB: 1 << 20})
	ms, _ := s.machines(` AND m.id = ?`, m.id)
	if ms[0].CPUMilli != 7200 || ms[0].MemMB != 16000-1600 {
		t.Fatalf("offer %d mCPU / %d MB, want 7200 / 14400", ms[0].CPUMilli, ms[0].MemMB)
	}
}

// An organization: server maintainers and members come in through their
// invite links; the admin and each maintainer join servers with their own
// key; the admin runs it all, a maintainer sees their servers, everyone
// deploys, and nobody outside sees any of it.
func TestOrganization(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base) // the platform admin
	signup(t, alice, "alice@example.com", roleConsumer, "")
	carol := newWeb(t, base)
	signup(t, carol, "carol@lab.test", roleConsumer, "create:Lab")
	lab := orgOf(t, carol)

	// People: only through the invite links, each in its role.
	for url, role := range map[string]string{lab.InviteURL: orgMember, lab.MaintainerURL: orgMaintainer} {
		var inv map[string]string
		if code := newWeb(t, base).do("GET", "/api/v1/invites/"+strings.SplitN(url, "invite=", 2)[1], nil, &inv); code != 200 ||
			inv["org_name"] != "Lab" || inv["org_role"] != role {
			t.Fatalf("invite lookup: %d %v", code, inv)
		}
	}
	for _, org := range []map[string]string{{"mode": "invite", "invite": "nope"}, {"mode": "join", "id": lab.ID}} {
		body := signupBody("mallory@x.test", roleConsumer, "")
		body["org"] = org
		if code := newWeb(t, base).do("POST", "/api/v1/auth/signup", body, nil); code != 400 {
			t.Fatalf("signed up with %v: %d", org, code)
		}
	}
	erin := newWeb(t, base)
	if u := signup(t, erin, "erin@lab.test", roleProvider, "invite:"+lab.InviteURL); u.OrgRole != orgMember || u.Role != roleConsumer {
		t.Fatalf("erin: %+v", u)
	}
	for _, p := range []string{"/api/v1/org", "/api/v1/org/members", "/api/v1/admin/overview", "/api/v1/org/server-key"} {
		if code := erin.do("GET", p, nil, nil); code != 403 {
			t.Fatalf("a member opened %s: %d", p, code)
		}
	}
	ahmed := newWeb(t, base) // looks after a lab's servers
	if u := signup(t, ahmed, "ahmed@lab.test", roleConsumer, "invite:"+lab.MaintainerURL); u.OrgID != lab.ID || u.OrgRole != orgMaintainer {
		t.Fatalf("ahmed: %+v", u)
	}
	for _, p := range []string{"/api/v1/org", "/api/v1/org/members", "/api/v1/admin/overview"} {
		if code := ahmed.do("GET", p, nil, nil); code != 403 {
			t.Fatalf("a maintainer opened %s: %d", p, code)
		}
	}

	// Servers: the admin's own, and the maintainer's, each with their own key.
	carolKey, ahmedKey := serverKey(t, carol), serverKey(t, ahmed)
	if carolKey == ahmedKey || serverKey(t, ahmed) != ahmedKey {
		t.Fatalf("server keys: carol %s, ahmed %s", carolKey, ahmedKey)
	}
	s1 := enroll(t, base, carolKey, "lab-1")
	s2, s3 := enroll(t, base, ahmedKey, "lab-2"), enroll(t, base, ahmedKey, "lab-3")
	for _, m := range []*agentClient{s1, s2, s3} {
		m.sync(proto.SyncRequest{})
	}
	var servers []capacityView
	if carol.do("GET", "/api/v1/capacity", nil, &servers); len(servers) != 3 || servers[0].OrgID != lab.ID || servers[0].Provider != "carol@lab.test" {
		t.Fatalf("lab's servers: %+v", servers)
	}
	if carol.do("GET", "/api/v1/capacity?mine=1", nil, &servers); len(servers) != 1 || servers[0].MachineID != s1.id {
		t.Fatalf("carol's own servers: %+v", servers)
	}
	carolCap := servers[0].ID
	if ahmed.do("GET", "/api/v1/capacity", nil, &servers); len(servers) != 2 || servers[0].Provider != "ahmed@lab.test" || servers[0].ProviderName != "ahmed" {
		t.Fatalf("ahmed's servers: %+v", servers)
	}
	if code := ahmed.do("GET", "/api/v1/machines/"+s2.id+"/metrics", nil, nil); code != 200 {
		t.Fatalf("ahmed's own server's graphs: %d", code)
	}
	if code := ahmed.do("GET", "/api/v1/machines/"+s1.id+"/metrics", nil, nil); code != 404 {
		t.Fatalf("ahmed read carol's server: %d", code)
	}
	if code := ahmed.do("DELETE", "/api/v1/capacity/"+carolCap, nil, nil); code != 404 {
		t.Fatalf("ahmed removed carol's server: %d", code)
	}
	var people []memberView
	if carol.do("GET", "/api/v1/org/members", nil, &people); len(people) != 3 || people[2].Email != "ahmed@lab.test" || people[2].Servers != 2 {
		t.Fatalf("lab's people: %+v", people)
	}
	// The admin sees each person's own key (a consumer has none), and can replace one.
	if people[0].ServerKey != carolKey || people[1].ServerKey != "" || people[2].ServerKey != ahmedKey ||
		!strings.HasSuffix(people[2].JoinCommand, " --key "+ahmedKey) {
		t.Fatalf("keys in lab's people: %+v", people)
	}
	var replaced serverKeyView
	if code := carol.do("POST", "/api/v1/org/members/"+people[2].ID+"/server-key", nil, &replaced); code != 200 || replaced.ServerKey == ahmedKey {
		t.Fatalf("carol replaced ahmed's key: %d %+v", code, replaced)
	}
	if serverKey(t, ahmed) != replaced.ServerKey {
		t.Fatal("ahmed does not see the key carol gave him")
	}
	ahmedKey = replaced.ServerKey
	if code := carol.do("POST", "/api/v1/org/members/"+people[1].ID+"/server-key", nil, nil); code != 404 {
		t.Fatalf("a consumer got a server key: %d", code)
	}
	if code := ahmed.do("POST", "/api/v1/org/members/"+people[2].ID+"/server-key", nil, nil); code != 403 {
		t.Fatalf("a maintainer used the admin's key replacement: %d", code)
	}

	// A key works for any number of servers, until its person replaces it.
	var fresh serverKeyView
	if code := ahmed.do("POST", "/api/v1/org/server-key", nil, &fresh); code != 200 || fresh.ServerKey == ahmedKey {
		t.Fatalf("new server key: %d %+v", code, fresh)
	}
	if code := (&client{t: t, base: base, c: http.DefaultClient}).do("POST", "/agent/v1/enroll",
		proto.EnrollRequest{Key: ahmedKey, Name: "late", CPUMilli: 1000, MemMB: 1024}, nil); code != 403 {
		t.Fatalf("the replaced server key still works: %d", code)
	}
	if _, code := s2.sync(proto.SyncRequest{}); code != 200 {
		t.Fatalf("a server that joined before stopped syncing: %d", code)
	}
	if serverKey(t, carol) != carolKey {
		t.Fatal("ahmed's new key replaced carol's")
	}
	var links orgDetail
	if carol.do("POST", "/api/v1/org/invite", nil, &links); links.InviteURL == lab.InviteURL || links.MaintainerURL != lab.MaintainerURL {
		t.Fatalf("the invite link did not change alone: %+v", links)
	}
	if carol.do("POST", "/api/v1/org/maintainer-invite", nil, &links); links.MaintainerURL == lab.MaintainerURL {
		t.Fatal("the maintainer link did not change")
	}
	for _, url := range []string{lab.InviteURL, lab.MaintainerURL} {
		if code := newWeb(t, base).do("POST", "/api/v1/auth/signup", signupBody("late@lab.test", roleConsumer, "invite:"+url), nil); code != 400 {
			t.Fatalf("a replaced invite link still works: %d", code)
		}
	}

	// A member deploys onto the servers; the admin sees it; nobody pays.
	var dep deploymentView
	if code := erin.do("POST", "/api/v1/deployments", map[string]any{"name": "lab-api", "image": "docker.io/library/nginx", "port": 80}, &dep); code != 200 || dep.OrgID != lab.ID {
		t.Fatalf("erin's deploy: %d %+v", code, dep)
	}
	s.assignOnce()
	var spec proto.InstanceSpec
	var host *agentClient
	for _, m := range []*agentClient{s1, s2, s3} {
		if d, _ := m.sync(proto.SyncRequest{}); len(d.Instances) == 1 {
			spec, host = d.Instances[0], m
		}
	}
	if host == nil {
		t.Fatal("lab-api was not placed on a lab server")
	}
	host.sync(running(spec.ID))
	var all []deploymentView
	if carol.do("GET", "/api/v1/deployments?all=1", nil, &all); len(all) != 1 || all[0].Owner != "erin@lab.test" {
		t.Fatalf("carol's view of the apps: %+v", all)
	}
	s.db.Exec(`UPDATE leases SET start_at = start_at - 60000, billed_until = billed_until - 60000`)
	s.meterOnce(nowMS())
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM credit_ledger WHERE lease_id != ''`).Scan(&n)
	var usage []usageView
	if carol.do("GET", "/api/v1/usage", nil, &usage); n != 0 || len(usage) != 1 || usage[0].Owner != "erin@lab.test" || usage[0].CoreHours <= 0 {
		t.Fatalf("billing in an organization: %d ledger rows, usage %+v", n, usage)
	}

	// Another organization sees none of it, even asking with ?org=.
	zed := newWeb(t, base)
	signup(t, zed, "zed@other.test", roleConsumer, "create:Other")
	var caps []capacityView
	if zed.do("GET", "/api/v1/capacity?org="+lab.ID, nil, &caps); len(caps) != 0 {
		t.Fatalf("zed saw lab's servers: %+v", caps)
	}
	if code := zed.do("GET", "/api/v1/deployments/lab-api", nil, nil); code != 404 {
		t.Fatalf("zed saw erin's app: %d", code)
	}
	if code := zed.do("DELETE", "/api/v1/admin/machines/"+s1.id, nil, nil); code != 404 {
		t.Fatalf("zed removed a lab server: %d", code)
	}
	if code := zed.do("GET", "/api/v1/org?org="+lab.ID, nil, &links); code != 200 || links.ID == lab.ID {
		t.Fatalf("zed read lab's links: %d %+v", code, links)
	}
	if code := zed.do("POST", "/agent/v1/enroll", proto.EnrollRequest{Key: carolKey, Name: "x", CPUMilli: 1000, MemMB: 1024}, &struct{}{}); code != 200 {
		t.Fatalf("enroll with carol's key: %d", code)
	}
	if zed.do("GET", "/api/v1/capacity", nil, &caps); len(caps) != 0 {
		t.Fatalf("a server joined with carol's key went to zed's organization: %+v", caps)
	}
	// The platform admin can look at Lab.
	if code := alice.do("GET", "/api/v1/org?org="+lab.ID, nil, &links); code != 200 || links.ID != lab.ID {
		t.Fatalf("the platform admin's view of lab: %d %+v", code, links)
	}

	// Members: an organization keeps an admin; removing a member stops their apps.
	cu, eu := account{}, account{}
	carol.do("GET", "/api/v1/me", nil, &struct{ User *account }{&cu})
	erin.do("GET", "/api/v1/me", nil, &struct{ User *account }{&eu})
	if code := carol.do("PUT", "/api/v1/org/members/"+cu.ID, map[string]string{"org_role": orgMember}, nil); code != 409 {
		t.Fatalf("the only admin stepped down: %d", code)
	}
	if code := carol.do("DELETE", "/api/v1/org/members/"+eu.ID, nil, nil); code != 200 {
		t.Fatalf("remove erin: %d", code)
	}
	if code := erin.do("GET", "/api/v1/me", nil, nil); code != 401 {
		t.Fatalf("a removed member is still signed in: %d", code)
	}
	if carol.do("GET", "/api/v1/deployments?all=1", nil, &all); len(all) != 0 {
		t.Fatalf("a removed member's apps still run: %+v", all)
	}

	// A maintainer made a member brings no more servers; removing one takes
	// their servers out of the pool.
	au := account{}
	ahmed.do("GET", "/api/v1/me", nil, &struct{ User *account }{&au})
	if code := carol.do("PUT", "/api/v1/org/members/"+au.ID, map[string]string{"org_role": orgMember}, nil); code != 200 {
		t.Fatalf("ahmed made a member: %d", code)
	}
	if code := ahmed.do("GET", "/api/v1/org/server-key", nil, nil); code != 403 {
		t.Fatalf("a member opened their server key: %d", code)
	}
	if code := ahmed.do("POST", "/agent/v1/enroll", proto.EnrollRequest{Key: fresh.ServerKey, Name: "x", CPUMilli: 1000, MemMB: 1024}, nil); code != 403 {
		t.Fatalf("a member's old key still works: %d", code)
	}
	carol.do("PUT", "/api/v1/org/members/"+au.ID, map[string]string{"org_role": orgMaintainer}, nil)
	if k := serverKey(t, ahmed); k == fresh.ServerKey {
		t.Fatal("a maintainer again got their old key back")
	}
	var gone map[string]int
	if code := carol.do("DELETE", "/api/v1/org/members/"+au.ID, nil, &gone); code != 200 || gone["servers_removed"] != 2 {
		t.Fatalf("remove ahmed: %d %v", code, gone)
	}
	if carol.do("GET", "/api/v1/capacity", nil, &servers); len(servers) != 2 || servers[0].MachineID != s1.id {
		t.Fatalf("lab's servers after ahmed left: %+v", servers)
	}
	if _, code := s2.sync(proto.SyncRequest{}); code == 200 {
		t.Fatal("a removed maintainer's server still syncs")
	}
}

// A custom size is billed for the units it covers (here memory: 700 MB is 3),
// and it must stay within the bounds.
func TestCustomSize(t *testing.T) {
	_, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var dep deploymentView
	if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "big", "image": "docker.io/traefik/whoami", "port": 80,
		"size": "custom", "cpu_milli": 300, "mem_mb": 700}, &dep); code != 200 || dep.Size != "custom" || dep.CPUMilli != 300 || dep.MemMB != 700 || dep.Units != 3 {
		t.Fatalf("custom size: %d %+v", code, dep)
	}
	for _, bad := range []map[string]any{{"cpu_milli": 50, "mem_mb": 700}, {"cpu_milli": 300, "mem_mb": 100_000}, {"cpu_milli": 0, "mem_mb": 0}} {
		bad["name"], bad["image"], bad["port"], bad["size"] = "bad", "docker.io/traefik/whoami", 80, "custom"
		if code := alice.do("POST", "/api/v1/deployments", bad, nil); code != 400 {
			t.Fatalf("custom size %v was accepted: %d", bad, code)
		}
	}
	if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "huge", "image": "docker.io/traefik/whoami", "port": 80, "size": "xl"}, nil); code != 400 {
		t.Fatalf("an unknown size was accepted: %d", code)
	}
}

func machineStatus(s *Server, id string) string {
	var st string
	s.db.QueryRow(`SELECT status FROM machines WHERE id = ?`, id).Scan(&st)
	return st
}

// Pool time counts only time online: going offline closes the stretch.
func TestPoolTime(t *testing.T) {
	s, base := newTestServer(t)
	k, _ := s.createKey("", "", "", 1, time.Hour)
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

func TestRebind(t *testing.T) {
	got := rebind(`SELECT a FROM t WHERE x = ? AND y = '?' AND z = ?`)
	if got != `SELECT a FROM t WHERE x = $1 AND y = '?' AND z = $2` {
		t.Fatal(got)
	}
}

var _ = sql.ErrNoRows
