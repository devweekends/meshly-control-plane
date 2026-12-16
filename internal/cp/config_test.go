package cp

import (
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

type configReply struct {
	Changed bool   `json:"changed"`
	Rolling bool   `json:"rolling"`
	Build   string `json:"build"`
}

func setConfig(t *testing.T, cl *client, name string, body map[string]any, want int) configReply {
	t.Helper()
	var r configReply
	if code := cl.do("PUT", "/api/v1/deployments/"+name+"/config", body, &r); code != want {
		t.Fatalf("change the variables of %s: %d, want %d", name, code, want)
	}
	return r
}

// configSetup: Alice's image app, its copy serving on one of two machines.
func configSetup(t *testing.T, extra map[string]any) (*Server, *client, []*agentClient, *agentClient, proto.InstanceSpec) {
	t.Helper()
	s, alice, _, ms := redeploySetup(t, 2)
	body := map[string]any{"name": "shop", "image": apiImage, "port": 8080, "env": map[string]string{"GREETING": "hello"}}
	for k, v := range extra {
		body[k] = v
	}
	deploy(t, alice, body)
	s.assignOnce()
	m, sp := placedOn(t, ms...)
	m.sync(running(sp.ID))
	return s, alice, ms, m, sp
}

// A change starts a new copy with the new value; the old one stops only once
// the new one serves. The build doesn't change.
func TestConfigChangeReplacesCopies(t *testing.T) {
	s, alice, ms, oldM, old := configSetup(t, nil)
	if r := setConfig(t, alice, "shop", map[string]any{"env": map[string]string{"GREETING": "hi"}}, 200); !r.Changed || !r.Rolling || r.Build != "" {
		t.Fatalf("%+v", r)
	}
	if code := alice.do("PUT", "/api/v1/deployments/shop/config", map[string]any{"env": map[string]string{"GREETING": "again"}}, nil); code != 409 {
		t.Fatalf("a second change during the first: %d", code)
	}
	s.assignOnce()
	newM := other(oldM, ms)
	nw, ok := specOf(newM)
	if !ok || nw.ID == old.ID || nw.Env["GREETING"] != "hi" {
		t.Fatalf("no new copy with the new value: %+v", nw)
	}
	if _, ok := specOf(oldM); !ok {
		t.Fatal("the old copy stopped before the new one served")
	}
	dep := getDeployment(t, alice, "shop")
	if dep.Rollout == nil || dep.Rollout.Done != 0 || !strings.Contains(dep.Detail, "new variables") {
		t.Fatalf("while applying: %+v", dep)
	}

	newM.sync(running(nw.ID))
	s.assignOnce()
	if sp, ok := specOf(oldM); ok {
		t.Fatalf("the old copy still runs: %+v", sp)
	}
	s.assignOnce()
	dep = getDeployment(t, alice, "shop")
	if dep.Rollout != nil || dep.Status != "serving" || dep.Env["GREETING"] != "hi" || dep.Digest != build("a") {
		t.Fatalf("after the change: %+v", dep)
	}

	// Nothing different: nothing happens.
	if r := setConfig(t, alice, "shop", map[string]any{"env": map[string]string{"GREETING": "hi"}}, 200); r.Changed || r.Rolling {
		t.Fatalf("no change: %+v", r)
	}
}

// A copy that fails with the new values puts everything back, and the copy
// serving the old values never stopped.
func TestConfigChangeRollsBack(t *testing.T) {
	s, alice, ms, oldM, old := configSetup(t, map[string]any{"secrets": []map[string]string{{"name": "DB_PASSWORD", "value": "old-pw"}}})
	setConfig(t, alice, "shop", map[string]any{"env": map[string]string{"GREETING": "broken"},
		"secrets": []map[string]string{{"name": "DB_PASSWORD", "value": "new-pw"}, {"name": "EXTRA", "value": "x"}}}, 200)
	s.assignOnce()
	newM := other(oldM, ms)
	nw, ok := specOf(newM)
	if !ok || nw.Env["DB_PASSWORD"] != "new-pw" || nw.Env["EXTRA"] != "x" {
		t.Fatalf("the new copy: %+v", nw)
	}
	newM.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: nw.ID, State: proto.StateFailed, Error: "bad config"}}})
	s.assignOnce()

	if sp, ok := specOf(oldM); !ok || sp.ID != old.ID {
		t.Fatalf("the old copy did not keep serving: %+v", sp)
	}
	if sp, ok := specOf(newM); ok {
		t.Fatalf("the failed change is still placed: %+v", sp)
	}
	dep := getDeployment(t, alice, "shop")
	if dep.Rollout != nil || dep.Env["GREETING"] != "hello" || len(dep.Secrets) != 1 || !strings.Contains(dep.UpdateErr, "bad config") {
		t.Fatalf("after the failure: %+v", dep)
	}
	// Whatever starts next starts with the old values.
	sp, _ := specOf(oldM)
	if sp.Env["DB_PASSWORD"] != "old-pw" || sp.Env["EXTRA"] != "" {
		t.Fatalf("the old values are not back: %v", sp.Env)
	}
	// And the app can be changed again.
	setConfig(t, alice, "shop", map[string]any{"env": map[string]string{"GREETING": "fixed"}, "secrets": []map[string]string{{"name": "DB_PASSWORD"}}}, 200)
}

