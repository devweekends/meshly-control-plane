package cp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andydunstall/yamux"
	"github.com/gorilla/websocket"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/tunnel"
)

// The agents' own tunnels (decision 0020): each agent keeps one WebSocket to
// GET /agent/v1/tunnel, with yamux on top, and the control plane opens a
// stream down it for each session:
//
//	/api/v1/vps/{name}/terminal   the dashboard's terminal (xterm.js): pty stream
//	/api/v1/vps/{name}/ssh        `meshly ssh`'s ProxyCommand: ssh stream, raw bytes
//
// A session lasts as long as the agent's connection: there is no token on it
// that expires (a Piko tunnel is renewed every few minutes, which would cut
// every SSH session). The machine's own token lets it in; a machine that is
// removed loses its token, and its connection is closed on its next check.

type agentTunnels struct {
	mu sync.Mutex
	m  map[string]*yamux.Session
}

func (s *Server) agentTunnels() *agentTunnels {
	s.tunnelsOnce.Do(func() { s.tunnels = &agentTunnels{m: map[string]*yamux.Session{}} })
	return s.tunnels
}

// set records machine's session, closing one it had before (an agent that
// reconnected before the old connection timed out).
func (t *agentTunnels) set(machine string, sess *yamux.Session) {
	t.mu.Lock()
	old := t.m[machine]
	t.m[machine] = sess
	t.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

func (t *agentTunnels) drop(machine string, sess *yamux.Session) {
	t.mu.Lock()
	if t.m[machine] == sess {
		delete(t.m, machine)
	}
	t.mu.Unlock()
}

func (t *agentTunnels) get(machine string) *yamux.Session {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := t.m[machine]; s != nil && !s.IsClosed() {
		return s
	}
	return nil
}

func (t *agentTunnels) closeAll() {
	t.mu.Lock()
	all := t.m
	t.m = map[string]*yamux.Session{}
	t.mu.Unlock()
	for _, s := range all {
		s.Close()
	}
}

// Connected reports whether machine's agent has its tunnel open.
func (t *agentTunnels) Connected(machine string) bool { return t.get(machine) != nil }

// agentUpgrader takes agents' tunnels. Agents send no Origin; a browser always
// does, so none can open a machine's tunnel with someone's credentials.
var agentUpgrader = websocket.Upgrader{ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10,
	CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}

// handleAgentTunnel keeps one agent's tunnel until it closes or the control
// plane stops.
func (s *Server) handleAgentTunnel(w http.ResponseWriter, r *http.Request) {
	machineID, err := s.machineByToken(r)
	if err != nil {
		fail(w, http.StatusUnauthorized, "unknown machine token")
		return
	}
	ws, err := agentUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade has answered
	}
	sess, err := yamux.Server(tunnel.Conn(ws), tunnel.Yamux())
	if err != nil {
		ws.Close()
		return
	}
	t := s.agentTunnels()
	t.set(machineID, sess)
	log.Printf("tunnel: %s connected", machineID)
	check := time.NewTicker(time.Minute)
	defer check.Stop()
	for done := false; !done; {
		select {
		case <-sess.CloseChan():
			done = true
		case <-s.stopping:
			done = true
		case <-check.C:
			// A machine taken out of the pool keeps no way in.
			if _, err := s.machineByToken(r); err != nil {
				done = true
			}
		}
	}
	sess.Close()
	t.drop(machineID, sess)
	log.Printf("tunnel: %s disconnected", machineID)
}

// openStream opens a session's stream to machine and sends open. The stream
// is ready once the agent agrees.
func (s *Server) openStream(machine string, open proto.TunnelOpen) (net.Conn, error) {
	sess := s.agentTunnels().get(machine)
	if sess == nil {
		return nil, errors.New("its machine has no tunnel open right now: try again in a few seconds")
	}
	st, err := sess.Open()
	if err != nil {
		return nil, fmt.Errorf("opening a session on its machine: %v", err)
	}
	st.SetDeadline(time.Now().Add(20 * time.Second)) // an agent that never answers
	var reply proto.TunnelReply
	if err := tunnel.WriteLine(st, open); err == nil {
		err = tunnel.ReadLine(st, &reply)
		if err != nil {
			st.Close()
			return nil, fmt.Errorf("its machine did not answer: %v", err)
		}
	} else {
		st.Close()
		return nil, err
	}
	if !reply.OK {
		st.Close()
		return nil, errors.New(reply.Error)
	}
	st.SetDeadline(time.Time{})
	return st, nil
}

