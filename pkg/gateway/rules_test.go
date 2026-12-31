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

// wallState: two VPSs with public addresses, one with a firewall (decision
// 0045) that has a bad rule or two among its good ones.
func wallState(t *testing.T) proto.GatewayState {
	return proto.GatewayState{Version: 8,
		Peers: []proto.GatewayPeer{
			{VPS: "v-shop", PublicKey: key(t), Address: "100.64.8.1", Network: "100.64.8.0/22", PublicIP: "5.161.10.40",
				Firewall: &proto.Firewall{Rules: []proto.FirewallRule{
					{Proto: "tcp", Ports: "22"},
					{Proto: "tcp", Ports: "5432", From: "203.0.113.9/24", Note: "office; evil } drop"},
					{Proto: "udp", Ports: "60000-61000", From: "0.0.0.0/0"},
					{Proto: "icmp"},
					{Proto: "tcp", Ports: "70000"},
					{Proto: "tcp", Ports: "22", From: "evil; flush ruleset"},
					{Proto: "sctp", Ports: "1"},
				}}},
			{VPS: "v-open", PublicKey: key(t), Address: "100.64.8.2", Network: "100.64.8.0/22", PublicIP: "5.161.10.41"},
		},
		Addresses: []string{"5.161.10.40", "5.161.10.41"},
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
		`oifname "mgw0" ct status dnat ip daddr vmap { 100.64.8.1 : accept }`,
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
	if strings.Contains(empty, "elements") || strings.Contains(empty, "vmap") {
		t.Fatalf("no peers, no elements:\n%s", empty)
	}
	walled := wallState(t)
	wr := Rules("mgw0", "eth0", walled)
	for _, want := range []string{
		`oifname "mgw0" ct status dnat ip daddr vmap { 100.64.8.1 : jump wall_100_64_8_1, 100.64.8.2 : accept }`,
		"chain wall_100_64_8_1 {\n\t\ttcp dport 22 accept\n\t\tip saddr 203.0.113.0/24 tcp dport 5432 accept\n" +
			"\t\tudp dport 60000-61000 accept\n\t\ticmp type echo-request accept\n\t}",
	} {
		if !strings.Contains(wr, want) {
			t.Fatalf("no %q in\n%s", want, wr)
		}
	}
	if strings.Contains(wr, "evil") || strings.Contains(wr, "70000") {
		t.Fatalf("a bad rule got in:\n%s", wr)
	}
	nft, err := exec.LookPath("nft")
	if err != nil || os.Geteuid() != 0 {
		t.Log("not checked by nftables here")
		return
	}
	for _, r := range []string{rules, empty, wr} {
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

// A firewall rule is checked strictly: only what reads as one gets written.
func TestFirewallMatch(t *testing.T) {
	for _, c := range []struct {
		r    proto.FirewallRule
		want string // wallRule's line; "" = refused
	}{
		{proto.FirewallRule{Proto: "tcp", Ports: "443"}, "tcp dport 443 accept"},
		{proto.FirewallRule{Proto: "tcp", Ports: " 80 - 81 "}, "tcp dport 80-81 accept"},
		{proto.FirewallRule{Proto: "udp", Ports: "53", From: "198.51.100.7"}, "ip saddr 198.51.100.7/32 udp dport 53 accept"},
		{proto.FirewallRule{Proto: "icmp", From: "10.1.2.3/8"}, "ip saddr 10.0.0.0/8 icmp type echo-request accept"},
		{proto.FirewallRule{Proto: "tcp", Ports: "22", From: "0.0.0.0/0"}, "tcp dport 22 accept"},
		{proto.FirewallRule{Proto: "tcp", Ports: "0"}, ""},
		{proto.FirewallRule{Proto: "tcp", Ports: "9-8"}, ""},
		{proto.FirewallRule{Proto: "tcp", Ports: ""}, ""},
		{proto.FirewallRule{Proto: "tcp", Ports: "1,2"}, ""},
		{proto.FirewallRule{Proto: "icmp", Ports: "8"}, ""},
		{proto.FirewallRule{Proto: "udp", Ports: "53", From: "2001:db8::/32"}, ""},
		{proto.FirewallRule{Proto: "udp", Ports: "53", From: "1.2.3.4/33"}, ""},
		{proto.FirewallRule{Proto: "TCP", Ports: "22"}, ""},
	} {
		if got := wallRule(c.r); got != c.want {
			t.Errorf("%+v: %q, want %q", c.r, got, c.want)
		}
	}
}

// Forwarded ports of the gateway's own address (decision 0071): each goes to
// its VPS's port, through the VPS's firewall; the VPS's answers go back
// through the gateway. Forwards to no peer, bad ones and a port given twice
// are left out. nftables takes it, where it can check (root).
func TestRulesForwards(t *testing.T) {
	st := proto.GatewayState{Version: 9,
		Peers: []proto.GatewayPeer{
			{VPS: "v-db", PublicKey: key(t), Address: "100.64.4.2", Network: "100.64.4.0/22",
				Firewall: &proto.Firewall{Rules: []proto.FirewallRule{{Proto: "tcp", Ports: "5432", From: "203.0.113.0/24"}}}},
			{VPS: "v-game", PublicKey: key(t), Address: "100.64.4.3", Network: "100.64.4.0/22", Egress: true},
		},
		Forwards: []proto.GatewayForward{
			{VPS: "v-db", Proto: "tcp", Port: 20417, Address: "100.64.4.2", ToPort: 5432},
			{VPS: "v-game", Proto: "udp", Port: 31000, Address: "100.64.4.3", ToPort: 27015},
			{VPS: "v-game", Proto: "tcp", Port: 20022, Address: "100.64.4.3", ToPort: 22},
			{VPS: "v-twice", Proto: "tcp", Port: 20417, Address: "100.64.4.3", ToPort: 80}, // taken
			{VPS: "v-gone", Proto: "tcp", Port: 20500, Address: "100.64.9.9", ToPort: 22},  // no such peer
			{VPS: "v-bad", Proto: "sctp", Port: 20501, Address: "100.64.4.3", ToPort: 22},
			{VPS: "v-bad", Proto: "tcp", Port: 22, Address: "100.64.4.3", ToPort: 22}, // the gateway's own SSH
			{VPS: "v-bad", Proto: "tcp", Port: 20502, Address: "100.64.4.3", ToPort: 70000},
		},
	}
	rules := Rules("mgw0", "eth0", st)
	for _, want := range []string{
		"set egress {\n\t\ttype ipv4_addr\n\t\telements = { 100.64.4.2, 100.64.4.3 }",
		"set door_tcp_ports {\n\t\ttype inet_service\n\t\telements = { 20022, 20417 }",
		"map door_tcp {\n\t\ttype inet_service : ipv4_addr . inet_service\n\t\telements = { 20022 : 100.64.4.3 . 22, 20417 : 100.64.4.2 . 5432 }",
		"set door_udp_ports {\n\t\ttype inet_service\n\t\telements = { 31000 }",
		"map door_udp {\n\t\ttype inet_service : ipv4_addr . inet_service\n\t\telements = { 31000 : 100.64.4.3 . 27015 }",
		`iifname "eth0" fib daddr type local ip daddr != @held tcp dport @door_tcp_ports dnat ip to tcp dport map @door_tcp`,
		`iifname "eth0" fib daddr type local ip daddr != @held udp dport @door_udp_ports dnat ip to udp dport map @door_udp`,
		`oifname "mgw0" ct status dnat ip daddr vmap { 100.64.4.2 : jump wall_100_64_4_2, 100.64.4.3 : accept }`,
		"chain wall_100_64_4_2 {\n\t\tip saddr 203.0.113.0/24 tcp dport 5432 accept\n\t}",
	} {
		if !strings.Contains(rules, want) {
			t.Fatalf("no %q in\n%s", want, rules)
		}
	}
	for _, bad := range []string{"20500", "20501", "20502", ": 100.64.4.3 . 80", "100.64.9.9"} {
		if strings.Contains(rules, bad) {
			t.Fatalf("%q got in:\n%s", bad, rules)
		}
	}
	nft, err := exec.LookPath("nft")
	if err != nil || os.Geteuid() != 0 {
		t.Log("not checked by nftables here")
		return
	}
	cmd := exec.Command(nft, "-c", "-f", "-")
	cmd.Stdin = strings.NewReader(rules)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("nft -c: %v %s\n%s", err, out, rules)
	}
}
