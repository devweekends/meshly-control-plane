package cp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// fakeRegistry answers image checks from tags the test moves: a push.
type fakeRegistry struct {
	mu   sync.Mutex
	tags map[string]string
}

func (f *fakeRegistry) push(image, digest string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tags[image] = digest
}

func (f *fakeRegistry) digestOf(_ context.Context, image string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.tags[image]; ok {
		return d, nil
	}
	return "", errors.New("no such image or tag in the registry")
}

// build is a digest made of one repeated hex digit.
func build(c string) string { return "sha256:" + strings.Repeat(c, 64) }

const apiImage = "docker.io/alice/api:latest"

type redeployReply struct {
	Updated bool   `json:"updated"`
	Rolling bool   `json:"rolling"`
	Digest  string `json:"digest"`
}

// redeploySetup: Alice, n machines that synced once, and a registry where her
// image's tag points at build a.
func redeploySetup(t *testing.T, machines int) (*Server, *client, *fakeRegistry, []*agentClient) {
	t.Helper()
	s, base := newTestServer(t)
	reg := &fakeRegistry{tags: map[string]string{apiImage: build("a")}}
	s.digestOf = reg.digestOf
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var ms []*agentClient
	for i := range machines {
		k, _ := s.createKey("", "", "", 1, time.Hour)
		m := enroll(t, base, k.Key, fmt.Sprintf("m%d", i))
		m.sync(proto.SyncRequest{})
		ms = append(ms, m)
	}
	return s, alice, reg, ms
}

// specOf is what m should run for the app shop, if anything.
func specOf(m *agentClient) (proto.InstanceSpec, bool) {
	d, _ := m.sync(proto.SyncRequest{})
	return findSpec(d, "shop")
}

// placedOn finds the machine that got the app's copy, and the copy.
func placedOn(t *testing.T, ms ...*agentClient) (*agentClient, proto.InstanceSpec) {
	t.Helper()
	for _, m := range ms {
		if sp, ok := specOf(m); ok {
			return m, sp
		}
	}
	t.Fatal("shop was placed nowhere")
	return nil, proto.InstanceSpec{}
}

func other(m *agentClient, ms []*agentClient) *agentClient {
	for _, x := range ms {
		if x != m {
			return x
		}
	}
	return nil
}

func warm(id string) proto.SyncRequest {
	return proto.SyncRequest{Instances: []proto.InstanceReport{{ID: id, State: proto.StateRunning}}}
}

func getDeployment(t *testing.T, cl *client, name string) deploymentView {
	t.Helper()
	var dep deploymentView
	if code := cl.do("GET", "/api/v1/deployments/"+name, nil, &dep); code != 200 {
		t.Fatalf("GET %s: %d", name, code)
	}
	return dep
}

func deploy(t *testing.T, cl *client, body map[string]any) deploymentView {
	t.Helper()
	var dep deploymentView
	if code := cl.do("POST", "/api/v1/deployments", body, &dep); code != 200 {
		t.Fatalf("deploy %v: %d", body["name"], code)
	}
	return dep
}

// Alice pushes a new build and redeploys: a new copy starts beside the old
// one, and the old one stops only once the new one serves. Same address.
func TestRedeployReplacesCopiesWithoutAGap(t *testing.T) {
	s, alice, reg, ms := redeploySetup(t, 2)
	dep := deploy(t, alice, map[string]any{"name": "shop", "image": apiImage, "port": 8080})
	if dep.Digest != build("a") {
		t.Fatalf("the deploy did not pin the tag's build: %q", dep.Digest)
	}
	url := dep.URL
	s.assignOnce()
	oldM, old := placedOn(t, ms...)
	if old.Image != "docker.io/alice/api@"+build("a") {
		t.Fatalf("machines must run the pinned build, not the tag: %s", old.Image)
	}
	oldM.sync(running(old.ID))

	var r redeployReply
	if code := alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, &r); code != 200 || r.Updated {
		t.Fatalf("redeploy with nothing new: %d %+v", code, r)
	}

	reg.push(apiImage, build("b"))
	if code := alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, &r); code != 200 || !r.Updated || !r.Rolling || r.Digest != build("b") {
		t.Fatalf("redeploy after a push: %d %+v", code, r)
	}
	s.assignOnce()
	newM := other(oldM, ms)
	nw, ok := specOf(newM)
	if !ok || nw.Image != "docker.io/alice/api@"+build("b") || nw.Role != proto.RolePrimary {
		t.Fatalf("no new copy beside the old one: %+v", nw)
	}
	if _, ok := specOf(oldM); !ok {
		t.Fatal("the old copy stopped before the new one served")
	}

	// Running, but its app does not answer yet (no tunnel): the old one stays.
	newM.sync(warm(nw.ID))
	s.assignOnce()
	if _, ok := specOf(oldM); !ok {
		t.Fatal("the old copy stopped while the new one was not serving")
	}
	if dep = getDeployment(t, alice, "shop"); dep.Rollout == nil || dep.Rollout.Done != 0 || dep.Rollout.Of != 1 || dep.Status != "serving" {
		t.Fatalf("while updating: %+v", dep)
	}

	// The new copy serves: the old one goes, and the redeploy is done.
	newM.sync(running(nw.ID))
	s.assignOnce()
	if sp, ok := specOf(oldM); ok {
		t.Fatalf("the old copy still runs: %+v", sp)
	}
	dep = getDeployment(t, alice, "shop")
	if dep.Rollout != nil || dep.Status != "serving" || dep.Digest != build("b") || dep.URL != url {
		t.Fatalf("after the redeploy: %+v", dep)
	}
}

