package cp

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/labguest"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/tunnel"
)

// A sandbox's terminal (decision 0053): a root shell in a running sandbox, so
// a person can watch what an agent does there, or help. Code with a sandbox
// key asks for an address (POST /sandbox/v1/sandboxes/{id}/terminals), and so
// does the dashboard for its signed-in person (POST
// /api/v1/sandboxes/{id}/terminals). The address carries a ticket that opens
// one WebSocket, once, within a minute, from any page: whoever holds it was
// given it by the sandbox's owner. The frames are the VPS and lab terminals'
// (proto.TermData, TermResize, TermExit).

// sandboxTicketTTL: how long a terminal address works. The code that asks for
// one opens it, or hands it to a browser, at once.
const sandboxTicketTTL = 60 * time.Second

// sandboxTerminal answers a single-use address for one terminal into b. who
// (a key's prefix, or the dashboard person's email) goes with the terminal to
// the sandbox's machine.
func (s *Server) sandboxTerminal(w http.ResponseWriter, r *http.Request, b sandboxRow, who string) {
	var req struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			labFail(w, 400, "invalid_request", `the body is {"cols": N, "rows": N}, or nothing`)
			return
		}
	}
	size := tunnel.Size{Cols: 80, Rows: 24}
	if req.Cols > 0 && req.Rows > 0 {
		size = tunnel.Size{Cols: req.Cols, Rows: req.Rows}.Clamp()
	}
	ticket := newSecret()
	expires := time.Now().Add(sandboxTicketTTL)
	if _, err := s.db.Exec(`INSERT INTO sandbox_tickets(ticket_hash, sandbox_id, who, term_cols, term_rows, expires_at) VALUES (?,?,?,?,?,?)`,
		hashToken(ticket), b.id, who, size.Cols, size.Rows, expires.UnixMilli()); err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	base := "ws" + strings.TrimPrefix(s.publicURL(), "http") // https -> wss, http -> ws
	writeJSON(w, 200, map[string]string{"url": base + "/sandbox/v1/terminal?ticket=" + ticket, "expires_at": expires.UTC().Format(time.RFC3339)})
}

func (s *Server) handleSandboxTerminal(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	if b, ok := s.sandboxOf(w, c.user, r.PathValue("id")); ok && sandboxRunning(w, b) {
		s.sandboxTerminal(w, r, b, "key "+c.prefix)
	}
}

// handleMySandboxTerminal: the dashboard's terminal into one of its person's
// sandboxes. The address is the control plane's own (PUBLIC_URL), so it works
// when the dashboard is served from another host, as a VPS's terminal does.
func (s *Server) handleMySandboxTerminal(w http.ResponseWriter, r *http.Request, u account) {
	if b, ok := s.sandboxOf(w, u.ID, r.PathValue("id")); ok && sandboxRunning(w, b) {
		s.sandboxTerminal(w, r, b, u.Email)
	}
}

// handleSandboxTerminalSocket spends a terminal ticket: the WebSocket, carried
// to a login shell in the sandbox through its machine's tunnel.
func (s *Server) handleSandboxTerminalSocket(w http.ResponseWriter, r *http.Request) {
	now := nowMS()
	var id, who string
	var cols, rows int
	if err := s.db.QueryRow(`UPDATE sandbox_tickets SET used_at = ? WHERE ticket_hash = ? AND used_at = 0 AND expires_at > ?
RETURNING sandbox_id, who, term_cols, term_rows`, now, hashToken(r.URL.Query().Get("ticket")), now).Scan(&id, &who, &cols, &rows); err != nil {
		labFail(w, http.StatusForbidden, "forbidden", "this terminal address was used already, has expired, or never existed")
		return
	}
	b, err := scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ? AND kind = 'sandbox'`, id))
	if err != nil || b.state != "ready" {
		labFail(w, http.StatusGone, "gone", "the sandbox is not running")
		return
	}
	st, err := s.labStream(b.machine, proto.TunnelOpen{Op: proto.TunnelLab, Lab: b.id, Who: "terminal for " + who})
	if err != nil {
		labFail(w, http.StatusServiceUnavailable, "unavailable", "the sandbox's machine can't be reached right now: "+err.Error())
		return
	}
	defer st.Close()
	if err := labguest.OpenPTY(st, labguest.Request{Cols: cols, Rows: rows}); err != nil {
		labFail(w, http.StatusBadGateway, "unavailable", "the sandbox did not open a shell: "+err.Error())
		return
	}
	ws, err := userUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	opened := nowMS()
	s.labTerms.Add(1)
	defer s.labTerms.Add(-1)
	s.bridgeLabTerminal(ws, st, b.id, func() string { return s.sandboxEndNote(b.id) })
	labSessionEvent(s.db, b.id, "terminal", "info", "Terminal for "+who+" closed after "+labDuration(nowMS()-opened))
}

// sandboxEndNote is why a sandbox's terminal closed, once the sandbox itself
// has ended; "" while it still runs (its machine or the stream went away).
func (s *Server) sandboxEndNote(id string) string {
	b, err := scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ?`, id))
	if err != nil {
		return ""
	}
	switch v := b.view(); {
	case v.State == "starting" || v.State == "running":
		return ""
	case v.State == "failed" && v.Error != "":
		return "The sandbox failed: " + v.Error + "."
	case v.State == "failed":
		return "The sandbox failed."
	case v.EndReason == "timeout":
		return "The sandbox ended: its time was up."
	case v.EndReason == "no_credits":
		return "The sandbox ended: its account ran out of credits."
	}
	return "The sandbox was ended."
}
