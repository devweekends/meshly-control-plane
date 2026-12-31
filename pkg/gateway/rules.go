// Package gateway is Meshly's gateway (decision 0044): a server Meshly rents
// near its providers, a WireGuard hub that gives VPSs their private network,
// a fixed outgoing address and public addresses of their own. It asks the
// control plane what to do (proto.GatewaySyncPath) and does it with wg(8),
// ip(8) and nft(8).
//
// The parts here are pure: the WireGuard configuration, the nftables ruleset
// and reading what WireGuard says, from what the control plane sent.
package gateway

import (
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Table is the gateway's nftables table: written whole each time (nft -f).
const Table = "meshly_gw"

// privateRanges are where a VPS's traffic may never go through the gateway:
// private, shared, loopback, link-local (cloud metadata), multicast and
// reserved addresses. Its own network is reached over the tunnel instead.
const privateRanges = "0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, " +
	"192.0.0.0/24, 192.168.0.0/16, 198.18.0.0/15, 224.0.0.0/4, 240.0.0.0/4"

// WGConfig is the gateway's WireGuard configuration for wg syncconf: its key
// and port, and one peer per VPS, which may send from its own address only.
// VPSs are behind their homes' routers: they reach the gateway, never the
// other way round, so peers have no endpoint.
func WGConfig(privateKey string, port int, peers []proto.GatewayPeer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Interface]\nPrivateKey = %s\nListenPort = %d\n", privateKey, port)
	for _, p := range peers {
		fmt.Fprintf(&b, "\n[Peer]\n# %s\nPublicKey = %s\nAllowedIPs = %s/32\n", p.VPS, p.PublicKey, p.Address)
	}
	return b.String()
}

// ValidPeers are the peers that can be written safely: real keys and
// addresses, each key and address once. A bad one is left out (and named),
// rather than every VPS losing its network.
func ValidPeers(peers []proto.GatewayPeer, valid func(string) bool) (ok []proto.GatewayPeer, bad []string) {
	keys, addrs := map[string]bool{}, map[string]bool{}
	for _, p := range peers {
		a, err := netip.ParseAddr(p.Address)
		n, nerr := netip.ParsePrefix(p.Network)
		pub := true
		if p.PublicIP != "" {
			ip, err := netip.ParseAddr(p.PublicIP)
			pub = err == nil && ip.Is4()
		}
		if !valid(p.PublicKey) || err != nil || !a.Is4() || nerr != nil || !n.Contains(a) || !pub || keys[p.PublicKey] || addrs[p.Address] {
			bad = append(bad, p.VPS)
			continue
		}
		keys[p.PublicKey], addrs[p.Address] = true, true
		ok = append(ok, p)
	}
	return ok, bad
}

