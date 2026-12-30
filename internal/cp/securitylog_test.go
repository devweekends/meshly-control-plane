package cp

import (
	"strings"
	"testing"
	"time"
)

// The security log (decision 0055).

const chromeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

func from(t *testing.T, base, ip string) *client {
	cl := newWeb(t, base)
	cl.header = map[string]string{"X-Real-IP": ip, "User-Agent": chromeUA}
	return cl
}

func securityLog(t *testing.T, admin *client, query string) []secRow {
	t.Helper()
	var rows []secRow
	if code := admin.do("GET", "/api/v1/admin/security"+query, nil, &rows); code != 200 {
		t.Fatalf("security log%s: %d", query, code)
	}
	return rows
}

func kinds(rows []secRow) string {
	var k []string
	for _, r := range rows {
		k = append(k, r.Kind)
	}
	return strings.Join(k, ",")
}

func TestSecurityLogKeepsWhereAccountsCameFrom(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.ClientIPHeader = "X-Real-IP" })
	admin := from(t, base, "198.51.100.1")
	signup(t, admin, "admin@example.com", roleConsumer, "") // the first account runs the platform
	eve := from(t, base, "203.0.113.7")
	u := signup(t, eve, "eve@example.com", roleConsumer, "")

	login := func(cl *client, email, pw string) int {
		return cl.do("POST", "/api/v1/auth/login", map[string]string{"email": email, "password": pw}, nil)
	}
	if code := login(from(t, base, "203.0.113.8"), "eve@example.com", "wrong guess"); code != 401 {
		t.Fatalf("wrong password: %d", code)
	}
	if code := login(from(t, base, "203.0.113.8"), "nobody@example.com", "whatever"); code != 401 {
		t.Fatalf("no such account: %d", code)
	}
	if code := login(from(t, base, "203.0.113.9"), "eve@example.com", "long enough"); code != 200 {
		t.Fatalf("right password: %d", code)
	}

	rows := securityLog(t, admin, "?user="+u.ID)
	if got := kinds(rows); got != "signin,signin_failed,signup" {
		t.Fatalf("eve's rows, newest first: %s", got)
	}
	if r := rows[2]; r.IP != "203.0.113.7" || r.Method != "password" || r.Client != "web" || r.Email != "eve@example.com" ||
		r.UserAgent != chromeUA || r.Browser == "" {
		t.Fatalf("sign-up row: %+v", r)
	}
	if r := rows[1]; r.IP != "203.0.113.8" || r.Detail != "wrong password" {
		t.Fatalf("failed row: %+v", r)
	}
	if rows[0].IP != "203.0.113.9" {
		t.Fatalf("sign-in row: %+v", rows[0])
	}

	// A failed sign-in to an address with no account keeps a key for the
	// address, never the address itself.
	byIP := securityLog(t, admin, "?ip=203.0.113.8")
	if len(byIP) != 2 || byIP[0].UserID != "" || byIP[0].Detail != "no account with this email" {
		t.Fatalf("rows from 203.0.113.8: %+v", byIP)
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM security_events WHERE email_key <> '' AND user_id = ''`).Scan(&n)
	var leaked int
	s.db.QueryRow(`SELECT count(*) FROM security_events WHERE strpos(detail || email_key || user_agent, 'nobody@') > 0`).Scan(&leaked)
	if n != 1 || leaked != 0 {
		t.Fatalf("rows for unknown addresses: %d, with the address in them: %d", n, leaked)
	}

	// The People page shows where each person signed up and last signed in.
	var people []struct {
		ID         string `json:"id"`
		SignupIP   string `json:"signup_ip"`
		LastIP     string `json:"last_ip"`
		LastSignin int64  `json:"last_signin"`
	}
	if code := admin.do("GET", "/api/v1/admin/users", nil, &people); code != 200 {
		t.Fatalf("people: %d", code)
	}
	found := false
	for _, p := range people {
		if p.ID == u.ID {
			found = p.SignupIP == "203.0.113.7" && p.LastIP == "203.0.113.9" && p.LastSignin > 0
		}
	}
	if !found {
		t.Fatalf("eve on the People page: %+v", people)
	}

	// Only platform admins read it.
	if code := eve.do("GET", "/api/v1/admin/security", nil, nil); code != 403 {
		t.Fatalf("eve reads the security log: %d", code)
	}
}

func TestSecurityLogKeepsAccountChanges(t *testing.T) {
	_, base := newTestServerWith(t, func(c *Config) { c.ClientIPHeader = "X-Real-IP" })
	admin := from(t, base, "198.51.100.1")
	signup(t, admin, "admin@example.com", roleConsumer, "")
	bob := from(t, base, "203.0.113.20")
	u := signup(t, bob, "bob@example.com", roleConsumer, "")

	if code := bob.do("PUT", "/api/v1/me/password", map[string]string{"current": "nope", "password": "another long one"}, nil); code != 403 {
		t.Fatalf("wrong current password: %d", code)
	}
	if code := bob.do("PUT", "/api/v1/me/password", map[string]string{"current": "long enough", "password": "another long one"}, nil); code != 200 {
		t.Fatalf("new password: %d", code)
	}
	if code := admin.do("PUT", "/api/v1/admin/users", map[string]any{"user_id": u.ID, "role": roleProvider, "admin": true}, nil); code != 200 {
		t.Fatalf("admin changes bob: %d", code)
	}
	// Saying the same again changes nothing, so it adds no rows.
	admin.do("PUT", "/api/v1/admin/users", map[string]any{"user_id": u.ID, "role": roleProvider, "admin": true}, nil)

	rows := securityLog(t, admin, "?user="+u.ID)
	if got := kinds(rows); got != "admin_granted,role_changed,password_changed,signin_failed,signup" {
		t.Fatalf("bob's rows, newest first: %s", got)
	}
	if rows[0].Detail != "by admin@example.com" || rows[0].IP != "198.51.100.1" ||
		rows[1].Detail != "consumer to provider, by admin@example.com" {
		t.Fatalf("changes by the admin: %+v %+v", rows[0], rows[1])
	}
}

// With nothing in front that vouches for addresses, a visitor's own headers
// are not believed: the log records no address rather than a made-up one.
func TestSecurityLogBelievesNoVisitorHeaders(t *testing.T) {
	_, base := newTestServer(t)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	liar := newWeb(t, base)
	liar.header = map[string]string{"X-Forwarded-For": "1.2.3.4", "X-Real-IP": "1.2.3.4"}
	u := signup(t, liar, "liar@example.com", roleConsumer, "")
	rows := securityLog(t, admin, "?user="+u.ID)
	if len(rows) != 1 || rows[0].IP != "" {
		t.Fatalf("rows: %+v", rows)
	}
}

func TestSecurityLogForgetsAfterAYear(t *testing.T) {
	s, base := newTestServer(t)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	old := time.Now().Add(-securityLogKeep - time.Hour).UnixMilli()
	s.db.Exec(`INSERT INTO security_events(at, user_id, kind) VALUES(?, 'u-old', 'signin')`, old)
	s.securityPruned.Store(0) // due now
	signup(t, newWeb(t, base), "new@example.com", roleConsumer, "")
	var n int
	s.db.QueryRow(`SELECT count(*) FROM security_events WHERE user_id = 'u-old'`).Scan(&n)
	if n != 0 {
		t.Fatalf("a row older than a year is still there")
	}
}