// A new build that fails is rolled back: the old copy never stopped, the app
// stays active, and the page says why.
func TestRedeployRollsBackABrokenBuild(t *testing.T) {
	s, alice, reg, ms := redeploySetup(t, 2)
	deploy(t, alice, map[string]any{"name": "shop", "image": apiImage, "port": 8080})
	s.assignOnce()
	oldM, old := placedOn(t, ms...)
	oldM.sync(running(old.ID))

	reg.push(apiImage, build("b"))
	alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, nil)
	s.assignOnce()
	newM := other(oldM, ms)
	nw, _ := specOf(newM)
	newM.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: nw.ID, State: proto.StateFailed, Error: "exec format error"}}})
	s.assignOnce()

	if sp, ok := specOf(oldM); !ok || sp.ID != old.ID {
		t.Fatalf("the old copy did not keep serving: %+v", sp)
	}
	if sp, ok := specOf(newM); ok {
		t.Fatalf("a copy of the broken build is still placed: %+v", sp)
	}
	dep := getDeployment(t, alice, "shop")
	if dep.Digest != build("a") || dep.Rollout != nil || dep.Status != "serving" ||
		!strings.Contains(dep.UpdateErr, "exec format error") || !strings.Contains(dep.Detail, "rolled back") {
		t.Fatalf("after a broken build: %+v", dep)
	}

	// Redeploying the same broken build tries again, on purpose.
	var r redeployReply
	if alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, &r); !r.Updated || !r.Rolling {
		t.Fatalf("a second try: %+v", r)
	}
}

// With no room for one more copy, the old one makes way on the same machine.
func TestRedeployInPlaceWithoutRoom(t *testing.T) {
	s, alice, reg, ms := redeploySetup(t, 1)
	m := ms[0]
	deploy(t, alice, map[string]any{"name": "shop", "image": apiImage, "port": 8080})
	s.assignOnce()
	old, _ := specOf(m)
	m.sync(running(old.ID))

	reg.push(apiImage, build("b"))
	alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, nil)
	s.assignOnce()
	nw, ok := specOf(m)
	if !ok || nw.ID == old.ID || nw.Image != "docker.io/alice/api@"+build("b") {
		t.Fatalf("not replaced in place: %+v", nw)
	}
	m.sync(running(nw.ID))
	s.assignOnce()
	if dep := getDeployment(t, alice, "shop"); dep.Rollout != nil || dep.Status != "serving" {
		t.Fatalf("after an in-place redeploy: %+v", dep)
	}
}

// Standby mode: the standby is replaced first, then promoted beside the old
// primary, which stops once the new one serves; a fresh standby follows.
func TestRedeployStandby(t *testing.T) {
	s, alice, reg, ms := redeploySetup(t, 2)
	deploy(t, alice, map[string]any{"name": "shop", "image": apiImage, "port": 8080, "mode": "standby"})
	s.assignOnce()
	a, b := ms[0], ms[1]
	pa, _ := specOf(a)
	pb, _ := specOf(b)
	prim, stby, pID, sID := a, b, pa.ID, pb.ID
	if pa.Role == proto.RoleStandby {
		prim, stby, pID, sID = b, a, pb.ID, pa.ID
	}
	prim.sync(running(pID))
	stby.sync(warm(sID))

	reg.push(apiImage, build("b"))
	alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, nil)
	s.assignOnce()
	ns, ok := specOf(stby)
	if !ok || ns.ID == sID || ns.Role != proto.RoleStandby || !strings.HasSuffix(ns.Image, build("b")) {
		t.Fatalf("the standby was not replaced first: %+v", ns)
	}
	if sp, _ := specOf(prim); sp.ID != pID {
		t.Fatalf("the primary changed before its successor was ready: %+v", sp)
	}

	stby.sync(warm(ns.ID))
	s.assignOnce()
	if sp, _ := specOf(stby); sp.Role != proto.RolePrimary {
		t.Fatalf("the new standby was not promoted beside the old primary: %+v", sp)
	}
	if sp, ok := specOf(prim); !ok || sp.ID != pID {
		t.Fatal("the old primary stopped before the new one served")
	}

	stby.sync(running(ns.ID))
	s.assignOnce()
	fresh, ok := specOf(prim)
	if !ok || fresh.ID == pID || fresh.Role != proto.RoleStandby || !strings.HasSuffix(fresh.Image, build("b")) {
		t.Fatalf("want the old primary gone and a fresh standby on the new build there: %+v", fresh)
	}
	if dep := getDeployment(t, alice, "shop"); dep.Rollout != nil || dep.Status != "serving" {
		t.Fatalf("after the redeploy: %+v", dep)
	}
}

