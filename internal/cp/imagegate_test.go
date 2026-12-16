package cp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// A machine pulls only the apps it runs, a build pushes only its own app and
// only while it runs, and no token ever reaches the registry behind.
func TestRegistryGate(t *testing.T) {
	var mu sync.Mutex
	var seen []string // what the registry behind the gate received
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" auth="+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Method == "POST" {
			w.Header().Set("Location", "http://"+r.Host+r.URL.Path+"u-1?_state=x")
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	s, base := newTestServerWith(t, func(c *Config) { c.RegistryURL = upstream.URL })

	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m1 := enroll(t, base, k.Key, "m1")
	m1.sync(proto.SyncRequest{})
	deploy(t, alice, map[string]any{"name": "shop", "image": "docker.io/alice/shop", "port": 8080})
	s.assignOnce()
	if _, ok := specOf(m1); !ok {
		t.Fatal("shop was not placed on m1")
	}
	k2, _ := s.createKey("", "", "", 1, time.Hour)
	m2 := enroll(t, base, k2.Key, "m2") // joins after: runs nothing
	var app string
	s.db.QueryRow(`SELECT id FROM workloads WHERE name = 'shop'`).Scan(&app)
	stranger := "w-00000000"
	s.db.Exec(`INSERT INTO builds(id, workload_id, repo, status, token_hash, created_at) VALUES('b-1', ?, 'https://github.com/alice/shop', 'building', ?, ?)`,
		app, hashToken("build-token"), nowMS())

	call := func(method, path, user, pass string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, nil)
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	repo := "/v2/apps/" + app
	for _, c := range []struct {
		method, path, user, pass string
		want                     int
	}{
		{"GET", "/v2/", "", "", 401},
		{"GET", "/v2/", "machine", "wrong", 401},
		{"GET", "/v2/", "machine", m1.token, 200},
		{"GET", repo + "/manifests/sha256:aa", "machine", m1.token, 200},
		{"HEAD", repo + "/blobs/sha256:aa", "machine", m1.token, 200},
		{"GET", repo + "/manifests/sha256:aa", "machine", m2.token, 403},                // runs no copy of shop
		{"GET", "/v2/apps/" + stranger + "/manifests/latest", "machine", m1.token, 403}, // nor of this one
		{"PUT", repo + "/manifests/latest", "machine", m1.token, 403},                   // machines never push
		{"GET", "/v2/_catalog", "machine", m1.token, 403},
		{"GET", "/v2/library/postgres/manifests/16", "machine", m1.token, 403},
		{"PUT", repo + "/manifests/latest", "build", "build-token", 200},
		{"PUT", "/v2/apps/" + stranger + "/manifests/latest", "build", "build-token", 403},
		{"DELETE", repo + "/manifests/sha256:aa", "build", "build-token", 403},
		{"GET", repo + "/manifests/latest", "build", "wrong", 401},
	} {
		if resp := call(c.method, c.path, c.user, c.pass); resp.StatusCode != c.want {
			t.Errorf("%s %s as %q: %d, want %d", c.method, c.path, c.user, resp.StatusCode, c.want)
		}
	}
	if resp := call("GET", "/v2/", "", ""); resp.Header.Get("WWW-Authenticate") == "" ||
		resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Errorf("clients need the Basic challenge and the API version: %v", resp.Header)
	}

	// Copying a layer in from another app is turned into a plain upload, and
	// the upload address leads back through the gate.
	resp := call("POST", repo+"/blobs/uploads/?mount=sha256:aa&from=apps/"+stranger, "build", "build-token")
	if resp.StatusCode != 202 || !strings.HasPrefix(resp.Header.Get("Location"), repo+"/blobs/uploads/u-1") {
		t.Errorf("upload: %d, Location %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// A finished build's token is worth nothing.
	s.db.Exec(`UPDATE builds SET status = 'done' WHERE id = 'b-1'`)
	if resp := call("PUT", repo+"/manifests/latest", "build", "build-token"); resp.StatusCode != 401 {
		t.Errorf("push after the build ended: %d", resp.StatusCode)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, r := range seen {
		if !strings.HasSuffix(r, " auth=") {
			t.Errorf("a token reached the registry: %s", r)
		}
		if strings.Contains(r, "mount=") || strings.Contains(r, "from=") {
			t.Errorf("a cross-app layer copy reached the registry: %s", r)
		}
		if strings.Contains(r, stranger) || strings.Contains(r, "_catalog") || strings.HasPrefix(r, "DELETE") {
			t.Errorf("the gate let through: %s", r)
		}
	}
	if len(seen) != 5 { // the version check, two pulls, a push and the upload
		t.Errorf("the registry saw %d requests, want 5: %v", len(seen), seen)
	}
}

// Without a registry, /v2/ says so instead of falling through to the dashboard.
func TestNoRegistry(t *testing.T) {
	_, base := newTestServer(t)
	resp, err := http.Get(base + "/v2/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("/v2/ without a registry: %d", resp.StatusCode)
	}
}
