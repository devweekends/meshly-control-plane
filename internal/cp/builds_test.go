package cp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func setRole(cl *client, m *agentClient, role string) int {
	return cl.do("PUT", "/api/v1/admin/machines/"+m.id+"/role", map[string]string{"role": role}, nil)
}

// Builders run no apps: placement skips them, a machine that becomes one hands
// its copies on, and only the platform admin decides which machines they are.
func TestBuilderRole(t *testing.T) {
	s, base := newTestServer(t)
	root := newWeb(t, base)
	signup(t, root, "root@example.com", roleConsumer, "") // the first account: platform admin
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var ms []*agentClient
	for _, name := range []string{"m1", "m2"} {
		k, _ := s.createKey("", "", "", 1, time.Hour)
		m := enroll(t, base, k.Key, name)
		m.sync(proto.SyncRequest{})
		ms = append(ms, m)
	}
	m1, m2 := ms[0], ms[1]
	if code := setRole(alice, m1, machineBuilder); code != 403 {
		t.Fatalf("a consumer made a builder: %d", code)
	}
	if code := setRole(root, m1, "chef"); code != 400 {
		t.Fatalf("an unknown role: %d", code)
	}
	if code := setRole(root, m1, machineBuilder); code != 200 {
		t.Fatalf("make m1 a builder: %d", code)
	}
	var pool poolView
	alice.do("GET", "/api/v1/pool", nil, &pool)
	if pool.Machines != 1 {
		t.Fatalf("the pool counts the builder: %d machines", pool.Machines)
	}

	deploy(t, alice, map[string]any{"name": "shop", "image": "docker.io/alice/shop", "port": 8080})
	s.assignOnce()
	if _, ok := specOf(m1); ok {
		t.Fatal("an app was placed on the builder")
	}
	sp, ok := specOf(m2)
	if !ok {
		t.Fatal("shop was not placed on m2")
	}
	m2.sync(running(sp.ID))

	// m2 becomes a builder too: its copy goes, and with no machine left for
	// apps, shop has none.
	if code := setRole(root, m2, machineBuilder); code != 200 {
		t.Fatalf("make m2 a builder: %d", code)
	}
	s.assignOnce()
	if _, ok := specOf(m2); ok {
		t.Fatal("a builder kept an app's copy")
	}
	var state string
	s.db.QueryRow(`SELECT state FROM instances WHERE id = ?`, sp.ID).Scan(&state)
	if state != proto.StateEvicted {
		t.Fatalf("the copy on the new builder is %q, want evicted", state)
	}
	var live int
	s.db.QueryRow(`SELECT COUNT(*) FROM instances WHERE workload_id = (SELECT id FROM workloads WHERE name = 'shop') AND state IN ` + active).Scan(&live)
	if live != 0 {
		t.Fatalf("shop has %d copies with only builders online", live)
	}

	// m1 runs apps again, and shop comes back on it.
	if code := setRole(root, m1, ""); code != 200 {
		t.Fatalf("make m1 an ordinary machine: %d", code)
	}
	s.assignOnce()
	if _, ok := specOf(m1); !ok {
		t.Fatal("shop did not come back on m1")
	}
}