func TestConfigSecrets(t *testing.T) {
	s, alice, _, _, _ := configSetup(t, map[string]any{"secrets": []map[string]string{
		{"name": "DB_PASSWORD", "value": "pw"}, {"name": "OPENAI_KEY", "value": "sk-old", "host": "api.openai.com"}}})
	env := map[string]string{"GREETING": "hello"}
	keep := func(extra ...map[string]string) []map[string]string {
		return append([]map[string]string{{"name": "DB_PASSWORD"}, {"name": "OPENAI_KEY", "host": "api.openai.com"}}, extra...)
	}
	sealedOf := func(name string) (v string) {
		s.db.QueryRow(`SELECT value FROM secrets WHERE name = ?`, name).Scan(&v)
		return
	}

	// Sent with no value, a secret keeps the one it has.
	before := sealedOf("DB_PASSWORD")
	if r := setConfig(t, alice, "shop", map[string]any{"env": env, "secrets": keep()}, 200); r.Changed {
		t.Fatalf("nothing changed: %+v", r)
	}
	if sealedOf("DB_PASSWORD") != before {
		t.Fatal("a kept secret changed")
	}

	// A new secret needs a value.
	setConfig(t, alice, "shop", map[string]any{"env": env, "secrets": keep(map[string]string{"name": "NEW_ONE"})}, 400)

	// A key can't be sent somewhere else without being entered again: it
	// can't be read back, so this would hand it to whoever runs that host.
	var e struct {
		Error string `json:"error"`
	}
	if code := alice.do("PUT", "/api/v1/deployments/shop/config", map[string]any{"env": env,
		"secrets": []map[string]string{{"name": "DB_PASSWORD"}, {"name": "OPENAI_KEY", "host": "evil.example.com"}}}, &e); code != 400 || !strings.Contains(e.Error, "enter the key again") {
		t.Fatalf("a key sent elsewhere: %d %q", code, e.Error)
	}
	if code := alice.do("PUT", "/api/v1/deployments/shop/config", map[string]any{"env": env,
		"secrets": []map[string]string{{"name": "DB_PASSWORD"}, {"name": "OPENAI_KEY"}}}, nil); code != 400 {
		t.Fatalf("a key moved into the container: %d", code)
	}

	// A community API key stays here: changing it replaces no copies.
	r := setConfig(t, alice, "shop", map[string]any{"env": env,
		"secrets": []map[string]string{{"name": "DB_PASSWORD"}, {"name": "OPENAI_KEY", "host": "api.openai.com", "value": "sk-new"}}}, 200)
	if !r.Changed || r.Rolling || getDeployment(t, alice, "shop").Rollout != nil {
		t.Fatalf("a key held here: %+v", r)
	}

	// A secret inside the container does.
	r = setConfig(t, alice, "shop", map[string]any{"env": env,
		"secrets": []map[string]string{{"name": "DB_PASSWORD", "value": "pw2"}, {"name": "OPENAI_KEY", "host": "api.openai.com"}}}, 200)
	if !r.Rolling {
		t.Fatalf("a secret the app uses: %+v", r)
	}
}

