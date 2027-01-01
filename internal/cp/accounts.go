package cp

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Accounts: everyone who uses the platform. A person signs up into the
// community cloud, as a provider (shares machines) or a consumer (runs apps):
// the role picks their landing page, and anyone may do both. Or they create
// an organization and become its admin, or open one of an organization's
// invite links and become a server maintainer or a member (see orgs.go). An
// account belongs to one cloud.
//
// The platform admin (is_admin) runs everything; the first person to sign up
// is it. People sign in with a password, kept only as a salted PBKDF2-SHA256
// hash, or with Google or GitHub (signin.go); an account made with Google or
// GitHub has no password until its owner sets one under Account, which the
// desktop app and the CLI need. Logging in creates a random session token: the web app
// keeps it in an HttpOnly cookie, the desktop app and the CLI in their settings
// files (sent as a Bearer token), and the database keeps only its hash.

const (
	// The web app's session cookie. Over HTTPS it is __Host-meshly_session: a
	// browser keeps a cookie with that prefix only if it is Secure, for the
	// path / and for this host alone, so an app on a sibling name (they share
	// the parent domain) can't plant one that signs a visitor's dashboard in
	// to the app owner's account. Over plain HTTP (local development) browsers
	// refuse the prefix, so it keeps the old name.
	sessionCookie       = "meshly_session"
	secureSessionCookie = "__Host-meshly_session"
	sessionTTL          = 30 * 24 * time.Hour
	passwordIters       = 600_000 // OWASP's figure for PBKDF2-HMAC-SHA256
	// clientHeader marks requests from the desktop app ("desktop") or the CLI
	// ("cli"): log-in answers them with the session token, since they have no
	// cookie jar to keep it in.
	clientHeader = "X-Meshly-Client"
)

// Roles in the community cloud, and in an organization.
const (
	roleProvider = "provider"
	roleConsumer = "consumer"

	orgAdmin      = "admin"      // runs the organization: every server, person and app; may bring servers too
	orgMaintainer = "maintainer" // brings their own servers (a lab's, say) with their own key, and deploys
	orgMember     = "member"     // a consumer: deploys apps on the organization's servers
)

type account struct {
	ID      string `json:"id"`
	Email   string `json:"email"`
	Name    string `json:"name"`
	Role    string `json:"role"`
	OrgID   string `json:"org_id,omitempty"`
	OrgName string `json:"org_name,omitempty"`
	OrgRole string `json:"org_role,omitempty"` // admin, maintainer or member, in an organization
	IsAdmin bool   `json:"is_admin"`
	// CreditsHeld: the welcome credits wait for the email to be confirmed
	// (emailconfirm.go).
	CreditsHeld bool `json:"credits_held,omitempty"`
	// Suspended is since when a platform admin has the account suspended, and
	// why (suspend.go).
	Suspended    int64  `json:"suspended_at,omitempty"`
	SuspendedWhy string `json:"suspended_why,omitempty"`
}

// runsOrg: an organization's admin.
func (u account) runsOrg() bool { return u.OrgID != "" && u.OrgRole == orgAdmin }

// bringsServers: someone in an organization whose servers join it with their
// own server key, its admin or a server maintainer.
func (u account) bringsServers() bool {
	return u.OrgID != "" && (u.OrgRole == orgAdmin || u.OrgRole == orgMaintainer)
}

// manages says whether u may see and change everything in a cloud: the
// platform admin anywhere, an organization's admin in their organization.
func (u account) manages(orgID string) bool {
	return u.IsAdmin || (orgID != "" && orgID == u.OrgID && u.OrgRole == orgAdmin)
}

const accountCols = `u.id, u.email, u.name, u.role, COALESCE(u.org_id, ''), COALESCE(o.name, ''), u.org_role, u.is_admin,
  u.welcome_held, u.suspended_at, u.suspended_why`

func scanAccount(sc interface{ Scan(...any) error }, extra ...any) (account, error) {
	var u account
	err := sc.Scan(append([]any{&u.ID, &u.Email, &u.Name, &u.Role, &u.OrgID, &u.OrgName, &u.OrgRole, &u.IsAdmin,
		&u.CreditsHeld, &u.Suspended, &u.SuspendedWhy}, extra...)...)
	return u, err
}

func (s *Server) accountByID(id string) (account, error) {
	return scanAccount(s.db.QueryRow(`SELECT `+accountCols+` FROM users u LEFT JOIN orgs o ON o.id = u.org_id WHERE u.id = ?`, id))
}

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

func normEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func validEmail(e string) bool { return len(e) <= 254 && emailRe.MatchString(e) }

// plainText accepts one short line, such as a person's name: no control characters.
func plainText(s string, max int) bool {
	if s == "" || utf8.RuneCountInString(s) > max {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, pw, salt, passwordIters, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", passwordIters, hex.EncodeToString(salt), hex.EncodeToString(key)), nil
}

func passwordMatches(stored, pw string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iters, err1 := strconv.Atoi(parts[1])
	salt, err2 := hex.DecodeString(parts[2])
	want, err3 := hex.DecodeString(parts[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iters, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

type credentials struct {
	Email    string `json:"email"`
	Name     string `json:"name"`
	Password string `json:"password"`
	// Sign-up only: the cloud, and in the community cloud provider or consumer.
	Role string `json:"role"`
	Org  struct {
		Mode   string `json:"mode"`   // community (default), create, invite
		Name   string `json:"name"`   // create: the organization's name
		Invite string `json:"invite"` // invite: the code from an invite link
	} `json:"org"`
	// Turnstile: sign-up only, the bot check's token when the platform has one (site.go).
	Turnstile string `json:"turnstile"`
}

// sessionReply is what sign-up and log-in answer: the person, and for the
// desktop app the session token.
type sessionReply struct {
	User  account `json:"user"`
	Token string  `json:"token,omitempty"`
}

// handleSignup makes an account with a password, or, with no password and a
// pending sign-in (signin.go), with the Google or GitHub account that vouched
// for its email.
func (s *Server) handleSignup(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !readJSON(w, r, &c) {
		return
	}
	pending, viaProvider := s.pendingOf(r)
	viaProvider = viaProvider && c.Password == ""
	if viaProvider {
		c.Email = pending.Email
		if strings.TrimSpace(c.Name) == "" {
			c.Name = pending.Name
		}
	}
	c.Email, c.Name = normEmail(c.Email), strings.TrimSpace(c.Name)
	switch {
	case !validEmail(c.Email):
		fail(w, 400, "enter a valid email address")
		return
	case !plainText(c.Name, 60):
		fail(w, 400, "enter your name (up to 60 characters)")
		return
	case !viaProvider && s.newPasswordProblem(r.Context(), c.Password, "") != "":
		fail(w, 400, s.newPasswordProblem(r.Context(), c.Password, ""))
		return
	case viaProvider && s.signinOwner(pending.Provider, pending.Subject) != "":
		fail(w, 409, "this account already signs in to Meshly: log in instead")
		return
	}
	if c.Role == "" {
		c.Role = roleConsumer
	}
	if c.Role != roleProvider && c.Role != roleConsumer {
		fail(w, 400, "role must be provider or consumer")
		return
	}
	// A place in this hour's sign-ups from this address (throttle.go), given
	// back if no account comes of it.
	release, wait := s.takeSignup(r)
	if wait > 0 {
		tooMany(w, wait, "too many accounts were made from your network in the last hour")
		return
	}
	made := false
	defer func() {
		if !made {
			release()
		}
	}()
	if !s.passedBotCheck(w, r, c.Turnstile, "a sign-up", "/signup") {
		return
	}
	// In an organization everyone deploys (its servers join with their
	// people's keys), so the role is consumer; credits are for the community
	// cloud only. The invite link says whether they bring servers.
	var orgID, orgRole string
	switch c.Org.Mode {
	case "", "community":
	case "invite":
		inv, err := s.inviteOf(c.Org.Invite)
		if err != nil {
			fail(w, 400, "this invite link is not valid any more: ask your organization's admin for a new one")
			return
		}
		orgID, orgRole, c.Role = inv.OrgID, inv.OrgRole, roleConsumer
	case "create":
		id, err := s.createOrg(c.Org.Name)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		orgID, orgRole, c.Role = id, orgAdmin, roleConsumer
	default:
		fail(w, 400, "org.mode must be community, create or invite")
		return
	}
	hash := "" // an account made with Google or GitHub has no password until its owner sets one
	if !viaProvider {
		var err error
		if hash, err = hashPassword(c.Password); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	// The first person to sign up runs this platform: they become its admin.
	id, now := newID("u"), nowMS()
	if _, err := s.db.Exec(`INSERT INTO users(id, email, name, pass_hash, role, org_id, org_role, created_at, email_verified, welcome_held, is_admin)
VALUES(?,?,?,?,?,?,?,?,?,?, NOT EXISTS (SELECT 1 FROM users))`, id, c.Email, c.Name, hash, c.Role, nullStr(orgID), orgRole, now, viaProvider, orgID == ""); err != nil {
		if isUnique(err) {
			fail(w, 409, "an account with this email already exists: log in instead")
			return
		}
		fail(w, 500, err.Error())
		return
	}
	made = true
	method, joined := methodPassword, ""
	if viaProvider {
		s.addSignin(id, pending.identity())
		dropCookie(w, r, pendingCookie, securePendingCookie)
		method = pending.Provider
	}
	switch c.Org.Mode {
	case "invite":
		joined = "joined an organization with an invite link"
	case "create":
		joined = "made an organization"
	}
	s.logSecurity(r, secEvent{UserID: id, Kind: evSignup, Method: method, Detail: joined})
	// The welcome credits: at once when Google or GitHub vouched for the
	// email, or when this server can't send one to confirm it; otherwise once
	// the emailed link is used (emailconfirm.go).
	if viaProvider || s.mailer == nil {
		if _, err := s.grantWelcome(s.db, id); err != nil {
			log.Printf("accounts: welcome credits for %s: %v", id, err)
		}
	}
	u, err := s.accountByID(id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("accounts: %s signed up as %s%s in %q (platform admin: %v)", u.Email, u.Role, u.OrgRole, u.OrgName, u.IsAdmin)
	if u.CreditsHeld {
		s.sendEmailLink(r, u, emailConfirm, u.Email)
	}
	s.replySession(w, r, u)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !readJSON(w, r, &c) {
		return
	}
	// Guessing limits (throttle.go): checked before the password, so a try
	// that must wait learns nothing; a wrong password and an unknown email
	// count the same.
	now := time.Now()
	keys := signinKeys("login", s.emailKey(c.Email), s.trustedIP(r))
	if wait := s.waitFor(keys, now); wait > 0 {
		tooMany(w, wait, "too many wrong passwords: reset your password, or wait")
		return
	}
	var hash string
	u, err := scanAccount(s.db.QueryRow(`SELECT `+accountCols+`, u.pass_hash FROM users u LEFT JOIN orgs o ON o.id = u.org_id
WHERE u.email = ?`, normEmail(c.Email)), &hash)
	if err == nil && hash == "" {
		// Made with Google or GitHub, and no password set yet.
		s.logSecurity(r, secEvent{UserID: u.ID, Kind: evSigninFailed, Method: methodPassword, Detail: "no password set"})
		if clientOf(r) == "web" {
			fail(w, 401, "this account signs in with "+s.signinNames(u.ID)+": use that button")
		} else {
			fail(w, 401, "this account has no password yet: set one on the website, under Account, then log in here")
		}
		return
	}
	if err != nil || !passwordMatches(hash, c.Password) {
		s.failed(keys, now)
		if err == nil {
			s.logSecurity(r, secEvent{UserID: u.ID, Kind: evSigninFailed, Method: methodPassword, Detail: "wrong password"})
		} else {
			s.logSecurity(r, secEvent{EmailKey: s.emailKey(c.Email), Kind: evSigninFailed, Method: methodPassword, Detail: "no account with this email"})
		}
		fail(w, 401, "wrong email or password")
		return
	}
	s.forgive(keys[0].key) // this address's own failures; the others' stay
	if u.Suspended > 0 {
		s.logSecurity(r, secEvent{UserID: u.ID, Kind: evSigninFailed, Method: methodPassword, Detail: "suspended"})
		fail(w, 403, s.suspendedMsg(u))
		return
	}
	// The password step of a Google or GitHub sign-in (signin.go): with the
	// account's password given, the provider that vouched for its email joins it.
	if p, ok := s.pendingOf(r); ok && p.Email == u.Email {
		if s.addSignin(u.ID, p.identity()) {
			log.Printf("accounts: %s can sign in with %s (%s)", u.Email, p.Provider, p.Label)
			s.logSecurity(r, secEvent{UserID: u.ID, Kind: evMethodAdded, Method: p.Provider, Detail: p.Label})
		}
		dropCookie(w, r, pendingCookie, securePendingCookie)
	}
	s.logSecurity(r, secEvent{UserID: u.ID, Kind: evSignin, Method: methodPassword})
	s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, nowMS())
	s.replySession(w, r, u)
}

// signinNames names the providers an account signs in with, such as "Google".
func (s *Server) signinNames(userID string) string {
	var names []string
	for _, p := range s.signinsOf(userID).Providers {
		if p.Linked {
			names = append(names, map[string]string{providerGoogle: "Google", providerGitHub: "GitHub"}[p.Provider])
		}
	}
	if len(names) == 0 {
		return "Google or GitHub"
	}
	return strings.Join(names, " or ")
}

// replySession starts a session: a cookie for the web app, the token itself
// for the desktop app.
func (s *Server) replySession(w http.ResponseWriter, r *http.Request, u account) {
	client := clientOf(r)
	token := s.newSession(r, u.ID, client)
	reply := sessionReply{User: u}
	if client != "web" {
		reply.Token = token
	} else {
		http.SetCookie(w, cookie(r, token, int(sessionTTL.Seconds())))
		expireOldCookie(w, r)
	}
	writeJSON(w, 200, reply)
}

// clientOf is web, desktop or cli.
func clientOf(r *http.Request) string {
	switch c := r.Header.Get(clientHeader); c {
	case "desktop", "cli":
		return c
	}
	return "web"
}

// handleSetRole switches a person between provider and consumer (their
// landing page); a platform admin may also change anyone's role and admin flag.
func (s *Server) handleSetRole(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
		Admin  *bool  `json:"admin"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	target := u.ID
	if req.UserID != "" && req.UserID != u.ID {
		if !u.IsAdmin {
			fail(w, 403, "only an admin can change someone else")
			return
		}
		target = req.UserID
	}
	if req.Role != "" {
		if req.Role != roleProvider && req.Role != roleConsumer {
			fail(w, 400, "role must be provider or consumer")
			return
		}
		var was string
		s.db.QueryRow(`SELECT role FROM users WHERE id = ?`, target).Scan(&was)
		if res, err := s.db.Exec(`UPDATE users SET role = ? WHERE id = ? AND role <> ?`, req.Role, target, req.Role); err == nil {
			if n, _ := res.RowsAffected(); n == 1 {
				s.logSecurity(r, secEvent{UserID: target, Kind: evRoleChanged, Detail: was + " to " + req.Role + by(u, target)})
			}
		}
	}
	if req.Admin != nil {
		if !u.IsAdmin {
			fail(w, 403, "only an admin can make admins")
			return
		}
		if res, err := s.db.Exec(`UPDATE users SET is_admin = ? WHERE id = ? AND is_admin <> ?`, *req.Admin, target, *req.Admin); err == nil {
			if n, _ := res.RowsAffected(); n == 1 {
				kind := evAdminRevoked
				if *req.Admin {
					kind = evAdminGranted
				}
				s.logSecurity(r, secEvent{UserID: target, Kind: kind, Detail: strings.TrimPrefix(by(u, target), ", ")})
			}
		}
	}
	v, err := s.accountByID(target)
	if err != nil {
		fail(w, 404, "no such person")
		return
	}
	writeJSON(w, 200, v)
}

// handleUsers lists people in the scope, with their credits (admins).
func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request, u account) {
	cond, args := s.scopeOf(r, u).cond("u.org_id")
	rows, err := s.db.Query(`SELECT `+accountCols+`, u.created_at FROM users u LEFT JOIN orgs o ON o.id = u.org_id
WHERE `+cond+` ORDER BY u.created_at`, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	type userView struct {
		account
		Created int64   `json:"created"`
		Credits credits `json:"credits"`
		whereFrom
	}
	out := []userView{}
	for rows.Next() {
		var v userView
		var err error
		if v.account, err = scanAccount(rows, &v.Created); err == nil {
			out = append(out, v)
		}
	}
	rows.Close()
	where := s.whereFromAll()
	for i := range out {
		out[i].Credits = s.creditsOf(out[i].ID)
		out[i].whereFrom = where[out[i].ID]
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if t := sessionToken(r); t != "" {
		s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(t))
	}
	http.SetCookie(w, cookie(r, "", -1))
	expireOldCookie(w, r)
	writeJSON(w, 200, map[string]string{"logged_out": "ok"})
}

// handleMakeAdmin (CLI, admin token) lets a person see every laptop and app.
func (s *Server) handleMakeAdmin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
		Admin *bool  `json:"admin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad body")
		return
	}
	admin := req.Admin == nil || *req.Admin
	var target string
	if err := s.db.QueryRow(`UPDATE users SET is_admin = ? WHERE email = ? RETURNING id`, admin, normEmail(req.Email)).Scan(&target); err == sql.ErrNoRows {
		fail(w, 404, "no account with that email: they sign up first")
		return
	} else if err != nil {
		fail(w, 500, err.Error())
		return
	}
	kind := evAdminRevoked
	if admin {
		kind = evAdminGranted
	}
	s.logSecurity(r, secEvent{UserID: target, Kind: kind, Client: "cli", Detail: "by the operator, with the admin token"})
	log.Printf("accounts: %s admin=%v", normEmail(req.Email), admin)
	writeJSON(w, 200, map[string]any{"email": normEmail(req.Email), "admin": admin})
}

// overHTTPS: the request came over HTTPS, here or to nginx in front (it says
// so in X-Forwarded-Proto).
func overHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// sessionCookieName is the session cookie's name for the request's scheme.
func sessionCookieName(r *http.Request) string {
	if overHTTPS(r) {
		return secureSessionCookie
	}
	return sessionCookie
}

// cookie keeps the session token out of reach of page scripts, sends it only to
// this site, and over HTTPS never over plain HTTP. It has no Domain, so it is
// this host's alone.
func cookie(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: sessionCookieName(r), Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: overHTTPS(r)}
}

// expireOldCookie removes, over HTTPS, a session cookie under the name used
// before __Host-meshly_session. It is never read over HTTPS any more.
func expireOldCookie(w http.ResponseWriter, r *http.Request) {
	if overHTTPS(r) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
			SameSite: http.SameSiteLaxMode, Secure: true})
	}
}

