package cp

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Custom domains: an app answers on its owner's own name, such as
// shop.example.com, as well as on its address here.
//
// Someone adds a name to their app: a claim. The claim gets a token, and they
// prove the name is theirs by putting the token in a TXT record at
// _meshly-verify.<host>. A CNAME to DomainsTarget (or, for a root domain, A
// records with its addresses) sends the name's visitors here. A claim is:
//
//   - pending: waiting for its TXT record. A pending claim blocks nobody, so
//     no one can hold a name they can't prove is theirs;
//   - verified: proven. The name serves the app. Only one claim of a name can
//     be verified: a unique index decides races;
//   - taken: another app's claim was verified first. It goes back to pending
//     once no claim of the name is verified.
//
// The control plane checks claims now and then (domainLoop), and when someone
// asks. A verified claim whose TXT record is missing at 3 checks in a row goes
// back to pending, and its name stops serving. A lookup that fails (a timeout,
// a broken DNS server) proves nothing either way, so it changes nothing.
//
// Certificates, the route from a name to its app, and the proxy to Piko are in
// domains_serve.go.

const (
	domainPending  = "pending"
	domainVerified = "verified"
	domainTaken    = "taken"

	txtPrefix        = "_meshly-verify."
	maxDomainsPerApp = 10
	lapseAfter       = 3 // missing TXT records in a row that end a verified claim
	dnsTimeout       = 5 * time.Second
	checkNowEvery    = 10 * time.Second // the most often anyone can ask for a check of a claim
	checksAtOnce     = 4                // the loop's checks run side by side: a slow DNS server waits in parallel
	checksPerRound   = 100

	msgTaken  = "another account verified this domain first"
	msgLapsed = "the TXT record is gone, so this domain stopped serving"
)

func (s *Server) domainsOn() bool { return s.cfg.DomainsTarget != "" }

// checkDomainsConfig checks the custom-domain settings and fills in defaults.
func checkDomainsConfig(c *Config) error {
	c.DomainsTarget = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(c.DomainsTarget)), ".")
	if c.DomainsTarget == "" {
		if c.DomainsHTTPS != "" || c.DomainsHTTP != "" {
			return errors.New("-domains-https and -domains-http need -domains-target")
		}
		return nil
	}
	if !strings.Contains(c.DomainsTarget, ".") || strings.ContainsAny(c.DomainsTarget, ":/ ") || net.ParseIP(c.DomainsTarget) != nil {
		return fmt.Errorf("-domains-target %q: want a host name, e.g. custom.meshlycloud.com", c.DomainsTarget)
	}
	if c.DomainsHTTPS != "" && c.PikoProxy == "" {
		return errors.New("-piko-proxy is required with -domains-https")
	}
	if c.PikoProxy != "" {
		u, err := url.Parse(c.PikoProxy)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("-piko-proxy %q: want e.g. http://127.0.0.1:8000", c.PikoProxy)
		}
	}
	if c.DomainsResolver != "" {
		if _, _, err := net.SplitHostPort(c.DomainsResolver); err != nil {
			c.DomainsResolver = net.JoinHostPort(strings.Trim(c.DomainsResolver, "[]"), "53") // a DNS server's own port
		}
	}
	if c.ACMEDirectory == "" {
		c.ACMEDirectory = "https://acme-v02.api.letsencrypt.org/directory"
	}
	if c.DomainsCheckEvery <= 0 {
		c.DomainsCheckEvery = time.Minute
	}
	return nil
}

// newResolver is the DNS the checks use: the system's, or with addr
// (host:port) one that asks only that server.
func newResolver(addr string) *net.Resolver {
	if addr == "" {
		return net.DefaultResolver
	}
	d := net.Dialer{Timeout: dnsTimeout}
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return d.DialContext(ctx, network, addr)
	}}
}

// --- host names

var ldhRe = regexp.MustCompile(`^[a-z0-9-]+$`)

