package proto

// Gateways (decision 0043): servers Meshly runs that carry VPSs' private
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
}
