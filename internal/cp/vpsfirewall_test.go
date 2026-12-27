package cp

import (
	"strconv"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Decision 0045: a VPS's firewall reaches its gateway as rules (notes left
// behind), only for a VPS with a public address, and only while on; bad rules
// are refused whole. The list shows each VPS's addresses. Delete protection
// stops a delete until it is off. A public address moves between one owner's
// VPSs, and the gateway hears it at once; never to someone else's.
func TestVPSFirewall(t *testing.T) {
	s, base := newTestServer(t)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	host := proto.HostReport{MemTotalMB: 32000, MemAvailMB: 30000, FreeCPUMilli: 16000, FreeMemMB: 24000, HWCPUMilli: 16000, HWMemMB: 32000,
		VPSStore: true, VPSRoomMB: 200_000, VPSSystemd: true, VPSCan: []string{proto.VPSCanNet}}
	m.sync(proto.SyncRequest{Host: host})
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	dave := newDesktop(t, base)
	signup(t, dave, "dave@example.com", roleConsumer, "")
	for _, c := range []struct {
		who  *client
		name string
	}{{carol, "web"}, {carol, "db"}, {dave, "other"}} {
		if code := c.who.do("POST", "/api/v1/vps", map[string]any{"name": c.name, "image": "ubuntu-24.04", "size": "medium"}, nil); code != 200 {
			t.Fatalf("create %s: %d", c.name, code)
		}
	}
	s.assignOnce()
	ids := map[string]string{}
	for _, n := range []string{"web", "db", "other"} {
		var id string
		s.db.QueryRow(`SELECT id FROM vps WHERE name = ?`, n).Scan(&id)
		ids[n] = id
	}
	var added struct{ ID, Token string }
	if code := admin.do("POST", "/api/v1/admin/gateways", map[string]any{"name": "dubai-1", "endpoint": "gw1.meshly.example", "egress_ip": "5.161.10.20"}, &added); code != 200 {
		t.Fatalf("add a gateway: %d", code)
	}
	gwKey := newPub(t)
	st, _ := gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, Addresses: []string{"5.161.10.20"}})
	admin.do("POST", "/api/v1/admin/gateways/"+added.ID+"/ips", map[string]any{"ip": "5.161.10.30"}, nil)
	admin.do("POST", "/api/v1/admin/gateways/"+added.ID+"/ips", map[string]any{"ip": "5.161.10.31"}, nil)
	var v vpsView
	var e struct {
		Error string `json:"error"`
	}
	if code := carol.do("PUT", "/api/v1/vps/db/network", map[string]any{"mode": "private"}, freshView(&v)); code != 200 {
		t.Fatalf("db's network: %d", code)
	}
	if code := carol.do("POST", "/api/v1/vps/web/public-ip", nil, freshView(&v)); code != 200 || v.PublicIP != "5.161.10.30" ||
		v.PrivateIP != "100.64.4.2" || v.Firewall == nil || v.Firewall.On || !v.Firewall.Applies || len(v.Firewall.Rules) != 0 {
		t.Fatalf("web takes an address: %d %+v %+v", code, v, v.Firewall)
	}
	keys := map[string]string{"web": newPub(t), "db": newPub(t)}
	m.sync(proto.SyncRequest{Host: host, VPS: []proto.VPSReport{
		{ID: ids["web"], Generation: 1, State: proto.VPSRunning, WGKey: keys["web"]},
		{ID: ids["db"], Generation: 1, State: proto.VPSRunning, WGKey: keys["db"]}}})
	sync := func() {
		t.Helper()
		st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version})
	}
	sync()
	if p, _ := peerOf(st, ids["web"]); p.PublicIP != "5.161.10.30" || p.Firewall != nil {
		t.Fatalf("no firewall yet: everything gets in: %+v", p)
	}

	// The list shows each VPS's addresses, its own only.
	var list []vpsView
	if code := carol.do("GET", "/api/v1/vps", nil, &list); code != 200 || len(list) != 2 {
		t.Fatalf("list: %d %+v", code, list)
	}
	for _, x := range list {
		if (x.Name == "web" && (x.PublicIP != "5.161.10.30" || x.PrivateIP != "100.64.4.2" || x.ID != ids["web"])) ||
			(x.Name == "db" && (x.PublicIP != "" || x.PrivateIP != "100.64.4.1")) || x.Firewall != nil || x.Network != nil {
			t.Fatalf("list entry: %+v", x)
		}
	}

	// Bad rules are refused whole, and change nothing.
	for _, bad := range [][]map[string]any{
		{{"proto": "tcp", "ports": "22"}, {"proto": "tcp", "ports": "99999"}},
		{{"proto": "tcp", "ports": "22", "from": "evil; flush ruleset"}},
		{{"proto": "gre"}},
		{{"proto": "icmp", "ports": "8"}},
		{{"proto": "tcp", "ports": "22", "note": "two\nlines"}},
	} {
		if code := carol.do("PUT", "/api/v1/vps/web/firewall", map[string]any{"on": true, "rules": bad}, &e); code != 400 {
			t.Fatalf("rules %v: %d", bad, code)
		}
	}
	many := []map[string]any{}
	for i := 0; i <= proto.FirewallMax; i++ {
		many = append(many, map[string]any{"proto": "tcp", "ports": strconv.Itoa(1000 + i)})
	}
	if code := carol.do("PUT", "/api/v1/vps/web/firewall", map[string]any{"on": true, "rules": many}, &e); code != 400 || !strings.Contains(e.Error, "at most") {
		t.Fatalf("too many rules: %d %q", code, e.Error)
	}
	if code := dave.do("PUT", "/api/v1/vps/web/firewall", map[string]any{"on": true}, nil); code != 404 {
		t.Fatalf("someone else's VPS: %d", code)
	}

	// On: only what its rules let in, in one form, a repeat dropped.
	rules := []map[string]any{
		{"proto": "TCP", "ports": " 22 ", "note": "ssh"},
		{"proto": "tcp", "ports": "5432", "from": "203.0.113.9/24", "note": "office"},
		{"proto": "udp", "ports": "60000-61000", "from": "0.0.0.0/0"},
		{"proto": "icmp"},
		{"proto": "tcp", "ports": "22"},
	}
	if code := carol.do("PUT", "/api/v1/vps/web/firewall", map[string]any{"on": true, "rules": rules}, freshView(&v)); code != 200 ||
		!v.FirewallOn || v.Firewall == nil || !v.Firewall.On || len(v.Firewall.Rules) != 4 ||
		v.Firewall.Rules[0] != (proto.FirewallRule{Proto: "tcp", Ports: "22", Note: "ssh"}) ||
		v.Firewall.Rules[1] != (proto.FirewallRule{Proto: "tcp", Ports: "5432", From: "203.0.113.0/24", Note: "office"}) ||
		v.Firewall.Rules[2] != (proto.FirewallRule{Proto: "udp", Ports: "60000-61000"}) ||
		v.Firewall.Rules[3] != (proto.FirewallRule{Proto: "icmp"}) {
		t.Fatalf("firewall: %d %+v", code, v.Firewall)
	}
	if !strings.Contains(v.Events[0].What, "only tcp 22, tcp 5432 from 203.0.113.0/24, udp 60000-61000, ping get in") {
		t.Fatalf("its activity: %+v", v.Events[0])
	}
	before := st.Version
	sync()
	p, _ := peerOf(st, ids["web"])
	if st.Version <= before || p.Firewall == nil || len(p.Firewall.Rules) != 4 ||
		p.Firewall.Rules[1] != (proto.FirewallRule{Proto: "tcp", Ports: "5432", From: "203.0.113.0/24"}) {
		t.Fatalf("the gateway's firewall for web (no notes): %+v", p.Firewall)
	}
	if p, _ := peerOf(st, ids["db"]); p.Firewall != nil {
		t.Fatalf("db has no public address: %+v", p)
	}
	// The same again changes nothing at the gateway.
	before = st.Version
	carol.do("PUT", "/api/v1/vps/web/firewall", map[string]any{"on": true, "rules": rules}, nil)
	if sync(); st.Version != before {
		t.Fatalf("the same rules moved the version: %d %d", before, st.Version)
	}
	// On with no rules: nothing gets in (but it is still a firewall).
	carol.do("PUT", "/api/v1/vps/web/firewall", map[string]any{"on": true, "rules": []any{}}, nil)
	if sync(); func() bool { p, _ := peerOf(st, ids["web"]); return p.Firewall == nil || len(p.Firewall.Rules) != 0 }() {
		t.Fatalf("closed: %+v", st.Peers)
	}
	// Off keeps its rules for later, and lets everything in.
	carol.do("PUT", "/api/v1/vps/web/firewall", map[string]any{"on": true, "rules": rules}, nil)
	if code := carol.do("PUT", "/api/v1/vps/web/firewall", map[string]any{"on": false, "rules": rules}, freshView(&v)); code != 200 ||
		v.FirewallOn || len(v.Firewall.Rules) != 4 {
		t.Fatalf("off: %d %+v", code, v.Firewall)
	}
	if sync(); func() bool { p, _ := peerOf(st, ids["web"]); return p.Firewall != nil }() {
		t.Fatalf("off, still a firewall at the gateway: %+v", st.Peers)
	}
	carol.do("PUT", "/api/v1/vps/web/firewall", map[string]any{"on": true, "rules": rules}, nil)

	// Delete protection: no delete until it is off.
	if code := carol.do("PUT", "/api/v1/vps/web/protection", map[string]any{"on": true}, freshView(&v)); code != 200 || !v.Protected {
		t.Fatalf("protect: %d %+v", code, v)
	}
	if code := carol.do("DELETE", "/api/v1/vps/web", nil, &e); code != 409 || !strings.Contains(e.Error, "delete protection") {
		t.Fatalf("a protected VPS deleted: %d %q", code, e.Error)
	}
	if code := dave.do("PUT", "/api/v1/vps/web/protection", map[string]any{"on": false}, nil); code != 404 {
		t.Fatalf("someone else's VPS: %d", code)
	}

	// Its address moves to db; the firewall stays with each VPS.
	if code := carol.do("POST", "/api/v1/vps/web/public-ip/move", map[string]any{"to": "other"}, &e); code != 404 {
		t.Fatalf("to someone else's VPS: %d %q", code, e.Error)
	}
	if code := carol.do("POST", "/api/v1/vps/web/public-ip/move", map[string]any{"to": "web"}, nil); code != 400 {
		t.Fatalf("to itself: %d", code)
	}
	if code := carol.do("POST", "/api/v1/vps/db/public-ip/move", map[string]any{"to": "web"}, &e); code != 409 {
		t.Fatalf("from one with none: %d %q", code, e.Error)
	}
	if code := carol.do("POST", "/api/v1/vps/web/public-ip/move", map[string]any{"to": "db"}, freshView(&v)); code != 200 ||
		v.Name != "db" || v.PublicIP != "5.161.10.30" || v.Network.Mode != netEgress {
		t.Fatalf("move: %d %+v", code, v)
	}
	if v, _ = vpsOf(t, carol, "web"); v.PublicIP != "" || v.Firewall.Applies || !v.Firewall.On {
		t.Fatalf("web after: %+v %+v", v, v.Firewall)
	}
	sync()
	if p, _ := peerOf(st, ids["db"]); p.PublicIP != "5.161.10.30" || p.Firewall != nil {
		t.Fatalf("db at the gateway: %+v", p)
	}
	if p, _ := peerOf(st, ids["web"]); p.PublicIP != "" {
		t.Fatalf("web still has it at the gateway: %+v", p)
	}
	var hist struct {
		History []struct {
			VPS string
			End int64
		} `json:"history"`
	}
	if code := admin.do("GET", "/api/v1/admin/addresses?ip=5.161.10.30", nil, &hist); code != 200 || len(hist.History) != 2 {
		t.Fatalf("who had it: %d %+v", code, hist)
	}
	if h := hist.History; !((h[0].VPS == "db" && h[0].End == 0 && h[1].VPS == "web" && h[1].End > 0) || (h[1].VPS == "db" && h[1].End == 0 && h[0].VPS == "web" && h[0].End > 0)) {
		t.Fatalf("who had it: %+v", h)
	}

	// Protection off: it can go.
	carol.do("PUT", "/api/v1/vps/web/protection", map[string]any{"on": false}, nil)
	if code := carol.do("DELETE", "/api/v1/vps/web", nil, nil); code != 200 {
		t.Fatalf("delete web: %d", code)
	}
}