// normalizeHost tidies a name as someone typed it (spaces, capitals, one
// trailing dot, letters outside ASCII) and checks that it is a name someone
// could own and get a certificate for.
func normalizeHost(raw string) (string, error) {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	switch {
	case h == "":
		return "", errors.New("enter a domain name, such as shop.example.com")
	case net.ParseIP(strings.Trim(h, "[]")) != nil:
		return "", errors.New("use a domain name, not an IP address")
	case strings.Contains(h, "/"):
		return "", errors.New("enter just the name, such as shop.example.com: no https:// and no path")
	case strings.Contains(h, ":"):
		return "", errors.New("enter just the name, such as shop.example.com: no port")
	case strings.Contains(h, "*"):
		return "", errors.New("wildcards are not supported: add each name on its own")
	}
	if !isASCII(h) {
		a, err := idna.Lookup.ToASCII(h)
		if err != nil {
			return "", errors.New("that is not a valid domain name")
		}
		h = a
	}
	if len(h) > 253 {
		return "", errors.New("a domain name is at most 253 characters long")
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return "", errors.New("use a full domain name, such as shop.example.com")
	}
	for _, l := range labels {
		switch {
		case l == "":
			return "", errors.New("a domain name has no empty parts (two dots in a row)")
		case len(l) > 63:
			return "", errors.New("each part of a domain name is at most 63 characters long")
		case !ldhRe.MatchString(l):
			return "", errors.New("a domain name has only letters, digits, hyphens and dots")
		case l[0] == '-' || l[len(l)-1] == '-':
			return "", errors.New("a part of a domain name can't start or end with a hyphen")
		}
	}
	if allDigits(labels[len(labels)-1]) { // 10.1 or 0x7f.1: some programs read these as addresses
		return "", errors.New("use a domain name, not an IP address")
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") {
		return "", errors.New("that name only works on a local network")
	}
	// The name as browsers and certificate authorities see it. This refuses
	// what the checks above let through and no authority signs, such as a
	// broken xn-- part or one with -- in the third and fourth places.
	if a, err := idna.Lookup.ToASCII(h); err != nil || a != h {
		return "", errors.New("that is not a valid domain name")
	}
	return h, nil
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// pathHost reads a host from a URL path the way normalizeHost tidies one,
// without its checks: it only has to find a claim.
func pathHost(raw string) string {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if !isASCII(h) {
		if a, err := idna.Lookup.ToASCII(h); err == nil {
			h = a
		}
	}
	return h
}

// platformHost: the platform's own names, and every name under them, belong to
// no app: the dashboard, the apps' own addresses, the VPS links, the registry,
// the tunnels and the name custom domains point at.
func (s *Server) platformHost(h string) bool {
	own := []string{appDomain(s.cfg.AppURL)}
	if s.links != nil {
		own = append(own, s.links.domain())
	}
	for _, raw := range []string{s.publicURL(), s.dashboardURL(), s.cfg.TunnelURL, s.cfg.RegistryHost, s.cfg.DomainsTarget} {
		raw = strings.TrimSpace(raw)
		if raw != "" && !strings.Contains(raw, "://") {
			raw = "//" + raw // a bare name, such as registry.meshlycloud.com
		}
		if u, err := url.Parse(raw); err == nil {
			own = append(own, strings.TrimSuffix(strings.ToLower(u.Hostname()), "."))
		}
	}
	for _, o := range own {
		if o != "" && (h == o || strings.HasSuffix(h, "."+o)) {
			return true
		}
	}
	return false
}

// appDomain is the domain the apps' own addresses are under: for
// https://{name}.meshlycloud.com/ it is meshlycloud.com.
func appDomain(appURL string) string {
	const mark = "appname0"
	u, err := url.Parse(strings.ReplaceAll(appURL, "{name}", mark))
	if err != nil {
		return ""
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if i := strings.Index(h, mark); i >= 0 {
		// The app's name is part of the host: everything after its label is ours.
		rest := h[i+len(mark):]
		if j := strings.Index(rest, "."); j >= 0 {
			return rest[j+1:]
		}
		return ""
	}
	return h
}

// targetName is the app name that DomainsTarget would be the address of, when
// the target sits right under the apps' domain (custom.meshlycloud.com, with
// apps at {name}.meshlycloud.com): no app may take that name, or its address
// would lead to the custom-domain listener. Otherwise "".
func (s *Server) targetName() string {
	apps := appDomain(s.cfg.AppURL)
	if s.cfg.DomainsTarget == "" || apps == "" || !strings.HasSuffix(s.cfg.DomainsTarget, "."+apps) {
		return ""
	}
	label := strings.TrimSuffix(s.cfg.DomainsTarget, "."+apps)
	if strings.Contains(label, ".") {
		return "" // deeper down: no app's address
	}
	return label
}

// rootDomain: a name right under a public suffix, such as example.com or
// example.com.pk. DNS allows no CNAME there, so it needs A or AAAA records.
func rootDomain(host string) bool {
	d, err := publicsuffix.EffectiveTLDPlusOne(host)
	return err == nil && d == host
}

// --- claims

// domainRec is a claim as stored: an app's, or a VPS port's (vpsdomains.go).
type domainRec struct {
	id, host, workloadID, token, status, err, certErr        string
	failures                                                 int
	pointing                                                 bool
	checkedAt, verifiedAt, certUntil, certTriedAt, createdAt int64
	vpsID                                                    string
	vpsPort                                                  int
}

const domainCols = `id, host, workload_id, token, status, error, failures, pointing,
  checked_at, verified_at, cert_until, cert_error, cert_tried_at, created_at, vps_id, vps_port`

func scanDomain(sc interface{ Scan(...any) error }) (domainRec, error) {
	var d domainRec
	err := sc.Scan(&d.id, &d.host, &d.workloadID, &d.token, &d.status, &d.err, &d.failures, &d.pointing,
		&d.checkedAt, &d.verifiedAt, &d.certUntil, &d.certErr, &d.certTriedAt, &d.createdAt, &d.vpsID, &d.vpsPort)
	return d, err
}

func (s *Server) domainByID(id string) (domainRec, error) {
	return scanDomain(s.db.QueryRow(`SELECT `+domainCols+` FROM domains WHERE id = ?`, id))
}

// claimOf finds an app's claim of a host.
func (s *Server) claimOf(workloadID, host string) (domainRec, error) {
	return scanDomain(s.db.QueryRow(`SELECT `+domainCols+` FROM domains WHERE workload_id = ? AND host = ?`, workloadID, pathHost(host)))
}

// hostVerified: some app's claim of host is verified.
func (s *Server) hostVerified(host string) bool {
	var yes bool
	s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM domains WHERE host = ? AND status = 'verified')`, host).Scan(&yes)
	return yes
}

// domainToken is what a claim's TXT record holds: 32 random hex characters.
func domainToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// addClaim records a pending claim of host for an app.
func (s *Server) addClaim(rec workloadRec, host string, u account) (string, int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", 500, err
	}
	defer tx.Rollback()
	// One claim at a time per app, so two at once can't both pass the limit,
	// and none is added while the app is being removed (that takes its claims).
	var state string
	if err := tx.QueryRow(`SELECT state FROM workloads WHERE id = ? FOR UPDATE`, rec.id).Scan(&state); err != nil || state == "removed" {
		return "", 404, errors.New("no such app")
	}
	var n int
	var mine, verified bool
	if err := tx.QueryRow(`SELECT (SELECT COUNT(*) FROM domains WHERE workload_id = ?),
  EXISTS(SELECT 1 FROM domains WHERE workload_id = ? AND host = ?), EXISTS(SELECT 1 FROM domains WHERE host = ? AND status = 'verified')`,
		rec.id, rec.id, host, host).Scan(&n, &mine, &verified); err != nil {
		return "", 500, err
	}
	switch {
	case mine:
		return "", 409, errors.New("this app already has that domain")
	case verified:
		return "", 409, errors.New("this domain is already connected to an app")
	case n >= maxDomainsPerApp:
		return "", 400, fmt.Errorf("an app can have at most %d domains", maxDomainsPerApp)
	}
	id := newID("d")
	if _, err := tx.Exec(`INSERT INTO domains(id, host, workload_id, created_by, org_id, token, created_at) VALUES(?,?,?,?,?,?,?)`,
		id, host, rec.id, u.ID, nullStr(rec.orgID), domainToken(), nowMS()); err != nil {
		if isUnique(err) {
			return "", 409, errors.New("this app already has that domain")
		}
		return "", 500, err
	}
	if err := tx.Commit(); err != nil {
		return "", 500, err
	}
	return id, 201, nil
}

// deleteClaims deletes an app's claims inside tx (the app is being removed),
// and returns their hosts for domainsFreed once tx commits.
func deleteClaims(tx *sql.Tx, workloadID string) ([]string, error) {
	rows, err := tx.Query(`DELETE FROM domains WHERE workload_id = ? RETURNING host`, workloadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		hosts = append(hosts, h)
	}
	return hosts, rows.Err()
}

// domainsFreed tidies up after claims of these hosts were deleted. A host that
// no claim verifies any more stops serving here at once, its certificates are
// deleted, and the claims it kept out (taken) are checked again soon.
func (s *Server) domainsFreed(hosts []string) {
	for _, h := range hosts {
		if s.hostVerified(h) {
			continue // another app's claim still serves it: keep everything
		}
		s.dom.forget(h)
		s.db.Exec(`DELETE FROM certs WHERE key IN (?, ?)`, h, h+"+rsa")
		s.db.Exec(`UPDATE domains SET status = 'pending', error = '', checked_at = 0 WHERE host = ? AND status = 'taken'`, h)
	}
}

// --- checks

// dnsNotFound: the DNS answered, and there is no such record. Go says "no such
// host" both when the name doesn't exist and when it has no record of the
// type asked. Anything else that goes wrong proves nothing: a timeout, a
// server failure, or a "lame referral" (an answer that is neither
// authoritative nor from a resolver, which some test DNS servers give).
func dnsNotFound(err error) bool {
	var de *net.DNSError
	return errors.As(err, &de) && (de.IsNotFound || de.Err == "no such host")
}

// dnsLookups are what one check finds.
type dnsLookups struct {
	txt       []string
	txtErr    error
	ips       []net.IP // the claimed host's addresses
	ipErr     error
	target    []net.IP // DomainsTarget's
	targetErr error
}

// lookUp asks the DNS everything a check needs, side by side, each with
// its own time limit.
func (s *Server) lookUp(host string) dnsLookups {
	var l dnsLookups
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), dnsTimeout)
		defer cancel()
		l.txt, l.txtErr = s.lookupTXT(ctx, txtPrefix+host)
	}()
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), dnsTimeout)
		defer cancel()
		l.ips, l.ipErr = s.lookupIP(ctx, host)
	}()
	go func() {
		defer wg.Done()
		l.target, l.targetErr = s.targetAddrs()
	}()
	wg.Wait()
	return l
}

// holds says whether one of the TXT records is the token. Go's resolver joins
// a record that comes in several strings (a long value is split in chunks of
// 255), so each answer is a whole record.
func holds(records []string, token string) bool {
	for _, r := range records {
		if strings.TrimSpace(strings.Trim(strings.TrimSpace(r), `"`)) == token {
			return true
		}
	}
	return false
}

