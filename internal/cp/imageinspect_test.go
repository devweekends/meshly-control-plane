package cp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// imageRegistry is a registry that serves images made in the test, the way
// Docker Hub does: an anonymous token first, manifests by tag or digest, and
// blobs through a redirect to another address (its CDN).
type imageRegistry struct {
	srv       *httptest.Server
	mu        sync.Mutex
	manifests map[string]storedManifest // "repo:tag" and "repo@digest"
	blobs     map[string][]byte         // by digest
	gets      atomic.Int32              // manifest GETs: what Docker Hub counts as pulls
	lie       atomic.Bool               // answer every manifest with other bytes
}

type storedManifest struct {
	body      []byte
	mediaType string
	digest    string
}

const (
	ociIndex    = "application/vnd.oci.image.index.v1+json"
	ociManifest = "application/vnd.oci.image.manifest.v1+json"
	dockerList  = "application/vnd.docker.distribution.manifest.list.v2+json"
)

func newImageRegistry(t *testing.T) *imageRegistry {
	reg := &imageRegistry{manifests: map[string]storedManifest{}, blobs: map[string][]byte{}}
	reg.srv = httptest.NewServer(http.HandlerFunc(reg.serve))
	t.Cleanup(reg.srv.Close)
	return reg
}

func (reg *imageRegistry) host() string { return strings.TrimPrefix(reg.srv.URL, "http://") }

func digestOfBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (reg *imageRegistry) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/token":
		w.Write([]byte(`{"token":"t0k"}`))
		return
	case strings.HasPrefix(r.URL.Path, "/cdn/"): // signed CDN addresses need no token
		reg.mu.Lock()
		b, ok := reg.blobs[strings.TrimPrefix(r.URL.Path, "/cdn/")]
		reg.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write(b)
		return
	case r.Header.Get("Authorization") != "Bearer t0k":
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+reg.srv.URL+`/token",service="test",scope="repository:x:pull"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v2/")
	if repo, ref, ok := strings.Cut(rest, "/manifests/"); ok {
		key := repo + ":" + ref
		if strings.HasPrefix(ref, "sha256:") {
			key = repo + "@" + ref
		}
		reg.mu.Lock()
		m, ok := reg.manifests[key]
		reg.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", m.mediaType)
		w.Header().Set("Docker-Content-Digest", m.digest)
		if r.Method == http.MethodGet {
			reg.gets.Add(1)
			if reg.lie.Load() {
				w.Write([]byte(`{"schemaVersion":2,"mediaType":"` + ociIndex + `","manifests":[]}`))
				return
			}
			w.Write(m.body)
		}
		return
	}
	if _, d, ok := strings.Cut(rest, "/blobs/"); ok {
		http.Redirect(w, r, "/cdn/"+d, http.StatusTemporaryRedirect)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (reg *imageRegistry) putManifest(repo, tag, mediaType string, doc any) string {
	b, _ := json.Marshal(doc)
	d := digestOfBytes(b)
	m := storedManifest{body: b, mediaType: mediaType, digest: d}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.manifests[repo+"@"+d] = m
	if tag != "" {
		reg.manifests[repo+":"+tag] = m
	}
	return d
}

// image adds one build: its config (os/arch and EXPOSE) and manifest, tagged
// tag ("" for untagged, as builds in an index are). It returns the digest.
func (reg *imageRegistry) image(repo, tag, os, arch string, ports ...string) string {
	exposed := map[string]struct{}{}
	for _, p := range ports {
		exposed[p] = struct{}{}
	}
	cfg := map[string]any{"os": os, "architecture": arch, "config": map[string]any{"ExposedPorts": exposed}}
	if len(ports) == 0 {
		cfg["config"] = map[string]any{}
	}
	b, _ := json.Marshal(cfg)
	cd := digestOfBytes(b)
	reg.mu.Lock()
	reg.blobs[cd] = b
	reg.mu.Unlock()
	return reg.putManifest(repo, tag, ociManifest, map[string]any{"schemaVersion": 2, "mediaType": ociManifest,
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": cd, "size": len(b)},
		"layers": []any{}})
}

type platformEntry struct {
	digest, os, arch, variant string
}

// index tags a multi-platform index of the given builds.
func (reg *imageRegistry) index(repo, tag, mediaType string, entries ...platformEntry) string {
	var ms []any
	for _, e := range entries {
		p := map[string]any{"os": e.os, "architecture": e.arch}
		if e.variant != "" {
			p["variant"] = e.variant
		}
		ms = append(ms, map[string]any{"mediaType": ociManifest, "digest": e.digest, "size": 1, "platform": p})
	}
	return reg.putManifest(repo, tag, mediaType, map[string]any{"schemaVersion": 2, "mediaType": mediaType, "manifests": ms})
}

// armOnly is what docker.io/arm64v8/nginx:alpine looks like: an index with an
// ARM build and its build attestation, and nothing for amd64.
func (reg *imageRegistry) armOnly(repo, tag string) {
	arm := reg.image(repo, "", "linux", "arm64", "80/tcp")
	att := reg.image(repo, "", "unknown", "unknown")
	reg.index(repo, tag, ociIndex, platformEntry{arm, "linux", "arm64", "v8"}, platformEntry{att, "unknown", "unknown", ""})
}

// The client reads only manifests and the config: an index is followed to its
// linux/amd64 build, and EXPOSE comes from that build's config.
func TestImageInfo(t *testing.T) {
	reg := newImageRegistry(t)
	reg.armOnly("acme/armonly", "v1")
	amd := reg.image("acme/multi", "", "linux", "amd64", "8080/tcp")
	arm := reg.image("acme/multi", "", "linux", "arm64", "9090/tcp")
	reg.index("acme/multi", "v1", dockerList, platformEntry{arm, "linux", "arm64", "v8"}, platformEntry{amd, "linux", "amd64", ""})
	reg.image("acme/single", "v1", "linux", "amd64", "47300/tcp")
	reg.image("acme/noports", "v1", "linux", "amd64")
	reg.image("acme/several", "v1", "linux", "amd64", "443/tcp", "80", "53/udp")
	reg.image("acme/armsingle", "v1", "linux", "arm64", "80/tcp")
	reg.image("acme/windows", "v1", "windows", "amd64", "80/tcp")

	rc := newRegistryClient(true) // the test registry is on loopback, over plain HTTP
	ctx := context.Background()
	read := func(name string) imageInfo {
		t.Helper()
		image := reg.host() + "/" + name
		d, err := rc.imageDigest(ctx, image)
		if err != nil {
			t.Fatalf("%s: digest: %v", name, err)
		}
		info, err := rc.imageInfo(ctx, image, d)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return info
	}

	if in := read("acme/armonly:v1"); in.Amd64 || strings.Join(in.Platforms, ",") != "linux/arm64/v8" ||
		in.problem() != "This image is built only for ARM (arm64). Our machines are x86 (amd64), so it can't run here." {
		t.Fatalf("ARM only: %+v %q", in, in.problem())
	}
	in := read("acme/multi:v1")
	if !in.Amd64 || strings.Join(in.Platforms, ",") != "linux/arm64/v8,linux/amd64" || len(in.Ports) != 1 || in.Ports[0] != (exposedPort{8080, "tcp"}) {
		t.Fatalf("multi-platform: the amd64 build's ports: %+v", in)
	}
	if in := read("acme/single:v1"); !in.Amd64 || len(in.Ports) != 1 || in.Ports[0].Port != 47300 {
		t.Fatalf("single: %+v", in)
	}
	if in := read("acme/noports:v1"); !in.Amd64 || len(in.Ports) != 0 || portWarning(&in, 80) != "" {
		t.Fatalf("no EXPOSE: no ports and nothing to warn about: %+v", in)
	}
	in = read("acme/several:v1")
	if got, _ := json.Marshal(in.Ports); string(got) != `[{"port":53,"protocol":"udp"},{"port":80,"protocol":"tcp"},{"port":443,"protocol":"tcp"}]` {
		t.Fatalf("several: %s", got)
	}
	if portWarning(&in, 443) != "" || !strings.Contains(portWarning(&in, 8080), "ports 80, 443") {
		t.Fatalf("several: %q", portWarning(&in, 8080))
	}
	if in := read("acme/armsingle:v1"); in.Amd64 || !strings.Contains(in.problem(), "ARM (arm64)") {
		t.Fatalf("a single ARM build: %+v", in)
	}
	if in := read("acme/windows:v1"); in.Amd64 || !strings.Contains(in.problem(), "built only for windows/amd64") {
		t.Fatalf("Windows: %+v %q", in, in.problem())
	}
}

// A registry is untrusted: bytes that don't match the digest asked for are
// refused, and one that can't be reached is an error (the deploy goes on).
func TestImageInfoFailures(t *testing.T) {
	reg := newImageRegistry(t)
	d := reg.image("acme/api", "v1", "linux", "amd64", "80/tcp")
	rc := newRegistryClient(true)
	ctx := context.Background()
	reg.lie.Store(true)
	if _, err := rc.imageInfo(ctx, reg.host()+"/acme/api:v1", d); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("other bytes: %v", err)
	}
	reg.lie.Store(false)
	if _, err := rc.imageInfo(ctx, reg.host()+"/acme/api:v1", "sha256:"+strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "no such image") {
		t.Fatalf("unknown digest: %v", err)
	}
	down := httptest.NewServer(http.NotFoundHandler())
	host := strings.TrimPrefix(down.URL, "http://")
	down.Close()
	if _, err := rc.imageInfo(ctx, host+"/acme/api:v1", d); err == nil || !strings.Contains(err.Error(), "could not reach the registry") {
		t.Fatalf("registry down: %v", err)
	}
	// Outside development, registries on private addresses are never reached.
	if _, err := newRegistryClient(false).imageInfo(ctx, reg.host()+"/acme/api:v1", d); err == nil {
		t.Fatal("a loopback registry was reached")
	}
}

// What was read at a digest never changes: the second look costs no pull.
func TestImageInfoIsKeptByDigest(t *testing.T) {
	reg := newImageRegistry(t)
	amd := reg.image("acme/multi", "", "linux", "amd64", "8080/tcp")
	d := reg.index("acme/multi", "v1", ociIndex, platformEntry{amd, "linux", "amd64", ""})
	cache := newImageInfoCache(newRegistryClient(true).imageInfo)
	image := reg.host() + "/acme/multi:v1"
	for range 3 {
		if in, err := cache.get(context.Background(), image, d); err != nil || !in.Amd64 {
			t.Fatalf("%+v %v", in, err)
		}
	}
	if n := reg.gets.Load(); n != 2 { // the index and the amd64 manifest, once
		t.Fatalf("%d manifest GETs, want 2", n)
	}
}

// imageServer is a test control plane that reads images from reg.
func imageServer(t *testing.T) (*Server, string, *imageRegistry) {
	t.Helper()
	s, base := newTestServer(t)
	reg := newImageRegistry(t)
	rc := newRegistryClient(true)
	s.digestOf, s.imageInfoOf = rc.imageDigest, newImageInfoCache(rc.imageInfo).get
	return s, base, reg
}

// The deploy form asks before deploying: the port to start from, and whether
// the image runs here at all. A registry that can't be asked is no error.
func TestInspectImage(t *testing.T) {
	_, base, reg := imageServer(t)
	reg.image("minorsoft/roasted-api", "latest", "linux", "amd64", "47300/tcp")
	reg.armOnly("arm64v8/nginx", "alpine")
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	look := func(image string) imageInspectView {
		t.Helper()
		var v imageInspectView
		if code := alice.do("GET", "/api/v1/images/inspect?image="+image, nil, &v); code != 200 {
			t.Fatalf("%s: %d", image, code)
		}
		return v
	}
	if v := look(reg.host() + "/minorsoft/roasted-api:latest"); !v.Checked || !v.RunsHere || v.Port != 47300 || v.Digest == "" || v.Problem != "" {
		t.Fatalf("roasted-api: %+v", v)
	}
	if v := look(reg.host() + "/arm64v8/nginx:alpine"); !v.Checked || v.RunsHere || !strings.Contains(v.Problem, "only for ARM (arm64)") {
		t.Fatalf("ARM only: %+v", v)
	}
	if v := look(reg.host() + "/nobody/here:v1"); v.Checked || !v.RunsHere || !strings.Contains(v.Note, "no such image") || v.Ports == nil {
		t.Fatalf("unknown image: %+v", v)
	}
	if code := alice.do("GET", "/api/v1/images/inspect?image=-rm", nil, nil); code != 400 {
		t.Fatalf("not an image name: %d", code)
	}
	if code := newWeb(t, base).do("GET", "/api/v1/images/inspect?image=nginx", nil, nil); code != 401 {
		t.Fatalf("signed out: %d", code)
	}
}

// At deploy, an image with no build for our machines is refused before it
// reaches one; a port the image doesn't listen on is allowed with a warning.
func TestDeployReadsTheImage(t *testing.T) {
	_, base, reg := imageServer(t)
	reg.image("minorsoft/roasted-api", "latest", "linux", "amd64", "47300/tcp")
	reg.armOnly("arm64v8/nginx", "alpine")
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	roasted, arm := reg.host()+"/minorsoft/roasted-api:latest", reg.host()+"/arm64v8/nginx:alpine"

	var e map[string]string
	if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "armed", "image": arm, "port": 80}, &e); code != 400 ||
		e["error"] != "This image is built only for ARM (arm64). Our machines are x86 (amd64), so it can't run here." {
		t.Fatalf("ARM only: %d %v", code, e)
	}
	dep := deploy(t, alice, map[string]any{"name": "roastanas", "image": roasted, "port": 80})
	if len(dep.Warnings) != 1 || !strings.Contains(dep.Warnings[0], "listens on port 47300, but you chose port 80") || dep.Digest == "" {
		t.Fatalf("the 2026-11-18 mistake: %+v", dep.Warnings)
	}
	if got := getDeployment(t, alice, "roastanas"); got.Warnings != nil || got.Port != 80 {
		t.Fatalf("the owner may know better: deployed as asked, warned once: %+v", got)
	}
	if dep := deploy(t, alice, map[string]any{"name": "roasted", "image": roasted, "port": 47300}); dep.Warnings != nil {
		t.Fatalf("the right port: %v", dep.Warnings)
	}
	// A registry that can't be asked: deployed as before, unpinned and unwarned.
	if dep := deploy(t, alice, map[string]any{"name": "elsewhere", "image": reg.host() + "/nobody/here:v1", "port": 80}); dep.Warnings != nil || dep.Digest != "" {
		t.Fatalf("unknown image: %+v", dep)
	}
	// Jobs too: one that can't run would fail on every run.
	if code := alice.do("POST", "/api/v1/jobs", map[string]any{"name": "armjob", "image": arm}, &e); code != 400 || !strings.Contains(e["error"], "ARM") {
		t.Fatalf("ARM job: %d %v", code, e)
	}
	if code := alice.do("POST", "/api/v1/jobs", map[string]any{"name": "job", "image": roasted}, nil); code != 200 {
		t.Fatalf("job: %d", code)
	}
	if code := alice.do("PUT", "/api/v1/jobs/job", map[string]any{"image": arm}, &e); code != 400 || !strings.Contains(e["error"], "ARM") {
		t.Fatalf("job changed to ARM: %d %v", code, e)
	}
}

// A tag that moves to a build our machines can't run is not rolled out: the
// app keeps the build it runs.
func TestRedeployRefusesAnArmBuild(t *testing.T) {
	_, base, reg := imageServer(t)
	first := reg.image("acme/api", "latest", "linux", "amd64", "8080/tcp")
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	image := reg.host() + "/acme/api:latest"
	dep := deploy(t, alice, map[string]any{"name": "shop", "image": image, "port": 8080})
	if dep.Digest != first || dep.Warnings != nil {
		t.Fatalf("%+v", dep)
	}
	reg.armOnly("acme/api", "latest")
	var e map[string]string
	if code := alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, &e); code != 400 || !strings.Contains(e["error"], "only for ARM") {
		t.Fatalf("redeploy to ARM: %d %v", code, e)
	}
	if got := getDeployment(t, alice, "shop"); got.Digest != first {
		t.Fatalf("the app moved to %s", got.Digest)
	}
	// A new amd64 build on another port: rolled out, with a warning.
	reg.image("acme/api", "latest", "linux", "amd64", "3000/tcp")
	var r struct {
		Updated  bool     `json:"updated"`
		Warnings []string `json:"warnings"`
	}
	if code := alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, &r); code != 200 || !r.Updated ||
		len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "port 3000, but you chose port 8080") {
		t.Fatalf("redeploy to another port: %d %+v", code, r)
	}
}
