package cp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

// Serving custom domains. Visitors of a verified host reach its app through
// the control plane's own listeners, then Piko:
//
//	visitor ──HTTPS──► -domains-https ──HTTP, x-piko-endpoint: <app>──► Piko's proxy ──tunnel──► a copy
//
// Piko picks the tunnel by the x-piko-endpoint header, so the visitor's Host
// header (shop.example.com) reaches the app as it was sent. A host claimed for
// a VPS's shared port goes there instead, as that port's link does: through
// its machine's tunnel (vpsdomains.go).
//
// Certificates come from Let's Encrypt (or another ACME server,
// -acme-directory) through autocert, which keeps them in the certs table. One
// is asked for only for a verified host whose app is a live service: the
// first visitor's handshake waits for it, or the check loop fetches it ahead
// (warmCerts) once the host points here. -domains-http answers the HTTP-01
// challenges and sends everything else to HTTPS.

const (
	routeTTL  = 30 * time.Second // how long a host's app (or that it has none) is remembered
	maxRoutes = 10_000           // remembered hosts: past this, forgotten ones make room
	targetTTL = 30 * time.Second // how long DomainsTarget's addresses are remembered

	idleTimeout = 2 * time.Minute // a visitor's idle connection is closed after this

	certWarmers   = 2                   // certificates fetched ahead at once
	certRetry     = 15 * time.Minute    // the wait after a failed (or unfinished) attempt
	certRenewSoon = 30 * 24 * time.Hour // a certificate this close to its end is fetched again

	msgNoApp       = "This domain isn't connected to an app here."
	msgNotAnswered = "The app isn't answering right now."
)

// customDomains is what serving custom domains keeps while it runs.
type customDomains struct {
	certs     *autocert.Manager // nil while custom domains are off
	piko      *url.URL          // Piko's proxy; nil without -piko-proxy
	transport http.RoundTripper // to Piko
	// getCert asks the manager for a certificate ahead of visitors
	// (warmCert); tests put a fake here.
	getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error)

	mu         sync.Mutex
	routes     map[string]routeEntry
	gen        uint64 // counts forgets, so an answer read before one is not kept
	target     targetEntry
	warming    map[string]bool      // hosts whose certificate is being fetched
	warmers    sync.WaitGroup       // those fetches
	checkedNow map[string]time.Time // claim → its last "check now" (domains.go)
}

// routeEntry is what a host serves: an app, or a shared port of a VPS
// (vpsdomains.go).
type routeEntry struct {
	app   string // "" = no app
	vpsID string // "" = no VPS
	port  int    // the VPS's port
	at    time.Time
}

func (e routeEntry) serves() bool { return e.app != "" || e.vpsID != "" }

type targetEntry struct {
	ips []net.IP
	err error
	at  time.Time
}

// setupDomains prepares serving custom domains. Nothing reaches the network
// until a listener gets a visitor or a host needs a certificate.
func (s *Server) setupDomains() {
	d := &customDomains{routes: map[string]routeEntry{}, warming: map[string]bool{}, checkedNow: map[string]time.Time{}}
	s.dom = d
	if !s.domainsOn() {
		return
	}
	if s.cfg.PikoProxy != "" {
		d.piko, _ = url.Parse(s.cfg.PikoProxy) // checked by checkDomainsConfig
		// Every request goes to the one Piko, so keep plenty of connections open to it.
		d.transport = &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:          256,
			MaxIdleConnsPerHost:   256,
			IdleConnTimeout:       90 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
	}
	d.certs = &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		Cache:      &certCache{db: s.db, vault: s.vault},
		HostPolicy: s.certPolicy,
		Client: &acme.Client{DirectoryURL: s.cfg.ACMEDirectory,
			HTTPClient: &http.Client{Transport: &acmeOrders{next: http.DefaultTransport, orders: map[string]string{}}}},
		Email: s.cfg.ACMEEmail,
	}
	d.getCert = d.certs.GetCertificate
}