func sharesAddress(a, b []net.IP) bool {
	for _, x := range a {
		for _, y := range b {
			if x.Equal(y) {
				return true
			}
		}
	}
	return false
}

// checkDomain looks up a claim's records and moves the claim on (see the
// states at the top of this file). Every write is made only if the claim is
// still as it was read, so a check that runs at the same time as another one
// (the loop's and someone's "check now") never counts twice.
func (s *Server) checkDomain(id string) error {
	d, err := s.domainByID(id)
	if err != nil {
		return err
	}
	start := nowMS()
	status := d.status
	if status == domainTaken {
		if s.hostVerified(d.host) { // the winner still holds it: nothing to look up
			_, err := s.db.Exec(`UPDATE domains SET checked_at = ? WHERE id = ? AND status = ? AND checked_at = ?`, start, d.id, d.status, d.checkedAt)
			return err
		}
		status = domainPending // the winner is gone: this claim may be verified now
	}
	l := s.lookUp(d.host)
	proof := l.txtErr == nil && holds(l.txt, d.token)
	pointing := d.pointing
	switch {
	case l.ipErr == nil && l.targetErr == nil:
		pointing = sharesAddress(l.ips, l.target)
	case dnsNotFound(l.ipErr):
		pointing = false
	} // otherwise a lookup failed: keep what was known

	if proof && status == domainPending {
		return s.verify(d, pointing, start)
	}
	failures, verifiedAt, msg := d.failures, d.verifiedAt, ""
	txtName := txtPrefix + d.host
	switch {
	case proof: // verified, and still proven
		failures = 0
	case l.txtErr != nil && !dnsNotFound(l.txtErr):
		msg = fmt.Sprintf("could not look up %s just now (%s): it is checked again soon", txtName, dnsReason(l.txtErr))
	case status == domainVerified:
		failures++
		msg = fmt.Sprintf("the TXT record %s is missing or changed (%d of %d checks): put it back, or this domain stops serving", txtName, failures, lapseAfter)
		if failures >= lapseAfter {
			status, failures, verifiedAt, msg = domainPending, 0, 0, msgLapsed
		}
	case l.txtErr != nil || len(l.txt) == 0: // not found, or an answer with no records
		msg = "no TXT record at " + txtName + " yet"
	default:
		msg = "the TXT record at " + txtName + " does not hold this domain's token"
	}
	res, err := s.db.Exec(`UPDATE domains SET status = ?, error = ?, failures = ?, pointing = ?, verified_at = ?, checked_at = ?
WHERE id = ? AND status = ? AND checked_at = ?`, status, msg, failures, pointing, verifiedAt, start, d.id, d.status, d.checkedAt)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 && d.status == domainVerified && status == domainPending {
		log.Printf("domains: %s stopped serving: %s", d.host, msgLapsed)
		s.domainsLapsed(d.host)
	}
	return nil
}

