package cp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Reading an image before it is deployed: which platforms it is built for and
// which ports it says its app listens on (EXPOSE). Two deploys went wrong
// without this: an image built only for ARM was accepted and failed on every
// machine (our machines are x86, linux/amd64), and an image whose app listens
// on 47300 was deployed with port 80, so no tunnel ever opened and visitors
// got 502 Bad Gateway (docs/incidents/2026-11-18-image-port-mismatch-502.md).
//
// Only manifests and the image's config, a small JSON file, are read; layers
// never are. A multi-platform index is followed to its linux/amd64 build. What
// is read at a digest never changes, so it is kept by digest: Docker Hub counts
// manifest GETs as pulls, and the same image is read once however many people
// deploy it (docs/decisions/0026-read-images-before-deploying.md).
//
// The answer is advice, except for one thing: an image with no linux/amd64
// build is refused, since it cannot start anywhere. A registry that can't be
// asked or answers oddly never stops a deploy; it is logged, as before.

const (
	imageInfoTimeout = 8 * time.Second // reading the manifests and config, after the digest
	imageInfoKept    = 500             // images whose details are kept
	maxManifestSize  = 4 << 20
	maxConfigSize    = 4 << 20
	imageLookRate    = 0.5 // images each person may look up a second, over time
	imageLookBurst   = 20  // and how many at once
)

// configTypes are the image configs we read.
const configTypes = "application/vnd.oci.image.config.v1+json, application/vnd.docker.container.image.v1+json, application/json"

// imageInfo is what an image says about itself.
type imageInfo struct {
	// Platforms are its builds, os/arch[/variant], e.g. linux/amd64 and
	// linux/arm64/v8; a single-platform image has one.
	Platforms []string
	// Amd64: it has a build our machines run (linux/amd64).
	Amd64 bool
	// Ports are what the linux/amd64 build declares with EXPOSE.
	Ports []exposedPort
}

// exposedPort is one port an image declares, e.g. 47300/tcp.
type exposedPort struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"` // tcp or udp
}

// tcpPorts are the TCP ports it declares: the ones a web app can answer on.
func (in *imageInfo) tcpPorts() []int {
	var out []int
	for _, p := range in.Ports {
		if p.Protocol == "tcp" {
			out = append(out, p.Port)
		}
	}
	return out
}

// problem says in plain words why an image without a linux/amd64 build can't
// run here.
func (in *imageInfo) problem() string {
	if len(in.Platforms) == 0 {
		return "This image does not say what it is built for, and has no build for our machines (Linux on x86, amd64), so it can't run here."
	}
	arm := true
	var arches []string
	for _, p := range in.Platforms {
		parts := strings.SplitN(p, "/", 3)
		os, arch := parts[0], ""
		if len(parts) > 1 {
			arch = parts[1]
		}
		if os != "linux" || !strings.HasPrefix(arch, "arm") {
			arm = false
		}
		if arch == "arm" && len(parts) == 3 { // 32-bit ARM: the variant matters (v6, v7)
			arch += "/" + parts[2]
		}
		if !slices.Contains(arches, arch) {
			arches = append(arches, arch)
		}
	}
	if arm {
		return "This image is built only for ARM (" + strings.Join(arches, ", ") + "). Our machines are x86 (amd64), so it can't run here."
	}
	return "This image is built only for " + strings.Join(in.Platforms, ", ") + ". Our machines are Linux on x86 (linux/amd64), so it can't run here."
}

// portWarning is what to tell an owner whose port is not one the image says
// its app listens on; "" when it is, or the image declares none.
func portWarning(info *imageInfo, port int) string {
	if info == nil {
		return ""
	}
	tcp := info.tcpPorts()
	if len(tcp) == 0 || slices.Contains(tcp, port) {
		return ""
	}
	if len(tcp) == 1 {
		return fmt.Sprintf("This image says its app listens on port %d, but you chose port %d. If nothing answers on port %d, visitors get 502 Bad Gateway: deploy it again with port %d.",
			tcp[0], port, port, tcp[0])
	}
	list := make([]string, len(tcp))
	for i, p := range tcp {
		list[i] = strconv.Itoa(p)
	}
	return fmt.Sprintf("This image says its app listens on ports %s, but you chose port %d. If nothing answers on port %d, visitors get 502 Bad Gateway.",
		strings.Join(list, ", "), port, port)
}

