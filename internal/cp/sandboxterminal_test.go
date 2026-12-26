package cp

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func TestSandboxTerminal(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the guest agent behind the fake tunnel runs on Linux")
	}
	s, base := newTestServer(t)
	sandboxRegistry(t, s)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	alice, bob := newWeb(t, base), newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	signup(t, bob, "bob@example.com", roleConsumer, "")
	var k, bk sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &k)
	bob.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "bob's"}, &bk)
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted)
VALUES ('m-sb', 'trusted-1', 'x', 4000, 8192, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	var e labErr
	var sb sandboxView
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "base"}, &sb); c != 201 {
		t.Fatalf("create: %d %+v", c, sb)
	}
	path := "/sandbox/v1/sandboxes/" + sb.ID + "/terminals"
	if c := sbCall(t, base, k.Key, "POST", path, nil, &e); c != 409 || e.Code != "not_ready" {
		t.Fatalf("a terminal while it starts: %d %+v", c, e)
	}
	s.placeLabs()
	sbReady(t, s, "m-sb", sb.ID)
	fakeSandboxTunnel(t, s, "m-sb")

	// Only its owner gets an address: with a key, or signed in.
	if c := sbCall(t, base, "", "POST", path, nil, &e); c != 401 {
		t.Fatalf("no key: %d %+v", c, e)
	}
	if c := sbCall(t, base, bk.Key, "POST", path, nil, &e); c != 404 {
		t.Fatalf("bob's key: %d %+v", c, e)
	}
	if c := bob.do("POST", "/api/v1/sandboxes/"+sb.ID+"/terminals", nil, nil); c != 404 {
		t.Fatalf("bob on the dashboard: %d", c)
	}
	if c := sbCall(t, base, k.Key, "POST", path, map[string]any{"cols": "wide"}, &e); c != 400 || e.Code != "invalid_request" {
		t.Fatalf("a bad body: %d %+v", c, e)
	}
	type address struct {
		URL       string `json:"url"`
		ExpiresAt string `json:"expires_at"`
	}
	ask := func(cols, rows int) address {
		t.Helper()
		var a address
		if c := sbCall(t, base, k.Key, "POST", path, map[string]any{"cols": cols, "rows": rows}, &a); c != 200 || !strings.HasPrefix(a.URL, "wss://cc.test/sandbox/v1/terminal?ticket=") {
			t.Fatalf("an address: %d %+v", c, a)
		}
		return a
	}
	// The test server's PUBLIC_URL is https://cc.test; the socket is here.
	socket := func(a address) string {
		return "ws" + strings.TrimPrefix(base, "http") + strings.TrimPrefix(a.URL, "wss://cc.test")
	}
	open := func(a address) *websocket.Conn {
		t.Helper()
		// From any page: the ticket is what counts.
		ws, res, err := websocket.DefaultDialer.Dial(socket(a), http.Header{"Origin": {"https://elsewhere.example"}})
		if err != nil {
			t.Fatalf("open: %v (%+v)", err, res)
		}
		t.Cleanup(func() { ws.Close() })
		return ws
	}
	send := func(ws *websocket.Conn, typ byte, payload string) {
		t.Helper()
		if err := ws.WriteMessage(websocket.BinaryMessage, append([]byte{typ}, payload...)); err != nil {
			t.Fatal(err)
		}
	}
	// read gathers what the shell prints until it has printed want, or
	// ended: then it answers the exit frame.
	read := func(ws *websocket.Conn, want string) (printed string, exit map[string]any) {
		t.Helper()
		var out strings.Builder
		ws.SetReadDeadline(time.Now().Add(15 * time.Second))
		for {
			_, msg, err := ws.ReadMessage()
			if err != nil {
				t.Fatalf("waiting for %q: %v, after %q", want, err, out.String())
			}
			switch {
			case len(msg) > 0 && msg[0] == proto.TermData:
				out.Write(msg[1:])
				if want != "" && strings.Contains(out.String(), want) {
					return out.String(), nil
				}
			case len(msg) > 0 && msg[0] == proto.TermExit:
				json.Unmarshal(msg[1:], &exit)
				return out.String(), exit
			}
		}
	}

	a := ask(120, 40)
	if exp, err := time.Parse(time.RFC3339, a.ExpiresAt); err != nil || time.Until(exp) > time.Minute+time.Second || time.Until(exp) < 50*time.Second {
		t.Fatalf("it lasts a minute: %s %v", a.ExpiresAt, err)
	}
	var who string
	s.db.QueryRow(`SELECT who FROM sandbox_tickets WHERE sandbox_id = ?`, sb.ID).Scan(&who)
	if who != "key "+k.Prefix {
		t.Fatalf("who asked: %q", who)
	}
	ws := open(a)
	// A login shell at the size asked for, that resizes.
	send(ws, proto.TermData, "stty size; echo at-$((6*7))\n")
	if got, _ := read(ws, "at-42"); !strings.Contains(got, "40 120") {
		t.Fatalf("its first size: %q", got)
	}
	send(ws, proto.TermResize, `{"cols": 90, "rows": 30}`)
	send(ws, proto.TermData, "stty size; echo at-$((7*7))\n")
	if got, _ := read(ws, "at-49"); !strings.Contains(got, "30 90") {
		t.Fatalf("after a resize: %q", got)
	}
	// A ticket works once.
	if _, res, err := websocket.DefaultDialer.Dial(socket(a), nil); err == nil || res == nil || res.StatusCode != 403 {
		t.Fatalf("a used ticket: %v %+v", err, res)
	}
	send(ws, proto.TermData, "exit 3\n")
	if _, exit := read(ws, ""); exit == nil || exit["code"] != float64(3) {
		t.Fatalf("the shell's end: %+v", exit)
	}

	// The dashboard's, for its person, with no body.
	var d address
	if c := alice.do("POST", "/api/v1/sandboxes/"+sb.ID+"/terminals", nil, &d); c != 200 || !strings.HasPrefix(d.URL, "wss://cc.test/sandbox/v1/terminal?ticket=") {
		t.Fatalf("the dashboard's address: %d %+v", c, d)
	}
	s.db.QueryRow(`SELECT who FROM sandbox_tickets WHERE sandbox_id = ? ORDER BY expires_at DESC LIMIT 1`, sb.ID).Scan(&who)
	if who != "alice@example.com" {
		t.Fatalf("who asked on the dashboard: %q", who)
	}
	ws = open(d)
	send(ws, proto.TermData, "echo on-the-$((1+1))nd\n")
	read(ws, "on-the-2nd")

	// An address for a sandbox that then ends doesn't open.
	late := ask(80, 24)
	// When the sandbox ends, its open terminal says so.
	if c := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/sandboxes/"+sb.ID, nil, nil); c != 204 {
		t.Fatalf("delete: %d", c)
	}
	s.agentTunnels().get("m-sb").Close() // its machine ends the VM, and the stream with it
	if _, exit := read(ws, ""); exit == nil || exit["reason"] != "The sandbox was ended." {
		t.Fatalf("the end, in the terminal: %+v", exit)
	}
	if _, res, err := websocket.DefaultDialer.Dial(socket(late), nil); err == nil || res == nil || res.StatusCode != 410 {
		t.Fatalf("an address for an ended sandbox: %v %+v", err, res)
	}
	if c := sbCall(t, base, k.Key, "POST", path, nil, &e); c != 410 || e.Code != "gone" {
		t.Fatalf("a terminal for an ended sandbox: %d %+v", c, e)
	}
}