// Rules is the gateway's whole nftables table, for its WireGuard interface
// iface and its internet-facing interface wan:
//
//   - VPSs on one network reach each other; nothing else crosses between
//     tunnels (WireGuard already makes each VPS send from its own address);
//   - a VPS whose traffic goes through the gateway (egress) reaches the
//     internet, never a private address and never port 25, leaving from its
//     own public address if it has one and the gateway's otherwise; each new
//     connection is logged (journald keeps them for abuse reports);
//   - what comes to a VPS's public address goes to the VPS (and the
//     address's answers come from it), from the internet or another VPS:
//     everything, or, when it has a firewall (decision 0045), only what its
//     rules let in. Its owner's other VPSs reach it whatever its rules say;
//   - what comes to a forwarded port of the gateway's own address
//     (decision 0071) goes to its VPS's port, through that VPS's firewall
//     like its public address; its answers leave from the gateway's address;
//   - VPSs can't reach the gateway itself (but ping it), and nothing on it
//     answers at the public addresses it holds for VPSs.
//
// Each TCP connection's segment size is clamped to the path's MTU: home
// links carry less than the tunnels' own.
func Rules(iface, wan string, st proto.GatewayState) string {
	var egress, held, inbound []string
	nets := map[string]bool{}
	in, out := map[string]string{}, map[string]string{}
	walls := map[string]*proto.Firewall{}
	fwd := forwardsOf(st)
	for _, p := range st.Peers {
		nets[p.Network] = true
		forwarded := fwd.to[p.Address]
		if p.Egress || p.PublicIP != "" || forwarded {
			egress = append(egress, p.Address)
		}
		if p.PublicIP != "" || forwarded {
			if p.Firewall != nil {
				walls[p.Address] = p.Firewall
				inbound = append(inbound, p.Address+" : jump "+wallChain(p.Address))
			} else {
				inbound = append(inbound, p.Address+" : accept")
			}
		}
		if p.PublicIP != "" {
			in[p.PublicIP], out[p.Address] = p.Address, p.PublicIP
			// Its address as the internet knows it too (a translated one):
			// another VPS sending there reaches it here.
			if pub := st.Translated[p.PublicIP]; pub != "" && pub != p.PublicIP {
				in[pub] = p.Address
			}
		}
	}
	held = append(held, st.Addresses...)
	for local, pub := range st.Translated {
		if slicesContains(st.Addresses, local) && pub != local {
			held = append(held, pub)
		}
	}
	var same []string
	for n := range nets {
		same = append(same, n+" . "+n)
	}
	sort.Strings(same)
	sort.Strings(egress)
	sort.Strings(inbound)
	held = uniqSorted(held)

	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	// add then delete: the table goes whether or not it was there, and the
	// new one takes its place in the same transaction.
	w("add table inet %s", Table)
	w("delete table inet %s", Table)
	w("table inet %s {", Table)
	w("\tset egress {\n\t\ttype ipv4_addr%s\n\t}", elements(egress))
	w("\tset same {\n\t\ttype ipv4_addr . ipv4_addr\n\t\tflags interval%s\n\t}", elements(same))
	w("\tset held {\n\t\ttype ipv4_addr%s\n\t}", elements(held))
	w("\tmap pub_in {\n\t\ttype ipv4_addr : ipv4_addr%s\n\t}", elements(pairs(in)))
	w("\tmap pub_out {\n\t\ttype ipv4_addr : ipv4_addr%s\n\t}", elements(pairs(out)))
	for _, pr := range []string{"tcp", "udp"} {
		w("\tset door_%s_ports {\n\t\ttype inet_service%s\n\t}", pr, elements(fwd.ports[pr]))
		w("\tmap door_%s {\n\t\ttype inet_service : ipv4_addr . inet_service%s\n\t}", pr, elements(fwd.maps[pr]))
	}
	w("\tchain pre {\n\t\ttype nat hook prerouting priority dstnat; policy accept;")
	w("\t\tip daddr @held dnat ip to ip daddr map @pub_in")
	// A forwarded port of the gateway's own address (never one it holds
	// for a VPS) goes to its VPS.
	for _, pr := range []string{"tcp", "udp"} {
		w("\t\tiifname %q fib daddr type local ip daddr != @held %s dport @door_%s_ports dnat ip to %s dport map @door_%s", wan, pr, pr, pr, pr)
	}
	w("\t}")
	w("\tchain post {\n\t\ttype nat hook postrouting priority srcnat; policy accept;")
	w("\t\toifname %q snat ip to ip saddr map @pub_out", wan)
	w("\t\toifname %q ip saddr @egress masquerade", wan)
	w("\t}")
	w("\tchain through {\n\t\ttype filter hook forward priority filter; policy drop;") // "fwd" is a word of nft's own
	w("\t\ttcp flags & (syn | rst) == syn tcp option maxseg size set rt mtu")
	w("\t\tct state established,related accept")
	w("\t\tct state invalid drop")
	w("\t\tiifname %q oifname %q ip saddr . ip daddr @same accept", iface, iface)
	w("\t\tiifname %q oifname %q tcp dport 25 drop", iface, wan)
	w("\t\tiifname %q oifname %q ip daddr { %s } drop", iface, wan, privateRanges)
	w("\t\tiifname %q oifname %q ip saddr @egress limit rate 200/second burst 400 packets log prefix \"meshly-out: \" level info", iface, wan)
	w("\t\tiifname %q oifname %q ip saddr @egress accept", iface, wan)
	// What came to a public address: its VPS's firewall says, and what no
	// rule lets in meets the chain's policy (drop).
	if len(inbound) > 0 {
		w("\t\toifname %q ct status dnat ip daddr vmap { %s }", iface, strings.Join(inbound, ", "))
	}
	w("\t}")
	addrs := make([]string, 0, len(walls))
	for a := range walls {
		addrs = append(addrs, a)
	}
	sort.Strings(addrs)
	for _, a := range addrs {
		w("\tchain %s {", wallChain(a))
		for _, r := range walls[a].Rules {
			if line := wallRule(r); line != "" {
				w("\t\t%s", line)
			}
		}
		w("\t}")
	}
	w("\tchain in {\n\t\ttype filter hook input priority filter; policy accept;")
	w("\t\tiifname %q ct state established,related accept", iface)
	w("\t\tiifname %q icmp type echo-request accept", iface)
	w("\t\tiifname %q drop", iface)
	w("\t\tip daddr @held drop")
	w("\t}")
	w("}")
	return b.String()
}