// verify makes a pending claim with its TXT record verified, unless another
// claim of the host was verified first: then this one is taken.
func (s *Server) verify(d domainRec, pointing bool, start int64) error {
	res, err := s.db.Exec(`UPDATE domains SET status = 'verified', error = '', failures = 0, pointing = ?, verified_at = ?, checked_at = ?
WHERE id = ? AND status = ? AND checked_at = ?`, pointing, start, start, d.id, d.status, d.checkedAt)
	if isUnique(err) { // the unique index on verified hosts: someone else won
		_, err = s.db.Exec(`UPDATE domains SET status = 'taken', error = ?, failures = 0, pointing = ?, checked_at = ?
WHERE id = ? AND status = ? AND checked_at = ?`, msgTaken, pointing, start, d.id, d.status, d.checkedAt)
		return err
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		s.db.Exec(`UPDATE domains SET status = 'taken', error = ? WHERE host = ? AND status = 'pending' AND id <> ?`, msgTaken, d.host, d.id)
		s.dom.forget(d.host)
		log.Printf("domains: %s verified", d.host)
	}
	return nil
}

// domainsLapsed: a verified host lost its TXT record. It stops serving here at
// once, and the claims it kept out (taken) are checked again soon. Its
// certificates stay, in case the record comes back.
func (s *Server) domainsLapsed(host string) {
	s.dom.forget(host)
	s.db.Exec(`UPDATE domains SET status = 'pending', error = '', checked_at = 0 WHERE host = ? AND status = 'taken'`, host)
}

