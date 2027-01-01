package cp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Resetting a forgotten password, and the limits on guessing (decision 0043).

const leakedPassword = "password123 leaked"

// memMailer keeps what would have been sent.
type memMailer struct{ sent chan mail }

func (m *memMailer) send(_ context.Context, x mail) error { m.sent <- x; return nil }

// welcomed signs someone up on a server with email, with the welcome credits
// their confirmed address would bring (accountsafety_test.go covers the link).
func welcomed(t *testing.T, s *Server, cl *client, email, role string) account {
	t.Helper()
	u := signup(t, cl, email, role, "")
	if ok, err := s.grantWelcome(s.db, u.ID); !ok || err != nil {
		t.Fatalf("welcome credits for %s: %v %v", email, ok, err)
	}
	return u
}

func withMail(t *testing.T, edit func(*Config)) (*Server, string, *memMailer) {
	t.Helper()
	s, base := newTestServerWith(t, edit)
	m := &memMailer{sent: make(chan mail, 20)}
	s.mailer = m
	return s, base, m
}

// nextMail is the next email sent, which must be of kind.
func (m *memMailer) next(t *testing.T, kind string) mail {
	t.Helper()
	select {
	case x := <-m.sent:
		if x.Kind == "email-confirm" && kind != x.Kind {
			return m.next(t, kind) // every sign-up sends one (accountsafety_test.go)
		}
		if x.Kind != kind {
			t.Fatalf("an email of kind %q, want %q: %s", x.Kind, kind, x.Subject)
		}
		return x
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s email", kind)
	}
	return mail{}
}

// none checks that nothing more was sent.
func (m *memMailer) none(t *testing.T, why string) {
	t.Helper()
	select {
	case x := <-m.sent:
		if x.Kind == "email-confirm" {
			m.none(t, why)
			return
		}
		t.Fatalf("%s, yet an email went: %s %s", why, x.Kind, x.Subject)
	case <-time.After(200 * time.Millisecond):
	}
}

var (
	linkRe = regexp.MustCompile(`/reset#token=([0-9a-f]+)`)
	codeRe = regexp.MustCompile(`code on the page you came from: (\d{6})`)
)

func linkAndCode(t *testing.T, x mail) (string, string) {
	t.Helper()
	l, c := linkRe.FindStringSubmatch(x.Text), codeRe.FindStringSubmatch(x.Text)
	if l == nil || c == nil || !strings.Contains(x.HTML, "/reset#token="+l[1]) {
		t.Fatalf("no link or code in the email:\n%s", x.Text)
	}
	return l[1], c[1]
}

func forgot(t *testing.T, cl *client, email string) {
	t.Helper()
	var out map[string]any
	if code := cl.do("POST", "/api/v1/password/forgot", map[string]string{"email": email}, &out); code != 200 || out["sent"] != true {
		t.Fatalf("forgot %s: %d %v", email, code, out)
	}
}

// olderResets makes every reset request look made d earlier, past the floors.
func olderResets(s *Server, d time.Duration) {
	s.db.Exec(`UPDATE password_resets SET created_at = created_at - ?`, d.Milliseconds())
}

