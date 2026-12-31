package cp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// VPS links (decision 0036). A port its owner shares gets a link, such as
// https://5173-box.meshlycloud.com/: the control plane takes the visit and
// carries it to that port inside the VPS, through its machine's own tunnel
// (the agent's, as for terminals and ssh). The link belongs to the VPS, not
// to its machine: when the VPS moves, the same link reaches it on its new
// machine. No port opens on any machine, and no machine's address shows.
//
// The link's shape is -vps-link-url (VPS_LINK_URL), with {port} and {name}
// in its host, e.g. https://{port}-{name}.meshlycloud.com/. One label under
// the platform's domain keeps it inside Cloudflare's free certificate, and a
// VPS name starts with a letter, so the name and port never blur. nginx
// must send these names to the control plane, ahead of apps' (operations.md).
// Empty: no links. Sandboxes' preview links (sandboxpreview.go, decision
// 0062) have the same shape, with a preview's name where a VPS's goes.

const (
	maxVPSPorts = 10  // ports with a link, per VPS
	linkConns   = 256 // connections to one VPS port at once; more wait
)

// linkPattern is the shape of VPS links.
type linkPattern struct {
	scheme, port string // the link's scheme, and its port ("" for the scheme's own)
	host         string // with {port} and {name}
	re           *regexp.Regexp
	pre          *regexp.Regexp // sandboxes' preview links (sandboxpreview.go)
	portFirst    bool           // {port} comes before {name}: the first group is the port
}

// linkLikeName is an app name shaped like a VPS link's first label: kept for
// links while they are on.
var linkLikeName = regexp.MustCompile(`^[0-9]{1,5}-`)

func parseLinkURL(raw string) (*linkPattern, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(strings.NewReplacer("{port}", "porthere", "{name}", "namehere").Replace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("-vps-link-url %q: not an http or https address", raw)
	}
	host := strings.NewReplacer("porthere", "{port}", "namehere", "{name}").Replace(strings.ToLower(u.Hostname()))
	if strings.Count(host, "{port}") != 1 || strings.Count(host, "{name}") != 1 {
		return nil, fmt.Errorf("-vps-link-url %q: its host needs {port} and {name}, as in https://{port}-{name}.example.com/", raw)
	}
	q := regexp.QuoteMeta(host)
	q = strings.Replace(q, `\{port\}`, `([0-9]{1,5})`, 1)
	q = strings.Replace(q, `\{name\}`, `([a-z](?:[a-z0-9-]{0,28}[a-z0-9])?)`, 1)
	re, err := regexp.Compile("^" + q + "$")
	if err != nil {
		return nil, err
	}
	pre, err := previewHost(host)
	if err != nil {
		return nil, err
	}
	return &linkPattern{scheme: u.Scheme, port: u.Port(), host: host, re: re, pre: pre,
		portFirst: strings.Index(host, "{port}") < strings.Index(host, "{name}")}, nil
}

// match says which VPS and port a request's host is a link to.
func (p *linkPattern) match(host string) (name string, port int, ok bool) {
	return p.matchWith(p.re, host)
}

// matchPreview says which sandbox preview, by its name, and port a request's
// host is a link to (sandboxpreview.go).
func (p *linkPattern) matchPreview(host string) (name string, port int, ok bool) {
	return p.matchWith(p.pre, host)
}

func (p *linkPattern) matchWith(re *regexp.Regexp, host string) (name string, port int, ok bool) {
	m := re.FindStringSubmatch(host)
	if m == nil {
		return "", 0, false
	}
	ps, name := m[1], m[2]
	if !p.portFirst {
		ps, name = m[2], m[1]
	}
	port, err := strconv.Atoi(ps)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false
	}
	return name, port, true
}

// domain is the name every link is under: meshlycloud.com for
// https://{port}-{name}.meshlycloud.com/ ("" if none).
func (p *linkPattern) domain() string {
	rest := p.host[strings.LastIndex(p.host, "}")+1:]
	if i := strings.Index(rest, "."); i >= 0 {
		return rest[i+1:]
	}
	return ""
}

