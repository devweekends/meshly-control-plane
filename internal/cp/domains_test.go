package cp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// The name custom domains point at in these tests, and its address.
const (
	testTarget   = "custom.cloud.test"
	testTargetIP = "203.0.113.10"
)

// fakeDNS answers the custom-domain checks: no real DNS in tests.
type fakeDNS struct {
	mu   sync.Mutex
	txt  map[string][]string
	ips  map[string][]net.IP
	errs map[string]error // a lookup of this name fails like this
}

func newFakeDNS() *fakeDNS {
	return &fakeDNS{txt: map[string][]string{}, ips: map[string][]net.IP{}, errs: map[string]error{}}
}

// setTXT sets the TXT records at a host's _meshly-verify name; none: no record.
func (f *fakeDNS) setTXT(host string, values ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.txt[txtPrefix+host] = values
}

func (f *fakeDNS) setIP(host string, ips ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ips[host] = nil
	for _, ip := range ips {
		f.ips[host] = append(f.ips[host], net.ParseIP(ip))
	}
}

// fail makes lookups of name fail with err (nil: answer again).
func (f *fakeDNS) fail(name string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[name] = err
}

func (f *fakeDNS) lookupTXT(_ context.Context, name string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs[name]; err != nil {
		return nil, err
	}
	if v := f.txt[name]; len(v) > 0 {
		return append([]string(nil), v...), nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func (f *fakeDNS) lookupIP(_ context.Context, host string) ([]net.IP, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs[host]; err != nil {
		return nil, err
	}
	if v := f.ips[host]; len(v) > 0 {
		return append([]net.IP(nil), v...), nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

var errDNSTimeout = &net.DNSError{Err: "i/o timeout", Name: "x", IsTimeout: true, IsTemporary: true}

// domainSetup: custom domains on, a fake DNS that knows the target, a CA that
// fails the test if anything asks it for a certificate, and Alice with her app
// shop.
func domainSetup(t *testing.T, edit func(*Config)) (*Server, string, *fakeDNS, *client) {
	t.Helper()
	var asked atomic.Int64
	ca := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.Error(w, "no CA in tests", http.StatusForbidden) // the ACME client retries a 5xx for minutes, not this
	}))
	t.Cleanup(func() {
		ca.Close()
		if n := asked.Load(); n > 0 {
			t.Errorf("the CA was asked %d time(s)", n)
		}
	})
	s, base := newTestServerWith(t, func(c *Config) {
		c.DomainsTarget = testTarget
		c.RegistryHost = "registry.cloud.test"
		c.TunnelURL = "https://tunnel.cloud.test"
		c.ACMEDirectory = ca.URL
		if edit != nil {
			edit(c)
		}
	})
	t.Cleanup(s.dom.warmers.Wait) // no certificate fetch outlives the test
	dns := newFakeDNS()
	dns.setIP(testTarget, testTargetIP)
	s.lookupTXT, s.lookupIP = dns.lookupTXT, dns.lookupIP
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	deploy(t, alice, map[string]any{"name": "shop", "image": "docker.io/traefik/whoami", "port": 80})
	return s, base, dns, alice
}

func domainsPath(app string, host ...string) string {
	p := "/api/v1/deployments/" + app + "/domains"
	for _, h := range host {
		p += "/" + h
	}
	return p
}

// claimHost adds host to app and expects code. On an error the view's Error
// is the error message.
func claimHost(t *testing.T, cl *client, app, host string, want int) domainView {
	t.Helper()
	var v domainView
	if code := cl.do("POST", domainsPath(app), map[string]string{"host": host}, &v); code != want {
		t.Fatalf("add %s to %s: %d, want %d (%+v)", host, app, code, want, v)
	}
	return v
}

func checkNow(t *testing.T, cl *client, app, host string, want int) domainView {
	t.Helper()
	var v domainView
	if code := cl.do("POST", domainsPath(app, host, "verify"), nil, &v); code != want {
		t.Fatalf("check %s of %s: %d, want %d (%+v)", host, app, code, want, v)
	}
	return v
}

func listDomains(t *testing.T, cl *client, app string) []domainView {
	t.Helper()
	var out []domainView
	if code := cl.do("GET", domainsPath(app), nil, &out); code != 200 {
		t.Fatalf("list %s's domains: %d", app, code)
	}
	return out
}

// ago moves a host's last checks back by d, and its last "check now"s, as if
// that much time had passed.
func ago(s *Server, host string, d time.Duration) {
	s.db.Exec(`UPDATE domains SET checked_at = checked_at - ? WHERE host = ?`, d.Milliseconds(), host)
	ids := s.ids(`SELECT id FROM domains WHERE host = ?`, host)
	s.dom.mu.Lock()
	defer s.dom.mu.Unlock()
	for _, id := range ids {
		if last, ok := s.dom.checkedNow[id]; ok {
			s.dom.checkedNow[id] = last.Add(-d)
		}
	}
}

// verifyHost claims host for app, puts its TXT record and address in the DNS,
// and checks it: verified, and pointing here.
func verifyHost(t *testing.T, s *Server, dns *fakeDNS, cl *client, app, host string) domainView {
	t.Helper()
	dns.setIP(host, testTargetIP)
	v := claimHost(t, cl, app, host, 201)
	dns.setTXT(host, v.TXTValue)
	ago(s, host, checkNowEvery+time.Second)
	if v = checkNow(t, cl, app, host, 200); v.Status != domainVerified || !v.Pointing || v.Error != "" || v.VerifiedAt == 0 {
		t.Fatalf("verify %s: %+v", host, v)
	}
	return v
}

func claimID(t *testing.T, s *Server, app, host string) string {
	t.Helper()
	var id string
	if err := s.db.QueryRow(`SELECT d.id FROM domains d JOIN workloads w ON w.id = d.workload_id WHERE w.name = ? AND d.host = ?`, app, host).Scan(&id); err != nil {
		t.Fatalf("no claim of %s by %s: %v", host, app, err)
	}
	return id
}

func claimRec(t *testing.T, s *Server, id string) domainRec {
	t.Helper()
	d, err := s.domainByID(id)
	if err != nil {
		t.Fatalf("claim %s: %v", id, err)
	}
	return d
}

func TestNormalizeHost(t *testing.T) {
	long := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)
	good := map[string]string{
		"shop.example.com":                       "shop.example.com",
		"  Shop.Example.COM.  ":                  "shop.example.com",
		"bücher.example":                         "xn--bcher-kva.example",
		"xn--bcher-kva.example":                  "xn--bcher-kva.example",
		"shop。example。com":                       "shop.example.com",
		"shop.test":                              "shop.test", // the lab's names
		"a-b.c-d.example.com.pk":                 "a-b.c-d.example.com.pk",
		"1password.example":                      "1password.example",
		strings.Repeat("a", 63) + ".example.com": strings.Repeat("a", 63) + ".example.com",
		long:                                     long, // 253 characters
	}
	for in, want := range good {
		if got, err := normalizeHost(in); err != nil || got != want {
			t.Errorf("normalizeHost(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := map[string]string{ // what the message says
		"":                                       "enter a domain name",
		"shop":                                   "full domain name",
		"localhost":                              "full domain name",
		"app.localhost":                          "local network",
		"printer.local":                          "local network",
		"203.0.113.10":                           "IP address",
		"::1":                                    "IP address",
		"[2001:db8::1]":                          "IP address",
		"10.1":                                   "IP address",
		"*.example.com":                          "wildcards",
		"https://shop.example.com/":              "no https://",
		"shop.example.com/path":                  "no https://",
		"shop.example.com:8443":                  "no port",
		"shop..example.com":                      "empty parts",
		".example.com":                           "empty parts",
		"shop.example.com..":                     "empty parts",
		"-shop.example.com":                      "hyphen",
		"shop-.example.com":                      "hyphen",
		"sh_op.example.com":                      "only letters, digits",
		"sh op.example.com":                      "only letters, digits",
		long + "d":                               "253 characters",
		strings.Repeat("a", 64) + ".example.com": "63 characters",
		"ab--cd.example.com":                     "not a valid domain name",
		"xn--zz.example.com":                     "not a valid domain name",
	}
	for in, want := range bad {
		if got, err := normalizeHost(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("normalizeHost(%q) = %q, %v; want an error about %q", in, got, err, want)
		}
	}
	for in, want := range map[string]string{"Shop.Example.com:443": "shop.example.com", "shop.example.com.": "shop.example.com", "[::1]:443": "::1", "shop.test": "shop.test"} {
		if got := requestHost(in); got != want {
			t.Errorf("requestHost(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"https://{name}.meshlycloud.com/": "meshlycloud.com", "http://{name}.localhost:8000/": "localhost",
		"https://{name}-apps.example.com/": "example.com", "https://apps.example.com/{name}/": "apps.example.com"} {
		if got := appDomain(in); got != want {
			t.Errorf("appDomain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDomainsConfig(t *testing.T) {
	for _, c := range []Config{
		{DomainsHTTPS: ":443"},
		{DomainsHTTP: ":80"},
		{DomainsTarget: "custom.example.com", DomainsHTTPS: ":443"}, // no Piko
		{DomainsTarget: "custom.example.com", PikoProxy: "127.0.0.1:8000"},
		{DomainsTarget: "203.0.113.10"},
		{DomainsTarget: "https://custom.example.com"},
	} {
		if err := checkDomainsConfig(&c); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	c := Config{DomainsTarget: " Custom.Example.com. ", DomainsHTTPS: ":443", PikoProxy: "http://127.0.0.1:8000", DomainsResolver: "10.0.0.2"}
	if err := checkDomainsConfig(&c); err != nil || c.DomainsTarget != "custom.example.com" || c.DomainsResolver != "10.0.0.2:53" ||
		c.ACMEDirectory != autocert.DefaultACMEDirectory || c.DomainsCheckEvery != time.Minute {
		t.Fatalf("%v %+v", err, c)
	}
	off := Config{}
	if err := checkDomainsConfig(&off); err != nil {
		t.Fatal(err)
	}
}

func TestDomainsOff(t *testing.T) {
	_, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	deploy(t, alice, map[string]any{"name": "shop", "image": "docker.io/traefik/whoami", "port": 80})
	for _, c := range []struct{ method, path string }{{"GET", domainsPath("shop")}, {"POST", domainsPath("shop")},
		{"POST", domainsPath("shop", "shop.example.com", "verify")}, {"DELETE", domainsPath("shop", "shop.example.com")}} {
		var v domainView
		if code := alice.do(c.method, c.path, map[string]string{"host": "shop.example.com"}, &v); code != 400 || v.Error != "custom domains are off on this server" {
			t.Fatalf("%s %s: %d %q", c.method, c.path, code, v.Error)
		}
	}
}

// The dashboard learns from /api/v1/me whether custom domains are on, and
// whether this control plane serves them over HTTPS (and so gets certificates).
func TestDomainsInMe(t *testing.T) {
	me := func(base string) domainsInfo {
		cl := newWeb(t, base)
		signup(t, cl, "someone@example.com", roleConsumer, "")
		var out struct {
			Domains *domainsInfo `json:"domains"`
		}
		if code := cl.do("GET", "/api/v1/me", nil, &out); code != 200 || out.Domains == nil {
			t.Fatalf("me: %d %+v", code, out)
		}
		return *out.Domains
	}
	_, off := newTestServer(t)
	if d := me(off); d.On || d.HTTPS || d.Target != "" {
		t.Fatalf("off: %+v", d)
	}
	_, verifyOnly, _, _ := domainSetup(t, nil)
	if d := me(verifyOnly); !d.On || d.HTTPS || d.Target != testTarget {
		t.Fatalf("on, no HTTPS listener: %+v", d)
	}
	_, serving, _, _ := domainSetup(t, func(c *Config) { c.DomainsHTTPS = ":443"; c.PikoProxy = "http://127.0.0.1:8000" })
	if d := me(serving); !d.On || !d.HTTPS || d.Target != testTarget {
		t.Fatalf("on, with HTTPS: %+v", d)
	}
}

// Add, list, check now and remove; and what a claim may not be.
func TestDomainsAddCheckRemove(t *testing.T) {
	s, base, dns, alice := domainSetup(t, nil)
	v := claimHost(t, alice, "shop", "  Shop.Example.com. ", 201)
	tok := v.TXTValue
	if v.Host != "shop.example.com" || v.Status != domainPending || v.TXTName != "_meshly-verify.shop.example.com" || len(tok) != 32 ||
		v.CNAME != testTarget || len(v.Addresses) != 0 || v.Pointing || v.CheckedAt == 0 || v.VerifiedAt != 0 ||
		v.URL != "https://shop.example.com/" || !strings.Contains(v.Error, "no TXT record at _meshly-verify.shop.example.com") {
		t.Fatalf("a new claim: %+v", v)
	}
	if v := claimHost(t, alice, "shop", "shop.example.com", 409); v.Error != "this app already has that domain" {
		t.Fatalf("the same name again: %q", v.Error)
	}
	if l := listDomains(t, alice, "shop"); len(l) != 1 || l[0].TXTValue != tok {
		t.Fatalf("list: %+v", l)
	}
	// The check made when it was added doesn't make anyone wait; a second
	// "check now" within checkNowEvery does.
	checkNow(t, alice, "shop", "shop.example.com", 200)
	if v := checkNow(t, alice, "shop", "shop.example.com", 429); v.Error != "wait a few seconds" {
		t.Fatalf("check now twice: %q", v.Error)
	}
	// A record that holds something else.
	dns.setTXT("shop.example.com", "v=spf1 -all")
	ago(s, "shop.example.com", 11*time.Second)
	if v := checkNow(t, alice, "shop", "shop.example.com", 200); v.Status != domainPending || !strings.Contains(v.Error, "does not hold this domain's token") {
		t.Fatalf("with another record: %+v", v)
	}
	// The records go in: verified, and pointing here through the CNAME.
	dns.setTXT("shop.example.com", "v=spf1 -all", " "+tok+" ")
	dns.setIP("shop.example.com", testTargetIP)
	ago(s, "shop.example.com", 11*time.Second)
	v = checkNow(t, alice, "shop", "SHOP.example.com", 200)
	if v.Status != domainVerified || !v.Pointing || v.Error != "" || v.VerifiedAt == 0 {
		t.Fatalf("verified: %+v", v)
	}
	if app, ok := s.domainRoute("shop.example.com"); !ok || app != "shop" {
		t.Fatalf("route: %q %v", app, ok)
	}

	// A second name, made beforehand: the add's own check verifies it at once.
	s.lookupTXT = func(ctx context.Context, name string) ([]string, error) {
		var tok string
		s.db.QueryRow(`SELECT token FROM domains WHERE host = ?`, strings.TrimPrefix(name, txtPrefix)).Scan(&tok)
		return []string{tok}, nil
	}
	if v := claimHost(t, alice, "shop", "www.example.com", 201); v.Status != domainVerified || v.Pointing {
		t.Fatalf("a name proven before it was added: %+v", v)
	}
	s.lookupTXT = dns.lookupTXT

	// Someone else can't see, check or remove them.
	bob := newWeb(t, base)
	signup(t, bob, "bob@example.com", roleConsumer, "")
	for _, c := range []struct{ method, path string }{{"GET", domainsPath("shop")}, {"POST", domainsPath("shop")},
		{"POST", domainsPath("shop", "shop.example.com", "verify")}, {"DELETE", domainsPath("shop", "shop.example.com")}} {
		var v domainView
		if code := bob.do(c.method, c.path, map[string]string{"host": "bob.example.com"}, &v); code != 404 || v.Error != "no such app" {
			t.Fatalf("bob: %s %s: %d %q", c.method, c.path, code, v.Error)
		}
	}

	// Removed: it stops serving at once.
	if code := alice.do("DELETE", domainsPath("shop", "shop.example.com"), nil, nil); code != 204 {
		t.Fatalf("remove: %d", code)
	}
	if _, ok := s.domainRoute("shop.example.com"); ok {
		t.Fatal("a removed name still serves")
	}
	if l := listDomains(t, alice, "shop"); len(l) != 1 || l[0].Host != "www.example.com" {
		t.Fatalf("after removing one: %+v", l)
	}
	for _, c := range []struct{ method, path string }{{"DELETE", domainsPath("shop", "shop.example.com")}, {"POST", domainsPath("shop", "shop.example.com", "verify")}} {
		var v domainView
		if code := alice.do(c.method, c.path, nil, &v); code != 404 || v.Error != "this app has no such domain" {
			t.Fatalf("%s %s: %d %q", c.method, c.path, code, v.Error)
		}
	}
}

func TestDomainsRefusals(t *testing.T) {
	s, _, _, alice := domainSetup(t, nil)
	for host, want := range map[string]string{
		"localhost": "full domain name", "203.0.113.7": "IP address", "*.example.com": "wildcards",
		// The platform's own names: the dashboard, the apps, the registry, the tunnels, the target.
		"cc.test": "belongs to this platform", "x.cc.test": "belongs to this platform", "apps.test": "belongs to this platform",
		"other.apps.test": "belongs to this platform", "registry.cloud.test": "belongs to this platform",
		"tunnel.cloud.test": "belongs to this platform", testTarget: "belongs to this platform", "a." + testTarget: "belongs to this platform",
	} {
		if v := claimHost(t, alice, "shop", host, 400); !strings.Contains(v.Error, want) {
			t.Errorf("%s: %q, want %q", host, v.Error, want)
		}
	}
	claimHost(t, alice, "shop", "www.cloud.test", 201) // a neighbour of the platform's names is fine
	for i := 2; i <= maxDomainsPerApp; i++ {
		claimHost(t, alice, "shop", fmt.Sprintf("n%d.example.com", i), 201)
	}
	if v := claimHost(t, alice, "shop", "one-more.example.com", 400); !strings.Contains(v.Error, "at most 10") {
		t.Fatalf("the 11th: %q", v.Error)
	}
	if v := claimHost(t, alice, "nope", "shop.example.com", 404); v.Error != "no such app" {
		t.Fatalf("no app: %q", v.Error)
	}
	// A job from the CLI is no service. (Alice, the platform admin, may manage it.)
	if _, code, err := s.createWorkload(workloadSpec{WorkloadRequest: proto.WorkloadRequest{Name: "batch", Kind: proto.KindJob,
		Image: "docker.io/library/busybox"}}); err != nil {
		t.Fatalf("job: %d %v", code, err)
	}
	if v := claimHost(t, alice, "batch", "batch.example.com", 400); v.Error != "only services can have custom domains" {
		t.Fatalf("a job: %q", v.Error)
	}
}

// A claim nobody has proven blocks nobody; once one is verified, nobody else
// can add the name, and the others are taken until it goes.
func TestDomainsOneOwner(t *testing.T) {
	s, base, dns, alice := domainSetup(t, nil)
	bob, carol := newWeb(t, base), newWeb(t, base)
	signup(t, bob, "bob@example.com", roleConsumer, "")
	signup(t, carol, "carol@example.com", roleConsumer, "")
	deploy(t, bob, map[string]any{"name": "bobshop", "image": "docker.io/traefik/whoami", "port": 80})
	deploy(t, carol, map[string]any{"name": "carolshop", "image": "docker.io/traefik/whoami", "port": 80})
	const host = "shop.example.com"
	dns.setIP(host, testTargetIP)

	a := claimHost(t, alice, "shop", host, 201)
	b := claimHost(t, bob, "bobshop", host, 201)
	if a.TXTValue == b.TXTValue {
		t.Fatal("two claims share a token")
	}
	// Alice's record would not prove Bob's claim.
	dns.setTXT(host, a.TXTValue)
	ago(s, host, 11*time.Second)
	if v := checkNow(t, bob, "bobshop", host, 200); v.Status != domainPending {
		t.Fatalf("bob with alice's record: %+v", v)
	}
	// Bob proves it first.
	dns.setTXT(host, b.TXTValue)
	ago(s, host, 11*time.Second)
	if v := checkNow(t, bob, "bobshop", host, 200); v.Status != domainVerified {
		t.Fatalf("bob: %+v", v)
	}
	if l := listDomains(t, alice, "shop"); len(l) != 1 || l[0].Status != domainTaken || l[0].Error != msgTaken {
		t.Fatalf("alice's claim once bob's is verified: %+v", l)
	}
	if v := claimHost(t, carol, "carolshop", host, 409); v.Error != "this domain is already connected to an app" {
		t.Fatalf("carol: %q", v.Error)
	}
	// Even with her record in place too, Alice's check leaves it taken.
	dns.setTXT(host, b.TXTValue, a.TXTValue)
	ago(s, host, 11*time.Second)
	if v := checkNow(t, alice, "shop", host, 200); v.Status != domainTaken {
		t.Fatalf("alice with her record: %+v", v)
	}
	if app, _ := s.domainRoute(host); app != "bobshop" {
		t.Fatalf("serves %q", app)
	}
	// The unique index decides a race: Alice's claim was read as pending
	// while Bob's became verified.
	aliceID := claimID(t, s, "shop", host)
	s.db.Exec(`UPDATE domains SET status = 'pending', error = '' WHERE id = ?`, aliceID)
	if err := s.checkDomain(aliceID); err != nil {
		t.Fatal(err)
	}
	if d := claimRec(t, s, aliceID); d.status != domainTaken || d.err != msgTaken {
		t.Fatalf("the race's loser: %+v", d)
	}

	// Bob removes his: Alice's is pending again at once, and her next check verifies it.
	if code := bob.do("DELETE", domainsPath("bobshop", host), nil, nil); code != 204 {
		t.Fatalf("bob removes: %d", code)
	}
	if l := listDomains(t, alice, "shop"); l[0].Status != domainPending || l[0].CheckedAt != 0 {
		t.Fatalf("alice's after bob left: %+v", l[0])
	}
	ago(s, host, 11*time.Second) // her own last "check now" was just now
	if v := checkNow(t, alice, "shop", host, 200); v.Status != domainVerified {
		t.Fatalf("alice: %+v", v)
	}
	if app, _ := s.domainRoute(host); app != "shop" {
		t.Fatalf("serves %q", app)
	}

	// A taken claim also comes back by itself: here the winner's row goes
	// behind this process's back, and the taken claim's check sees it.
	b = claimHost(t, bob, "bobshop", "other.example.com", 201)
	dns.setTXT("other.example.com", b.TXTValue)
	ago(s, "other.example.com", 11*time.Second)
	checkNow(t, bob, "bobshop", "other.example.com", 200)
	cID := claimID(t, s, "bobshop", "other.example.com")
	s.db.Exec(`INSERT INTO domains(id, host, workload_id, created_by, token, status, created_at)
SELECT 'd-taken', host, w.id, 'someone', 'tok', 'taken', 1 FROM domains, workloads w WHERE domains.id = ? AND w.name = 'carolshop'`, cID)
	s.db.Exec(`DELETE FROM domains WHERE id = ?`, cID)
	if err := s.checkDomain("d-taken"); err != nil {
		t.Fatal(err)
	}
	if d := claimRec(t, s, "d-taken"); d.status != domainPending || !strings.Contains(d.err, "does not hold") {
		t.Fatalf("a taken claim whose winner is gone: %+v", d)
	}
}

// A verified claim survives lookups that fail, and lapses after 3 checks in a
// row that find no record.
func TestDomainsLapse(t *testing.T) {
	s, _, dns, alice := domainSetup(t, nil)
	const host = "shop.example.com"
	v := verifyHost(t, s, dns, alice, "shop", host)
	id := claimID(t, s, "shop", host)
	name := txtPrefix + host

	for _, err := range []error{errDNSTimeout, &net.DNSError{Err: "server misbehaving", Name: name, IsTemporary: true}, errors.New("network is unreachable")} {
		dns.fail(name, err)
		for i := 0; i < 4; i++ {
			if err := s.checkDomain(id); err != nil {
				t.Fatal(err)
			}
		}
		if d := claimRec(t, s, id); d.status != domainVerified || d.failures != 0 || !strings.Contains(d.err, "could not look up") {
			t.Fatalf("after failed lookups (%v): %+v", err, d)
		}
	}
	dns.fail(name, nil)
	if _, ok := s.domainRoute(host); !ok {
		t.Fatal("failed lookups stopped the domain")
	}

	// The record goes: two misses, then it is back.
	dns.setTXT(host)
	s.checkDomain(id)
	s.checkDomain(id)
	if d := claimRec(t, s, id); d.status != domainVerified || d.failures != 2 || !strings.Contains(d.err, "2 of 3") {
		t.Fatalf("after 2 misses: %+v", d)
	}
	dns.setTXT(host, v.TXTValue)
	s.checkDomain(id)
	if d := claimRec(t, s, id); d.status != domainVerified || d.failures != 0 || d.err != "" {
		t.Fatalf("the record is back: %+v", d)
	}
	// A record that holds another token counts as missing too.
	dns.setTXT(host, "something else")
	for i := 0; i < lapseAfter; i++ {
		s.checkDomain(id)
	}
	d := claimRec(t, s, id)
	if d.status != domainPending || d.err != msgLapsed || d.verifiedAt != 0 || d.failures != 0 {
		t.Fatalf("after 3 misses: %+v", d)
	}
	if _, ok := s.domainRoute(host); ok {
		t.Fatal("a lapsed domain still serves")
	}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "https://"+host+"/", nil)
	s.DomainsHandler().ServeHTTP(rec, r)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), msgNoApp) {
		t.Fatalf("a lapsed domain's page: %d %q", rec.Code, rec.Body.String())
	}
}

// What counts as a missing record (3 in a row end a verified claim), and what
// proves nothing either way.
func TestDomainsMissingRecords(t *testing.T) {
	s, _, dns, alice := domainSetup(t, nil)
	const host = "shop.example.com"
	v := verifyHost(t, s, dns, alice, "shop", host)
	id := claimID(t, s, "shop", host)
	answer := func(txt []string, err error) {
		s.lookupTXT = func(context.Context, string) ([]string, error) { return txt, err }
	}
	name := txtPrefix + host
	for _, c := range []struct {
		what    string
		txt     []string
		err     error
		missing bool
	}{
		{"no such host", nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}, true},
		{"no such host, not flagged", nil, &net.DNSError{Err: "no such host", Name: name}, true},
		{"an answer with no records", nil, nil, true},
		{"an empty list", []string{}, nil, true},
		{"another value", []string{"v=spf1 -all"}, nil, true},
		{"a lame referral", nil, &net.DNSError{Err: "lame referral", Name: name}, false},
		{"a timeout", nil, errDNSTimeout, false},
		{"a server failure", nil, &net.DNSError{Err: "server misbehaving", Name: name, IsTemporary: true}, false},
	} {
		answer([]string{v.TXTValue}, nil)
		s.checkDomain(id) // proven again: no misses counted
		answer(c.txt, c.err)
		s.checkDomain(id)
		want := 0
		if c.missing {
			want = 1
		}
		if d := claimRec(t, s, id); d.failures != want || d.status != domainVerified {
			t.Errorf("%s: %d miss(es), want %d (%+v)", c.what, d.failures, want, d)
		}
	}
	// A pending claim says which it is: no record yet, or one without its token.
	claimHost(t, alice, "shop", "www.example.com", 201)
	wid := claimID(t, s, "shop", "www.example.com")
	for _, c := range []struct {
		txt  []string
		err  error
		want string
	}{
		{nil, nil, "no TXT record at _meshly-verify.www.example.com yet"},
		{nil, &net.DNSError{Err: "no such host", IsNotFound: true}, "no TXT record at _meshly-verify.www.example.com yet"},
		{[]string{"other"}, nil, "the TXT record at _meshly-verify.www.example.com does not hold this domain's token"},
		{nil, &net.DNSError{Err: "lame referral"}, "could not look up _meshly-verify.www.example.com just now (lame referral)"},
	} {
		answer(c.txt, c.err)
		s.checkDomain(wid)
		if d := claimRec(t, s, wid); d.status != domainPending || !strings.HasPrefix(d.err, c.want) {
			t.Errorf("pending, %v %v: %q", c.txt, c.err, d.err)
		}
	}
}

// Pointing: the host shares an address with the target. It never changes the
// claim's status, and a failed lookup keeps what was known.
func TestDomainsPointing(t *testing.T) {
	s, _, dns, alice := domainSetup(t, nil)
	const host = "shop.example.com"
	verifyHost(t, s, dns, alice, "shop", host)
	id := claimID(t, s, "shop", host)
	for _, c := range []struct {
		set  func()
		want bool
	}{
		{func() { dns.setIP(host, "198.51.100.1") }, false},
		{func() { dns.setIP(host, "198.51.100.1", testTargetIP) }, true},
		{func() { dns.fail(host, errDNSTimeout) }, true}, // unknown: kept
		{func() { dns.fail(host, nil); dns.setIP(host) }, false},
	} {
		c.set()
		s.checkDomain(id)
		if d := claimRec(t, s, id); d.pointing != c.want || d.status != domainVerified {
			t.Fatalf("pointing %v, want %v (%+v)", d.pointing, c.want, d)
		}
	}
	// A root domain gets A and AAAA records instead of a CNAME: the target's
	// addresses, IPv4 first; none when they are unknown.
	dns.setIP(testTarget, "2001:db8::10", testTargetIP)
	s.dom.target = targetEntry{}
	v := claimHost(t, alice, "shop", "example.com", 201)
	if len(v.Addresses) != 2 || v.Addresses[0] != testTargetIP || v.Addresses[1] != "2001:db8::10" || v.CNAME != testTarget {
		t.Fatalf("a root domain: %+v", v)
	}
	dns.fail(testTarget, errDNSTimeout)
	s.dom.target = targetEntry{}
	if l := listDomains(t, alice, "shop"); len(l) != 2 || l[0].Host != "example.com" || len(l[0].Addresses) != 0 || len(l[1].Addresses) != 0 {
		t.Fatalf("the list, newest first, with the target unknown: %+v", l)
	}
}

// The check schedule: young pending claims often, older ones less, verified
// and taken ones every 6 hours; the oldest check first.
func TestDomainsSchedule(t *testing.T) {
	s, _, _, _ := domainSetup(t, nil)
	now := nowMS()
	add := func(id, status string, created, checked time.Duration) {
		at := int64(0) // never checked
		if checked >= 0 {
			at = now - checked.Milliseconds()
		}
		if _, err := s.db.Exec(`INSERT INTO domains(id, host, workload_id, created_by, token, status, checked_at, created_at) VALUES(?,?,?,?,?,?,?,?)`,
			id, id+".example.com", "w-x", "u-x", "t", status, at, now-created.Milliseconds()); err != nil {
			t.Fatal(err)
		}
	}
	add("young-due", domainPending, 10*time.Minute, 70*time.Second)
	add("young-fresh", domainPending, 10*time.Minute, 20*time.Second)
	add("day-due", domainPending, 5*time.Hour, 10*time.Minute)
	add("day-fresh", domainPending, 5*time.Hour, 5*time.Minute)
	add("old-due", domainPending, 48*time.Hour, 61*time.Minute)
	add("old-fresh", domainPending, 48*time.Hour, 30*time.Minute)
	add("verified-due", domainVerified, 48*time.Hour, 7*time.Hour)
	add("verified-fresh", domainVerified, 48*time.Hour, 5*time.Hour)
	add("taken-due", domainTaken, 48*time.Hour, 6*time.Hour+time.Minute)
	add("never", domainPending, 2*time.Hour, -1)
	got := strings.Join(s.dueDomains(now), " ")
	if want := "never verified-due taken-due old-due day-due young-due"; got != want {
		t.Fatalf("due: %s\nwant %s", got, want)
	}
}

// The loop checks what is due.
func TestDomainsLoop(t *testing.T) {
	s, _, dns, alice := domainSetup(t, nil)
	v := claimHost(t, alice, "shop", "shop.example.com", 201)
	dns.setTXT("shop.example.com", v.TXTValue)
	s.domainsOnce(time.Now()) // just checked: not due yet
	if l := listDomains(t, alice, "shop"); l[0].Status != domainPending {
		t.Fatalf("checked again too soon: %+v", l[0])
	}
	ago(s, "shop.example.com", time.Minute)
	s.domainsOnce(time.Now())
	if l := listDomains(t, alice, "shop"); l[0].Status != domainVerified {
		t.Fatalf("the loop's check: %+v", l[0])
	}
}

// The route cache: answers (found or not) are kept for routeTTL, and a change
// made here forgets the host at once.
func TestDomainsRouteCache(t *testing.T) {
	s, _, dns, alice := domainSetup(t, nil)
	const host = "shop.example.com"
	verifyHost(t, s, dns, alice, "shop", host)
	if app, ok := s.domainRoute(host); !ok || app != "shop" {
		t.Fatalf("route: %q", app)
	}
	if _, ok := s.domainRoute("nope.example.com"); ok {
		t.Fatal("an unknown name has an app")
	}
	s.dom.mu.Lock()
	_, kept := s.dom.routes["nope.example.com"]
	s.dom.mu.Unlock()
	if !kept {
		t.Fatal("a name with no app is not remembered")
	}
	// A change behind this process's back shows once the answer is old.
	s.db.Exec(`UPDATE domains SET status = 'pending' WHERE host = ?`, host)
	if _, ok := s.domainRoute(host); !ok {
		t.Fatal("the answer was not kept")
	}
	s.dom.mu.Lock()
	e := s.dom.routes[host]
	e.at = e.at.Add(-routeTTL)
	s.dom.routes[host] = e
	s.dom.mu.Unlock()
	if _, ok := s.domainRoute(host); ok {
		t.Fatal("an old answer was used")
	}
	// Removing the app removes the route at once.
	s.db.Exec(`UPDATE domains SET status = 'verified' WHERE host = ?`, host)
	s.dom.forget(host)
	if _, ok := s.domainRoute(host); !ok {
		t.Fatal("verified again: no route")
	}
	if code := alice.do("DELETE", domainsPath("shop", host), nil, nil); code != 204 {
		t.Fatalf("remove: %d", code)
	}
	if _, ok := s.domainRoute(host); ok {
		t.Fatal("the cache kept a removed name")
	}
}

// fakePiko records what reaches it, answers as the app, and handles a
// protocol switch (as WebSockets do) by echoing a line.
type fakePiko struct {
	*httptest.Server
	seen    chan *http.Request
	release chan struct{} // lets /stream finish
}

func newFakePiko(t *testing.T) *fakePiko {
	p := &fakePiko{seen: make(chan *http.Request, 20), release: make(chan struct{})}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r2 := r.Clone(context.Background())
		r2.Body = io.NopCloser(bytes.NewReader(body))
		p.seen <- r2
		switch {
		case r.Header.Get("Upgrade") == "echo":
			conn, brw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
			brw.Flush()
			line, _ := brw.ReadString('\n')
			brw.WriteString("echo: " + line)
			brw.Flush()
		case r.URL.Path == "/stream":
			io.WriteString(w, "first\n")
			w.(http.Flusher).Flush()
			<-p.release
			io.WriteString(w, "second\n")
		default:
			w.Header().Set("X-App", "shop")
			w.WriteHeader(201)
			io.WriteString(w, "hello from the app")
		}
	}))
	t.Cleanup(func() {
		select {
		case <-p.release:
		default:
			close(p.release)
		}
		p.Server.Close()
	})
	return p
}

// The HTTPS handler: a verified host's requests reach Piko with the app's
// endpoint, the visitor's Host and X-Forwarded-Proto https; streams and
// protocol switches pass; an unknown host gets a 404.
func TestDomainsProxy(t *testing.T) {
	piko := newFakePiko(t)
	s, _, dns, alice := domainSetup(t, func(c *Config) { c.PikoProxy = piko.URL })
	verifyHost(t, s, dns, alice, "shop", "shop.example.com")
	front := httptest.NewTLSServer(s.DomainsHandler())
	defer front.Close()

	req, _ := http.NewRequest("POST", front.URL+"/cart?item=1", strings.NewReader("buy"))
	req.Host = "Shop.Example.com"
	req.Header.Set("X-Piko-Endpoint", "someone-else") // a visitor can't pick the app
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-For", "192.0.2.99")
	resp, err := front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 201 || string(body) != "hello from the app" || resp.Header.Get("X-App") != "shop" {
		t.Fatalf("answer: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	r := <-piko.seen
	got, _ := io.ReadAll(r.Body)
	if r.Host != "Shop.Example.com" || r.Header.Get("x-piko-endpoint") != "shop" || len(r.Header.Values("X-Piko-Endpoint")) != 1 ||
		r.Header.Get("X-Forwarded-Proto") != "https" || r.Header.Get("X-Forwarded-For") != "127.0.0.1" ||
		r.URL.RequestURI() != "/cart?item=1" || r.Method != "POST" || string(got) != "buy" {
		t.Fatalf("what Piko got: host %q, headers %v, %s %s %q", r.Host, r.Header, r.Method, r.URL.RequestURI(), got)
	}

	// A stream passes as it is written.
	req, _ = http.NewRequest("GET", front.URL+"/stream", nil)
	req.Host = "shop.example.com"
	resp, err = front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	<-piko.seen
	first := make(chan string, 1)
	br := bufio.NewReader(resp.Body)
	go func() { line, _ := br.ReadString('\n'); first <- line }()
	select {
	case line := <-first:
		if line != "first\n" {
			t.Fatalf("stream: %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream's first line was held back")
	}
	close(piko.release)
	if rest, _ := io.ReadAll(br); string(rest) != "second\n" {
		t.Fatalf("stream's end: %q", rest)
	}
	resp.Body.Close()

	// An unknown name: 404, and Piko hears nothing.
	req, _ = http.NewRequest("GET", front.URL+"/", nil)
	req.Host = "nope.example.com"
	resp, err = front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 404 || !strings.Contains(string(body), msgNoApp) || len(piko.seen) != 0 {
		t.Fatalf("unknown name: %d %q", resp.StatusCode, body)
	}

	// A protocol switch (WebSockets work this way) passes both ways.
	plain := httptest.NewServer(s.DomainsHandler())
	defer plain.Close()
	conn, err := net.Dial("tcp", plain.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(conn, "GET /ws HTTP/1.1\r\nHost: shop.example.com\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
	cr := bufio.NewReader(conn)
	up, err := http.ReadResponse(cr, nil)
	if err != nil || up.StatusCode != 101 {
		t.Fatalf("switch: %v %+v", err, up)
	}
	<-piko.seen
	fmt.Fprint(conn, "ping\n")
	if line, err := cr.ReadString('\n'); err != nil || line != "echo: ping\n" {
		t.Fatalf("after the switch: %q %v", line, err)
	}

	// Piko is down: 502.
	piko.Close()
	req, _ = http.NewRequest("GET", front.URL+"/", nil)
	req.Host = "shop.example.com"
	resp, err = front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || !strings.Contains(string(body), msgNotAnswered) {
		t.Fatalf("piko down: %d %q", resp.StatusCode, body)
	}
}

// Plain HTTP: a verified host is sent to HTTPS, the CA's challenges are
// answered only for a host that serves.
func TestDomainsHTTP(t *testing.T) {
	s, _, dns, alice := domainSetup(t, nil)
	verifyHost(t, s, dns, alice, "shop", "shop.example.com")
	h := s.DomainsHTTPHandler()
	get := func(url string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
		return rec
	}
	if rec := get("http://Shop.Example.com/a/b?c=1"); rec.Code != 308 || rec.Header().Get("Location") != "https://shop.example.com/a/b?c=1" {
		t.Fatalf("redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := get("http://nope.example.com/"); rec.Code != 404 || !strings.Contains(rec.Body.String(), msgNoApp) {
		t.Fatalf("unknown name: %d %q", rec.Code, rec.Body.String())
	}
	if rec := get("http://nope.example.com/.well-known/acme-challenge/tok"); rec.Code != 403 {
		t.Fatalf("a challenge for a name that doesn't serve: %d", rec.Code)
	}
	if rec := get("http://shop.example.com/.well-known/acme-challenge/tok"); rec.Code != 404 {
		t.Fatalf("an unknown challenge: %d", rec.Code)
	}
	// A challenge's answer kept in the cache (by another control plane, say) is served.
	s.dom.certs.Cache.Put(context.Background(), "tok+http-01", []byte("tok.thumbprint"))
	if rec := get("http://shop.example.com/.well-known/acme-challenge/tok"); rec.Code != 200 || rec.Body.String() != "tok.thumbprint" {
		t.Fatalf("a challenge: %d %q", rec.Code, rec.Body.String())
	}
}

// selfSigned makes a certificate for host as autocert stores one: its key,
// then the certificate, in PEM.
func selfSigned(t *testing.T, host string, notAfter time.Time) ([]byte, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	var buf bytes.Buffer
	pem.Encode(&buf, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	leaf, _ := x509.ParseCertificate(der)
	return buf.Bytes(), leaf
}

// HTTPS end to end: a certificate from the cache (sealed), recorded by the
// warm-up, and served only while the name is verified, to new and resumed
// sessions alike; nothing asked of the CA.
func TestDomainsServeHTTPS(t *testing.T) {
	piko := newFakePiko(t)
	s, _, dns, alice := domainSetup(t, func(c *Config) { c.PikoProxy = piko.URL; c.DomainsHTTPS = "127.0.0.1:0" })
	const host = "shop.example.com"
	data, leaf := selfSigned(t, host, time.Now().Add(90*24*time.Hour))
	if err := s.dom.certs.Cache.Put(context.Background(), host, data); err != nil {
		t.Fatal(err)
	}
	v := verifyHost(t, s, dns, alice, "shop", host) // which fetches its certificate at once
	s.dom.warmers.Wait()
	id := claimID(t, s, "shop", host)
	if d := claimRec(t, s, id); d.certUntil != leaf.NotAfter.UnixMilli() || d.certErr != "" || d.certTriedAt == 0 {
		t.Fatalf("the warm-up's record: %+v", d)
	}
	// From here the manager would hand out any certificate it holds, as its
	// documentation allows: what follows doesn't rely on its own check.
	s.dom.certs.HostPolicy = func(context.Context, string) error { return nil }

	front := httptest.NewUnstartedServer(s.DomainsHandler())
	front.TLS = s.domainsTLSConfig()
	front.StartTLS()
	defer front.Close()
	addr := front.Listener.Addr().String()
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	// A visitor's browser: it keeps sessions, and resumes them on new connections.
	tr := &http.Transport{TLSClientConfig: &tls.Config{ServerName: host, RootCAs: roots, ClientSessionCache: tls.NewLRUClientSessionCache(4)}}
	defer tr.CloseIdleConnections()
	visit := func() (*http.Response, error) {
		req, _ := http.NewRequest("GET", "https://"+addr+"/hello", nil)
		req.Host = host
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		tr.CloseIdleConnections() // the next visit opens a new connection
		return resp, err
	}
	resp, err := visit()
	if err != nil || resp.StatusCode != 201 || !resp.TLS.PeerCertificates[0].Equal(leaf) || resp.TLS.DidResume {
		t.Fatalf("visit: %v %+v", err, resp)
	}
	if r := <-piko.seen; r.Host != host || r.Header.Get("X-Piko-Endpoint") != "shop" || r.Header.Get("X-Forwarded-Proto") != "https" {
		t.Fatalf("what Piko got: %q %v", r.Host, r.Header)
	}
	if resp, err = visit(); err != nil || resp.StatusCode != 201 || !resp.TLS.DidResume {
		t.Fatalf("a second visit, resuming the session: %v %+v", err, resp)
	}
	<-piko.seen
	if c, err := s.serveCertificate(ecdsaHello(host)); err != nil || !c.Leaf.Equal(leaf) {
		t.Fatalf("its certificate: %v", err)
	}
	handshake := func(name string, protos ...string) error {
		c, err := tls.Dial("tcp", addr, &tls.Config{ServerName: name, InsecureSkipVerify: true, NextProtos: protos})
		if err == nil {
			c.Close()
		}
		return err
	}
	// stopped says a name gets nothing: no certificate, no handshake, no
	// answer to a CA's challenge, and no resumed session.
	stopped := func(why, name string, resumed bool) {
		t.Helper()
		if _, err := s.serveCertificate(ecdsaHello(name)); err == nil || !strings.Contains(err.Error(), "not a verified custom domain") {
			t.Fatalf("%s: a certificate for %s: %v", why, name, err)
		}
		if _, err := s.serveCertificate(&tls.ClientHelloInfo{ServerName: name, SupportedProtos: []string{acme.ALPNProto}}); err == nil {
			t.Fatalf("%s: a challenge's answer for %s", why, name)
		}
		if handshake(name) == nil || handshake(name, acme.ALPNProto) == nil {
			t.Fatalf("%s: a handshake for %s worked", why, name)
		}
		if resumed {
			if resp, err := visit(); err == nil {
				t.Fatalf("%s: a resumed session got through: %d", why, resp.StatusCode)
			}
		}
	}
	claimHost(t, alice, "shop", "pending.example.com", 201)
	stopped("never added", "nope.example.com", false)
	stopped("pending", "pending.example.com", false)
	if err := s.certPolicy(context.Background(), "Shop.Example.com."); err != nil {
		t.Fatalf("the policy refuses a verified name: %v", err)
	}

	// The TXT record goes: once the claim lapses, the certificate the manager
	// holds is no longer served.
	dns.setTXT(host)
	for i := 0; i < lapseAfter; i++ {
		s.checkDomain(id)
	}
	if d := claimRec(t, s, id); d.status != domainPending {
		t.Fatalf("not lapsed: %+v", d)
	}
	stopped("lapsed", host, true)
	// It comes back: served again, with the certificate it had.
	dns.setTXT(host, v.TXTValue)
	s.checkDomain(id)
	if resp, err := visit(); err != nil || resp.StatusCode != 201 || !resp.TLS.PeerCertificates[0].Equal(leaf) {
		t.Fatalf("verified again: %v %+v", err, resp)
	}
	<-piko.seen

	// Removed: nothing any more, though the manager still holds the
	// certificate in memory; the cache's copies are deleted.
	if code := alice.do("DELETE", domainsPath("shop", host), nil, nil); code != 204 {
		t.Fatalf("remove: %d", code)
	}
	stopped("removed", host, true)
	if _, err := s.dom.certs.Cache.Get(context.Background(), host); err != autocert.ErrCacheMiss {
		t.Fatalf("its certificate was kept: %v", err)
	}
}

// The certificate cache keeps what autocert gives it, sealed with the secrets
// key when there is one.
func TestDomainsCertCache(t *testing.T) {
	ctx := context.Background()
	for _, sealed := range []bool{true, false} {
		s, _ := newTestServerWith(t, func(c *Config) {
			c.DomainsTarget = testTarget
			if !sealed {
				c.SecretsKey = ""
			}
		})
		cache := s.dom.certs.Cache
		if _, err := cache.Get(ctx, "shop.example.com"); err != autocert.ErrCacheMiss {
			t.Fatalf("an empty cache: %v", err)
		}
		data, _ := selfSigned(t, "shop.example.com", time.Now().Add(time.Hour))
		if err := cache.Put(ctx, "shop.example.com", data); err != nil {
			t.Fatal(err)
		}
		if got, err := cache.Get(ctx, "shop.example.com"); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("sealed %v: read back %v", sealed, err)
		}
		var stored string
		s.db.QueryRow(`SELECT data FROM certs WHERE key = 'shop.example.com'`).Scan(&stored)
		if sealed != strings.HasPrefix(stored, sealedPrefix) || sealed == strings.Contains(stored, "PRIVATE KEY") {
			t.Fatalf("sealed %v: stored %.40q", sealed, stored)
		}
		cache.Put(ctx, "shop.example.com", []byte("second"))
		if got, _ := cache.Get(ctx, "shop.example.com"); string(got) != "second" {
			t.Fatalf("replaced: %q", got)
		}
		if sealed { // a sealed row copied to another key doesn't open there
			s.db.Exec(`INSERT INTO certs(key, data, updated_at) SELECT 'other.example.com', data, updated_at FROM certs WHERE key = 'shop.example.com'`)
			if _, err := cache.Get(ctx, "other.example.com"); err != autocert.ErrCacheMiss {
				t.Fatalf("a copied row: %v", err)
			}
		}
		if err := cache.Delete(ctx, "shop.example.com"); err != nil {
			t.Fatal(err)
		}
		if _, err := cache.Get(ctx, "shop.example.com"); err != autocert.ErrCacheMiss {
			t.Fatalf("deleted: %v", err)
		}
		if err := cache.Delete(ctx, "never.example.com"); err != nil {
			t.Fatal(err)
		}
	}
}

// The warm-up: at most certWarmers at once, ECDSA, recorded, and not again
// for certRetry after a failure. Only with the HTTPS listener on.
func TestDomainsWarmUp(t *testing.T) {
	s, _, _, alice := domainSetup(t, func(c *Config) { c.PikoProxy = "http://127.0.0.1:9"; c.DomainsHTTPS = "127.0.0.1:0" })
	calls := make(chan string, 10)
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letGo) // runs before domainSetup's wait for fetches, so a failed test can't hang
	notAfter := time.Now().Add(90 * 24 * time.Hour).Truncate(time.Millisecond)
	s.dom.getCert = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if len(hello.SignatureSchemes) == 0 || hello.SignatureSchemes[0] != tls.ECDSAWithP256AndSHA256 {
			t.Errorf("not an ECDSA hello: %+v", hello)
		}
		calls <- hello.ServerName
		<-release
		if hello.ServerName == "c.example.com" {
			return nil, errors.New("too many certificates already issued")
		}
		return &tls.Certificate{Leaf: &x509.Certificate{NotAfter: notAfter}}, nil
	}
	// next is the next host fetched; none within 5 seconds fails the test.
	next := func() string {
		select {
		case h := <-calls:
			return h
		case <-time.After(5 * time.Second):
			t.Fatal("no certificate was fetched")
			return ""
		}
	}
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com", "far.example.com"} {
		claimHost(t, alice, "shop", h, 201)
	}
	s.db.Exec(`UPDATE domains SET status = 'verified', pointing = TRUE WHERE host <> 'far.example.com'`)
	s.db.Exec(`UPDATE domains SET status = 'verified', pointing = FALSE WHERE host = 'far.example.com'`) // not pointing here yet
	s.db.Exec(`UPDATE domains SET created_at = 1 WHERE host = 'a.example.com'`)
	s.db.Exec(`UPDATE domains SET created_at = 2 WHERE host = 'b.example.com'`)

	s.warmCerts(time.Now())
	started := map[string]bool{next(): true, next(): true}
	s.dom.mu.Lock()
	fetching := len(s.dom.warming)
	s.dom.mu.Unlock()
	if !started["a.example.com"] || !started["b.example.com"] || fetching != certWarmers {
		t.Fatalf("started: %v, fetching %d", started, fetching)
	}
	letGo()
	s.dom.warmers.Wait()
	var until int64
	s.db.QueryRow(`SELECT cert_until FROM domains WHERE host = 'a.example.com'`).Scan(&until)
	if until != notAfter.UnixMilli() {
		t.Fatalf("cert_until %d, want %d", until, notAfter.UnixMilli())
	}

	s.warmCerts(time.Now()) // only c is left
	if got := next(); got != "c.example.com" {
		t.Fatalf("next: %s", got)
	}
	s.dom.warmers.Wait()
	c := claimRec(t, s, claimID(t, s, "shop", "c.example.com"))
	if c.certUntil != 0 || !strings.Contains(c.certErr, "too many certificates") || c.certTriedAt == 0 {
		t.Fatalf("a failure's record: %+v", c)
	}
	s.warmCerts(time.Now())
	s.warmCerts(time.Now().Add(10 * time.Minute))
	s.dom.warmers.Wait()
	if len(calls) != 0 {
		t.Fatalf("tried again within %s: %s", certRetry, <-calls)
	}
	s.cfg.DomainsHTTPS = ""
	s.warmCerts(time.Now().Add(16 * time.Minute))
	s.dom.warmers.Wait()
	if len(calls) != 0 {
		t.Fatal("fetched with no HTTPS listener")
	}
	s.cfg.DomainsHTTPS = "127.0.0.1:0"
	s.warmCerts(time.Now().Add(16 * time.Minute))
	s.dom.warmers.Wait()
	if got := next(); got != "c.example.com" || len(calls) != 0 {
		t.Fatalf("after %s: %s", certRetry, got)
	}
	// A certificate near its end is fetched again: after a restart, nothing
	// else would renew it until a visitor came.
	s.db.Exec(`UPDATE domains SET cert_until = ?, cert_tried_at = 0 WHERE host = 'a.example.com'`, time.Now().Add(20*24*time.Hour).UnixMilli())
	s.warmCerts(time.Now())
	s.dom.warmers.Wait()
	if got := next(); got != "a.example.com" {
		t.Fatalf("near its end: %s", got)
	}
	s.db.QueryRow(`SELECT cert_until FROM domains WHERE host = 'a.example.com'`).Scan(&until)
	if until != notAfter.UnixMilli() {
		t.Fatalf("renewed cert_until %d", until)
	}
}

// Removing an app (from the dashboard, or with the CLI) removes its claims,
// their certificates and their routes; claims they kept out may verify.
func TestDomainsGoWithTheApp(t *testing.T) {
	s, base, dns, alice := domainSetup(t, nil)
	ctx := context.Background()
	bob := newWeb(t, base)
	signup(t, bob, "bob@example.com", roleConsumer, "")
	deploy(t, bob, map[string]any{"name": "bobshop", "image": "docker.io/traefik/whoami", "port": 80})
	claimHost(t, bob, "bobshop", "shop.example.com", 201)
	verifyHost(t, s, dns, alice, "shop", "shop.example.com")
	claimHost(t, alice, "shop", "www.example.com", 201)
	for _, k := range []string{"shop.example.com", "shop.example.com+rsa", "other.example.com", "acme_account+key"} {
		s.dom.certs.Cache.Put(ctx, k, []byte("x"))
	}
	var shopID string
	s.db.QueryRow(`SELECT id FROM workloads WHERE name = 'shop'`).Scan(&shopID)
	if code := alice.do("DELETE", "/api/v1/deployments/shop", nil, nil); code != 200 {
		t.Fatalf("remove the app: %d", code)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM domains WHERE workload_id = ?`, shopID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d claim(s) outlived the app", n)
	}
	for _, k := range []string{"shop.example.com", "shop.example.com+rsa"} {
		if _, err := s.dom.certs.Cache.Get(ctx, k); err != autocert.ErrCacheMiss {
			t.Fatalf("%s kept: %v", k, err)
		}
	}
	for _, k := range []string{"other.example.com", "acme_account+key"} {
		if _, err := s.dom.certs.Cache.Get(ctx, k); err != nil {
			t.Fatalf("%s went too: %v", k, err)
		}
	}
	if _, ok := s.domainRoute("shop.example.com"); ok {
		t.Fatal("the removed app's name still serves")
	}
	if l := listDomains(t, bob, "bobshop"); len(l) != 1 || l[0].Status != domainPending {
		t.Fatalf("bob's claim: %+v", l)
	}
	// The CLI's removal does the same.
	deploy(t, alice, map[string]any{"name": "shop2", "image": "docker.io/traefik/whoami", "port": 80})
	verifyHost(t, s, dns, alice, "shop2", "two.example.com")
	req, _ := http.NewRequest("DELETE", base+"/v1/workloads/shop2", nil)
	req.Header.Set("Authorization", "Bearer admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	s.db.QueryRow(`SELECT COUNT(*) FROM domains WHERE host = 'two.example.com'`).Scan(&n)
	if resp.StatusCode != 200 || n != 0 {
		t.Fatalf("the CLI's removal: %d, %d claim(s) left", resp.StatusCode, n)
	}
	if _, ok := s.domainRoute("two.example.com"); ok {
		t.Fatal("the CLI-removed app's name still serves")
	}
}

// The session cookie is __Host-meshly_session over HTTPS and meshly_session
// over plain HTTP, and each scheme reads only its own.
func TestSessionCookieNames(t *testing.T) {
	plain := httptest.NewRequest("GET", "http://cc.test/", nil)
	viaNginx := httptest.NewRequest("GET", "http://cc.test/", nil)
	viaNginx.Header.Set("X-Forwarded-Proto", "https")
	direct := httptest.NewRequest("GET", "https://cc.test/", nil)
	if c := cookie(plain, "t", 60); c.Name != "meshly_session" || c.Secure {
		t.Fatalf("plain HTTP: %+v", c)
	}
	for _, r := range []*http.Request{viaNginx, direct} {
		if c := cookie(r, "t", 60); c.Name != "__Host-meshly_session" || !c.Secure || c.Path != "/" || c.Domain != "" || !c.HttpOnly {
			t.Fatalf("HTTPS: %+v", c)
		}
	}
	with := func(r *http.Request, name string) *http.Request {
		r = r.Clone(context.Background())
		r.AddCookie(&http.Cookie{Name: name, Value: "tok"})
		return r
	}
	for _, c := range []struct {
		r          *http.Request
		name, want string
	}{
		{plain, "meshly_session", "tok"}, {plain, "__Host-meshly_session", ""},
		{viaNginx, "__Host-meshly_session", "tok"}, {viaNginx, "meshly_session", ""},
		{direct, "__Host-meshly_session", "tok"}, {direct, "meshly_session", ""},
	} {
		if got := sessionToken(with(c.r, c.name)); got != c.want {
			t.Errorf("https %v, cookie %s: read %q", c.r.TLS != nil || c.r.Header.Get("X-Forwarded-Proto") != "", c.name, got)
		}
	}

	// End to end, behind nginx: sign up, use the session, log out.
	_, base := newTestServer(t)
	call := func(method, path, cookieName, token string, https bool, body string) *http.Response {
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if https {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
		if cookieName != "" {
			req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	cookiesOf := func(resp *http.Response) map[string]*http.Cookie {
		out := map[string]*http.Cookie{}
		for _, c := range resp.Cookies() {
			out[c.Name] = c
		}
		return out
	}
	resp := call("POST", "/api/v1/auth/signup", "", "", true, `{"email":"alice@example.com","name":"alice","password":"long enough"}`)
	set := cookiesOf(resp)
	session, old := set["__Host-meshly_session"], set["meshly_session"]
	if resp.StatusCode != 200 || session == nil || session.Value == "" || !session.Secure || session.Path != "/" || session.Domain != "" ||
		session.MaxAge <= 0 || old == nil || old.MaxAge >= 0 {
		t.Fatalf("sign-up over HTTPS: %d %v", resp.StatusCode, resp.Header["Set-Cookie"])
	}
	tok := session.Value
	for _, c := range []struct {
		name  string
		https bool
		want  int
	}{{"__Host-meshly_session", true, 200}, {"meshly_session", true, 401}, {"meshly_session", false, 200}, {"__Host-meshly_session", false, 401}} {
		if got := call("GET", "/api/v1/me", c.name, tok, c.https, "").StatusCode; got != c.want {
			t.Errorf("%s over https=%v: %d, want %d", c.name, c.https, got, c.want)
		}
	}
	resp = call("POST", "/api/v1/auth/logout", "__Host-meshly_session", tok, true, "{}")
	set = cookiesOf(resp)
	if set["__Host-meshly_session"] == nil || set["__Host-meshly_session"].MaxAge >= 0 || set["meshly_session"] == nil || set["meshly_session"].MaxAge >= 0 {
		t.Fatalf("log-out over HTTPS: %v", resp.Header["Set-Cookie"])
	}
	if got := call("GET", "/api/v1/me", "__Host-meshly_session", tok, true, "").StatusCode; got != 401 {
		t.Fatalf("after log-out: %d", got)
	}
}

// rtFunc is a RoundTripper made of a function: a fake ACME server.
type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestACMEOrdersLocation: a finalize answer without a Location header (as
// Pebble sends while the order is processing) gets the order's address, learned
// from the answer that created the order; other answers pass as they came.
func TestACMEOrdersLocation(t *testing.T) {
	const orderBody = `{"status":"pending","finalize":"https://ca.test/finalize/7","authorizations":["https://ca.test/authz/1"]}`
	answer := func(code int, loc, body string) *http.Response {
		h := http.Header{"Content-Type": {"application/json; charset=utf-8"}}
		if loc != "" {
			h.Set("Location", loc)
		}
		return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader(body))}
	}
	ca := rtFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/new-order":
			return answer(201, "/order/7", orderBody), nil // a relative Location
		case "/finalize/7":
			return answer(200, "", `{"status":"processing","finalize":"https://ca.test/finalize/7"}`), nil
		}
		return answer(200, "", `{}`), nil
	})
	tr := &acmeOrders{next: ca, orders: map[string]string{}}
	post := func(u string) *http.Response {
		req, _ := http.NewRequest("POST", u, strings.NewReader("{}"))
		res, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := post("https://ca.test/new-order")
	if b, _ := io.ReadAll(res.Body); string(b) != orderBody {
		t.Fatalf("the new order's answer changed on the way: %q", b)
	}
	if res = post("https://ca.test/finalize/7"); res.Header.Get("Location") != "https://ca.test/order/7" {
		t.Fatalf("finalize Location: %q, want the order's address", res.Header.Get("Location"))
	}
	if res = post("https://ca.test/finalize/7"); res.Header.Get("Location") != "" {
		t.Fatalf("a second finalize of the same order got %q: each order is filled in once", res.Header.Get("Location"))
	}
	if res = post("https://ca.test/other"); res.Header.Get("Location") != "" {
		t.Fatalf("an unrelated answer got a Location: %q", res.Header.Get("Location"))
	}
}

// TestDomainsTargetNameReserved: when the target sits right under the apps'
// domain, no app may take its name, since that address leads to the
// custom-domain listener. Other names, and other set-ups, are unaffected.
func TestDomainsTargetNameReserved(t *testing.T) {
	s, _, _, alice := domainSetup(t, func(c *Config) { c.DomainsTarget = "custom.apps.test" }) // apps are {name}.apps.test
	if got := s.targetName(); got != "custom" {
		t.Fatalf("targetName: %q", got)
	}
	var v struct {
		Error string `json:"error"`
	}
	if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "custom", "image": "docker.io/traefik/whoami", "port": 80}, &v); code != 409 {
		t.Fatalf("an app named after the target: %d %q, want 409", code, v.Error)
	}
	if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "custom2", "image": "docker.io/traefik/whoami", "port": 80}, &v); code != 201 && code != 200 {
		t.Fatalf("another name: %d %q", code, v.Error)
	}
	for target, want := range map[string]string{"custom.cloud.test": "", "a.b.apps.test": "", "": ""} {
		s.cfg.DomainsTarget = target
		if got := s.targetName(); got != want {
			t.Errorf("targetName for %q: %q, want %q", target, got, want)
		}
	}
}
