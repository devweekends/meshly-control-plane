package cp

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"time"
)

// The desktop app signs in through the browser (decision 0047), the way
// Claude's and other desktop apps do: Google and GitHub refuse to sign in
// inside an app's own window, and the person's browser already has their
// accounts and password manager.
//
//  1. The app opens /desktop-signin?port=…&state=…&challenge=…[&with=google] in
//     the browser. It listens on 127.0.0.1:port, and keeps a PKCE verifier
//     whose SHA-256 is the challenge (RFC 7636, S256).
//  2. The person signs in there as on the website (Google, GitHub or a
//     password), straight at Google or GitHub when the app asked for one.
//  3. The page asks handleDesktopAuthorize for a one-time code and sends the
//     browser to http://127.0.0.1:port/auth/callback?code=…&state=… (RFC 8252's
//     loopback redirect). Only 127.0.0.1 is ever a target, so the code reaches
//     only a program on the person's own computer.
//  4. The app checks the state it made, and trades the code and its verifier
//     for a desktop session (handleDesktopToken), once, within desktopCodeTTL.
//
// The verifier never leaves the app, so a code that leaks (a browser history,
// another program on the computer reading the callback) is useless without
// it, and the state stops a web page from signing the app in as someone else.

const desktopCodeTTL = 2 * time.Minute

var (
	desktopState     = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
	desktopChallenge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`) // base64url of a SHA-256, unpadded
)

// handleDesktopAuthorize: the signed-in person's browser asks for a code for
// the desktop app listening on 127.0.0.1:port, and gets where to send it.
func (s *Server) handleDesktopAuthorize(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Port      int    `json:"port"`
		State     string `json:"state"`
		Challenge string `json:"challenge"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	switch {
	case req.Port < 1024 || req.Port > 65535:
		fail(w, 400, "port: the desktop app's port on 127.0.0.1 (1024 to 65535)")
		return
	case !desktopState.MatchString(req.State):
		fail(w, 400, "state: 16 to 128 letters, digits, - or _")
		return
	case !desktopChallenge.MatchString(req.Challenge):
		fail(w, 400, "challenge: the SHA-256 of the app's verifier, in unpadded base64url")
		return
	}
	now := nowMS()
	s.db.Exec(`DELETE FROM desktop_codes WHERE expires_at < ?`, now)
	code := newSecret() + newSecret()
	if _, err := s.db.Exec(`INSERT INTO desktop_codes(code_hash, user_id, challenge, created_at, expires_at) VALUES (?,?,?,?,?)`,
		hashToken(code), u.ID, req.Challenge, now, now+desktopCodeTTL.Milliseconds()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("desktop: %s signs in the desktop app on port %d from %s", u.Email, req.Port, s.clientIP(r))
	writeJSON(w, 200, map[string]string{
		"redirect": fmt.Sprintf("http://127.0.0.1:%d/auth/callback?code=%s&state=%s", req.Port, code, req.State),
		"email":    u.Email,
	})
}

// handleDesktopToken: the desktop app trades the code and its verifier for a
// session, once. Any mistake uses the code up.
func (s *Server) handleDesktopToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code     string `json:"code"`
		Verifier string `json:"verifier"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	var userID, challenge string
	var expires int64
	err := s.db.QueryRow(`DELETE FROM desktop_codes WHERE code_hash = ? RETURNING user_id, challenge, expires_at`, hashToken(req.Code)).
		Scan(&userID, &challenge, &expires)
	sum := sha256.Sum256([]byte(req.Verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	if err != nil || expires < nowMS() || len(req.Verifier) < 43 || subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) != 1 {
		fail(w, 400, "this sign-in code is not valid any more: sign in again from the app")
		return
	}
	u, err := s.accountByID(userID)
	if err != nil {
		fail(w, 400, "this sign-in code is not valid any more: sign in again from the app")
		return
	}
	if u.Suspended > 0 {
		fail(w, 403, s.suspendedMsg(u))
		return
	}
	s.logSecurity(r, secEvent{UserID: u.ID, Kind: evSignin, Method: "desktop", Client: "desktop"})
	writeJSON(w, 200, sessionReply{User: u, Token: s.newSession(r, u.ID, "desktop")})
}
