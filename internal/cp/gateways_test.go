package cp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/wgkey"
)

// gatewaySync is one sync of a gateway, as the gateway program makes it.
func gatewaySync(t *testing.T, base, token string, req proto.GatewaySyncRequest) (proto.GatewayState, int) {
	t.Helper()
	b, _ := json.Marshal(req)
	hr, _ := http.NewRequest("POST", base+proto.GatewaySyncPath, bytes.NewReader(b))
	hr.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st proto.GatewayState
	json.NewDecoder(resp.Body).Decode(&st)
	return st, resp.StatusCode
}

// freshView empties v for an answer: a reused one keeps the old values of
// fields the answer leaves out (omitempty).
func freshView(v *vpsView) *vpsView {
	*v = vpsView{}
	return v
}

func peerOf(st proto.GatewayState, vps string) (proto.GatewayPeer, bool) {
	for _, p := range st.Peers {
		if p.VPS == vps {
			return p, true
		}
	}
	return proto.GatewayPeer{}, false
}

func newPub(t *testing.T) string {
	_, pub, err := wgkey.New()
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// Gateways (decision 0044): the platform admin adds one and its token
// installs it; once it has said its key, VPS owners turn their networks on.
// Each owner's VPSs share a /22 and keep their addresses; a machine hears
// its VPSs' tunnels, and a gateway lists a VPS only with its current
// placement's key. Public addresses go one to one, translated ones in their
// local form, at most a few per person, back to the free ones when given
// back or deleted, and who had one when is kept. A gateway removed hands its
// networks to another, addresses unchanged.
func TestGateways(t *testing.T) {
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
	}{{carol, "web"}, {carol, "db"}, {carol, "cache"}, {dave, "other"}} {
		if code := c.who.do("POST", "/api/v1/vps", map[string]any{"name": c.name, "image": "ubuntu-24.04", "size": "medium"}, nil); code != 200 {
			t.Fatalf("create %s: %d", c.name, code)
		}
	}
	s.assignOnce()
	ids := map[string]string{}
	for _, n := range []string{"web", "db", "cache", "other"} {
		var id string
		s.db.QueryRow(`SELECT id FROM vps WHERE name = ?`, n).Scan(&id)
		ids[n] = id
	}
	var e struct {
		Error string `json:"error"`
	}

	// No gateway yet.
	if code := carol.do("PUT", "/api/v1/vps/web/network", map[string]any{"mode": "private"}, &e); code != 409 || !strings.Contains(e.Error, "no gateway") {
		t.Fatalf("no gateway: %d %q", code, e.Error)
	}
	// Only the platform admin adds one; it takes a public address or a name.
	if code := carol.do("POST", "/api/v1/admin/gateways", map[string]any{"name": "dubai-1", "endpoint": "gw1.meshly.example"}, nil); code != 403 {
		t.Fatalf("someone else added a gateway: %d", code)
	}
	for _, bad := range []string{"10.0.0.1", "localhost", "gw1.meshly.example:99999"} {
		if code := admin.do("POST", "/api/v1/admin/gateways", map[string]any{"name": "x", "endpoint": bad}, nil); code != 400 {
			t.Fatalf("endpoint %q: %d", bad, code)
		}
	}
	var added struct {
		ID, Token, Install string
	}
	if code := admin.do("POST", "/api/v1/admin/gateways", map[string]any{"name": "dubai-1", "region": "Dubai",
		"endpoint": "gw1.meshly.example", "egress_ip": "5.161.10.20"}, &added); code != 200 || added.Token == "" ||
		added.Install != "curl -fsSL https://cc.test/install-gateway.sh -o /tmp/install-gateway.sh && sudo bash /tmp/install-gateway.sh "+added.Token {
		t.Fatalf("add a gateway: %d %+v", code, added)
	}
	// Its installer, with this control plane's address in it.
	resp, err := http.Get(base + "/install-gateway.sh")
	if err != nil {
		t.Fatal(err)
	}
	script, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(script), "SERVER=https://cc.test\n") || strings.Contains(string(script), "__SERVER__") ||
		!strings.Contains(string(script), "/download/meshly-gateway-$ARCH") {
		t.Fatalf("installer:\n%s", script)
	}
	// Not running yet (no key): still no network.
	if code := carol.do("PUT", "/api/v1/vps/web/network", map[string]any{"mode": "private"}, &e); code != 409 {
		t.Fatalf("a gateway that never ran: %d", code)
	}
	gwKey := newPub(t)
	if _, code := gatewaySync(t, base, "not-a-token", proto.GatewaySyncRequest{PublicKey: gwKey}); code != 401 {
		t.Fatalf("unknown token: %d", code)
	}
	if _, code := gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: "short"}); code != 400 {
		t.Fatalf("not a key: %d", code)
	}
	st, code := gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, ListenPort: 51820, Addresses: []string{"5.161.10.20"}})
	if code != 200 || len(st.Peers) != 0 || st.Version == 0 {
		t.Fatalf("first sync: %d %+v", code, st)
	}

	// Carol's VPSs share her network; dave's has its own.
	var v vpsView
	if code := carol.do("PUT", "/api/v1/vps/web/network", map[string]any{"mode": "private"}, freshView(&v)); code != 200 || v.Network == nil ||
		v.Network.Mode != netPrivate || v.Network.Address != "100.64.4.1" || v.Network.Network != "100.64.4.0/22" ||
		v.Network.Gateway != "dubai-1 (Dubai)" || !v.Network.GatewayOnline || v.Network.EgressIP != "" || v.Network.Connected {
		t.Fatalf("web's network: %d %+v", code, v.Network)
	}
	if code := carol.do("PUT", "/api/v1/vps/db/network", map[string]any{"mode": "egress"}, freshView(&v)); code != 200 ||
		v.Network.Address != "100.64.4.2" || v.Network.Mode != netEgress || v.Network.EgressIP != "5.161.10.20" {
		t.Fatalf("db's network: %d %+v", code, v.Network)
	}
	if code := dave.do("PUT", "/api/v1/vps/other/network", map[string]any{"mode": "private"}, freshView(&v)); code != 200 || v.Network.Address != "100.64.8.1" {
		t.Fatalf("dave's network: %d %+v", code, v.Network)
	}
	if code := dave.do("PUT", "/api/v1/vps/web/network", map[string]any{"mode": ""}, nil); code != 404 {
		t.Fatalf("someone else's VPS: %d", code)
	}
	if code := carol.do("PUT", "/api/v1/vps/web/network", map[string]any{"mode": "public"}, nil); code != 400 {
		t.Fatalf("no such mode: %d", code)
	}
	// Its machine hears: the tunnel, and the network in its metadata.
	d, _ := m.sync(proto.SyncRequest{Host: host})
	sp, _ := vpsSpecOf(d, "web")
	if sp.Net == nil || *sp.Net != (proto.VPSNet{Address: "100.64.4.1", Network: "100.64.4.0/22", Gateway: "gw1.meshly.example:51820",
		GatewayKey: gwKey, MTU: proto.NetMTU}) {
		t.Fatalf("web's tunnel: %+v", sp.Net)
	}
	var meta vpsMetadata
	if json.Unmarshal(sp.Metadata, &meta); meta.Network == nil || meta.Network.PrivateIP != "100.64.4.1" || meta.Network.Gateway != proto.GatewayAddress ||
		len(meta.Network.Peers) != 1 || meta.Network.Peers[0] != (metaPeer{Name: "db", PrivateIP: "100.64.4.2"}) {
		t.Fatalf("web's metadata: %s", sp.Metadata)
	}
	if sp, _ := vpsSpecOf(d, "db"); sp.Net == nil || !sp.Net.Egress {
		t.Fatalf("db's tunnel: %+v", sp.Net)
	}
	if sp, _ := vpsSpecOf(d, "cache"); sp.Net != nil {
		t.Fatalf("cache has no network: %+v", sp.Net)
	}

	// The gateway lists each VPS once its placement has said its key.
	if st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version}); len(st.Peers) != 0 {
		t.Fatalf("peers before any key: %+v", st.Peers)
	}
	keys := map[string]string{"web": newPub(t), "db": newPub(t), "other": newPub(t)}
	report := func(gen int64, names ...string) {
		t.Helper()
		var reps []proto.VPSReport
		for _, n := range names {
			reps = append(reps, proto.VPSReport{ID: ids[n], Generation: gen, State: proto.VPSRunning, WGKey: keys[n]})
		}
		m.sync(proto.SyncRequest{Host: host, VPS: reps})
	}
	before := st.Version
	report(1, "web", "db", "other")
	st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version})
	web, ok1 := peerOf(st, ids["web"])
	db, ok2 := peerOf(st, ids["db"])
	other, ok3 := peerOf(st, ids["other"])
	if st.Version <= before || !ok1 || !ok2 || !ok3 || len(st.Peers) != 3 ||
		web != (proto.GatewayPeer{VPS: ids["web"], PublicKey: keys["web"], Address: "100.64.4.1", Network: "100.64.4.0/22"}) ||
		!db.Egress || db.Address != "100.64.4.2" || other.Network != "100.64.8.0/22" || other.Egress {
		t.Fatalf("peers: %+v", st)
	}
	// The same key again changes nothing.
	before = st.Version
	report(1, "web")
	if st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version}); st.Version != before {
		t.Fatalf("the same key moved the version: %d %d", before, st.Version)
	}
	// What the gateway hears of a tunnel shows on the VPS's page.
	gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version,
		Peers: []proto.GatewayPeerStat{{PublicKey: keys["web"], Handshake: nowMS()}}})
	if v, _ = vpsOf(t, carol, "web"); !v.Network.Connected || len(v.Network.Peers) != 1 || v.Network.Peers[0].Name != "db" {
		t.Fatalf("connected: %+v", v.Network)
	}
	// A machine that can't make the tunnel says why.
	m.sync(proto.SyncRequest{Host: host, VPS: []proto.VPSReport{{ID: ids["web"], Generation: 1, State: proto.VPSRunning, WGKey: keys["web"],
		NetError: "this machine has no WireGuard tools"}}})
	if v, _ = vpsOf(t, carol, "web"); v.Network.Error != "this machine has no WireGuard tools" {
		t.Fatalf("its error: %+v", v.Network)
	}
	report(1, "web")

	// Public addresses: the admin adds them (a translated one with its local
	// form); never a private one, nor the gateway's own.
	ipsURL := "/api/v1/admin/gateways/" + added.ID + "/ips"
	if code := admin.do("POST", ipsURL, map[string]any{"ip": "5.161.10.30"}, nil); code != 200 {
		t.Fatalf("add an address: %d", code)
	}
	if code := admin.do("POST", ipsURL, map[string]any{"ip": "5.161.10.31", "local_ip": "10.0.0.31"}, nil); code != 200 {
		t.Fatalf("add a translated address: %d", code)
	}
	for _, bad := range []map[string]any{{"ip": "10.1.1.1"}, {"ip": "5.161.10.20"}, {"ip": "5.161.10.32", "local_ip": "x"}} {
		if code := admin.do("POST", ipsURL, bad, nil); code != 400 && code != 409 {
			t.Fatalf("address %v: %d", bad, code)
		}
	}
	if code := carol.do("POST", ipsURL, map[string]any{"ip": "5.161.10.33"}, nil); code != 403 {
		t.Fatalf("someone else added an address: %d", code)
	}
	if code := carol.do("POST", "/api/v1/vps/web/public-ip", nil, freshView(&v)); code != 200 || v.Network.PublicIP != "5.161.10.30" ||
		v.Network.Mode != netEgress || v.Network.EgressIP != "5.161.10.30" {
		t.Fatalf("web takes an address: %d %+v", code, v.Network)
	}
	if code := carol.do("POST", "/api/v1/vps/web/public-ip", nil, nil); code != 409 {
		t.Fatalf("a second address: %d", code)
	}
	if code := carol.do("PUT", "/api/v1/vps/web/network", map[string]any{"mode": "private"}, &e); code != 409 || !strings.Contains(e.Error, "give that back") {
		t.Fatalf("private with a public address: %d %q", code, e.Error)
	}
	if code := carol.do("POST", "/api/v1/vps/db/public-ip", nil, freshView(&v)); code != 200 || v.Network.PublicIP != "5.161.10.31" {
		t.Fatalf("db takes the translated one: %d %+v", code, v.Network)
	}
	// At most two per person; and none left for dave.
	if code := carol.do("POST", "/api/v1/vps/cache/public-ip", nil, &e); code != 409 || !strings.Contains(e.Error, "may hold 2") {
		t.Fatalf("a third: %d %q", code, e.Error)
	}
	if code := dave.do("POST", "/api/v1/vps/other/public-ip", nil, &e); code != 409 || !strings.Contains(e.Error, "no free public address") {
		t.Fatalf("none free: %d %q", code, e.Error)
	}
	st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version,
		Addresses: []string{"5.161.10.20", "5.161.10.30"}})
	web, _ = peerOf(st, ids["web"])
	db, _ = peerOf(st, ids["db"])
	if web.PublicIP != "5.161.10.30" || !web.Egress || db.PublicIP != "10.0.0.31" || st.Translated["10.0.0.31"] != "5.161.10.31" ||
		!slices.Equal(st.Addresses, []string{"5.161.10.30", "10.0.0.31"}) {
		t.Fatalf("public addresses at the gateway: %+v", st)
	}
	d, _ = m.sync(proto.SyncRequest{Host: host})
	sp, _ = vpsSpecOf(d, "db")
	meta = vpsMetadata{}
	if json.Unmarshal(sp.Metadata, &meta); meta.Network == nil || meta.Network.PublicIP != "5.161.10.31" || meta.Network.EgressIP != "5.161.10.31" {
		t.Fatalf("db's metadata: %s", sp.Metadata)
	}
	// The admin's page: who has which, and which are on the gateway's interface.
	gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version, Addresses: []string{"5.161.10.20", "5.161.10.30"}})
	var list struct {
		Gateways []gatewayView `json:"gateways"`
	}
	if code := admin.do("GET", "/api/v1/admin/gateways", nil, &list); code != 200 || len(list.Gateways) != 1 {
		t.Fatalf("gateways: %d %+v", code, list)
	}
	g := list.Gateways[0]
	if !g.Online || !g.UpToDate || g.VPSs != 3 || g.Networks != 2 || g.PublicKey != gwKey || len(g.IPs) != 2 ||
		g.IPs[0] != (gatewayIPView{IP: "5.161.10.30", VPS: "web", Owner: "carol@example.com", OnInterface: true}) ||
		g.IPs[1] != (gatewayIPView{IP: "5.161.10.31", LocalIP: "10.0.0.31", VPS: "db", Owner: "carol@example.com"}) {
		t.Fatalf("the admin's view: %+v", g)
	}
	// Given back: free again, and who had it is kept.
	if code := carol.do("DELETE", "/api/v1/vps/web/public-ip", nil, freshView(&v)); code != 200 || v.Network.PublicIP != "" || v.Network.Mode != netPrivate {
		t.Fatalf("give it back: %d %+v", code, v.Network)
	}
	var hist struct {
		History []struct {
			IP, Kind, VPS, Owner string
			Start, End           int64
		} `json:"history"`
	}
	if code := admin.do("GET", "/api/v1/admin/addresses?ip=5.161.10.30", nil, &hist); code != 200 || len(hist.History) != 1 ||
		hist.History[0].VPS != "web" || hist.History[0].Owner != "carol@example.com" || hist.History[0].Kind != "public" || hist.History[0].End == 0 {
		t.Fatalf("who had it: %d %+v", code, hist)
	}
	if code := admin.do("GET", "/api/v1/admin/addresses?ip=100.64.4.2", nil, &hist); code != 200 || len(hist.History) != 1 || hist.History[0].VPS != "db" {
		t.Fatalf("who had a private address: %d %+v", code, hist)
	}
	// A deleted VPS's addresses go back: its public one at once, and it leaves the gateway.
	if code := carol.do("DELETE", "/api/v1/vps/db", nil, nil); code != 200 {
		t.Fatalf("delete db: %d", code)
	}
	st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version})
	if _, ok := peerOf(st, ids["db"]); ok {
		t.Fatalf("a deleted VPS at its gateway: %+v", st.Peers)
	}
	var free int
	s.db.QueryRow(`SELECT COUNT(*) FROM gateway_ips WHERE vps_id = ''`).Scan(&free)
	if free != 2 {
		t.Fatalf("free addresses after the delete: %d", free)
	}

	// A new placement: off its gateway until it says its own key.
	s.db.Exec(`UPDATE vps SET generation = 2 WHERE id = ?`, ids["web"])
	if st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version - 1}); func() bool {
		_, ok := peerOf(st, ids["web"])
		return ok
	}() {
		t.Fatalf("an older placement's key still at the gateway: %+v", st.Peers)
	}
	keys["web"] = newPub(t)
	report(2, "web")
	if st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version}); func() string {
		p, _ := peerOf(st, ids["web"])
		return p.PublicKey
	}() != keys["web"] {
		t.Fatalf("the new placement's key: %+v", st.Peers)
	}
	// A new gateway key reaches the machines at once.
	gwKey = newPub(t)
	gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: st.Version})
	if d, _ = m.sync(proto.SyncRequest{Host: host}); func() string { sp, _ := vpsSpecOf(d, "web"); return sp.Net.GatewayKey }() != gwKey {
		t.Fatal("the gateway's new key didn't reach the machine")
	}

	// Removed: its networks move to another gateway, addresses unchanged; its
	// public addresses go with it.
	var second struct{ ID, Token string }
	admin.do("POST", "/api/v1/admin/gateways", map[string]any{"name": "dubai-2", "endpoint": "5.161.10.40:51821"}, &second)
	key2 := newPub(t)
	gatewaySync(t, base, second.Token, proto.GatewaySyncRequest{PublicKey: key2})
	if code := admin.do("DELETE", "/api/v1/admin/gateways/"+added.ID, nil, nil); code != 200 {
		t.Fatalf("remove the gateway: %d", code)
	}
	if _, code := gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey}); code != 401 {
		t.Fatalf("a removed gateway's token: %d", code)
	}
	d, _ = m.sync(proto.SyncRequest{Host: host})
	if sp, _ := vpsSpecOf(d, "web"); sp.Net == nil || sp.Net.Address != "100.64.4.1" || sp.Net.Gateway != "5.161.10.40:51821" || sp.Net.GatewayKey != key2 {
		t.Fatalf("web after its gateway went: %+v", sp.Net)
	}
	if st, _ = gatewaySync(t, base, second.Token, proto.GatewaySyncRequest{PublicKey: key2}); len(st.Peers) != 2 || len(st.Addresses) != 0 {
		t.Fatalf("the second gateway: %+v", st)
	}
	if v, _ = vpsOf(t, carol, "web"); v.Network.Gateway != "dubai-2" || v.Network.Address != "100.64.4.1" {
		t.Fatalf("web's page: %+v", v.Network)
	}
	// Turned off, it keeps its address for later.
	if code := carol.do("PUT", "/api/v1/vps/web/network", map[string]any{"mode": ""}, freshView(&v)); code != 200 || v.Network.Mode != "" || v.Network.Address != "100.64.4.1" {
		t.Fatalf("off: %d %+v", code, v.Network)
	}
	if d, _ = m.sync(proto.SyncRequest{Host: host}); func() bool { sp, _ := vpsSpecOf(d, "web"); return sp.Net != nil }() {
		t.Fatal("a network turned off still reached its machine")
	}
	if st, _ = gatewaySync(t, base, second.Token, proto.GatewaySyncRequest{PublicKey: key2, HaveVersion: st.Version}); len(st.Peers) != 1 {
		t.Fatalf("turned off, still at the gateway: %+v", st.Peers)
	}
}