// A builder added in Admin > Builders is one from the moment it joins with its
// key, and again when it joins with a new one. It is nobody's shared capacity,
// and its list shows what it builds and has built.
func TestAddBuilder(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(upstream.Close)
	s, base := newTestServerWith(t, func(c *Config) { c.RegistryURL, c.RegistryHost = upstream.URL, "registry.test" })
	gh := &fakeGitHub{}
	gh.push("1")
	s.commitOf = gh.commitOf
	root := newWeb(t, base)
	signup(t, root, "root@example.com", roleConsumer, "")
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")

	if code := alice.do("POST", "/api/v1/admin/builders", map[string]string{"name": "b1"}, nil); code != 403 {
		t.Fatalf("a consumer added a builder: %d", code)
	}
	if code := root.do("POST", "/api/v1/admin/builders", map[string]string{"name": " "}, nil); code != 400 {
		t.Fatalf("a builder without a name: %d", code)
	}
	var added struct {
		Builder builderView `json:"builder"`
		Join    joinInfo    `json:"join"`
	}
	if code := root.do("POST", "/api/v1/admin/builders", map[string]string{"name": "b1"}, &added); code != 200 {
		t.Fatalf("add a builder: %d", code)
	}
	if added.Builder.Status != capPromised || added.Builder.Role != machineBuilder || !strings.Contains(added.Join.CLI, "meshly join --builder --server ") {
		t.Fatalf("a new builder: %+v, %q", added.Builder, added.Join.CLI)
	}
	roleOf := func(m *agentClient) (role string) {
		s.db.QueryRow(`SELECT role FROM machines WHERE id = ?`, m.id).Scan(&role)
		return
	}
	b1 := enroll(t, base, added.Join.Key, "b1")
	if r := roleOf(b1); r != machineBuilder {
		t.Fatalf("the machine that joined with a builder's key: role %q", r)
	}
	b1.sync(proto.SyncRequest{})
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m1 := enroll(t, base, k.Key, "m1")
	m1.sync(proto.SyncRequest{})

	deploy(t, alice, map[string]any{"name": "shop", "source": map[string]any{"repo": "https://github.com/alice/shop"}})
	sp := nextBuild(t, s, b1)
	var list []builderView
	root.do("GET", "/api/v1/admin/builders", nil, &list)
	if len(list) != 1 || list[0].MachineID != b1.id || list[0].Building == nil || list[0].Building.App != "shop" || list[0].Building.ID != sp.ID {
		t.Fatalf("the builders while b1 builds: %+v", list)
	}
	report(b1, proto.BuildReport{ID: sp.ID, State: proto.BuildDone, Digest: build("a"), SizeMB: 154})
	s.assignOnce()
	if _, ok := specOf(b1); ok {
		t.Fatal("an app was placed on the builder")
	}
	if _, ok := specOf(m1); !ok {
		t.Fatal("shop was not placed on m1")
	}
	var after []builderView
	root.do("GET", "/api/v1/admin/builders", nil, &after)
	if len(after) != 1 || after[0].Building != nil || after[0].Built != 1 || after[0].LastEnd == 0 {
		t.Fatalf("the builders after the build: %+v", after)
	}

	// Not the admin's shared capacity, and not in the overview's.
	var mine []capacityView
	root.do("GET", "/api/v1/capacity?mine=1", nil, &mine)
	if len(mine) != 0 {
		t.Fatalf("the admin's own machines list the builder: %+v", mine)
	}
	var ov struct {
		Clouds []cloudSummary `json:"clouds"`
	}
	root.do("GET", "/api/v1/admin/overview", nil, &ov)
	if len(ov.Clouds) == 0 || ov.Clouds[0].Machines != 1 {
		t.Fatalf("the overview counts the builder: %+v", ov.Clouds)
	}

	// Joining again with a new key: still a builder.
	var j joinInfo
	if code := root.do("POST", "/api/v1/capacity/"+added.Builder.ID+"/key", nil, &j); code != 200 || !strings.Contains(j.CLI, "--builder") {
		t.Fatalf("a new key for the builder: %d %q", code, j.CLI)
	}
	if r := roleOf(enroll(t, base, j.Key, "b1")); r != machineBuilder {
		t.Fatalf("the builder joined again as role %q", r)
	}
}

// fakeGitHub answers commit checks for alice/shop with the newest of commits.
type fakeGitHub struct {
	mu      sync.Mutex
	commits []string
}

func (g *fakeGitHub) push(c string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.commits = append(g.commits, strings.Repeat(c, 40))
}

func (g *fakeGitHub) commitOf(_ context.Context, owner, repo, ref string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if owner != "alice" || repo != "shop" || len(g.commits) == 0 {
		return "", errors.New("GitHub has no such repository or branch, or the repository is private")
	}
	return g.commits[len(g.commits)-1], nil
}

// sourceSetup: a control plane that builds, the platform admin, Alice, one
// builder and one machine for apps, all synced once.
func sourceSetup(t *testing.T) (*Server, string, *client, *fakeGitHub, *agentClient, *agentClient) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(upstream.Close)
	s, base := newTestServerWith(t, func(c *Config) { c.RegistryURL, c.RegistryHost = upstream.URL, "registry.test" })
	gh := &fakeGitHub{}
	gh.push("1")
	s.commitOf = gh.commitOf
	root := newWeb(t, base)
	signup(t, root, "root@example.com", roleConsumer, "")
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var ms []*agentClient
	for _, name := range []string{"b1", "m1"} {
		k, _ := s.createKey("", "", "", 1, time.Hour)
		m := enroll(t, base, k.Key, name)
		m.sync(proto.SyncRequest{})
		ms = append(ms, m)
	}
	if code := setRole(root, ms[0], machineBuilder); code != 200 {
		t.Fatalf("make b1 a builder: %d", code)
	}
	return s, base, alice, gh, ms[0], ms[1]
}

// gate is what the registry gate answers method path for user:pass.
func gate(t *testing.T, base, method, path, user, pass string) int {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, nil)
	req.SetBasicAuth(user, pass)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// nextBuild is what the builder is given now: exactly one build.
