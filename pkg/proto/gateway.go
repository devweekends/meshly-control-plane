package proto

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// Gateways (decision 0044): servers Meshly runs that carry VPSs' private
// network, their fixed outgoing address and their own public addresses,
// over WireGuard. A gateway asks the control plane what to do (POST
// GatewaySyncPath, with its token as a Bearer) and does it: one WireGuard
// peer per VPS, and the nftables rules that join, separate and translate
// them.

const (
	// GatewaySyncPath is where a gateway reports and asks for its state.
	GatewaySyncPath = "/gateway/v1/sync"
	// GatewayPort is the UDP port gateways' WireGuard listens on.
	GatewayPort = 51820
	// GatewayProxyPort is the TCP port where a gateway takes sandboxes'
	// connections (decision 0064), over TLS: 443, which networks that slow
	// or block WireGuard's UDP still let through.
	GatewayProxyPort = 443
	// GatewayAddress is every gateway's own address on the private network.
	GatewayAddress = "100.64.0.1"
	// NetRange is the private network's whole range. Each network (an
	// organization, or a person in the community cloud) is a /22 in it; the
	// first /22 is the gateways'.
	NetRange = "100.64.0.0/10"
)

// GatewaySyncRequest is a gateway's report: its WireGuard key, what it has,
// what it sees of each tunnel, and the state it last applied (HaveVersion).
type GatewaySyncRequest struct {
	HaveVersion int64  `json:"have_version"`
	PublicKey   string `json:"public_key"`  // its WireGuard public key
	ListenPort  int    `json:"listen_port"` // the UDP port it listens on
	// Addresses are those on its internet-facing interface: its own, and
	// the public addresses it holds for VPSs.
	Addresses []string          `json:"addresses,omitempty"`
	Peers     []GatewayPeerStat `json:"peers,omitempty"`
	Error     string            `json:"error,omitempty"` // why applying its state failed ("" when it didn't)
	// ProxyPort and ProxyPin: where it takes sandboxes' connections over TLS
	// (decision 0064), and its certificate's key (base64 SHA-256 of the
	// public key), which machines check. 0 and "": it takes none.
	ProxyPort int    `json:"proxy_port,omitempty"`
	ProxyPin  string `json:"proxy_pin,omitempty"`
}

// GatewayPeerStat is what a gateway sees of one VPS's tunnel.
type GatewayPeerStat struct {
	PublicKey string `json:"public_key"`
	Handshake int64  `json:"handshake,omitempty"` // its last handshake (unix ms); 0: none yet
	RX        int64  `json:"rx,omitempty"`        // bytes received from it
	TX        int64  `json:"tx,omitempty"`        // bytes sent to it
}

// GatewayState is what a gateway does, whole: its peers, and the public
// addresses it puts on its internet-facing interface (as they are there:
// a translated address's local form).
type GatewayState struct {
	Version   int64         `json:"version"`
	Peers     []GatewayPeer `json:"peers"`
	Addresses []string      `json:"addresses"`
	// Translated are the addresses the provider translates (AWS's Elastic
	// IPs): each local form, with the public address the internet knows.
	Translated map[string]string `json:"translated,omitempty"`
	// Sandboxes are the sandboxes whose connections it makes (decision
	// 0064). Taken at every answer, not only a new version: a sandbox that
	// ended drops off within a sync.
	Sandboxes []GatewaySandbox `json:"sandboxes,omitempty"`
	// Forwards are the ports of the gateway's own shared address that lead
	// to a VPS (decision 0071): one public address for many VPSs, a port
	// each, instead of an address each. A gateway too old to know them
	// ignores the field.
	Forwards []GatewayForward `json:"forwards,omitempty"`
}

// GatewayForward is one port of the gateway's own address that leads to a
// port of a VPS: what comes to Port (TCP or UDP) goes to Address:ToPort.
type GatewayForward struct {
	VPS     string `json:"vps"`     // its id, for logs
	Proto   string `json:"proto"`   // tcp or udp
	Port    int    `json:"port"`    // on the gateway's own address
	Address string `json:"address"` // the VPS's private address
	ToPort  int    `json:"to_port"` // the VPS's own port
}

// ForwardPortLo and ForwardPortHi bound the gateway ports handed out for
// forwards. None is a port the gateway itself listens on (SSH, its proxy on
// 443, WireGuard's 51820), and the pool stays below Linux's range for the
// gateway's own outgoing connections (32768 and up).
const (
	ForwardPortLo = 20000
	ForwardPortHi = 32767
)