// acmeOrders fills in the Location header an ACME server may leave out of its
// answer to an order's finalize request. x/crypto's client reads the order's
// address from that header to wait for the certificate, and without it posts
// to an empty address and gives up. RFC 8555 doesn't require the header there:
// Let's Encrypt sends it, but Pebble (its test server) doesn't, and other
// servers may not either. The order's address is learned from the answer that
// created the order, which carries it together with the finalize address.
type acmeOrders struct {
	next   http.RoundTripper
	mu     sync.Mutex
	orders map[string]string // finalize address → the order's address
}

const maxACMEOrders = 1000 // orders remembered at once; more start the list again

func (t *acmeOrders) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.next.RoundTrip(req)
	if err != nil || req.Method != http.MethodPost {
		return res, err
	}
	t.mu.Lock()
	order, finalizing := t.orders[req.URL.String()]
	if finalizing {
		delete(t.orders, req.URL.String())
	}
	t.mu.Unlock()
	if finalizing {
		if res.Header.Get("Location") == "" {
			res.Header.Set("Location", order)
		}
		return res, nil
	}
	loc := res.Header.Get("Location")
	if loc == "" || res.StatusCode >= 300 || !strings.Contains(res.Header.Get("Content-Type"), "json") {
		return res, nil
	}
	// Read the start of the answer to find a finalize address, then hand the
	// client the whole answer as it came.
	start, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		res.Body.Close()
		return nil, err
	}
	res.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(start), res.Body), res.Body}
	var o struct {
		Finalize string `json:"finalize"`
	}
	if json.Unmarshal(start, &o) != nil || o.Finalize == "" {
		return res, nil
	}
	if u, err := req.URL.Parse(loc); err == nil {
		loc = u.String() // a relative Location is relative to the request
	}
	t.mu.Lock()
	if len(t.orders) >= maxACMEOrders {
		t.orders = map[string]string{}
	}
	t.orders[o.Finalize] = loc
	t.mu.Unlock()
	return res, nil
}

// --- which app a host serves

// requestHost is the host a request or handshake is for: no port, lower case,
// no trailing dot.
func requestHost(hostport string) string {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// domainRoute says which app a host serves.
func (s *Server) domainRoute(host string) (string, bool) {
	e := s.hostRoute(host)
	return e.app, e.app != ""
}

// hostRoute says what a host serves: a verified claim of a live service, or
// of a shared port of a VPS that isn't deleted (while VPS links are on).
// Answers, found or not, are remembered for routeTTL, so a busy site costs no
// query per request. A change made in this process forgets the host at once
// (forget).
func (s *Server) hostRoute(host string) routeEntry {
	d := s.dom
	d.mu.Lock()
	e, ok := d.routes[host]
	gen := d.gen
	d.mu.Unlock()
	if ok && time.Since(e.at) < routeTTL {
		return e
	}
	e = routeEntry{}
	err := s.db.QueryRow(`SELECT COALESCE(w.name, ''), COALESCE(v.id, ''), d.vps_port FROM domains d
LEFT JOIN workloads w ON d.workload_id <> '' AND w.id = d.workload_id AND w.state != 'removed' AND w.kind = 'service'
LEFT JOIN vps v ON d.vps_id <> '' AND v.id = d.vps_id AND v.state NOT IN ('deleted','lost')
WHERE d.host = ? AND d.status = 'verified'`, host).Scan(&e.app, &e.vpsID, &e.port)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("custom domains: finding what %s serves: %v", host, err)
		return routeEntry{} // not remembered: the database may answer next time
	}
	if s.links == nil {
		e.vpsID, e.port = "", 0 // a VPS's port is reached the way its links are
	}
	e.at = time.Now()
	d.mu.Lock()
	if d.gen == gen {
		if len(d.routes) >= maxRoutes {
			for h, old := range d.routes {
				if time.Since(old.at) >= routeTTL {
					delete(d.routes, h)
				}
			}
			if len(d.routes) >= maxRoutes {
				d.routes = map[string]routeEntry{}
			}
		}
		d.routes[host] = e
	}
	d.mu.Unlock()
	return e
}

