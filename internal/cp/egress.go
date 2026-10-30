package cp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Egress: how a community app uses an API key without holding it. The app sends
// its request to /egress/<path> with its stand-in token where the key would go
// (Authorization: Bearer, Basic auth, a header of its own, or the query). The
// control plane checks the token (signed, and its copy still running), swaps in
// the real key, sends the request to that key's one host over HTTPS, and streams
// the answer back:
//
//	app ──Bearer ccs_…──► /egress/v1/chat ──Bearer sk-…──► https://api.openai.com/v1/chat
//
// The host comes from the secret, never from the request, and the connection
// refuses every address that is not public (localhost, private networks, the
// cloud's metadata service), so the proxy cannot be turned on our own servers.

const egressMaxBody = 32 << 20

// handleEgress is one API call of a community app.
func (s *Server) handleEgress(w http.ResponseWriter, r *http.Request) {
	if s.vault == nil {
		fail(w, 503, "this control plane keeps no secrets (no SECRETS_KEY)")
		return
	}
	tokens := standIns(r)
	if len(tokens) == 0 {
		fail(w, 401, "send your app's stand-in key (ccs_…) where the real API key would go")
		return
	}
	call, code, err := s.egressLookup(tokens)
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	if !s.egressLimit.allow(call.instance) {
		w.Header().Set("Retry-After", "1")
		fail(w, 429, "too many API calls from this copy of the app: slow down")
		return
	}
	escaped := strings.TrimPrefix(r.URL.EscapedPath(), "/egress")
	target := &url.URL{Scheme: "https", Host: call.host, RawPath: escaped, RawQuery: swapQuery(r.URL.RawQuery, call.keys)}
	target.Path, _ = url.PathUnescape(escaped)
	for _, id := range call.secrets {
		go s.db.Exec(`UPDATE secrets SET uses = uses + 1, last_used = ? WHERE id = ?`, nowMS(), id)
	}
	r.Body = http.MaxBytesReader(w, r.Body, egressMaxBody)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL, pr.Out.Host = target, call.host
			// The API learns nothing about the machine or our proxy chain.
			for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Forwarded"} {
				pr.Out.Header.Del(h)
			}
			for _, vs := range pr.Out.Header {
				for i, v := range vs {
					vs[i] = swapHeader(v, call.keys)
				}
			}
		},
		Transport:     s.egressTransport,
		FlushInterval: -1, // stream answers (server-sent events) as they come
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Printf("egress: %s for %s: %v", call.host, call.instance, err)
			fail(w, 502, "could not reach "+call.host+": "+err.Error())
		},
	}
	proxy.ServeHTTP(w, r)
}

// egressCall is what a request's stand-in tokens allow.
type egressCall struct {
	host     string
	instance string            // the copy of the app making the call
	keys     map[string]string // stand-in token -> the real key
	secrets  []string          // their secrets' ids, to count uses
}

var errBadStandIn = errors.New("that stand-in key (ccs_…) is not valid")

// egressLookup checks each token: signed by us, its copy still running, a
// community app's API key. All of one request's keys must be for one host.
func (s *Server) egressLookup(tokens []string) (egressCall, int, error) {
	c := egressCall{keys: map[string]string{}}
	for _, tok := range tokens {
		inst, sid, ok := s.vault.checkStandIn(tok)
		if !ok {
			return c, 401, errBadStandIn
		}
		var host, sealed, state, org string
		err := s.db.QueryRow(`SELECT x.host, x.value, i.state, COALESCE(w.org_id, '')
FROM secrets x JOIN instances i ON i.workload_id = x.workload_id JOIN workloads w ON w.id = x.workload_id
WHERE x.id = ? AND i.id = ?`, sid, inst).Scan(&host, &sealed, &state, &org)
		switch {
		case err != nil || host == "" || org != "":
			return c, 401, errBadStandIn
		case !strings.Contains(active, "'"+state+"'"):
			return c, 401, errors.New("that stand-in key belongs to a copy of the app that has stopped")
		case c.host != "" && c.host != host:
			return c, 400, errors.New("these keys are for different hosts: send one request per host")
		case c.instance != "" && c.instance != inst:
			return c, 400, errors.New("these keys belong to different copies of the app")
		}
		key, err := s.vault.open(sid, sealed)
		if err != nil {
			log.Printf("egress: %v", err)
			return c, 500, errors.New("the key could not be read")
		}
		c.host, c.instance = host, inst
		c.keys[tok] = key
		c.secrets = append(c.secrets, sid)
	}
	return c, 200, nil
}

