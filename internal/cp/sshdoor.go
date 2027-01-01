package cp

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"golang.org/x/crypto/ssh"
)

// The SSH door (decision 0071): plain ssh to any VPS, with no public address
// of the VPS's own and without Meshly's CLI.
//
//	ssh -J door.example:2222 root@myvps
//
// The door is a jump host. The person's ssh logs in to it with one of the
// keys on their Meshly account, which says who they are, then asks it for a
// connection to myvps:22. The door checks they may reach that VPS and joins
// the connection to the VPS's SSH server over its machine's agent tunnel,
// as meshly ssh does. The SSH session inside runs end to end between the
// person's ssh and the VPS: the door carries it and can't read it, and the
// VPS checks the key again.

const (
	sshDoorPerAddress = 8                // connections at once from one address
	sshDoorHandshake  = 30 * time.Second // to log in to the door
)

// sshDoorHost is what people type to reach the door ("" without one).
func (s *Server) sshDoorHost() string {
	if s.cfg.SSHDoor == "" {
		return ""
	}
	if s.cfg.SSHDoorHost != "" {
		return s.cfg.SSHDoorHost
	}
	_, port, _ := net.SplitHostPort(s.cfg.SSHDoor)
	host := "localhost"
	if u, err := url.Parse(s.cfg.PublicURL); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	if port == "" || port == "22" {
		return host
	}
	return net.JoinHostPort(host, port)
}

// sshDoorSigner is the door's host key. It comes from SECRETS_KEY, so it stays
// the same across restarts and on every copy of the control plane with no file
// to keep; without SECRETS_KEY it is new at each start.
func (s *Server) sshDoorSigner() (ssh.Signer, error) {
	seed := make([]byte, ed25519.SeedSize)
	if raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s.cfg.SecretsKey)); err == nil && len(raw) == 32 {
		m := hmac.New(sha256.New, raw)
		m.Write([]byte("meshly ssh door host key"))
		copy(seed, m.Sum(nil))
	} else {
		log.Printf("ssh door: no SECRETS_KEY, so its host key changes at every start")
		if _, err := rand.Read(seed); err != nil {
			return nil, err
		}
	}
	return ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
}

// sshDoor is the door's listener and who is connected through it.
type sshDoor struct {
	s   *Server
	cfg *ssh.ServerConfig
	mu  sync.Mutex
	per map[string]int // connections by address
}

// openSSHDoor starts the door when the configuration has one. serve calls it.
func (s *Server) openSSHDoor() (net.Listener, *sshDoor, error) {
	if s.cfg.SSHDoor == "" {
		return nil, nil, nil
	}
	signer, err := s.sshDoorSigner()
	if err != nil {
		return nil, nil, err
	}
	d := &sshDoor{s: s, per: map[string]int{}}
	d.cfg = &ssh.ServerConfig{
		ServerVersion:     "SSH-2.0-MeshlyDoor",
		MaxAuthTries:      6,
		PublicKeyCallback: d.whoHas,
	}
	d.cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", s.cfg.SSHDoor)
	if err != nil {
		return nil, nil, fmt.Errorf("the SSH door: %w", err)
	}
	log.Printf("ssh door listening on %s (people reach it at %s)", s.cfg.SSHDoor, s.sshDoorHost())
	return ln, d, nil
}

// whoHas says whose Meshly accounts hold key k: they are the ones logging in.
func (d *sshDoor) whoHas(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
	rows, err := d.s.db.Query(`SELECT k.user_id, k.public_key FROM ssh_keys k JOIN users u ON u.id = k.user_id
WHERE k.fingerprint = ? AND u.suspended_at = 0`, ssh.FingerprintSHA256(k))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []string
	for rows.Next() {
		var id, line string
		if rows.Scan(&id, &line) != nil {
			continue
		}
		if pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil && string(pk.Marshal()) == string(k.Marshal()) {
			users = append(users, id)
		}
	}
	if len(users) == 0 {
		return nil, fmt.Errorf("key %s is on no Meshly account", ssh.FingerprintSHA256(k))
	}
	return &ssh.Permissions{Extensions: map[string]string{"users": strings.Join(users, ","), "fp": ssh.FingerprintSHA256(k)}}, nil
}