// VPS_EGRESS=community: every community VPS sends its traffic through a
// gateway once one runs, and its owner can't turn that off; an
// organization's VPS chooses.
func TestGatewayForcedEgress(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.VPSEgress = "community" })
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, key := promise(t, bob, "bob-laptop")
	m := enroll(t, base, key, "bob-laptop")
	host := proto.HostReport{MemTotalMB: 32000, MemAvailMB: 30000, FreeCPUMilli: 16000, FreeMemMB: 24000, HWCPUMilli: 16000, HWMemMB: 32000,
		VPSStore: true, VPSRoomMB: 200_000, VPSCan: []string{proto.VPSCanNet}}
	m.sync(proto.SyncRequest{Host: host})
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "image": "ubuntu-24.04", "size": "medium"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	s.assignOnce()
	// No gateway: it runs as before.
	d, _ := m.sync(proto.SyncRequest{Host: host})
	if sp, _ := vpsSpecOf(d, "box"); sp.Net != nil {
		t.Fatalf("a tunnel without a gateway: %+v", sp.Net)
	}
	var added struct{ ID, Token string }
	var e struct {
		Error string `json:"error"`
	}
	if code := admin.do("POST", "/api/v1/admin/gateways", map[string]any{"name": "dubai-1", "endpoint": "5.161.10.20"}, &added); code != 200 {
		t.Fatalf("add a gateway: %d", code)
	}
	gwKey := newPub(t)
	if _, code := gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey}); code != 200 {
		t.Fatalf("its first sync: %d", code)
	}
	d, _ = m.sync(proto.SyncRequest{Host: host})
	sp, _ := vpsSpecOf(d, "box")
	if sp.Net == nil || !sp.Net.Egress || sp.Net.Address != "100.64.4.1" || sp.Net.Gateway != "5.161.10.20:51820" {
		t.Fatalf("forced through the gateway: %+v", sp.Net)
	}
	var v vpsView
	if v, _ = vpsOf(t, carol, "box"); !v.Network.Forced || v.Network.Mode != netEgress || v.Network.EgressIP != "5.161.10.20" {
		t.Fatalf("its page: %+v", v.Network)
	}
	if code := carol.do("PUT", "/api/v1/vps/box/network", map[string]any{"mode": ""}, &e); code != 409 || !strings.Contains(e.Error, "can't be turned off") {
		t.Fatalf("turn it off: %d %q", code, e.Error)
	}
	var id string
	s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)
	m.sync(proto.SyncRequest{Host: host, VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning, WGKey: newPub(t)}}})
	if st, _ := gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey}); len(st.Peers) != 1 || !st.Peers[0].Egress {
		t.Fatalf("at the gateway: %+v", st.Peers)
	}
}

