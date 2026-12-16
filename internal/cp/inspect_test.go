package cp

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/devweekends/meshly-control-plane/internal/detect"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// shopRepo is a repository with a backend and a frontend.
type shopRepo map[string]string

func (m shopRepo) Files() []detect.File {
	var out []detect.File
	for p, c := range m {
		out = append(out, detect.File{Path: p, Size: int64(len(c))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func (m shopRepo) Read(_ context.Context, p string) ([]byte, error) { return []byte(m[p]), nil }

var shop = shopRepo{
	"api/package.json":   `{"scripts":{"start":"node i.js"},"dependencies":{"express":"4","mongoose":"8"}}`,
	"api/i.js":           `app.listen(process.env.PORT); process.env.DB_URL; process.env.FRONTEND_URL`,
	"web/package.json":   `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7"}}`,
	"web/vite.config.js": "",
	"web/src/api.js":     "const b = import.meta.env.VITE_API_URL || \"\"; fetch(`${b}/api/users`)",
}

type inspected struct {
	Branch  string `json:"branch"`
	Commit  string `json:"commit"`
	Project string `json:"project"`
	Apps    []struct {
		Folder        string `json:"folder"`
		FrameworkName string `json:"framework_name"`
	} `json:"apps"`
}

func inspectURL(repo, branch string) string {
	q := url.Values{"repo": {repo}}
	if branch != "" {
		q.Set("branch", branch)
	}
	return "/api/v1/repositories/inspect?" + q.Encode()
}

// inspectSetup: sourceSetup, with a repository to look at and a count of how
// often it was opened.
func inspectSetup(t *testing.T) (*Server, string, *client, *atomic.Int64) {
	t.Helper()
	s, base, alice, _, _, _ := sourceSetup(t)
	var opened atomic.Int64
	s.defaultBranchOf = func(_ context.Context, owner, repo string) (string, error) {
		if owner != "alice" || repo != "shop" {
			return "", errors.New("GitHub has no such repository or branch, or the repository is private")
		}
		return "Main", nil
	}
	s.repoOf = func(context.Context, string, string, string) (detect.Repo, error) {
		opened.Add(1)
		return shop, nil
	}
	return s, base, alice, &opened
}

func TestInspectRepository(t *testing.T) {
	_, base, alice, opened := inspectSetup(t)
	if code := newWeb(t, base).do("GET", inspectURL("https://github.com/alice/shop", ""), nil, nil); code != 401 {
		t.Fatalf("not signed in: %d", code)
	}
	if code := alice.do("GET", inspectURL("https://evil.example/alice/shop", ""), nil, nil); code != 400 {
		t.Fatalf("not GitHub: %d", code)
	}
	if code := alice.do("GET", inspectURL("https://github.com/alice/..", ""), nil, nil); code != 400 {
		t.Fatalf("a path trick: %d", code)
	}
	if code := alice.do("GET", inspectURL("https://github.com/alice/other", ""), nil, nil); code != 400 {
		t.Fatalf("no such repository: %d", code)
	}
	var v inspected
	if code := alice.do("GET", inspectURL("https://github.com/alice/shop", ""), nil, &v); code != 200 {
		t.Fatalf("inspect: %d", code)
	}
	if v.Branch != "Main" || v.Project != "shop" || len(v.Commit) != 40 || len(v.Apps) != 2 || v.Apps[0].FrameworkName != "Express" || v.Apps[1].FrameworkName != "Vite" {
		t.Fatalf("%+v", v)
	}
	// One commit is looked at once.
	if code := alice.do("GET", inspectURL("https://github.com/alice/shop", ""), nil, &v); code != 200 || opened.Load() != 1 {
		t.Fatalf("second look: %d, opened %d times", code, opened.Load())
	}
}

func TestInspectLimits(t *testing.T) {
	s, _, alice, _ := inspectSetup(t)
	for i := 0; i < inspectBurst; i++ {
		if code := alice.do("GET", inspectURL("https://github.com/alice/shop", ""), nil, nil); code != 200 {
			t.Fatalf("look %d: %d", i, code)
		}
	}
	if code := alice.do("GET", inspectURL("https://github.com/alice/shop", ""), nil, nil); code != 429 {
		t.Fatalf("over the limit: %d", code)
	}

	// Without a token, what is left of GitHub's allowance is kept for deploys.
	s.inspect.limit.buckets = map[string]*bucket{}
	s.github.remaining.Store(githubReserve - 1)
	if code := alice.do("GET", inspectURL("https://github.com/alice/shop", ""), nil, nil); code != 429 {
		t.Fatalf("allowance nearly gone: %d", code)
	}
	s.github.token = "t" // with a token there is plenty
	if code := alice.do("GET", inspectURL("https://github.com/alice/shop", ""), nil, nil); code != 200 {
		t.Fatalf("with a token: %d", code)
	}
}

// Asking about one commit while it is being read waits for that one look.
func TestInspectSharesOneLook(t *testing.T) {
	in := newInspector()
	started, release := make(chan struct{}), make(chan struct{})
	var looks atomic.Int64
	look := func(context.Context) (*detect.Result, error) {
		looks.Add(1)
		close(started)
		<-release
		return &detect.Result{Files: 7}, nil
	}
	results := make(chan *detect.Result, 2)
	go func() { r, _ := in.get(context.Background(), "k", look); results <- r }()
	<-started
	go func() { r, _ := in.get(context.Background(), "k", look); results <- r }()
	// Another repository can't start while the slots are taken.
	for i := len(in.running); i < inspectAtOnce; i++ {
		in.mu.Lock()
		in.running[strings.Repeat("x", i+1)] = &inspectCall{done: make(chan struct{})}
		in.mu.Unlock()
	}
	if _, err := in.get(context.Background(), "other", look); !errors.Is(err, errInspectBusy) {
		t.Fatalf("with every slot taken: %v", err)
	}
	close(release)
	for i := 0; i < 2; i++ {
		if r := <-results; r == nil || r.Files != 7 {
			t.Fatalf("%+v", r)
		}
	}
	if looks.Load() != 1 {
		t.Fatalf("%d looks", looks.Load())
	}
}

func importBody(names ...string) map[string]any {
	apps := []map[string]any{}
	for i, n := range names {
		folder := []string{"api", "web"}[i%2]
		apps = append(apps, map[string]any{"name": n, "port": 8080, "size": "small",
			"source":  map[string]string{"repo": "https://github.com/alice/shop", "folder": folder},
			"env":     map[string]string{"MARK": n},
			"secrets": []map[string]string{{"name": "DB_URL", "value": "mongodb://secret"}}})
	}
	return map[string]any{"project": "shop", "mode": "spot", "apps": apps}
}

func TestImportTogether(t *testing.T) {
	s, _, alice, _ := inspectSetup(t)
	var got struct {
		Project     string           `json:"project"`
		Deployments []deploymentView `json:"deployments"`
	}
	if code := alice.do("POST", "/api/v1/imports", importBody("shop-api", "shop"), &got); code != 200 {
		t.Fatalf("import: %d", code)
	}
	if got.Project != "shop" || len(got.Deployments) != 2 {
		t.Fatalf("%+v", got)
	}
	for _, d := range got.Deployments {
		if d.Project != "shop" || d.Source == nil || d.Status != "building" {
			t.Fatalf("%+v", d)
		}
	}
	var commits, builds int
	s.db.QueryRow(`SELECT COUNT(DISTINCT commit_sha), COUNT(*) FROM builds`).Scan(&commits, &builds)
	if builds != 2 || commits != 1 {
		t.Fatalf("%d builds of %d commits: apps imported together must build the same commit", builds, commits)
	}
	var list []deploymentView
	alice.do("GET", "/api/v1/deployments", nil, &list)
	if len(list) != 2 || list[0].Project != "shop" {
		t.Fatalf("the label should stay: %+v", list)
	}
}

// The heart of it: a problem with any app means no app at all.
func TestImportAllOrNothing(t *testing.T) {
	s, _, alice, _ := inspectSetup(t)
	count := func() (n int) {
		s.db.QueryRow(`SELECT COUNT(*) FROM workloads`).Scan(&n)
		return
	}
	deploy(t, alice, map[string]any{"name": "taken", "image": "docker.io/alice/shop", "port": 8080})
	before := count()
	var builds int
	for _, c := range []struct {
		name  string
		body  map[string]any
		code  int
		about string
	}{
		{"second name taken", importBody("fresh-one", "taken"), 409, "taken"},
		{"first name taken", importBody("taken", "fresh-two"), 409, "taken"},
		{"second name invalid", importBody("fresh-one", "Not A Name!"), 400, "the name must be"},
		{"same name twice", importBody("twin", "twin"), 400, "twin"},
		{"reserved name", importBody("fresh-one", "admin"), 409, "admin"},
	} {
		var e struct {
			Error string `json:"error"`
		}
		if code := alice.do("POST", "/api/v1/imports", c.body, &e); code != c.code || !strings.Contains(e.Error, c.about) {
			t.Fatalf("%s: %d %q", c.name, code, e.Error)
		}
		if count() != before {
			t.Fatalf("%s: something was left behind", c.name)
		}
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM builds`).Scan(&builds)
	if builds != 0 {
		t.Fatalf("%d builds queued by failed imports", builds)
	}
	var left int
	s.db.QueryRow(`SELECT COUNT(*) FROM secrets`).Scan(&left)
	if left != 0 {
		t.Fatalf("%d secrets left behind", left)
	}

	body := importBody("one")
	body["project"] = "Not A Project!"
	if code := alice.do("POST", "/api/v1/imports", body, nil); code != 400 {
		t.Fatalf("a bad project name: %d", code)
	}
	body = importBody()
	if code := alice.do("POST", "/api/v1/imports", body, nil); code != 400 {
		t.Fatalf("no apps: %d", code)
	}
	body = map[string]any{"project": "shop", "apps": []map[string]any{{"name": "img", "image": "docker.io/alice/shop", "port": 80}}}
	if code := alice.do("POST", "/api/v1/imports", body, nil); code != 400 {
		t.Fatalf("an image in a project: %d", code)
	}
	if count() != before {
		t.Fatal("something was left behind")
	}
}

// Secrets go to the app, never to its build.
func TestImportKeepsSecretsOutOfBuilds(t *testing.T) {
	s, _, alice, _, b1, _ := sourceSetup(t)
	if code := alice.do("POST", "/api/v1/imports", importBody("shop-api", "shop"), nil); code != 200 {
		t.Fatalf("import: %d", code)
	}
	s.assignOnce()
	r, _ := b1.sync(proto.SyncRequest{})
	if len(r.Builds) == 0 {
		t.Fatal("no build was handed to the builder")
	}
	for _, b := range r.Builds {
		if _, ok := b.Env["DB_URL"]; ok {
			t.Fatalf("a secret reached a build: %+v", b.Env)
		}
		if b.Env["MARK"] == "" {
			t.Fatalf("plain variables should reach the build: %+v", b.Env)
		}
	}
}
