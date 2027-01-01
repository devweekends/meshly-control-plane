package cp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The web app's analytics and bot check (site.go).

func TestSiteSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"nothing set", Config{}, `{"analytics":{}}`},
		{"everything", Config{GoogleAnalytics: "G-ABC123XYZ", PostHogKey: "phc_abcdefghijklmnop", PostHogHost: "https://eu.i.posthog.com/",
			TurnstileSiteKey: "0x4AAAAAAAbcdEFG", TurnstileSecret: "0x4AAAAAAAsecret"},
			`{"analytics":{"google":"G-ABC123XYZ","posthog":{"key":"phc_abcdefghijklmnop","host":"https://eu.i.posthog.com"}},"turnstile":"0x4AAAAAAAbcdEFG"}`},
		{"PostHog's default host", Config{PostHogKey: "phc_abcdefghijklmnop"}, `{"analytics":{"posthog":{"key":"phc_abcdefghijklmnop","host":"https://us.i.posthog.com"}}}`},
		{"malformed values stay out", Config{GoogleAnalytics: `G-1"><script>`, PostHogKey: "phc_x y", TurnstileSiteKey: "a'b"}, `{"analytics":{}}`},
		{"a PostHog host that isn't https", Config{PostHogKey: "phc_abcdefghijklmnop", PostHogHost: "http://posthog.example"}, `{"analytics":{}}`},
		{"a secret with no site key: no bot check", Config{TurnstileSecret: "0x4AAAAAAAsecret"}, `{"analytics":{}}`},
	} {
		b, _ := json.Marshal(siteSettings(tc.cfg))
		if string(b) != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, b, tc.want)
		}
	}
}

func TestSiteEndpoint(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.GoogleAnalytics, c.TurnstileSiteKey = "G-ABC123XYZ", "1x00000000000000000000BB" })
	if s.botCheck != nil {
		t.Fatal("a site key without a secret checks for bots")
	}
	resp, err := http.Get(base + "/api/v1/site")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got siteInfo
	json.NewDecoder(resp.Body).Decode(&got)
	if resp.StatusCode != 200 || got.Analytics.Google != "G-ABC123XYZ" || got.Turnstile != "1x00000000000000000000BB" || got.Analytics.PostHog != nil {
		t.Fatalf("%d %+v", resp.StatusCode, got)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "max-age") {
		t.Fatalf("Cache-Control %q", cc)
	}
}

// With a bot check, sign-up, a forgotten password and the use case form need
// a token that passes; sign-in doesn't.
func TestBotCheckOnForms(t *testing.T) {
	s, base, _ := withMail(t, nil)
	s.botCheck = func(_ context.Context, token, _ string) error {
		switch token {
		case "good":
			return nil
		case "down":
			return errors.New("Cloudflare unreachable")
		}
		return errBotCheck
	}
	visitor := newWeb(t, base)
	body := func(token string) map[string]any {
		b := signupBody("dana@example.com", roleConsumer, "")
		if token != "" {
			b["turnstile"] = token
		}
		return b
	}
	for token, want := range map[string]int{"": 400, "forged": 400, "down": 503} {
		if code := visitor.do("POST", "/api/v1/auth/signup", body(token), nil); code != want {
			t.Fatalf("sign-up with token %q: %d, want %d", token, code, want)
		}
	}
	// No token, as from the desktop app's own form: sent to the website.
	var said struct{ Error string }
	if visitor.do("POST", "/api/v1/auth/signup", body(""), &said); !strings.Contains(said.Error, "https://cc.test/signup") {
		t.Fatalf("sign-up with no token says %q, want a link to the website's form", said.Error)
	}
	var r sessionReply
	if code := visitor.do("POST", "/api/v1/auth/signup", body("good"), &r); code != 200 || r.User.Email != "dana@example.com" {
		t.Fatalf("sign-up with a passed check: %d %+v", code, r.User)
	}
	// Sign-in asks for no token.
	if code := newWeb(t, base).do("POST", "/api/v1/auth/login", map[string]string{"email": "dana@example.com", "password": "long enough"}, nil); code != 200 {
		t.Fatalf("sign-in: %d", code)
	}

	forgot := func(token string) int {
		return newWeb(t, base).do("POST", "/api/v1/password/forgot", map[string]string{"email": "dana@example.com", "turnstile": token}, nil)
	}
	if code := forgot(""); code != 400 {
		t.Fatalf("a password reset with no token: %d", code)
	}
	if code := forgot("good"); code != 200 {
		t.Fatalf("a password reset with a passed check: %d", code)
	}

	ask := func(token string) int {
		return newWeb(t, base).do("POST", "/api/v1/use-cases", map[string]string{"email": "erin@example.com", "need": "GPU machines for our course", "turnstile": token}, nil)
	}
	if code := ask("forged"); code != 400 {
		t.Fatalf("a use case request with a refused token: %d", code)
	}
	if code := ask("good"); code != 201 {
		t.Fatalf("a use case request with a passed check: %d", code)
	}
}

// turnstileCheck against a stand-in for Cloudflare's siteverify.
func TestTurnstileCheck(t *testing.T) {
	var got map[string]string
	cf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		got = map[string]string{"secret": r.PostForm.Get("secret"), "response": r.PostForm.Get("response"), "remoteip": r.PostForm.Get("remoteip")}
		switch r.PostForm.Get("response") {
		case "good":
			w.Write([]byte(`{"success":true,"hostname":"meshlycloud.com","error-codes":[]}`))
		case "spent":
			w.Write([]byte(`{"success":false,"error-codes":["timeout-or-duplicate"]}`))
		case "broken":
			w.WriteHeader(502)
			w.Write([]byte(`<html>bad gateway</html>`))
		default:
			if r.PostForm.Get("secret") != "the secret" {
				w.Write([]byte(`{"success":false,"error-codes":["invalid-input-secret"]}`))
				return
			}
			w.Write([]byte(`{"success":false,"error-codes":["invalid-input-response"]}`))
		}
	}))
	defer cf.Close()
	check := turnstileCheck(cf.Client(), "the secret", cf.URL)
	ctx := context.Background()
	if err := check(ctx, "good", "203.0.113.7"); err != nil {
		t.Fatalf("a good token: %v", err)
	}
	if got["secret"] != "the secret" || got["response"] != "good" || got["remoteip"] != "203.0.113.7" {
		t.Fatalf("sent %v", got)
	}
	for _, token := range []string{"spent", "forged", strings.Repeat("x", 2049)} {
		if err := check(ctx, token, ""); !errors.Is(err, errBotCheck) {
			t.Fatalf("token %.10q: %v, want a refusal", token, err)
		}
	}
	if err := check(ctx, "broken", ""); err == nil || errors.Is(err, errBotCheck) {
		t.Fatalf("Cloudflare failing: %v, want an error that isn't a refusal", err)
	}
	if err := turnstileCheck(cf.Client(), "a wrong secret", cf.URL)(ctx, "forged", ""); err == nil || errors.Is(err, errBotCheck) {
		t.Fatalf("a wrong secret: %v, want an error that isn't a refusal", err)
	}
}
