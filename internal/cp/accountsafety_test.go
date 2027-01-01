package cp

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

var linkToken = regexp.MustCompile(`#token=([A-Za-z0-9_-]+)`)

func tokenIn(t *testing.T, m mail) string {
	t.Helper()
	f := linkToken.FindStringSubmatch(m.Text)
	if f == nil {
		t.Fatalf("no link in: %s", m.Text)
	}
	return f[1]
}

// meOf is /api/v1/me; its code is 401 once signed out.
func meOf(cl *client) (account, credits, int) {
	var v struct {
		User    account `json:"user"`
		Credits credits `json:"credits"`
	}
	code := cl.do("GET", "/api/v1/me", nil, &v)
	return v.User, v.Credits, code
}

// loginAs signs in with a password, for a fresh client.
func loginAs(t *testing.T, base, email, pw string) (*client, int, string) {
	t.Helper()
	cl := newWeb(t, base)
	var out struct{ Error string }
	code := cl.do("POST", "/api/v1/auth/login", map[string]string{"email": email, "password": pw}, &out)
	return cl, code, out.Error
}

// A password sign-up gets its credits when the emailed link is confirmed, once.
func TestWelcomeCreditsWaitForTheEmail(t *testing.T) {
	s, base, m := withMail(t, nil)
	ann := newWeb(t, base)
	if u := signup(t, ann, "ann@example.com", roleConsumer, ""); !u.CreditsHeld {
		t.Fatalf("credits not held: %+v", u)
	}
	first := tokenIn(t, m.next(t, "email-confirm"))
	if _, c, code := meOf(ann); code != 200 || c.Balance != 0 {
		t.Fatalf("before confirming: %d, %v credits", code, c.Balance)
	}
	// Asked again at once: wait. A minute later: a new link, and the old one is dead.
	if code := ann.do("POST", "/api/v1/me/email/confirm", nil, nil); code != 429 {
		t.Errorf("asked twice in a minute: %d", code)
	}
	s.db.Exec(`UPDATE email_links SET created_at = created_at - 61000`)
	if code := ann.do("POST", "/api/v1/me/email/confirm", nil, nil); code != 200 {
		t.Fatalf("asked again: %d", code)
	}
	second := tokenIn(t, m.next(t, "email-confirm"))
	elsewhere := newWeb(t, base) // the link opened on a phone that isn't signed in
	confirm := func(token string, out any) int {
		return elsewhere.do("POST", "/api/v1/email/confirm", map[string]string{"token": token}, out)
	}
	for _, bad := range []string{first, "", "nonsense"} {
		if code := confirm(bad, nil); code != 404 {
			t.Errorf("token %q: %d, want 404", bad, code)
		}
	}
	// Looking at it, as a mail scanner might, changes nothing.
	var look struct {
		Email  string
		Change bool
	}
	if code := elsewhere.do("POST", "/api/v1/email/look", map[string]string{"token": second}, &look); code != 200 || look.Email != "ann@example.com" || look.Change {
		t.Fatalf("look: %d %+v", code, look)
	}
	if _, c, _ := meOf(ann); c.Balance != 0 {
		t.Fatal("looking gave the credits")
	}
	var wg sync.WaitGroup
	codes := make([]int, 6)
	for i := range codes { // pressed many times at once
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = newWeb(t, base).do("POST", "/api/v1/email/confirm", map[string]string{"token": second}, nil)
		}()
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == 200 {
			ok++
		}
	}
	if u, c, _ := meOf(ann); ok != 1 || u.CreditsHeld || c.Balance != float64(welcomeMC)/1000 {
		t.Fatalf("%v; then %+v with %v credits", codes, u, c.Balance)
	}
	// It doesn't vouch for the address the way Google does (emailconfirm.go).
	var verified bool
	s.db.QueryRow(`SELECT email_verified FROM users WHERE email = 'ann@example.com'`).Scan(&verified)
	if verified {
		t.Error("a pressed link let other sign-ins join the account")
	}
	if code := ann.do("POST", "/api/v1/me/email/confirm", nil, nil); code != 409 {
		t.Errorf("nothing left to confirm: %d", code)
	}
	// An expired link, and an organization's account, which has no credits.
	bob := newWeb(t, base)
	signup(t, bob, "bob@example.com", roleConsumer, "")
	late := tokenIn(t, m.next(t, "email-confirm"))
	s.db.Exec(`UPDATE email_links SET expires_at = 1`)
	if code := confirm(late, nil); code != 404 {
		t.Errorf("an expired link: %d", code)
	}
	if u := signup(t, newWeb(t, base), "org@example.com", "", "create:Uni"); u.CreditsHeld {
		t.Error("an organization's account waits for credits it never gets")
	}
}

