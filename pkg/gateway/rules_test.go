package gateway

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/wgkey"
)

func key(t *testing.T) string {
	_, pub, err := wgkey.New()
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// testState: two networks; a VPS on its network only, one through the
// gateway, one with a public address its provider translates, and an
// address held but not given.
func testState(t *testing.T) proto.GatewayState {
	return proto.GatewayState{Version: 7,
		Peers: []proto.GatewayPeer{
			{VPS: "v-web", PublicKey: key(t), Address: "100.64.4.1", Network: "100.64.4.0/22"},
			{VPS: "v-db", PublicKey: key(t), Address: "100.64.4.2", Network: "100.64.4.0/22", Egress: true},
			{VPS: "v-other", PublicKey: key(t), Address: "100.64.8.1", Network: "100.64.8.0/22", PublicIP: "10.0.0.31"},
		},
		Addresses:  []string{"10.0.0.31", "5.161.10.30"},
		Translated: map[string]string{"10.0.0.31": "5.161.10.31"},
	}
}

// The gateway's table: each network's VPSs reach each other; egress and a
// public address reach the internet, never private addresses or port 25;
// a public address goes both ways, its translated form too; the gateway
// itself is closed to VPSs, and held addresses to everyone. nftables takes
// it, where it can check (root).
func TestRules(t *testing.T) {
	st := testState(t)
	rules := Rules("mgw0", "eth0", st)
	for _, want := range []string{
		"add table inet meshly_gw\ndelete table inet meshly_gw\ntable inet meshly_gw {",
		"set egress {\n\t\ttype ipv4_addr\n\t\telements = { 100.64.4.2, 100.64.8.1 }",
		"elements = { 100.64.4.0/22 . 100.64.4.0/22, 100.64.8.0/22 . 100.64.8.0/22 }",
		"set held {\n\t\ttype ipv4_addr\n\t\telements = { 10.0.0.31, 5.161.10.30, 5.161.10.31 }",
		"map pub_in {\n\t\ttype ipv4_addr : ipv4_addr\n\t\telements = { 10.0.0.31 : 100.64.8.1, 5.161.10.31 : 100.64.8.1 }",
		"map pub_out {\n\t\ttype ipv4_addr : ipv4_addr\n\t\telements = { 100.64.8.1 : 10.0.0.31 }",
		"ip daddr @held dnat ip to ip daddr map @pub_in",
		`oifname "eth0" snat ip to ip saddr map @pub_out`,
		`oifname "eth0" ip saddr @egress masquerade`,
		"type filter hook forward priority filter; policy drop;",
		"tcp option maxseg size set rt mtu",
		`iifname "mgw0" oifname "mgw0" ip saddr . ip daddr @same accept`,
		`iifname "mgw0" oifname "eth0" tcp dport 25 drop`,
		`log prefix "meshly-out: "`,
		`oifname "mgw0" ct status dnat accept`,
		`iifname "mgw0" icmp type echo-request accept`,
		"ip daddr @held drop",
	} {
		if !strings.Contains(rules, want) {
			t.Fatalf("no %q in\n%s", want, rules)
		}
	}
	at := func(s string) int { return strings.Index(rules, s) }
	if at("tcp dport 25 drop") > at("ip saddr @egress accept") || at("100.64.0.0/10, 127.0.0.0/8") > at("ip saddr @egress accept") {
		t.Fatal("port 25 and private addresses must be dropped before egress is let through")
	}
	if at("snat ip to ip saddr map @pub_out") > at("masquerade") {
		t.Fatal("a VPS's own address goes before the gateway's")
	}
	empty := Rules("mgw0", "eth0", proto.GatewayState{})
	if strings.Contains(empty, "elements") {
		t.Fatalf("no peers, no elements:\n%s", empty)
	}
	nft, err := exec.LookPath("nft")
	if err != nil || os.Geteuid() != 0 {
		t.Log("not checked by nftables here")
		return
	}
	for _, r := range []string{rules, empty} {
		cmd := exec.Command(nft, "-c", "-f", "-")
		cmd.Stdin = strings.NewReader(r)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("nft -c: %v %s\n%s", err, out, r)
		}
	}
}

