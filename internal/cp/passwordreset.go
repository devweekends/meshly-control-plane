package cp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Resetting a forgotten password (decision 0043), the way Google and GitHub
// do it:
//
//  1. /forgot: a person gives their email (POST /api/v1/password/forgot). The
//     answer is the same whether or not an account has it, and as quick,
//     since the email goes in the background.
//  2. The email has a link, /reset#token=…, and a 6-digit code for when it is
//     read on another device; both work once, for resetTTL. An account that
//     signs in with Google or GitHub only is told so, and may set a password
//     the same way. An address with no account is told that, so a person who
//     signed up with another address knows to try it.
//  3. The code is swapped for a link token (POST …/code); 5 wrong codes end
//     the request. The token stays after the # in the link, so it never
//     reaches a server's log, ours or Cloudflare's.
//  4. /reset shows whose password it sets (POST …/look, which doesn't use it
//     up: mail scanners open links too) and takes the new one (POST …/reset).
//     Every session of the account ends, this browser is signed in, the email
//     counts as confirmed, and a second email says the password changed.
//
// Only hashes of tokens and codes are kept; codes are keyed (HMAC), since a
// 6-digit code's plain hash is quick to reverse. A new request ends the older
// ones, and so does any change of password.

const (
	resetTTL      = 10 * time.Minute
	resetCodeTry  = 5                // wrong codes before a request ends
	resendAfter   = 60 * time.Second // the page's Resend button, and the server's own floor
	resetKeepFor  = 48 * time.Hour   // rows kept for the daily limits
	perEmail15m   = 3                // requests for one address in 15 minutes…
	perEmailDay   = 10               // …and in a day
	perIPHour     = 20               // requests from one visitor's address in an hour
	noAccountHour = 30               // emails to addresses with no account, from everyone, in an hour
	allMailHour   = 300              // reset emails of every kind, from everyone, in an hour
)

func newResetKey(secret string) []byte {
	if secret == "" {
		k := make([]byte, 32)
		rand.Read(k)
		return k
	}
	h := sha256.Sum256([]byte("community-cloud password reset\x00" + secret))
	return h[:]
}

// codeHash keys a code to its request, so a stolen table can't be reversed.
func (s *Server) codeHash(id, code string) string {
	m := hmac.New(sha256.New, s.resetKey)
	m.Write([]byte(id + "\x00" + code))
	return hex.EncodeToString(m.Sum(nil))
}

func sixDigits() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(1_000_000))
	return fmt.Sprintf("%06d", n.Int64())
}

// handleForgot: POST /api/v1/password/forgot {email}. Always 200 for a valid
// address, whatever happened.
func (s *Server) handleForgot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email     string `json:"email"`
		Turnstile string `json:"turnstile"` // the bot check's token, when the platform has one (site.go)
	}
	if !readJSON(w, r, &req) {
		return
	}
	email := normEmail(req.Email)
	if !validEmail(email) {
		fail(w, 400, "enter a valid email address")
		return
	}
	if s.mailer == nil {
		fail(w, 503, "this server can't send email, so a password can't be reset here: ask the platform's admin")
		return
	}
	if !s.passedBotCheck(w, r, req.Turnstile, "a password reset", "/forgot") {
		return
	}
	now, ip, ek := time.Now(), s.trustedIP(r), s.emailKey(email)
	s.db.Exec(`DELETE FROM password_resets WHERE created_at < ?`, now.Add(-resetKeepFor).UnixMilli())
	reply := map[string]any{"sent": true, "resend_after": int(resendAfter.Seconds())}
	if why := s.resetRefused(ek, ip, now); why != "" {
		log.Printf("accounts: password reset for %s not sent: %s", maskEmail(email), why)
		writeJSON(w, 200, reply)
		return
	}
	var userID, name, hash string
	err := s.db.QueryRow(`SELECT id, name, pass_hash FROM users WHERE email = ?`, email).Scan(&userID, &name, &hash)
	kind := "reset"
	switch {
	case err == sql.ErrNoRows:
		kind = "none"
	case err != nil:
		fail(w, 500, err.Error())
		return
	case hash == "":
		kind = "set" // signs in with Google or GitHub only
	}
	if kind == "none" && s.countResets(`kind = 'none' AND created_at > ?`, now.Add(-time.Hour).UnixMilli()) >= noAccountHour {
		log.Printf("accounts: password reset for %s not sent: too many to addresses with no account this hour", maskEmail(email))
		writeJSON(w, 200, reply)
		return
	}
	id, token, code := newID("pr"), "", ""
	tokenHash, codeHash := "", ""
	if kind != "none" {
		token, code = newSecret(), sixDigits()
		tokenHash, codeHash = hashToken(token), s.codeHash(id, code)
	}
	// A new request ends the older ones.
	s.db.Exec(`UPDATE password_resets SET used_at = ? WHERE email_key = ? AND used_at = 0`, now.UnixMilli(), ek)
	if _, err := s.db.Exec(`INSERT INTO password_resets(id, email_key, user_id, ip, kind, token_hash, code_hash, created_at, expires_at)
VALUES(?,?,?,?,?,?,?,?,?)`, id, ek, nullStr(userID), ip, kind, tokenHash, codeHash, now.UnixMilli(), now.Add(resetTTL).UnixMilli()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if userID != "" {
		s.logSecurity(r, secEvent{UserID: userID, Kind: evResetRequested, Method: methodPassword})
	}
	s.sendMail(s.resetMail(id, kind, email, name, token, code, s.signinNames(userID), r, now))
	log.Printf("accounts: password reset (%s) for %s", kind, maskEmail(email))
	writeJSON(w, 200, reply)
}

