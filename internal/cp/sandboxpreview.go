package cp

// Preview links (decision 0062, contracts/sandbox-api.yaml): a sandbox's
// caller shares a port, and it gets a link, such as
// https://5173-sbxk3j9....meshlycloud.com/, that anyone with it can open in a
// browser: an agent starts a website or a dev server in its sandbox and shows
// it to its person. The control plane takes the visit and carries it to that
// port inside the sandbox, the way it carries runs and files: through the
// machine's agent tunnel to the sandbox's guest agent, whose dial op joins
// it to the port on the sandbox's own loopback (labguest/sandbox_dial.go).
// No port opens anywhere, the sandbox needs no network, and no machine's
// address shows. HTTP, WebSockets and server-sent events all go through.
//
// Links have the same shape as VPS links (links.go, -vps-link-url), so the
// same nginx rule and certificate carry them; a preview's name in it is
// "sbx" and 29 random letters and digits: longer than any VPS name may be,
// so the two never blur, and not to be guessed. Each port gets its own: a
// link to one port opens no other. Closing a preview, or the sandbox
// ending, takes its link away at once; closed and shared again, a port gets
// a new link.
//
// A link works while its sandbox runs. While it is paused or starting, its
// visitors see a page that says so; it works again, at the same address,
// once the sandbox runs again. As with VPS links, a dev server (Vite,
// webpack) may be asked for with localhost as the host (dev), and only some
// addresses may be let in (allow, decision 0042).

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/devweekends/meshly-control-plane/pkg/labguest"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	sandboxMaxPreviews = 10    // shared ports per sandbox
	previewNamePrefix  = "sbx" // a preview's name in its link starts so
	previewNameRand    = 29    // and has this many random letters and digits after it
)

// previewNameRe is a preview's name, as it appears in its link's host.
const previewNameRe = `sbx[a-z0-9]{29}`

// newPreviewName is a new preview's name in its link: "sbx" and 29 random
// lowercase letters and digits (about 150 bits).
func newPreviewName() string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]byte, 0, previewNameRand)
	b := make([]byte, 64)
	for len(out) < previewNameRand {
		rand.Read(b)
		for _, c := range b {
			if c < 252 && len(out) < previewNameRand { // 252 = 7*36: every letter as likely
				out = append(out, letters[int(c)%len(letters)])
			}
		}
	}
	return previewNamePrefix + string(out)
}

// sandboxPreview is a shared port of a sandbox and its link.
type sandboxPreview struct {
	Port  int      `json:"port"`
	URL   string   `json:"url"`
	Dev   bool     `json:"dev,omitempty"`
	Allow []string `json:"allow,omitempty"` // only these may open it; none: anyone with the link
}

// previewReq shares a port, or changes how: {"port": 5173, "dev": true,
// "allow": ["203.0.113.7"]} (allow: [] for anyone; left out, as it was).
type previewReq struct {
	Port  int       `json:"port"`
	Dev   bool      `json:"dev"`
	Allow *[]string `json:"allow"`
}

// previewFail is why a port can't be shared: an HTTP status, a code from
// the contract and words for people.
type previewFail struct {
	status    int
	code, msg string
}

