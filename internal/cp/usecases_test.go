package cp

import (
	"fmt"
	"strings"
	"testing"
)

// The front page's form: anyone sends one, only the platform admin reads them,
// with the email to answer to.
func TestUseCaseRequests(t *testing.T) {
	_, base := newTestServer(t)
	admin, member := newWeb(t, base), newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	signup(t, member, "carol@example.com", roleConsumer, "")
	visitor := newWeb(t, base)

	const path, all = "/api/v1/use-cases", "/api/v1/admin/use-cases"
	ask := func(cl *client, email, need string) int {
		t.Helper()
		return cl.do("POST", path, map[string]string{"email": email, "need": need}, nil)
	}
	for _, bad := range []struct{ email, need string }{
		{"", "GPU machines for our course"}, {"not an email", "GPU machines for our course"}, {"dan@example.com", "  hi  "},
		{"dan@example.com", strings.Repeat("a", maxNeed+1)}, {"dan@example.com", "a need with \x00 in it"},
	} {
		if code := ask(visitor, bad.email, bad.need); code != 400 {
			t.Fatalf("%q %.20q: %d, want 400", bad.email, bad.need, code)
		}
	}
	if code := ask(visitor, " Dan@Example.com ", "GPU machines\r\nfor our course"); code != 201 {
		t.Fatalf("a visitor's request: %d", code)
	}
	if code := ask(member, "carol@example.com", "A private registry for our team"); code != 201 {
		t.Fatalf("a member's request: %d", code)
	}
	if code := ask(visitor, "carol@example.com", "Someone else typing Carol's address"); code != 201 {
		t.Fatalf("a request with a member's address: %d", code)
	}

	for who, cl := range map[string]*client{"a visitor": visitor, "a member": member} {
		if code := cl.do("GET", all, nil, nil); code != 401 && code != 403 {
			t.Fatalf("%s reads the requests: %d", who, code)
		}
	}
	var list []useCaseRequest
	if code := admin.do("GET", all+"?state=new", nil, &list); code != 200 || len(list) != 3 {
		t.Fatalf("the admin's list: %d %+v", code, list)
	}
	by := map[string]useCaseRequest{}
	for _, x := range list {
		by[x.Need] = x
	}
	dan, carol, typed := by["GPU machines\nfor our course"], by["A private registry for our team"], by["Someone else typing Carol's address"]
	if dan.Email != "dan@example.com" || dan.Member || dan.State != "new" || dan.Created == 0 {
		t.Fatalf("the visitor's request: %+v", dan)
	}
	if !carol.Member || typed.Member {
		t.Fatalf("who was signed in: %+v %+v", carol, typed)
	}

	if code := member.do("PUT", all+"/"+dan.ID, map[string]string{"state": "done"}, nil); code != 403 {
		t.Fatalf("a member marks one done: %d", code)
	}
	if code := admin.do("PUT", all+"/"+dan.ID, map[string]string{"state": "gone"}, nil); code != 400 {
		t.Fatalf("an unknown state: %d", code)
	}
	if code := admin.do("PUT", all+"/"+dan.ID, map[string]string{"state": "done"}, nil); code != 200 {
		t.Fatalf("done: %d", code)
	}
	if code := admin.do("DELETE", all+"/"+typed.ID, nil, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if code := admin.do("DELETE", all+"/"+typed.ID, nil, nil); code != 404 {
		t.Fatalf("delete twice: %d", code)
	}
	if admin.do("GET", all+"?state=new", nil, &list); len(list) != 1 || list[0].ID != carol.ID {
		t.Fatalf("still new: %+v", list)
	}
	if admin.do("GET", all, nil, &list); len(list) != 2 || list[0].ID != carol.ID || list[1].State != "done" || list[1].Done == 0 {
		t.Fatalf("all, new first: %+v", list)
	}
}

// Past a few requests an hour, an address and a visitor wait.
func TestUseCaseRequestLimits(t *testing.T) {
	_, base := newTestServerWith(t, func(c *Config) { c.ClientIPHeader = "X-Real-IP" })
	from := func(ip string) *client {
		cl := newWeb(t, base)
		cl.header = map[string]string{"X-Real-IP": ip}
		return cl
	}
	ask := func(cl *client, email string) int {
		return cl.do("POST", "/api/v1/use-cases", map[string]string{"email": email, "need": "Machines for a weekend course"}, nil)
	}
	for i := range 3 {
		if code := ask(from(fmt.Sprintf("192.0.2.%d", i+1)), "eve@example.com"); code != 201 {
			t.Fatalf("request %d: %d", i+1, code)
		}
	}
	if code := ask(from("192.0.2.9"), "eve@example.com"); code != 429 {
		t.Fatalf("a fourth for one address: %d", code)
	}
	busy := from("198.51.100.7")
	for i := range 10 {
		if code := ask(busy, fmt.Sprintf("p%d@example.com", i)); code != 201 {
			t.Fatalf("visitor's request %d: %d", i+1, code)
		}
	}
	if code := ask(busy, "one-more@example.com"); code != 429 {
		t.Fatalf("an eleventh from one visitor: %d", code)
	}
	if code := ask(from("203.0.113.5"), "one-more@example.com"); code != 201 {
		t.Fatalf("another visitor: %d", code)
	}
}