// url is the link to port of VPS name.
func (p *linkPattern) url(name string, port int) string {
	h := strings.NewReplacer("{port}", strconv.Itoa(port), "{name}", name).Replace(p.host)
	if p.port != "" {
		h += ":" + p.port
	}
	return p.scheme + "://" + h + "/"
}

// linkTarget is where a visit goes: a port of a VPS, or of a sandbox
// (sandboxpreview.go), on its machine now.
type linkTarget struct {
	id, name, machine string
	gen               int64
	port              int
	dev               bool   // a dev server: it sees localhost as the host it was asked for
	visitor           string // the visitor's address, when known for sure (decision 0042)
	sandbox           bool   // a sandbox's preview: id is the sandbox's
}

type linkKey struct{}

// setupLinks prepares VPS links, when they are on.
func (s *Server) setupLinks() error {
	p, err := parseLinkURL(s.cfg.VPSLinkURL)
	if err != nil || p == nil {
		return err
	}
	s.links = p
	transport := &http.Transport{
		Proxy: nil,
		// Every connection is a stream down the VPS's machine's tunnel, to the
		// port inside it. The request's context says which.
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			t, ok := ctx.Value(linkKey{}).(linkTarget)
			if !ok {
				return nil, errors.New("not a VPS link")
			}
			if t.sandbox {
				return s.dialSandboxPort(t)
			}
			return s.openStream(t.machine, proto.TunnelOpen{Op: proto.TunnelPort, VPS: t.id, Port: t.port})
		},
		MaxIdleConns:          512,
		MaxIdleConnsPerHost:   16,
		MaxConnsPerHost:       linkConns,
		IdleConnTimeout:       60 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true, // what the program sends goes as it is
	}
	s.linkProxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			t := pr.In.Context().Value(linkKey{}).(linkTarget)
			// One pool of connections per VPS placement and port: a VPS that
			// moved is reached on its new machine, never through the old one.
			// (A sandbox's id has an underscore, which no host has.)
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = fmt.Sprintf("%s-g%d-p%d.vps.invalid", strings.ReplaceAll(t.id, "_", "-"), t.gen, t.port)
			pr.Out.Host = pr.In.Host
			if t.dev {
				// A dev server (Vite, webpack) answers only names it knows; it
				// knows localhost. The name asked for goes in X-Forwarded-Host.
				pr.Out.Host = fmt.Sprintf("localhost:%d", t.port)
			}
			pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
			if t.visitor != "" {
				pr.Out.Header.Set("X-Forwarded-For", t.visitor)
			} else {
				pr.Out.Header.Set("X-Forwarded-For", s.clientIP(pr.In))
			}
			proto := "http"
			if overHTTPS(pr.In) {
				proto = "https"
			}
			pr.Out.Header.Set("X-Forwarded-Proto", proto)
			pr.Out.Header.Del("X-Real-IP")
		},
		Transport:     transport,
		FlushInterval: -1, // streams (server-sent events, long answers) go as they come
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return // the visitor left
			}
			t, _ := r.Context().Value(linkKey{}).(linkTarget)
			if t.sandbox {
				title, text := previewErrorText(t, err.Error())
				previewPage(w, http.StatusBadGateway, title, text)
				return
			}
			title, text := linkErrorText(t, err.Error())
			linkPage(w, http.StatusBadGateway, title, text)
		},
	}
	return nil
}

// linkErrorText says, in plain words, why a visit to a running VPS's port
// failed. why is the agent's refusal (fixed words: never an address) or the
// proxy's own error.
func linkErrorText(t linkTarget, why string) (title, text string) {
	switch {
	case strings.HasPrefix(why, "nothing answers on"):
		return fmt.Sprintf("Nothing answers on port %d of %s", t.port, t.name),
			"The VPS runs, but no program answers on that port. If you run this site, start its program " +
				"(the startup command on the VPS's page keeps one running), and make it listen on that port."
	case strings.HasPrefix(why, "unknown session kind"):
		return "This site's machine needs an update",
			"It runs on a Meshly VPS whose machine has an older Meshly, which can't carry links yet. It works once that machine updates."
	case strings.Contains(why, "malformed HTTP"),
		// It spoke before the visit was sent, as SSH and mail servers greet
		// first: Go's transport then fails its idle peek with no error.
		strings.HasPrefix(why, "readLoopPeekFailLocked") && strings.HasSuffix(why, "(<nil>)"):
		return fmt.Sprintf("Port %d of %s isn't a website", t.port, t.name),
			"A program answers on that port, but not in HTTP. Links carry websites and web APIs; reach other programs, " +
				"such as databases, with ssh -L."
	}
	return "This site can't be reached right now",
		"It runs on a Meshly VPS, but its machine couldn't carry the visit (" + why + "). Try again in a minute."
}