// serve takes connections until ln closes.
func (d *sshDoor) serve(ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			select {
			case <-d.s.stopping:
				return nil
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			return err
		}
		go d.handle(c)
	}
}

func (d *sshDoor) handle(c net.Conn) {
	defer c.Close()
	from, _, _ := net.SplitHostPort(c.RemoteAddr().String())
	d.mu.Lock()
	if d.per[from] >= sshDoorPerAddress {
		d.mu.Unlock()
		return
	}
	d.per[from]++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		if d.per[from]--; d.per[from] <= 0 {
			delete(d.per, from)
		}
		d.mu.Unlock()
	}()
	c.SetDeadline(time.Now().Add(sshDoorHandshake))
	conn, chans, reqs, err := ssh.NewServerConn(c, d.cfg)
	if err != nil {
		return
	}
	c.SetDeadline(time.Time{})
	defer conn.Close()
	go ssh.DiscardRequests(reqs)
	ended := make(chan struct{})
	defer close(ended)
	go func() { // the connection ends with the control plane
		select {
		case <-d.s.stopping:
			conn.Close()
		case <-ended:
		}
	}()
	users := strings.Split(conn.Permissions.Extensions["users"], ",")
	for nc := range chans {
		switch nc.ChannelType() {
		case "direct-tcpip":
			go d.jump(nc, users, from)
		case "session":
			go d.explain(nc)
		default:
			nc.Reject(ssh.Prohibited, "Meshly's SSH door only joins you to a VPS: ssh -J "+d.s.sshDoorHost()+" root@VPSNAME")
		}
	}
}

// jump joins a direct-tcpip channel (ssh -J's) to the VPS it names.
func (d *sshDoor) jump(nc ssh.NewChannel, users []string, from string) {
	var to struct {
		Host     string
		Port     uint32
		FromHost string
		FromPort uint32
	}
	if ssh.Unmarshal(nc.ExtraData(), &to) != nil {
		nc.Reject(ssh.ConnectionFailed, "can't read where to")
		return
	}
	name := strings.TrimSuffix(strings.ToLower(to.Host), ".meshly")
	if to.Port != 22 {
		nc.Reject(ssh.Prohibited, fmt.Sprintf("the door reaches VPSs' SSH (port 22), not port %d: for other ports use ssh -L inside the session, or a port of the gateway's address", to.Port))
		return
	}
	var v vpsRow
	var who account
	found := false
	for _, id := range users {
		u, err := d.s.accountByID(id)
		if err != nil {
			continue
		}
		if row, err := d.s.ownVPS(name, u); err == nil {
			v, who, found = row, u, true
			break
		}
	}
	switch {
	case !found:
		nc.Reject(ssh.ConnectionFailed, "no VPS called "+name+" that your key may reach")
		return
	case !v.reachable():
		msg := "this VPS is " + strings.ReplaceAll(v.status(), "_", " ")
		if v.power != proto.VPSOn {
			msg = "this VPS is switched off: start it first"
		}
		nc.Reject(ssh.ConnectionFailed, msg)
		return
	}
	st, err := d.s.openStream(v.machineID, proto.TunnelOpen{Op: proto.TunnelSSH, VPS: v.id, Who: who.Email})
	if err != nil {
		nc.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	defer st.Close()
	ch, reqs, err := nc.Accept()
	if err != nil {
		return
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)
	d.s.sessionEvent(v, "ssh connection from "+who.Email+" through the SSH door, from "+from)
	done := make(chan struct{}, 2)
	go func() { io.Copy(st, ch); done <- struct{}{} }()
	go func() { io.Copy(ch, st); done <- struct{}{} }()
	select {
	case <-done:
	case <-d.s.stopping:
	}
}

// explain answers a plain login to the door with how to use it.
func (d *sshDoor) explain(nc ssh.NewChannel) {
	ch, reqs, err := nc.Accept()
	if err != nil {
		return
	}
	defer ch.Close()
	for r := range reqs {
		switch r.Type {
		case "shell", "exec":
			r.Reply(true, nil)
			fmt.Fprintf(ch.Stderr(), "This is Meshly's SSH door. It joins you to your VPSs; it has no shell of its own.\r\n"+
				"  ssh -J %s root@VPSNAME\r\n", d.s.sshDoorHost())
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
			return
		default:
			r.Reply(r.Type == "pty-req", nil)
		}
	}
}
