package gateway

// The gateway's proxy for sandboxes (decision 0064): a sandbox's filter, on
// its machine, makes none of the sandbox's connections itself when the
// sandbox has a fixed outgoing address. It asks this gateway for each one,
// over TLS on proto.GatewayProxyPort: "CONNECT example.com:443", with the
// sandbox's token. The gateway checks the token against the sandboxes the
// control plane listed, looks the name up itself, connects from its own
// address, and then carries the bytes both ways. So websites see the
// gateway's fixed address, wherever the sandbox runs, and never the
// machine's home or office connection.
//
// What it refuses, whatever the machine asks: a token it wasn't given (407),
// a port other than 80 and 443, an address instead of a name, a name with
// only private, shared, loopback, link-local or reserved addresses, or one
// of the gateway's own (403), more than proxyPerSandbox connections of one
// sandbox at once (429), and, once one person's sandboxes carried
// DayLimit bytes through it today (UTC, both ways), their connections until
// tomorrow (429; decision 0081: every sandbox has the internet by default,
// through the gateway, so no one person may run up its bill or its name).
// Each connection it makes is logged (prefix "meshly-out: sandbox", at most
// 200 a second), with the sandbox and its owner, for abuse reports.
//
// Its certificate is its own, made on its first start (proxy.key, 0600, and
// proxy.crt in its state folder): machines check its key's hash (Pin), which
// the gateway reports in its sync, not a certificate authority.

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	// proxyPerSandbox: connections one sandbox may have open through the
	// gateway at once (its filter allows fewer: sandboxNetLimits).
	proxyPerSandbox = 256
	// proxyMax: connections the proxy carries at once, for every sandbox.
	proxyMax = 8192
	// proxyHello: how long a machine has to finish TLS and say what it wants.
	proxyHello = 15 * time.Second
	// proxyDial: how long the gateway tries to reach a website.
	proxyDial = 10 * time.Second
	// proxyIdle: a connection quiet both ways this long ends.
	proxyIdle = 10 * time.Minute
	// ProxyDayGB: what one person's sandboxes may carry through a gateway
	// each day, in GB, unless its -owner-gb-day says.
	ProxyDayGB = 50
)

// Proxy takes sandboxes' connections at a gateway.
type Proxy struct {
	cert tls.Certificate
	pin  string

	// lookup, dial and allowed are the network; tests change them.
	lookup  func(ctx context.Context, host string) ([]netip.Addr, error)
	dial    func(ctx context.Context, addr string) (net.Conn, error)
	allowed func(netip.Addr) bool

	mu    sync.Mutex
	known map[string]proto.GatewaySandbox // by its token's SHA-256, in hex
	held  map[netip.Addr]bool             // addresses it holds for VPSs, in both forms
	open  map[string]int                  // connections open, by sandbox
	total int
	logs  logLimit

	// DayLimit: bytes one person's sandboxes may carry through it each UTC
	// day; 0: no limit. used counts them for day.
	DayLimit int64
	used     map[string]int64
	day      string
	now      func() time.Time
}

// LoadProxy loads the proxy's certificate from dir, making it on the first
// start.
func LoadProxy(dir string) (*Proxy, error) {
	cert, err := loadProxyCert(dir)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: proxyDial, KeepAlive: 30 * time.Second}
	p := &Proxy{cert: cert, pin: CertPin(leaf),
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		dial:  func(ctx context.Context, addr string) (net.Conn, error) { return d.DialContext(ctx, "tcp", addr) },
		known: map[string]proto.GatewaySandbox{}, held: map[netip.Addr]bool{}, open: map[string]int{},
		logs: logLimit{rate: 200, burst: 400}, DayLimit: ProxyDayGB << 30, used: map[string]int64{}, now: time.Now}
	p.allowed = p.publicAndNotOurs
	return p, nil
}

// CertPin is what machines check of a gateway's certificate: the SHA-256 of
// its public key, in base64.
func CertPin(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// Pin is the proxy's certificate's pin (CertPin).
func (p *Proxy) Pin() string { return p.pin }

// TokenHash is how the control plane and the gateway know a sandbox's
// token: its SHA-256, in hex.
func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SetState takes the sandboxes it may make connections for, and the
// addresses it holds for VPSs (never reached through it), from the control
// plane's answer.
func (p *Proxy) SetState(st proto.GatewayState) {
	known := make(map[string]proto.GatewaySandbox, len(st.Sandboxes))
	for _, s := range st.Sandboxes {
		if s.TokenHash != "" {
			known[s.TokenHash] = s
		}
	}
	held := map[netip.Addr]bool{}
	for _, a := range st.Addresses {
		if ip, err := netip.ParseAddr(a); err == nil {
			held[ip] = true
		}
	}
	for local, pub := range st.Translated {
		for _, a := range []string{local, pub} {
			if ip, err := netip.ParseAddr(a); err == nil {
				held[ip] = true
			}
		}
	}
	p.mu.Lock()
	p.known, p.held = known, held
	p.mu.Unlock()
}

// Serve takes connections from ln until it is closed.
func (p *Proxy) Serve(ln net.Listener) error {
	conf := &tls.Config{Certificates: []tls.Certificate{p.cert}, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}}
	for {
		c, err := ln.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			return err
		}
		go p.handle(tls.Server(c, conf))
	}
}

