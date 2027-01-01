package cp

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/andydunstall/yamux"
	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/tunnel"
)

func newSSHKey(t *testing.T) (pub string, priv ed25519.PrivateKey) {
	t.Helper()
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := ssh.NewPublicKey(pk)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(p))) + " carol@laptop", sk
}

func vpsOf(t *testing.T, cl *client, name string) (vpsView, int) {
	t.Helper()
	var v vpsView
	code := cl.do("GET", "/api/v1/vps/"+name, nil, &v)
	return v, code
}

func vpsSpecOf(d proto.SyncResponse, name string) (proto.VPSSpec, bool) {
	for _, s := range d.VPS {
		if s.Name == name {
			return s, true
		}
	}
	return proto.VPSSpec{}, false
}

func openLeases(s *Server, id string) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM leases WHERE instance_id = ? AND end_at = 0`, id).Scan(&n)
	return n
}

// The life of a VPS: placed once on a machine with room, made and run there,
// billed while it runs, stopped and deleted only when its owner asks, and never
// moved or deleted because its machine went quiet.
func TestVPSLifecycle(t *testing.T) {
	s, base := newTestServer(t)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "") // the first account is the platform admin
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	m.sync(proto.SyncRequest{})
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	dave := newDesktop(t, base)
	signup(t, dave, "dave@example.com", roleConsumer, "")

	// SSH keys: a public key is kept, cleaned; a private key or junk is refused.
	pub, _ := newSSHKey(t)
	var k sshKeyView
	if code := carol.do("POST", "/api/v1/ssh-keys", map[string]string{"public_key": pub}, &k); code != 200 || k.Type != "ssh-ed25519" || k.Name != "carol@laptop" || !strings.HasPrefix(k.Fingerprint, "SHA256:") {
		t.Fatalf("add key: %d %+v", code, k)
	}
	if code := carol.do("POST", "/api/v1/ssh-keys", map[string]string{"public_key": pub}, nil); code != 409 {
		t.Fatalf("the same key twice: %d", code)
	}
	_, priv := newSSHKey(t)
	block, _ := ssh.MarshalPrivateKey(priv, "")
	for _, bad := range []string{string(pem.EncodeToMemory(block)), "hello", "ssh-ed25519 AAAA"} {
		if code := carol.do("POST", "/api/v1/ssh-keys", map[string]string{"public_key": bad}, nil); code != 400 {
			t.Fatalf("bad key %.20q: %d", bad, code)
		}
	}

	ms, _ := s.machines(" AND m.id = ?", m.id)
	freeBefore := ms[0].FreeMemMB

	// Create: it waits for the scheduler, which places it on the one machine.
	var v vpsView
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "image": "ubuntu-24.04", "size": "small"}, &v); code != 200 ||
		v.Status != vpsWaiting || v.Image != "docker.io/library/ubuntu:24.04" || v.MemMB != 512 || v.SSH == nil || v.SSH.Command != "meshly ssh box" {
		t.Fatalf("create: %d %+v", code, v)
	}
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box"}, nil); code != 409 {
		t.Fatalf("a second VPS with the same name: %d", code)
	}
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "tiny", "size": "custom", "cpu_milli": 500, "mem_mb": 256}, nil); code != 400 {
		t.Fatalf("a VPS with 256 MB: %d", code)
	}
	s.assignOnce()
	if v, _ = vpsOf(t, carol, "box"); v.Status != vpsCreating || v.Machine != "bob-laptop" {
		t.Fatalf("placed: %+v", v)
	}
	var id string
	s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)

	// Its machine keeps it, switched on, with Carol's key; it holds room there.
	d, _ := m.sync(proto.SyncRequest{})
	sp, ok := vpsSpecOf(d, "box")
	if !ok || sp.Power != proto.VPSOn || sp.Generation != 1 || len(sp.Keys) != 1 || !strings.HasPrefix(sp.Keys[0], "ssh-ed25519 ") ||
		strings.Contains(sp.Keys[0], "carol@laptop") || sp.Tier != proto.VPSTierContainer {
		t.Fatalf("desired: %+v", d.VPS)
	}
	if ms, _ := s.machines(" AND m.id = ?", m.id); ms[0].FreeMemMB != freeBefore-512 {
		t.Fatalf("free memory %d, want %d", ms[0].FreeMemMB, freeBefore-512)
	}

	// Running: reachable, its host key known, billed.
	hostKey, _ := newSSHKey(t)
	hostKey = strings.TrimSuffix(hostKey, " carol@laptop")
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning, HostKey: hostKey}}})
	if v, _ = vpsOf(t, carol, "box"); v.Status != vpsRunning || !v.Reachable || v.HostKey != hostKey ||
		v.SSH.KnownHost != "box.meshly "+hostKey || v.SSH.Keys != 1 || !strings.Contains(v.SSH.Config, "ProxyCommand meshly ssh --stdio box") {
		t.Fatalf("running: %+v %+v", v, v.SSH)
	}
	if openLeases(s, id) != 1 {
		t.Fatal("a running VPS is billed")
	}
	// A report about another placement is ignored.
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 7, State: proto.VPSFailed, Error: "old"}}})
	if v, _ = vpsOf(t, carol, "box"); v.Status != vpsRunning {
		t.Fatalf("an old generation's report counted: %+v", v)
	}

	// Nobody else sees it, or opens it.
	if _, code := vpsOf(t, dave, "box"); code != 404 {
		t.Fatalf("dave sees carol's VPS: %d", code)
	}
	if code := dave.do("POST", "/api/v1/vps/box/power", map[string]string{"action": "stop"}, nil); code != 404 {
		t.Fatalf("dave stops carol's VPS: %d", code)
	}
	var list []vpsView
	if dave.do("GET", "/api/v1/vps", nil, &list); len(list) != 0 {
		t.Fatalf("dave's list: %+v", list)
	}

	// Its machine goes quiet: it waits there (host offline), unbilled, not moved.
	s.db.Exec(`UPDATE machines SET status = 'offline', last_seen = 1 WHERE id = ?`, m.id)
	s.assignOnce()
	if v, _ = vpsOf(t, carol, "box"); v.Status != "host_offline" || v.Reachable || v.Machine != "bob-laptop" {
		t.Fatalf("host offline: %+v", v)
	}
	if openLeases(s, id) != 0 {
		t.Fatal("a VPS on a machine that went quiet is still billed")
	}
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning}}}) // back
	if v, _ = vpsOf(t, carol, "box"); v.Status != vpsRunning || openLeases(s, id) != 1 {
		t.Fatalf("back online: %+v", v)
	}

	// Stop: its machine is told; once stopped it frees its room and isn't billed.
	if code := carol.do("POST", "/api/v1/vps/box/power", map[string]string{"action": "stop"}, &v); code != 200 || v.Power != proto.VPSOff {
		t.Fatalf("stop: %d %+v", code, v)
	}
	if d, _ = m.sync(proto.SyncRequest{}); func() bool { sp, _ := vpsSpecOf(d, "box"); return sp.Power != proto.VPSOff }() {
		t.Fatalf("desired after stop: %+v", d.VPS)
	}
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSStopped}}})
	if v, _ = vpsOf(t, carol, "box"); v.Status != vpsStopped || openLeases(s, id) != 0 {
		t.Fatalf("stopped: %+v", v)
	}
	if ms, _ := s.machines(" AND m.id = ?", m.id); ms[0].FreeMemMB != freeBefore {
		t.Fatalf("a stopped VPS holds memory: %d, want %d", ms[0].FreeMemMB, freeBefore)
	}
	if code := carol.do("POST", "/api/v1/vps/box/power", map[string]string{"action": "reboot"}, nil); code != 409 {
		t.Fatalf("reboot while off: %d", code)
	}

	// Delete: its machine removes it, disk included; until it says so, it is deleting.
	if code := carol.do("DELETE", "/api/v1/vps/box", nil, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	d, _ = m.sync(proto.SyncRequest{})
	if _, kept := vpsSpecOf(d, "box"); kept || len(d.VPSRemove) != 1 || d.VPSRemove[0] != id {
		t.Fatalf("desired after delete: %+v %v", d.VPS, d.VPSRemove)
	}
	if v, _ = vpsOf(t, carol, "box"); v.Status != vpsDeleting {
		t.Fatalf("deleting: %+v", v)
	}
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, State: proto.VPSRemoved}}})
	if _, code := vpsOf(t, carol, "box"); code != 404 {
		t.Fatalf("deleted VPS still shown: %d", code)
	}
	if d, _ = m.sync(proto.SyncRequest{}); len(d.VPSRemove) != 0 || len(d.VPS) != 0 {
		t.Fatalf("desired after removal: %+v %v", d.VPS, d.VPSRemove)
	}
	// The name is free again.
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box"}, nil); code != 200 {
		t.Fatalf("reuse the name: %d", code)
	}
}

// A machine that leaves the platform for good takes its VPSs' disks with it:
// they are marked lost, never quietly made again elsewhere.
func TestVPSLostWithItsMachine(t *testing.T) {
	s, base := newTestServer(t)
	signup(t, newWeb(t, base), "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	m.sync(proto.SyncRequest{})
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	s.assignOnce()
	if _, err := s.removeMachine(m.id); err != nil {
		t.Fatal(err)
	}
	s.assignOnce()
	v, _ := vpsOf(t, carol, "box")
	if v.Status != vpsLost || !strings.Contains(v.Error, "left the platform") {
		t.Fatalf("after its machine left: %+v", v)
	}
	var placed int
	s.db.QueryRow(`SELECT COUNT(*) FROM vps WHERE state IN ('waiting','creating','running')`).Scan(&placed)
	if placed != 0 {
		t.Fatal("a lost VPS was placed again")
	}
	if code := carol.do("DELETE", "/api/v1/vps/box", nil, nil); code != 200 {
		t.Fatalf("delete a lost VPS: %d", code)
	}
}

// An organization's VPS runs only on the organization's servers, and a
// community one only on community machines.
func TestVPSStaysInItsCloud(t *testing.T) {
	s, base := newTestServer(t)
	signup(t, newWeb(t, base), "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	enroll(t, base, key, "bob-laptop").sync(proto.SyncRequest{})
	lab := newDesktop(t, base)
	signup(t, lab, "lab@uni.edu", roleConsumer, "create:Uni Lab")
	if code := lab.do("POST", "/api/v1/vps", map[string]any{"name": "labbox"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	s.assignOnce()
	if v, _ := vpsOf(t, lab, "labbox"); v.Status != vpsWaiting || v.Community {
		t.Fatalf("an organization's VPS on a community machine: %+v", v)
	}
	srv := enroll(t, base, serverKey(t, lab), "lab-1")
	srv.sync(proto.SyncRequest{})
	s.assignOnce()
	if v, _ := vpsOf(t, lab, "labbox"); v.Status != vpsCreating || v.Machine != "lab-1" {
		t.Fatalf("on the organization's server: %+v", v)
	}
}

// fakeAgentTunnel connects to the tunnel endpoint as machine m and answers each
// stream: a pty stream echoes data frames back; an ssh stream echoes bytes.
func fakeAgentTunnel(t *testing.T, srv *Server, base string, m *agentClient, vpsID string) {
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
				if open.VPS != vpsID {
					tunnel.WriteLine(st, proto.TunnelReply{Error: "not here"})
					return
				}
				tunnel.WriteLine(st, proto.TunnelReply{OK: true})
				switch open.Op {
				case proto.TunnelPTY:
					for {
						typ, p, err := tunnel.ReadFrame(st)
						if err != nil {
							return
						}
						if typ == proto.TermData && string(p) == "exit" {
							tunnel.WriteFrame(st, proto.TermExit, []byte(`{"code":0}`))
							return
						}
						tunnel.WriteFrame(st, typ, p)
					}
				case proto.TunnelSSH:
					io.Copy(st, st)
				}
			}()
		}
	}()
	// The control plane registers the session once the upgrade is done.
	for i := 0; i < 100 && !srv.agentTunnels().Connected(m.id); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !srv.agentTunnels().Connected(m.id) {
		t.Fatal("the agent's tunnel never registered")
	}
}

// A session reaches the VPS's machine over its agent's tunnel: the dashboard's
// terminal (frames) and meshly ssh (bytes). Another person, another page and a
// stopped VPS get nothing.
func TestVPSSessionsOverTheAgentTunnel(t *testing.T) {
	srv, base := newTestServer(t)
	signup(t, newWeb(t, base), "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	m.sync(proto.SyncRequest{})
	carol := newWeb(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	srv.assignOnce()
	var id string
	srv.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)
	wsBase := "ws" + strings.TrimPrefix(base, "http")
	dial := func(cl *client, path, origin string) (*websocket.Conn, int) {
		h := http.Header{}
		if origin != "" {
			h.Set("Origin", origin)
		}
		d := websocket.Dialer{Jar: cl.c.Jar}
		ws, resp, err := d.Dial(wsBase+path, h)
		if err != nil {
			if resp == nil {
				t.Fatal(err)
			}
			return nil, resp.StatusCode
		}
		return ws, 101
	}
	origin := base // the dashboard's own page

	// Not running yet: refused before anything is upgraded.
	if _, code := dial(carol, "/api/v1/vps/box/terminal", origin); code != 409 {
		t.Fatalf("terminal before it runs: %d", code)
	}
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning}}})
	if _, code := dial(carol, "/api/v1/vps/box/terminal", origin); code != 502 {
		t.Fatalf("terminal with no agent tunnel: %d", code)
	}
	// A browser can't open a machine's tunnel with someone's cookie.
	if _, code := dial(carol, proto.TunnelPath, origin); code != 401 {
		t.Fatalf("tunnel from a browser: %d", code)
	}
	fakeAgentTunnel(t, srv, base, m, id)

	// Another site's page, and another person, are refused.
	if _, code := dial(carol, "/api/v1/vps/box/terminal", "https://evil.example"); code != 403 {
		t.Fatalf("terminal from another site: %d", code)
	}
	dave := newWeb(t, base)
	signup(t, dave, "dave@example.com", roleConsumer, "")
	if _, code := dial(dave, "/api/v1/vps/box/terminal", origin); code != 404 {
		t.Fatalf("dave's terminal into carol's VPS: %d", code)
	}

	// The terminal: frames go to the agent and come back.
	ws, code := dial(carol, "/api/v1/vps/box/terminal?cols=100&rows=30", origin)
	if code != 101 {
		t.Fatalf("terminal: %d", code)
	}
	ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	ws.WriteMessage(websocket.BinaryMessage, append([]byte{proto.TermData}, "ls\r"...))
	if _, msg, err := ws.ReadMessage(); err != nil || msg[0] != proto.TermData || string(msg[1:]) != "ls\r" {
		t.Fatalf("terminal echo: %v %q", err, msg)
	}
	ws.WriteMessage(websocket.BinaryMessage, append([]byte{proto.TermData}, "exit"...))
	if _, msg, err := ws.ReadMessage(); err != nil || msg[0] != proto.TermExit {
		t.Fatalf("terminal exit: %v %q", err, msg)
	}
	ws.Close()

	// From a dashboard served on another host (such as Vercel): a pass from
	// the signed-in API, then the WebSocket at the control plane's address,
	// with no cookie and that host's Origin. A pass works once, for its VPS.
	var pass struct {
		URL string `json:"url"`
	}
	if code := carol.do("POST", "/api/v1/vps/box/terminal/ticket", nil, &pass); code != 200 ||
		!strings.HasPrefix(pass.URL, "wss://cc.test/api/v1/vps/box/terminal?ticket=") {
		t.Fatalf("terminal pass: %d %q", code, pass.URL)
	}
	if code := dave.do("POST", "/api/v1/vps/box/terminal/ticket", nil, nil); code != 404 {
		t.Fatalf("dave's pass for carol's VPS: %d", code)
	}
	query := pass.URL[strings.Index(pass.URL, "?"):]
	away := newWeb(t, base) // no cookie
	if _, code := dial(away, "/api/v1/vps/box/ssh"+query, ""); code != 401 {
		t.Fatalf("the ssh relay with a pass: %d", code)
	}
	ws, code = dial(away, "/api/v1/vps/box/terminal"+query+"&cols=80&rows=24", "https://dashboard.example")
	if code != 101 {
		t.Fatalf("terminal with a pass: %d", code)
	}
	ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	ws.WriteMessage(websocket.BinaryMessage, append([]byte{proto.TermData}, "pwd\r"...))
	if _, msg, err := ws.ReadMessage(); err != nil || msg[0] != proto.TermData || string(msg[1:]) != "pwd\r" {
		t.Fatalf("terminal echo with a pass: %v %q", err, msg)
	}
	ws.Close()
	if _, code := dial(away, "/api/v1/vps/box/terminal"+query, "https://dashboard.example"); code != 403 {
		t.Fatalf("a pass used twice: %d", code)
	}
	if _, code := dial(away, "/api/v1/vps/box/terminal?ticket=made-up", "https://dashboard.example"); code != 403 {
		t.Fatalf("a made-up pass: %d", code)
	}

	// meshly ssh: bytes, with the CLI's token and no Origin.
	cli := &client{t: t, base: base, c: http.DefaultClient, native: true}
	var r sessionReply
	cli.do("POST", "/api/v1/auth/login", map[string]string{"email": "carol@example.com", "password": "long enough"}, &r)
	h := http.Header{}
	h.Set("Authorization", "Bearer "+r.Token)
	h.Set(clientHeader, "cli")
	sws, _, err := websocket.DefaultDialer.Dial(wsBase+"/api/v1/vps/box/ssh", h)
	if err != nil {
		t.Fatal(err)
	}
	c := tunnel.Conn(sws)
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte("SSH-2.0-test\r\n"))
	buf := make([]byte, 64)
	n, err := io.ReadAtLeast(c, buf, len("SSH-2.0-test\r\n"))
	if err != nil || string(buf[:n]) != "SSH-2.0-test\r\n" {
		t.Fatalf("ssh relay: %v %q", err, buf[:n])
	}
	c.Close()

	// Every session is on the VPS's page.
	v, _ := vpsOf(t, carol, "box")
	var opened, sshed bool
	for _, e := range v.Events {
		opened = opened || e.What == "terminal opened by carol@example.com"
		sshed = sshed || e.What == "ssh connection from carol@example.com"
	}
	if !opened || !sshed {
		b, _ := json.Marshal(v.Events)
		t.Fatalf("events: %s", b)
	}
}