func TestWGConfig(t *testing.T) {
	st := testState(t)
	c := WGConfig("PRIVATE", 51820, st.Peers)
	if !strings.HasPrefix(c, "[Interface]\nPrivateKey = PRIVATE\nListenPort = 51820\n") ||
		strings.Count(c, "[Peer]") != 3 || !strings.Contains(c, "PublicKey = "+st.Peers[0].PublicKey+"\nAllowedIPs = 100.64.4.1/32\n") ||
		strings.Contains(c, "Endpoint") {
		t.Fatalf("config:\n%s", c)
	}
}

// A peer that can't be written is left out alone: a bad key, an address
// outside its network or twice, a key twice, a bad public address.
func TestValidPeers(t *testing.T) {
	good := key(t)
	k2 := key(t)
	ok, bad := ValidPeers([]proto.GatewayPeer{
		{VPS: "a", PublicKey: good, Address: "100.64.4.1", Network: "100.64.4.0/22"},
		{VPS: "badkey", PublicKey: "x", Address: "100.64.4.2", Network: "100.64.4.0/22"},
		{VPS: "outside", PublicKey: key(t), Address: "100.64.9.1", Network: "100.64.4.0/22"},
		{VPS: "sameaddr", PublicKey: key(t), Address: "100.64.4.1", Network: "100.64.4.0/22"},
		{VPS: "samekey", PublicKey: good, Address: "100.64.4.3", Network: "100.64.4.0/22"},
		{VPS: "badpublic", PublicKey: key(t), Address: "100.64.4.4", Network: "100.64.4.0/22", PublicIP: "nope"},
		{VPS: "b", PublicKey: k2, Address: "100.64.4.5", Network: "100.64.4.0/22", PublicIP: "5.161.10.30"},
	}, wgkey.Valid)
	if len(ok) != 2 || ok[0].VPS != "a" || ok[1].VPS != "b" || strings.Join(bad, ",") != "badkey,outside,sameaddr,samekey,badpublic" {
		t.Fatalf("ok %+v bad %v", ok, bad)
	}
}

func TestParse(t *testing.T) {
	dump := "PRIV\tPUB\t51820\toff\n" +
		"K1\t(none)\t39.40.1.2:61000\t100.64.4.1/32\t1765400000\t1200\t3400\toff\n" +
		"K2\t(none)\t(none)\t100.64.4.2/32\t0\t0\t0\toff\n"
	st := ParseDump(dump)
	if len(st) != 2 || st[0] != (proto.GatewayPeerStat{PublicKey: "K1", Handshake: 1765400000_000, RX: 1200, TX: 3400}) || st[1].Handshake != 0 {
		t.Fatalf("dump: %+v", st)
	}
	if d := DefaultDevice("default via 172.31.1.1 dev eth0 proto dhcp src 5.161.10.20 metric 100\n"); d != "eth0" {
		t.Fatalf("default device: %q", d)
	}
	if d := DefaultDevice(""); d != "" {
		t.Fatalf("no default route: %q", d)
	}
	addrs := Addresses("2: eth0    inet 5.161.10.20/32 metric 100 scope global dynamic eth0\\       valid_lft 85000sec\n" +
		"2: eth0    inet 5.161.10.30/32 scope global eth0\\       valid_lft forever\n")
	if strings.Join(addrs, ",") != "5.161.10.20,5.161.10.30" {
		t.Fatalf("addresses: %v", addrs)
	}
	if !LinkUp("4: mgw0: <POINTOPOINT,NOARP,UP,LOWER_UP> mtu 1380 state UNKNOWN") || LinkUp("4: mgw0: <POINTOPOINT,NOARP> mtu 1380 state DOWN") || LinkUp("") {
		t.Fatal("LinkUp")
	}
}