// resetRefused says why a request may not send an email now, or "".
func (s *Server) resetRefused(ek, ip string, now time.Time) string {
	ago := func(d time.Duration) int64 { return now.Add(-d).UnixMilli() }
	switch {
	case s.countResets(`email_key = ? AND created_at > ?`, ek, ago(resendAfter)) > 0:
		return "asked again within a minute"
	case s.countResets(`email_key = ? AND created_at > ?`, ek, ago(15*time.Minute)) >= perEmail15m:
		return "3 already in 15 minutes"
	case s.countResets(`email_key = ? AND created_at > ?`, ek, ago(24*time.Hour)) >= perEmailDay:
		return "10 already today"
	case ip != "" && s.countResets(`ip = ? AND created_at > ?`, ip, ago(time.Hour)) >= perIPHour:
		return "too many from " + ip + " this hour"
	case s.countResets(`created_at > ?`, ago(time.Hour)) >= allMailHour:
		return "too many from everyone this hour"
	}
	return ""
}

func (s *Server) countResets(where string, args ...any) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM password_resets WHERE `+where, args...).Scan(&n)
	return n
}

// handleResetCode: POST /api/v1/password/code {email, code} swaps the email's
// code for a link token, which /reset then uses as if the link was opened.
func (s *Server) handleResetCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	code := strings.Map(func(c rune) rune {
		if c >= '0' && c <= '9' {
			return c
		}
		if c == ' ' || c == '-' {
			return -1
		}
		return 'x'
	}, req.Code)
	if len(code) != 6 || strings.Contains(code, "x") {
		fail(w, 400, "enter the 6-digit code from the email")
		return
	}
	now, ip, ek := time.Now(), s.trustedIP(r), s.emailKey(req.Email)
	keys := signinKeys("code", ek, ip)
	if wait := s.waitFor(keys, now); wait > 0 {
		tooMany(w, wait, "too many wrong codes")
		return
	}
	const wrong = "that code is wrong or has expired: check the newest email, or send a new one"
	var id, hash string
	var tries int
	err := s.db.QueryRow(`SELECT id, code_hash, tries FROM password_resets
WHERE email_key = ? AND used_at = 0 AND expires_at > ? AND code_hash <> '' ORDER BY created_at DESC LIMIT 1`,
		ek, now.UnixMilli()).Scan(&id, &hash, &tries)
	if err != nil || subtle.ConstantTimeCompare([]byte(hash), []byte(s.codeHash(id, code))) != 1 {
		if err == nil {
			// The fifth wrong code ends the request: a new email is needed.
			s.db.Exec(`UPDATE password_resets SET tries = tries + 1,
  used_at = CASE WHEN tries + 1 >= ? THEN ? ELSE used_at END WHERE id = ?`, resetCodeTry, now.UnixMilli(), id)
		}
		s.failed(keys, now)
		fail(w, 400, wrong)
		return
	}
	// Right: the code is used up, and a fresh link token replaces the emailed one.
	token := newSecret()
	res, err := s.db.Exec(`UPDATE password_resets SET token_hash = ?, code_hash = '' WHERE id = ? AND used_at = 0 AND code_hash = ?`,
		hashToken(token), id, hash)
	if n, _ := res.RowsAffected(); err != nil || n != 1 {
		fail(w, 400, wrong)
		return
	}
	writeJSON(w, 200, map[string]string{"token": token})
}

// resetRow is a link token's request, while it can still be used.
type resetRow struct {
	id, kind, userID, email, name, hash string
	expires                             int64
}

func (s *Server) resetByToken(token string, now time.Time) (resetRow, bool) {
	var x resetRow
	if token == "" {
		return x, false
	}
	err := s.db.QueryRow(`SELECT p.id, p.kind, u.id, u.email, u.name, u.pass_hash, p.expires_at FROM password_resets p