func TestNetAddresses(t *testing.T) {
	if p := netPrefix(1); p.String() != "100.64.4.0/22" {
		t.Fatalf("network 1: %s", p)
	}
	if p := netPrefix(netNetworks - 1); p.String() != "100.127.252.0/22" {
		t.Fatalf("the last network: %s", p)
	}
	used := map[string]bool{"100.64.4.1": true}
	if a, ok := freeAddress(netPrefix(1), used); !ok || a.String() != "100.64.4.2" {
		t.Fatalf("free: %s", a)
	}
	// Never .0 or .255.
	for i := 1; i <= 255; i++ {
		used["100.64.4."+strconv.Itoa(i)] = true
	}
	if a, _ := freeAddress(netPrefix(1), used); a.String() != "100.64.5.1" {
		t.Fatalf("after .255: %s", a)
	}
	for _, c := range []struct {
		in, out string
		ok      bool
	}{{"gw.example.com", "gw.example.com:51820", true}, {"5.161.10.20:443", "5.161.10.20:443", true},
		{"192.168.1.1", "", false}, {"gw", "", false}, {"gw.example.com:0", "", false}} {
		if out, err := gatewayEndpoint(c.in); (err == nil) != c.ok || out != c.out {
			t.Fatalf("endpoint %q: %q %v", c.in, out, err)
		}
	}
}
