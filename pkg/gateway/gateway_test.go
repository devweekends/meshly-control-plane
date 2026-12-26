package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/wgkey"
)

// fakeHost stands in for ip, wg and nft: it records each command, and keeps
// the interfaces and the WAN's addresses the commands make.
type fakeHost struct {
	cmds  []string
	links map[string]bool
	down  map[string]bool // interfaces that are there but down
	wan   []string        // eth0's addresses
	nft   string          // the last ruleset
}

func newFakeHost() *fakeHost {
	return &fakeHost{links: map[string]bool{"eth0": true}, down: map[string]bool{}, wan: []string{"5.161.10.20"}}
}

func (f *fakeHost) run(stdin, name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	f.cmds = append(f.cmds, line)
	switch {
	case line == "ip -4 route show default":
		return "default via 172.31.1.1 dev eth0 proto dhcp\n", nil
	case strings.HasPrefix(line, "ip link show dev "):
		if !f.links[args[3]] {
			return "Device does not exist", errors.New("exit status 1")
		}
		if f.down[args[3]] {
			return "4: " + args[3] + ": <POINTOPOINT,NOARP> mtu 1380 qdisc noop state DOWN mode DEFAULT\n", nil
		}
		return "4: " + args[3] + ": <POINTOPOINT,NOARP,UP,LOWER_UP> mtu 1380 qdisc noqueue state UNKNOWN mode DEFAULT\n", nil
	case strings.HasPrefix(line, "ip link add dev "):
		f.links[args[3]] = true
		f.down[args[3]] = true // a new interface starts down
	case strings.HasPrefix(line, "ip link set dev ") && strings.HasSuffix(line, " up"):
		f.down[args[3]] = false
	case line == "ip -4 -o addr show dev eth0":
		var out string
		for _, a := range f.wan {
			out += "2: eth0    inet " + a + "/32 scope global eth0\n"
		}
		return out, nil
	case strings.HasPrefix(line, "ip address add ") && strings.HasSuffix(line, " dev eth0"):
		f.wan = append(f.wan, strings.TrimSuffix(args[2], "/32"))
	case strings.HasPrefix(line, "ip address del ") && strings.HasSuffix(line, " dev eth0"):
		a := strings.TrimSuffix(args[2], "/32")
		var keep []string
		for _, w := range f.wan {
			if w != a {
				keep = append(keep, w)
			}
		}
		f.wan = keep
	case line == "nft list chain inet meshly_gw through":
		if f.nft == "" {
			return "Error: No such file or directory", errors.New("exit status 1")
		}
	case name == "nft":
		f.nft = stdin
	case name == "wg" && args[0] == "show":
		return "PRIV\tPUB\t51820\toff\nK1\t(none)\t39.40.1.2:61000\t100.64.4.1/32\t1765400000\t10\t20\toff\n", nil
	}
	return "", nil
}

