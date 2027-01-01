package cp

import (
	"database/sql"
	"log"
	"net/http"
	"time"
)

// Confirming an email address (decision 0078), for two things: the welcome
// credits of an account made with a password, and an account's new address.
// Both go by a link that works once, for emailLinkTTL. Its token stays after
// the # so that it reaches no server's log, and opening the page changes
// nothing until its button is pressed: mail scanners open links too.
//
// A confirmed link doesn't set users.email_verified, which lets a Google or
// GitHub account with the same email join by itself (signin.go). Someone can
// sign up with another person's address and a password of their own; if that
// person presses the button by mistake, their later Google sign-in must still
// not land them in an account whose password someone else knows.

const (
	emailLinkTTL  = 24 * time.Hour
	emailConfirm  = "confirm"
	emailChange   = "change"
	emailLinkGone = "this link has expired or was already used: send a new one from your Account page"
)

// queryer is a database or a transaction.
type queryer interface {
	Exec(q string, args ...any) (sql.Result, error)
	QueryRow(q string, args ...any) *sql.Row
}

// grantWelcome gives an account the welcome credits it is waiting for, once.
// An address that had an account before, now deleted, doesn't get them again.
func (s *Server) grantWelcome(q queryer, userID string) (bool, error) {
	var email string
	switch err := q.QueryRow(`UPDATE users SET welcome_held = FALSE WHERE id = ? AND welcome_held RETURNING email`, userID).Scan(&email); {
	case err == sql.ErrNoRows:
		return false, nil
	case err != nil:
		return false, err
	}
	var before bool
	if err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM deleted_accounts WHERE email_key = ?)`, s.emailKey(email)).Scan(&before); err != nil || before {
		return false, err
	}
	_, err := q.Exec(`INSERT INTO credit_ledger(user_id, delta_mc, reason, kind, at) VALUES(?,?,'welcome credits','welcome',?)`, userID, welcomeMC, nowMS())
	return err == nil, err
}

// sendEmailLink makes a link for an address and sends it there, ending the
// account's older ones of its kind. It says why it didn't, or "".
func (s *Server) sendEmailLink(r *http.Request, u account, kind, email string) string {
	now := time.Now()
	ago := func(d time.Duration) int64 { return now.Add(-d).UnixMilli() }
	count := func(where string, args ...any) (n int) {
		s.db.QueryRow(`SELECT COUNT(*) FROM email_links WHERE `+where, args...).Scan(&n)
		return n
	}
	s.db.Exec(`DELETE FROM email_links WHERE created_at < ?`, ago(resetKeepFor))
	switch {
	case s.mailer == nil:
		return "this server can't send email: ask the platform's admin"
	case count(`user_id = ? AND created_at > ?`, u.ID, ago(resendAfter)) > 0:
		return "an email was sent less than a minute ago: wait a moment, and look in your spam folder too"
	case count(`user_id = ? AND created_at > ?`, u.ID, ago(24*time.Hour)) >= perEmailDay,
		count(`email = ? AND created_at > ?`, email, ago(24*time.Hour)) >= perEmailDay:
		return "too many emails today: try again tomorrow"
	case count(`created_at > ?`, ago(time.Hour)) >= allMailHour:
		log.Printf("accounts: a link to confirm %s not sent: too many from everyone this hour", maskEmail(email))
		return "too many emails are being sent right now: try again in an hour"
	}
	token := newSecret()
	s.db.Exec(`UPDATE email_links SET used_at = ? WHERE user_id = ? AND kind = ? AND used_at = 0`, now.UnixMilli(), u.ID, kind)
	if _, err := s.db.Exec(`INSERT INTO email_links(token_hash, user_id, kind, email, created_at, expires_at) VALUES(?,?,?,?,?,?)`,
		hashToken(token), u.ID, kind, email, now.UnixMilli(), now.Add(emailLinkTTL).UnixMilli()); err != nil {
		log.Printf("accounts: a link to confirm %s: %v", maskEmail(email), err)
		return "the email couldn't be sent: try again"
	}
	p := mailParts{Heading: "Confirm your email", Button: "Confirm email", Link: s.dashboardURL() + "/confirm#token=" + token, Site: s.site(),
		Small: []string{"Asked on " + s.askedFrom(r, now) + ". The link works once, for the next 24 hours."}}
	subject := "Confirm your email for Meshly"
	if kind == emailChange {
		subject, p.Heading = "Confirm your new email for Meshly", "Confirm your new email"
		p.Lines = []string{greeting(u.Name), "Someone asked to change the email of a Meshly account to " + email + ". If it was you, confirm it with the button: you then sign in with this address."}
	} else {
		p.Lines = []string{greeting(u.Name), "Thanks for signing up. Confirm that " + email + " is yours, and your " + creditWords(welcomeMC) + " free credits are added at once."}
	}
	p.Small = append(p.Small, "If this wasn't you, don't press the button: ignore this email, and nothing changes.")
	html, text := p.render()
	s.sendMail(mail{ID: newID("ec"), To: email, Subject: subject, Text: text, HTML: html, Kind: "email-" + kind})
	return ""
}

// handleResendConfirm: POST /api/v1/me/email/confirm sends the link for the
// welcome credits again.
func (s *Server) handleResendConfirm(w http.ResponseWriter, r *http.Request, u account) {
	if !u.CreditsHeld {
		fail(w, 409, "there's nothing to confirm")
		return
	}
	if why := s.sendEmailLink(r, u, emailConfirm, u.Email); why != "" {
		fail(w, 429, why)
		return
	}
	writeJSON(w, 200, map[string]string{"sent": u.Email})
}

// handleChangeEmail: PUT /api/v1/me/email {email, password} sends a link to
// the new address; nothing changes until it is pressed. The address in use is
// told at once, while its owner can still stop it.
func (s *Server) handleChangeEmail(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	email := normEmail(req.Email)
	var hash string
	var taken bool
	s.db.QueryRow(`SELECT pass_hash, EXISTS (SELECT 1 FROM users WHERE email = ?) FROM users WHERE id = ?`, email, u.ID).Scan(&hash, &taken)
	switch {
	case !validEmail(email):
		fail(w, 400, "enter a valid email address")
		return
	case email == u.Email:
		fail(w, 400, "that is your email address already")
		return
	case hash == "":
		fail(w, 409, "set a password first, under Sign-in methods: it proves that this is you")
		return
	case !s.provedPassword(w, r, u, hash, req.Password, "changing the email"):
		return
	case taken:
		fail(w, 409, "another account uses this email address")
		return
	}
	if why := s.sendEmailLink(r, u, emailChange, email); why != "" {
		fail(w, 429, why)
		return
	}
	s.logSecurity(r, secEvent{UserID: u.ID, Kind: evEmailAsked})
	s.sendMail(s.emailNotice(u.Email, u.Name, "Your Meshly email is about to change", "Your email is about to change",
		"Someone asked on "+s.askedFrom(r, time.Now())+" to change the email of your Meshly account, "+u.Email+", to "+maskEmail(email)+". It changes once the new address is confirmed.",
		"If this was you, there's nothing to do here. If it wasn't, reset your password now: that stops the change and signs out every device."))
	writeJSON(w, 200, s.signinsOf(u.ID))
}

// handleCancelEmail: DELETE /api/v1/me/email forgets a change under way.
func (s *Server) handleCancelEmail(w http.ResponseWriter, r *http.Request, u account) {
	s.endEmailChange(s.db, u.ID)
	writeJSON(w, 200, s.signinsOf(u.ID))
}

// endEmailChange stops a change of email under way: asked by its owner, or
// because the password changed, which may be someone taking their account back.
func (s *Server) endEmailChange(q queryer, userID string) {
	q.Exec(`UPDATE email_links SET used_at = ? WHERE user_id = ? AND kind = ? AND used_at = 0`, nowMS(), userID, emailChange)
}

func (s *Server) emailNotice(to, name, subject, heading string, lines ...string) mail {
	p := mailParts{Heading: heading, Lines: append([]string{greeting(name)}, lines...),
		Button: "Reset password", Link: s.dashboardURL() + "/forgot", Site: s.site()}
	html, text := p.render()
	return mail{ID: newID("en"), To: to, Subject: subject, Text: text, HTML: html, Kind: "email-notice"}
}

// emailLink is a link that can still be used.
type emailLink struct {
	hash, userID, kind, email, was, name string
}

func (s *Server) emailLinkOf(token string) (emailLink, bool) {
	l := emailLink{hash: hashToken(token)}
	err := s.db.QueryRow(`SELECT l.user_id, l.kind, l.email, u.email, u.name FROM email_links l JOIN users u ON u.id = l.user_id
