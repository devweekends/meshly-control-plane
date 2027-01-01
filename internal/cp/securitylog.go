package cp

import (
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The security log (decision 0055): who signed up, signed in, failed to, and
// changed how their account is protected, with the address and the browser or
// app each came from. Only platform admins read it, to look into abuse and
// taken-over accounts; rows go after a year.

const (
	securityLogKeep = 365 * 24 * time.Hour
	// securityPruneEvery: how often writing a row also deletes the expired ones.
	securityPruneEvery = time.Hour
	maxUserAgent       = 300
)

// What happened. A row's method says how: password, google, github, desktop
// (the desktop app's browser sign-in) or cli (the CLI's device sign-in).
const (
	evSignup          = "signup"
	evSignin          = "signin"
	evSigninFailed    = "signin_failed"
	evPasswordSet     = "password_set"     // a first password, for an account made with Google or GitHub
	evPasswordChanged = "password_changed" // from Account, with the current one
	evResetRequested  = "password_reset_requested"
	evPasswordReset   = "password_reset" // with the emailed link or code
	evMethodAdded     = "signin_method_added"
	evMethodRemoved   = "signin_method_removed"
	evAdminGranted    = "admin_granted"
	evAdminRevoked    = "admin_revoked"
	evRoleChanged     = "role_changed"
	evEmailConfirmed  = "email_confirmed"
	evEmailAsked      = "email_change_asked"
	evEmailChanged    = "email_changed"
	evSessionsEnded   = "sessions_ended" // from Account > Devices
	evSuspended       = "suspended"
	evRestored        = "restored"
	evDeleted         = "account_deleted" // the only row left of a deleted account; it names nobody
)

const methodPassword = "password"

// secEvent is one row. UserID is empty for a failed sign-in to an email with
// no account; EmailKey (emailKey) stands for that address instead, so the log
// holds no address that has no account. IP and Client default to the request's.
type secEvent struct {
	UserID, EmailKey, Kind, Method, Client, Detail, IP string
}

// logSecurity writes one row of the security log. It never fails the request
// it is part of: a row it can't write is reported in the server's own log.
func (s *Server) logSecurity(r *http.Request, e secEvent) {
	ip, ua := e.IP, ""
	if r != nil {
		if ip == "" {
			ip = s.trustedIP(r)
		}
		ua = r.UserAgent()
		if e.Client == "" {
			e.Client = clientOf(r)
		}
	}
	now := time.Now()
	if _, err := s.db.Exec(`INSERT INTO security_events(at, user_id, email_key, kind, method, client, ip, user_agent, detail)
VALUES(?,?,?,?,?,?,?,?,?)`, now.UnixMilli(), e.UserID, e.EmailKey, e.Kind, e.Method, e.Client, ip, clip(ua, maxUserAgent), e.Detail); err != nil {
		log.Printf("security log: %s for %q not written: %v", e.Kind, e.UserID, err)
	}
	if last := s.securityPruned.Load(); now.UnixMilli()-last >= securityPruneEvery.Milliseconds() &&
		s.securityPruned.CompareAndSwap(last, now.UnixMilli()) {
		s.pruneSecurityLog(now)
	}
}

// pruneSecurityLog deletes the rows older than a year.
func (s *Server) pruneSecurityLog(now time.Time) {
	if _, err := s.db.Exec(`DELETE FROM security_events WHERE at < ?`, now.Add(-securityLogKeep).UnixMilli()); err != nil {
		log.Printf("security log: deleting old rows: %v", err)
	}
}

// clip cuts s to at most n bytes without splitting a character.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// secRow is one row as a platform admin sees it.
type secRow struct {
	At        int64  `json:"at"`
	UserID    string `json:"user_id,omitempty"`
	Email     string `json:"email,omitempty"`
	Kind      string `json:"kind"`
	Method    string `json:"method,omitempty"`
	Client    string `json:"client,omitempty"`
	IP        string `json:"ip,omitempty"`
	UserAgent string `json:"user_agent,omitempty"`
	Browser   string `json:"browser,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// handleSecurityLog (platform admins): the newest rows first, for one person
// (?user=), one address (?ip=) or everyone, up to ?limit= (200 by default, 1000
// at most), older than ?before= (ms) for the next page.
func (s *Server) handleSecurityLog(w http.ResponseWriter, r *http.Request, _ account) {
	q := r.URL.Query()
	where, args := []string{"TRUE"}, []any{}
	if v := q.Get("user"); v != "" {
		where, args = append(where, "e.user_id = ?"), append(args, v)
	}
	if v := strings.TrimSpace(q.Get("ip")); v != "" {
		where, args = append(where, "e.ip = ?"), append(args, v)
	}
	if v, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && v > 0 {
		where, args = append(where, "e.at < ?"), append(args, v)
	}
	limit := 200
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
		limit = min(v, 1000)
	}
	rows, err := s.db.Query(`SELECT e.at, e.user_id, COALESCE(u.email, ''), e.kind, e.method, e.client, e.ip, e.user_agent, e.detail
FROM security_events e LEFT JOIN users u ON u.id = e.user_id
WHERE `+strings.Join(where, " AND ")+` ORDER BY e.at DESC, e.id DESC LIMIT `+strconv.Itoa(limit), args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []secRow{}
	for rows.Next() {
		var v secRow
		if err := rows.Scan(&v.At, &v.UserID, &v.Email, &v.Kind, &v.Method, &v.Client, &v.IP, &v.UserAgent, &v.Detail); err != nil {
			fail(w, 500, err.Error())
			return
		}
		if v.UserAgent != "" {
			v.Browser = browserOf(v.UserAgent)
		}
		out = append(out, v)
	}
	writeJSON(w, 200, out)
}

// whereFrom is each person's sign-up address and their latest sign-in, for
// the admin People page.
type whereFrom struct {
	SignupIP   string `json:"signup_ip,omitempty"`
	LastIP     string `json:"last_ip,omitempty"`
	LastSignin int64  `json:"last_signin,omitempty"`
}

func (s *Server) whereFromAll() map[string]whereFrom {
	out := map[string]whereFrom{}
	rows, err := s.db.Query(`SELECT DISTINCT ON (user_id, kind) user_id, kind, ip, at FROM security_events
WHERE user_id <> '' AND kind IN ('signup', 'signin') ORDER BY user_id, kind, at DESC`)
	if err != nil {
		log.Printf("security log: reading where people came from: %v", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, kind, ip string
		var at int64
		if rows.Scan(&id, &kind, &ip, &at) != nil {
			continue
		}
		v := out[id]
		if kind == evSignup {
			v.SignupIP = ip
		} else {
			v.LastIP, v.LastSignin = ip, at
		}
		out[id] = v
	}
	return out
}

// by names who made a change to someone else's account: ", by admin@example.com".
func by(actor account, target string) string {
	if actor.ID == target {
		return ""
	}
	return ", by " + actor.Email
}