func TestPasswordResetByLink(t *testing.T) {
	s, base, m := withMail(t, nil)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	desktop := newDesktop(t, base)
	var r sessionReply
	desktop.do("POST", "/api/v1/auth/login", map[string]string{"email": "alice@example.com", "password": "long enough"}, &r)
	desktop.token = r.Token

	stranger := newWeb(t, base)
	forgot(t, stranger, "  Alice@Example.com ")
	x := m.next(t, "reset")
	if x.To != "alice@example.com" || !strings.Contains(x.Subject, "Reset") || !strings.Contains(x.Text, "10 minutes") {
		t.Fatalf("the email: %s %s\n%s", x.To, x.Subject, x.Text)
	}
	token, _ := linkAndCode(t, x)

	// Looking doesn't use the link up (mail scanners open links too).
	var look map[string]any
	for range 2 {
		if code := stranger.do("POST", "/api/v1/password/look", map[string]string{"token": token}, &look); code != 200 || look["email"] != "alice@example.com" || look["has_password"] != true {
			t.Fatalf("look: %d %v", code, look)
		}
	}
	for pw, want := range map[string]string{"short": "8 to 200", "long enough": "current password", leakedPassword: "data breach"} {
		var e map[string]string
		if code := stranger.do("POST", "/api/v1/password/reset", map[string]string{"token": token, "password": pw}, &e); code != 400 || !strings.Contains(e["error"], want) {
			t.Fatalf("new password %q: %d %v", pw, code, e)
		}
	}
	var done sessionReply
	if code := stranger.do("POST", "/api/v1/password/reset", map[string]string{"token": token, "password": "a brand new one"}, &done); code != 200 || done.User.Email != "alice@example.com" {
		t.Fatalf("reset: %d %+v", code, done)
	}
	// This browser is signed in; every session from before has ended.
	if code := stranger.do("GET", "/api/v1/me", nil, nil); code != 200 {
		t.Fatalf("the browser that reset it: %d", code)
	}
	for who, cl := range map[string]*client{"the old web session": alice, "the desktop app": desktop} {
		if code := cl.do("GET", "/api/v1/me", nil, nil); code != 401 {
			t.Fatalf("%s still signed in: %d", who, code)
		}
	}
	if code := newWeb(t, base).do("POST", "/api/v1/auth/login", map[string]string{"email": "alice@example.com", "password": "long enough"}, nil); code != 401 {
		t.Fatalf("the old password: %d", code)
	}
	if code := newWeb(t, base).do("POST", "/api/v1/auth/login", map[string]string{"email": "alice@example.com", "password": "a brand new one"}, nil); code != 200 {
		t.Fatalf("the new password: %d", code)
	}
	// Once only; the address is confirmed; the owner hears of it.
	if code := stranger.do("POST", "/api/v1/password/reset", map[string]string{"token": token, "password": "another new one"}, nil); code != 404 {
		t.Fatalf("the link a second time: %d", code)
	}
	var verified bool
	s.db.QueryRow(`SELECT email_verified FROM users WHERE email = 'alice@example.com'`).Scan(&verified)
	if !verified {
		t.Fatal("a reset should confirm the email address")
	}
	if c := m.next(t, "changed"); !strings.Contains(c.Text, "signed out") || !strings.Contains(c.Text, "/forgot?email=alice%40example.com") {
		t.Fatalf("the changed email:\n%s", c.Text)
	}
}