// standIns finds every stand-in token in a request: in any header, inside
// Basic auth, or in the query.
func standIns(r *http.Request) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		for _, t := range standInRe.FindAllString(s, -1) {
			if !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	for _, vs := range r.Header {
		for _, v := range vs {
			add(v)
			if creds, ok := basicCreds(v); ok {
				add(creds)
			}
		}
	}
	add(r.URL.RawQuery)
	return out
}

// basicCreds decodes "Basic <base64 of user:password>".
func basicCreds(v string) (string, bool) {
	scheme, cred, ok := strings.Cut(v, " ")
	if !ok || !strings.EqualFold(scheme, "basic") {
		return "", false
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cred))
	return string(b), err == nil
}

func swapTokens(s string, keys map[string]string, enc func(string) string) string {
	return standInRe.ReplaceAllStringFunc(s, func(t string) string {
		if k, ok := keys[t]; ok {
			return enc(k)
		}
		return t
	})
}

// swapHeader puts the real keys where the tokens were, inside Basic auth too.
func swapHeader(v string, keys map[string]string) string {
	if creds, ok := basicCreds(v); ok && standInRe.MatchString(creds) {
		scheme, _, _ := strings.Cut(v, " ")
		return scheme + " " + base64.StdEncoding.EncodeToString([]byte(swapTokens(creds, keys, func(k string) string { return k })))
	}
	return swapTokens(v, keys, func(k string) string { return k })
}

func swapQuery(q string, keys map[string]string) string {
	return swapTokens(q, keys, url.QueryEscape)
}

// newEgressTransport calls APIs over HTTPS on public addresses only. Each
// address is checked after DNS and then dialled as checked, so a name cannot
// look public for the check and private for the connection.
func newEgressTransport() *http.Transport {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if port != "443" {
				return nil, fmt.Errorf("APIs are called on port 443 only, not %s", port)
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if !publicIP(ip.IP) {
					return nil, fmt.Errorf("%s is at %s, which is not a public address", host, ip.IP)
				}
			}
			err = fmt.Errorf("%s has no address", host)
			for _, ip := range ips {
				var c net.Conn
				if c, err = d.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port)); err == nil {
					return c, nil
				}
			}
			return nil, err
		},
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Minute, // a long model answer comes all at once
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   16,
	}
}

// nonPublic are ranges that net.IP's own checks leave out: "this network",
// carrier-grade NAT, IETF protocol use, benchmarking, reserved, NAT64 and
// documentation.
var nonPublic = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4", "64:ff9b::/96", "2001:db8::/32"} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

// publicIP: an address on the internet, not this machine, a private network or
// the link (169.254.169.254, where a cloud server finds its own credentials).
func publicIP(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return false
	}
	for _, n := range nonPublic {
		if n.Contains(ip) {
			return false
		}
	}
	return true
}

// egressLimiter lets each copy of an app make so many calls a second, with a
// burst of twice that, so a stand-in token taken from a machine cannot run up
// the key owner's bill quickly.
type egressLimiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newEgressLimiter(rate float64) *egressLimiter {
	if rate <= 0 {
		rate = 10
	}
	return &egressLimiter{rate: rate, burst: max(1, 2*rate), buckets: map[string]*bucket{}}
}

func (l *egressLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) > 10000 { // old copies: start over rather than grow
			l.buckets = map[string]*bucket{}
		}
		b = &bucket{tokens: l.burst, at: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rate)
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