// Resetting the password by email proves the address too; without email on
// the server the credits come at once.
func TestWelcomeCreditsOtherWays(t *testing.T) {
	s, base, m := withMail(t, nil)
	signup(t, newWeb(t, base), "ann@example.com", roleConsumer, "")
	page := newWeb(t, base)
	page.do("POST", "/api/v1/password/forgot", map[string]string{"email": "ann@example.com"}, nil)
	token := tokenIn(t, m.next(t, "reset"))
	if code := page.do("POST", "/api/v1/password/reset", map[string]string{"token": token, "password": "another good one"}, nil); code != 200 {
		t.Fatalf("reset: %d", code)
	}
	if u, c, _ := meOf(page); u.CreditsHeld || c.Balance != float64(welcomeMC)/1000 {
		t.Errorf("after a reset: %+v, %v", u, c.Balance)
	}
	s.mailer = nil
	bob := newWeb(t, base)
	signup(t, bob, "bob@example.com", roleConsumer, "")
	if u, c, _ := meOf(bob); u.CreditsHeld || c.Balance != float64(welcomeMC)/1000 {
		t.Errorf("without email: %+v, %v", u, c.Balance)
	}
}

func TestSignupLimit(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.ClientIPHeader, c.SignupsPerHour = "X-Real-IP", 3 })
	try := func(ip, email string) (int, string) {
		cl := newWeb(t, base)
		cl.header = map[string]string{"X-Real-IP": ip}
		var out struct{ Error string }
		code := cl.do("POST", "/api/v1/auth/signup", signupBody(email, roleConsumer, ""), &out)
		return code, out.Error
	}
	// Sent at the same moment, three get through, not all.
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[int]int{}
	for i := range 9 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := try("203.0.113.7", "p"+string(rune('a'+i))+"@example.com")
			mu.Lock()
			got[code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if got[200] != 3 || got[429] != 6 {
		t.Fatalf("nine at once: %v", got)
	}
	if code, msg := try("203.0.113.7", "q@example.com"); code != 429 || !strings.Contains(msg, "try again in") {
		t.Errorf("the next: %d %q", code, msg)
	}
	if code, _ := try("203.0.113.8", "r@example.com"); code != 200 {
		t.Errorf("another address: %d", code)
	}
	// A try that makes no account takes no place; an IPv6 /64 is one network.
	for range 5 {
		if code, _ := try("2001:db8:1:2::1", "r@example.com"); code != 409 {
			t.Fatalf("an address in use: %d", code)
		}
	}
	for i, ip := range []string{"2001:db8:1:2::1", "2001:db8:1:2:aaaa::9", "2001:db8:1:2::77", "2001:db8:1:2::3"} {
		want := 200
		if i == 3 {
			want = 429
		}
		if code, _ := try(ip, "six"+string(rune('a'+i))+"@example.com"); code != want {
			t.Errorf("%s: %d, want %d", ip, code, want)
		}
	}
	// An hour later there is room again.
	s.db.Exec(`UPDATE auth_failures SET at = at - 3600001`)
	if code, _ := try("203.0.113.7", "s@example.com"); code != 200 {
		t.Errorf("an hour later: %d", code)
	}
}