// forget drops what this process remembers about what a host serves.
func (d *customDomains) forget(host string) {
	d.mu.Lock()
	delete(d.routes, host)
	d.gen++
	d.mu.Unlock()
}

// targetAddrs are DomainsTarget's addresses: what a host pointing here shares,
// and a root domain's A and AAAA records. Remembered for targetTTL.
func (s *Server) targetAddrs() ([]net.IP, error) {
	d := s.dom
	d.mu.Lock()
	t := d.target
	d.mu.Unlock()
	if !t.at.IsZero() && time.Since(t.at) < targetTTL {
		return t.ips, t.err
	}
	ctx, cancel := context.WithTimeout(context.Background(), dnsTimeout)
	defer cancel()
	ips, err := s.lookupIP(ctx, s.cfg.DomainsTarget)
	d.mu.Lock()
	d.target = targetEntry{ips: ips, err: err, at: time.Now()}
	d.mu.Unlock()
	return ips, err
}

// --- certificates

// certPolicy lets a certificate be used or asked for only for a verified host
// that serves: its app is a live service, or its VPS port is shared. With
// checkHello and serveCertificate it runs on every handshake, so a host that
// stops serving loses HTTPS at once.
func (s *Server) certPolicy(_ context.Context, host string) error {
	if !s.hostRoute(requestHost(host)).serves() {
		return fmt.Errorf("%s is not a verified custom domain here", host)
	}
	return nil
}

// serveCertificate answers a handshake with the manager's certificate, and
// only for a host that serves. The manager's own check is not relied on: its
// documentation says the policy doesn't apply to certificates it already
// holds (in memory or in the cache), and it answers the CA's tls-alpn-01
// challenges without it, so a renewal it started before a host was removed
// would get a new certificate.
func (s *Server) serveCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if err := s.certPolicy(context.Background(), hello.ServerName); err != nil {
		return nil, err
	}
	return s.dom.certs.GetCertificate(hello)
}

// checkHello refuses a handshake for a host that doesn't serve before
// anything else happens. A visitor resuming an earlier session is never
// asked for a certificate, so serveCertificate alone would let them through.
func (s *Server) checkHello(hello *tls.ClientHelloInfo) (*tls.Config, error) {
	return nil, s.certPolicy(context.Background(), hello.ServerName) // nil: the config as it is
}

func (s *Server) domainsTLSConfig() *tls.Config {
	return &tls.Config{
		GetConfigForClient: s.checkHello,
		GetCertificate:     s.serveCertificate,
		NextProtos:         []string{"h2", "http/1.1", acme.ALPNProto},
		MinVersion:         tls.VersionTLS12,
	}
}

// certCache keeps the manager's certificates, their keys and its ACME account
// key in the certs table: sealed with SECRETS_KEY when there is one, each to
// its own key, so a row copied to another key does not open.
type certCache struct {
	db    *sql.DB
	vault *vault
	plain sync.Once // says once that they are kept unencrypted
}

func (c *certCache) Get(ctx context.Context, key string) ([]byte, error) {
	var data string
	err := c.db.QueryRowContext(ctx, `SELECT data FROM certs WHERE key = ?`, key).Scan(&data)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, autocert.ErrCacheMiss
	case err != nil:
		return nil, err
	case !strings.HasPrefix(data, sealedPrefix):
		return []byte(data), nil // stored without a secrets key
	case c.vault == nil:
		log.Printf("custom domains: %s is sealed, and there is no secrets key to open it: getting a new one", key)
		return nil, autocert.ErrCacheMiss
	}
	plain, err := c.vault.open("cert:"+key, data)
	if err != nil {
		log.Printf("custom domains: %v: getting a new one", err)
		return nil, autocert.ErrCacheMiss
	}
	return []byte(plain), nil
}