// sessionToken is the session cookie, or the desktop app's or CLI's Bearer
// token. Over HTTPS only __Host-meshly_session counts: a plain meshly_session
// may have been planted for the parent domain by an app on a sibling name.
func sessionToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName(r)); err == nil && c.Value != "" {
		return c.Value
	}
	if clientOf(r) != "web" {
		return bearer(r)
	}
	return ""
}

func (s *Server) currentUser(r *http.Request) (account, bool) {
	t := sessionToken(r)
	if t == "" {
		return account{}, false
	}
	var seen int64
	now := nowMS()
	u, err := scanAccount(s.db.QueryRow(`SELECT `+accountCols+`, s.seen_at FROM sessions s JOIN users u ON u.id = s.user_id
LEFT JOIN orgs o ON o.id = u.org_id WHERE s.token_hash = ? AND s.expires_at > ? AND u.suspended_at = 0`, hashToken(t), now), &seen)
	if err == nil && now-seen > sessionSeenEvery.Milliseconds() {
		s.db.Exec(`UPDATE sessions SET seen_at = ?, ip = ?, user_agent = ? WHERE token_hash = ?`, now, s.trustedIP(r), clip(r.UserAgent(), maxUserAgent), hashToken(t))
	}
	return u, err == nil
}

// signedIn runs h for a logged-in person, or answers 401.
func (s *Server) signedIn(h func(http.ResponseWriter, *http.Request, account)) http.HandlerFunc {
	return jsonWrites(func(w http.ResponseWriter, r *http.Request) {
		u, ok := s.currentUser(r)
		if !ok {
			fail(w, 401, "please log in")
			return
		}
		h(w, r, u)
	})
}

