package cp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Images: an app's image is usually a tag, such as docker.io/alice/api:latest,
// a label its owner can move to a new build at any time. When an app is
// deployed or redeployed, the control plane asks the registry which digest
// (the fingerprint of one exact build) the tag points to, and machines run
// that digest. So every copy runs the same build, a machine that still has an
// old build on disk downloads the new one, and a redeploy can tell whether the
// tag moved.
//
// Only the control plane asks, with a HEAD request: Docker Hub does not count
// those as pulls. Image names come from users, so the client refuses to reach
// loopback, private and link-local addresses: nobody can make the control
// plane call services on its own network.

// imageCheckTimeout bounds one registry check: the token, then the manifest.
const imageCheckTimeout = 10 * time.Second

var (
	digestRe = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	repoRe   = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
	tagRe    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

// manifestTypes are the manifests we accept, a multi-platform index first: its
// digest stands for every platform, and each machine pulls its own.
const manifestTypes = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json"

// imageRef is an image name taken apart.
type imageRef struct {
	host   string // as written, e.g. docker.io or localhost:5000
	repo   string // e.g. library/nginx
	tag    string // e.g. latest
	digest string // set when the name is already pinned: …@sha256:…
}

// parseImage reads an image name the way Docker does: the first part is the
// registry when it looks like a host (it has a dot or a port, or is localhost),
// otherwise the image is on Docker Hub, where one-part names live in library/.
func parseImage(image string) (imageRef, error) {
	var r imageRef
	name := image
	if i := strings.IndexByte(name, '@'); i >= 0 {
		name, r.digest = name[:i], name[i+1:]
		if !digestRe.MatchString(r.digest) {
			return r, fmt.Errorf("%q is not a sha256 digest", r.digest)
		}
	}
	r.host, r.repo = "docker.io", name
	if i := strings.IndexByte(name, '/'); i > 0 {
		if first := name[:i]; strings.ContainsAny(first, ".:") || first == "localhost" {
			r.host, r.repo = first, name[i+1:]
		}
	}
	if i := strings.LastIndexByte(r.repo, ':'); i >= 0 {
		r.repo, r.tag = r.repo[:i], r.repo[i+1:]
		if !tagRe.MatchString(r.tag) {
			return r, fmt.Errorf("%q is not a valid tag", r.tag)
		}
	}
	if r.tag == "" && r.digest == "" {
		r.tag = "latest"
	}
	if r.host == "index.docker.io" {
		r.host = "docker.io"
	}
	if r.host == "docker.io" && !strings.Contains(r.repo, "/") {
		r.repo = "library/" + r.repo
	}
	if !repoRe.MatchString(r.repo) {
		return r, fmt.Errorf("%q is not a valid image name", image)
	}
	return r, nil
}

// apiHost is where the registry's API answers: Docker Hub's is not docker.io.
func (r imageRef) apiHost() string {
	if r.host == "docker.io" {
		return "registry-1.docker.io"
	}
	return r.host
}

// pinned is the name a machine runs: the image at digest, in full, so Podman
// pulls it from the registry that was asked and never guesses one from a
// short name. Without a digest (never checked) it is the image as written.
func pinned(image, digest string) string {
	if digest == "" {
		return image
	}
	r, err := parseImage(image)
	if err != nil {
		return image
	}
	return r.host + "/" + r.repo + "@" + digest
}

// shortDigest is how a digest shows in logs: its first 12 hex digits.
func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		d = d[:12]
	}
	return d
}

// registryClient asks registries what a tag points to.
type registryClient struct {
	http    *http.Client
	private bool // development: private addresses allowed, plain HTTP for them
}

func newRegistryClient(private bool) *registryClient {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	if !private {
		dialer.Control = publicOnly
	}
	rc := &registryClient{private: private}
	rc.http = &http.Client{
		Timeout:   imageCheckTimeout,
		Transport: &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 5 * time.Second, Proxy: nil},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" && !rc.private {
				return errors.New("the registry redirected to plain HTTP")
			}
			return nil
		},
	}
	return rc
}

// publicOnly refuses connections to addresses inside a network: loopback,
// private, link-local (cloud metadata lives there), shared and unspecified.
// It sees the address after DNS, so a name that resolves inside is refused too.
func publicOnly(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || sharedNet.Contains(ip) {
		return fmt.Errorf("%s is not a public address", host)
	}
	return nil
}