// proxyRefusal is an answer the proxy gives instead of a connection.
type proxyRefusal struct {
	status int
	reason string // Meshly-Reason, for the machine: "private", "port", ...
	msg    string
}

func (p *Proxy) handle(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(proxyHello))
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	req.Body.Close()
	sb, host, port, refused := p.check(req)
	if refused != nil {
		refuse(c, *refused)
		return
	}
	if !p.spend(sb.Owner, 0) {
		refuse(c, proxyRefusal{http.StatusTooManyRequests, "data", fmt.Sprintf("this account's sandboxes carried %d GB through Meshly's gateway today, the most a day: more tomorrow (UTC)", p.DayLimit>>30)})
		return
	}
	if !p.take(sb.ID) {
		refuse(c, proxyRefusal{http.StatusTooManyRequests, "busy", "too many connections at once"})
		return
	}
	defer p.release(sb.ID)

	ctx, cancel := context.WithTimeout(context.Background(), proxyDial)
	up, addr, refused := p.connect(ctx, host, port)
	cancel()
	if refused != nil {
		refuse(c, *refused)
		return
	}
	defer up.Close()
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	if p.logs.ok() {
		log.Printf("meshly-out: sandbox %s of %s to %s:%d (%s)", sb.ID, sb.Owner, host, port, addr)
	}
	if n := br.Buffered(); n > 0 { // what the machine sent before the answer
		b, _ := br.Peek(n)
		if _, err := up.Write(b); err != nil {
			return
		}
	}
	splice(c, up, func(n int) bool { return p.spend(sb.Owner, n) })
}

// spend counts n bytes for owner's sandboxes today, and reports whether they
// are still within the day's limit.
func (p *Proxy) spend(owner string, n int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.DayLimit <= 0 {
		return true
	}
	if day := p.now().UTC().Format(time.DateOnly); day != p.day {
		p.day, p.used = day, map[string]int64{}
	}
	p.used[owner] += int64(n)
	return p.used[owner] <= p.DayLimit
}

// check reads what the machine asked for: whose sandbox, which name and port.
func (p *Proxy) check(req *http.Request) (proto.GatewaySandbox, string, int, *proxyRefusal) {
	var sb proto.GatewaySandbox
	if req.Method != http.MethodConnect {
		return sb, "", 0, &proxyRefusal{http.StatusMethodNotAllowed, "method", "only CONNECT"}
	}
	token, ok := strings.CutPrefix(req.Header.Get("Proxy-Authorization"), "Bearer ")
	if ok {
		p.mu.Lock()
		sb, ok = p.known[TokenHash(token)]
		p.mu.Unlock()
	}
	if !ok {
		return sb, "", 0, &proxyRefusal{http.StatusProxyAuthRequired, "token", "this gateway doesn't know that sandbox (or doesn't yet)"}
	}
	host, ps, err := net.SplitHostPort(req.RequestURI)
	port, perr := strconv.Atoi(ps)
	switch {
	case err != nil || perr != nil:
		return sb, "", 0, &proxyRefusal{http.StatusBadRequest, "name", "CONNECT takes a name and a port"}
	case port != 80 && port != 443:
		return sb, "", 0, &proxyRefusal{http.StatusForbidden, "port", "only ports 80 and 443"}
	case !validName(host):
		return sb, "", 0, &proxyRefusal{http.StatusForbidden, "name", "a website's name, not an address"}
	}
	return sb, strings.ToLower(host), port, nil
}

