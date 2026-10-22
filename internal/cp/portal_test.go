package cp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyp/internal/proto"
)

// browser is one person's browser: it keeps their session cookie.
type browser struct {
	t    *testing.T
	base string
	c    *http.Client
}

func newBrowser(t *testing.T, base string) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: base, c: &http.Client{Jar: jar}}
}

// do sends in as JSON, decodes the answer into out, and returns the status code.
func (b *browser) do(method, path string, in, out any) int {
	b.t.Helper()
	return send(b.t, b.c, method, b.base+path, "", in, out)
}

func send(t *testing.T, c *http.Client, method, url, token string, in, out any) int {
	t.Helper()
	body, _ := json.Marshal(in)
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func TestPortalOrganizationFlow(t *testing.T) {
	s, err := New(Config{Mode: proto.ModeAtrium, DBPath: filepath.Join(t.TempDir(), "cp.db"), PikoSecret: "test",
		Hold: time.Millisecond, OfflineAfter: time.Minute, LostAfter: time.Hour, TokenTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	// Alice signs up and creates her organization; she gets its key.
	alice := newBrowser(t, ts.URL)
	if code := alice.do("POST", "/portal/api/signup", credentials{Email: "Alice@Example.com", Name: "Alice", Password: "correct horse"}, nil); code != 200 {
		t.Fatalf("signup: %d", code)
	}
	var org orgView
	if code := alice.do("POST", "/portal/api/orgs", map[string]string{"name": "Acme Inc", "slug": "acme", "size": "medium"}, &org); code != 200 || !strings.HasPrefix(org.Key, "ok_") {
		t.Fatalf("create org: %d %+v", code, org)
	}

	// A server joins with that key: it belongs to acme at once, cut into 4 units of 500 m and 512 MB.
	var enrolled proto.EnrollResponse
	if code := send(t, http.DefaultClient, "POST", ts.URL+"/agent/v1/enroll", "",
		proto.EnrollRequest{Key: org.Key, Name: "acme-1", CPUMilli: 2000, MemMB: 2048}, &enrolled); code != 200 {
		t.Fatalf("enroll with the org key: %d", code)
	}
	var servers []serverView
	alice.do("GET", "/portal/api/orgs/acme/servers", nil, &servers)
	if len(servers) != 1 || servers[0].Name != "acme-1" || servers[0].Units != 4 {
		t.Fatalf("servers = %+v, want acme-1 with 4 units", servers)
	}

	// Alice invites Bob; Bob signs up with that email and joins through the link.
	var inv inviteView
	if code := alice.do("POST", "/portal/api/orgs/acme/invites", map[string]string{"email": "bob@example.com"}, &inv); code != 200 || inv.Link == "" {
		t.Fatalf("invite: %d %+v", code, inv)
	}
	token := inv.Link[strings.LastIndex(inv.Link, "/")+1:]
	bob := newBrowser(t, ts.URL)
	bob.do("POST", "/portal/api/signup", credentials{Email: "bob@example.com", Name: "Bob", Password: "bobs password"}, nil)
	var joined map[string]string
	if code := bob.do("POST", "/portal/api/invites/"+token+"/accept", nil, &joined); code != 200 || joined["slug"] != "acme" {
		t.Fatalf("accept: %d %v", code, joined)
	}
	if code := bob.do("POST", "/portal/api/invites/"+token+"/accept", nil, nil); code != 404 {
		t.Fatalf("an accepted invitation was usable again: %d", code)
	}

	// Bob deploys an image: it gets the organization's address and goes to a unit on acme's server.
	var app appView
	if code := bob.do("POST", "/portal/api/orgs/acme/apps", map[string]any{"name": "api", "image": "docker.io/traefik/whoami", "port": 80}, &app); code != 200 {
		t.Fatalf("deploy: %d", code)
	}
	if app.URL != "http://api-acme.localhost:8000/" {
		t.Fatalf("app URL = %q", app.URL)
	}
	s.assignOnce()
	var desired proto.SyncResponse
	if code := send(t, http.DefaultClient, "POST", ts.URL+"/agent/v1/sync", enrolled.Token, proto.SyncRequest{}, &desired); code != 200 {
		t.Fatalf("sync: %d", code)
	}
	if len(desired.Instances) != 1 || desired.Instances[0].Endpoint != "api-acme" || desired.Instances[0].Unit == "" ||
		desired.Instances[0].CPUMilli != 500 || desired.Instances[0].MemMB != 512 {
		t.Fatalf("server's desired state = %+v, want api-acme in a 500 m / 512 MB unit", desired.Instances)
	}
	var apps []appView
	alice.do("GET", "/portal/api/orgs/acme/apps", nil, &apps)
	if len(apps) != 1 || apps[0].Name != "api" || apps[0].Status != "starting" || apps[0].CreatedBy != "Bob" {
		t.Fatalf("apps = %+v, want api starting, by Bob", apps)
	}

	// Bob is a member, not an admin.
	if code := bob.do("POST", "/portal/api/orgs/acme/key", nil, nil); code != 403 {
		t.Fatalf("a member made a new key: %d", code)
	}
	// Carol is not in the organization: she cannot see it, nor use an invitation for someone else.
	carol := newBrowser(t, ts.URL)
	carol.do("POST", "/portal/api/signup", credentials{Email: "carol@example.com", Name: "Carol", Password: "carols password"}, nil)
	if code := carol.do("GET", "/portal/api/orgs/acme/apps", nil, nil); code != 404 {
		t.Fatalf("an outsider read the apps: %d", code)
	}
	alice.do("POST", "/portal/api/orgs/acme/invites", map[string]string{"email": "dave@example.com"}, &inv)
	token = inv.Link[strings.LastIndex(inv.Link, "/")+1:]
	if code := carol.do("POST", "/portal/api/invites/"+token+"/accept", nil, nil); code != 403 {
		t.Fatalf("Dave's invitation worked for Carol: %d", code)
	}

	// An image that podman would read as one of its own options is refused.
	if code := bob.do("POST", "/portal/api/orgs/acme/apps", map[string]any{"name": "evil", "image": "--privileged", "port": 80}, nil); code != 400 {
		t.Fatalf("image --privileged: %d, want 400", code)
	}
	// A form post, which a page on another site could send with the cookie, is refused.
	resp, err := http.Post(ts.URL+"/portal/api/login", "application/x-www-form-urlencoded", strings.NewReader("email=a"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("form post: %d, want 415", resp.StatusCode)
	}

	// Deleting the app frees its unit.
	if code := bob.do("DELETE", "/portal/api/orgs/acme/apps/api", nil, nil); code != 200 {
		t.Fatalf("delete app: %d", code)
	}
	alice.do("GET", "/portal/api/orgs/acme/servers", nil, &servers)
	if servers[0].UnitsUsed != 0 {
		t.Fatalf("units in use after delete = %d, want 0", servers[0].UnitsUsed)
	}
}

func TestPasswordHash(t *testing.T) {
	h, err := hashPassword("s3cret pass")
	if err != nil {
		t.Fatal(err)
	}
	if !passwordMatches(h, "s3cret pass") || passwordMatches(h, "s3cret pasS") || passwordMatches("garbage", "x") {
		t.Fatal("password check is wrong")
	}
}
