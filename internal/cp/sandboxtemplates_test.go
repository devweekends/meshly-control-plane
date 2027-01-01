package cp

import (
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// What a template's Dockerfile may be (decision 0065).
func TestParseDockerfile(t *testing.T) {
	for _, c := range []struct {
		df, base, bad string
		files         map[string]string
	}{
		{df: "FROM python:3.12-slim\nRUN pip install flask\n", base: "python:3.12-slim"},
		{df: "# a comment\n\nfrom node:22-slim AS build\nRUN npm ci \\\n  && npm run build\nFROM debian:12\nCOPY --from=build /app /app\n", base: "debian:12"},
		{df: "FROM --platform=$BUILDPLATFORM golang:1.24 AS b\nFROM b\n", base: "golang:1.24"},
		{df: "FROM ghcr.io/acme/tools@sha256:abc\n", base: "ghcr.io/acme/tools@sha256:abc"},
		{df: "FROM python:3.12-slim\nCOPY app.py /app.py\n", files: map[string]string{"app.py": "x"}, base: "python:3.12-slim"},
		{df: "FROM python:3.12-slim\nADD https://example.com/x.tar.gz /x.tar.gz\n", base: "python:3.12-slim"},
		{df: "FROM ubuntu\n", bad: "pin the image"},
		{df: "FROM ubuntu:latest\n", bad: "pin the image"},
		{df: "FROM ${BASE}\n", bad: "build arguments"},
		{df: "RUN echo hi\n", bad: "starts FROM"},
		{df: "FROM golang:1.24 AS b\nFROM scratch\nCOPY --from=b /x /x\n", bad: "scratch"},
		{df: "FROM python:3.12-slim\nCOPY app.py /app.py\n", bad: "give app.py in files"},
		{df: "COPY a b\nFROM x:1\n", bad: "before any FROM"},
	} {
		base, msg := parseDockerfile(c.df, c.files)
		switch {
		case c.bad != "" && !strings.Contains(msg, c.bad):
			t.Errorf("%q: %q, want %q", c.df, msg, c.bad)
		case c.bad == "" && (msg != "" || base != c.base):
			t.Errorf("%q: base %q (%s), want %q", c.df, base, msg, c.base)
		}
	}
}

func TestTemplateFilesAndNames(t *testing.T) {
	for _, bad := range []map[string]string{{"../x": "a"}, {"/etc/x": "a"}, {"a/../../x": "a"}, {"Dockerfile": "a"}, {"./Dockerfile": "a"},
		{"a\\b": "a"}, {"bin": "\x00elf"}, {"": "a"}} {
		if msg := checkTemplateFiles(bad); msg == "" {
			t.Errorf("%q: let in", bad)
		}
	}
	if msg := checkTemplateFiles(map[string]string{"app/main.py": "print(1)", "./requirements.txt": "flask"}); msg != "" {
		t.Error(msg)
	}
	if msg := checkTemplateFiles(map[string]string{"big": strings.Repeat("x", sandboxMaxTemplateFilesSize+1)}); msg == "" {
		t.Error("too big: let in")
	}
	for _, name := range []string{"python", "custom", "My-App", "1app", "a_b", strings.Repeat("a", 41)} {
		if _, f := checkTemplateReq(name, &sandboxTemplateReq{Dockerfile: "FROM python:3.12-slim\n"}); f == nil {
			t.Errorf("the name %q: let in", name)
		}
	}
	req := sandboxTemplateReq{Dockerfile: "FROM python:3.12-slim\n", Start: "python -m http.server 8000", Ready: "curl -sf localhost:8000"}
	m, f := checkTemplateReq("my-app", &req)
	if f != nil || m.Dockerfile != req.Dockerfile || m.Image != "python:3.12-slim" || m.MemMB != sandboxDefaultMem || m.CPUs != 1 || !m.NIC || m.Name != "sandbox" {
		t.Fatalf("%+v %+v", m, f)
	}
	if !strings.Contains(m.Setup, "nohup setsid bash -c 'python -m http.server 8000'") || !strings.Contains(m.Setup, "bash -c 'curl -sf localhost:8000'") {
		t.Errorf("its setup:\n%s", m.Setup)
	}
}

func TestTemplateSetupQuotes(t *testing.T) {
	if got := shQuote(`echo 'hi' "$HOME"`); got != `'echo '\''hi'\'' "$HOME"'` {
		t.Errorf("quoted: %s", got)
	}
	if templateSetup("", "") != "" {
		t.Error("no start and no ready make a setup")
	}
}

// A person's template from a Dockerfile: built once on a machine that makes
// them, with its output kept; its sandboxes start from its newest ready
// version (or the one they name) and go first to the machines that have it.
// A failed version leaves the one before in use. Nobody else sees it.
func TestSandboxTemplates(t *testing.T) {
	s, base := newTestServer(t)
	sandboxRegistry(t, s)
	admin, alice, bob := newWeb(t, base), newWeb(t, base), newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	signup(t, alice, "alice@example.com", roleConsumer, "")
	signup(t, bob, "bob@example.com", roleConsumer, "")
	var k, bk sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &k)
	bob.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &bk)
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted)
VALUES ('m-sb', 'trusted-1', 'x', 4000, 8192, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	checkIn := func(dockerfile bool) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		req := &proto.SyncRequest{Host: proto.HostReport{Labs: true, Arch: "amd64", AgentVersion: "v0.2.1", Sandboxes: true, SandboxDockerfile: dockerfile}}
		if _, _, err := recordCheckIn(tx, "m-sb", req, "", nowMS()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	report := func(rep proto.LabReport) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		rep.Generation = 1
		applyLabs(tx, "m-sb", []proto.LabReport{rep})
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	labs := func() map[string]proto.LabSpec {
		t.Helper()
		want, err := s.desiredLabs("m-sb")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]proto.LabSpec{}
		for _, l := range want {
			out[l.ID] = l
		}
		return out
	}
	buildOf := func(version int) string {
		t.Helper()
		var id string
		if err := s.db.QueryRow(`SELECT build_id FROM sandbox_templates WHERE name = 'my-app' AND version = ?`, version).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	put := func(key string, body sandboxTemplateReq, out any) int {
		t.Helper()
		return sbCall(t, base, key, "PUT", "/sandbox/v1/templates/my-app", body, out)
	}
	app := sandboxTemplateReq{
		Dockerfile: "FROM docker.io/library/python:3.12-slim\nCOPY app.py /srv/app.py\nRUN pip install flask\n",
		Files:      map[string]string{"app.py": "print('hello')\n"},
		Start:      "python /srv/app.py", Ready: "curl -sf localhost:8000", MemoryMB: 1024,
	}

	var e labErr
	checkIn(false)
	if c := put(k.Key, app, &e); c != 503 || e.Code != "no_capacity" {
		t.Fatalf("no machine builds them: %d %+v", c, e)
	}
	checkIn(true)
	if c := sbCall(t, base, k.Key, "PUT", "/sandbox/v1/templates/python", app, &e); c != 400 {
		t.Fatalf("a built-in's name: %d %+v", c, e)
	}
	if c := put(k.Key, sandboxTemplateReq{Dockerfile: "FROM ubuntu\n"}, &e); c != 400 || !strings.Contains(e.Error, "pin") {
		t.Fatalf("an unpinned base: %d %+v", c, e)
	}

	var v sandboxTemplateView
	if c := put(k.Key, app, &v); c != 202 || v.State != "building" || v.Latest.Version != 1 || v.Version != 0 || v.Kind != "yours" || v.MemoryMB != 1024 {
		t.Fatalf("version 1: %d %+v", c, v)
	}
	if c := put(k.Key, app, &e); c != 409 || e.Code != "conflict" {
		t.Fatalf("a second build at once: %d %+v", c, e)
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "my-app"}, &e); c != 409 || e.Code != "not_ready" || e.Field != "template" {
		t.Fatalf("a sandbox before its build: %d %+v", c, e)
	}

	// Its build goes to the machine as a template alone.
	s.placeLabs()
	b1 := buildOf(1)
	l, ok := labs()[b1]
	if !ok || !l.TemplateOnly || l.Sandbox || len(l.Machines) != 1 {
		t.Fatalf("the build's spec: %+v", l)
	}
	if m := l.Machines[0]; m.Dockerfile != app.Dockerfile || m.Files["app.py"] != app.Files["app.py"] || !m.NIC || m.MemMB != 1024 ||
		!strings.Contains(m.Setup, "python /srv/app.py") || !strings.Contains(m.Setup, "curl -sf localhost:8000") {
		t.Fatalf("the build's machine: %+v", m)
	}
	report(proto.LabReport{ID: b1, State: proto.LabReady, Log: "STEP 1/3: FROM python\nSTEP 3/3: RUN pip install flask\n"})
	if _, still := labs()[b1]; still {
		t.Fatal("a finished build is still the machine's")
	}
	var state string
	s.db.QueryRow(`SELECT state FROM lab_sessions WHERE id = ?`, b1).Scan(&state)
	if state != "ended" {
		t.Fatalf("the build's session: %s", state)
	}
	var full sandboxTemplateView
	if c := sbCall(t, base, k.Key, "GET", "/sandbox/v1/templates/my-app", nil, &full); c != 200 || full.State != "ready" || full.Version != 1 ||
		!strings.Contains(full.Log, "pip install flask") || full.Dockerfile != app.Dockerfile || len(full.Versions) != 1 || full.Start != app.Start {
		t.Fatalf("the built template: %d %+v", c, full)
	}

	// A sandbox from it: the template's machine first.
	var sb sandboxView
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "my-app"}, &sb); c != 201 || sb.Template != "my-app:1" || sb.MemoryMB != 1024 {
		t.Fatalf("a sandbox from it: %d %+v", c, sb)
	}
	s.placeLabs()
	if l := labs()[sb.ID]; !l.Sandbox || l.TemplateOnly || len(l.Machines) != 1 || l.Machines[0].Dockerfile != app.Dockerfile {
		t.Fatalf("its spec: %+v", l)
	}
	report(proto.LabReport{ID: sb.ID, State: proto.LabReady})

	// Version 2 fails: version 1 stays in use, and the failure is shown.
	app2 := app
	app2.Dockerfile += "RUN false\n"
	if c := put(k.Key, app2, &v); c != 202 || v.State != "ready" || v.Version != 1 || v.Latest.State != "building" || v.Latest.Version != 2 {
		t.Fatalf("version 2: %d %+v", c, v)
	}
	s.placeLabs()
	report(proto.LabReport{ID: buildOf(2), State: proto.LabFailed, Error: "the Dockerfile's build failed: RUN false", Log: "STEP 4/4: RUN false\nError: exit status 1\n"})
	if sbCall(t, base, k.Key, "GET", "/sandbox/v1/templates/my-app", nil, &full); full.Version != 1 || full.Latest.State != "failed" ||
		!strings.Contains(full.Latest.Error, "RUN false") || !strings.Contains(full.Log, "exit status 1") || len(full.Versions) != 2 {
		t.Fatalf("after a failed version: %+v", full)
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "my-app:2"}, &e); c != 409 || e.Code != "not_ready" {
		t.Fatalf("the failed version: %d %+v", c, e)
	}
	var sb2 sandboxView
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "my-app"}, &sb2); c != 201 || sb2.Template != "my-app:1" {
		t.Fatalf("the one in use: %d %+v", c, sb2)
	}

	// The list: the built-in ones, then hers. Bob sees none of hers.
	var list struct {
		Templates []map[string]any `json:"templates"`
	}
	sbCall(t, base, k.Key, "GET", "/sandbox/v1/templates", nil, &list)
	if n := len(list.Templates); n != len(sandboxTemplates)+1 || list.Templates[0]["kind"] != "built-in" || list.Templates[n-1]["name"] != "my-app" || list.Templates[n-1]["kind"] != "yours" {
		t.Fatalf("the list: %+v", list.Templates)
	}
	if c := sbCall(t, base, bk.Key, "GET", "/sandbox/v1/templates/my-app", nil, &e); c != 404 {
		t.Fatalf("bob reads hers: %d", c)
	}
	if c := sbCall(t, base, bk.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "my-app"}, &e); c != 400 || e.Field != "template" {
		t.Fatalf("bob starts hers: %d %+v", c, e)
	}
	var mine struct {
		Templates []sandboxTemplateView `json:"templates"`
	}
	if alice.do("GET", "/api/v1/sandbox-templates", nil, &mine); len(mine.Templates) != 1 || mine.Templates[0].Version != 1 {
		t.Fatalf("the dashboard's list: %+v", mine)
	}

	// Deleted: gone, and its running sandbox keeps running.
	if c := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/templates/my-app", nil, nil); c != 204 {
		t.Fatalf("delete: %d", c)
	}
	if c := sbCall(t, base, k.Key, "GET", "/sandbox/v1/templates/my-app", nil, &e); c != 404 {
		t.Fatalf("after delete: %d", c)
	}
	if _, ok := labs()[sb.ID]; !ok {
		t.Fatal("a sandbox from a deleted template stopped")
	}
}
