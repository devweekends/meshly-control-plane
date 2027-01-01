package cp

import (
	"net/http"
	"strings"
	"time"
)

// Where an account is signed in (Account > Devices): each session's browser
// or app, address and last use, and ending one or all the others.

// sessionSeenEvery: how stale a session's last use may be before a request
// writes it again.
const sessionSeenEvery = 10 * time.Minute

// newSession records a session made by r and returns its token, which only
// the person holds.
func (s *Server) newSession(r *http.Request, userID, client string) string {
	return s.newSessionFrom(userID, client, s.trustedIP(r), clip(r.UserAgent(), maxUserAgent))
}

func (s *Server) newSessionFrom(userID, client, ip, agent string) string {
	token, now := newSecret(), time.Now()
	s.db.Exec(`INSERT INTO sessions(token_hash, user_id, client, expires_at, created_at, seen_at, ip, user_agent) VALUES(?,?,?,?,?,?,?,?)`,
		hashToken(token), userID, client, now.Add(sessionTTL).UnixMilli(), now.UnixMilli(), now.UnixMilli(), ip, agent)
	return token
}

// sessionView is one device. ID is the start of the token's hash: it names
// the session and says nothing about the token.
type sessionView struct {
	ID      string `json:"id"`
	Client  string `json:"client"` // web, desktop or cli
	Browser string `json:"browser,omitempty"`
	IP      string `json:"ip,omitempty"`
	Created int64  `json:"created,omitempty"` // 0: signed in before this was kept
	Seen    int64  `json:"seen,omitempty"`
	Current bool   `json:"current"`
}

const sessionIDLen = 16

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request, u account) {
	rows, err := s.db.Query(`SELECT token_hash, client, user_agent, ip, created_at, seen_at FROM sessions
WHERE user_id = ? AND expires_at > ? ORDER BY seen_at DESC, token_hash`, u.ID, nowMS())
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	mine, out := hashToken(sessionToken(r)), []sessionView{}
	for rows.Next() {
		var v sessionView
		var hash, agent string
		if err := rows.Scan(&hash, &v.Client, &agent, &v.IP, &v.Created, &v.Seen); err != nil {
			fail(w, 500, err.Error())
			return
		}
		v.ID, v.Current = hash[:sessionIDLen], hash == mine
		if agent != "" && v.Client == "web" {
			v.Browser = browserOf(agent)
		}
		out = append(out, v)
	}
	writeJSON(w, 200, out)
}

// handleEndSession: DELETE /api/v1/me/sessions/{id}; "others" is every one
// but this.
func (s *Server) handleEndSession(w http.ResponseWriter, r *http.Request, u account) {
	id, mine := r.PathValue("id"), hashToken(sessionToken(r))
	q, args := `DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, []any{u.ID, mine}
	if id != "others" {
		if strings.HasPrefix(mine, id) {
			fail(w, 409, "this is the device you're using: log out instead")
			return
		}
		q, args = q+` AND LEFT(token_hash, ?) = ?`, append(args, sessionIDLen, id)
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 && id != "others" {
		fail(w, 404, "that device is signed out already")
		return
	}
	if n > 0 {
		s.logSecurity(r, secEvent{UserID: u.ID, Kind: evSessionsEnded})
	}
	writeJSON(w, 200, map[string]int64{"ended": n})
}

// handleSetName: PUT /api/v1/me/name {name}.
func (s *Server) handleSetName(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	u.Name = strings.TrimSpace(req.Name)
	if !plainText(u.Name, 60) {
		fail(w, 400, "enter your name (up to 60 characters)")
		return
	}
	if _, err := s.db.Exec(`UPDATE users SET name = ? WHERE id = ?`, u.Name, u.ID); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, u)
}
