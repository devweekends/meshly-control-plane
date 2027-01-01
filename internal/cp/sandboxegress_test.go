package cp

import (
	"slices"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// A sandbox's fixed outgoing address (decision 0064): asked for, it needs a
// gateway running and a machine whose filter can send it there. Its token
// reaches its machine with the gateway's proxy and pin, and the gateway
// lists it while it lives, by its token's hash. A gateway that says its
// proxy later reaches the machine at once. Without asking, a sandbox uses
// its machine's internet, unless SANDBOX_EGRESS says otherwise.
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
	if c := create(map[string]any{"internet": web, "fixed_address": true}, &e); c != 409 || e.Code != "not_supported" || e.Field != "fixed_address" {
		t.Fatalf("no gateway yet: %d %+v", c, e)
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
	}
	if alice.do("GET", "/api/v1/sandbox-info", nil, &info); !info.FixedAddress || info.OutgoingAddress != "5.161.10.20" || info.EgressMachines != 0 {
		t.Fatalf("sandbox info: %+v", info)
	}
	if c := create(map[string]any{"internet": web, "fixed_address": true}, &e); c != 503 || e.Code != "no_capacity" || !strings.Contains(e.Error, "gateway") {
		t.Fatalf("no machine sends it through a gateway: %d %+v", c, e)
	}
	checkIn(true, true)

	var sb, plain sandboxView
	if c := create(map[string]any{"internet": web, "fixed_address": true}, &sb); c != 201 || sb.OutgoingAddress != "5.161.10.20" {
		t.Fatalf("create with a fixed address: %d %+v", c, sb)
	}
	if c := create(map[string]any{"internet": web}, &plain); c != 201 || plain.OutgoingAddress != "" {
		t.Fatalf("create without: %d %+v", c, plain)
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

	// The gateway lists it, by its token's hash; never the other one.
	st, _ := gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: -1})
	if len(st.Sandboxes) != 1 || st.Sandboxes[0].ID != sb.ID || st.Sandboxes[0].TokenHash != hashToken(token) || st.Sandboxes[0].Owner == "" {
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
	// The gateway hasn't said where its proxy is: the filter gets no way out.
	if l := labOf(sb.ID); l.Egress == nil || l.Egress.Gateway != "" || l.Egress.Token != token || l.Egress.Address != "5.161.10.20" {
		t.Fatalf("its machine's spec before the proxy: %+v", l.Egress)
	}
	if l := labOf(plain.ID); l.Egress != nil {
		t.Fatalf("a sandbox without a fixed address: %+v", l.Egress)
	}
	if strings.Contains(labOf(sb.ID).Egress.String(), token) {
		t.Fatal("the spec prints its token")
	}

	// It says where: the machine hears at once.
	version := func() (v int64) {
		s.db.QueryRow(`SELECT version FROM machines WHERE id = 'm-sb'`).Scan(&v)
		return v
	}
	before := version()
	gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: -1, ProxyPort: 443, ProxyPin: "cGluLW9mLXRoZS1nYXRld2F5"})
	if l := labOf(sb.ID); version() <= before || l.Egress.Gateway != "gw1.meshly.example:443" || l.Egress.Pin != "cGluLW9mLXRoZS1nYXRld2F5" {
		t.Fatalf("after the proxy: version %d to %d, %+v", before, version(), l.Egress)
	}

	// Ended: off the gateway's list.
	if c := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/sandboxes/"+sb.ID, nil, nil); c != 204 {
		t.Fatalf("end it: %d", c)
	}
	st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: -1, ProxyPort: 443, ProxyPin: "cGluLW9mLXRoZS1nYXRld2F5"})
	if len(st.Sandboxes) != 0 {
		t.Fatalf("an ended sandbox is still listed: %+v", st.Sandboxes)
	}

	// SANDBOX_EGRESS=all: every sandbox with the internet, asked or not; one
	// made without gets its token when it gets the internet.
	s.cfg.SandboxEgress = "all"
	var forced, offline sandboxView
	if c := create(map[string]any{"internet": web}, &forced); c != 201 || forced.OutgoingAddress != "5.161.10.20" {
		t.Fatalf("forced: %d %+v", c, forced)
	}
	if c := create(map[string]any{}, &offline); c != 201 || offline.OutgoingAddress != "" {
		t.Fatalf("forced, without internet: %d %+v", c, offline)
	}
	var got sandboxView
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes/"+offline.ID+"/internet", map[string]any{"allow": []string{"pypi.org"}}, &got); c != 200 || got.OutgoingAddress != "5.161.10.20" {
		t.Fatalf("forced, given the internet: %d %+v", c, got)
	}
	st, _ = gatewaySync(t, base, added.Token, proto.GatewaySyncRequest{PublicKey: gwKey, HaveVersion: -1, ProxyPort: 443, ProxyPin: "cGluLW9mLXRoZS1nYXRld2F5"})
	var ids []string
	for _, x := range st.Sandboxes {
		ids = append(ids, x.ID)
	}
	slices.Sort(ids)
	want := []string{forced.ID, offline.ID}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("the gateway's sandboxes, forced: %v, want %v", ids, want)
	}
}