func nextBuild(t *testing.T, s *Server, b *agentClient) proto.BuildSpec {
	t.Helper()
	s.assignOnce()
	d, _ := b.sync(proto.SyncRequest{})
	if len(d.Builds) != 1 {
		t.Fatalf("the builder has %d builds, want 1", len(d.Builds))
	}
	return d.Builds[0]
}

func report(b *agentClient, r proto.BuildReport) {
	b.sync(proto.SyncRequest{Builds: []proto.BuildReport{r}})
}

// An app from source whose owner sets PORT listens there, so traffic goes there
// too, whatever the form's port says.
func TestSourceAppPort(t *testing.T) {
	s, _, alice, _, b1, m1 := sourceSetup(t)
	repo := map[string]any{"repo": "https://github.com/alice/shop"}
	for _, p := range []string{"api", "0", "70000"} {
		if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "bad", "source": repo, "env": map[string]string{"PORT": p}}, nil); code != 400 {
			t.Errorf("PORT=%s: %d, want 400", p, code)
		}
	}
	dep := deploy(t, alice, map[string]any{"name": "backend", "source": repo, "port": sourcePort, "env": map[string]string{"PORT": "8000"}})
	if dep.Port != 8000 {
		t.Fatalf("the app's port with PORT=8000: %d", dep.Port)
	}
	b := nextBuild(t, s, b1)
	report(b1, proto.BuildReport{ID: b.ID, State: proto.BuildDone, Digest: build("a"), SizeMB: 100})
	s.assignOnce()
	d, _ := m1.sync(proto.SyncRequest{})
	sp, ok := findSpec(d, "backend")
	if !ok || sp.Port != 8000 || sp.Env["PORT"] != "8000" {
		t.Fatalf("the copy: port %d, PORT %q", sp.Port, sp.Env["PORT"])
	}

	// An image says where it listens: PORT is only one of its variables.
	img := deploy(t, alice, map[string]any{"name": "web", "image": "docker.io/alice/web", "port": 80, "env": map[string]string{"PORT": "8000"}})
	if img.Port != 80 {
		t.Fatalf("an image's port followed PORT: %d", img.Port)
	}
}

