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

// Accounts: the people who use the portal. A password is kept only as a salted
// PBKDF2-SHA256 hash. Logging in creates a random session token: the browser
// keeps it in an HttpOnly cookie, the database keeps only its hash.

const (
	sessionCookie = "atrium_session"
	sessionTTL    = 30 * 24 * time.Hour
	passwordIters = 600_000 // OWASP's figure for PBKDF2-HMAC-SHA256
)

type account struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

func normEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func validEmail(e string) bool { return len(e) <= 254 && emailRe.MatchString(e) }

// plainText accepts one short line: names of people and organizations. It has
// no control characters, so a name can never break an email header.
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
	u := account{ID: newID("u"), Email: c.Email, Name: c.Name}
	if _, err := s.db.Exec(`INSERT INTO users(id, email, name, pass_hash, created_at) VALUES(?,?,?,?,?)`,
		u.ID, u.Email, u.Name, hash, nowMS()); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			fail(w, 409, "an account with this email already exists: log in instead")
			return
		}
		fail(w, 500, err.Error())
		return
	}
	log.Printf("portal: %s signed up", u.Email)
	s.startSession(w, u.ID)
	writeJSON(w, 200, u)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !readJSON(w, r, &c) {
		return
	}
	var u account
	var hash string
	err := s.db.QueryRow(`SELECT id, email, name, pass_hash FROM users WHERE email = ?`, normEmail(c.Email)).
		Scan(&u.ID, &u.Email, &u.Name, &hash)
	if err != nil || !passwordMatches(hash, c.Password) {
		fail(w, 401, "wrong email or password")
		return
	}
	s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, nowMS())
	s.startSession(w, u.ID)
	writeJSON(w, 200, u)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(c.Value))
	}
	http.SetCookie(w, s.cookie("", -1))
	writeJSON(w, 200, map[string]string{"logged_out": "ok"})
}

type orgSummary struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// handleMe tells the page who is logged in and which organizations they belong to.
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, u account) {
	rows, err := s.db.Query(`SELECT o.slug, o.name, m.role FROM members m JOIN orgs o ON o.id = m.org_id
WHERE m.user_id = ? ORDER BY o.name`, u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	orgs := []orgSummary{}
	for rows.Next() {
		var o orgSummary
		rows.Scan(&o.Slug, &o.Name, &o.Role)
		orgs = append(orgs, o)
	}
	writeJSON(w, 200, map[string]any{"user": u, "orgs": orgs})
}

func (s *Server) startSession(w http.ResponseWriter, userID string) {
	token := newSecret()
	s.db.Exec(`INSERT INTO sessions(token_hash, user_id, expires_at) VALUES(?,?,?)`,
		hashToken(token), userID, time.Now().Add(sessionTTL).UnixMilli())
	http.SetCookie(w, s.cookie(token, int(sessionTTL.Seconds())))
}

// cookie keeps the session token out of reach of page scripts, sends it only to
// this site, and, when the portal is served over HTTPS, never over plain HTTP.
func (s *Server) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(s.cfg.PublicURL, "https://")}
}

func (s *Server) currentUser(r *http.Request) (account, bool) {
	var u account
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return u, false
	}
	err = s.db.QueryRow(`SELECT u.id, u.email, u.name FROM sessions s JOIN users u ON u.id = s.user_id
WHERE s.token_hash = ? AND s.expires_at > ?`, hashToken(c.Value), nowMS()).Scan(&u.ID, &u.Email, &u.Name)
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
