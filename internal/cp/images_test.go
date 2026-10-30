package cp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseImage(t *testing.T) {
	d := "sha256:" + strings.Repeat("ab", 32)
	for _, c := range []struct{ in, host, repo, tag, digest string }{
		{"nginx", "docker.io", "library/nginx", "latest", ""},
		{"nginx:1.27", "docker.io", "library/nginx", "1.27", ""},
		{"docker.io/traefik/whoami:v1.10", "docker.io", "traefik/whoami", "v1.10", ""},
		{"index.docker.io/library/redis", "docker.io", "library/redis", "latest", ""},
		{"ghcr.io/acme/api:v2", "ghcr.io", "acme/api", "v2", ""},
		{"localhost:5000/app", "localhost:5000", "app", "latest", ""},
		{"localhost/app:dev", "localhost", "app", "dev", ""},
		{"registry.example.com:443/a/b/c:tag", "registry.example.com:443", "a/b/c", "tag", ""},
		{"quay.io/x/y@" + d, "quay.io", "x/y", "", d},
		{"quay.io/x/y:1@" + d, "quay.io", "x/y", "1", d},
	} {
		r, err := parseImage(c.in)
		if err != nil || r.host != c.host || r.repo != c.repo || r.tag != c.tag || r.digest != c.digest {
			t.Errorf("parseImage(%q) = %+v, %v", c.in, r, err)
		}
	}
	for _, bad := range []string{"Nginx", "nginx@sha256:abc", "nginx:", "ghcr.io/", "a//b"} {
		if r, err := parseImage(bad); err == nil {
			t.Errorf("parseImage(%q) = %+v, want an error", bad, r)
		}
	}
	if h := (imageRef{host: "docker.io"}).apiHost(); h != "registry-1.docker.io" {
		t.Errorf("Docker Hub's API host: %s", h)
	}
}

// Machines run the full name at the digest: never a short name Podman could
// look up in another registry, and never the tag.
func TestPinned(t *testing.T) {
	d, old := "sha256:"+strings.Repeat("1", 64), "sha256:"+strings.Repeat("0", 64)
	for in, want := range map[string]string{
		"nginx:1.27":                 "docker.io/library/nginx@" + d,
		"localhost:5000/app:dev":     "localhost:5000/app@" + d,
		"ghcr.io/acme/api@" + old:    "ghcr.io/acme/api@" + d,
		"docker.io/traefik/whoami":   "docker.io/traefik/whoami@" + d,
		"registry.example.com:443/x": "registry.example.com:443/x@" + d,
	} {
		if got := pinned(in, d); got != want {
			t.Errorf("pinned(%q) = %q, want %q", in, got, want)
		}
	}
	if got := pinned("nginx", ""); got != "nginx" {
		t.Errorf("never pinned: %q", got)
	}
}

func TestParseChallenge(t *testing.T) {
	scheme, p := parseChallenge(`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/nginx:pull,push"`)
	if scheme != "Bearer" || p["realm"] != "https://auth.docker.io/token" || p["service"] != "registry.docker.io" ||
		p["scope"] != "repository:library/nginx:pull,push" {
		t.Fatalf("quoted: %s %v", scheme, p)
	}
	if scheme, p = parseChallenge(`Bearer realm=https://r.example/token,service=reg`); p["realm"] != "https://r.example/token" || p["service"] != "reg" {
		t.Fatalf("unquoted: %s %v", scheme, p)
	}
}

// The check is a HEAD request after an anonymous token, as Docker Hub wants;
// a registry that leaves the digest out is answered with the manifest's hash.
func TestRegistryDigest(t *testing.T) {
	want := "sha256:" + strings.Repeat("1", 64)
	body := []byte(`{"schemaVersion":2}`)
	sum := sha256.Sum256(body)
	var reg *httptest.Server
	var requests atomic.Int32
	reg = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch {
		case r.URL.Path == "/token":
			if r.URL.Query().Get("scope") != "repository:acme/api:pull" || r.URL.Query().Get("service") != "test" {
				http.Error(w, "bad token request", 400)
				return
			}
			w.Write([]byte(`{"token":"t0k"}`))
		case r.Header.Get("Authorization") != "Bearer t0k":
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+reg.URL+`/token",service="test",scope="repository:acme/api:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
		case !strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json"):
			w.WriteHeader(http.StatusNotAcceptable)
		case r.URL.Path == "/v2/acme/api/manifests/v1":
			if r.Method != http.MethodHead {
				t.Errorf("a %s for a tag the registry answers with its digest: HEAD is enough", r.Method)
			}
			w.Header().Set("Docker-Content-Digest", want)
		case r.URL.Path == "/v2/acme/api/manifests/nodigest":
			w.Write(body)
		case r.URL.Path == "/v2/acme/api/manifests/limited":
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer reg.Close()
	host := strings.TrimPrefix(reg.URL, "http://")
	rc := newRegistryClient(true) // the test registry is on loopback, over plain HTTP
	ctx := context.Background()

	if d, err := rc.imageDigest(ctx, host+"/acme/api:v1"); err != nil || d != want {
		t.Fatalf("v1: %q, %v", d, err)
	}
	if d, err := rc.imageDigest(ctx, host+"/acme/api:nodigest"); err != nil || d != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("no digest header: %q, %v", d, err)
	}
	if _, err := rc.imageDigest(ctx, host+"/acme/api:gone"); err == nil || !strings.Contains(err.Error(), "no such image") {
		t.Fatalf("missing tag: %v", err)
	}
	if _, err := rc.imageDigest(ctx, host+"/acme/api:limited"); err == nil || !strings.Contains(err.Error(), "limiting") {
		t.Fatalf("rate limited: %v", err)
	}
	before := requests.Load()
	if d, err := rc.imageDigest(ctx, host+"/acme/api@"+want); err != nil || d != want || requests.Load() != before {
		t.Fatalf("a pinned name needs no request: %q, %v, %d requests", d, err, requests.Load()-before)
	}
	// Outside development, the control plane never calls into its own network.
	if _, err := newRegistryClient(false).imageDigest(ctx, host+"/acme/api:v1"); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("a registry on loopback was reached: %v", err)
	}
}

func TestPublicOnly(t *testing.T) {
	for addr, public := range map[string]bool{
		"127.0.0.1:443": false, "10.0.0.5:443": false, "192.168.1.2:5000": false, "172.16.0.1:443": false,
		"169.254.169.254:80": false, "100.64.0.1:443": false, "0.0.0.0:443": false, "[::1]:443": false,
		"[fd00::1]:443": false, "[fe80::1]:443": false, "[::ffff:127.0.0.1]:443": false,
		"8.8.8.8:443": true, "[2606:4700::1111]:443": true,
	} {
		if err := publicOnly("tcp", addr, nil); (err == nil) != public {
			t.Errorf("%s: %v, want public=%v", addr, err, public)
		}
	}
}
