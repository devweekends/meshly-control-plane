package labguest

import (
	"strings"
	"testing"
)

func TestNetConfigCheck(t *testing.T) {
	good := NetConfig{Iface: "eth0", Address: "10.66.0.2/24", DNS: "10.66.0.1"}
	p, dns, err := good.check()
	if err != nil || p.String() != "10.66.0.2/24" || dns.String() != "10.66.0.1" {
		t.Fatalf("check(%+v) = %v, %v, %v", good, p, dns, err)
	}
	for _, c := range []NetConfig{
		{Iface: "", Address: "10.66.0.2/24", DNS: "10.66.0.1"},
		{Iface: "eth0; reboot", Address: "10.66.0.2/24", DNS: "10.66.0.1"},
		{Iface: "Eth0", Address: "10.66.0.2/24", DNS: "10.66.0.1"},
		{Iface: "averyveryverylongname", Address: "10.66.0.2/24", DNS: "10.66.0.1"},
		{Iface: "eth0", Address: "10.66.0.2", DNS: "10.66.0.1"},     // no prefix
		{Iface: "eth0", Address: "fd00::2/64", DNS: "fd00::1"},      // not IPv4
		{Iface: "eth0", Address: "10.66.0.2/32", DNS: "10.66.0.1"},  // no room for a name server
		{Iface: "eth0", Address: "10.66.0.2/4", DNS: "10.66.0.1"},   // too wide
		{Iface: "eth0", Address: "10.66.0.2/24", DNS: "10.67.0.1"},  // off its network
		{Iface: "eth0", Address: "10.66.0.2/24", DNS: "10.66.0.2"},  // itself
		{Iface: "eth0", Address: "10.66.0.2/24", DNS: "dns.google"}, // not an address
	} {
		if _, _, err := c.check(); err == nil {
			t.Errorf("check(%+v) passed", c)
		}
	}
	var none *NetConfig
	if _, _, err := none.check(); err == nil {
		t.Error("check(nil) passed")
	}
}

func TestResolvConfNamesOnlyTheFilter(t *testing.T) {
	_, dns, _ := (&NetConfig{Iface: "eth0", Address: "10.66.0.2/24", DNS: "10.66.0.1"}).check()
	got := resolvConf(dns)
	var servers []string
	for _, line := range strings.Split(got, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "nameserver" {
			servers = append(servers, f[1])
		}
	}
	if len(servers) != 1 || servers[0] != "10.66.0.1" || !strings.Contains(got, "options timeout:2 attempts:3") {
		t.Fatalf("resolv.conf:\n%s", got)
	}
}

func TestHasSandboxNet(t *testing.T) {
	if !HasSandboxNet([]byte("...\x00"+SandboxNet+"\x00...")) || HasSandboxNet([]byte("labguest/sandbox-ops/v1 only")) {
		t.Fatal("HasSandboxNet")
	}
}