func (c *certCache) Put(ctx context.Context, key string, data []byte) error {
	v := string(data)
	if c.vault != nil {
		v = c.vault.seal("cert:"+key, v)
	} else {
		c.plain.Do(func() {
			log.Print("custom domains: no secrets key (-secrets-key), so certificates' private keys are stored unencrypted")
		})
	}
	_, err := c.db.ExecContext(ctx, `INSERT INTO certs(key, data, updated_at) VALUES(?,?,?)
ON CONFLICT (key) DO UPDATE SET data = EXCLUDED.data, updated_at = EXCLUDED.updated_at`, key, v, nowMS())
	return err
}

func (c *certCache) Delete(ctx context.Context, key string) error {
	_, err := c.db.ExecContext(ctx, `DELETE FROM certs WHERE key = ?`, key)
	return err
}

// ecdsaHello is a handshake from a browser that takes ECDSA certificates.
// Without these fields autocert would get an RSA one, for old clients.
func ecdsaHello(host string) *tls.ClientHelloInfo {
	return &tls.ClientHelloInfo{ServerName: host,
		SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
		SupportedCurves:  []tls.CurveID{tls.CurveP256},
		CipherSuites:     []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}}
}

// warmCerts gets ahead of visitors: verified hosts that point here and have
// no certificate yet, or one near its end (after a restart, nothing renews a
// certificate until something asks for it), get one in the background.
func (s *Server) warmCerts(now time.Time) {
	if s.cfg.DomainsHTTPS == "" || s.dom.getCert == nil {
		return
	}
	rows, err := s.db.Query(`SELECT `+domainCols+` FROM domains WHERE status = 'verified' AND pointing
  AND cert_until < ? AND cert_tried_at < ? ORDER BY cert_tried_at, created_at LIMIT 20`,
		now.Add(certRenewSoon).UnixMilli(), now.Add(-certRetry).UnixMilli())
	if err != nil {
		log.Printf("custom domains: %v", err)
		return
	}
	var ds []domainRec
	for rows.Next() {
		if d, err := scanDomain(rows); err == nil {
			ds = append(ds, d)
		}
	}
	rows.Close()
	for _, d := range ds {
		if !s.warmCert(d) {
			break // as many as allowed are being fetched
		}
	}
}

// maybeWarm fetches a just-checked claim's certificate now, if it is one
// warmCerts would fetch.
func (s *Server) maybeWarm(d domainRec, now time.Time) {
	if s.cfg.DomainsHTTPS != "" && s.dom.getCert != nil && d.status == domainVerified && d.pointing &&
		d.certUntil < now.Add(certRenewSoon).UnixMilli() && d.certTriedAt < now.Add(-certRetry).UnixMilli() {
		s.warmCert(d)
	}
}

// warmCert fetches a claim's certificate in the background, and records when
// it ends or why it failed. It returns false when certWarmers are already
// busy; a host already being fetched counts as started.
func (s *Server) warmCert(d domainRec) bool {
	cd := s.dom
	cd.mu.Lock()
	if cd.warming[d.host] {
		cd.mu.Unlock()
		return true
	}
	if len(cd.warming) >= certWarmers {
		cd.mu.Unlock()
		return false
	}
	cd.warming[d.host] = true
	cd.warmers.Add(1)
	cd.mu.Unlock()
	s.db.Exec(`UPDATE domains SET cert_tried_at = ? WHERE id = ?`, nowMS(), d.id)
	go func() {
		defer func() {
			cd.mu.Lock()
			delete(cd.warming, d.host)
			cd.mu.Unlock()
			cd.warmers.Done()
		}()
		cert, err := cd.getCert(ecdsaHello(d.host))
		var leaf *x509.Certificate
		if err == nil {
			if leaf = cert.Leaf; leaf == nil && len(cert.Certificate) > 0 {
				leaf, err = x509.ParseCertificate(cert.Certificate[0])
			}
			if err == nil && leaf == nil {
				err = errors.New("the certificate came without its contents")
			}
		}
		if err != nil {
			msg := err.Error()
			if len(msg) > 300 {
				msg = msg[:300] + "…"
			}
			log.Printf("custom domains: no certificate for %s yet: %s", d.host, msg)
			s.db.Exec(`UPDATE domains SET cert_error = ? WHERE id = ?`, msg, d.id)
			return
		}
		if d.certUntil != leaf.NotAfter.UnixMilli() {
			log.Printf("custom domains: %s has a certificate until %s", d.host, leaf.NotAfter.UTC().Format(time.DateOnly))
		}
		s.db.Exec(`UPDATE domains SET cert_until = ?, cert_error = '' WHERE id = ?`, leaf.NotAfter.UnixMilli(), d.id)
	}()
	return true
}