JOIN users u ON u.id = p.user_id WHERE p.token_hash = ? AND p.used_at = 0 AND p.expires_at > ? AND u.suspended_at = 0`,
		hashToken(token), now.UnixMilli()).Scan(&x.id, &x.kind, &x.userID, &x.email, &x.name, &x.hash, &x.expires)
	return x, err == nil
}

const resetGone = "this link has expired or was already used: send a new one"

// handleResetLook: POST /api/v1/password/look {token} says whose password the
// link sets, without using it. A POST, so the token stays out of URLs.
func (s *Server) handleResetLook(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	x, ok := s.resetByToken(req.Token, time.Now())
	if !ok {
		fail(w, 404, resetGone)
		return
	}
	writeJSON(w, 200, map[string]any{"email": x.email, "has_password": x.hash != "", "expires": x.expires})
}

// handleReset: POST /api/v1/password/reset {token, password} sets the password,
// ends every session of the account and signs this browser in.
func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	now := time.Now()
	x, ok := s.resetByToken(req.Token, now)
	if !ok {
		fail(w, 404, resetGone)
		return
	}
	if p := s.newPasswordProblem(r.Context(), req.Password, x.hash); p != "" {
		fail(w, 400, p)
		return
	}
	hash, err := hashPassword(req.Password)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	// Used once: of two requests at the same moment, only one gets here.
	res, err := s.db.Exec(`UPDATE password_resets SET used_at = ? WHERE id = ? AND used_at = 0 AND expires_at > ?`,
		now.UnixMilli(), x.id, now.UnixMilli())
	if n, _ := res.RowsAffected(); err != nil || n != 1 {
		fail(w, 404, resetGone)
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	// Whoever reads this address owns the account from now on: the email is
	// confirmed, and every session made before ends (a reset often means
	// someone else knew the old password).
	tx.Exec(`UPDATE users SET pass_hash = ?, email_verified = TRUE WHERE id = ?`, hash, x.userID)
	tx.Exec(`UPDATE password_resets SET used_at = ? WHERE user_id = ? AND used_at = 0`, now.UnixMilli(), x.userID)
	tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, x.userID)
	s.endEmailChange(tx, x.userID)
	if _, err := s.grantWelcome(tx, x.userID); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.forgive("login:p:" + s.emailKey(x.email))
	s.forgive("login:e:" + s.emailKey(x.email))
	s.sendMail(s.changedMail(x.email, x.name, x.hash == "", true, r, now))
	log.Printf("accounts: %s reset their password; every session ended", maskEmail(x.email))
	s.logSecurity(r, secEvent{UserID: x.userID, Kind: evPasswordReset, Method: methodPassword, Detail: "every session ended"})
	s.logSecurity(r, secEvent{UserID: x.userID, Kind: evSignin, Method: methodPassword, Detail: "after the reset"})
	u, err := s.accountByID(x.userID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.replySession(w, r, u)
}

// --- the emails

// askedFrom: "13 Dec 2026, 14:05 UTC, from Chrome on Windows (203.0.113.7)".
func (s *Server) askedFrom(r *http.Request, now time.Time) string {
	where := "from " + browserOf(r.UserAgent())
	if ip := s.trustedIP(r); ip != "" {
		where += " (" + ip + ")"
	}
	return now.UTC().Format("2 Jan 2006, 15:04 UTC") + ", " + where
}

func (s *Server) site() string {
	if u, err := url.Parse(s.dashboardURL()); err == nil && u.Host != "" {
		return u.Host
	}
	return "Meshly"
}

func greeting(name string) string {
	if name = strings.TrimSpace(name); name != "" {
		return "Hi " + strings.Fields(name)[0] + ","
	}
	return "Hi,"
}

func (s *Server) resetMail(id, kind, email, name, token, code, providers string, r *http.Request, now time.Time) mail {
	base, asked := s.dashboardURL(), s.askedFrom(r, now)
	ignore := "If you didn't ask for this, ignore this email: nothing changes without it."
	var subject string
	var p mailParts
	switch kind {
	case "reset":
		subject = "Reset your Meshly password"
		p = mailParts{Heading: "Reset your password", Lines: []string{greeting(name),
			"Someone asked to reset the password of your Meshly account, " + email + ". If it was you, use the button or the code. Each works once, for the next 10 minutes."},
			Button: "Reset password", Link: base + "/reset#token=" + token, Code: code,
			Small: []string{"Asked on " + asked + ".", ignore + " Your password stays as it is."}}
	case "set":
		subject = "Signing in to Meshly"
		p = mailParts{Heading: "You sign in with " + providers, Lines: []string{greeting(name),
			"Your Meshly account, " + email + ", has no password: it signs in with " + providers + ". On the sign-in page, use “Continue with " + strings.Split(providers, " or ")[0] + "”.",
			"If you'd like a password too (the desktop app needs one), set it with the button or the code. Each works once, for the next 10 minutes."},
			Button: "Set a password", Link: base + "/reset#token=" + token, Code: code,
			Small: []string{"Asked on " + asked + ".", ignore}}
	default:
		subject = "No Meshly account uses this email"
		p = mailParts{Heading: "There's no account with this email", Lines: []string{"Hi,",
			"Someone asked to reset the password of " + email + " on Meshly, but no Meshly account uses this address.",
			"If you have an account, you may have signed up with another email address: try that one on the sign-in page. To make an account with this one, create it here."},
			Button: "Create an account", Link: base + "/signup",
			Small: []string{"Asked on " + asked + ".", "If you didn't ask for this, ignore this email."}}
	}
	p.Site = s.site()
	html, text := p.render()
	return mail{ID: id, To: email, Subject: subject, Text: text, HTML: html, Kind: kind}
}

// changedMail tells a person their password changed (or was set), so a change
// they didn't make doesn't go unseen. reset: it came through a reset, which
// signed out everything.
func (s *Server) changedMail(email, name string, first, reset bool, r *http.Request, now time.Time) mail {
	subject, heading, what := "Your Meshly password was changed", "Your password was changed", "The password of your Meshly account, "+email+", was changed"
	if first {
		subject, heading, what = "A password was added to your Meshly account", "A password was added", "A password was added to your Meshly account, "+email+","
	}
	lines := []string{greeting(name), what + " on " + s.askedFrom(r, now) + "."}
	if reset {
		lines = append(lines, "Every device that was signed in has been signed out: the desktop app and the CLI ask you to log in again. Your machines and apps keep running.")
	}
	lines = append(lines, "If this was you, there's nothing to do. If it wasn't, reset your password now: someone else may have it.")
	p := mailParts{Heading: heading, Lines: lines,
		Button: "Reset password", Link: s.dashboardURL() + "/forgot?email=" + url.QueryEscape(email), Site: s.site()}
	html, text := p.render()
	return mail{ID: newID("pc"), To: email, Subject: subject, Text: text, HTML: html, Kind: "changed"}
}

// browserOf names a browser and system from a User-Agent, as people say them:
// "Chrome on Windows". Good enough for an email; nothing relies on it.
func browserOf(ua string) string {
	has := func(s string) bool { return strings.Contains(ua, s) }
	browser := "a browser"
	switch {
	case has("Edg/"), has("EdgA/"), has("EdgiOS/"):
		browser = "Edge"
	case has("OPR/"):
		browser = "Opera"
	case has("Firefox/"), has("FxiOS/"):
		browser = "Firefox"
	case has("Chrome/"), has("CriOS/"):
		browser = "Chrome"
	case has("Safari/") && has("Version/"):
		browser = "Safari"
	case has("Go-http-client"), has("curl/"), strings.HasPrefix(ua, "meshly"):
		browser = "a program"
	}
	system := ""
	switch {
	case has("iPhone"), has("iPad"):
		system = "iOS"
	case has("Android"):
		system = "Android"
	case has("Windows"):
		system = "Windows"
	case has("Mac OS X"), has("Macintosh"):
		system = "macOS"
	case has("CrOS"):
		system = "ChromeOS"
	case has("Linux"):
		system = "Linux"
	}
	if system == "" {
		return browser
	}
	return browser + " on " + system
}