// forwards are the forwarded ports a gateway writes: those of its peers only,
// each port once (the first wins), checked.
type forwards struct {
	to    map[string]bool     // private addresses with a forward
	ports map[string][]string // by protocol: the gateway's ports
	maps  map[string][]string // by protocol: "port : address . port"
}

func forwardsOf(st proto.GatewayState) forwards {
	f := forwards{to: map[string]bool{}, ports: map[string][]string{}, maps: map[string][]string{}}
	peers := map[string]bool{}
	for _, p := range st.Peers {
		peers[p.Address] = true
	}
	seen := map[string]bool{}
	for _, x := range st.Forwards {
		key := x.Proto + "/" + strconv.Itoa(x.Port)
		if !x.Valid() || !peers[x.Address] || seen[key] {
			continue
		}
		seen[key], f.to[x.Address] = true, true
		f.ports[x.Proto] = append(f.ports[x.Proto], strconv.Itoa(x.Port))
		f.maps[x.Proto] = append(f.maps[x.Proto], strconv.Itoa(x.Port)+" : "+x.Address+" . "+strconv.Itoa(x.ToPort))
	}
	for _, pr := range []string{"tcp", "udp"} {
		sort.Strings(f.ports[pr])
		sort.Strings(f.maps[pr])
	}
	return f
}

// wallChain is the chain of the firewall of the VPS at private address a.
func wallChain(a string) string {
	return "wall_" + strings.ReplaceAll(a, ".", "_")
}

// wallRule is a firewall rule as nftables says it, or "" for one that isn't
// valid (left out: the firewall lets in less, never more).
func wallRule(r proto.FirewallRule) string {
	m, err := r.Match()
	if err != nil {
		return ""
	}
	from := ""
	if m.From != "" {
		from = "ip saddr " + m.From + " "
	}
	if m.Proto == "icmp" {
		return from + "icmp type echo-request accept"
	}
	ports := strconv.Itoa(m.Lo)
	if m.Hi != m.Lo {
		ports += "-" + strconv.Itoa(m.Hi)
	}
	return from + m.Proto + " dport " + ports + " accept"
}

func elements(xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	return "\n\t\telements = { " + strings.Join(xs, ", ") + " }"
}

func pairs(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+" : "+v)
	}
	sort.Strings(out)
	return out
}

func uniqSorted(xs []string) []string {
	sort.Strings(xs)
	out := xs[:0]
	for i, x := range xs {
		if i == 0 || x != xs[i-1] {
			out = append(out, x)
		}
	}
	return out
}

func slicesContains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// ParseDump reads `wg show IFACE dump`: after the interface's own line, one
// line per peer (public key, preshared key, endpoint, allowed IPs, latest
// handshake in seconds, bytes received, bytes sent, keepalive).
func ParseDump(out string) []proto.GatewayPeerStat {
	var stats []proto.GatewayPeerStat
	for i, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\t")
		if i == 0 || len(f) < 8 {
			continue
		}
		hs, _ := strconv.ParseInt(f[4], 10, 64)
		rx, _ := strconv.ParseInt(f[5], 10, 64)
		tx, _ := strconv.ParseInt(f[6], 10, 64)
		stats = append(stats, proto.GatewayPeerStat{PublicKey: f[0], Handshake: hs * 1000, RX: rx, TX: tx})
	}
	return stats
}

// DefaultDevice is the interface of the default route, from
// `ip -4 route show default` ("" for none).
func DefaultDevice(out string) string {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "default" {
			continue
		}
		for i := 0; i+1 < len(f); i++ {
			if f[i] == "dev" {
				return f[i+1]
			}
		}
	}
	return ""
}

// LinkUp says whether `ip link show` printed an interface that is up: UP
// among the flags between < and >.
func LinkUp(out string) bool {
	i := strings.Index(out, "<")
	j := strings.Index(out, ">")
	if i < 0 || j < i {
		return false
	}
	for _, f := range strings.Split(out[i+1:j], ",") {
		if f == "UP" {
			return true
		}
	}
	return false
}

// Addresses are the IPv4 addresses on an interface, from
// `ip -4 -o addr show dev DEV`.
func Addresses(out string) []string {
	var addrs []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		for i := 0; i+1 < len(f); i++ {
			if f[i] == "inet" {
				a, _, _ := strings.Cut(f[i+1], "/")
				addrs = append(addrs, a)
			}
		}
	}
	return addrs
}
