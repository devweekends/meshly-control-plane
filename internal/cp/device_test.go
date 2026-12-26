package cp

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Signing in a terminal in the browser (decision 0034).

type deviceStartView struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	Page       string `json:"verification_uri_complete"`
}

func startDevice(t *testing.T, base string, body map[string]any) (*client, deviceStartView) {
	t.Helper()
	term := newDesktop(t, base) // a terminal: no cookies, no account
	var st deviceStartView
	if code := term.do("POST", "/api/v1/device/start", body, &st); code != 200 || st.DeviceCode == "" || len(st.UserCode) != 9 {
		t.Fatalf("start: %d %+v", code, st)
	}
	return term, st
}

func poll(t *testing.T, term *client, st deviceStartView) map[string]any {
	t.Helper()
	var out map[string]any
	term.do("POST", "/api/v1/device/poll", map[string]string{"device_code": st.DeviceCode}, &out)
	return out
}

func TestDeviceLoginInTheBrowser(t *testing.T) {
	_, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")

	term, st := startDevice(t, base, map[string]any{"purpose": "login", "os": "Linux Mint 22 (x86_64)"})
	if !strings.HasSuffix(st.Page, "/activate?code="+st.UserCode) {
		t.Fatalf("page: %s", st.Page)
	}
	if out := poll(t, term, st); out["status"] != "pending" {
		t.Fatalf("before anyone answered: %v", out)
	}
	// Nobody signed in may look or answer.
	if code := newWeb(t, base).do("GET", "/api/v1/device/"+st.UserCode, nil, nil); code != 401 {
		t.Fatalf("a stranger looked: %d", code)
	}
	// The code works as people type it.
	typed := strings.ToLower(strings.ReplaceAll(st.UserCode, "-", ""))
	var shown deviceRequest
	if code := alice.do("GET", "/api/v1/device/"+typed, nil, &shown); code != 200 || shown.Purpose != "login" || shown.OS != "Linux Mint 22 (x86_64)" {
		t.Fatalf("show: %d %+v", code, shown)
	}
	if code := alice.do("POST", "/api/v1/device/"+st.UserCode, map[string]bool{"allow": true}, nil); code != 200 {
		t.Fatalf("allow: %d", code)
	}
	out := poll(t, term, st)
	token, _ := out["token"].(string)
	if out["status"] != "allowed" || token == "" || out["email"] != "alice@example.com" {
		t.Fatalf("after allowing: %v", out)
	}
	// The session works, as the CLI uses it.
	cli := newDesktop(t, base)
	cli.token = token
	var me struct{ User account }
	if code := cli.do("GET", "/api/v1/me", nil, &me); code != 200 || me.User.Email != "alice@example.com" {
		t.Fatalf("the session: %d %+v", code, me)
	}
	// Handed over once: asking again finds nothing, and so does answering again.
	if out := poll(t, term, st); out["status"] != "expired" || out["token"] != nil {
		t.Fatalf("a second poll: %v", out)
	}
	if code := alice.do("POST", "/api/v1/device/"+st.UserCode, map[string]bool{"allow": true}, nil); code != 404 {
		t.Fatalf("answering twice: %d", code)
	}

	// Denied: the terminal hears so, and gets nothing.
	term, st = startDevice(t, base, map[string]any{"purpose": "login"})
	alice.do("POST", "/api/v1/device/"+st.UserCode, map[string]bool{"allow": false}, nil)
	if out := poll(t, term, st); out["status"] != "denied" || out["token"] != nil {
		t.Fatalf("denied: %v", out)
	}
	// A made-up device code learns nothing.
	if out := poll(t, term, deviceStartView{DeviceCode: "nope"}); out["status"] != "expired" {
		t.Fatalf("a made-up code: %v", out)
	}
}

func TestDeviceJoinGivesAKey(t *testing.T) {
	s, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	term, st := startDevice(t, base, map[string]any{"purpose": "join", "name": "hp-mint", "cpu_milli": 2000, "mem_mb": 2048, "os": "Linux Mint 22 (x86_64)"})
	var shown deviceRequest
	if alice.do("GET", "/api/v1/device/"+st.UserCode, nil, &shown); shown.Name != "hp-mint" || shown.CPUMilli != 2000 || shown.MemMB != 2048 {
		t.Fatalf("show: %+v", shown)
	}
	alice.do("POST", "/api/v1/device/"+st.UserCode, map[string]bool{"allow": true}, nil)
	out := poll(t, term, st)
	key, _ := out["key"].(string)
	if out["status"] != "allowed" || !strings.HasPrefix(key, "ek_") || out["token"] != nil {
		t.Fatalf("join: %v", out)
	}
	var promised int
	s.db.QueryRow(`SELECT COUNT(*) FROM capacity WHERE name = 'hp-mint' AND cpu_milli = 2000 AND mem_mb = 2048`).Scan(&promised)
	if promised != 1 {
		t.Fatal("allowing a join should promise the computer's capacity")
	}
	// The key joins the machine, as any join key does.
	m := enroll(t, base, key, "hp-mint")
	if _, code := m.sync(proto.SyncRequest{}); code != 200 {
		t.Fatalf("the machine with that key: %d", code)
	}

	// In an organization, only its admin and the members who bring servers add one.
	bob := newWeb(t, base)
	signup(t, bob, "bob@lab.test", roleConsumer, "create:Lab")
	term, st = startDevice(t, base, map[string]any{"purpose": "join", "name": "lab-1", "cpu_milli": 1000, "mem_mb": 1024})
	if code := bob.do("POST", "/api/v1/device/"+st.UserCode, map[string]bool{"allow": true}, nil); code != 200 {
		t.Fatalf("the organization's admin allows: %d", code)
	}
	if out := poll(t, term, st); !strings.HasPrefix(out["key"].(string), "sk_") {
		t.Fatalf("an admin's computer joins with their server key: %v", out)
	}
	// Refused: an odd purpose, a join with no name.
	if code := newDesktop(t, base).do("POST", "/api/v1/device/start", map[string]any{"purpose": "admin"}, nil); code != 400 {
		t.Fatalf("purpose admin: %d", code)
	}
	if code := newDesktop(t, base).do("POST", "/api/v1/device/start", map[string]any{"purpose": "join"}, nil); code != 400 {
		t.Fatalf("a join with no name: %d", code)
	}
}

// The one-line installer comes with this server's address in it.
func TestInstallScript(t *testing.T) {
	_, base := newTestServer(t)
	resp, err := http.Get(base + "/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	script := string(b)
	if resp.StatusCode != 200 || !strings.HasPrefix(script, "#!/bin/sh") || strings.Contains(script, "__SERVER__") ||
		!strings.Contains(script, `SERVER="https://cc.test"`) || strings.Contains(script, "\r") ||
		strings.Contains(script, "brew install") { // a Mac needs no Homebrew: the app gets Lima itself
		t.Fatalf("install.sh: %d\n%.300s", resp.StatusCode, script)
	}
	// Each CPU's own build, on servers with no terminal too: a failed redirect
	// on a bare ":" ends dash, so it is tried in a subshell.
	for _, want := range []string{"x86_64 | amd64) ARCH=amd64", "aarch64 | arm64) ARCH=arm64", "/download/meshly-linux-$ARCH", "( : < /dev/tty )"} {
		if !strings.Contains(script, want) {
			t.Errorf("install.sh has no %q", want)
		}
	}
}
