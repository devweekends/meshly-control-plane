package cp

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A dashboard served from another host (DASHBOARD_URL, such as Vercel): the
// links people follow point at it, machines keep the control plane's own
// address, and its pages may open WebSockets here.
func TestDashboardServedElsewhere(t *testing.T) {
	srv, base := newTestServerWith(t, func(c *Config) { c.DashboardURL = "https://app.cc.test/" })

	// The page a terminal sends people to is the dashboard's.
	if _, st := startDevice(t, base, map[string]any{"purpose": "login"}); !strings.HasPrefix(st.Page, "https://app.cc.test/activate?code=") {
		t.Fatalf("device page: %s", st.Page)
	}
	// Invite links too.
	admin := newWeb(t, base)
	signup(t, admin, "admin@acme.test", roleConsumer, "create:Acme")
	if d := orgOf(t, admin); !strings.HasPrefix(d.InviteURL, "https://app.cc.test/signup?invite=") ||
		!strings.HasPrefix(d.MaintainerURL, "https://app.cc.test/signup?invite=") {
		t.Fatalf("invite links: %+v", d)
	}
	// Machines keep the control plane's address.
	var jc map[string]string
	if code := admin.do("GET", "/api/v1/join-config", nil, &jc); code != 200 || jc["server"] != "https://cc.test" {
		t.Fatalf("join config: %d %v", code, jc)
	}
	// Sign-in callbacks come back through the dashboard's host, so the
	// session cookie lands there.
	if got := srv.googleCallback(); got != "https://app.cc.test/api/v1/auth/google/callback" {
		t.Fatalf("Google callback: %s", got)
	}
	if got := srv.githubCallback(); got != "https://app.cc.test/api/v1/github/callback" {
		t.Fatalf("GitHub callback: %s", got)
	}
	// WebSockets from the dashboard's pages pass the Origin check.
	for origin, want := range map[string]bool{
		"https://app.cc.test": true, "https://cc.test": true, "": true, "https://evil.example": false,
	} {
		r := httptest.NewRequest("GET", "http://10.0.0.1/api/v1/vps/box/terminal", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if got := srv.sameOrigin(r); got != want {
			t.Errorf("Origin %q: %v, want %v", origin, got, want)
		}
	}
	// Its own host is the platform's, not a custom domain anyone may claim.
	if !srv.platformHost("app.cc.test") {
		t.Error("the dashboard's host is claimable as a custom domain")
	}
}

// The download page learns what this server offers, and where, from a
// public list; and nothing under /api/ may be cached by a proxy in front.
func TestDownloadsList(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Meshly.zip"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, base := newTestServerWith(t, func(c *Config) { c.DownloadDir = dir })
	resp, err := http.Get(base + "/api/v1/downloads")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		Server string           `json:"server"`
		Files  map[string]int64 `json:"files"`
	}
	json.NewDecoder(resp.Body).Decode(&got)
	if resp.StatusCode != 200 || got.Server != "https://cc.test" || len(got.Files) != 1 || got.Files["Meshly.zip"] != 5 {
		t.Fatalf("downloads: %d %+v", resp.StatusCode, got)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control on /api/: %q", cc)
	}
}

// Once the dashboard is served from another host, its pages on the control
// plane's own address send people there; files, the API, downloads and
// install scripts stay here.
func TestPagesMoveToTheDashboard(t *testing.T) {
	srv, _ := newTestServerWith(t, func(c *Config) { c.DashboardURL = "https://app.cc.test/" })
	h := srv.Handler()
	get := func(method, target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
		return rec
	}
	for path, want := range map[string]string{
		"/":                         "https://app.cc.test/",
		"/deployments/web?tab=logs": "https://app.cc.test/deployments/web?tab=logs",
		"/activate?code=ABCD-EFGH":  "https://app.cc.test/activate?code=ABCD-EFGH",
		"/signup?invite=abc":        "https://app.cc.test/signup?invite=abc",
		"/reset":                    "https://app.cc.test/reset",
	} {
		for _, method := range []string{"GET", "HEAD"} {
			rec := get(method, "http://cc.test"+path)
			if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != want {
				t.Errorf("%s %s: %d to %q, want %q", method, path, rec.Code, rec.Header().Get("Location"), want)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("%s %s: Cache-Control %q", method, path, cc)
			}
		}
	}

	// A path that looks like another host stays on this one: the router tidies
	// it first, and the tidied path then goes to the dashboard.
	if loc := get("GET", "http://cc.test//evil.example/").Header().Get("Location"); loc != "/evil.example/" {
		t.Errorf("//evil.example/: to %q", loc)
	}
	if loc := get("GET", "http://cc.test/evil.example/").Header().Get("Location"); loc != "https://app.cc.test/evil.example/" {
		t.Errorf("/evil.example/: to %q", loc)
	}

	// What stays: the dashboard's files (for tabs opened before the move),
	// the API, install scripts and downloads.
	assets, err := fs.ReadDir(webFiles, "ui/assets")
	if err != nil || len(assets) == 0 {
		t.Fatalf("no embedded assets: %v", err)
	}
	for path, want := range map[string]int{
		"/favicon.svg":                200,
		"/assets/" + assets[0].Name(): 200,
		"/api/v1/join-config":         200,
		"/api/v1/no-such-thing":       404,
		"/install.sh":                 200,
		"/install-gateway.sh":         200,
		"/download/Meshly.zip":        404, // no downloads in tests; not moved
	} {
		if rec := get("GET", "http://cc.test"+path); rec.Code != want {
			t.Errorf("GET %s: %d, want %d (Location %q)", path, rec.Code, want, rec.Header().Get("Location"))
		}
	}
	if body := get("GET", "http://cc.test/install.sh").Body.String(); !strings.Contains(body, "https://cc.test") {
		t.Error("the install script lost the control plane's address")
	}

	// A request that already reached the dashboard's host gets the page, so
	// a DNS record pointed here by mistake can't loop.
	if rec := get("GET", "http://app.cc.test/deployments"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "<html") {
		t.Errorf("at the dashboard's host: %d", rec.Code)
	}
}

// Without DASHBOARD_URL, or with it set to the control plane's own address,
// the control plane serves the dashboard as before.
func TestPagesStayWithoutADashboardElsewhere(t *testing.T) {
	for _, dash := range []string{"", "https://cc.test/"} {
		srv, _ := newTestServerWith(t, func(c *Config) { c.DashboardURL = dash })
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "http://cc.test/deployments", nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<html") {
			t.Errorf("DASHBOARD_URL %q: %d to %q", dash, rec.Code, rec.Header().Get("Location"))
		}
	}
}