// sharedNet is carrier-grade NAT space (RFC 6598), also used by VPN overlays.
var sharedNet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// imageDigest is the digest image's tag points to now. A pinned image is its
// own answer, with no request.
func (rc *registryClient) imageDigest(ctx context.Context, image string) (string, error) {
	r, err := parseImage(image)
	if err != nil {
		return "", err
	}
	if r.digest != "" {
		return r.digest, nil
	}
	scheme := "https"
	if rc.private && isLocalHost(r.apiHost()) {
		scheme = "http"
	}
	u := scheme + "://" + r.apiHost() + "/v2/" + r.repo + "/manifests/" + r.tag
	resp, err := rc.manifest(ctx, http.MethodHead, u, "")
	if err != nil {
		return "", err
	}
	token := ""
	if resp.StatusCode == http.StatusUnauthorized {
		// Registries hand out tokens, anonymous ones for public images:
		// WWW-Authenticate: Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/nginx:pull"
		challenge := resp.Header.Get("WWW-Authenticate")
		resp.Body.Close()
		if token, err = rc.token(ctx, challenge); err != nil {
			return "", err
		}
		if resp, err = rc.manifest(ctx, http.MethodHead, u, token); err != nil {
			return "", err
		}
	}
	defer resp.Body.Close()
	if err := registryStatus(resp); err != nil {
		return "", err
	}
	if d := resp.Header.Get("Docker-Content-Digest"); digestRe.MatchString(d) {
		return d, nil
	}
	// No digest in the answer: a manifest's digest is the SHA-256 of its bytes.
	get, err := rc.manifest(ctx, http.MethodGet, u, token)
	if err != nil {
		return "", err
	}
	defer get.Body.Close()
	if get.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the registry answered %s", get.Status)
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(get.Body, 4<<20)); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// registryStatus says in plain words why a registry did not answer 200.
func registryStatus(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errors.New("the registry refused: the image is private or does not exist")
	case http.StatusNotFound:
		return errors.New("no such image or tag in the registry")
	case http.StatusTooManyRequests:
		return errors.New("the registry is limiting requests: try again in a few minutes")
	}
	return fmt.Errorf("the registry answered %s", resp.Status)
}

func (rc *registryClient) manifest(ctx context.Context, method, u, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", manifestTypes)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := rc.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach the registry: %w", err)
	}
	return resp, nil
}

// token asks the challenge's realm for an anonymous pull token.
func (rc *registryClient) token(ctx context.Context, challenge string) (string, error) {
	scheme, params := parseChallenge(challenge)
	if !strings.EqualFold(scheme, "Bearer") {
		return "", errors.New("the registry wants a password: only public images can be checked")
	}
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Host == "" || (realm.Scheme != "https" && !(rc.private && realm.Scheme == "http")) {
		return "", errors.New("the registry sent an unusable token address")
	}
	q := realm.Query()
	for _, k := range []string{"service", "scope"} {
		if params[k] != "" {
			q.Set(k, params[k])
		}
	}
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := rc.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not get a registry token: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the registry's token service answered %s", resp.Status)
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&t); err != nil {
		return "", errors.New("the registry's token service sent something unreadable")
	}
	if t.Token == "" {
		t.Token = t.AccessToken
	}
	if t.Token == "" {
		return "", errors.New("the registry's token service sent no token")
	}
	return t.Token, nil
}

// parseChallenge reads `Bearer realm="…",service="…",scope="a:b:pull,push"`:
// values may be quoted, and quoted ones may hold commas.
func parseChallenge(h string) (string, map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	params := map[string]string{}
	for rest = strings.TrimSpace(rest); rest != ""; {
		key, after, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		key = strings.ToLower(strings.TrimSpace(key))
		var val string
		if strings.HasPrefix(after, `"`) {
			end := 1
			for end < len(after) && after[end] != '"' {
				if after[end] == '\\' {
					end++
				}
				end++
			}
			val = strings.ReplaceAll(after[1:min(end, len(after))], `\`, "")
			rest = after[min(end+1, len(after)):]
		} else {
			val, rest, _ = strings.Cut(after, ",")
			rest = "," + rest
		}
		params[key] = strings.TrimSpace(val)
		rest = strings.TrimLeft(rest, ", ")
	}
	return scheme, params
}

// isLocalHost is a registry on this machine or a private network: the only
// ones reached over plain HTTP, and only in development.
func isLocalHost(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}
