package cp

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// The dashboard's list of pages decides what is a page; without one, as with
// a dashboard built before it, every path is.
func TestIsPage(t *testing.T) {
	pages := parsePages("/\n/deploy\n/deploy/new\n/deploy/:name\n\nnot a path\n/org/servers/:id\n")
	for p, want := range map[string]bool{
		"": true, "deploy": true, "deploy/": true, "deploy/new": true, "deploy/my-app": true, "org/servers/m-1": true,
		"deploy/my-app/logs": false, "org": false, "status": false, "docs": false, "not a path": false, "robots.txt": false,
	} {
		if got := isPage(pages, p); got != want {
			t.Errorf("%q: %v, want %v", p, got, want)
		}
	}
	if !isPage(nil, "anything/at/all") {
		t.Error("without a list a path is no page")
	}
}

// Nobody may frame the dashboard, and the other headers come with it: on its
// pages, files and API. Strict-Transport-Security only over HTTPS.
func TestSafeHeaders(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()
	for _, path := range []string{"/", "/deploy", "/favicon.svg", "/api/v1/join-config", "/api/v1/me", "/api/v1/no-such-thing"} {
		for _, https := range []bool{false, true} {
			r := httptest.NewRequest("GET", "http://cc.test"+path, nil)
			if https {
				r.Header.Set("X-Forwarded-Proto", "https")
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			for name, want := range map[string]string{
				"Content-Security-Policy": "frame-ancestors 'none'", "X-Frame-Options": "DENY",
				"X-Content-Type-Options": "nosniff", "Referrer-Policy": "strict-origin-when-cross-origin",
			} {
				if got := rec.Header().Get(name); got != want {
					t.Errorf("%s: %s is %q, want %q", path, name, got, want)
				}
			}
			if got := rec.Header().Get("Strict-Transport-Security"); (got != "") != https {
				t.Errorf("%s (https %v): Strict-Transport-Security %q", path, https, got)
			}
		}
	}
}

// A script that isn't there is a 404, not the dashboard's page.
func TestMissingAsset(t *testing.T) {
	srv, _ := newTestServer(t)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "http://cc.test/assets/index-gone.js", nil))
	if rec.Code != 404 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("a missing script: %d, Cache-Control %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
}

// A public page is served from its own file, so search engines see its title;
// the dashboard's other pages, and a build without such files, get index.html.
func TestPageHTML(t *testing.T) {
	ui := fstest.MapFS{"index.html": {}, "home.html": {}, "guides.html": {}, "guides/deploy-an-app.html": {}}
	for p, want := range map[string]string{
		"": "home.html", "guides": "guides.html", "guides/deploy-an-app": "guides/deploy-an-app.html",
		"deploy": "index.html", "deploy/home": "index.html", "guides/none": "index.html",
	} {
		if got := pageHTML(ui, p); got != want {
			t.Errorf("%q: %s, want %s", p, got, want)
		}
	}
	if got := pageHTML(fstest.MapFS{"index.html": {}}, ""); got != "index.html" {
		t.Errorf("without home.html, / is %s", got)
	}
}

// Names a visitor would take for Meshly's own can't be new apps; an app that
// had one before keeps working and can be changed.
func TestReservedAppNames(t *testing.T) {
	srv, base := newTestServer(t)
	srv.digestOf = func(context.Context, string) (string, error) { return "sha256:" + strings.Repeat("a", 64), nil }
	cl := newWeb(t, base)
	signup(t, cl, "ann@example.com", roleConsumer, "")
	app := func(name string) map[string]any {
		return map[string]any{"name": name, "image": "docker.io/library/nginx:1.27", "port": 80, "size": "small", "mode": "spot"}
	}
	for _, name := range []string{"login", "support", "billing", "account", "dashboard", "docs", "help", "pay", "security", "verify", "admin", "LOGIN"} {
		if code := cl.do("POST", "/api/v1/deployments", app(name), nil); code != 409 {
			t.Errorf("a new app named %s: %d, want 409", name, code)
		}
	}
	if code := cl.do("POST", "/api/v1/deployments", app("my-login"), nil); code/100 != 2 {
		t.Fatalf("my-login: %d", code)
	}
	if _, err := srv.db.Exec(`UPDATE workloads SET name = 'login' WHERE name = 'my-login'`); err != nil {
		t.Fatal(err)
	}
	if code := cl.do("GET", "/api/v1/deployments/login", nil, nil); code != 200 {
		t.Errorf("an app already named login: %d", code)
	}
	if code := cl.do("POST", "/api/v1/deployments/login/redeploy", map[string]any{}, nil); code == 409 || code >= 500 {
		t.Errorf("redeploying an app already named login: %d", code)
	}
}
