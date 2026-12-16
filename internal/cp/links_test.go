package cp

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/andydunstall/yamux"
	"github.com/gorilla/websocket"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/tunnel"
)

func TestParseLinkURL(t *testing.T) {
	p, err := parseLinkURL("https://{port}-{name}.meshlycloud.com/")
	if err != nil || p == nil {
		t.Fatal(err)
	}
	for host, want := range map[string]struct {
		name string
		port int
		ok   bool
	}{
		"5173-box.meshlycloud.com":         {"box", 5173, true},
		"80-my-box-2.meshlycloud.com":      {"my-box-2", 80, true},
		"5173-box.evil.com":                {"", 0, false},
		"box.meshlycloud.com":              {"", 0, false},
		"99999-box.meshlycloud.com":        {"", 0, false}, // not a port
		"5173-Box.meshlycloud.com":         {"", 0, false}, // hosts are matched lower case
		"5173-1box.meshlycloud.com":        {"", 0, false}, // a VPS name starts with a letter
		"x.5173-box.meshlycloud.com":       {"", 0, false},
		"5173-box-.meshlycloud.com":        {"", 0, false},
		"0-box.meshlycloud.com":            {"", 0, false},
		"5173-box.meshlycloud.com.evil.io": {"", 0, false},
	} {
		name, port, ok := p.match(host)
		if ok != want.ok || name != want.name || port != want.port {
			t.Errorf("match(%q) = %q %d %v, want %+v", host, name, port, ok, want)
		}
	}
	if got := p.url("box", 5173); got != "https://5173-box.meshlycloud.com/" {
		t.Fatalf("url: %s", got)
	}
	q, _ := parseLinkURL("http://{name}-p{port}.localhost:9080")
	if name, port, ok := q.match("box-p8080.localhost"); !ok || name != "box" || port != 8080 || q.url("box", 8080) != "http://box-p8080.localhost:9080/" {
		t.Fatalf("name first: %q %d %v %s", name, port, ok, q.url("box", 8080))
	}
	for _, bad := range []string{"https://meshlycloud.com/{port}/{name}", "https://{name}.meshlycloud.com/", "ftp://{port}-{name}.x/", "{port}-{name}"} {
		if _, err := parseLinkURL(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	if p, err := parseLinkURL(""); p != nil || err != nil {
		t.Fatal("empty is off")
	}
}

// A failed visit says why in words its visitor can act on.
func TestLinkErrorText(t *testing.T) {
	tg := linkTarget{name: "box", port: 5173}
	for why, want := range map[string]string{
		"nothing answers on port 5173 inside box": "Nothing answers on port 5173 of box",
		"unknown session kind port":               "This site's machine needs an update",
		`net/http: HTTP/1.x transport connection broken: malformed HTTP response "SSH-2.0-OpenSSH_9.6"`: "Port 5173 of box isn't a website",
		// The same SSH server, when its greeting arrives before the visit
		// is sent (CI saw this on 2026-12-14).
		"readLoopPeekFailLocked: %!w(<nil>)":                                                  "Port 5173 of box isn't a website",
		"readLoopPeekFailLocked: read tcp 127.0.0.1:1->127.0.0.1:2: connection reset by peer": "This site can't be reached right now",
		"its machine has no tunnel open right now: try again in a few seconds":                "This site can't be reached right now",
	} {
		if title, _ := linkErrorText(tg, why); title != want {
			t.Errorf("%q: %q, want %q", why, title, want)
		}
	}
}

// linkAgentTunnel is machine m's agent for VPS links: a port stream reaches
// addrs[port] (a program in the VPS, here a test server), or is refused as
// an agent refuses a port nothing answers on.
func linkAgentTunnel(t *testing.T, srv *Server, base string, m *agentClient, vpsID string, addrs map[int]string) {
	t.Helper()
	h := http.Header{}
	h.Set("Authorization", "Bearer "+m.token)
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+proto.TunnelPath, h)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := yamux.Client(tunnel.Conn(ws), tunnel.Yamux())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	go func() {
		for {
			st, err := sess.Accept()
			if err != nil {
				return
			}
			go func() {
				defer st.Close()
				var open proto.TunnelOpen
				if tunnel.ReadLine(st, &open) != nil {
					return
				}
				addr, ok := addrs[open.Port]
				if open.VPS != vpsID || open.Op != proto.TunnelPort || !ok {
					tunnel.WriteLine(st, proto.TunnelReply{Error: "nothing answers on that port inside box"})
					return
				}
				c, err := net.Dial("tcp", addr)
				if err != nil {
					tunnel.WriteLine(st, proto.TunnelReply{Error: err.Error()})
					return
				}
				tunnel.WriteLine(st, proto.TunnelReply{OK: true})
				go func() { io.Copy(c, st); c.Close() }()
				io.Copy(st, c)
			}()
		}
	}()
	for i := 0; i < 100 && !srv.agentTunnels().Connected(m.id); i++ {
		time.Sleep(10 * time.Millisecond)
	}
}

// A shared port's link (decision 0036): only once shared, carried to the
// port through its machine's tunnel with the visitor's host (or localhost,
// for a dev server), WebSockets too; plain-words pages when nothing answers,
// when it is switched off, or once it isn't shared any more.
func TestVPSLinks(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.VPSLinkURL = "http://{port}-{name}.links.test/" })
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	m.sync(proto.SyncRequest{})
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	dave := newDesktop(t, base)
	signup(t, dave, "dave@example.com", roleConsumer, "")
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "image": "ubuntu-24.04", "size": "medium"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	s.assignOnce()
	var id string
	s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning,
		Listening: []proto.ListenPort{{Port: 5173, Loopback: true}, {Port: 22}}}}})

	// The program inside: says what it was asked, and echoes a WebSocket.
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
		io.WriteString(w, "host="+r.Host+" fwd-host="+r.Header.Get("X-Forwarded-Host")+" proto="+r.Header.Get("X-Forwarded-Proto")+
			" path="+r.URL.Path+" for="+r.Header.Get("X-Forwarded-For"))
	}))
	defer app.Close()
	// And a program that isn't a website: it greets as an SSH server does.
	banner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer banner.Close()
	go func() {
		for {
			c, err := banner.Accept()
			if err != nil {
				return
			}
			io.WriteString(c, "SSH-2.0-OpenSSH_9.6\r\n")
			c.Close()
		}
	}()
	linkAgentTunnel(t, s, base, m, id, map[int]string{5173: app.Listener.Addr().String(), 2222: banner.Addr().String()})

	visit := func(host, path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", base+path, nil)
		req.Host = host
		req.Header.Set("X-Forwarded-For", "198.51.100.7")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if code, body := visit("5173-box.links.test", "/"); code != 404 || !strings.Contains(body, "No link here") {
		t.Fatalf("not shared yet: %d %s", code, body)
	}
	var v vpsView
	if code := carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 5173}, &v); code != 200 || v.Ports == nil ||
		len(v.Ports.Links) != 1 || v.Ports.Links[0].URL != "http://5173-box.links.test/" || !v.Ports.On || len(v.Ports.Listening) != 2 {
		t.Fatalf("share: %d %+v", code, v.Ports)
	}
	if code := dave.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 22}, nil); code != 404 {
		t.Fatalf("someone else shared a port: %d", code)
	}
	if code, body := visit("5173-box.links.test", "/some/page"); code != 200 ||
		body != "host=5173-box.links.test fwd-host=5173-box.links.test proto=http path=/some/page for=198.51.100.7" {
		t.Fatalf("through the link: %d %q", code, body)
	}
	// A dev server sees localhost.
	if code := carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 5173, "dev": true}, nil); code != 200 {
		t.Fatalf("dev: %d", code)
	}
	if _, body := visit("5173-box.links.test", "/"); !strings.HasPrefix(body, "host=localhost:5173 fwd-host=5173-box.links.test ") {
		t.Fatalf("a dev server's host: %q", body)
	}
	// A WebSocket, through the same link.
	h := http.Header{}
	h.Set("Host", "5173-box.links.test")
	wsc, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+"/ws", h)
	if err != nil {
		t.Fatalf("websocket: %v", err)
	}
	wsc.WriteMessage(websocket.TextMessage, []byte("hi"))
	if _, msg, err := wsc.ReadMessage(); err != nil || string(msg) != "echo hi" {
		t.Fatalf("websocket echo: %q %v", msg, err)
	}
	wsc.Close()

	// Shared, but nothing answers on it.
	carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 9000}, nil)
	if code, body := visit("9000-box.links.test", "/"); code != 502 || !strings.Contains(body, "Nothing answers on port 9000 of box") {
		t.Fatalf("nothing answers: %d %s", code, body)
	}
	// Shared, but not a website.
	carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 2222}, nil)
	if code, body := visit("2222-box.links.test", "/"); code != 502 || !strings.Contains(body, "Port 2222 of box isn&#39;t a website") {
		t.Fatalf("not a website: %d %s", code, body)
	}
	carol.do("DELETE", "/api/v1/vps/box/ports/2222", nil, nil)
	// No longer shared: gone at once.
	if code := carol.do("DELETE", "/api/v1/vps/box/ports/9000", nil, &v); code != 200 || len(v.Ports.Links) != 1 {
		t.Fatalf("unshare: %d %+v", code, v.Ports)
	}
	if code, _ := visit("9000-box.links.test", "/"); code != 404 {
		t.Fatalf("after unsharing: %d", code)
	}
	// Switched off: a page that says so.
	carol.do("POST", "/api/v1/vps/box/power", map[string]any{"action": "stop"}, nil)
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSStopped}}})
	if code, body := visit("5173-box.links.test", "/"); code != 503 || !strings.Contains(body, "switched off") {
		t.Fatalf("switched off: %d %s", code, body)
	}
	// The dashboard and the API are where they were; link-shaped app names are kept.
	if code, _ := visit(strings.TrimPrefix(base, "http://"), "/api/v1/vps-options"); code != 401 {
		t.Fatalf("the API by its own host: %d", code)
	}
	req, _ := http.NewRequest("POST", base+"/v1/workloads",
		strings.NewReader(`{"name": "8000-box", "image": "docker.io/library/nginx:1.27", "kind": "service", "port": 80}`))
	req.Header.Set("Authorization", "Bearer admin") // the CLI's admin token
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(b), "kept for VPS links") {
		t.Fatalf("a link-shaped app name: %d %s", resp.StatusCode, b)
	}
}