// --- reading the registry

// manifestDoc is an image manifest or a multi-platform index: the fields we use.
type manifestDoc struct {
	SchemaVersion int    `json:"schemaVersion"`
	MediaType     string `json:"mediaType"`
	Manifests     []struct {
		Digest   string `json:"digest"`
		Platform *struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
			Variant      string `json:"variant"`
		} `json:"platform"`
	} `json:"manifests"` // an index
	Config *struct {
		Digest string `json:"digest"`
	} `json:"config"` // one image
}

func (m *manifestDoc) index(contentType string) bool {
	for _, t := range []string{m.MediaType, contentType} {
		if strings.Contains(t, "image.index") || strings.Contains(t, "manifest.list") {
			return true
		}
	}
	return m.Config == nil && m.Manifests != nil
}

// configDoc is an image's config: the fields we use.
type configDoc struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant"`
	Config       struct {
		ExposedPorts map[string]struct{} `json:"ExposedPorts"`
	} `json:"config"`
}

func platformName(os, arch, variant string) string {
	p := os + "/" + arch
	if variant != "" {
		p += "/" + variant
	}
	return p
}

// exposedPorts reads EXPOSE as an image config keeps it: "47300/tcp", "53/udp",
// or a bare "80", which is TCP.
func exposedPorts(m map[string]struct{}) []exposedPort {
	out := []exposedPort{}
	for k := range m {
		num, proto, _ := strings.Cut(strings.TrimSpace(k), "/")
		n, err := strconv.Atoi(num)
		if err != nil || n <= 0 || n > 65535 {
			continue
		}
		proto = strings.ToLower(proto)
		if proto == "" {
			proto = "tcp"
		}
		if proto != "tcp" && proto != "udp" {
			continue
		}
		out = append(out, exposedPort{Port: n, Protocol: proto})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].Protocol < out[j].Protocol
	})
	return out
}

// imageInfo reads image at digest: its manifest, the linux/amd64 build's
// manifest if the first was an index, and that build's config. Everything read
// is checked against its digest, so a registry can't answer for another image.
func (rc *registryClient) imageInfo(ctx context.Context, image, digest string) (imageInfo, error) {
	r, err := parseImage(image)
	if err != nil {
		return imageInfo{}, err
	}
	scheme := "https"
	if rc.private && isLocalHost(r.apiHost()) {
		scheme = "http"
	}
	return rc.imageInfoAt(ctx, scheme+"://"+r.apiHost()+"/v2/"+r.repo, digest)
}

// imageInfoAt reads the image at digest in the repository whose API is at base
// (https://host/v2/repo), as imageInfo does.
func (rc *registryClient) imageInfoAt(ctx context.Context, base, digest string) (imageInfo, error) {
	var info imageInfo
	if !digestRe.MatchString(digest) {
		return info, fmt.Errorf("%q is not a sha256 digest", digest)
	}
	sess := &registrySession{rc: rc}
	m, ctype, err := sess.manifest(ctx, base, digest)
	if err != nil {
		return info, err
	}
	if m.index(ctype) {
		pick := ""
		for _, e := range m.Manifests {
			p := e.Platform
			if p == nil || p.OS == "unknown" || p.Architecture == "unknown" { // build attestations, not images
				continue
			}
			name := platformName(p.OS, p.Architecture, p.Variant)
			if !slices.Contains(info.Platforms, name) {
				info.Platforms = append(info.Platforms, name)
			}
			if p.OS == "linux" && p.Architecture == "amd64" && pick == "" {
				pick = e.Digest
			}
		}
		if pick == "" {
			return info, nil // nothing for our machines: no need to read further
		}
		if !digestRe.MatchString(pick) {
			return info, fmt.Errorf("the index lists %q, not a sha256 digest", pick)
		}
		info.Amd64 = true
		if m, ctype, err = sess.manifest(ctx, base, pick); err != nil {
			return info, err
		}
		if m.index(ctype) {
			return info, errors.New("the linux/amd64 entry is another index")
		}
	}
	if m.Config == nil || !digestRe.MatchString(m.Config.Digest) {
		return info, errors.New("the manifest names no config")
	}
	body, _, err := sess.fetch(ctx, base+"/blobs/"+m.Config.Digest, configTypes, maxConfigSize)
	if err != nil {
		return info, err
	}
	if !matches(body, m.Config.Digest) {
		return info, errors.New("the config does not match its digest")
	}
	var c configDoc
	if err := json.Unmarshal(body, &c); err != nil {
		return info, errors.New("the config is not readable JSON")
	}
	if len(info.Platforms) == 0 { // one build: its config says what for
		if c.OS == "" || c.Architecture == "" {
			return info, errors.New("the image does not say what it is built for")
		}
		info.Platforms = []string{platformName(c.OS, c.Architecture, c.Variant)}
		info.Amd64 = c.OS == "linux" && c.Architecture == "amd64"
	}
	info.Ports = exposedPorts(c.Config.ExposedPorts)
	return info, nil
}

