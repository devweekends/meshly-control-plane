package cp

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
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

// Accounts: everyone who uses Meshly, whether they share a laptop (provider),
// run apps (consumer), or both. A password is kept only as a salted
// PBKDF2-SHA256 hash. Logging in creates a random session token: the web app
// keeps it in an HttpOnly cookie, the desktop app in its settings file (it
// sends it as a Bearer token), and the database keeps only its hash.

const (
	sessionCookie = "meshly_session"
	sessionTTL    = 30 * 24 * time.Hour
	passwordIters = 600_000 // OWASP's figure for PBKDF2-HMAC-SHA256
	// desktopClient marks requests from the desktop app: log-in answers them
	// with the session token, since they have no cookie jar to keep it in.
	desktopClient = "X-Meshly-Client"
)

type account struct {
	ID      string `json:"id"`
	Email   string `json:"email"`
	Name    string `json:"name"`
	IsAdmin bool   `json:"is_admin"`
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
}

// sessionReply is what sign-up and log-in answer: the person, and for the
// desktop app the session token.
type sessionReply struct {
	User  account `json:"user"`
	Token string  `json:"token,omitempty"`
}

func (s *Server) handleSignup(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !readJSON(w, r, &c) {
		return
	}
	c.Email, c.Name = normEmail(c.Email), strings.TrimSpace(c.Name)
	switch {
	case !validEmail(c.Email):
		fail(w, 400, "enter a valid email address")
		return
	case !plainText(c.Name, 60):
		fail(w, 400, "enter your name (up to 60 characters)")
		return
	case len(c.Password) < 8 || len(c.Password) > 200:
		fail(w, 400, "use a password of 8 to 200 characters")
		return
	}
	hash, err := hashPassword(c.Password)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	// The first person to sign up runs this Meshly: they become its admin.
	u := account{ID: newID("u"), Email: c.Email, Name: c.Name}
	if _, err := s.db.Exec(`INSERT INTO users(id, email, name, pass_hash, created_at, is_admin)
VALUES(?,?,?,?,?, NOT EXISTS (SELECT 1 FROM users))`, u.ID, u.Email, u.Name, hash, nowMS()); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			fail(w, 409, "an account with this email already exists: log in instead")
			return
		}
		fail(w, 500, err.Error())
		return
	}
	s.db.QueryRow(`SELECT is_admin FROM users WHERE id = ?`, u.ID).Scan(&u.IsAdmin)
	log.Printf("accounts: %s signed up (admin: %v)", u.Email, u.IsAdmin)
	s.replySession(w, r, u)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !readJSON(w, r, &c) {
		return
	}
	var u account
	var hash string
	err := s.db.QueryRow(`SELECT id, email, name, is_admin, pass_hash FROM users WHERE email = ?`, normEmail(c.Email)).
		Scan(&u.ID, &u.Email, &u.Name, &u.IsAdmin, &hash)
	if err != nil || !passwordMatches(hash, c.Password) {
		fail(w, 401, "wrong email or password")
		return
	}
	s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, nowMS())
	s.replySession(w, r, u)
}

// replySession starts a session: a cookie for the web app, the token itself
// for the desktop app.
func (s *Server) replySession(w http.ResponseWriter, r *http.Request, u account) {
	token := newSecret()
	s.db.Exec(`INSERT INTO sessions(token_hash, user_id, expires_at) VALUES(?,?,?)`,
		hashToken(token), u.ID, time.Now().Add(sessionTTL).UnixMilli())
	reply := sessionReply{User: u}
	if r.Header.Get(desktopClient) == "desktop" {
		reply.Token = token
	} else {
		http.SetCookie(w, cookie(r, token, int(sessionTTL.Seconds())))
	}
	writeJSON(w, 200, reply)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if t := sessionToken(r); t != "" {
		s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(t))
	}
	http.SetCookie(w, cookie(r, "", -1))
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
	res, err := s.db.Exec(`UPDATE users SET is_admin = ? WHERE email = ?`, admin, normEmail(req.Email))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 404, "no account with that email: they sign up first")
		return
	}
	log.Printf("accounts: %s admin=%v", normEmail(req.Email), admin)
	writeJSON(w, 200, map[string]any{"email": normEmail(req.Email), "admin": admin})
}

// cookie keeps the session token out of reach of page scripts, sends it only to
// this site, and over HTTPS (nginx says so in X-Forwarded-Proto) never over plain HTTP.
func cookie(r *http.Request, value string, maxAge int) *http.Cookie {
	secure := r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
	return &http.Cookie{Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: secure}
}

// sessionToken is the session cookie, or the desktop app's Bearer token.
func sessionToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		return c.Value
	}
	if r.Header.Get(desktopClient) == "desktop" {
		return bearer(r)
	}
	return ""
}

func (s *Server) currentUser(r *http.Request) (account, bool) {
	var u account
	t := sessionToken(r)
	if t == "" {
		return u, false
	}
	err := s.db.QueryRow(`SELECT u.id, u.email, u.name, u.is_admin FROM sessions s JOIN users u ON u.id = s.user_id
WHERE s.token_hash = ? AND s.expires_at > ?`, hashToken(t), nowMS()).Scan(&u.ID, &u.Email, &u.Name, &u.IsAdmin)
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

// adminOnly runs h for a logged-in admin.
func (s *Server) adminOnly(h func(http.ResponseWriter, *http.Request, account)) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, u account) {
		if !u.IsAdmin {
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
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(v); err != nil {
		fail(w, 400, "bad request body")
		return false
	}
	return true
}