// Who may open a link (decision 0042): only the addresses its owner allows,
// as the proxy in front says them (a forged X-Forwarded-For gets nobody in);
// an address not known for sure is none of them; an empty list is anyone;
// a platform that can't tell addresses refuses lists.
func TestVPSLinkAllow(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) {
		c.VPSLinkURL = "http://{port}-{name}.links.test/"
		c.ClientIPHeader = "X-Real-IP"
	})
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	m.sync(proto.SyncRequest{})
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "image": "ubuntu-24.04", "size": "medium"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	s.assignOnce()
	var id string
	s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning}}})
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "for="+r.Header.Get("X-Forwarded-For"))
	}))
	defer app.Close()
	linkAgentTunnel(t, s, base, m, id, map[int]string{5173: app.Listener.Addr().String()})
	visit := func(realIP, forwarded string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", base+"/", nil)
		req.Host = "5173-box.links.test"
		if realIP != "" {
			req.Header.Set("X-Real-IP", realIP)
		}
		if forwarded != "" {
			req.Header.Set("X-Forwarded-For", forwarded)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	var v vpsView
	if code := carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 5173, "allow": []string{"198.51.100.0/24", " 2001:db8::1 ", "198.51.100.0/24"}}, &v); code != 200 ||
		!v.Ports.CanLimit || len(v.Ports.Links) != 1 || strings.Join(v.Ports.Links[0].Allow, " ") != "198.51.100.0/24 2001:db8::1/128" {
		t.Fatalf("share with a list: %d %+v", code, v.Ports)
	}
	if code, body := visit("198.51.100.7", ""); code != 200 || body != "for=198.51.100.7" {
		t.Fatalf("an allowed address: %d %q", code, body)
	}
	if code, body := visit("2001:db8::1", ""); code != 200 {
		t.Fatalf("an allowed IPv6 address: %d %q", code, body)
	}
	if code, body := visit("203.0.113.9", "198.51.100.7"); code != 403 || !strings.Contains(body, "This site is private") {
		t.Fatalf("a forged X-Forwarded-For: %d %q", code, body)
	}
	if code, _ := visit("", "198.51.100.7"); code != 403 {
		t.Fatalf("an address not known for sure: %d", code)
	}
	if code := carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 5173, "allow": []string{"not-an-address"}}, nil); code != 400 {
		t.Fatalf("a bad entry: %d", code)
	}
	// Changing whether it is a dev server keeps the list.
	carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 5173, "dev": true}, nil)
	if code, _ := visit("203.0.113.9", ""); code != 403 {
		t.Fatalf("the list went with a dev change: %d", code)
	}
	// An empty list: anyone.
	if code := carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 5173, "allow": []string{}}, nil); code != 200 {
		t.Fatalf("anyone again: %d", code)
	}
	if code, _ := visit("203.0.113.9", ""); code != 200 {
		t.Fatalf("anyone: %d", code)
	}
	// A platform that can't tell addresses for sure refuses lists.
	s.cfg.ClientIPHeader = ""
	defer func() { s.cfg.ClientIPHeader = "X-Real-IP" }()
	var e struct {
		Error string `json:"error"`
	}
	if code := carol.do("POST", "/api/v1/vps/box/ports", map[string]any{"port": 5173, "allow": []string{"198.51.100.7"}}, &e); code != 409 ||
		!strings.Contains(e.Error, "CLIENT_IP_HEADER") {
		t.Fatalf("no trusted addresses: %d %q", code, e.Error)
	}
	if allowedIP("198.51.100.7", "10.0.0.0/8") || !allowedIP("::ffff:198.51.100.7", "198.51.100.0/24") || allowedIP("x", "0.0.0.0/0") {
		t.Fatal("allowedIP")
	}
}