func TestPasswordResetByCode(t *testing.T) {
	s, base, m := withMail(t, nil)
	signup(t, newWeb(t, base), "bob@example.com", roleConsumer, "")
	page := newWeb(t, base)
	forgot(t, page, "bob@example.com")
	link, code := linkAndCode(t, m.next(t, "reset"))

	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	var e map[string]string
	if c := page.do("POST", "/api/v1/password/code", map[string]string{"email": "bob@example.com", "code": wrong}, &e); c != 400 || !strings.Contains(e["error"], "wrong or has expired") {
		t.Fatalf("a wrong code: %d %v", c, e)
	}
	if c := page.do("POST", "/api/v1/password/code", map[string]string{"email": "bob@example.com", "code": "12a456"}, nil); c != 400 {
		t.Fatalf("letters in the code: %d", c)
	}
	// Typed as people type it: spaces are fine.
	var got map[string]string
	if c := page.do("POST", "/api/v1/password/code", map[string]string{"email": "BOB@example.com", "code": code[:3] + " " + code[3:]}, &got); c != 200 || got["token"] == "" {
		t.Fatalf("the right code: %d %v", c, got)
	}
	// The code is used up, and the emailed link with it: the new token works.
	if c := page.do("POST", "/api/v1/password/code", map[string]string{"email": "bob@example.com", "code": code}, nil); c != 400 {
		t.Fatalf("the code a second time: %d", c)
	}
	if c := page.do("POST", "/api/v1/password/look", map[string]string{"token": link}, nil); c != 404 {
		t.Fatalf("the emailed link after the code: %d", c)
	}
	if c := page.do("POST", "/api/v1/password/reset", map[string]string{"token": got["token"], "password": "bob's new one"}, nil); c != 200 {
		t.Fatalf("reset with the code's token: %d", c)
	}
	m.next(t, "changed")

	// Five wrong codes end a request: even the right one fails after.
	olderResets(s, time.Hour)
	forgot(t, page, "bob@example.com")
	_, code = linkAndCode(t, m.next(t, "reset"))
	wrong = "000000"
	if code == wrong {
		wrong = "111111"
	}
	for range resetCodeTry {
		page.do("POST", "/api/v1/password/code", map[string]string{"email": "bob@example.com", "code": wrong}, nil)
	}
	if c := page.do("POST", "/api/v1/password/code", map[string]string{"email": "bob@example.com", "code": code}, nil); c == 200 {
		t.Fatal("the right code after five wrong ones")
	}
	// The code expires with the link.
	olderResets(s, time.Hour)
	forgot(t, page, "bob@example.com")
	_, code = linkAndCode(t, m.next(t, "reset"))
	s.db.Exec(`UPDATE password_resets SET expires_at = ?`, nowMS()-1)
	if c := page.do("POST", "/api/v1/password/code", map[string]string{"email": "bob@example.com", "code": code}, nil); c != 400 {
		t.Fatalf("an expired code: %d", c)
	}
}

