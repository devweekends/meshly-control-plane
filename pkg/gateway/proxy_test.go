package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// The proxy's certificate is made once and kept: its pin stays the same
// across restarts, so machines keep trusting it.
func TestProxyKeepsItsCertificate(t *testing.T) {
	dir := t.TempDir()
	p1, err := LoadProxy(dir)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := LoadProxy(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p1.Pin() == "" || p1.Pin() != p2.Pin() {
		t.Fatalf("pins %q and %q", p1.Pin(), p2.Pin())
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(filepath.Join(dir, "proxy.key")); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("its key: %v %v", fi.Mode(), err)
		}
	}
	os.Remove(filepath.Join(dir, "proxy.crt"))
	if _, err := LoadProxy(dir); err == nil {
		t.Error("a key without its certificate was taken")
	}
}

// proxyTest is a proxy on a port of its own, with names that resolve to a
// test website (site.example), to a private address only (inside.example),
// or to nothing.
type proxyTest struct {
	p    *Proxy
	addr string
	site net.Listener
}

const testToken = "sandbox-token-0123456789"

func newProxyTest(t *testing.T) *proxyTest {
	t.Helper()
	p, err := LoadProxy(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	site, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { site.Close() })
	go func() { // a website that answers each line it gets
		for {
			c, err := site.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					io.WriteString(c, "site got "+line)
				}
			}()
		}
	}()
	p.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "site.example":
			return []netip.Addr{netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("192.0.2.10")}, nil
		case "inside.example":
			return []netip.Addr{netip.MustParseAddr("10.1.2.3"), netip.MustParseAddr("169.254.169.254")}, nil
		}
		return nil, errors.New("no such host")
	}
	p.allowed = func(a netip.Addr) bool { return a == netip.MustParseAddr("192.0.2.10") }
	dialed := make(chan string, 16)
	p.dial = func(ctx context.Context, addr string) (net.Conn, error) {
		dialed <- addr
		var d net.Dialer
		return d.DialContext(ctx, "tcp4", site.Addr().String())
	}
	p.SetState(proto.GatewayState{Sandboxes: []proto.GatewaySandbox{{ID: "sbx_one", Owner: "u_alice", TokenHash: TokenHash(testToken)}}})
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go p.Serve(ln)
	return &proxyTest{p: p, addr: ln.Addr().String(), site: site}
}

// ask opens TLS to the proxy, checking its pin as machines do, and asks for
// target with token: its answer, and the connection.
func (pt *proxyTest) ask(t *testing.T, target, token string) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	conf := &tls.Config{InsecureSkipVerify: true, ServerName: "meshly-gateway",
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || CertPin(cs.PeerCertificates[0]) != pt.p.Pin() {
				return errors.New("not the gateway's certificate")
			}
			return nil
		}}
	c, err := tls.Dial("tcp4", pt.addr, conf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	auth := ""
	if token != "" {
		auth = "Proxy-Authorization: Bearer " + token + "\r\n"
	}
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", target, target, auth)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return resp, c, br
}

func TestProxyCarriesASandboxsConnection(t *testing.T) {
	pt := newProxyTest(t)
	resp, c, br := pt.ask(t, "site.example:443", testToken)
	if resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %d", resp.StatusCode)
	}
	for _, line := range []string{"hello\n", "again\n"} {
		io.WriteString(c, line)
		if got, err := br.ReadString('\n'); err != nil || got != "site got "+line {
			t.Fatalf("through the proxy: %q %v", got, err)
		}
	}
}

func TestProxyRefuses(t *testing.T) {
	pt := newProxyTest(t)
	for _, c := range []struct {
		target, token string
		status        int
		reason        string
	}{
		{"site.example:443", "", http.StatusProxyAuthRequired, "token"},
		{"site.example:443", "another-token", http.StatusProxyAuthRequired, "token"},
		{"site.example:25", testToken, http.StatusForbidden, "port"},
		{"site.example:22", testToken, http.StatusForbidden, "port"},
		{"192.0.2.10:443", testToken, http.StatusForbidden, "name"},
		{"[2001:db8::1]:443", testToken, http.StatusForbidden, "name"},
		{"inside.example:443", testToken, http.StatusForbidden, "private"},
		{"nowhere.example:80", testToken, http.StatusNotFound, "no-such-host"},
	} {
		resp, _, _ := pt.ask(t, c.target, c.token)
		if resp.StatusCode != c.status || resp.Header.Get("Meshly-Reason") != c.reason {
			t.Errorf("%s with %q: %d %q, want %d %q", c.target, c.token, resp.StatusCode, resp.Header.Get("Meshly-Reason"), c.status, c.reason)
		}
	}
	// A sandbox the control plane no longer lists (it ended): refused.
	pt.p.SetState(proto.GatewayState{})
	if resp, _, _ := pt.ask(t, "site.example:443", testToken); resp.StatusCode != http.StatusProxyAuthRequired {
		t.Errorf("an ended sandbox: %d", resp.StatusCode)
	}
}