// dnsReason is a lookup's error in a few words.
func dnsReason(err error) string {
	var de *net.DNSError
	switch {
	case errors.As(err, &de) && de.IsTimeout:
		return "the DNS server did not answer in time"
	case errors.As(err, &de):
		return de.Err
	}
	return err.Error()
}

// --- the schedule

// dueDomains are the claims to check now, oldest check first. A pending
// claim is checked every minute in its first hour, every 10 minutes in its
// first day, then hourly; verified and taken claims every 6 hours. A claim is
// due half a round early, so the ticker's jitter never makes it skip a round.
func (s *Server) dueDomains(now int64) []string {
	base := now + s.cfg.DomainsCheckEvery.Milliseconds()/2
	minute, hour := time.Minute.Milliseconds(), time.Hour.Milliseconds()
	return s.ids(`SELECT id FROM domains WHERE
  (status = 'pending' AND ((created_at > ? AND checked_at <= ?) OR (created_at <= ? AND created_at > ? AND checked_at <= ?)
    OR (created_at <= ? AND checked_at <= ?)))
  OR (status <> 'pending' AND checked_at <= ?)
ORDER BY checked_at, created_at LIMIT ?`,
		now-hour, base-minute,
		now-hour, now-24*hour, base-10*minute,
		now-24*hour, base-hour,
		base-6*hour, checksPerRound)
}

