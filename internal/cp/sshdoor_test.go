package cp

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"golang.org/x/crypto/ssh"
)

func doorKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

// The SSH door (decision 0071): ssh -J through it reaches a VPS's SSH server
// over its machine's agent tunnel, byte for byte, with no address of the
// VPS's own. The door knows people by the keys on their Meshly accounts and
// joins them only to VPSs they may reach, and only to port 22. A plain login
// says how to use it. Its host key is the same at every start.
func TestSSHDoor(t *testing.T) {
	srv, base := newTestServerWith(t, func(c *Config) { c.SSHDoor, c.SSHDoorHost = "127.0.0.1:0", "ssh.cc.test:2222" })
	signup(t, newWeb(t, base), "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	m.sync(proto.SyncRequest{})
	carol := newWeb(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	dave := newWeb(t, base)
	signup(t, dave, "dave@example.com", roleConsumer, "")
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	srv.assignOnce()
	var id string
	srv.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)
	m.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning}}})
	fakeAgentTunnel(t, srv, base, m, id) // its SSH stream echoes bytes

	carolKey, carolLine := doorKey(t)
	daveKey, daveLine := doorKey(t)
	strangerKey, _ := doorKey(t)
	if code := carol.do("POST", "/api/v1/ssh-keys", map[string]any{"name": "laptop", "public_key": carolLine}, nil); code != 200 {
		t.Fatalf("carol's key: %d", code)
	}
	if code := dave.do("POST", "/api/v1/ssh-keys", map[string]any{"name": "laptop", "public_key": daveLine}, nil); code != 200 {
		t.Fatalf("dave's key: %d", code)
	}

	ln, door, err := srv.openSSHDoor()
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go door.serve(ln)
	hostKey, _ := srv.sshDoorSigner()
	again, _ := srv.sshDoorSigner()
	if string(hostKey.PublicKey().Marshal()) != string(again.PublicKey().Marshal()) {
		t.Fatal("the door's host key changed")
	}
	login := func(k ssh.Signer) (*ssh.Client, error) {
		return ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{User: "meshly", Auth: []ssh.AuthMethod{ssh.PublicKeys(k)},
			HostKeyCallback: ssh.FixedHostKey(hostKey.PublicKey()), Timeout: 5 * time.Second})
	}

	if _, err := login(strangerKey); err == nil {
		t.Fatal("a key on no account got in")
	}
	c, err := login(carolKey)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, name := range []string{"box:22", "BOX.meshly:22"} {
		conn, err := c.Dial("tcp", name)
		if err != nil {
			t.Fatalf("jump to %s: %v", name, err)
		}
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		conn.Write([]byte("SSH-2.0-test\r\n"))
		buf := make([]byte, 64)
		n, err := io.ReadAtLeast(conn, buf, len("SSH-2.0-test\r\n"))
		if err != nil || string(buf[:n]) != "SSH-2.0-test\r\n" {
			t.Fatalf("through the door to %s: %v %q", name, err, buf[:n])
		}
		conn.Close()
	}
	if _, err := c.Dial("tcp", "box:5432"); err == nil || !strings.Contains(err.Error(), "port 22") {
		t.Fatalf("another port: %v", err)
	}
	if _, err := c.Dial("tcp", "nobox:22"); err == nil {
		t.Fatal("a VPS that isn't there")
	}
	// Dave's key doesn't reach carol's VPS.
	d, err := login(daveKey)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Dial("tcp", "box:22"); err == nil || !strings.Contains(err.Error(), "no VPS called box") {
		t.Fatalf("dave into carol's VPS: %v", err)
	}
	// A plain login: how to use the door.
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	out, err := sess.CombinedOutput("")
	if err == nil || !strings.Contains(string(out), "ssh -J ssh.cc.test:2222 root@VPSNAME") {
		t.Fatalf("a plain login: %v %q", err, out)
	}
	// It is on the VPS's page.
	var seen int
	srv.db.QueryRow(`SELECT COUNT(*) FROM vps_events WHERE vps_id = ? AND what LIKE '%through the SSH door%'`, id).Scan(&seen)
	if seen != 2 {
		t.Fatalf("door sessions on its page: %d", seen)
	}
}
