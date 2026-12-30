package cp

import (
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
)

// The desktop app signs in through the browser, which hands a one-time code
// back to it on 127.0.0.1; the app trades it, with its PKCE verifier, for a
// desktop session (decision 0047).
func TestDesktopSignsInThroughTheBrowser(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")

	verifier := strings.Repeat("v3rifier-", 6) // 54 characters
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	state := "state-0123456789abcdef"
	authorize := func() string {
		t.Helper()
		var out struct{ Redirect, Email string }
		if code := alice.do("POST", "/api/v1/desktop/authorize", map[string]any{"port": 51234, "state": state, "challenge": challenge}, &out); code != 200 {
			t.Fatalf("authorize: %d", code)
		}
		u, err := url.Parse(out.Redirect)
		if err != nil || u.Scheme != "http" || u.Host != "127.0.0.1:51234" || u.Path != "/auth/callback" || u.Query().Get("state") != state || out.Email != "alice@example.com" {
			t.Fatalf("redirect: %s %s", out.Redirect, out.Email)
		}
		return u.Query().Get("code")
	}
	app := newDesktop(t, base) // no session yet
	trade := func(code, verifier string) (int, sessionReply) {
		var out sessionReply
		return app.do("POST", "/api/v1/desktop/token", map[string]string{"code": code, "verifier": verifier}, &out), out
	}

	// The right verifier gets a desktop session, once.
	code := authorize()
	st, out := trade(code, verifier)
	if st != 200 || out.Token == "" || out.User.Email != "alice@example.com" {
		t.Fatalf("trade: %d %+v", st, out)
	}
	var client string
	s.db.QueryRow(`SELECT client FROM sessions WHERE token_hash = ?`, hashToken(out.Token)).Scan(&client)
	if client != "desktop" {
		t.Fatalf("a %q session", client)
	}
	app.token = out.Token
	var me struct{ User account }
	if st := app.do("GET", "/api/v1/me", nil, &me); st != 200 || me.User.Email != "alice@example.com" {
		t.Fatalf("the session: %d %+v", st, me)
	}
	if st, _ := trade(code, verifier); st != 400 {
		t.Fatalf("a code used twice: %d", st)
	}

	// A wrong verifier gets nothing, and uses the code up.
	code = authorize()
	if st, out := trade(code, strings.Repeat("x", 43)); st != 400 || out.Token != "" {
		t.Fatalf("a wrong verifier: %d", st)
	}
	if st, _ := trade(code, verifier); st != 400 {
		t.Fatalf("after a wrong verifier: %d", st)
	}
	// An expired code gets nothing.
	code = authorize()
	s.db.Exec(`UPDATE desktop_codes SET expires_at = 1`)
	if st, _ := trade(code, verifier); st != 400 {
		t.Fatalf("an expired code: %d", st)
	}

	// Only someone signed in asks; only 127.0.0.1 ports, a sane state and a SHA-256 challenge.
	if st := newWeb(t, base).do("POST", "/api/v1/desktop/authorize", map[string]any{"port": 51234, "state": state, "challenge": challenge}, nil); st != 401 {
		t.Fatalf("not signed in: %d", st)
	}
	for _, body := range []map[string]any{
		{"port": 80, "state": state, "challenge": challenge},
		{"port": 51234, "state": "short", "challenge": challenge},
		{"port": 51234, "state": state + "&x=1", "challenge": challenge},
		{"port": 51234, "state": state, "challenge": "plain"},
	} {
		if st := alice.do("POST", "/api/v1/desktop/authorize", body, nil); st != 400 {
			t.Fatalf("%v: %d", body, st)
		}
	}
}
