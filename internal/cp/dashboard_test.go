package cp

import (
	"encoding/json"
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