// linkRouter sends visits to VPS links and sandboxes' preview links to them,
// and everything else on.
func (s *Server) linkRouter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := requestHost(r.Host)
		if name, port, ok := s.links.matchPreview(host); ok {
			s.serveSandboxPreview(w, r, name, port)
			return
		}
		name, port, ok := s.links.match(host)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		s.serveVPSLink(w, r, name, port)
	})
}

// serveVPSLink carries one visit to port of VPS name, or says in plain words
// why it can't.
func (s *Server) serveVPSLink(w http.ResponseWriter, r *http.Request, name string, port int) {
	v, err := scanVPS(s.db.QueryRow(`SELECT `+vpsCols+vpsFrom+` WHERE v.name = ? AND v.state NOT IN ('deleted','lost')
ORDER BY v.created_at DESC LIMIT 1`, name))
	s.serveVPSPort(w, r, v, err, port, s.visitorIP(r))
}

// serveVPSDomain carries one visit to a custom domain of a VPS's port
// (vpsdomains.go): the same way as its link. Custom domains come to this
// control plane's own listener, so the visitor is whoever connected.
func (s *Server) serveVPSDomain(w http.ResponseWriter, r *http.Request, id string, port int) {
	v, err := scanVPS(s.db.QueryRow(`SELECT `+vpsCols+vpsFrom+` WHERE v.id = ? AND v.state NOT IN ('deleted','lost')`, id))
	visitor, _, _ := net.SplitHostPort(r.RemoteAddr)
	s.serveVPSPort(w, r, v, err, port, visitor)
}

// serveVPSPort carries one visit to a shared port of VPS v (err: v wasn't
// found), from visitor (its address; "" when not known for sure), or says in
// plain words why it can't.
func (s *Server) serveVPSPort(w http.ResponseWriter, r *http.Request, v vpsRow, err error, port int, visitor string) {
	var dev bool
	var allow string
	if err == nil {
		err = s.db.QueryRow(`SELECT dev, allow FROM vps_ports WHERE vps_id = ? AND port = ?`, v.id, port).Scan(&dev, &allow)
	}
	if err != nil {
		linkPage(w, http.StatusNotFound, "No link here", "There is no shared VPS port at this address. Its owner may have stopped sharing it.")
		return
	}
	// Only some addresses may open it (decision 0042). An address that isn't
	// known for sure is none of them.
	if allow != "" && (visitor == "" || !allowedIP(visitor, allow)) {
		linkPage(w, http.StatusForbidden, "This site is private", "Its owner lets only some addresses open it, and yours isn't one of them.")
		return
	}
	if !v.reachable() {
		title, text := linkDownText(v)
		w.Header().Set("Retry-After", "30")
		linkPage(w, http.StatusServiceUnavailable, title, text)
		return
	}
	t := linkTarget{id: v.id, name: v.name, machine: v.machineID, gen: v.generation, port: port, dev: dev, visitor: visitor}
	s.linkProxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), linkKey{}, t)))
}

// visitorIP is a link visitor's address as the proxy in front of this
// control plane says it (-client-ip-header), or "" when this platform can't
// tell it for sure. X-Forwarded-For can't be trusted for this: its first
// entry is whatever the visitor sent.
func (s *Server) visitorIP(r *http.Request) string {
	if s.cfg.ClientIPHeader == "" {
		return ""
	}
	ip := strings.TrimSpace(r.Header.Get(s.cfg.ClientIPHeader))
	if net.ParseIP(ip) == nil {
		return ""
	}
	return ip
}