// previewsOf is each sandbox's previews, of the ids given.
func (s *Server) previewsOf(ids ...string) map[string][]sandboxPreview {
	out := map[string][]sandboxPreview{}
	if s.links == nil || len(ids) == 0 {
		return out
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.Query(`SELECT session_id, name, port, dev, allow FROM sandbox_previews WHERE session_id IN (?`+
		strings.Repeat(",?", len(ids)-1)+`) ORDER BY port`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, allow string
		var p sandboxPreview
		if rows.Scan(&id, &name, &p.Port, &p.Dev, &allow) != nil {
			continue
		}
		if allow != "" {
			p.Allow = strings.Split(allow, ",")
		}
		p.URL = s.links.url(name, p.Port)
		out[id] = append(out[id], p)
	}
	return out
}

// sharePreview gives a port of sandbox b a link, or changes whether it is a
// dev server and who may open it.
func (s *Server) sharePreview(b sandboxRow, req previewReq) (sandboxPreview, *previewFail) {
	if s.links == nil {
		return sandboxPreview{}, &previewFail{http.StatusConflict, "not_supported",
			"this platform gives sandboxes no preview links yet (its operator sets VPS_LINK_URL)"}
	}
	if req.Port < 1 || req.Port > 65535 {
		return sandboxPreview{}, &previewFail{http.StatusBadRequest, "invalid_request", "a port is a number from 1 to 65535"}
	}
	var allow []string
	if req.Allow != nil {
		var err error
		if allow, err = parseAllow(*req.Allow); err != nil {
			return sandboxPreview{}, &previewFail{http.StatusBadRequest, "invalid_request", err.Error()}
		}
		if len(allow) > 0 && s.cfg.ClientIPHeader == "" {
			return sandboxPreview{}, &previewFail{http.StatusConflict, "not_supported",
				"this platform can't tell its links' visitors' addresses for sure yet, so it can't limit who opens one (its operator sets CLIENT_IP_HEADER)"}
		}
	}
	switch b.state {
	case "ready", "stopped": // a paused sandbox's link works once it resumes
	case "starting":
		return sandboxPreview{}, &previewFail{http.StatusConflict, "not_ready", "the sandbox is still starting: share its port once it is running"}
	default:
		return sandboxPreview{}, &previewFail{http.StatusGone, "gone", "the sandbox has " + map[bool]string{true: "failed", false: "ended"}[b.state == "failed"]}
	}
	var can bool
	s.db.QueryRow(`SELECT sandbox_preview FROM machines WHERE id = ?`, b.machine).Scan(&can)
	if !can {
		return sandboxPreview{}, &previewFail{http.StatusConflict, "not_supported",
			"this sandbox's machine can't carry preview links yet: its lab tools need an update"}
	}
	var had bool
	s.db.QueryRow(`SELECT TRUE FROM sandbox_previews WHERE session_id = ? AND port = ?`, b.id, req.Port).Scan(&had)
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM sandbox_previews WHERE session_id = ?`, b.id).Scan(&n)
	if !had && n >= sandboxMaxPreviews {
		return sandboxPreview{}, &previewFail{http.StatusConflict, "conflict",
			fmt.Sprintf("a sandbox shares at most %d ports: close a preview first", sandboxMaxPreviews)}
	}
	if _, err := s.db.Exec(`INSERT INTO sandbox_previews(name, session_id, port, dev, created_at) VALUES(?,?,?,?,?)
ON CONFLICT (session_id, port) DO UPDATE SET dev = excluded.dev`, newPreviewName(), b.id, req.Port, req.Dev, nowMS()); err != nil {
		return sandboxPreview{}, &previewFail{http.StatusInternalServerError, "internal", err.Error()}
	}
	if req.Allow != nil {
		s.db.Exec(`UPDATE sandbox_previews SET allow = ? WHERE session_id = ? AND port = ?`, strings.Join(allow, ","), b.id, req.Port)
	}
	for _, p := range s.previewsOf(b.id)[b.id] {
		if p.Port == req.Port {
			return p, nil
		}
	}
	return sandboxPreview{}, &previewFail{http.StatusInternalServerError, "internal", "the preview was not kept"}
}

// closePreview takes a port's link away: it stops working at once.
func (s *Server) closePreview(b sandboxRow, port int) bool {
	res, err := s.db.Exec(`DELETE FROM sandbox_previews WHERE session_id = ? AND port = ?`, b.id, port)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// --- the Sandbox API

// handleSandboxPreviewShare: POST /sandbox/v1/sandboxes/{id}/previews.
func (s *Server) handleSandboxPreviewShare(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	b, ok := s.sandboxOf(w, c.user, r.PathValue("id"))
	if !ok {
		return
	}
	var req previewReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		labFail(w, 400, "invalid_request", `the body is {"port": N}, with "dev" and "allow" if wanted`)
		return
	}
	p, f := s.sharePreview(b, req)
	if f != nil {
		labFail(w, f.status, f.code, f.msg)
		return
	}
	writeJSON(w, 200, p)
}

// handleSandboxPreviewList: GET /sandbox/v1/sandboxes/{id}/previews.
func (s *Server) handleSandboxPreviewList(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	b, ok := s.sandboxOf(w, c.user, r.PathValue("id"))
	if !ok {
		return
	}
	out := s.previewsOf(b.id)[b.id]
	if out == nil {
		out = []sandboxPreview{}
	}
	writeJSON(w, 200, map[string]any{"previews": out})
}

// handleSandboxPreviewClose: DELETE /sandbox/v1/sandboxes/{id}/previews/{port}.
func (s *Server) handleSandboxPreviewClose(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	b, ok := s.sandboxOf(w, c.user, r.PathValue("id"))
	if !ok {
		return
	}
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || !s.closePreview(b, port) {
		labFail(w, http.StatusNotFound, "not_found", "this sandbox shares no such port")
		return
	}
	w.WriteHeader(204)
}

// --- the dashboard

// handleShareMySandboxPort: POST /api/v1/sandboxes/{id}/previews.
func (s *Server) handleShareMySandboxPort(w http.ResponseWriter, r *http.Request, u account) {
	b, ok := s.mySandbox(w, r, u)
	if !ok {
		return
	}
	var req previewReq
	if !readJSON(w, r, &req) {
		return
	}
	p, f := s.sharePreview(b, req)
	if f != nil {
		fail(w, f.status, f.msg)
		return
	}
	writeJSON(w, 200, p)
}

// handleCloseMySandboxPort: DELETE /api/v1/sandboxes/{id}/previews/{port}.
func (s *Server) handleCloseMySandboxPort(w http.ResponseWriter, r *http.Request, u account) {
	b, ok := s.mySandbox(w, r, u)
	if !ok {
		return
	}
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || !s.closePreview(b, port) {
		fail(w, 404, "this sandbox shares no such port")
		return
	}
	w.WriteHeader(204)
}

// --- the visitors' side

// serveSandboxPreview carries one visit to a sandbox's shared port, or says
// in plain words why it can't. name is the preview's name in the link.
func (s *Server) serveSandboxPreview(w http.ResponseWriter, r *http.Request, name string, port int) {
	var id, allow string
	var shared int
	var dev bool
	var b sandboxRow
	err := s.db.QueryRow(`SELECT session_id, port, dev, allow FROM sandbox_previews WHERE name = ?`, name).Scan(&id, &shared, &dev, &allow)
	if err == nil && shared == port {
		b, err = scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ? AND kind = 'sandbox'`, id))
	}
	if err != nil || shared != port || (b.state != "starting" && b.state != "ready" && b.state != "stopped") {
		previewPage(w, http.StatusNotFound, "No preview here",
			"There is no sandbox preview at this address. Its sandbox may have ended, or its owner stopped sharing this port.")
		return
	}
	visitor := s.visitorIP(r)
	if allow != "" && (visitor == "" || !allowedIP(visitor, allow)) {
		previewPage(w, http.StatusForbidden, "This preview is private", "Its owner lets only some addresses open it, and yours isn't one of them.")
		return
	}
	switch b.state {
	case "stopped":
		w.Header().Set("Retry-After", "30")
		previewPage(w, http.StatusServiceUnavailable, "This preview's sandbox is paused",
			"It runs in a Meshly sandbox that its owner has paused. It comes back at this address when the sandbox is resumed.")
		return
	case "starting":
		w.Header().Set("Retry-After", "10")
		previewPage(w, http.StatusServiceUnavailable, "This preview's sandbox is starting", "It runs in a Meshly sandbox that is starting. Try again in a moment.")
		return
	}
	t := linkTarget{id: b.id, name: "this sandbox", machine: b.machine, gen: b.generation, port: port, dev: dev, visitor: visitor, sandbox: true}
	s.linkProxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), linkKey{}, t)))
}