// From a GitHub repository to a running app, and on: a redeploy builds the
// newest commit, a failed build leaves the app on the one it runs, and an
// older build can be deployed again.
func TestBuildFromSource(t *testing.T) {
	s, base, alice, gh, b1, m1 := sourceSetup(t)
	for _, c := range []struct {
		body map[string]any
		want int
	}{
		{map[string]any{"name": "a1", "source": map[string]any{"repo": "https://gitlab.com/alice/shop"}}, 400},
		{map[string]any{"name": "a2", "source": map[string]any{"repo": "https://github.com/bob/secret"}}, 400}, // private, or none
		{map[string]any{"name": "a3", "source": map[string]any{"repo": "https://github.com/alice/shop", "folder": "../etc"}}, 400},
		{map[string]any{"name": "a4", "image": "docker.io/x/y", "source": map[string]any{"repo": "https://github.com/alice/shop"}}, 400},
		{map[string]any{"name": "registry", "source": map[string]any{"repo": "https://github.com/alice/shop"}}, 409}, // the registry's own address
	} {
		if code := alice.do("POST", "/api/v1/deployments", c.body, nil); code != c.want {
			t.Errorf("deploy %v: %d, want %d", c.body, code, c.want)
		}
	}

	dep := deploy(t, alice, map[string]any{"name": "shop", "source": map[string]any{"repo": "https://github.com/alice/shop.git"},
		"env":     map[string]string{"NEXT_PUBLIC_API": "https://api.example.com"},
		"secrets": []map[string]string{{"name": "DB_PASSWORD", "value": "pw"}}})
	if dep.Status != "building" || dep.Source == nil || dep.Source.Repo != "https://github.com/alice/shop" || dep.Port != sourcePort {
		t.Fatalf("a new app from source: %s %+v port %d", dep.Status, dep.Source, dep.Port)
	}
	var app string
	s.db.QueryRow(`SELECT id FROM workloads WHERE name = 'shop'`).Scan(&app)

	first := nextBuild(t, s, b1)
	if first.Source != "https://codeload.github.com/alice/shop/tar.gz/"+strings.Repeat("1", 40) ||
		first.Image != "registry.test/apps/"+app+":"+first.ID || first.Token == "" {
		t.Fatalf("the build: %+v", first)
	}
	if first.Env["NEXT_PUBLIC_API"] == "" || first.Env["DB_PASSWORD"] != "" || first.Env["NODE_ENV"] != "" {
		t.Fatalf("a build gets the owner's plain variables only: %v", first.Env)
	}
	if code := gate(t, base, "PUT", "/v2/apps/"+app+"/manifests/x", "build", first.Token); code != 200 {
		t.Fatalf("the build's token at its own repository: %d", code)
	}
	if code := gate(t, base, "PUT", "/v2/apps/w-00000000/manifests/x", "build", first.Token); code != 403 {
		t.Fatalf("the build's token at another app's repository: %d", code)
	}
	if _, ok := specOf(m1); ok {
		t.Fatal("a copy was placed before there is an image")
	}

	report(b1, proto.BuildReport{ID: first.ID, State: proto.BuildBuilding, Lines: []proto.LogLine{{At: 1, Text: "npm ci"}}})
	var bv buildView
	alice.do("GET", "/api/v1/deployments/shop/builds/"+first.ID, nil, &bv)
	if bv.Status != proto.BuildBuilding || !strings.Contains(bv.Logs, "npm ci") {
		t.Fatalf("a build under way: %+v", bv)
	}
	report(b1, proto.BuildReport{ID: first.ID, State: proto.BuildDone, Digest: build("a"), SizeMB: 154})
	if code := gate(t, base, "PUT", "/v2/apps/"+app+"/manifests/x", "build", first.Token); code != 401 {
		t.Fatalf("a finished build's token: %d", code)
	}
	s.assignOnce()
	sp, ok := specOf(m1)
	if !ok {
		t.Fatal("the built app was not placed")
	}
	d, _ := m1.sync(proto.SyncRequest{})
	if sp.Image != "registry.test/apps/"+app+"@"+build("a") || d.Registry != "registry.test" {
		t.Fatalf("the copy runs %s from %q", sp.Image, d.Registry)
	}
	if sp.Env["PORT"] != "8080" || sp.Env["NODE_ENV"] != "production" || sp.Env["RAILS_ENV"] != "production" || sp.Env["NEXT_PUBLIC_API"] == "" {
		t.Fatalf("the copy's environment: %v", sp.Env)
	}
	m1.sync(running(sp.ID))
	if dep := getDeployment(t, alice, "shop"); dep.Status != "serving" || dep.Build == nil || !dep.Build.Current {
		t.Fatalf("after the first build: %s %+v", dep.Status, dep.Build)
	}

	// Redeploy builds the branch's newest commit; asking again while it waits
	// gives the same build.
	gh.push("2")
	var r1, r2 map[string]any
	alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, &r1)
	alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, &r2)
	if r1["build"] == nil || r1["build"] != r2["build"] {
		t.Fatalf("redeploy: %v, then %v", r1, r2)
	}
	second := nextBuild(t, s, b1)
	if second.Commit != strings.Repeat("2", 40) {
		t.Fatalf("the redeploy built %s", second.Commit)
	}
	report(b1, proto.BuildReport{ID: second.ID, State: proto.BuildFailed, Error: "npm ERR! Missing script: \"build\""})
	if dep := getDeployment(t, alice, "shop"); dep.Status != "serving" || dep.Digest != build("a") || dep.Build.Status != proto.BuildFailed {
		t.Fatalf("after a failed build: %s %s %+v", dep.Status, dep.Digest, dep.Build)
	}

	alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, nil)
	third := nextBuild(t, s, b1)
	report(b1, proto.BuildReport{ID: third.ID, State: proto.BuildDone, Digest: build("b")})
	if dep := getDeployment(t, alice, "shop"); dep.Digest != build("b") {
		t.Fatalf("the third build was not rolled out: %s", dep.Digest)
	}

	// Back to the first build; a failed one cannot be deployed.
	if code := alice.do("POST", "/api/v1/deployments/shop/builds/"+second.ID+"/deploy", nil, nil); code != 409 {
		t.Fatalf("deploy a failed build: %d", code)
	}
	if code := alice.do("POST", "/api/v1/deployments/shop/builds/"+first.ID+"/deploy", nil, nil); code != 200 {
		t.Fatalf("deploy the first build again: %d", code)
	}
	if dep := getDeployment(t, alice, "shop"); dep.Digest != build("a") {
		t.Fatalf("back to the first build: %s", dep.Digest)
	}
	var bs []buildView
	alice.do("GET", "/api/v1/deployments/shop/builds", nil, &bs)
	if len(bs) != 3 || bs[0].ID != third.ID || bs[1].Status != proto.BuildFailed || !bs[2].Current {
		t.Fatalf("the build history: %+v", bs)
	}
}