// domainLoop checks the claims that are due, then gets the certificates that
// verified hosts still need (domains_serve.go).
func (s *Server) domainLoop() {
	s.loop(s.cfg.DomainsCheckEvery, nil, func() { s.domainsOnce(time.Now()) })
}

func (s *Server) domainsOnce(now time.Time) {
	ids := s.dueDomains(now.UnixMilli())
	slots := make(chan struct{}, checksAtOnce)
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			if err := s.checkDomain(id); err != nil {
				log.Printf("domains: checking %s: %v", id, err)
			}
		}()
	}
	wg.Wait()
	s.warmCerts(time.Now())
}

// --- the API

// domainsInfo tells the dashboard about custom domains (in GET /api/v1/me).
type domainsInfo struct {
	On     bool   `json:"on"`     // there is a target, so apps can have custom domains
	HTTPS  bool   `json:"https"`  // this control plane serves them over HTTPS, so it gets their certificates
	Target string `json:"target"` // where their CNAMEs point; empty when off
}

// domainView is a claim as its app's people see it. The dashboard depends on
// these names.
type domainView struct {
	Host       string   `json:"host"`
	Status     string   `json:"status"` // pending, verified or taken
	Error      string   `json:"error"`  // why the last check failed, or why it went back to pending
	TXTName    string   `json:"txt_name"`
	TXTValue   string   `json:"txt_value"`
	CNAME      string   `json:"cname"`     // where the host points
	Addresses  []string `json:"addresses"` // a root domain's A and AAAA records instead; empty if unknown
	Pointing   bool     `json:"pointing"`  // the host's addresses are already ours
	CheckedAt  int64    `json:"checked_at"`
	VerifiedAt int64    `json:"verified_at"`
	CertUntil  int64    `json:"cert_until"`
	CertError  string   `json:"cert_error"`
	URL        string   `json:"url"`
}

func (s *Server) viewDomain(d domainRec) domainView {
	addrs := []string{}
	if rootDomain(d.host) {
		ips, _ := s.targetAddrs()
		for _, ip := range ips {
			addrs = append(addrs, ip.String())
		}
		sort.Slice(addrs, func(i, j int) bool { // IPv4 (A records) first
			if v4i, v4j := !strings.Contains(addrs[i], ":"), !strings.Contains(addrs[j], ":"); v4i != v4j {
				return v4i
			}
			return addrs[i] < addrs[j]
		})
	}
	return domainView{Host: d.host, Status: d.status, Error: d.err, TXTName: txtPrefix + d.host, TXTValue: d.token,
		CNAME: s.cfg.DomainsTarget, Addresses: addrs, Pointing: d.pointing, CheckedAt: d.checkedAt, VerifiedAt: d.verifiedAt,
		CertUntil: d.certUntil, CertError: d.certErr, URL: "https://" + d.host + "/"}
}

// domainApp loads the app a domain request is about, or answers why not.
func (s *Server) domainApp(w http.ResponseWriter, r *http.Request, u account) (workloadRec, bool) {
	if !s.domainsOn() {
		fail(w, 400, "custom domains are off on this server")
		return workloadRec{}, false
	}
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, "no such app")
		return rec, false
	}
	if rec.kind != proto.KindService {
		fail(w, 400, "only services can have custom domains")
		return rec, false
	}
	return rec, true
}