// connect looks host up and connects to its public addresses, IPv4 ones,
// four at most.
func (p *Proxy) connect(ctx context.Context, host string, port int) (net.Conn, netip.Addr, *proxyRefusal) {
	addrs, err := p.lookup(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, netip.Addr{}, &proxyRefusal{http.StatusNotFound, "no-such-host", host + " doesn't exist"}
	}
	var last error
	tried := 0
	for _, a := range addrs {
		a = a.Unmap()
		if !a.Is4() || !p.allowed(a) {
			continue
		}
		if tried++; tried > 4 {
			break
		}
		c, err := p.dial(ctx, netip.AddrPortFrom(a, uint16(port)).String())
		if err == nil {
			return c, a, nil
		}
		last = err
	}
	if tried == 0 {
		return nil, netip.Addr{}, &proxyRefusal{http.StatusForbidden, "private", host + " has only private addresses"}
	}
	return nil, netip.Addr{}, &proxyRefusal{http.StatusBadGateway, "unreachable", fmt.Sprintf("%s could not be reached: %v", host, last)}
}

// publicAndNotOurs: a public address that isn't the gateway's own, on its
// interfaces, nor one it holds for VPSs.
func (p *Proxy) publicAndNotOurs(a netip.Addr) bool {
	for _, r := range privatePrefixes {
		if r.Contains(a) {
			return false
		}
	}
	p.mu.Lock()
	held := p.held[a]
	p.mu.Unlock()
	if held {
		return false
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, ia := range addrs {
			if n, ok := ia.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(n.IP); ok && ip.Unmap() == a {
					return false
				}
			}
		}
	}
	return true
}

// privatePrefixes are privateRanges, read.
var privatePrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range strings.Split(privateRanges, ",") {
		out = append(out, netip.MustParsePrefix(strings.TrimSpace(s)))
	}
	return out
}()

func (p *Proxy) take(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open[id] >= proxyPerSandbox || p.total >= proxyMax {
		return false
	}
	p.open[id]++
	p.total++
	return true
}

func (p *Proxy) release(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open[id]--; p.open[id] <= 0 {
		delete(p.open, id)
	}
	p.total--
}

func refuse(c net.Conn, r proxyRefusal) {
	fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nMeshly-Reason: %s\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		r.status, http.StatusText(r.status), r.reason, len(r.msg), r.msg)
}

// validName: a DNS name of letters, digits, hyphens and dots, not an address.
func validName(h string) bool {
	if h == "" || len(h) > 253 || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return false
			}
		}
	}
	return true
}

// splice copies both ways until both are done; quiet both ways for
// proxyIdle, it ends. count is told each chunk's size, and ends both ways
// when it says no.
func splice(a, b net.Conn, count func(n int) bool) {
	extend := func() {
		t := time.Now().Add(proxyIdle)
		a.SetDeadline(t)
		b.SetDeadline(t)
	}
	extend()
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				extend()
				if _, werr := dst.Write(buf[:n]); werr != nil {
					break
				}
				if !count(n) {
					a.Close()
					b.Close()
					break
				}
			}
			if err != nil {
				break
			}
		}
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		} else {
			dst.Close()
		}
	}
	go pipe(b, a)
	go pipe(a, b)
	<-done
	<-done
}

// logLimit lets rate lines a second through, burst at once.
type logLimit struct {
	mu          sync.Mutex
	rate, burst float64
	tokens      float64
	last        time.Time
}

func (l *logLimit) ok() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.last.IsZero() {
		l.tokens = l.burst
	} else {
		l.tokens = min(l.burst, l.tokens+now.Sub(l.last).Seconds()*l.rate)
	}
	l.last = now
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}

// loadProxyCert loads the proxy's key and certificate from dir, or makes
// them: ECDSA P-256, self-signed, valid 20 years (machines check the key,
// not the dates).
func loadProxyCert(dir string) (tls.Certificate, error) {
	keyPath, certPath := filepath.Join(dir, "proxy.key"), filepath.Join(dir, "proxy.crt")
	kb, kerr := os.ReadFile(keyPath)
	cb, cerr := os.ReadFile(certPath)
	if kerr == nil && cerr == nil {
		return tls.X509KeyPair(cb, kb)
	}
	if !errors.Is(kerr, os.ErrNotExist) || !errors.Is(cerr, os.ErrNotExist) {
		return tls.Certificate{}, fmt.Errorf("the proxy's certificate in %s is half there (%v, %v): delete both proxy.key and proxy.crt to make a new one", dir, kerr, cerr)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "meshly-gateway"},
		DNSNames:     []string{"meshly-gateway"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	kb = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
	cb = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tls.Certificate{}, err
	}
	for _, f := range []struct {
		path string
		data []byte
		mode os.FileMode
	}{{keyPath, kb, 0o600}, {certPath, cb, 0o644}} {
		if err := os.WriteFile(f.path+".new", f.data, f.mode); err != nil {
			return tls.Certificate{}, err
		}
		if err := os.Rename(f.path+".new", f.path); err != nil {
			return tls.Certificate{}, err
		}
	}
	return tls.X509KeyPair(cb, kb)
}