// Suspending stops everything a person runs and every way in, deletes
// nothing, and restoring brings back what it stopped.
func TestSuspend(t *testing.T) {
	s, base, _ := withMail(t, func(c *Config) { c.MailReplyTo = "support@example.com" })
	admin, bad := newWeb(t, base), newWeb(t, base)
	boss := signup(t, admin, "admin@example.com", roleConsumer, "")
	u := signup(t, bad, "bad@example.com", roleConsumer, "")
	s.db.Exec(`INSERT INTO credit_ledger(user_id, delta_mc, reason, kind, at) VALUES(?, 9000000, 'x', 'grant', 1)`, u.ID)
	if code := bad.do("POST", "/api/v1/deployments", map[string]any{"name": "phish", "image": "docker.io/library/nginx:1.27", "port": 80, "size": "small", "mode": "spot"}, nil); code/100 != 2 {
		t.Fatalf("an app: %d", code)
	}
	now := nowMS()
	s.db.Exec(`INSERT INTO vps(id, name, image, cpu_milli, mem_mb, units, created_by, created_at, updated_at) VALUES('v-1','box','img',250,256,1,?,?,?),('v-2','off','img',250,256,1,?,?,?)`, u.ID, now, now, u.ID, now, now)
	s.db.Exec(`UPDATE vps SET power = 'off', state = 'stopped' WHERE id = 'v-2'`) // off by its owner: stays off
	for _, l := range [][2]string{{"sb-live", "ready"}, {"sb-paused", "stopped"}} {
		s.db.Exec(`INSERT INTO lab_sessions(id, learner, lab_slug, spec, mem_mb, state, idle_seconds, created_at, expires_at, last_active_at, kind, owner_id, payer_id)
VALUES(?,?,'base','[]',256,?,0,?,?,?,'sandbox',?,?)`, l[0], l[0], l[1], now, now+1e7, now, u.ID, u.ID)
	}
	key := sandboxKeyPrefix + strings.Repeat("k", 40)
	s.db.Exec(`INSERT INTO sandbox_keys(key_hash, prefix, user_id, name, created_at) VALUES(?, 'sbk_kk', ?, 'k', ?)`, hashToken(key), u.ID, now)
	api := func() int {
		req, _ := http.NewRequest("GET", base+"/sandbox/v1/sandboxes", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := api(); code != 200 {
		t.Fatalf("the sandbox key before: %d", code)
	}
	suspend := "/api/v1/admin/users/" + u.ID + "/suspend"
	why := map[string]string{"reason": "phishing"}
	for name, c := range map[string]struct {
		cl   *client
		path string
		body any
		want int
	}{
		"not an admin": {bad, suspend, why, 403}, "no reason": {admin, suspend, map[string]string{}, 400},
		"themself": {admin, "/api/v1/admin/users/" + boss.ID + "/suspend", why, 409}, "nobody": {admin, "/api/v1/admin/users/u-none/suspend", why, 404},
	} {
		if code := c.cl.do("POST", c.path, c.body, nil); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
	}
	if code := admin.do("POST", suspend, why, nil); code != 200 {
		t.Fatalf("suspend: %d", code)
	}
	state := func() string {
		var app, held, box, off, live, paused string
		s.db.QueryRow(`SELECT state, held FROM workloads WHERE name = 'phish'`).Scan(&app, &held)
		s.db.QueryRow(`SELECT power FROM vps WHERE id = 'v-1'`).Scan(&box)
		s.db.QueryRow(`SELECT power FROM vps WHERE id = 'v-2'`).Scan(&off)
		s.db.QueryRow(`SELECT state FROM lab_sessions WHERE id = 'sb-live'`).Scan(&live)
		s.db.QueryRow(`SELECT state FROM lab_sessions WHERE id = 'sb-paused'`).Scan(&paused)
		return strings.Join([]string{app, held, box, off, live, paused}, " ")
	}
	stopped := "paused suspended off off ended stopped"
	if got := state(); got != stopped {
		t.Fatalf("after suspending: %s, want %s", got, stopped)
	}
	// Having credits doesn't bring it back, and what comes back is stopped again.
	s.db.Exec(`UPDATE workloads SET state = 'active', held = '' WHERE name = 'phish'`)
	if err := s.billingOnce(nowMS()); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != stopped {
		t.Errorf("a billing round later: %s", got)
	}
	if _, _, code := meOf(bad); code != 401 {
		t.Errorf("their session: %d", code)
	}
	if code := api(); code != 401 {
		t.Errorf("their sandbox key: %d", code)
	}
	if _, code, msg := loginAs(t, base, "bad@example.com", "long enough"); code != 403 || !strings.Contains(msg, "phishing") || !strings.Contains(msg, "support@example.com") {
		t.Errorf("signing in: %d %q", code, msg)
	}
	if _, code, msg := loginAs(t, base, "bad@example.com", "a wrong one"); code != 401 || strings.Contains(msg, "suspended") {
		t.Errorf("a wrong password learns something: %d %q", code, msg)
	}
	var d deploymentView
	if admin.do("GET", "/api/v1/deployments/phish", nil, &d); d.Status != "paused" || !strings.Contains(d.Detail, "suspended") {
		t.Errorf("the admin sees %q: %q", d.Status, d.Detail)
	}
	if code := admin.do("POST", "/api/v1/vps/box/power", map[string]string{"action": "start"}, nil); code != 409 {
		t.Errorf("starting their VPS: %d", code)
	}
	if code := admin.do("DELETE", suspend, nil, nil); code != 200 {
		t.Fatalf("restore: %d", code)
	}
	if got, want := state(), "active  on off ended stopped"; got != want {
		t.Errorf("after restoring: %s, want %s", got, want)
	}
	if _, code, _ := loginAs(t, base, "bad@example.com", "long enough"); code != 200 {
		t.Errorf("signing in again: %d", code)
	}
	var kinds []string
	for _, k := range s.ids(`SELECT kind FROM security_events WHERE user_id = ? AND kind IN ('suspended', 'restored') ORDER BY id`, u.ID) {
		kinds = append(kinds, k)
	}
	if strings.Join(kinds, " ") != "suspended restored" {
		t.Errorf("security log: %v", kinds)
	}
}

// A job's schedule goes on, but its runs are skipped.
func TestSuspendedJobsSkip(t *testing.T) {
	s, base := newTestServer(t)
	signup(t, newWeb(t, base), "admin@example.com", roleConsumer, "")
	cl := newWeb(t, base)
	u := signup(t, cl, "bad@example.com", roleConsumer, "")
	s.db.Exec(`INSERT INTO jobs(id, name, image, cpu_milli, mem_mb, units, owner, created_by, created_at) VALUES('j-1','nightly','img',250,256,1,'',?,1)`, u.ID)
	s.db.Exec(`UPDATE users SET suspended_at = 1 WHERE id = ?`, u.ID)
	j, err := scanJob(s.db.QueryRow(`SELECT ` + jobCols + jobFrom + ` WHERE j.id = 'j-1'`))
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := s.db.Begin()
	defer tx.Rollback()
	out, _, err := s.launch(tx, j, "schedule", 0, "", nowMS())
	if err != nil || out.state != runSkipped || out.note != suspendedNote {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestChangeNameAndEmail(t *testing.T) {
	s, base, m := withMail(t, nil)
	signup(t, newWeb(t, base), "taken@example.com", roleConsumer, "")
	ann := newWeb(t, base)
	signup(t, ann, "ann@example.com", roleConsumer, "")
	s.db.Exec(`DELETE FROM email_links`)
	if code := ann.do("PUT", "/api/v1/me/name", map[string]string{"name": " Ann Lee "}, nil); code != 200 {
		t.Fatalf("name: %d", code)
	}
	if code := ann.do("PUT", "/api/v1/me/name", map[string]string{"name": " "}, nil); code != 400 {
		t.Errorf("an empty name: %d", code)
	}
	ask := func(email, pw string) int {
		return ann.do("PUT", "/api/v1/me/email", map[string]string{"email": email, "password": pw}, nil)
	}
	for _, c := range []struct {
		email, pw string
		want      int
	}{{"nope", "long enough", 400}, {"ann@example.com", "long enough", 400}, {"new@example.com", "wrong one", 403}, {"taken@example.com", "long enough", 409}} {
		if code := ask(c.email, c.pw); code != c.want {
			t.Errorf("%s: %d, want %d", c.email, code, c.want)
		}
	}
	// Asked, told the old address, and cancelled by a change of password.
	token := func() string {
		t.Helper()
		link, notice := mail{}, mail{}
		for range 2 {
			x := m.next2(t)
			if x.Kind == "email-change" {
				link = x
			} else {
				notice = x
			}
		}
		if link.To != "new@example.com" || notice.To != "ann@example.com" {
			t.Fatalf("link to %q, notice to %q", link.To, notice.To)
		}
		return tokenIn(t, link)
	}
	if code := ask("new@example.com", "long enough"); code != 200 {
		t.Fatalf("ask: %d", code)
	}
	old := token()
	var v signinsView
	if ann.do("GET", "/api/v1/me/sign-in", nil, &v); v.NewEmail != "new@example.com" {
		t.Errorf("under way: %+v", v)
	}
	if u, _, _ := meOf(ann); u.Email != "ann@example.com" || u.Name != "Ann Lee" {
		t.Errorf("changed too early: %+v", u)
	}
	ann.do("PUT", "/api/v1/me/password", map[string]string{"current": "long enough", "password": "a newer password"}, nil)
	m.next(t, "changed")
	if code := ann.do("POST", "/api/v1/email/confirm", map[string]string{"token": old}, nil); code != 404 {
		t.Errorf("after the password changed: %d", code)
	}
	s.db.Exec(`UPDATE email_links SET created_at = created_at - 61000`)
	if code := ask("new@example.com", "a newer password"); code != 200 {
		t.Fatalf("ask again: %d", code)
	}
	var done struct {
		Change bool `json:"change"`
		Added  bool `json:"credits_added"`
	}
	if code := newWeb(t, base).do("POST", "/api/v1/email/confirm", map[string]string{"token": token()}, &done); code != 200 || !done.Change || !done.Added {
		t.Fatalf("confirm: %d %+v", code, done)
	}
	if n := m.next(t, "email-notice"); n.To != "ann@example.com" {
		t.Errorf("the old address wasn't told: %s", n.To)
	}
	if u, c, _ := meOf(ann); u.Email != "new@example.com" || c.Balance != float64(welcomeMC)/1000 {
		t.Errorf("after: %+v %v", u, c.Balance)
	}
	if _, code, _ := loginAs(t, base, "new@example.com", "a newer password"); code != 200 {
		t.Errorf("signing in with the new address: %d", code)
	}
}

// next2 is the next email of any kind but a sign-up's.
func (m *memMailer) next2(t *testing.T) mail {
	t.Helper()
	select {
	case x := <-m.sent:
		if x.Kind == "email-confirm" {
			return m.next2(t)
		}
		return x
	case <-time.After(5 * time.Second):
		t.Fatal("no email")
	}
	return mail{}
}

func TestDevices(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.ClientIPHeader = "X-Real-IP" })
	ann := newWeb(t, base)
	ann.header = map[string]string{"X-Real-IP": "203.0.113.7", "User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"}
	signup(t, ann, "ann@example.com", roleConsumer, "")
	signup(t, newWeb(t, base), "bob@example.com", roleConsumer, "")
	phone, _, _ := loginAs(t, base, "ann@example.com", "long enough")
	tablet, _, _ := loginAs(t, base, "ann@example.com", "long enough")
	list := func(cl *client) (out []sessionView) {
		cl.do("GET", "/api/v1/me/sessions", nil, &out)
		return out
	}
	all := list(ann)
	if len(all) != 3 {
		t.Fatalf("%d devices: %+v", len(all), all)
	}
	for _, v := range all {
		if v.Current && (v.IP != "203.0.113.7" || !strings.Contains(v.Browser, "Chrome") || v.Seen == 0) {
			t.Errorf("this device: %+v", v)
		}
	}
	var here, there string
	for _, v := range list(phone) {
		if v.Current {
			there = v.ID
		}
	}
	for _, v := range all {
		if v.Current {
			here = v.ID
		}
	}
	if code := ann.do("DELETE", "/api/v1/me/sessions/"+here, nil, nil); code != 409 {
		t.Errorf("ending this one: %d", code)
	}
	if code := ann.do("DELETE", "/api/v1/me/sessions/"+there, nil, nil); code != 200 {
		t.Errorf("ending the phone: %d", code)
	}
	if _, _, code := meOf(phone); code != 401 {
		t.Errorf("the phone: %d", code)
	}
	var bobs string
	s.db.QueryRow(`SELECT LEFT(token_hash, 16) FROM sessions s JOIN users u ON u.id = s.user_id WHERE u.email = 'bob@example.com'`).Scan(&bobs)
	if code := ann.do("DELETE", "/api/v1/me/sessions/"+bobs, nil, nil); code != 404 {
		t.Errorf("ending someone else's: %d", code)
	}
	if code := ann.do("DELETE", "/api/v1/me/sessions/others", nil, nil); code != 200 {
		t.Errorf("ending the others: %d", code)
	}
	if _, _, code := meOf(tablet); code != 401 || len(list(ann)) != 1 {
		t.Errorf("the tablet: %d; left: %d", code, len(list(ann)))
	}
}

// Deleting an account leaves nothing that names the person, in any table.
func TestDeleteAccount(t *testing.T) {
	s, base, m := withMail(t, nil)
	admin, ann := newWeb(t, base), newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	u := signup(t, ann, "ann.secret@example.com", roleConsumer, "")
	s.db.Exec(`UPDATE users SET name = 'Ann Secret' WHERE id = ?`, u.ID)
	s.db.Exec(`INSERT INTO credit_ledger(user_id, delta_mc, reason, kind, at) VALUES(?, 9000000, 'x', 'grant', 1)`, u.ID)
	if code := ann.do("POST", "/api/v1/deployments", map[string]any{"name": "shop", "image": "docker.io/library/nginx:1.27", "port": 80, "size": "small", "mode": "spot",
		"env": map[string]string{"OWNER": "ann.secret@example.com"}}, nil); code/100 != 2 {
		t.Fatalf("an app: %d", code)
	}
	now := nowMS()
	for _, q := range []string{
		`INSERT INTO vps(id, name, image, cpu_milli, mem_mb, units, created_by, created_at, updated_at, protected) VALUES('v-1','box','img',250,256,1,$1,1,1,TRUE)`,
		`INSERT INTO vps_events(vps_id, at, what) SELECT 'v-1', 1, 'created by ann.secret@example.com' WHERE $1 <> ''`,
		`INSERT INTO jobs(id, name, image, cpu_milli, mem_mb, units, owner, created_by, created_at) VALUES('j-1','nightly','img',250,256,1,'ann.secret@example.com',$1,1)`,
		`INSERT INTO machines(id, name, token_hash, owner_id, cpu_milli, mem_mb, status, last_seen, created_at, public_ip) VALUES('m-1','ann-secret-laptop','h',$1,1000,1024,'online',1,1,'198.51.100.9')`,
		`INSERT INTO sandbox_volumes(id, owner_id, name, size_mb, created_at) VALUES('sv-1',$1,'data',100,1)`,
		`INSERT INTO use_case_requests(id, email, need, user_id, created_at) VALUES('uc-1','ann.secret@example.com','help',$1,1)`,
		`INSERT INTO payments(id, user_id, method, state, credits, amount_minor, currency, reference, created_at, paid_at) VALUES('p-1',$1,'bank','paid',100,1000,'PKR','MSH-1',1,1)`,
		`INSERT INTO sign_ins(provider, subject, user_id, label, created_at) VALUES('google','g-1',$1,'ann.secret@example.com',1)`,
	} {
		if _, err := s.db.Exec(q, u.ID); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.db.Exec(`INSERT INTO lab_sessions(id, learner, lab_slug, spec, mem_mb, state, idle_seconds, created_at, expires_at, last_active_at, kind, owner_id, payer_id, metadata)
VALUES('sb-1','sb-1','base','[]',256,'stopped',0,?,?,?,'sandbox',?,?,'{"for":"ann.secret@example.com"}')`, now, now+1e7, now, u.ID, u.ID)

	// The download first: whole, valid, and without anyone else's.
	resp, err := ann.c.Get(base + "/api/v1/me/data")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var data map[string]json.RawMessage
	if err := json.Unmarshal(b, &data); err != nil || len(data) != len(dataParts)+1 {
		t.Fatalf("the data: %v, %d parts of %d\n%s", err, len(data), len(dataParts)+1, b)
	}
	for _, want := range []string{"Ann Secret", `"shop"`, `"box"`, `"nightly"`, "ann-secret-laptop", "MSH-1", `"1970-01-01T00:00:00Z"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the data lacks %s", want)
		}
	}
	if strings.Contains(string(b), "admin@example.com") || strings.Contains(string(b), "pbkdf2") {
		t.Error("the data holds someone else's, or a password's hash")
	}

	del := func(cl *client, email, pw string) int {
		return cl.do("DELETE", "/api/v1/me", map[string]string{"email": email, "password": pw}, nil)
	}
	for _, c := range []struct {
		why, email, pw string
		want           int
	}{{"no email typed", "", "long enough", 400}, {"a wrong password", u.Email, "wrong", 403}} {
		if code := del(ann, c.email, c.pw); code != c.want {
			t.Errorf("%s: %d, want %d", c.why, code, c.want)
		}
	}
	if code := del(admin, "admin@example.com", "long enough"); code != 409 {
		t.Errorf("the only admin: %d", code)
	}
	s.db.Exec(`UPDATE payments SET state = 'waiting', claimed_at = 1 WHERE id = 'p-1'`)
	if code := del(ann, u.Email, "long enough"); code != 409 {
		t.Errorf("with a payment being checked: %d", code)
	}
	s.db.Exec(`UPDATE payments SET state = 'paid' WHERE id = 'p-1'`)
	if code := del(ann, u.Email, "long enough"); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if x := m.next(t, "deleted"); x.To != u.Email {
		t.Errorf("told %s", x.To)
	}
	if _, _, code := meOf(ann); code != 401 {
		t.Errorf("still signed in: %d", code)
	}
	if left := findEverywhere(t, s, "secret"); len(left) > 0 {
		t.Errorf("still names them: %v", left)
	}
	var live int
	s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM workloads WHERE created_by = $1 AND state <> 'removed') + (SELECT COUNT(*) FROM vps WHERE created_by = $1 AND state <> 'deleted')
 + (SELECT COUNT(*) FROM jobs WHERE created_by = $1 AND state <> 'removed') + (SELECT COUNT(*) FROM machines WHERE owner_id = $1 AND status <> 'removed')
 + (SELECT COUNT(*) FROM lab_sessions WHERE owner_id = $1 AND state <> 'ended') + (SELECT COUNT(*) FROM sandbox_volumes WHERE owner_id = $1 AND deleted_at = 0)`, u.ID).Scan(&live)
	if live != 0 {
		t.Errorf("%d of their things are left", live)
	}
	// The payment is kept, for the books, with nobody's name.
	var pays []paymentView
	if code := admin.do("GET", "/api/v1/admin/payments?state=all", nil, &pays); code != 200 || len(pays) != 1 {
		t.Errorf("payments: %d %+v", code, pays)
	}
	// The same address may come back, without a second gift.
	again := newWeb(t, base)
	signup(t, again, u.Email, roleConsumer, "")
	again.do("POST", "/api/v1/email/confirm", map[string]string{"token": tokenIn(t, m.next(t, "email-confirm"))}, nil)
	if a, c, _ := meOf(again); a.CreditsHeld || c.Balance != 0 {
		t.Errorf("a second welcome: %+v %v", a, c.Balance)
	}
}

// findEverywhere lists the tables with a row that holds text.
func findEverywhere(t *testing.T, s *Server, text string) (out []string) {
	t.Helper()
	for _, table := range s.ids(`SELECT table_name::text FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`) {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM "`+table+`" x WHERE x::text ILIKE ?`, "%"+text+"%").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			out = append(out, table)
		}
	}
	return out
}

// An organization's last admin hands over first; its last person may go.
func TestDeleteAccountInAnOrganization(t *testing.T) {
	s, base := newTestServer(t)
	signup(t, newWeb(t, base), "admin@example.com", roleConsumer, "")
	boss, member := newWeb(t, base), newWeb(t, base)
	signup(t, boss, "boss@uni.edu", "", "create:Secret Uni")
	signup(t, member, "member@uni.edu", "", "invite:"+orgOf(t, boss).InviteURL)
	del := func(cl *client, email string) int {
		return cl.do("DELETE", "/api/v1/me", map[string]string{"email": email, "password": "long enough"}, nil)
	}
	if code := del(boss, "boss@uni.edu"); code != 409 {
		t.Errorf("the only admin of others: %d", code)
	}
	if code := del(member, "member@uni.edu"); code != 200 {
		t.Errorf("a member: %d", code)
	}
	if code := del(boss, "boss@uni.edu"); code != 200 {
		t.Errorf("the last person: %d", code)
	}
	if left := findEverywhere(t, s, "uni"); len(left) > 0 {
		t.Errorf("still named in %v", left)
	}
}

// A day of an app is one line, its standby included; purchases keep their own.
func TestCreditHistoryByTheDay(t *testing.T) {
	s, base := newTestServer(t)
	ann := newWeb(t, base)
	u := signup(t, ann, "ann@example.com", roleConsumer, "")
	s.db.Exec(`DELETE FROM credit_ledger`)
	day := time.Now().UTC().AddDate(0, 0, -2).Truncate(24 * time.Hour)
	add := func(at time.Time, mc int64, reason, kind string) {
		s.db.Exec(`INSERT INTO credit_ledger(user_id, lease_id, delta_mc, reason, kind, at) VALUES(?, 'l', ?, ?, ?, ?)`, u.ID, mc, reason, kind, at.UnixMilli())
	}
	for i := range 300 {
		add(day.Add(time.Duration(i)*time.Minute), -1000, "ran shop ("+proto.RolePrimary+")", "usage")
		add(day.Add(time.Duration(i)*time.Minute), -250, "ran shop (standby)", "usage")
	}
	add(day.Add(25*time.Hour), -1000, "ran shop (primary)", "usage")
	add(day.Add(2*time.Hour), 5000, "bought 5 credits", "purchase")
	add(day.Add(3*time.Hour), 5000, "bought 5 credits", "purchase")
	add(day.AddDate(0, 0, -60), -1000, "ran old (primary)", "usage")
	get := func(q string) (out []ledgerEntry) {
		var v struct{ Ledger []ledgerEntry }
		if code := ann.do("GET", "/api/v1/credits"+q, nil, &v); code != 200 {
			t.Fatalf("credits: %d", code)
		}
		return v.Ledger
	}
	got := get("")
	if len(got) != 4 || got[0].Delta != -1 || got[1].Delta != -375 || got[1].Reason != "ran shop" || got[1].Since != day.UnixMilli() || got[2].Delta != 5 || got[2].Since != 0 {
		t.Fatalf("%+v", got)
	}
	// In Karachi (UTC+5) a day is another five hours.
	if k := get("?tz=Asia/Karachi"); len(k) != 4 || k[1].Delta != -375 {
		t.Errorf("Karachi: %+v", k)
	}
	if b := get("?tz=No/Where'"); len(b) != 4 {
		t.Errorf("an unknown zone: %+v", b)
	}
}