// A builder that also builds for ARM pushes an index of both builds. The
// control plane reads it from its own registry when the build ends, so the app
// may run on a Mac; a build it can't read stays on x86 machines.
func TestBuildsForARMRunOnMacs(t *testing.T) {
	s, _, alice, _, b1, m1 := sourceSetup(t)
	if _, err := s.db.Exec(`UPDATE machines SET arch = 'arm64' WHERE name = 'm1'`); err != nil {
		t.Fatal(err)
	}
	var asked []string
	s.builtInfoOf = func(ctx context.Context, workloadID, digest string) (imageInfo, error) {
		asked = append(asked, workloadID+"@"+digest)
		if digest == build("a") {
			return imageInfo{Platforms: []string{"linux/amd64", "linux/arm64"}, Amd64: true}, nil
		}
		return imageInfo{}, errors.New("manifest unknown")
	}
	deploy(t, alice, map[string]any{"name": "shop", "source": map[string]any{"repo": "https://github.com/alice/shop"}})
	var app string
	s.db.QueryRow(`SELECT id FROM workloads WHERE name = 'shop'`).Scan(&app)
	image := "registry.test/apps/" + app

	first := nextBuild(t, s, b1)
	report(b1, proto.BuildReport{ID: first.ID, State: proto.BuildDone, Digest: build("a")})
	if len(asked) != 1 || asked[0] != app+"@"+build("a") {
		t.Fatalf("read from our registry: %v", asked)
	}
	if p := imagePlatforms(s.db, image, build("a")); !slices.Equal(p, []string{"linux/amd64", "linux/arm64"}) {
		t.Fatalf("kept for the scheduler: %v", p)
	}
	s.assignOnce()
	if sp, ok := specOf(m1); !ok || sp.Image != image+"@"+build("a") {
		t.Fatalf("a build with an ARM build, on the Mac: %+v %v", sp, ok)
	}

	alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, nil)
	second := nextBuild(t, s, b1)
	report(b1, proto.BuildReport{ID: second.ID, State: proto.BuildDone, Digest: build("b")})
	if p := imagePlatforms(s.db, image, build("b")); p != nil {
		t.Fatalf("a build that could not be read: %v, want nothing (x86 only)", p)
	}
	w := workloadRow{id: app, name: "shop", image: image, digest: build("b"), cpu: 250, mem: 256, mode: "spot"}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if c, ok := s.pick(tx, w, communityStrategy{}, nowMS()); ok {
		t.Fatalf("an unread build went to %s, the Mac", c.ID)
	}
}

// An app whose first build fails has nothing to run: it fails, says why, and
// a redeploy tries again.
func TestFirstBuildFails(t *testing.T) {
	s, _, alice, _, b1, _ := sourceSetup(t)
	deploy(t, alice, map[string]any{"name": "shop", "source": map[string]any{"repo": "https://github.com/alice/shop"}})
	b := nextBuild(t, s, b1)
	report(b1, proto.BuildReport{ID: b.ID, State: proto.BuildFailed, Error: "no start command found"})
	if dep := getDeployment(t, alice, "shop"); dep.Status != "failed" || !strings.Contains(dep.Detail, "no start command") {
		t.Fatalf("after the first build failed: %s (%s)", dep.Status, dep.Detail)
	}
	alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, nil)
	if dep := getDeployment(t, alice, "shop"); dep.Status != "building" {
		t.Fatalf("a redeploy after a failed first build: %s", dep.Status)
	}
}

// A build whose builder is lost goes to another builder, with a new token.
func TestBuildMovesWhenItsBuilderIsLost(t *testing.T) {
	s, base, alice, _, b1, _ := sourceSetup(t)
	k, _ := s.createKey("", "", "", 1, time.Hour)
	b2 := enroll(t, base, k.Key, "b2")
	deploy(t, alice, map[string]any{"name": "shop", "source": map[string]any{"repo": "https://github.com/alice/shop"}})
	first := nextBuild(t, s, b1)
	b2.sync(proto.SyncRequest{})
	tx, _ := s.db.Begin()
	markLost(tx, b1.id, proto.StateLost, nowMS())
	setStatus(tx, b1.id, "offline", nowMS())
	tx.Commit()
	s.db.Exec(`UPDATE machines SET role = 'builder' WHERE id = ?`, b2.id)
	moved := nextBuild(t, s, b2)
	if moved.ID != first.ID || moved.Token == first.Token {
		t.Fatalf("the build on the lost builder: %s with token same=%v", moved.ID, moved.Token == first.Token)
	}
	if code := gate(t, base, "HEAD", "/v2/apps/w-00000000/manifests/x", "build", first.Token); code != 401 {
		t.Fatalf("the lost builder's token still works: %d", code)
	}
}