func TestProxyKeepsSandboxesToTheirShare(t *testing.T) {
	pt := newProxyTest(t)
	for i := 0; i < proxyPerSandbox; i++ {
		if !pt.p.take("sbx_one") {
			t.Fatalf("connection %d refused", i)
		}
	}
	if resp, _, _ := pt.ask(t, "site.example:443", testToken); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("past its share: %d", resp.StatusCode)
	}
	if !pt.p.take("sbx_other") {
		t.Error("another sandbox was refused")
	}
}

// The gateway's own addresses and those it holds for VPSs are never reached
// through it; public ones are.
func TestProxyAddresses(t *testing.T) {
	p, err := LoadProxy(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p.SetState(proto.GatewayState{Addresses: []string{"203.0.113.5", "10.0.0.7"}, Translated: map[string]string{"10.0.0.7": "198.51.100.9"}})
	for a, want := range map[string]bool{
		"93.184.216.34": true, "203.0.113.5": false, "198.51.100.9": false, "10.0.0.7": false,
		"127.0.0.1": false, "100.64.0.9": false, "169.254.169.254": false, "192.168.1.1": false, "224.0.0.1": false,
	} {
		if got := p.publicAndNotOurs(netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: %v", a, got)
		}
	}
}

func TestProxyNames(t *testing.T) {
	for h, want := range map[string]bool{
		"example.com": true, "api.openai.com": true, "a-b.c_d.io": true,
		"": false, "1.2.3.4": false, "::1": false, ".example.com": false, "example.com.": false, "-a.com": false, "a b.com": false, "a..com": false,
	} {
		if got := validName(h); got != want {
			t.Errorf("%q: %v", h, got)
		}
	}
}

// Only the sandboxes changed: the gateway takes them without writing its
// firewall and tunnels again.
func TestStateKeyLeavesSandboxesOut(t *testing.T) {
	a := proto.GatewayState{Version: 1, Peers: []proto.GatewayPeer{{VPS: "v1", Address: "100.64.4.2"}}, Addresses: []string{"203.0.113.5"}}
	b := a
	b.Version, b.Sandboxes = 2, []proto.GatewaySandbox{{ID: "sbx_one", TokenHash: "x"}}
	if stateKey(a) != stateKey(b) {
		t.Error("a sandbox changed what the gateway applies")
	}
	b.Addresses = []string{"203.0.113.6"}
	if stateKey(a) == stateKey(b) {
		t.Error("a new address went unnoticed")
	}
}

// One person's sandboxes carry at most DayLimit bytes a UTC day through the
// gateway (decision 0081): past it, their open connections end and new ones
// are refused until the next day; other people's still go.
func TestProxyKeepsOnePersonToADaysData(t *testing.T) {
	pt := newProxyTest(t)
	day := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	pt.p.mu.Lock()
	pt.p.DayLimit, pt.p.now = 40, func() time.Time { return day }
	pt.p.mu.Unlock()
	resp, c, br := pt.ask(t, "site.example:443", testToken)
	if resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %d", resp.StatusCode)
	}
	io.WriteString(c, "hello\n") // 6 bytes out, 15 back
	if got, err := br.ReadString('\n'); err != nil || got != "site got hello\n" {
		t.Fatalf("within the day's data: %q %v", got, err)
	}
	io.WriteString(c, "a longer line, past the limit\n")
	if _, err := io.ReadAll(br); err != nil && !errors.Is(err, io.EOF) {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Fatal("the connection past the limit didn't end")
		}
	}
	if resp, _, _ := pt.ask(t, "site.example:443", testToken); resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Meshly-Reason") != "data" {
		t.Fatalf("past the day's data: %d %q", resp.StatusCode, resp.Header.Get("Meshly-Reason"))
	}
	if !pt.p.spend("u_bob", 10) {
		t.Error("another person is held to the first one's data")
	}
	pt.p.mu.Lock()
	pt.p.now = func() time.Time { return day.Add(24 * time.Hour) }
	pt.p.mu.Unlock()
	if resp, _, _ := pt.ask(t, "site.example:443", testToken); resp.StatusCode != 200 {
		t.Fatalf("the next day: %d", resp.StatusCode)
	}
}