func (f *fakeHost) has(prefix string) bool {
	for _, c := range f.cmds {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func testGateway(t *testing.T, server string) (*Gateway, *fakeHost) {
	g, err := New(Config{Server: server, Token: "tok", StateDir: t.TempDir(), WGDir: filepath.Join(t.TempDir(), "wireguard", "meshly")})
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeHost()
	g.run = f.run
	return g, f
}

// Its key is made once and kept; applying makes its interface, writes its
// firewall before its peers, turns on forwarding, and puts the addresses it
// holds on its WAN, taking away only those it put there.
func TestApply(t *testing.T) {
	g, f := testGateway(t, "https://cc.test")
	if !wgkey.Valid(g.PublicKey()) {
		t.Fatalf("its key: %q", g.PublicKey())
	}
	again, _ := New(Config{Server: "https://cc.test", Token: "tok", StateDir: g.cfg.StateDir})
	if again.PublicKey() != g.PublicKey() {
		t.Fatal("its key changed between starts")
	}
	if info, err := os.Stat(filepath.Join(g.cfg.StateDir, "private.key")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("its key file: %v %v", info, err)
	}
	st := testState(t)
	if err := g.Apply(st); err != nil {
		t.Fatal(err)
	}
	if !f.has("ip link add dev mgw0 type wireguard") || !f.has("ip address replace 100.64.0.1/10 dev mgw0") ||
		!f.has("ip link set dev mgw0 mtu 1380 up") || !f.has("sysctl -q -w net.ipv4.ip_forward=1") {
		t.Fatalf("setup: %v", f.cmds)
	}
	nftAt, wgAt := -1, -1
	for i, c := range f.cmds {
		if strings.HasPrefix(c, "nft -f -") && nftAt < 0 {
			nftAt = i
		}
		if strings.HasPrefix(c, "wg syncconf mgw0 ") {
			wgAt = i
		}
	}
	if nftAt < 0 || wgAt < 0 || nftAt > wgAt || !strings.Contains(f.nft, "table inet meshly_gw") {
		t.Fatalf("the firewall goes before the peers: %v", f.cmds)
	}
	// wg reads it where Ubuntu's AppArmor lets it, not from the state folder.
	conf, _ := os.ReadFile(filepath.Join(g.cfg.WGDir, "wg.conf"))
	if strings.Count(string(conf), "[Peer]") != 3 || !f.has("wg syncconf mgw0 "+filepath.Join(g.cfg.WGDir, "wg.conf")) {
		t.Fatalf("wg.conf:\n%s\n%v", conf, f.cmds)
	}
	if _, err := os.Stat(filepath.Join(g.cfg.StateDir, "wg.conf")); err == nil {
		t.Fatal("wg.conf is in the state folder too")
	}
	if strings.Join(f.wan, ",") != "5.161.10.20,10.0.0.31,5.161.10.30" || g.applied != 7 || g.lastErr != "" {
		t.Fatalf("addresses %v, applied %d %q", f.wan, g.applied, g.lastErr)
	}
	// One address no longer held: it goes; its own address never does, even
	// when the control plane lists it.
	st.Version, st.Addresses = 8, []string{"5.161.10.20", "5.161.10.30"}
	st.Peers = st.Peers[:2]
	st.Peers[1].PublicKey = "bad key"
	if err := g.Apply(st); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.wan, ",") != "5.161.10.20,5.161.10.30" {
		t.Fatalf("addresses after: %v", f.wan)
	}
	st.Addresses = nil
	st.Version = 9
	g.Apply(st)
	if strings.Join(f.wan, ",") != "5.161.10.20" {
		t.Fatalf("its own address must stay: %v", f.wan)
	}
	if !strings.Contains(g.lastErr, "left out 1 VPS") || !strings.Contains(g.lastErr, "v-db") {
		t.Fatalf("a bad peer is said: %q", g.lastErr)
	}
	// Something else took its firewall or its interface away: it sees so.
	if !g.inPlace() {
		t.Fatal("in place after applying")
	}
	f.nft = ""
	if g.inPlace() {
		t.Fatal("its firewall went")
	}
	g.Apply(st)
	f.down["mgw0"] = true
	if g.inPlace() {
		t.Fatal("its interface is down")
	}
	g.Apply(st)
	if !g.inPlace() {
		t.Fatal("applying brings its interface up again")
	}
	delete(f.links, "mgw0")
	if g.inPlace() {
		t.Fatal("its interface went")
	}
}

// A sync carries its key, what it applied, its error, what WireGuard sees
// and its WAN's addresses, with its token.
func TestSync(t *testing.T) {
	var got proto.GatewaySyncRequest
	var auth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != proto.GatewaySyncPath {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		json.NewDecoder(r.Body).Decode(&got)
		json.NewEncoder(w).Encode(proto.GatewayState{Version: 3, Peers: []proto.GatewayPeer{}})
	}))
	defer ts.Close()
	g, _ := testGateway(t, ts.URL+"/")
	g.applied, g.lastErr = 2, "something failed"
	st, err := g.sync(context.Background())
	if err != nil || st.Version != 3 {
		t.Fatalf("sync: %+v %v", st, err)
	}
	if auth != "Bearer tok" || got.PublicKey != g.PublicKey() || got.HaveVersion != 2 || got.Error != "something failed" ||
		got.ListenPort != proto.GatewayPort || len(got.Peers) != 1 || got.Peers[0].Handshake != 1765400000_000 ||
		strings.Join(got.Addresses, ",") != "5.161.10.20" {
		t.Fatalf("its report: %q %+v", auth, got)
	}
	bad, _ := testGateway(t, ts.URL+"/nowhere")
	if _, err := bad.sync(context.Background()); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("an error answer: %v", err)
	}
	if _, err := New(Config{Server: ts.URL}); err == nil {
		t.Fatal("a gateway with no token")
	}
}