// sameOrigin: a browser's WebSocket carries the person's cookie whatever page
// opened it, so it must come from the dashboard itself (this host, PUBLIC_URL's
// or DASHBOARD_URL's). The CLI sends no Origin.
func (s *Server) sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	for _, own := range []string{s.publicURL(), s.dashboardURL()} {
		if p, err := url.Parse(own); err == nil && p.Host != "" && strings.EqualFold(u.Host, p.Host) {
			return true
		}
	}
	return false
}

var userUpgrader = websocket.Upgrader{ReadBufferSize: 16 << 10, WriteBufferSize: 16 << 10,
	CheckOrigin: func(r *http.Request) bool { return true }} // sameOrigin has checked it

// vpsSession checks who may open a session on a VPS, before anything is
// upgraded. With ticketOK, a single-use pass (?ticket=, from
// handleVPSTerminalTicket) stands for the cookie and the Origin check: only the
// signed-in dashboard could read it, so any page holding one is that page.
func (s *Server) vpsSession(w http.ResponseWriter, r *http.Request, ticketOK bool) (vpsRow, account, bool) {
	var u account
	ticketVPS := ""
	if t := r.URL.Query().Get("ticket"); ticketOK && t != "" {
		var ok bool
		if ticketVPS, u, ok = s.useVPSTicket(t); !ok {
			fail(w, 403, "this terminal address was used already, has expired, or never existed")
			return vpsRow{}, account{}, false
		}
	} else {
		if !s.sameOrigin(r) {
			fail(w, 403, "this page may not open sessions")
			return vpsRow{}, account{}, false
		}
		var ok bool
		if u, ok = s.currentUser(r); !ok {
			fail(w, 401, "please log in")
			return vpsRow{}, account{}, false
		}
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err == nil && ticketVPS != "" && v.id != ticketVPS {
		err = errors.New("no such VPS")
	}
	if err != nil {
		fail(w, 404, err.Error())
		return v, u, false
	}
	if !v.reachable() {
		msg := "this VPS is " + strings.ReplaceAll(v.status(), "_", " ")
		if v.power != proto.VPSOn {
			msg = "this VPS is switched off: start it first"
		}
		fail(w, 409, msg)
		return v, u, false
	}
	return v, u, true
}

// vpsTicketTTL: how long a terminal pass lasts. The dashboard opens the
// WebSocket right after it asks for one.
const vpsTicketTTL = 60 * time.Second

// handleVPSTerminalTicket gives the signed-in dashboard a single-use pass for
// a VPS's terminal, and the WebSocket address to use it at: this control
// plane's own (PUBLIC_URL). So the terminal works when the dashboard is served
// from another host (such as Vercel, which can't carry WebSockets) and the
// session cookie stays on that host. Like the Labs API's tickets (labs.go).
func (s *Server) handleVPSTerminalTicket(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	ticket := newSecret()
	now := time.Now()
	s.db.Exec(`DELETE FROM vps_tickets WHERE expires_at < ?`, now.Add(-time.Hour).UnixMilli())
	expires := now.Add(vpsTicketTTL)
	if _, err := s.db.Exec(`INSERT INTO vps_tickets(ticket_hash, vps_id, user_id, expires_at) VALUES (?,?,?,?)`,
		hashToken(ticket), v.id, u.ID, expires.UnixMilli()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	base := "ws" + strings.TrimPrefix(s.publicURL(), "http") // https -> wss, http -> ws
	writeJSON(w, 200, map[string]string{
		"url":        base + "/api/v1/vps/" + url.PathEscape(r.PathValue("name")) + "/terminal?ticket=" + ticket,
		"expires_at": expires.UTC().Format(time.RFC3339)})
}

// useVPSTicket spends a terminal pass: the VPS it is for and the person it
// stands for, once, before it expires.
func (s *Server) useVPSTicket(ticket string) (string, account, bool) {
	now := nowMS()
	var vpsID, userID string
	if err := s.db.QueryRow(`UPDATE vps_tickets SET used_at = ? WHERE ticket_hash = ? AND used_at = 0 AND expires_at > ?
RETURNING vps_id, user_id`, now, hashToken(ticket), now).Scan(&vpsID, &userID); err != nil {
		return "", account{}, false
	}
	u, err := s.accountByID(userID)
	return vpsID, u, err == nil
}

// sessionEvent records who opened what, on the VPS's page.
func (s *Server) sessionEvent(v vpsRow, what string) {
	s.db.Exec(`INSERT INTO vps_events(vps_id, at, what) VALUES(?,?,?)`, v.id, nowMS(), what)
}

// handleVPSTerminal: the dashboard's terminal. Each WebSocket message is a
// terminal frame (proto.TermData, TermResize, TermExit), carried to and from
// the agent's pty stream.
func (s *Server) handleVPSTerminal(w http.ResponseWriter, r *http.Request) {
	v, u, ok := s.vpsSession(w, r, true)
	if !ok {
		return
	}
	cols, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rows, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	if cols == 0 || rows == 0 {
		cols, rows = 80, 24
	}
	size := tunnel.Size{Cols: cols, Rows: rows}.Clamp()
	st, err := s.openStream(v.machineID, proto.TunnelOpen{Op: proto.TunnelPTY, VPS: v.id, Cols: size.Cols, Rows: size.Rows, Who: u.Email})
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	defer st.Close()
	ws, err := userUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	s.sessionEvent(v, "terminal opened by "+u.Email)
	done := make(chan struct{})
	var once sync.Once
	end := func() { once.Do(func() { close(done) }) }
	var wmu sync.Mutex // gorilla allows one writer at a time
	send := func(typ byte, payload []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		ws.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return ws.WriteMessage(websocket.BinaryMessage, append([]byte{typ}, payload...))
	}
	// The agent's frames to the browser.
	go func() {
		defer end()
		for {
			typ, payload, err := tunnel.ReadFrame(st)
			if err != nil {
				return
			}
			if send(typ, payload) != nil || typ == proto.TermExit {
				return
			}
		}
	}()
	// The browser's to the agent.
	go func() {
		defer end()
		for {
			t, msg, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if t != websocket.BinaryMessage || len(msg) == 0 || len(msg) > tunnel.MaxFrame {
				continue
			}
			if msg[0] != proto.TermData && msg[0] != proto.TermResize {
				continue
			}
			if tunnel.WriteFrame(st, msg[0], msg[1:]) != nil {
				return
			}
		}
	}()
	// Pings keep the browser's connection alive through nginx and Cloudflare.
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-done:
			return
		case <-s.stopping:
			b, _ := json.Marshal(map[string]any{"code": -1, "reason": "the platform is restarting: reconnect in a moment"})
			send(proto.TermExit, b)
			return
		case <-ping.C:
			wmu.Lock()
			err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second))
			wmu.Unlock()
			if err != nil {
				return
			}
		}
	}
}

// handleVPSSSH: `meshly ssh`'s ProxyCommand. The WebSocket carries an SSH
// connection, byte for byte, to the agent's SSH server for this VPS; the SSH
// client and that server authenticate each other end to end.
func (s *Server) handleVPSSSH(w http.ResponseWriter, r *http.Request) {
	v, u, ok := s.vpsSession(w, r, false)
	if !ok {
		return
	}
	st, err := s.openStream(v.machineID, proto.TunnelOpen{Op: proto.TunnelSSH, VPS: v.id, Who: u.Email})
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	defer st.Close()
	ws, err := userUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	s.sessionEvent(v, "ssh connection from "+u.Email)
	c := tunnel.Conn(ws)
	done := make(chan struct{}, 2)
	go func() { io.Copy(st, c); done <- struct{}{} }()
	go func() { io.Copy(c, st); done <- struct{}{} }()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-done:
			return
		case <-s.stopping:
			return
		case <-ping.C:
			if ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)) != nil {
				return
			}
		}
	}
}
