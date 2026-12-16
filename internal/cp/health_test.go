package cp

import (
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func TestCheckHealth(t *testing.T) {
	def, err := checkHealth(nil)
	if err != nil || def != (proto.HealthCheck{Type: proto.CheckTCP, IntervalS: 10, TimeoutS: 2, Failures: 3, GraceS: 60}) {
		t.Fatalf("default check: %+v %v", def, err)
	}
	hc, err := checkHealth(&proto.HealthCheck{Type: "HTTP", Path: " /healthz "})
	if err != nil || hc.Type != proto.CheckHTTP || hc.Path != "/healthz" || hc.IntervalS != 10 || hc.GraceS != 60 {
		t.Fatalf("http with defaults: %+v %v", hc, err)
	}
	if hc, _ := checkHealth(&proto.HealthCheck{Type: "http"}); hc.Path != "/" {
		t.Fatalf("http without a path checks /: %+v", hc)
	}
	if hc, _ := checkHealth(&proto.HealthCheck{Type: "tcp", Path: "/x"}); hc.Path != "" {
		t.Fatalf("tcp keeps no path: %+v", hc)
	}
	if hc, _ := checkHealth(&proto.HealthCheck{IntervalS: 1}); hc.TimeoutS != 1 {
		t.Fatalf("the default timeout fits in a short interval: %+v", hc)
	}
	for _, bad := range []proto.HealthCheck{
		{Type: "grpc"},
		{Type: "http", Path: "healthz"},
		{Type: "http", Path: "/a b"},
		{Type: "http", Path: "/a\r\nX: y"},
		{IntervalS: -1},
		{IntervalS: 301},
		{IntervalS: 5, TimeoutS: 6},
		{Failures: 11},
		{GraceS: -1},
		{GraceS: 1801},
	} {
		if _, err := checkHealth(&bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	// A saved check that no longer validates (or none) reads as the default.
	if hc := decodeHealth(`{"type":"grpc"}`); hc != def {
		t.Fatalf("bad saved check: %+v", hc)
	}
}

// An app's check reaches its machines; the copy's health shows on the
// dashboard; a copy that keeps failing its checks (the agent restarted it and
// gave up) moves to another machine, and in standby mode its standby takes over.
func TestUnhealthyCopyMoves(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k1, _ := s.createKey("", "", "", 1, time.Hour)
	k2, _ := s.createKey("", "", "", 1, time.Hour)
	a, b := enroll(t, base, k1.Key, "a"), enroll(t, base, k2.Key, "b")
	a.sync(proto.SyncRequest{})
	b.sync(proto.SyncRequest{})

	// A bad check is refused; no check means the default TCP one.
	if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "bad", "image": "docker.io/library/nginx", "port": 80,
		"health": map[string]any{"type": "http", "path": "no-slash"}}, nil); code != 400 {
		t.Fatalf("a bad check: %d, want 400", code)
	}
	var dep deploymentView
	alice.do("POST", "/api/v1/deployments", map[string]any{"name": "plain", "image": "docker.io/library/nginx", "port": 80}, &dep)
	if dep.Health == nil || dep.Health.Type != proto.CheckTCP || dep.Health.Failures != proto.HealthFailures {
		t.Fatalf("default check: %+v", dep.Health)
	}
	alice.do("DELETE", "/api/v1/deployments/plain", nil, nil)

	hc := map[string]any{"type": "http", "path": "/healthz", "interval_s": 5, "failures": 2}
	if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "web", "image": "docker.io/library/nginx", "port": 80, "health": hc}, &dep); code != 200 {
		t.Fatalf("deploy: %d", code)
	}
	s.assignOnce()
	first, other := a, b
	d, _ := a.sync(proto.SyncRequest{})
	sp, ok := findSpec(d, "web")
	if !ok {
		first, other = b, a
		d, _ = b.sync(proto.SyncRequest{})
		sp, ok = findSpec(d, "web")
	}
	want := proto.HealthCheck{Type: proto.CheckHTTP, Path: "/healthz", IntervalS: 5, TimeoutS: 2, Failures: 2, GraceS: 60}
	if !ok || sp.Health == nil || *sp.Health != want {
		t.Fatalf("the machine did not get the app's check: %+v", sp)
	}

	// Running, not yet passing: no tunnel, and the dashboard says what it waits for.
	first.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sp.ID, State: proto.StateRunning, Health: proto.HealthStarting}}})
	alice.do("GET", "/api/v1/deployments/web", nil, &dep)
	if dep.Status != "starting" || !strings.Contains(dep.Detail, "GET /healthz") || dep.Copies[0].Health != proto.HealthStarting {
		t.Fatalf("starting: %s %q %+v", dep.Status, dep.Detail, dep.Copies)
	}
	// Passing: serving.
	first.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sp.ID, State: proto.StateRunning, Tunnel: true, Health: proto.HealthHealthy}}})
	alice.do("GET", "/api/v1/deployments/web", nil, &dep)
	if dep.Status != "serving" || dep.Copies[0].Health != proto.HealthHealthy {
		t.Fatalf("serving: %s %+v", dep.Status, dep.Copies)
	}
	// Restarted once for answering 500: the owner sees why.
	first.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sp.ID, State: proto.StateRunning, Health: proto.HealthStarting,
		HealthError: "GET /healthz: 500", Restarts: 1}}})
	alice.do("GET", "/api/v1/deployments/web", nil, &dep)
	if !strings.Contains(dep.Detail, "GET /healthz: 500") || dep.Copies[0].Restarts != 1 {
		t.Fatalf("restarting: %s %q %+v", dep.Status, dep.Detail, dep.Copies)
	}
	// The agent gave up: the copy failed, and the next one goes to the other machine.
	first.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sp.ID, State: proto.StateFailed, Health: proto.HealthUnhealthy,
		HealthError: "GET /healthz: 500", Restarts: proto.HealthMaxRestarts,
		Error: "unhealthy: GET /healthz: 500 (after 3 restarts)"}}})
	s.assignOnce()
	d, _ = other.sync(proto.SyncRequest{})
	moved, ok := findSpec(d, "web")
	if !ok || moved.ID == sp.ID || moved.Health == nil {
		t.Fatalf("the unhealthy copy did not move: %+v", d.Instances)
	}
	if d, _ := first.sync(proto.SyncRequest{}); len(d.Instances) != 0 {
		t.Fatalf("the failed copy is still wanted where it failed: %+v", d.Instances)
	}
	alice.do("GET", "/api/v1/deployments/web", nil, &dep)
	var failed copyView
	for _, c := range dep.Copies {
		if c.ID == sp.ID {
			failed = c
		}
	}
	if failed.State != proto.StateFailed || failed.Health != proto.HealthUnhealthy || failed.Restarts != proto.HealthMaxRestarts {
		t.Fatalf("the failed copy's record: %+v", failed)
	}
	// The CLI's view carries the check and each copy's health too.
	if v, err := s.workloadView("web"); err != nil || v.Health == nil || v.Health.Path != "/healthz" {
		t.Fatalf("workload view: %+v %v", v.Health, err)
	}
}