// Removing a secret and changing a value both reach the new copy; values
// never come back.
func TestConfigRemovesASecret(t *testing.T) {
	s, alice, ms, oldM, _ := configSetup(t, map[string]any{"secrets": []map[string]string{{"name": "DB_PASSWORD", "value": "pw"}}})
	setConfig(t, alice, "shop", map[string]any{"env": map[string]string{}}, 200)
	s.assignOnce()
	nw, ok := specOf(other(oldM, ms))
	if !ok || nw.Env["DB_PASSWORD"] != "" || nw.Env["GREETING"] != "" {
		t.Fatalf("the new copy: %+v", nw)
	}
}

// A value the build bakes in needs a new build of the same commit, and nothing
// about the app changes until that build succeeds.
func TestConfigChangeBuildsFirst(t *testing.T) {
	s, _, alice, gh, b1, m1 := sourceSetup(t)
	deploy(t, alice, map[string]any{"name": "shop", "source": map[string]any{"repo": "https://github.com/alice/shop"},
		"env": map[string]string{"VITE_API": "https://old.example", "LOG_LEVEL": "info"}})
	first := nextBuild(t, s, b1)
	b1.sync(proto.SyncRequest{Builds: []proto.BuildReport{{ID: first.ID, State: proto.BuildDone, Digest: build("a")}}})
	s.assignOnce()
	sp, ok := specOf(m1)
	if !ok {
		t.Fatal("no copy of the first build")
	}
	m1.sync(running(sp.ID))
	gh.push("2") // new code on the branch, which this change must not ship

	// A plain variable needs no build.
	if r := setConfig(t, alice, "shop", map[string]any{"env": map[string]string{"VITE_API": "https://old.example", "LOG_LEVEL": "debug"}}, 200); !r.Rolling || r.Build != "" {
		t.Fatalf("a run-time variable: %+v", r)
	}
	s.assignOnce()
	nw, _ := specOf(m1)
	m1.sync(running(nw.ID))
	s.assignOnce()
	s.assignOnce()
	if dep := getDeployment(t, alice, "shop"); dep.Rollout != nil || dep.Env["LOG_LEVEL"] != "debug" {
		t.Fatalf("after a run-time change: %+v", dep)
	}

	// A built-in one does, of the commit the app runs.
	env := map[string]string{"VITE_API": "https://new.example", "LOG_LEVEL": "debug"}
	r := setConfig(t, alice, "shop", map[string]any{"env": env}, 200)
	if r.Build == "" || r.Rolling {
		t.Fatalf("a built-in variable: %+v", r)
	}
	if code := alice.do("PUT", "/api/v1/deployments/shop/config", map[string]any{"env": map[string]string{}}, nil); code != 409 {
		t.Fatalf("a change while one builds: %d", code)
	}
	if dep := getDeployment(t, alice, "shop"); dep.Env["VITE_API"] != "https://old.example" || dep.Build == nil || !dep.Build.ConfigChange {
		t.Fatalf("before the build is done: %+v", dep)
	}
	b := nextBuild(t, s, b1)
	if b.Commit != strings.Repeat("1", 40) || b.Env["VITE_API"] != "https://new.example" {
		t.Fatalf("the build: commit %s, env %v", b.Commit, b.Env)
	}

	// Even if the build comes out identical, the copies are replaced.
	b1.sync(proto.SyncRequest{Builds: []proto.BuildReport{{ID: b.ID, State: proto.BuildDone, Digest: build("a")}}})
	dep := getDeployment(t, alice, "shop")
	if dep.Env["VITE_API"] != "https://new.example" || dep.Rollout == nil {
		t.Fatalf("after the build: %+v", dep)
	}
	var leftover string
	s.db.QueryRow(`SELECT config FROM builds WHERE id = ?`, b.ID).Scan(&leftover)
	if leftover != "" {
		t.Fatalf("the finished build still holds the change: %s", leftover)
	}
}