// Valid says whether f can be written into the gateway's rules safely.
func (f GatewayForward) Valid() bool {
	a, err := netip.ParseAddr(f.Address)
	return (f.Proto == "tcp" || f.Proto == "udp") && f.Port >= ForwardPortLo && f.Port <= ForwardPortHi &&
		f.ToPort >= 1 && f.ToPort <= 65535 && err == nil && a.Is4()
}

// GatewaySandbox is a sandbox a gateway makes connections for: what its
// machine's filter shows (the SHA-256 of its token, in hex), and who it is,
// for the gateway's log of connections.
type GatewaySandbox struct {
	ID        string `json:"id"`
	Owner     string `json:"owner"` // its owner's user id
	TokenHash string `json:"token_hash"`
}

// GatewayPeer is one VPS's tunnel at a gateway.
type GatewayPeer struct {
	VPS       string `json:"vps"`        // its id, for logs
	PublicKey string `json:"public_key"` // its placement's WireGuard key
	Address   string `json:"address"`    // its private address
	Network   string `json:"network"`    // its network's range: the VPSs it may reach
	// Egress: it may reach the internet through the gateway, leaving from
	// the gateway's own address.
	Egress bool `json:"egress,omitempty"`
	// PublicIP is its own public address, as it is on the gateway's
	// interface: traffic to it goes to the VPS, and the VPS's traffic leaves
	// from it (1:1). Implies Egress.
	PublicIP string `json:"public_ip,omitempty"`
	// Firewall is what may come in to its public address (decision 0045);
	// nil lets everything in. A pointer keeps GatewayPeer comparable.
	Firewall *Firewall `json:"firewall,omitempty"`
}

// Firewall is a VPS's inbound rules at its public address, as a cloud's
// security group has: what no rule allows doesn't get in. Answers to its own
// connections always do, and so does its owner's private network.
type Firewall struct {
	Rules []FirewallRule `json:"rules"`
}

// FirewallMax is how many rules one VPS's firewall may have.
const FirewallMax = 50

// FirewallRule lets one kind of traffic in.
type FirewallRule struct {
	Proto string `json:"proto"`           // tcp, udp or icmp (ping)
	Ports string `json:"ports,omitempty"` // tcp and udp: "22" or "8000-8100"
	From  string `json:"from,omitempty"`  // an IPv4 address or range (CIDR); "" = anywhere
	Note  string `json:"note,omitempty"`  // its owner's words; the gateway never uses it
}

// FirewallMatch is a rule read and checked: safe to write into nftables.
type FirewallMatch struct {
	Proto  string // tcp, udp or icmp
	Lo, Hi int    // tcp and udp: its ports, Lo <= Hi
	From   string // "" or a CIDR range, its address bits clean
}

// Match reads and checks r. Every field is checked against a strict form,
// since a gateway writes the result into its nftables rules.
func (r FirewallRule) Match() (FirewallMatch, error) {
	m := FirewallMatch{Proto: r.Proto}
	switch r.Proto {
	case "tcp", "udp":
		lo, hi, ok := strings.Cut(strings.TrimSpace(r.Ports), "-")
		if !ok {
			hi = lo
		}
		var err1, err2 error
		m.Lo, err1 = strconv.Atoi(strings.TrimSpace(lo))
		m.Hi, err2 = strconv.Atoi(strings.TrimSpace(hi))
		if err1 != nil || err2 != nil || m.Lo < 1 || m.Hi > 65535 || m.Lo > m.Hi {
			return m, fmt.Errorf("ports %q: give a port from 1 to 65535, or a range such as 8000-8100", r.Ports)
		}
	case "icmp":
		if strings.TrimSpace(r.Ports) != "" {
			return m, errors.New("ping has no ports")
		}
	default:
		return m, fmt.Errorf("%q: the kind is tcp, udp or icmp", r.Proto)
	}
	from := strings.TrimSpace(r.From)
	if from == "" || from == "0.0.0.0/0" {
		return m, nil
	}
	if !strings.Contains(from, "/") {
		from += "/32"
	}
	p, err := netip.ParsePrefix(from)
	if err != nil || !p.Addr().Is4() {
		return m, fmt.Errorf("from %q: give an IPv4 address, such as 203.0.113.7, or a range, such as 203.0.113.0/24", r.From)
	}
	if p.Bits() > 0 {
		m.From = p.Masked().String()
	}
	return m, nil
}