// --- the listeners

// DomainsHandler serves custom domains over HTTPS: a verified host's
// requests go to its app through Piko, or to its VPS's port the way that
// port's link goes (links.go); everything else gets a 404.
func (s *Server) DomainsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := s.hostRoute(requestHost(r.Host))
		app := route.app
		if route.vpsID != "" {
			s.serveVPSDomain(w, r, route.vpsID, route.port)
			return
		}
		if app == "" {
			http.Error(w, msgNoApp, http.StatusNotFound)
			return
		}
		if s.dom.piko == nil {
			http.Error(w, msgNotAnswered, http.StatusBadGateway)
			return
		}
		rp := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(s.dom.piko)
				pr.Out.Host = pr.In.Host // the app sees the name its visitor used
				pr.SetXForwarded()
				pr.Out.Header.Set("X-Piko-Endpoint", app) // replaces any the visitor sent
			},
			Transport:     s.dom.transport,
			FlushInterval: -1, // streams (server-sent events, downloads) pass at once
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				if !errors.Is(err, context.Canceled) {
					log.Printf("custom domains: %s: %v", r.Host, err)
				}
				http.Error(w, msgNotAnswered, http.StatusBadGateway)
			},
		}
		rp.ServeHTTP(w, r)
	})
}

// DomainsHTTPHandler serves custom domains over plain HTTP: the CA's HTTP-01
// challenges, and a permanent redirect to HTTPS for a verified host.
func (s *Server) DomainsHTTPHandler() http.Handler {
	redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := requestHost(r.Host)
		if !s.hostRoute(host).serves() {
			http.Error(w, msgNoApp, http.StatusNotFound)
			return
		}
		http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect)
	})
	if s.dom.certs == nil {
		return redirect
	}
	return s.dom.certs.HTTPHandler(redirect) // which asks certPolicy before answering a challenge
}

// domainServer is an open custom-domain listener and the server for it.
type domainServer struct {
	srv   *http.Server
	ln    net.Listener
	tlsOn bool
}

func (d domainServer) serve() error {
	if d.tlsOn {
		return d.srv.ServeTLS(d.ln, "", "")
	}
	return d.srv.Serve(d.ln)
}

// openDomainListeners opens the custom-domain listeners, ready to serve. A
// busy port fails here, at start.
func (s *Server) openDomainListeners() ([]domainServer, error) {
	if !s.domainsOn() {
		return nil, nil
	}
	var serve []domainServer
	open := func(what, addr string, srv *http.Server, tlsOn bool) error {
		ln, network, err := listenOn(addr)
		if err != nil {
			for _, d := range serve {
				d.ln.Close()
			}
			return fmt.Errorf("custom domains (%s): %w", what, err)
		}
		log.Printf("custom domains: %s on %s (%s), for names pointed at %s", what, addr, network, s.cfg.DomainsTarget)
		serve = append(serve, domainServer{srv: srv, ln: ln, tlsOn: tlsOn})
		return nil
	}
	// Visitors' idle connections are closed after a while, so they can't pile up.
	if s.cfg.DomainsHTTPS != "" {
		srv := &http.Server{Handler: s.DomainsHandler(), TLSConfig: s.domainsTLSConfig(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: idleTimeout}
		if err := open("HTTPS", s.cfg.DomainsHTTPS, srv, true); err != nil {
			return nil, err
		}
	}
	if s.cfg.DomainsHTTP != "" {
		srv := &http.Server{Handler: s.DomainsHTTPHandler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: idleTimeout}
		if err := open("HTTP", s.cfg.DomainsHTTP, srv, false); err != nil {
			return nil, err
		}
	}
	return serve, nil
}
