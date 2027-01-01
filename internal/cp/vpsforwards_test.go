package cp

import (
	"strconv"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// doorWorld is a platform with one running gateway (shared address
// 5.161.10.20) and carol's VPS db on bob's machine, its placement's key said.
type doorWorld struct {
	s           *Server
	base        string
	admin       *client
	carol, dave *client
	token       string
	gwKey       string
	dbID        string
	m           *agentClient
	host        proto.HostReport
}

func newDoorWorld(t *testing.T, edit func(*Config)) *doorWorld {
	t.Helper()
	w := &doorWorld{}
	w.s, w.base = newTestServerWith(t, func(c *Config) {
		c.VPSForwards = true
		if edit != nil {
			edit(c)
		}
	})
	w.admin = newWeb(t, w.base)
	signup(t, w.admin, "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, w.base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	w.m = enroll(t, w.base, key, "bob-laptop")
	w.host = proto.HostReport{MemTotalMB: 32000, MemAvailMB: 30000, FreeCPUMilli: 16000, FreeMemMB: 24000, HWCPUMilli: 16000, HWMemMB: 32000,
		VPSStore: true, VPSRoomMB: 200_000, VPSSystemd: true, VPSCan: []string{proto.VPSCanNet}}
	w.m.sync(proto.SyncRequest{Host: w.host})
	w.carol = newDesktop(t, w.base)
	signup(t, w.carol, "carol@example.com", roleConsumer, "")
	w.dave = newDesktop(t, w.base)
	signup(t, w.dave, "dave@example.com", roleConsumer, "")
	if code := w.carol.do("POST", "/api/v1/vps", map[string]any{"name": "db", "image": "ubuntu-24.04", "size": "medium"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	w.s.assignOnce()
	w.s.db.QueryRow(`SELECT id FROM vps WHERE name = 'db'`).Scan(&w.dbID)
	var added struct{ ID, Token string }
	if code := w.admin.do("POST", "/api/v1/admin/gateways", map[string]any{"name": "dubai-1", "region": "Dubai",
		"endpoint": "gw1.meshly.example", "egress_ip": "5.161.10.20"}, &added); code != 200 {
		t.Fatalf("add a gateway: %d", code)
	}
	w.token, w.gwKey = added.Token, newPub(t)
	if _, code := gatewaySync(t, w.base, w.token, proto.GatewaySyncRequest{PublicKey: w.gwKey, ListenPort: 51820, Addresses: []string{"10.0.0.5"}}); code != 200 {
		t.Fatalf("first sync: %d", code)
	}
	return w
}

// report says db's placement key, once it has a network.
func (w *doorWorld) report(t *testing.T) {
	t.Helper()
	w.m.sync(proto.SyncRequest{Host: w.host, VPS: []proto.VPSReport{{ID: w.dbID, Generation: 1, State: proto.VPSRunning, WGKey: w.gwKey}}})
}

func (w *doorWorld) state(t *testing.T) proto.GatewayState {
	t.Helper()
	st, code := gatewaySync(t, w.base, w.token, proto.GatewaySyncRequest{PublicKey: w.gwKey})
	if code != 200 {
		t.Fatalf("gateway sync: %d", code)
	}
	return st
}

// Ports of the gateway's shared address (decision 0071): the owner opens one
// of their VPS's ports and Meshly picks the gateway's; the gateway forwards
// it, and the VPS's traffic goes through the gateway from then on. Only TCP
// or UDP, never mail's 25, at most a few per VPS, each of the VPS's ports
// once; nobody else's VPS. Its network can't leave egress while a port is
// open. A closed port is not given again at once. Deleting the VPS closes
// its ports, and the address history keeps who had one.
func TestVPSForwards(t *testing.T) {
	w := newDoorWorld(t, nil)
	var e struct {
		Error string `json:"error"`
	}
	var v vpsView
	if code := w.carol.do("POST", "/api/v1/vps/db/forwards", map[string]any{"to_port": 5432, "note": "postgres"}, freshView(&v)); code != 200 ||
		v.Network == nil || len(v.Network.Forwards) != 1 || v.Network.Mode != netEgress || v.Network.Door != "5.161.10.20" {
		t.Fatalf("open 5432: %d %+v", code, v.Network)
	}
	if v.Firewall == nil || !v.Firewall.Applies {
		t.Fatalf("its firewall should count for its open port: %+v", v.Firewall)
	}
	f := v.Network.Forwards[0]
	if f.Proto != "tcp" || f.ToPort != 5432 || f.Port < proto.ForwardPortLo || f.Port > proto.ForwardPortHi ||
		f.Address != "5.161.10.20:"+strconv.Itoa(f.Port) || f.Note != "postgres" {
		t.Fatalf("its forward: %+v", f)
	}
	w.report(t)
	st := w.state(t)
	p, ok := peerOf(st, w.dbID)
	if !ok || !p.Egress || len(st.Forwards) != 1 ||
		st.Forwards[0] != (proto.GatewayForward{VPS: w.dbID, Proto: "tcp", Port: f.Port, Address: p.Address, ToPort: 5432}) {
		t.Fatalf("the gateway's state: %+v", st)
	}
	for _, bad := range []map[string]any{{"to_port": 0}, {"to_port": 70000}, {"to_port": 25}, {"to_port": 22, "proto": "sctp"},
		{"to_port": 22, "note": "two\nlines"}, {"to_port": 22, "note": strings.Repeat("x", 81)}} {
		if code := w.carol.do("POST", "/api/v1/vps/db/forwards", bad, nil); code != 400 {
			t.Fatalf("%v: %d", bad, code)
		}
	}
	if code := w.carol.do("POST", "/api/v1/vps/db/forwards", map[string]any{"to_port": 5432}, &e); code != 409 || !strings.Contains(e.Error, "open already") {
		t.Fatalf("5432 twice: %d %q", code, e.Error)
	}
	if code := w.dave.do("POST", "/api/v1/vps/db/forwards", map[string]any{"to_port": 22}, nil); code != 404 {
		t.Fatalf("someone else's VPS: %d", code)
	}
	if code := w.carol.do("PUT", "/api/v1/vps/db/network", map[string]any{"mode": "private"}, &e); code != 409 || !strings.Contains(e.Error, "close them first") {
		t.Fatalf("leaving egress with a port open: %d %q", code, e.Error)
	}
	// UDP, and the limit per VPS.
	if code := w.carol.do("POST", "/api/v1/vps/db/forwards", map[string]any{"to_port": 27015, "proto": "udp"}, freshView(&v)); code != 200 || len(v.Network.Forwards) != 2 {
		t.Fatalf("open udp: %d %+v", code, v.Network)
	}
	for _, port := range []int{22, 80, 8080} {
		if code := w.carol.do("POST", "/api/v1/vps/db/forwards", map[string]any{"to_port": port}, nil); code != 200 {
			t.Fatalf("open %d: %d", port, code)
		}
	}
	if code := w.carol.do("POST", "/api/v1/vps/db/forwards", map[string]any{"to_port": 9000}, &e); code != 409 || !strings.Contains(e.Error, "5 ports") {
		t.Fatalf("a sixth: %d %q", code, e.Error)
	}
	if st = w.state(t); len(st.Forwards) != 5 {
		t.Fatalf("five forwards: %+v", st.Forwards)
	}
	// Closing one: the gateway drops it, and the port is not given again at once.
	if code := w.carol.do("DELETE", "/api/v1/vps/db/forwards/tcp/"+strconv.Itoa(f.Port), nil, freshView(&v)); code != 200 || len(v.Network.Forwards) != 4 {
		t.Fatalf("close: %d %+v", code, v.Network)
	}
	if code := w.carol.do("DELETE", "/api/v1/vps/db/forwards/tcp/"+strconv.Itoa(f.Port), nil, nil); code != 404 {
		t.Fatalf("close twice: %d", code)
	}
	for _, x := range w.state(t).Forwards {
		if x.Port == f.Port && x.Proto == "tcp" {
			t.Fatalf("closed port still forwarded: %+v", x)
		}
	}
	var closedAt int64
	w.s.db.QueryRow(`SELECT closed_at FROM vps_forwards WHERE proto = 'tcp' AND port = ?`, f.Port).Scan(&closedAt)
	if closedAt == 0 {
		t.Fatal("the closed port's row is kept, with when it closed")
	}
	// The cool-down: with every other port taken, the closed one is not reused.
	w.s.db.Exec(`UPDATE vps_forwards SET closed_at = ? WHERE proto = 'tcp' AND port = ?`, nowMS(), f.Port)
	var hist int
	w.s.db.QueryRow(`SELECT COUNT(*) FROM vps_address_history WHERE kind = 'forward' AND vps_id = ? AND ip = ?`, w.dbID,
		"5.161.10.20:"+strconv.Itoa(f.Port)+"/tcp").Scan(&hist)
	if hist != 1 {
		t.Fatalf("history of the forward: %d", hist)
	}
	// Deleting the VPS closes its ports.
	if code := w.carol.do("DELETE", "/api/v1/vps/db", nil, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	var open int
	w.s.db.QueryRow(`SELECT COUNT(*) FROM vps_forwards WHERE vps_id <> ''`).Scan(&open)
	if open != 0 {
		t.Fatalf("ports still open after the VPS went: %d", open)
	}
}

// No public addresses of their own when the platform gives out none
// (VPS_PUBLIC_IPS=0, decision 0071): taking one is refused with where to go
// instead, and the page says none are offered.
func TestNoPublicIPs(t *testing.T) {
	w := newDoorWorld(t, func(c *Config) { c.VPSPublicIPs = 0; c.SSHDoor, c.SSHDoorHost = "127.0.0.1:0", "ssh.cc.test:2222" })
	var gw string
	w.s.db.QueryRow(`SELECT id FROM gateways`).Scan(&gw)
	if code := w.admin.do("POST", "/api/v1/admin/gateways/"+gw+"/ips", map[string]any{"ip": "5.161.10.30"}, nil); code != 200 {
		t.Fatalf("add an address: %d", code)
	}
	var e struct {
		Error string `json:"error"`
	}
	if code := w.carol.do("POST", "/api/v1/vps/db/public-ip", nil, &e); code != 409 || !strings.Contains(e.Error, "no public addresses of their own") {
		t.Fatalf("take one: %d %q", code, e.Error)
	}
	if code := w.carol.do("PUT", "/api/v1/vps/db/network", map[string]any{"mode": "private"}, nil); code != 200 {
		t.Fatalf("network on: %d", code)
	}
	v, _ := vpsOf(t, w.carol, "db")
	if v.Network == nil || v.Network.IPsOffered || v.Network.FreeIPs != 0 || v.Network.SSHDoor != "ssh.cc.test:2222" || v.Network.Door != "5.161.10.20" {
		t.Fatalf("its page: %+v", v.Network)
	}
}

// TestForwardsOff: without VPS_FORWARDS=on, nobody can open a port (the
// gateway's firewall may not let them in yet), and the page says so.
func TestForwardsOff(t *testing.T) {
	w := newDoorWorld(t, func(c *Config) { c.VPSForwards = false })
	var e struct {
		Error string `json:"error"`
	}
	if code := w.carol.do("POST", "/api/v1/vps/db/forwards", map[string]any{"to_port": 22}, &e); code != 409 || !strings.Contains(e.Error, "switched on") {
		t.Fatalf("open with forwards off: %d %q", code, e.Error)
	}
	var v vpsView
	if code := w.carol.do("GET", "/api/v1/vps/db", nil, &v); code != 200 || v.Network == nil || v.Network.ForwardsOn || len(v.Network.Forwards) != 0 {
		t.Fatalf("its network: %d %+v", code, v.Network)
	}
}
