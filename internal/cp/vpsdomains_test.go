package cp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// A shared VPS port answers on its owner's own domain (decision 0036): the
// apps' claims and checks, served the way the port's link is. It goes when
// the port is no longer shared, and when the VPS is deleted.
func TestVPSDomains(t *testing.T) {
	s, base, dns, alice := domainSetup(t, func(c *Config) { c.VPSLinkURL = "http://{port}-{name}.links.test/" })
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	m.sync(proto.SyncRequest{})
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "image": "ubuntu-24.04", "size": "medium"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	s.assignOnce()
	var id string
	s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning}}})
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "host="+r.Host+" fwd-host="+r.Header.Get("X-Forwarded-Host")+" path="+r.URL.Path)
	}))
	defer app.Close()
	linkAgentTunnel(t, s, base, m, id, map[int]string{5173: app.Listener.Addr().String()})
	front := httptest.NewServer(s.DomainsHandler())
	defer front.Close()
	visit := func(host string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", front.URL+"/page", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	path := "/api/v1/vps/box/ports/5173/domains"
	add := func(host string, want int) domainView {
		t.Helper()
		var v domainView
		if code := carol.do("POST", path, map[string]string{"host": host}, &v); code != want {
			t.Fatalf("add %s: %d, want %d (%+v)", host, code, want, v)
		}
		return v
	}

	add("box.example.com", 404) // the port isn't shared yet
	if code := carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 5173}, nil); code != 200 {
		t.Fatalf("share: %d", code)
	}
	add("5173-box.links.test", 400) // the platform's own names
	add(testTarget, 400)
	d := add("box.example.com", 201)
	if d.Status != domainPending || d.TXTName != "_meshly-verify.box.example.com" || d.CNAME != testTarget {
		t.Fatalf("a new claim: %+v", d)
	}
	add("box.example.com", 409) // twice
	dave := newDesktop(t, base)
	signup(t, dave, "dave@example.com", roleConsumer, "")
	if code := dave.do("POST", path, map[string]string{"host": "dave.example.com"}, nil); code != 404 {
		t.Fatalf("someone else's VPS: %d", code)
	}
	if code, _ := visit("box.example.com"); code != 404 {
		t.Fatalf("serves before it is verified: %d", code)
	}
	// Pending claims block nobody: an app may claim the same name meanwhile.
	claimHost(t, alice, "shop", "box.example.com", 201)

	// Proven and pointing here: it serves, the way the port's link does.
	dns.setTXT("box.example.com", d.TXTValue)
	dns.setIP("box.example.com", testTargetIP)
	ago(s, "box.example.com", checkNowEvery+time.Second)
	if code := carol.do("POST", path+"/box.example.com/verify", nil, &d); code != 200 || d.Status != domainVerified || !d.Pointing {
		t.Fatalf("verify: %d %+v", code, d)
	}
	var list []domainView
	if code := carol.do("GET", path, nil, &list); code != 200 || len(list) != 1 || list[0].Host != "box.example.com" {
		t.Fatalf("list: %d %+v", code, list)
	}
	if code, body := visit("box.example.com"); code != 200 || body != "host=box.example.com fwd-host=box.example.com path=/page" {
		t.Fatalf("through the domain: %d %q", code, body)
	}
	if err := s.certPolicy(context.Background(), "box.example.com"); err != nil {
		t.Fatalf("no certificate for a serving name: %v", err)
	}
	// The app's claim lost to the VPS's, and no app can add the name now.
	if l := listDomains(t, alice, "shop"); len(l) != 1 || l[0].Status != domainTaken {
		t.Fatalf("alice's claim of a name a VPS has: %+v", l)
	}
	deploy(t, alice, map[string]any{"name": "shop2", "image": "docker.io/traefik/whoami", "port": 80})
	claimHost(t, alice, "shop2", "box.example.com", 409)

	// No longer shared: the domain goes with the port, at once.
	if code := carol.do("DELETE", "/api/v1/vps/box/ports/5173", nil, nil); code != 200 {
		t.Fatalf("unshare: %d", code)
	}
	if code, _ := visit("box.example.com"); code != 404 {
		t.Fatalf("serves after unsharing: %d", code)
	}
	if s.certPolicy(context.Background(), "box.example.com") == nil {
		t.Fatal("a certificate for a name that no longer serves")
	}
	var status string
	s.db.QueryRow(`SELECT status FROM domains WHERE host = 'box.example.com'`).Scan(&status)
	if status != domainPending {
		t.Fatalf("alice's claim after the VPS's went: %q", status) // checked again soon
	}
	alice.do("DELETE", domainsPath("shop", "box.example.com"), nil, nil)

	// Shared again with a domain, then the VPS is deleted: both go.
	carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 5173}, nil)
	d = add("box.example.com", 201)
	if d.Status != domainPending {
		t.Fatalf("a new claim has a new token: %+v", d)
	}
	dns.setTXT("box.example.com", d.TXTValue)
	if code := carol.do("POST", path+"/box.example.com/verify", nil, &d); code != 200 || d.Status != domainVerified {
		t.Fatalf("verify again: %d %+v", code, d)
	}
	if code, _ := visit("box.example.com"); code != 200 {
		t.Fatalf("serves again: %d", code)
	}
	if code := carol.do("DELETE", "/api/v1/vps/box", nil, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	var n int
	s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM domains WHERE vps_id = ?) + (SELECT COUNT(*) FROM vps_ports WHERE vps_id = ?)`, id, id).Scan(&n)
	if n != 0 {
		t.Fatalf("%d claim(s) or port(s) outlived the VPS", n)
	}
	if code, body := visit("box.example.com"); code != 404 || !strings.Contains(body, msgNoApp) {
		t.Fatalf("serves after the VPS was deleted: %d %s", code, body)
	}
}

// The name every link is under is the platform's: no one claims it.
func TestLinkDomain(t *testing.T) {
	for raw, want := range map[string]string{
		"https://{port}-{name}.meshlycloud.com/": "meshlycloud.com",
		"http://{name}-p{port}.localhost:9080":   "localhost",
		"https://{port}.{name}.vps.example.org/": "vps.example.org",
	} {
		p, err := parseLinkURL(raw)
		if err != nil {
			t.Errorf("%s: %v", raw, err)
		} else if p.domain() != want {
			t.Errorf("%s: %q, want %q", raw, p.domain(), want)
		}
	}
}