WHERE l.token_hash = ? AND l.used_at = 0 AND l.expires_at > ? AND u.suspended_at = 0`, l.hash, nowMS()).
		Scan(&l.userID, &l.kind, &l.email, &l.was, &l.name)
	return l, token != "" && err == nil && (l.kind == emailChange || l.email == l.was)
}

// handleEmailLook: POST /api/v1/email/look {token} says what the link does,
// without doing it.
func (s *Server) handleEmailLook(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	l, ok := s.emailLinkOf(req.Token)
	if !ok {
		fail(w, 404, emailLinkGone)
		return
	}
	writeJSON(w, 200, map[string]any{"email": l.email, "change": l.kind == emailChange})
}

// handleEmailConfirm: POST /api/v1/email/confirm {token}. It signs nobody in:
// the link may be opened on another device.
func (s *Server) handleEmailConfirm(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	l, ok := s.emailLinkOf(req.Token)
	if !ok {
		fail(w, 404, emailLinkGone)
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	// Used once: of two requests at the same moment, only one gets further.
	res, err := tx.Exec(`UPDATE email_links SET used_at = ? WHERE token_hash = ? AND used_at = 0`, nowMS(), l.hash)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		fail(w, 404, emailLinkGone)
		return
	}
	if l.kind == emailChange {
		// Not verified in signin.go's sense (see the top of this file), even
		// if the old address was. Resets under way went to the old address.
		if _, err := tx.Exec(`UPDATE users SET email = ?, email_verified = FALSE WHERE id = ?`, l.email, l.userID); err != nil {
			if isUnique(err) {
				fail(w, 409, "another account uses this email address")
				return
			}
			fail(w, 500, err.Error())
			return
		}
		tx.Exec(`UPDATE password_resets SET used_at = ? WHERE user_id = ? AND used_at = 0`, nowMS(), l.userID)
		tx.Exec(`UPDATE email_links SET used_at = ? WHERE user_id = ? AND used_at = 0`, nowMS(), l.userID)
	}
	granted, err := s.grantWelcome(tx, l.userID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if granted {
		s.kickBilling()
	}
	kind := evEmailConfirmed
	if l.kind == emailChange {
		kind = evEmailChanged
		s.sendMail(s.emailNotice(l.was, l.name, "Your Meshly email was changed", "Your email was changed",
			"The email of your Meshly account was changed from "+l.was+" to "+maskEmail(l.email)+" on "+s.askedFrom(r, time.Now())+". You sign in with the new address from now on.",
			"If this wasn't you, reply to this email or write to Meshly's support: this address can't reset the password any more."))
	}
	s.logSecurity(r, secEvent{UserID: l.userID, Kind: kind})
	log.Printf("accounts: %s confirmed (%s)", maskEmail(l.email), l.kind)
	writeJSON(w, 200, map[string]any{"email": l.email, "change": l.kind == emailChange, "credits_added": granted})
}
