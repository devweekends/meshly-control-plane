package cp

import (
	"slices"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// A sandbox's internet leaves only from its owner's gateway (decisions 0064
// and 0081), and a sandbox has every website unless it says. With no
// gateway, or no machine whose filter can send to one, a sandbox that didn't
// ask starts without the internet, and one that asked is refused. Its token
// reaches its machine with the gateway's proxy and pin, and the gateway
// lists it while it lives, by its token's hash. A gateway that says its
// proxy later reaches the machine at once.
// sandboxGateway starts a gateway that carries sandboxes' internet (decision
// 0081), as the platform's admin adds it: with its key and its proxy.
func sandboxGateway(t *testing.T, base string, admin *client) string {
	t.Helper()
	var added struct{ ID, Token string }
	if c := admin.do("POST", "/api/v1/admin/gateways", map[string]any{"name": "gw-test", "endpoint": "gw.meshly.example", "egress_ip": "5.161.10.30"}, &added); c != 200 {
		t.Fatalf("add a gateway: %d", c)
	}
	gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: newPub(t), ProxyPort: 443, ProxyPin: "cGluLW9mLXRoZS1nYXRld2F5"})
	return added.ID
}

func TestSandboxEgress(t *testing.T) {
	s, base := newTestServer(t)
	sandboxRegistry(t, s)
	admin, alice := newWeb(t, base), newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var k sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &k)
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted)
VALUES ('m-sb', 'trusted-1', 'x', 4000, 8192, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	checkIn := func(internet, egress bool) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		req := &proto.SyncRequest{Host: proto.HostReport{Labs: true, Arch: "amd64", AgentVersion: "v0.2.1", Sandboxes: true, SandboxInternet: internet, SandboxEgress: egress}}
		if _, _, err := recordCheckIn(tx, "m-sb", req, "", nowMS()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	checkIn(false, true) // through a gateway needs the internet: not counted
	var can bool
	if s.db.QueryRow(`SELECT sandbox_egress FROM machines WHERE id = 'm-sb'`).Scan(&can); can {
		t.Fatal("a machine without the internet sends it through a gateway")
	}
	checkIn(true, false)

	var e labErr
	create := func(body map[string]any, out any) int {
		t.Helper()
		return sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", body, out)
	}
	web := map[string]any{"allow": []string{"example.com"}}
	if c := create(map[string]any{"internet": web}, &e); c != 409 || e.Code != "not_supported" || e.Field != "internet" {
		t.Fatalf("internet, no gateway yet: %d %+v", c, e)
	}
	if c := create(map[string]any{"internet": web, "fixed_address": true}, &e); c != 409 || e.Code != "not_supported" || e.Field != "fixed_address" {
		t.Fatalf("a fixed address, no gateway yet: %d %+v", c, e)
	}
	var early sandboxView
	if c := create(map[string]any{}, &early); c != 201 || early.Internet != nil || early.OutgoingAddress != "" {
		t.Fatalf("without saying, no gateway yet: %d %+v", c, early)
	}

	// A gateway runs, an older one that takes no sandboxes' connections.
	var added struct{ ID, Token string }
	if c := admin.do("POST", "/api/v1/admin/gateways", map[string]any{"name": "dubai-1", "endpoint": "gw1.meshly.example", "egress_ip": "5.161.10.20"}, &added); c != 200 {
		t.Fatalf("add a gateway: %d", c)
	}
	gwKey := newPub(t)
	gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey})
	var info struct {
		FixedAddress    bool   `json:"fixed_address"`
		OutgoingAddress string `json:"outgoing_address"`
		EgressMachines  int    `json:"egress_machines"`
		EgressAlways    bool   `json:"egress_always"`
		InternetDefault bool   `json:"internet_default"`
	}
	// It carries no sandbox's internet: as with no gateway at all.
	if alice.do("GET", "/api/v1/sandbox-info", nil, &info); info.FixedAddress || !info.EgressAlways || !info.InternetDefault {
		t.Fatalf("sandbox info, a gateway without its proxy: %+v", info)
	}
	if c := create(map[string]any{"internet": web}, &e); c != 409 || e.Code != "not_supported" || !strings.Contains(e.Error, "443") {
		t.Fatalf("internet, a gateway without its proxy: %d %+v", c, e)
	}
	var older sandboxView
	if c := create(map[string]any{}, &older); c != 201 || older.Internet != nil || older.OutgoingAddress != "" {
		t.Fatalf("without saying, a gateway without its proxy: %d %+v", c, older)
	}

	// Updated, it takes sandboxes' connections on 443.
	gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: -1, ProxyPort: 443, ProxyPin: "b2xkLXBpbi1vZi10aGUtZ2F0ZXdheQ=="})
	if alice.do("GET", "/api/v1/sandbox-info", nil, &info); !info.FixedAddress || info.OutgoingAddress != "5.161.10.20" || info.EgressMachines != 0 {
		t.Fatalf("sandbox info: %+v", info)
	}
	if c := create(map[string]any{"internet": web}, &e); c != 503 || e.Code != "no_capacity" || !strings.Contains(e.Error, "gateway") {
		t.Fatalf("no machine sends it through a gateway: %d %+v", c, e)
	}
	var stillNone sandboxView
	if c := create(map[string]any{}, &stillNone); c != 201 || stillNone.Internet != nil {
		t.Fatalf("without saying, no machine sends it through a gateway: %d %+v", c, stillNone)
	}
	s.db.Exec(`UPDATE lab_sessions SET state = 'ended' WHERE id IN (?, ?, ?)`, early.ID, older.ID, stillNone.ID)
	checkIn(true, true)

	var sb, plain, offline sandboxView
	if c := create(map[string]any{}, &sb); c != 201 || sb.OutgoingAddress != "5.161.10.20" || sb.Internet == nil || !slices.Equal(sb.Internet.Allow, []string{"*"}) {
		t.Fatalf("create without saying: %d %+v", c, sb)
	}
	if c := create(map[string]any{"internet": web}, &plain); c != 201 || plain.OutgoingAddress != "5.161.10.20" {
		t.Fatalf("create with a list: %d %+v", c, plain)
	}
	if c := create(map[string]any{"internet": false}, &offline); c != 201 || offline.OutgoingAddress != "" || offline.Internet != nil {
		t.Fatalf("create without the internet: %d %+v", c, offline)
	}
	var token string
	s.db.QueryRow(`SELECT egress_token FROM lab_sessions WHERE id = ?`, sb.ID).Scan(&token)
	if !strings.HasPrefix(token, "sbe_") {
		t.Fatalf("its token: %q", token)
	}
	var owner string
	s.db.QueryRow(`SELECT owner FROM vps_networks WHERE gateway_id = ?`, added.ID).Scan(&owner)
	if !strings.HasPrefix(owner, "user:") {
		t.Fatalf("its owner's network: %q", owner)
	}

	// The gateway lists those with the internet, by their tokens' hashes;
	// never the one without.
	st, _ := gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: -1, ProxyPort: 443, ProxyPin: "b2xkLXBpbi1vZi10aGUtZ2F0ZXdheQ=="})
	if len(st.Sandboxes) != 2 || st.Sandboxes[0].Owner == "" || !slices.ContainsFunc(st.Sandboxes, func(x proto.GatewaySandbox) bool { return x.ID == sb.ID && x.TokenHash == hashToken(token) }) {
		t.Fatalf("the gateway's sandboxes: %+v", st.Sandboxes)
	}

	s.placeLabs()
	labOf := func(id string) proto.LabSpec {
		t.Helper()
		want, err := s.desiredLabs("m-sb")
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range want {
			if l.ID == id {
				return l
			}
		}
		t.Fatalf("%s isn't among its machine's labs", id)
		return proto.LabSpec{}
	}
	// Its machine's spec names the gateway's proxy, its pin and the token.
	if l := labOf(sb.ID); l.Egress == nil || l.Egress.Gateway != "gw1.meshly.example:443" || l.Egress.Token != token || l.Egress.Address != "5.161.10.20" {
		t.Fatalf("its machine's spec: %+v", l.Egress)
	}
	if l := labOf(offline.ID); l.Egress != nil {
		t.Fatalf("a sandbox without the internet: %+v", l.Egress)
	}
	if strings.Contains(labOf(sb.ID).Egress.String(), token) {
		t.Fatal("the spec prints its token")
	}

	// A new certificate (its pin changes): the machine hears at once.
	version := func() (v int64) {
		s.db.QueryRow(`SELECT version FROM machines WHERE id = 'm-sb'`).Scan(&v)
		return v
	}
	before := version()
	gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: -1, ProxyPort: 443, ProxyPin: "cGluLW9mLXRoZS1nYXRld2F5"})
	if l := labOf(sb.ID); version() <= before || l.Egress.Gateway != "gw1.meshly.example:443" || l.Egress.Pin != "cGluLW9mLXRoZS1nYXRld2F5" {
		t.Fatalf("after a new pin: version %d to %d, %+v", before, version(), l.Egress)
	}

	// Ended: off the gateway's list.
	if c := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/sandboxes/"+sb.ID, nil, nil); c != 204 {
		t.Fatalf("end it: %d", c)
	}
	st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: -1, ProxyPort: 443, ProxyPin: "cGluLW9mLXRoZS1nYXRld2F5"})
	if slices.ContainsFunc(st.Sandboxes, func(x proto.GatewaySandbox) bool { return x.ID == sb.ID }) {
		t.Fatalf("an ended sandbox is still listed: %+v", st.Sandboxes)
	}

	// One made without the internet gets its token when it gets it.
	var got sandboxView
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes/"+offline.ID+"/internet", true, &got); c != 200 || got.OutgoingAddress != "5.161.10.20" || got.Internet == nil || got.Internet.Allow[0] != "*" {
		t.Fatalf("given the internet: %d %+v", c, got)
	}
	st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: -1, ProxyPort: 443, ProxyPin: "cGluLW9mLXRoZS1nYXRld2F5"})
	var ids []string
	for _, x := range st.Sandboxes {
		ids = append(ids, x.ID)
	}
	slices.Sort(ids)
	want := []string{plain.ID, offline.ID}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("the gateway's sandboxes: %v, want %v", ids, want)
	}
}
