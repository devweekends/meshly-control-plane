package proto

import (
	"fmt"
	"net/netip"
	"strings"
)

// The websites an agent sandbox may reach (decision 0047): the control plane
// checks a sandbox's list with CleanInternetAllow, and its machine's filter
// matches each name the sandbox asks for with InternetAllows.

// InternetMaxAllow is the most names a sandbox's allow list holds.
const InternetMaxAllow = 100

// SandboxHost reads a website's name as a sandbox's filter compares it:
// lower case, without a final dot. ok is false for an IP address, a name of
// one label (localhost), and anything that isn't a name.
func SandboxHost(name string) (string, bool) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if !hostName(name, 2) {
		return "", false
	}
	return name, true
}

// hostName: labels of letters, digits, - and _ (seen in real names), 1 to 63
// each, not starting or ending with -; at least minLabels of them; 253 in
// all; and not an IP address (the last label is not all digits).
func hostName(name string, minLabels int) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return false
	}
	labels := strings.Split(name, ".")
	if len(labels) < minLabels {
		return false
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	last := labels[len(labels)-1]
	return strings.Trim(last, "0123456789") != ""
}

// CleanInternetAllow checks a sandbox's allow list and returns it cleaned: in
// lower case, each name once, in the order given; just ["*"] when it holds
// "*". A name is example.com (that name only), *.example.com (any name under
// example.com, not example.com itself), or * (any public website). An empty
// list is no internet (nil).
func CleanInternetAllow(allow []string) ([]string, error) {
	if len(allow) > InternetMaxAllow {
		return nil, fmt.Errorf("at most %d websites", InternetMaxAllow)
	}
	var out []string
	seen := map[string]bool{}
	for _, raw := range allow {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "*" { // only *: "*." is no name
			return []string{"*"}, nil
		}
		p = strings.TrimSuffix(p, ".")
		switch {
		case strings.Contains(p, "://") || strings.ContainsAny(p, "/:?#@ "):
			return nil, fmt.Errorf("%q is not a website's name: give the name alone, like example.com", raw)
		case strings.HasPrefix(p, "*."):
			if !hostName(p[2:], 1) {
				return nil, fmt.Errorf("%q is not a website's name: *.example.com means any name under example.com", raw)
			}
		case strings.Contains(p, "*"):
			return nil, fmt.Errorf("%q: * may only stand alone or start a name (*.example.com)", raw)
		default:
			if _, err := netip.ParseAddr(p); err == nil {
				return nil, fmt.Errorf("%q is an IP address: a sandbox reaches websites by name", raw)
			}
			if !hostName(p, 2) {
				return nil, fmt.Errorf("%q is not a website's name (like example.com)", raw)
			}
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

// InternetAllows reports whether a cleaned allow list lets a sandbox reach
// host (a name SandboxHost cleaned).
func InternetAllows(allow []string, host string) bool {
	for _, p := range allow {
		switch {
		case p == "*":
			return true
		case strings.HasPrefix(p, "*."):
			if strings.HasSuffix(host, p[1:]) {
				return true
			}
		case p == host:
			return true
		}
	}
	return false
}