func matches(body []byte, digest string) bool {
	sum := sha256.Sum256(body)
	return "sha256:"+hex.EncodeToString(sum[:]) == digest
}

// registrySession is a few requests to one repository, sharing one token.
type registrySession struct {
	rc    *registryClient
	token string
}

// manifest reads the manifest at digest.
func (s *registrySession) manifest(ctx context.Context, base, digest string) (*manifestDoc, string, error) {
	body, ctype, err := s.fetch(ctx, base+"/manifests/"+digest, manifestTypes, maxManifestSize)
	if err != nil {
		return nil, "", err
	}
	if !matches(body, digest) {
		return nil, "", errors.New("the manifest does not match its digest")
	}
	var m manifestDoc
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, "", errors.New("the manifest is not readable JSON")
	}
	if m.SchemaVersion != 2 {
		return nil, "", fmt.Errorf("manifest schema version %d is not read", m.SchemaVersion)
	}
	return &m, ctype, nil
}

// fetch GETs u, asking for a token once if the registry wants one. Blobs may
// redirect to a CDN: the client follows HTTPS redirects, and Go does not send
// the token to another host.
func (s *registrySession) fetch(ctx context.Context, u, accept string, limit int64) ([]byte, string, error) {
	resp, err := s.get(ctx, u, accept)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode == http.StatusUnauthorized && s.token == "" {
		challenge := resp.Header.Get("WWW-Authenticate")
		resp.Body.Close()
		if s.token, err = s.rc.token(ctx, challenge); err != nil {
			return nil, "", err
		}
		if resp, err = s.get(ctx, u, accept); err != nil {
			return nil, "", err
		}
	}
	defer resp.Body.Close()
	if err := registryStatus(resp); err != nil {
		return nil, "", err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", fmt.Errorf("reading from the registry: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, "", errors.New("the registry sent more than an image's details should take")
	}
	return body, resp.Header.Get("Content-Type"), nil
}

func (s *registrySession) get(ctx context.Context, u, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	resp, err := s.rc.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach the registry: %w", err)
	}
	return resp, nil
}

// --- kept by digest

// imageInfoCache keeps what was read for each image digest: it never changes.
type imageInfoCache struct {
	read  func(ctx context.Context, image, digest string) (imageInfo, error)
	mu    sync.Mutex
	kept  map[string]imageInfo
	order []string // oldest first
}

func newImageInfoCache(read func(ctx context.Context, image, digest string) (imageInfo, error)) *imageInfoCache {
	return &imageInfoCache{read: read, kept: map[string]imageInfo{}}
}

// get is image's details at digest. The key has the repository too, so one
// registry's answer is never used for another's image.
func (c *imageInfoCache) get(ctx context.Context, image, digest string) (imageInfo, error) {
	r, err := parseImage(image)
	if err != nil {
		return imageInfo{}, err
	}
	key := r.host + "/" + r.repo + "@" + digest
	c.mu.Lock()
	info, ok := c.kept[key]
	c.mu.Unlock()
	if ok {
		return info, nil
	}
	if info, err = c.read(ctx, image, digest); err != nil {
		return info, err
	}
	c.mu.Lock()
	if _, ok := c.kept[key]; !ok {
		c.kept[key] = info
		c.order = append(c.order, key)
		if len(c.order) > imageInfoKept {
			delete(c.kept, c.order[0])
			c.order = c.order[1:]
		}
	}
	c.mu.Unlock()
	return info, nil
}

// --- deploying