// A failed app runs again after a redeploy, with a new build or the same.
func TestRedeployRevivesAFailedApp(t *testing.T) {
	s, alice, reg, ms := redeploySetup(t, 2)
	deploy(t, alice, map[string]any{"name": "shop", "image": apiImage, "port": 8080})
	for range 2 { // it fails on both machines: the build is broken
		s.assignOnce()
		m, sp := placedOn(t, ms...)
		m.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sp.ID, State: proto.StateFailed, Error: "boom"}}})
	}
	if dep := getDeployment(t, alice, "shop"); dep.Status != "failed" {
		t.Fatalf("want failed after failing on two machines: %+v", dep)
	}
	reg.push(apiImage, build("c")) // the fix
	var r redeployReply
	if alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, &r); !r.Updated || r.Rolling {
		t.Fatalf("redeploy of a failed app: %+v", r)
	}
	s.assignOnce()
	m, sp := placedOn(t, ms...)
	if !strings.HasSuffix(sp.Image, build("c")) {
		t.Fatalf("the fixed build was not placed: %+v", sp)
	}
	m.sync(running(sp.ID))
	if dep := getDeployment(t, alice, "shop"); dep.Status != "serving" {
		t.Fatalf("after the fix: %+v", dep)
	}
}

// A copy's attempt number counts every copy the app ever had. A failure of a
// long-lived service used to compare that to the limit of three and give up on
// the first failure; now only this build's failures count.
func TestOneFailureDoesNotFailALongLivedService(t *testing.T) {
	s, alice, _, ms := redeploySetup(t, 2)
	deploy(t, alice, map[string]any{"name": "shop", "image": apiImage, "port": 8080})
	s.assignOnce()
	m, sp := placedOn(t, ms...)
	s.db.Exec(`UPDATE instances SET attempt = 7 WHERE id = ?`, sp.ID) // its seventh copy, after failovers
	m.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: sp.ID, State: proto.StateFailed, Error: "bad disk"}}})
	s.assignOnce()
	var state string
	s.db.QueryRow(`SELECT state FROM workloads WHERE name = 'shop'`).Scan(&state)
	if state != "active" {
		t.Fatalf("one failure gave up on the app: %s", state)
	}
	if _, ok := specOf(other(m, ms)); !ok {
		t.Fatal("no new copy on the other machine")
	}
}

func TestRedeployRefusals(t *testing.T) {
	s, alice, reg, _ := redeploySetup(t, 1)
	deploy(t, alice, map[string]any{"name": "shop", "image": apiImage, "port": 8080})
	bob := newWeb(t, alice.base)
	signup(t, bob, "bob@example.com", roleConsumer, "")
	if code := bob.do("POST", "/api/v1/deployments/shop/redeploy", nil, nil); code != 404 {
		t.Fatalf("someone else's app: %d", code)
	}
	reg.mu.Lock()
	delete(reg.tags, apiImage)
	reg.mu.Unlock()
	var e map[string]string
	if code := alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, &e); code != 502 || !strings.Contains(e["error"], "no such image") {
		t.Fatalf("registry error: %d %v", code, e)
	}
	if _, code, err := s.createWorkload(workloadSpec{WorkloadRequest: proto.WorkloadRequest{Name: "batch", Kind: proto.KindJob, Image: apiImage}, CreatedBy: "x"}); err != nil {
		t.Fatalf("job: %d %v", code, err)
	}
	s.db.Exec(`UPDATE workloads SET created_by = (SELECT id FROM users WHERE email = 'alice@example.com') WHERE name = 'batch'`)
	if code := alice.do("POST", "/api/v1/deployments/batch/redeploy", nil, nil); code != 400 {
		t.Fatalf("a job: %d", code)
	}
}