// adminOnly runs h for the platform admin.
func (s *Server) adminOnly(h func(http.ResponseWriter, *http.Request, account)) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, u account) {
		if !u.IsAdmin {
			fail(w, 403, "only an admin can do that")
			return
		}
		h(w, r, u)
	})
}

// staffOnly runs h for the platform admin or an organization's admin; scopeOf
// keeps an organization's admin inside their organization.
func (s *Server) staffOnly(h func(http.ResponseWriter, *http.Request, account)) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, u account) {
		if !u.IsAdmin && !u.runsOrg() {
			fail(w, 403, "only an admin can do that")
			return
		}
		h(w, r, u)
	})
}

// jsonWrites refuses a request that changes something unless it is sent as
// JSON. A page on another site cannot send JSON with this site's cookie (the
// browser would have to ask first, and this server never agrees), so this
// blocks cross-site request forgery.
func jsonWrites(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			!strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			fail(w, http.StatusUnsupportedMediaType, "send JSON (Content-Type: application/json)")
			return
		}
		h(w, r)
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return readJSONUpTo(w, r, v, 64<<10)
}

// maxLargeBody is for requests carrying several variables and secrets.
const maxLargeBody = 512 << 10

func readJSONUpTo(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v); err != nil {
		fail(w, 400, "bad request body")
		return false
	}
	return true
}
