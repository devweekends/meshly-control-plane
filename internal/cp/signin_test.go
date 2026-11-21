package cp

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const googleID, googleSecret = "g-client.apps.googleusercontent.com", "g-secret"

// fakeGoogle is Google's token endpoint: codes the test hands out, each with
// the ID token's claims and the PKCE challenge it was asked with.
type fakeGoogle struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	grants map[string]googleGrant
	serial int
}

type googleGrant struct {
	claims              map[string]any
	challenge, redirect string
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	g := &fakeGoogle{t: t, grants: map[string]googleGrant{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		g.mu.Lock()
		grant, ok := g.grants[r.Form.Get("code")]
		delete(g.grants, r.Form.Get("code")) // a code works once
		g.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || r.Form.Get("client_id") != googleID || r.Form.Get("client_secret") != googleSecret || r.Form.Get("grant_type") != "authorization_code" ||
			grant.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) || r.Form.Get("redirect_uri") != grant.redirect {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		enc := base64.RawURLEncoding
		payload, _ := json.Marshal(grant.claims)
		json.NewEncoder(w).Encode(map[string]string{"access_token": "ya29.x",
			"id_token": enc.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." + enc.EncodeToString(payload) + ".signature"})
	})
	g.srv = httptest.NewServer(mux)
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGoogle) attach(s *Server) {
	s.google = &googleSignIn{clientID: googleID, clientSecret: googleSecret, authURL: g.srv.URL + "/auth", tokenURL: g.srv.URL + "/token",
		http: &http.Client{Timeout: 5 * time.Second}}
}

// authorize follows a browser to Google from start, and hands out a code for
// email, with claims edited by edit. It returns the code and the state.
func (g *fakeGoogle) authorize(cl *client, start, email string, edit func(map[string]any)) (string, string) {
	t := g.t
	t.Helper()
	code, to := hop(t, cl, start)
	if code != 302 || !strings.HasPrefix(to, g.srv.URL+"/auth?") {
		t.Fatalf("start: %d to %s", code, to)
	}
	u, _ := url.Parse(to)
	q := u.Query()
	if q.Get("client_id") != googleID || q.Get("redirect_uri") != "https://cc.test/api/v1/auth/google/callback" || q.Get("code_challenge_method") != "S256" ||
		q.Get("response_type") != "code" || !strings.Contains(q.Get("scope"), "email") || q.Get("nonce") == "" || !strings.HasPrefix(q.Get("state"), signinState) {
		t.Fatalf("the authorize link: %s", to)
	}
	claims := map[string]any{"iss": "https://accounts.google.com", "aud": googleID, "sub": "g-" + email, "email": email, "email_verified": true,
		"name": "Name " + strings.Split(email, "@")[0], "exp": time.Now().Add(time.Hour).Unix(), "nonce": q.Get("nonce")}
	if edit != nil {
		edit(claims)
	}
	g.mu.Lock()
	g.serial++
	grant := fmt.Sprintf("g-code-%d", g.serial)
	g.grants[grant] = googleGrant{claims: claims, challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri")}
	g.mu.Unlock()
	return grant, q.Get("state")
}

// signIn takes a browser through Google as email and returns where it ends up.
func (g *fakeGoogle) signIn(cl *client, start, email string, edit func(map[string]any)) string {
	g.t.Helper()
	grant, state := g.authorize(cl, start, email, edit)
	_, to := hop(g.t, cl, "/api/v1/auth/google/callback?code="+grant+"&state="+url.QueryEscape(state))
	return to
}

// signIn takes a browser through GitHub as login and returns where it ends up.
func (h *fakeHub) signIn(t *testing.T, cl *client, start, login string) string {
	t.Helper()
	code, to := hop(t, cl, start)
	if code != 302 || !strings.HasPrefix(to, h.srv.URL+"/login/oauth/authorize?") {
		t.Fatalf("start: %d to %s", code, to)
	}
	u, _ := url.Parse(to)
	q := u.Query()
	if q.Get("redirect_uri") != "https://cc.test/api/v1/github/callback" || !strings.HasPrefix(q.Get("state"), signinState) {
		t.Fatalf("the authorize link: %s", to)
	}
	h.mu.Lock()
	h.serial++
	grant := fmt.Sprintf("code-%d", h.serial)
	h.codes[grant], h.challenges[grant] = login, q.Get("code_challenge")
	h.mu.Unlock()
	_, to = hop(t, cl, "/api/v1/github/callback?code="+grant+"&state="+url.QueryEscape(q.Get("state")))
	return to
}

func signinSetup(t *testing.T) (*Server, string, *fakeGoogle, *fakeHub) {
	t.Helper()
	s, base := newTestServer(t)
	g := newFakeGoogle(t)
	g.attach(s)
	hub := newFakeHub(t)
	hub.attach(s)
	return s, base, g, hub
}

func whoAmI(cl *client) (account, int) {
	var me struct {
		User account `json:"user"`
	}
	code := cl.do("GET", "/api/v1/me", nil, &me)
	return me.User, code
}

func signupWithProvider(t *testing.T, cl *client, body map[string]any) (account, int) {
	t.Helper()
	var r sessionReply
	code := cl.do("POST", "/api/v1/auth/signup", body, &r)
	return r.User, code
}

func TestSignUpAndInWithGoogle(t *testing.T) {
	s, base, g, _ := signinSetup(t)
	var on map[string]bool
	if newWeb(t, base).do("GET", "/api/v1/auth/providers", nil, &on); !on["google"] || !on["github"] {
		t.Fatalf("providers: %v", on)
	}
	ann := newWeb(t, base)
	if to := g.signIn(ann, "/api/v1/auth/google/start", "ann@example.com", nil); to != "/signup?with=google" {
		t.Fatalf("a new person is sent to %s", to)
	}
	if _, code := whoAmI(ann); code != 401 {
		t.Fatalf("signed in before choosing a cloud: %d", code)
	}
	var pending map[string]string
	if ann.do("GET", "/api/v1/auth/pending", nil, &pending); pending["email"] != "ann@example.com" || pending["provider"] != "google" || pending["name"] != "Name ann" {
		t.Fatalf("pending: %v", pending)
	}
	u, code := signupWithProvider(t, ann, map[string]any{"role": roleProvider, "org": map[string]string{"mode": "community"}})
	if code != 200 || u.Email != "ann@example.com" || u.Name != "Name ann" || u.Role != roleProvider {
		t.Fatalf("sign-up: %d %+v", code, u)
	}
	var verified bool
	var hash string
	s.db.QueryRow(`SELECT email_verified, pass_hash FROM users WHERE id = ?`, u.ID).Scan(&verified, &hash)
	if !verified || hash != "" || countRows(s, "sign_ins") != 1 {
		t.Fatalf("verified %v, password %q, sign-ins %d", verified, hash, countRows(s, "sign_ins"))
	}
	if ann.do("GET", "/api/v1/auth/pending", nil, nil) != 404 {
		t.Fatal("the pending sign-in outlived sign-up")
	}
	// Later, in another browser: straight in.
	again := newWeb(t, base)
	if to := g.signIn(again, "/api/v1/auth/google/start", "ann@example.com", nil); to != "/" {
		t.Fatalf("signing in again sent to %s", to)
	}
	if me, code := whoAmI(again); code != 200 || me.ID != u.ID {
		t.Fatalf("signed in as %+v (%d)", me, code)
	}
	// The password form explains, and the desktop app says how to get a password.
	var e map[string]string
	if code := newWeb(t, base).do("POST", "/api/v1/auth/login", map[string]string{"email": "ann@example.com", "password": "anything at all"}, &e); code != 401 || !strings.Contains(e["error"], "Google") {
		t.Fatalf("web log-in with no password: %d %v", code, e)
	}
	if code := newDesktop(t, base).do("POST", "/api/v1/auth/login", map[string]string{"email": "ann@example.com", "password": ""}, &e); code != 401 || !strings.Contains(e["error"], "no password yet") {
		t.Fatalf("desktop log-in with no password: %d %v", code, e)
	}
}

// An account made with a password never proved its email, so Google joins it
// only once its password is given: otherwise whoever typed the address first
// would share the real owner's account.
func TestGoogleJoinsAPasswordAccountOnlyWithItsPassword(t *testing.T) {
	s, base, g, _ := signinSetup(t)
	owner := person(t, base, "bea@example.com")
	me, _ := whoAmI(owner)

	visitor := newWeb(t, base)
	if to := g.signIn(visitor, "/api/v1/auth/google/start", "bea@example.com", nil); to != "/login?link=google" {
		t.Fatalf("sent to %s", to)
	}
	if _, code := whoAmI(visitor); code != 401 {
		t.Fatal("Google alone signed in to a password account")
	}
	if code := visitor.do("POST", "/api/v1/auth/login", map[string]string{"email": "bea@example.com", "password": "not it"}, nil); code != 401 || countRows(s, "sign_ins") != 0 {
		t.Fatalf("a wrong password: %d, sign-ins %d", code, countRows(s, "sign_ins"))
	}
	// Signing up instead, with no password, can't take the address either.
	if _, code := signupWithProvider(t, visitor, map[string]any{"role": roleConsumer}); code != 409 {
		t.Fatalf("sign-up with a taken address: %d", code)
	}
	if code := visitor.do("POST", "/api/v1/auth/login", map[string]string{"email": "bea@example.com", "password": "long enough"}, nil); code != 200 || countRows(s, "sign_ins") != 1 {
		t.Fatalf("the right password: %d, sign-ins %d", code, countRows(s, "sign_ins"))
	}
	var verified bool
	s.db.QueryRow(`SELECT email_verified FROM users WHERE id = ?`, me.ID).Scan(&verified)
	if !verified {
		t.Fatal("the email is not marked proved")
	}
	if to := g.signIn(newWeb(t, base), "/api/v1/auth/google/start", "bea@example.com", nil); to != "/" {
		t.Fatalf("once joined, sent to %s", to)
	}
	// The password still works too.
	if code := newWeb(t, base).do("POST", "/api/v1/auth/login", map[string]string{"email": "bea@example.com", "password": "long enough"}, nil); code != 200 {
		t.Fatalf("password after joining: %d", code)
	}
}

func TestSigninRefusals(t *testing.T) {
	s, base, g, _ := signinSetup(t)
	victim, attacker := newWeb(t, base), newWeb(t, base)

	// The attacker's own code and state, opened in the victim's browser (or
	// the other way round): the flow cookie is missing, so nobody is signed in.
	grant, state := g.authorize(attacker, "/api/v1/auth/google/start", "mallory@example.com", nil)
	if _, to := hop(t, victim, "/api/v1/auth/google/callback?code="+grant+"&state="+url.QueryEscape(state)); to != "/login?signin=expired" {
		t.Fatalf("another browser's callback: %s", to)
	}
	if _, code := whoAmI(victim); code != 401 || victim.do("GET", "/api/v1/auth/pending", nil, nil) != 404 {
		t.Fatal("the victim's browser took the attacker's sign-in")
	}
	// A changed state.
	grant, state = g.authorize(attacker, "/api/v1/auth/google/start", "mallory@example.com", nil)
	if _, to := hop(t, attacker, "/api/v1/auth/google/callback?code="+grant+"&state="+url.QueryEscape(state+"0")); to != "/login?signin=expired" {
		t.Fatalf("a changed state: %s", to)
	}
	// A flow finishes once.
	grant, state = g.authorize(attacker, "/api/v1/auth/google/start", "mallory@example.com", nil)
	hop(t, attacker, "/api/v1/auth/google/callback?code="+grant+"&state="+url.QueryEscape(state))
	if _, to := hop(t, attacker, "/api/v1/auth/google/callback?code="+grant+"&state="+url.QueryEscape(state)); to != "/login?signin=expired" {
		t.Fatalf("the same callback twice: %s", to)
	}
	// Cancelled at Google.
	_, state = g.authorize(attacker, "/api/v1/auth/google/start", "mallory@example.com", nil)
	if _, to := hop(t, attacker, "/api/v1/auth/google/callback?error=access_denied&state="+url.QueryEscape(state)); to != "/login?signin=denied" {
		t.Fatalf("cancelled: %s", to)
	}
	// What the ID token says is checked.
	for name, c := range map[string]struct {
		edit func(map[string]any)
		note string
	}{
		"an unverified email": {func(m map[string]any) { m["email_verified"] = false }, "unverified"},
		"another client's":    {func(m map[string]any) { m["aud"] = "someone-else" }, "failed"},
		"another sign-in's":   {func(m map[string]any) { m["nonce"] = "stolen" }, "failed"},
		"an ended token":      {func(m map[string]any) { m["exp"] = time.Now().Add(-time.Minute).Unix() }, "failed"},
		"another issuer's":    {func(m map[string]any) { m["iss"] = "https://evil.test" }, "failed"},
		"no email":            {func(m map[string]any) { m["email"] = "" }, "email"},
		"a verified string": {func(m map[string]any) {
			m["email_verified"] = "true"
			m["email"] = "str@example.com"
			m["sub"] = "g-str"
		}, ""},
		"an audience list": {func(m map[string]any) {
			m["aud"] = []string{"x", googleID}
			m["email"] = "list@example.com"
			m["sub"] = "g-list"
		}, ""},
		"a list without us in": {func(m map[string]any) { m["aud"] = []string{"x", "y"} }, "failed"},
	} {
		cl := newWeb(t, base)
		to := g.signIn(cl, "/api/v1/auth/google/start", "mallory@example.com", c.edit)
		want := "/login?signin=" + c.note
		if c.note == "" {
			want = "/signup?with=google"
		}
		if to != want {
			t.Errorf("%s: sent to %s, want %s", name, to, want)
		}
	}
	if n := countRows(s, "users") + countRows(s, "sign_ins"); n != 0 {
		t.Fatalf("refused sign-ins made %d rows", n)
	}
	// A provider this server doesn't offer.
	s.google = nil
	if _, to := hop(t, newWeb(t, base), "/api/v1/auth/google/start"); to != "/login?signin=off" {
		t.Fatalf("Google off: %s", to)
	}
	if _, to := hop(t, newWeb(t, base), "/api/v1/auth/twitter/start"); to != "/login?signin=off" {
		t.Fatalf("an unknown provider: %s", to)
	}
}

func TestSignInWithGitHub(t *testing.T) {
	s, base, g, hub := signinSetup(t)
	hub.emails = map[string][]map[string]any{
		"alice": {{"email": "alice@work.example", "primary": false, "verified": true}, {"email": "Alice@Example.com", "primary": true, "verified": true},
			{"email": "5000+alice@users.noreply.github.com", "primary": false, "verified": true}, {"email": "old@example.com", "primary": false, "verified": false}},
	}
	alice := newWeb(t, base)
	if to := hub.signIn(t, alice, "/api/v1/auth/github/start?invite=abc123", "alice"); to != "/signup?with=github&invite=abc123" {
		t.Fatalf("a new person is sent to %s", to)
	}
	var pending map[string]string
	if alice.do("GET", "/api/v1/auth/pending", nil, &pending); pending["email"] != "alice@example.com" || pending["label"] != "alice" {
		t.Fatalf("pending: %v (the primary, verified address)", pending)
	}
	u, code := signupWithProvider(t, alice, map[string]any{"role": roleConsumer, "name": "Alice A."})
	if code != 200 || u.Name != "Alice A." {
		t.Fatalf("sign-up: %d %+v", code, u)
	}
	// Signing in again keeps her token as her GitHub connection, so her
	// repositories are listed without connecting.
	again := newWeb(t, base)
	if to := hub.signIn(t, again, "/api/v1/auth/github/start", "alice"); to != "/" {
		t.Fatalf("signing in again sent to %s", to)
	}
	if v := hubView(t, again); !v.Connected || v.Login != "alice" {
		t.Fatalf("not connected after signing in with GitHub: %+v", v)
	}
	// Google vouches for an address GitHub proved: joined at once.
	if to := g.signIn(newWeb(t, base), "/api/v1/auth/google/start", "alice@example.com", nil); to != "/" {
		t.Fatalf("Google for a proved address: %s", to)
	}
	if n := countRows(s, "sign_ins"); n != 2 {
		t.Fatalf("%d sign-ins, want GitHub and Google", n)
	}
	// Without the "Email addresses" permission and with no public email, GitHub can't be used.
	bob := newWeb(t, base)
	if to := hub.signIn(t, bob, "/api/v1/auth/github/start", "bob"); to != "/login?signin=email" {
		t.Fatalf("no email: %s", to)
	}
}

func TestSignInMethodsOnTheAccountPage(t *testing.T) {
	s, base, g, hub := signinSetup(t)
	hub.emails = map[string][]map[string]any{"carl": {{"email": "carl@gh.example", "primary": true, "verified": true}}}
	cara := newWeb(t, base)
	g.signIn(cara, "/api/v1/auth/google/start", "cara@example.com", nil)
	if _, code := signupWithProvider(t, cara, map[string]any{"role": roleConsumer}); code != 200 {
		t.Fatalf("sign-up: %d", code)
	}
	var v signinsView
	if cara.do("GET", "/api/v1/me/sign-in", nil, &v); v.Password || !v.Providers[0].Linked || v.Providers[0].Label != "cara@example.com" || v.Providers[1].Linked {
		t.Fatalf("methods: %+v", v)
	}
	// Google is her only way in.
	if code := cara.do("DELETE", "/api/v1/me/sign-in/google", nil, nil); code != 409 {
		t.Fatalf("removing the only way in: %d", code)
	}
	// A first password, for the desktop app.
	if code := cara.do("PUT", "/api/v1/me/password", map[string]string{"password": "short"}, nil); code != 400 {
		t.Fatalf("a short password: %d", code)
	}
	if code := cara.do("PUT", "/api/v1/me/password", map[string]string{"password": "first password"}, &v); code != 200 || !v.Password {
		t.Fatalf("first password: %d %+v", code, v)
	}
	desktop := newDesktop(t, base)
	var r sessionReply
	if code := desktop.do("POST", "/api/v1/auth/login", map[string]string{"email": "cara@example.com", "password": "first password"}, &r); code != 200 || r.Token == "" {
		t.Fatalf("desktop log-in with the new password: %d", code)
	}
	desktop.token = r.Token
	// Changing it needs the current one, and ends her other sessions.
	if code := cara.do("PUT", "/api/v1/me/password", map[string]string{"current": "wrong", "password": "second password"}, nil); code != 403 {
		t.Fatalf("change with a wrong current password: %d", code)
	}
	if code := cara.do("PUT", "/api/v1/me/password", map[string]string{"current": "first password", "password": "second password"}, nil); code != 200 {
		t.Fatalf("change: %d", code)
	}
	if _, code := whoAmI(desktop); code != 401 {
		t.Fatal("the desktop app's session outlived a password change")
	}
	if _, code := whoAmI(cara); code != 200 {
		t.Fatal("the browser that changed it was signed out")
	}
	// Adding GitHub from the account page, as an account with a different email.
	if to := hub.signIn(t, cara, "/api/v1/auth/github/start?link=1", "carl"); to != "/account?signin=linked" {
		t.Fatalf("linking GitHub: %s", to)
	}
	if cara.do("GET", "/api/v1/me/sign-in", nil, &v); !v.Providers[1].Linked || v.Providers[1].Label != "carl" {
		t.Fatalf("after linking: %+v", v)
	}
	// Someone else can't add the same GitHub account to theirs.
	dan := person(t, base, "dan@example.com")
	if to := hub.signIn(t, dan, "/api/v1/auth/github/start?link=1", "carl"); to != "/account?signin=taken" {
		t.Fatalf("someone else's GitHub: %s", to)
	}
	// Linking needs a signed-in browser.
	if _, to := hop(t, newWeb(t, base), "/api/v1/auth/github/start?link=1"); to != "/login" {
		t.Fatalf("linking while signed out: %s", to)
	}
	if code := cara.do("DELETE", "/api/v1/me/sign-in/google", nil, &v); code != 200 || v.Providers[0].Linked {
		t.Fatalf("removing Google: %d %+v", code, v)
	}
	if to := g.signIn(newWeb(t, base), "/api/v1/auth/google/start", "cara@example.com", nil); to != "/" {
		// Her email was proved, so Google joins again by itself.
		t.Fatalf("Google after removing it: %s", to)
	}
	_ = s
}