// handleListDomains: an app's claims, newest first.
func (s *Server) handleListDomains(w http.ResponseWriter, r *http.Request, u account) {
	rec, ok := s.domainApp(w, r, u)
	if !ok {
		return
	}
	rows, err := s.db.Query(`SELECT `+domainCols+` FROM domains WHERE workload_id = ? ORDER BY created_at DESC, id`, rec.id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	var ds []domainRec
	for rows.Next() {
		if d, err := scanDomain(rows); err == nil {
			ds = append(ds, d)
		}
	}
	rows.Close()
	out := make([]domainView, 0, len(ds))
	for _, d := range ds {
		out = append(out, s.viewDomain(d))
	}
	writeJSON(w, 200, out)
}

// handleAddDomain claims a host for an app and checks it at once, so a TXT
// record made beforehand verifies it straight away.
func (s *Server) handleAddDomain(w http.ResponseWriter, r *http.Request, u account) {
	rec, ok := s.domainApp(w, r, u)
	if !ok {
		return
	}
	var req struct {
		Host string `json:"host"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	host, err := normalizeHost(req.Host)
	if err == nil && s.platformHost(host) {
		err = errors.New("that name belongs to this platform")
	}
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	id, code, err := s.addClaim(rec, host, u)
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	log.Printf("web: %s added the domain %s to %s", u.Email, host, rec.name)
	s.checkAndReply(w, 201, id)
}

// handleCheckDomain checks a claim now, at most once every checkNowEvery.
func (s *Server) handleCheckDomain(w http.ResponseWriter, r *http.Request, u account) {
	rec, ok := s.domainApp(w, r, u)
	if !ok {
		return
	}
	d, err := s.claimOf(rec.id, r.PathValue("host"))
	if err != nil {
		fail(w, 404, "this app has no such domain")
		return
	}
	if !s.dom.mayCheckNow(d.id, time.Now()) {
		fail(w, http.StatusTooManyRequests, "wait a few seconds")
		return
	}
	s.checkAndReply(w, 200, d.id)
}

// mayCheckNow records a "check now" of a claim, unless the last one was less
// than checkNowEvery ago. Only these count: the check made when a claim is
// added, and the loop's, don't make anyone wait.
func (d *customDomains) mayCheckNow(id string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if last, ok := d.checkedNow[id]; ok && now.Sub(last) < checkNowEvery {
		return false
	}
	if len(d.checkedNow) >= 1000 {
		for k, last := range d.checkedNow {
			if now.Sub(last) >= checkNowEvery {
				delete(d.checkedNow, k)
			}
		}
	}
	d.checkedNow[id] = now
	return true
}

// checkAndReply checks a claim and answers with what it shows now. A verified
// host that points here gets its certificate fetched at once.
func (s *Server) checkAndReply(w http.ResponseWriter, code int, id string) {
	if err := s.checkDomain(id); err != nil {
		log.Printf("domains: checking %s: %v", id, err)
	}
	d, err := s.domainByID(id)
	if err != nil {
		fail(w, 404, "this app has no such domain") // removed meanwhile
		return
	}
	s.maybeWarm(d, time.Now())
	writeJSON(w, code, s.viewDomain(d))
}

// handleRemoveDomain deletes a claim. A verified host stops serving at once.
func (s *Server) handleRemoveDomain(w http.ResponseWriter, r *http.Request, u account) {
	rec, ok := s.domainApp(w, r, u)
	if !ok {
		return
	}
	host := pathHost(r.PathValue("host"))
	res, err := s.db.Exec(`DELETE FROM domains WHERE workload_id = ? AND host = ?`, rec.id, host)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 404, "this app has no such domain")
		return
	}
	s.domainsFreed([]string{host})
	log.Printf("web: %s removed the domain %s from %s", u.Email, host, rec.name)
	w.WriteHeader(http.StatusNoContent)
}
