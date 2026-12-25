package labguest

// A sandbox's internet (decision 0047). Every sandbox's template boots with a
// network card, eth0, whose other end is a TAP device in a network namespace
// of the sandbox's own on its machine, with nothing else in it: no route, no
// bridge, no way out. A sandbox without the internet leaves the card as its
// template had it, down and without an address.
//
// A sandbox with the internet gets an address on the card (init or the net
// op), and one name server: its machine's filter, at the TAP's address. The
// filter answers the name of every website the sandbox may reach with its
// own address, and the names of others with "no such name". The sandbox's
// programs then connect to the filter on port 80 or 443 without knowing it
// is there; it reads which website they ask for (the TLS server name, or the
// HTTP Host) and joins them to it from the machine. There is no default
// route: a program that skips the name and dials an address is told the
// network can't be reached.

import (
	"errors"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

// SandboxNet is in every guest agent that answers the net op; the host's
// agent looks for it in its guest agent's program (HasSandboxNet) before it
// says its machine can give sandboxes the internet.
const SandboxNet = "labguest/sandbox-net/v1"

// HasSandboxNet reports whether a guest agent's program answers the net op.
func HasSandboxNet(program []byte) bool {
	return strings.Contains(string(program), SandboxNet)
}

// NetConfig is a sandbox's network card's settings.
type NetConfig struct {
	Iface   string `json:"iface"`   // the card: eth0
	Address string `json:"address"` // its address and prefix: 10.66.0.2/24
	DNS     string `json:"dns"`     // its only name server, the filter: 10.66.0.1
}

var ifaceName = regexp.MustCompile(`^[a-z][a-z0-9]{0,14}$`)

// check reads a NetConfig: an interface's name, an IPv4 address with its
// prefix, and an IPv4 name server in that prefix.
func (c *NetConfig) check() (netip.Prefix, netip.Addr, error) {
	if c == nil {
		return netip.Prefix{}, netip.Addr{}, errors.New("no network settings")
	}
	if !ifaceName.MatchString(c.Iface) {
		return netip.Prefix{}, netip.Addr{}, errors.New("not a network card's name: " + c.Iface)
	}
	p, err := netip.ParsePrefix(c.Address)
	if err != nil || !p.Addr().Is4() || p.Bits() < 8 || p.Bits() > 30 {
		return netip.Prefix{}, netip.Addr{}, errors.New("not an IPv4 address with its prefix: " + c.Address)
	}
	dns, err := netip.ParseAddr(c.DNS)
	if err != nil || !dns.Is4() || !p.Contains(dns) || dns == p.Addr() {
		return netip.Prefix{}, netip.Addr{}, errors.New("the name server must be another IPv4 address on the card's network: " + c.DNS)
	}
	return p, dns, nil
}

// resolvConf is /etc/resolv.conf for a sandbox whose only name server is dns:
// the filter answers at once, so a lost answer is asked again soon.
func resolvConf(dns netip.Addr) string {
	return "# The sandbox's internet filter (decision 0047)\nnameserver " + dns.String() + "\noptions timeout:2 attempts:3\n"
}

// SetNet gives a running sandbox its network settings (OpNet), as init does
// for a sandbox that starts with the internet.
func SetNet(conn net.Conn, cfg NetConfig) error {
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	defer conn.SetDeadline(time.Time{})
	r, err := startOp(conn, Request{Op: OpNet, Net: &cfg}, 1<<16)
	if err != nil {
		return err
	}
	if !r.OK {
		return refused(r)
	}
	return nil
}
