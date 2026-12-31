package cp

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

// The preview links' shape: a preview's name never passes for a VPS's, and
// a VPS's never for a preview's.
func TestPreviewLinkShape(t *testing.T) {
	p, err := parseLinkURL("https://{port}-{name}.meshlycloud.com/")
	if err != nil {
		t.Fatal(err)
	}
	name := newPreviewName()
	if !regexp.MustCompile(`^sbx[a-z0-9]{29}$`).MatchString(name) || name == newPreviewName() {
		t.Fatalf("a preview's name: %q", name)
	}
	if got, port, ok := p.matchPreview("5173-" + name + ".meshlycloud.com"); !ok || got != name || port != 5173 {
		t.Fatalf("a preview's host: %q %d %v", got, port, ok)
	}
	if _, _, ok := p.match("5173-" + name + ".meshlycloud.com"); ok {
		t.Fatal("a preview's host passed for a VPS link")
	}
	for _, h := range []string{"5173-box.meshlycloud.com", "5173-sbxshort.meshlycloud.com", "5173-" + name + "x.meshlycloud.com",
		"70000-" + name + ".meshlycloud.com", "5173-" + strings.ToUpper(name) + ".meshlycloud.com", name + ".meshlycloud.com"} {
		if _, _, ok := p.matchPreview(h); ok {
			t.Fatalf("%s passed for a preview", h)
		}
	}
	if u := p.url(name, 8080); u != "https://8080-"+name+".meshlycloud.com/" {
		t.Fatalf("a preview's link: %s", u)
	}
	// The name comes first in some shapes.
	q, _ := parseLinkURL("http://{name}--{port}.links.test:8443/")
	if got, port, ok := q.matchPreview(name + "--3000.links.test"); !ok || got != name || port != 3000 {
		t.Fatalf("name first: %q %d %v", got, port, ok)
	}
}