// ownImage is an image in this control plane's registry: built here. What it
// was built for is read when its build ends (builtPlatforms, builds.go), so a
// deploy does not read it again.
func (s *Server) ownImage(image string) bool {
	if s.cfg.RegistryHost == "" {
		return false
	}
	r, err := parseImage(image)
	return err == nil && strings.EqualFold(r.host, s.cfg.RegistryHost)
}

// readImage reads image's details at digest for a deploy. Its only error is an
// image that can't run on our machines; details that can't be read are logged
// (what says whose deploy it is) and come back nil.
func (s *Server) readImage(ctx context.Context, what, image, digest string) (*imageInfo, error) {
	if digest == "" || s.ownImage(image) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, imageInfoTimeout)
	defer cancel()
	info, err := s.imageInfoOf(ctx, image, digest)
	if err != nil {
		log.Printf("%s: could not read what %s is built for (%v): deploying it anyway", what, image, err)
		return nil, nil
	}
	if !info.Amd64 {
		log.Printf("%s: %s refused: built only for %s", what, image, strings.Join(info.Platforms, ", "))
		return nil, errors.New(info.problem())
	}
	s.notePlatforms(image, digest, info.Platforms) // which machines' CPUs can run it (arch.go)
	return &info, nil
}

// lookAtImage pins image to the digest its tag points to now and reads its
// details. A registry that can't be asked is no reason to refuse: the digest is
// then "" and machines run the tag, as before.
func (s *Server) lookAtImage(ctx context.Context, what, image string) (string, *imageInfo, error) {
	dctx, cancel := context.WithTimeout(ctx, imageCheckTimeout)
	digest, err := s.digestOf(dctx, image)
	cancel()
	if err != nil {
		log.Printf("%s: %s not pinned to a digest (%v): machines run the tag", what, image, err)
		return "", nil, nil
	}
	info, err := s.readImage(ctx, what, image, digest)
	return digest, info, err
}

// --- the deploy form asks first

// imageInspectView is what the deploy form gets about an image.
type imageInspectView struct {
	Image string `json:"image"`
	// Checked: its details were read. If not, Note says why, and the deploy
	// goes ahead as it would have.
	Checked   bool          `json:"checked"`
	Note      string        `json:"note,omitempty"`
	Digest    string        `json:"digest,omitempty"`
	Platforms []string      `json:"platforms,omitempty"`
	RunsHere  bool          `json:"runs_here"`         // false only when we know it can't
	Problem   string        `json:"problem,omitempty"` // why it can't, in plain words
	Ports     []exposedPort `json:"ports"`             // what it declares with EXPOSE
	Port      int           `json:"port,omitempty"`    // its only TCP port: what the form starts from
}

func (s *Server) handleInspectImage(w http.ResponseWriter, r *http.Request, u account) {
	image := strings.TrimSpace(r.URL.Query().Get("image"))
	if !imageRe.MatchString(image) {
		fail(w, 400, "that is not an image name, e.g. docker.io/library/nginx:1.27")
		return
	}
	if _, err := parseImage(image); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if !s.imageLimit.allow(u.ID) {
		fail(w, 429, "you have looked up many images just now: wait a minute and try again")
		return
	}
	v := imageInspectView{Image: image, RunsHere: true, Ports: []exposedPort{}}
	if s.ownImage(image) {
		v.Note = "Images built here are made for our machines."
		writeJSON(w, 200, v)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), imageCheckTimeout)
	digest, err := s.digestOf(ctx, image)
	cancel()
	if err != nil {
		v.Note = "We couldn't read this image's details (" + err.Error() + "). You can still deploy it: check its port yourself."
		writeJSON(w, 200, v)
		return
	}
	v.Digest = digest
	ctx, cancel = context.WithTimeout(r.Context(), imageInfoTimeout)
	info, err := s.imageInfoOf(ctx, image, digest)
	cancel()
	if err != nil {
		log.Printf("web: %s looked up %s: details not read (%v)", u.Email, image, err)
		v.Note = "We couldn't read this image's details (" + err.Error() + "). You can still deploy it: check its port yourself."
		writeJSON(w, 200, v)
		return
	}
	v.Checked, v.Platforms, v.RunsHere = true, info.Platforms, info.Amd64
	if info.Ports != nil {
		v.Ports = info.Ports
	}
	if !info.Amd64 {
		v.Problem = info.problem()
	}
	if tcp := info.tcpPorts(); len(tcp) == 1 {
		v.Port = tcp[0]
	}
	writeJSON(w, 200, v)
}