func TestPasswordResetAnswersAlike(t *testing.T) {
	s, base, m := withMail(t, nil)
	signup(t, newWeb(t, base), "carol@example.com", roleConsumer, "")
	// An account made with Google has no password.
	s.db.Exec(`INSERT INTO users(id, email, name, pass_hash, role, created_at) VALUES('u-g', 'gina@example.com', 'Gina Lee', '', 'consumer', 0)`)
	page := newWeb(t, base)

	answer := func(email string) string {
		resp, err := http.Post(base+"/api/v1/password/forgot", "application/json", strings.NewReader(`{"email":"`+email+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.Status + " " + string(b)
	}
	// Whether or not there is an account, the answer is the same.
	if a, b := answer("carol@example.com"), answer("nobody@example.com"); a != b {
		t.Fatalf("answers differ:\n%s\n%s", a, b)
	}
	m.next(t, "reset")
	if x := m.next(t, "none"); x.To != "nobody@example.com" || linkRe.MatchString(x.Text) || codeRe.MatchString(x.Text) || !strings.Contains(x.Text, "/signup") {
		t.Fatalf("the no-account email has no way in, only sign-up:\n%s", x.Text)
	}
	forgot(t, page, "gina@example.com")
	if x := m.next(t, "set"); !strings.Contains(x.Text, "Hi Gina,") || !strings.Contains(x.Text, "has no password") {
		t.Fatalf("the no-password email:\n%s", x.Text)
	} else {
		token, _ := linkAndCode(t, x)
		var look map[string]any
		page.do("POST", "/api/v1/password/look", map[string]string{"token": token}, &look)
		if look["has_password"] != false {
			t.Fatalf("look: %v", look)
		}
		if c := page.do("POST", "/api/v1/password/reset", map[string]string{"token": token, "password": "gina's first one"}, nil); c != 200 {
			t.Fatalf("setting a first password: %d", c)
		}
		if x := m.next(t, "changed"); !strings.Contains(x.Subject, "added") {
			t.Fatalf("the email after a first password: %s", x.Subject)
		}
	}

	// A minute between emails to one address, 3 in 15 minutes: past that the
	// answer is the same and nothing goes.
	forgot(t, page, "carol@example.com")
	m.none(t, "asked again within a minute")
	olderResets(s, 2*time.Minute)
	forgot(t, page, "carol@example.com")
	m.next(t, "reset")
	olderResets(s, 2*time.Minute)
	forgot(t, page, "carol@example.com")
	m.next(t, "reset")
	olderResets(s, 2*time.Minute)
	forgot(t, page, "carol@example.com")
	m.none(t, "a fourth request in 15 minutes")

	// A new request ends the older ones.
	olderResets(s, time.Hour)
	forgot(t, page, "carol@example.com")
	first, _ := linkAndCode(t, m.next(t, "reset"))
	olderResets(s, 2*time.Minute)
	forgot(t, page, "carol@example.com")
	second, _ := linkAndCode(t, m.next(t, "reset"))
	if c := page.do("POST", "/api/v1/password/look", map[string]string{"token": first}, nil); c != 404 {
		t.Fatalf("the older link after a newer one: %d", c)
	}
	// Changing the password under Account ends the one under way too, and says so.
	carol := newWeb(t, base)
	carol.do("POST", "/api/v1/auth/login", map[string]string{"email": "carol@example.com", "password": "long enough"}, nil)
	if c := carol.do("PUT", "/api/v1/me/password", map[string]string{"current": "long enough", "password": leakedPassword}, nil); c != 400 {
		t.Fatalf("a leaked password under Account: %d", c)
	}
	if c := carol.do("PUT", "/api/v1/me/password", map[string]string{"current": "long enough", "password": "carol's new one"}, nil); c != 200 {
		t.Fatalf("changing it under Account: %d", c)
	}
	m.next(t, "changed")
	if c := page.do("POST", "/api/v1/password/look", map[string]string{"token": second}, nil); c != 404 {
		t.Fatalf("a link from before the change: %d", c)
	}

	// Refused outright: not an email address. And with no email, no resets.
	if c := page.do("POST", "/api/v1/password/forgot", map[string]string{"email": "carol"}, nil); c != 400 {
		t.Fatalf("not an address: %d", c)
	}
	var providers map[string]bool
	page.do("GET", "/api/v1/auth/providers", nil, &providers)
	s.mailer = nil
	if c := page.do("POST", "/api/v1/password/forgot", map[string]string{"email": "carol@example.com"}, nil); c != 503 || !providers["reset"] {
		t.Fatalf("no email on this server: %d (reset offered before: %v)", c, providers["reset"])
	}
}

func TestSigninWaitsAfterWrongPasswords(t *testing.T) {
	s, base, _ := withMail(t, func(c *Config) { c.ClientIPHeader = "X-Real-IP" })
	signup(t, newWeb(t, base), "dan@example.com", roleConsumer, "")
	from := func(ip string) *client {
		cl := newWeb(t, base)
		cl.header = map[string]string{"X-Real-IP": ip}
		return cl
	}
	login := func(cl *client, pw string) (int, string) {
		var e map[string]string
		code := cl.do("POST", "/api/v1/auth/login", map[string]string{"email": "dan@example.com", "password": pw}, &e)
		return code, e["error"]
	}
	attacker := from("203.0.113.5")
	for i := range 5 {
		if code, _ := login(attacker, "guess"); code != 401 {
			t.Fatalf("wrong password %d: %d", i+1, code)
		}
	}
	// The sixth try waits, even with the right password: a waiting try learns nothing.
	// The wait is counted from the fifth failure, so a slow machine (CI, -race)
	// may already be a few seconds into it.
	if code, msg := login(attacker, "long enough"); code != 429 || !regexp.MustCompile(`try again in (2\d|30) seconds`).MatchString(msg) {
		t.Fatalf("after five wrong passwords: %d %q", code, msg)
	}
	// The owner, elsewhere, isn't held up by someone else's guesses.
	if code, _ := login(from("198.51.100.7"), "long enough"); code != 200 {
		t.Fatalf("the owner from another address: %d", code)
	}
	// After the wait, one more wrong try doubles it.
	s.db.Exec(`UPDATE auth_failures SET at = at - 31000`)
	if code, _ := login(attacker, "guess"); code != 401 {
		t.Fatalf("after the wait: %d", code)
	}
	if code, msg := login(attacker, "long enough"); code != 429 || !regexp.MustCompile(`try again in (1 minute|5\d seconds)`).MatchString(msg) {
		t.Fatalf("the next wait: %d %q", code, msg)
	}
	// A right password, once allowed, clears that address's failures.
	s.db.Exec(`UPDATE auth_failures SET at = at - 61000`)
	if code, _ := login(attacker, "long enough"); code != 200 {
		t.Fatalf("the right password after the wait: %d", code)
	}
	if code, _ := login(attacker, "guess"); code != 401 {
		t.Fatalf("a wrong password after a right one: %d", code)
	}

	// Without a trusted visitor address, the email address alone counts, with
	// a larger allowance; an unknown address counts like a known one.
	_, base2, _ := withMail(t, nil)
	signup(t, newWeb(t, base2), "erin@example.com", roleConsumer, "")
	for _, email := range []string{"erin@example.com", "nobody@example.com"} {
		cl := newWeb(t, base2)
		for range 10 {
			cl.do("POST", "/api/v1/auth/login", map[string]string{"email": email, "password": "guess"}, nil)
		}
		if code := cl.do("POST", "/api/v1/auth/login", map[string]string{"email": email, "password": "long enough"}, nil); code != 429 {
			t.Fatalf("%s after ten wrong passwords: %d", email, code)
		}
	}
}

func TestResendMailer(t *testing.T) {
	var calls int
	var got struct{ auth, idem, body string }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, _ := io.ReadAll(r.Body)
		got.auth, got.idem, got.body = r.Header.Get("Authorization"), r.Header.Get("Idempotency-Key"), string(b)
		if calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
			io.WriteString(w, `{"statusCode":429,"name":"rate_limit_exceeded","message":"slow down"}`)
			return
		}
		io.WriteString(w, `{"id":"e-1"}`)
	}))
	defer srv.Close()
	r := &resendMailer{key: "re_test", from: "Meshly <no-reply@meshlycloud.com>", url: srv.URL, client: srv.Client()}
	if err := r.send(context.Background(), mail{ID: "pr-1", To: "a@example.com", Subject: "S", Text: "T", HTML: "<p>T</p>", Kind: "reset"}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || got.auth != "Bearer re_test" || got.idem != "pr-1" || !strings.Contains(got.body, `"to":["a@example.com"]`) {
		t.Fatalf("calls %d, %+v", calls, got)
	}
	// A refusal that won't change (a bad key, a domain not verified) isn't retried.
	calls = 0
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(403)
		io.WriteString(w, `{"statusCode":403,"name":"validation_error","message":"The meshlycloud.com domain is not verified."}`)
	}))
	defer bad.Close()
	r.url, r.client = bad.URL, bad.Client()
	if err := r.send(context.Background(), mail{ID: "pr-2", To: "a@example.com"}); err == nil || calls != 1 || !strings.Contains(err.Error(), "not verified") {
		t.Fatalf("a 403: %v after %d calls", err, calls)
	}
}

func TestBrowserOf(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36":                         "Chrome on Windows",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0":               "Edge on Windows",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1": "Safari on iOS",
		"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0":                                                                  "Firefox on Linux",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15":                   "Safari on macOS",
		"Go-http-client/1.1": "a program",
		"":                   "a browser",
	} {
		if got := browserOf(ua); got != want {
			t.Errorf("%q: %q, want %q", ua, got, want)
		}
	}
}

func TestWaitWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                                     "1 second",
		300 * time.Millisecond:                "1 second",
		1500 * time.Millisecond:               "2 seconds",
		29*time.Second + 200*time.Millisecond: "30 seconds",
		30 * time.Second:                      "30 seconds",
		59*time.Second + time.Millisecond:     "1 minute",
		61 * time.Second:                      "2 minutes",
		15 * time.Minute:                      "15 minutes",
	} {
		if got := waitWords(d); got != want {
			t.Errorf("waitWords(%v) = %q, want %q", d, got, want)
		}
	}
}