// Preview links (decision 0062): a sandbox's shared port gets a link that
// carries visits to it through its machine's tunnel and its guest agent,
// WebSockets too; plain-words pages when nothing answers, while it is
// paused, and once its port is closed or it ended; machines whose guest
// agent can't dial, and platforms without links, refuse.
func TestSandboxPreviews(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the guest agent behind the fake tunnel runs on Linux")
	}
	s, base := newTestServerWith(t, func(c *Config) { c.VPSLinkURL = "http://{port}-{name}.links.test/" })
	sandboxRegistry(t, s)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	alice, bob := newWeb(t, base), newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	signup(t, bob, "bob@example.com", roleConsumer, "")
	var k, bk sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &k)
	bob.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "bob's"}, &bk)
	ak := k.Key
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted, sandbox_pause)
VALUES ('m-sb', 'trusted-1', 'x', 4000, 4096, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE, TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	fakeSandboxTunnel(t, s, "m-sb")
	var e labErr
	var sb sandboxView
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{}, &sb); c != 201 {
		t.Fatalf("create: %d %+v", c, sb)
	}
	previews := "/sandbox/v1/sandboxes/" + sb.ID + "/previews"
	if c := sbCall(t, base, ak, "POST", previews, map[string]any{"port": 8080}, &e); c != 409 || e.Code != "not_ready" {
		t.Fatalf("a preview while it starts: %d %+v", c, e)
	}
	s.placeLabs()
	sbReady(t, s, "m-sb", sb.ID)
	if c := sbCall(t, base, ak, "POST", previews, map[string]any{"port": 8080}, &e); c != 409 || e.Code != "not_supported" || !strings.Contains(e.Error, "update") {
		t.Fatalf("a preview on a machine that can't: %d %+v", c, e)
	}
	s.db.Exec(`UPDATE machines SET sandbox_preview = TRUE WHERE id = 'm-sb'`)
	var info struct {
		Previews        bool `json:"previews"`
		PreviewMachines int  `json:"preview_machines"`
	}
	if alice.do("GET", "/api/v1/sandbox-info", nil, &info); !info.Previews || info.PreviewMachines != 1 {
		t.Fatalf("the dashboard's info: %+v", info)
	}
	for _, bad := range []map[string]any{{"port": 0}, {"port": 70000}, {"port": 80, "allow": []string{"not an address"}}} {
		if c := sbCall(t, base, ak, "POST", previews, bad, &e); c != 400 || e.Code != "invalid_request" {
			t.Fatalf("%v: %d %+v", bad, c, e)
		}
	}
	if c := sbCall(t, base, ak, "POST", previews, map[string]any{"port": 80, "allow": []string{"203.0.113.7"}}, &e); c != 409 || e.Code != "not_supported" {
		t.Fatalf("an allow list where visitors' addresses aren't known: %d %+v", c, e)
	}

	// The program in the sandbox (the fake guest agent is this process, so
	// the sandbox's loopback is this machine's): says what it was asked, and
	// echoes a WebSocket.
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			for {
				typ, msg, err := c.ReadMessage()
				if err != nil {
					return
				}
				c.WriteMessage(typ, append([]byte("echo "), msg...))
			}
		}
		io.WriteString(w, "host="+r.Host+" fwd-host="+r.Header.Get("X-Forwarded-Host")+" path="+r.URL.Path)
	}))
	defer app.Close()
	port := app.Listener.Addr().(*net.TCPAddr).Port
	var p sandboxPreview
	if c := sbCall(t, base, ak, "POST", previews, map[string]any{"port": port}, &p); c != 200 || p.Port != port ||
		!regexp.MustCompile(`^http://`+strconv.Itoa(port)+`-sbx[a-z0-9]{29}\.links\.test/$`).MatchString(p.URL) || p.Dev {
		t.Fatalf("share: %d %+v", c, p)
	}
	host := strings.TrimSuffix(strings.TrimPrefix(p.URL, "http://"), "/")
	visit := func(host, path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", base+path, nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := visit(host, "/some/page"); code != 200 || body != "host="+host+" fwd-host="+host+" path=/some/page" {
		t.Fatalf("through the preview: %d %q", code, body)
	}
	// Shared again: the same link; a dev server sees localhost.
	var p2 sandboxPreview
	if c := sbCall(t, base, ak, "POST", previews, map[string]any{"port": port, "dev": true}, &p2); c != 200 || p2.URL != p.URL || !p2.Dev {
		t.Fatalf("share again as a dev server: %d %+v", c, p2)
	}
	if _, body := visit(host, "/"); body != fmt.Sprintf("host=localhost:%d fwd-host=%s path=/", port, host) {
		t.Fatalf("a dev server's host: %q", body)
	}
	// A WebSocket, through the same link.
	h := http.Header{}
	h.Set("Host", host)
	wsc, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+"/ws", h)
	if err != nil {
		t.Fatalf("websocket: %v", err)
	}
	wsc.WriteMessage(websocket.TextMessage, []byte("hi"))
	if _, msg, err := wsc.ReadMessage(); err != nil || string(msg) != "echo hi" {
		t.Fatalf("websocket echo: %q %v", msg, err)
	}
	wsc.Close()
	// The sandbox shows its previews, to its owner only.
	if c := sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+sb.ID, nil, &sb); c != 200 || len(sb.Previews) != 1 || sb.Previews[0].URL != p.URL {
		t.Fatalf("the sandbox's previews: %d %+v", c, sb.Previews)
	}
	var list struct{ Previews []sandboxPreview }
	if c := sbCall(t, base, ak, "GET", previews, nil, &list); c != 200 || len(list.Previews) != 1 || !list.Previews[0].Dev {
		t.Fatalf("the list: %d %+v", c, list)
	}
	var mine []sandboxView
	if alice.do("GET", "/api/v1/sandboxes", nil, &mine); len(mine) != 1 || len(mine[0].Previews) != 1 {
		t.Fatalf("the dashboard's list: %+v", mine)
	}
	if c := sbCall(t, base, bk.Key, "POST", previews, map[string]any{"port": 22}, &e); c != 404 {
		t.Fatalf("someone else shares a port: %d", c)
	}
	if c := sbCall(t, base, bk.Key, "DELETE", previews+"/"+strconv.Itoa(port), nil, &e); c != 404 {
		t.Fatalf("someone else closes a preview: %d", c)
	}

	// Shared, but nothing answers on it.
	l, _ := net.Listen("tcp4", "127.0.0.1:0")
	idle := l.Addr().(*net.TCPAddr).Port
	l.Close()
	var p3 sandboxPreview
	if c := alice.do("POST", "/api/v1/sandboxes/"+sb.ID+"/previews", map[string]any{"port": idle}, &p3); c != 200 {
		t.Fatalf("share from the dashboard: %d", c)
	}
	host3 := strings.TrimSuffix(strings.TrimPrefix(p3.URL, "http://"), "/")
	if code, body := visit(host3, "/"); code != 502 || !strings.Contains(body, fmt.Sprintf("Nothing answers on port %d of this sandbox", idle)) {
		t.Fatalf("nothing answers: %d %s", code, body)
	}
	// Another port in a real preview's link, and a made-up name: no preview.
	if code, body := visit(strings.Replace(host, strconv.Itoa(port), strconv.Itoa(idle), 1), "/"); code != 404 || !strings.Contains(body, "No preview here") {
		t.Fatalf("a preview's name with another port: %d %s", code, body)
	}
	if code, _ := visit(fmt.Sprintf("%d-sbx%s.links.test", port, strings.Repeat("a", 29)), "/"); code != 404 {
		t.Fatalf("a made-up name: %d", code)
	}
	// Ten ports at most.
	for i := 0; i < sandboxMaxPreviews-2; i++ {
		if c := sbCall(t, base, ak, "POST", previews, map[string]any{"port": 9000 + i}, &e); c != 200 {
			t.Fatalf("preview %d: %d %+v", i+3, c, e)
		}
	}
	if c := sbCall(t, base, ak, "POST", previews, map[string]any{"port": 9999}, &e); c != 409 || e.Code != "conflict" {
		t.Fatalf("an eleventh preview: %d %+v", c, e)
	}
	// Closed: gone at once; shared again, a new link.
	if c := alice.do("DELETE", "/api/v1/sandboxes/"+sb.ID+"/previews/"+strconv.Itoa(idle), nil, nil); c != 204 {
		t.Fatalf("close from the dashboard: %d", c)
	}
	if code, _ := visit(host3, "/"); code != 404 {
		t.Fatalf("after closing: %d", code)
	}
	if c := sbCall(t, base, ak, "DELETE", previews+"/"+strconv.Itoa(idle), nil, &e); c != 404 || e.Code != "not_found" {
		t.Fatalf("close again: %d %+v", c, e)
	}
	var p4 sandboxPreview
	if sbCall(t, base, ak, "POST", previews, map[string]any{"port": idle}, &p4); p4.URL == "" || p4.URL == p3.URL {
		t.Fatalf("shared again: %+v (was %s)", p4, p3.URL)
	}

	// Paused: a page that says so, and the link stays.
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/pause", nil, &sb); c != 200 || len(sb.Previews) != sandboxMaxPreviews {
		t.Fatalf("pause: %d %+v", c, sb)
	}
	if code, body := visit(host, "/"); code != 503 || !strings.Contains(body, "paused") {
		t.Fatalf("paused: %d %s", code, body)
	}
	// Ended: no preview, and the names go.
	if c := sbCall(t, base, ak, "DELETE", "/sandbox/v1/sandboxes/"+sb.ID, nil, nil); c != 204 {
		t.Fatalf("end: %d", c)
	}
	if code, _ := visit(host, "/"); code != 404 {
		t.Fatalf("after it ended: %d", code)
	}
	if c := sbCall(t, base, ak, "POST", previews, map[string]any{"port": 8080}, &e); c != 410 || e.Code != "gone" {
		t.Fatalf("a preview of an ended sandbox: %d %+v", c, e)
	}
	s.reapLabs()
	var left int
	s.db.QueryRow(`SELECT COUNT(*) FROM sandbox_previews`).Scan(&left)
	if left != 0 {
		t.Fatalf("%d previews of an ended sandbox are kept", left)
	}
}

// A platform without links gives sandboxes no previews.
func TestSandboxPreviewsOff(t *testing.T) {
	s, base := newTestServer(t)
	sandboxRegistry(t, s)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var k sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &k)
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted, sandbox_preview)
VALUES ('m-sb', 'trusted-1', 'x', 4000, 4096, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE, TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	var sb sandboxView
	sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{}, &sb)
	s.placeLabs()
	sbReady(t, s, "m-sb", sb.ID)
	var e labErr
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/previews", map[string]any{"port": 8080}, &e); c != 409 || e.Code != "not_supported" ||
		!strings.Contains(e.Error, "VPS_LINK_URL") {
		t.Fatalf("a preview without links: %d %+v", c, e)
	}
	var list struct{ Previews []sandboxPreview }
	if c := sbCall(t, base, k.Key, "GET", "/sandbox/v1/sandboxes/"+sb.ID+"/previews", nil, &list); c != 200 || list.Previews == nil || len(list.Previews) != 0 {
		t.Fatalf("the list: %d %+v", c, list)
	}
}