// maxAllow is how many addresses or ranges a shared port may be limited to.
const maxAllow = 20

// parseAllow checks the addresses a shared port is limited to: addresses or
// ranges (CIDR), kept as ranges.
func parseAllow(in []string) ([]string, error) {
	out := []string{}
	for _, a := range in {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if !strings.Contains(a, "/") {
			ip := net.ParseIP(a)
			if ip == nil {
				return nil, fmt.Errorf("%q is not an address, or a range such as 203.0.113.0/24", a)
			}
			bits := 128
			if v4 := ip.To4(); v4 != nil {
				ip, bits = v4, 32
			}
			a = (&net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}).String()
		} else {
			_, n, err := net.ParseCIDR(a)
			if err != nil {
				return nil, fmt.Errorf("%q is not an address, or a range such as 203.0.113.0/24", a)
			}
			a = n.String()
		}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) > maxAllow {
		return nil, fmt.Errorf("a link can be limited to %d addresses or ranges at most", maxAllow)
	}
	return out, nil
}

// allowedIP says whether ip is in one of ranges (comma-separated CIDRs).
func allowedIP(ip, ranges string) bool {
	addr := net.ParseIP(ip)
	if addr == nil {
		return false
	}
	for _, c := range strings.Split(ranges, ",") {
		if _, n, err := net.ParseCIDR(c); err == nil && n.Contains(addr) {
			return true
		}
	}
	return false
}

// linkDownText says why a VPS's link can't be reached now.
func linkDownText(v vpsRow) (title, text string) {
	switch {
	case v.power != proto.VPSOn:
		return "This site is switched off", "It runs on a Meshly VPS that its owner has switched off."
	case v.status() == "host_offline":
		return "This site is moving, or its machine is offline",
			"It runs on a Meshly VPS whose machine can't be reached right now. Its files are safe: it comes back at this address once it runs again, on the same machine or another one."
	case v.state == vpsFailed:
		return "This site can't start", "It runs on a Meshly VPS that couldn't start. Its owner can see why on its page."
	}
	return "This site is starting", "It runs on a Meshly VPS that is starting, or moving to another machine. Try again in a minute."
}

// linkPage is a small page that says what a link can't do now.
func linkPage(w http.ResponseWriter, code int, title, text string) {
	linkPageAs(w, code, title, text, "A Meshly VPS link")
}