// dialSandboxPort is a connection to port inside sandbox t: a stream down
// its machine's tunnel to its guest agent, joined to the port (dial op).
func (s *Server) dialSandboxPort(t linkTarget) (net.Conn, error) {
	st, err := s.labStream(t.machine, proto.TunnelOpen{Op: proto.TunnelLab, Lab: t.id, Who: "preview"})
	if err != nil {
		return nil, err
	}
	if err := labguest.Dial(st, t.port); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}

// previewErrorText says, in plain words, why a visit to a running sandbox's
// port failed. why is the guest agent's refusal or the proxy's own error.
func previewErrorText(t linkTarget, why string) (title, text string) {
	switch {
	case strings.HasPrefix(why, "nothing answers on"):
		return fmt.Sprintf("Nothing answers on port %d of this sandbox", t.port),
			"The sandbox runs, but no program answers on that port yet. Start the program in the sandbox, and make it listen on that port " +
				"(on 0.0.0.0 or localhost)."
	case strings.HasPrefix(why, "unknown op"):
		return "This sandbox can't show previews",
			"It started before its machine could carry preview links. A sandbox started now can."
	case strings.Contains(why, "malformed HTTP"),
		strings.HasPrefix(why, "readLoopPeekFailLocked") && strings.HasSuffix(why, "(<nil>)"):
		return fmt.Sprintf("Port %d of this sandbox isn't a website", t.port),
			"A program answers on that port, but not in HTTP. Previews carry websites and web APIs."
	}
	return "This preview can't be reached right now",
		"It runs in a Meshly sandbox, but its machine couldn't carry the visit (" + why + "). Try again in a minute."
}

// previewPage is a small page that says what a preview link can't do now.
func previewPage(w http.ResponseWriter, code int, title, text string) {
	linkPageAs(w, code, title, text, "A Meshly sandbox preview")
}

// previewHost is the regular expression for preview links' hosts, from VPS
// links' shape: the preview's name where the VPS's goes.
func previewHost(host string) (*regexp.Regexp, error) {
	q := regexp.QuoteMeta(host)
	q = strings.Replace(q, `\{port\}`, `([0-9]{1,5})`, 1)
	q = strings.Replace(q, `\{name\}`, `(`+previewNameRe+`)`, 1)
	return regexp.Compile("^" + q + "$")
}

// previewMachines counts the online machines that may run org's sandboxes
// and carry their previews.
func (s *Server) previewMachines(org string) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM machines WHERE role = ? AND labs AND sandboxes AND sandbox_trusted AND sandbox_preview
  AND status = 'online' AND (org_id IS NULL OR org_id = ?)`, proto.RoleLabs, org).Scan(&n)
	return n
}