// Standby mode: a primary that fails its checks hands over to the warm standby
// (which its own agent checks too) at once, like a lost one.
func TestUnhealthyPrimaryPromotesStandby(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k1, _ := s.createKey("", "", "", 1, time.Hour)
	k2, _ := s.createKey("", "", "", 1, time.Hour)
	a, b := enroll(t, base, k1.Key, "a"), enroll(t, base, k2.Key, "b")
	a.sync(proto.SyncRequest{})
	b.sync(proto.SyncRequest{})
	alice.do("POST", "/api/v1/deployments", map[string]any{"name": "web", "image": "docker.io/library/nginx", "port": 80, "mode": "standby",
		"health": map[string]any{"type": "http", "path": "/healthz"}}, nil)
	s.assignOnce()
	da, _ := a.sync(proto.SyncRequest{})
	db, _ := b.sync(proto.SyncRequest{})
	pa, _ := findSpec(da, "web")
	pb, _ := findSpec(db, "web")
	if pa.Health == nil || pb.Health == nil {
		t.Fatalf("the standby must be checked too: %+v / %+v", pa, pb)
	}
	primary, standby, pID, sID := a, b, pa.ID, pb.ID
	if pa.Role == proto.RoleStandby {
		primary, standby, pID, sID = b, a, pb.ID, pa.ID
	}
	primary.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: pID, State: proto.StateRunning, Tunnel: true, Health: proto.HealthHealthy}}})
	standby.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sID, State: proto.StateRunning, Health: proto.HealthHealthy}}})

	primary.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: pID, State: proto.StateFailed, Health: proto.HealthUnhealthy,
		Restarts: proto.HealthMaxRestarts, Error: "unhealthy: GET /healthz: no answer in time (after 3 restarts)"}}})
	s.assignOnce()
	ds, _ := standby.sync(proto.SyncRequest{})
	if sp, ok := findSpec(ds, "web"); !ok || sp.ID != sID || sp.Role != proto.RolePrimary {
		t.Fatalf("standby not promoted: %+v", ds.Instances)
	}
	fos := s.failoversOf(``)
	if len(fos) != 1 || fos[0].How != "standby promoted" || !strings.Contains(fos[0].Reason, "unhealthy") {
		t.Fatalf("failover record: %+v", fos)
	}
}