// linkPageAs is linkPage, signed with what kind of link it is.
func linkPageAs(w http.ResponseWriter, code int, title, text, kind string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s</title><style>body{font:16px/1.55 system-ui,sans-serif;max-width:36rem;margin:15vh auto;padding:0 1rem;color:#1c2024}
h1{font-size:1.35rem;margin:0 0 .5rem}p{color:#4a5159;margin:0 0 1rem}small{color:#80868b}
@media(prefers-color-scheme:dark){body{background:#111;color:#eee}p{color:#bbb}}</style></head>
<body><h1>%s</h1><p>%s</p><small>%s</small></body></html>
`, html.EscapeString(title), html.EscapeString(title), html.EscapeString(text), html.EscapeString(kind))
}

// --- the owner's side

// portLink is a shared port of a VPS and its link.
type portLink struct {
	Port  int      `json:"port"`
	URL   string   `json:"url"`
	Dev   bool     `json:"dev,omitempty"`
	Allow []string `json:"allow,omitempty"` // only these may open it (decision 0042); none: anyone
}

// portsInfo is what a VPS's page says about its ports: whether this platform
// gives them links, the shared ones, and the ports its programs listen on.
// CanLimit: this platform knows its link visitors' addresses for sure, so a
// link can be limited to some of them (decision 0042).
type portsInfo struct {
	On        bool               `json:"on"`
	CanLimit  bool               `json:"can_limit,omitempty"`
	Links     []portLink         `json:"links,omitempty"`
	Listening []proto.ListenPort `json:"listening,omitempty"`
}

// portsOf is VPS v's ports, for its page.
func (s *Server) portsOf(v vpsRow) portsInfo {
	out := portsInfo{On: s.links != nil, CanLimit: s.cfg.ClientIPHeader != ""}
	if v.listening != "" {
		json.Unmarshal([]byte(v.listening), &out.Listening)
	}
	if s.links == nil {
		return out
	}
	rows, err := s.db.Query(`SELECT port, dev, allow FROM vps_ports WHERE vps_id = ? ORDER BY port`, v.id)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var l portLink
		var allow string
		rows.Scan(&l.Port, &l.Dev, &allow)
		if allow != "" {
			l.Allow = strings.Split(allow, ",")
		}
		l.URL = s.links.url(v.name, l.Port)
		out.Links = append(out.Links, l)
	}
	return out
}

// handleVPSSharePort gives a port of a VPS a link, or changes whether it is a
// dev server and who may open it: {"port": 5173, "dev": true, "allow":
// ["203.0.113.7", "198.51.100.0/24"]} (allow: [] for anyone; left out, as
// it was).
func (s *Server) handleVPSSharePort(w http.ResponseWriter, r *http.Request, u account) {
	if s.links == nil {
		fail(w, 409, "this platform gives VPS ports no links")
		return
	}
	var req struct {
		Port  int       `json:"port"`
		Dev   bool      `json:"dev"`
		Allow *[]string `json:"allow"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	var allow []string
	if req.Allow != nil {
		var err error
		if allow, err = parseAllow(*req.Allow); err != nil {
			fail(w, 400, err.Error())
			return
		}
		if len(allow) > 0 && s.cfg.ClientIPHeader == "" {
			fail(w, 409, "this platform can't tell its links' visitors' addresses for sure yet, so it can't limit who opens one (its operator sets CLIENT_IP_HEADER)")
			return
		}
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if req.Port < 1 || req.Port > 65535 {
		fail(w, 400, "a port is a number from 1 to 65535")
		return
	}
	var had bool
	s.db.QueryRow(`SELECT TRUE FROM vps_ports WHERE vps_id = ? AND port = ?`, v.id, req.Port).Scan(&had)
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM vps_ports WHERE vps_id = ?`, v.id).Scan(&n)
	if !had && n >= maxVPSPorts {
		fail(w, 409, fmt.Sprintf("a VPS shares at most %d ports: stop sharing one first", maxVPSPorts))
		return
	}
	now := nowMS()
	if _, err := s.db.Exec(`INSERT INTO vps_ports(vps_id, port, dev, created_by, created_at) VALUES(?,?,?,?,?)
ON CONFLICT (vps_id, port) DO UPDATE SET dev = excluded.dev`, v.id, req.Port, req.Dev, u.ID, now); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if req.Allow != nil {
		s.db.Exec(`UPDATE vps_ports SET allow = ? WHERE vps_id = ? AND port = ?`, strings.Join(allow, ","), v.id, req.Port)
		who := "anyone"
		if len(allow) > 0 {
			who = strings.Join(allow, ", ")
		}
		s.sessionEvent(v, fmt.Sprintf("port %d's link can be opened by %s, set by %s", req.Port, who, u.Email))
	}
	if !had {
		s.sessionEvent(v, fmt.Sprintf("port %d shared by %s: %s", req.Port, u.Email, s.links.url(v.name, req.Port)))
		s.tellMachine(v) // its metadata file lists its links (decision 0037)
	}
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSUnsharePort takes a port's link away, and its custom domains
// (vpsdomains.go): they stop working at once.
func (s *Server) handleVPSUnsharePort(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil {
		fail(w, 400, "no such port")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var state string
	tx.QueryRow(`SELECT state FROM vps WHERE id = ? FOR UPDATE`, v.id).Scan(&state) // as a domain is added
	res, err := tx.Exec(`DELETE FROM vps_ports WHERE vps_id = ? AND port = ?`, v.id, port)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	hosts, err := deleteVPSClaims(tx, v.id, port)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.domainsFreed(hosts)
	if n, _ := res.RowsAffected(); n > 0 {
		s.sessionEvent(v, fmt.Sprintf("port %d no longer shared (%s)", port, u.Email))
		s.tellMachine(v)
	}
	writeJSON(w, 200, s.vpsView(v, true))
}