func TestConfigBuildFailureChangesNothing(t *testing.T) {
	s, _, alice, _, b1, m1 := sourceSetup(t)
	deploy(t, alice, map[string]any{"name": "shop", "source": map[string]any{"repo": "https://github.com/alice/shop"}, "env": map[string]string{"VITE_API": "old"}})
	first := nextBuild(t, s, b1)
	b1.sync(proto.SyncRequest{Builds: []proto.BuildReport{{ID: first.ID, State: proto.BuildDone, Digest: build("a")}}})
	s.assignOnce()
	sp, _ := specOf(m1)
	m1.sync(running(sp.ID))

	setConfig(t, alice, "shop", map[string]any{"env": map[string]string{"VITE_API": "new"}}, 200)
	b := nextBuild(t, s, b1)
	b1.sync(proto.SyncRequest{Builds: []proto.BuildReport{{ID: b.ID, State: proto.BuildFailed, Error: "out of memory"}}})
	dep := getDeployment(t, alice, "shop")
	if dep.Env["VITE_API"] != "old" || dep.Status != "serving" || !strings.Contains(dep.UpdateErr, "out of memory") {
		t.Fatalf("after a failed build: %+v", dep)
	}
	if again, ok := specOf(m1); !ok || again.ID != sp.ID {
		t.Fatalf("the running copy should be untouched: %+v", again)
	}
}

// The usual reason to edit a variable: the app won't start without it.
func TestConfigFixesAFailedApp(t *testing.T) {
	s, _, alice, _, b1, m1 := sourceSetup(t)
	deploy(t, alice, map[string]any{"name": "shop", "source": map[string]any{"repo": "https://github.com/alice/shop"}})
	first := nextBuild(t, s, b1)
	b1.sync(proto.SyncRequest{Builds: []proto.BuildReport{{ID: first.ID, State: proto.BuildDone, Digest: build("a")}}})
	s.db.Exec(`UPDATE workloads SET state = 'failed' WHERE name = 'shop'`)

	setConfig(t, alice, "shop", map[string]any{"env": map[string]string{"DB_URL": "x"}, "secrets": []map[string]string{}}, 200)
	s.assignOnce()
	sp, ok := specOf(m1)
	if !ok || sp.Env["DB_URL"] != "x" {
		t.Fatalf("the fixed app did not run again: %+v", sp)
	}
}

func TestConfigRefusals(t *testing.T) {
	s, base, alice, _, b1, _ := sourceSetup(t)
	deploy(t, alice, map[string]any{"name": "shop", "source": map[string]any{"repo": "https://github.com/alice/shop"}, "env": map[string]string{"PORT": "8000"}})
	first := nextBuild(t, s, b1)
	b1.sync(proto.SyncRequest{Builds: []proto.BuildReport{{ID: first.ID, State: proto.BuildDone, Digest: build("a")}}})

	bob := newWeb(t, base)
	signup(t, bob, "bob@example.com", roleConsumer, "")
	if code := bob.do("PUT", "/api/v1/deployments/shop/config", map[string]any{"env": map[string]string{}}, nil); code != 404 {
		t.Fatalf("someone else's app: %d", code)
	}
	if code := alice.do("PUT", "/api/v1/deployments/nope/config", map[string]any{"env": map[string]string{}}, nil); code != 404 {
		t.Fatalf("no such app: %d", code)
	}
	setConfig(t, alice, "shop", map[string]any{"env": map[string]string{"PORT": "9000"}}, 400)
	setConfig(t, alice, "shop", map[string]any{"env": map[string]string{}}, 400) // removing it moves the port too
	setConfig(t, alice, "shop", map[string]any{"env": map[string]string{"PORT": "8000", "BAD NAME": "x"}}, 400)
	setConfig(t, alice, "shop", map[string]any{"env": map[string]string{"PORT": "8000", "A": "1"},
		"secrets": []map[string]string{{"name": "A", "value": "2"}}}, 400)
	if dep := getDeployment(t, alice, "shop"); len(dep.Env) != 1 || len(dep.Secrets) != 0 {
		t.Fatalf("a refused change left something behind: %+v", dep)
	}
}
