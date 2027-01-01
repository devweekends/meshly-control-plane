package cp

import (
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Use case requests: the front page's form for someone whose need isn't on its
// list. Anyone may send one, with an account or without; the platform admin
// reads them on the dashboard (/admin/requests), with the asker's email to
// answer to, and marks them done or deletes them.
//
// The form is open to the world, so it has limits: per email address and per
// visitor (throttle.go), and maxOpenRequests in all, so a flood can't fill the
// table. No visitor's address is kept with a request.

const (
	minNeed         = 10
	maxNeed         = 2000
	maxOpenRequests = 2000
)

// useCaseRequest is one request as the admin sees it. Member: they were signed
// in with that address, so it is theirs; otherwise it is only what was typed.
type useCaseRequest struct {
	ID      string `json:"id"`
	Email   string `json:"email"`
	Need    string `json:"need"`
	State   string `json:"state"` // new or done
	Member  bool   `json:"member"`
	Created int64  `json:"created"`
	Done    int64  `json:"done,omitempty"`
}

// askKeys are what a request counts against, in the last hour.
func (s *Server) askKeys(email, ip string) []limitKey {
	keys := []limitKey{{"ask:e:" + s.emailKey(email), 3}}
	if ip != "" {
		keys = append(keys, limitKey{"ask:i:" + ip, 10})
	}
	return keys
}

// longText accepts several lines: no control characters but line breaks and tabs.
func longText(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' })
}

// handleAskUseCase takes a request. POST /api/v1/use-cases {email, need}
func (s *Server) handleAskUseCase(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email     string `json:"email"`
		Need      string `json:"need"`
		Turnstile string `json:"turnstile"` // the bot check's token, when the platform has one (site.go)
	}
	if !readJSON(w, r, &req) {
		return
	}
	email := normEmail(req.Email)
	need := strings.TrimSpace(strings.ReplaceAll(req.Need, "\r\n", "\n"))
	switch n := utf8.RuneCountInString(need); {
	case !validEmail(email):
		fail(w, 400, "enter a valid email address")
		return
	case n < minNeed:
		fail(w, 400, "say a little more about what you need")
		return
	case n > maxNeed || !longText(need):
		fail(w, 400, "keep it to 2,000 characters of plain text")
		return
	}
	if !s.passedBotCheck(w, r, req.Turnstile, "a use case request", "/") {
		return
	}
	now, keys := time.Now(), s.askKeys(email, s.trustedIP(r))
	if wait := s.waitFor(keys, now); wait > 0 {
		tooMany(w, wait, "too many requests")
		return
	}
	var open int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM use_case_requests WHERE state = 'new'`).Scan(&open); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if open >= maxOpenRequests {
		fail(w, 503, "we can't take more requests right now: try again later")
		return
	}
	var userID string
	if u, ok := s.currentUser(r); ok && normEmail(u.Email) == email {
		userID = u.ID
	}
	id := newID("uc")
	if _, err := s.db.Exec(`INSERT INTO use_case_requests(id, email, need, user_id, created_at) VALUES(?,?,?,?,?)`,
		id, email, need, nullStr(userID), now.UnixMilli()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.failed(keys, now) // counts it
	log.Printf("use cases: request %s from %s", id, maskEmail(email))
	writeJSON(w, 201, map[string]bool{"sent": true})
}

// handleUseCaseRequests: GET /api/v1/admin/use-cases?state=new|done|all, the
// new ones first, then the latest.
func (s *Server) handleUseCaseRequests(w http.ResponseWriter, r *http.Request, _ account) {
	q, args := ``, []any{}
	if st := r.URL.Query().Get("state"); st != "" && st != "all" {
		q, args = ` WHERE state = ?`, append(args, st)
	}
	rows, err := s.db.Query(`SELECT id, email, need, state, user_id IS NOT NULL, created_at, done_at
FROM use_case_requests`+q+` ORDER BY state = 'new' DESC, created_at DESC LIMIT 500`, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []useCaseRequest{}
	for rows.Next() {
		var x useCaseRequest
		if err := rows.Scan(&x.ID, &x.Email, &x.Need, &x.State, &x.Member, &x.Created, &x.Done); err != nil {
			fail(w, 500, err.Error())
			return
		}
		out = append(out, x)
	}
	writeJSON(w, 200, out)
}

// handleSetUseCaseRequest marks a request done, or new again.
// PUT /api/v1/admin/use-cases/{id} {"state": "done"}
func (s *Server) handleSetUseCaseRequest(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		State string `json:"state"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	var at int64
	var by any
	switch req.State {
	case "done":
		at, by = nowMS(), u.ID
	case "new":
	default:
		fail(w, 400, "state is new or done")
		return
	}
	s.changeUseCaseRequest(w, `UPDATE use_case_requests SET state = ?, done_at = ?, done_by = ? WHERE id = ?`, req.State, at, by, r.PathValue("id"))
}

// handleDeleteUseCaseRequest: DELETE /api/v1/admin/use-cases/{id}, for spam,
// or when the asker wants their address gone.
func (s *Server) handleDeleteUseCaseRequest(w http.ResponseWriter, r *http.Request, _ account) {
	s.changeUseCaseRequest(w, `DELETE FROM use_case_requests WHERE id = ?`, r.PathValue("id"))
}

func (s *Server) changeUseCaseRequest(w http.ResponseWriter, q string, args ...any) {
	res, err := s.db.Exec(q, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 404, "no such request")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
