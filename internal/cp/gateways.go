package cp

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/wgkey"
)

// Gateways (decision 0044): servers Meshly rents near its providers that give
// VPSs a fixed place on the network, over WireGuard:
//
//   - a private network for each owner (an organization, or a person in the
//     community cloud): a /22 of 100.64.0.0/10 where each VPS keeps its
//     address wherever it moves;
//   - a fixed outgoing address: a VPS whose traffic goes through its gateway
//     (egress) leaves from the gateway's address, never from the home it
//     happens to run in;
//   - its own public address, bought by Meshly and held by the gateway,
//     translated one to one.
//
// A gateway asks here what to do (POST proto.GatewaySyncPath with its token),
// held like an agent's sync until something changes, and reports its
// WireGuard key, the addresses on its interface and when it last heard from
// each VPS. A VPS's machine makes the VPS's WireGuard key, for that placement
// only, and reports its public half (VPSReport.WGKey): a gateway lists a VPS
// only with its current placement's key, so a machine it left can't use its
// addresses.

const (
	// gatewayOnline: a gateway heard from within this long is online (its
	// sync is held for up to Hold, then it asks again at once).
	gatewayOnline = 2 * time.Minute
	// netConnected: a VPS its gateway heard from within this long is
	// connected (its machine's keepalive and WireGuard's handshakes, every
	// two minutes, keep it fresher than that).
	netConnected = 3 * time.Minute
	netPrivate   = "private" // its network only
	netEgress    = "egress"  // and all its internet traffic through the gateway
	// netNetworks is how many /22s 100.64.0.0/10 holds; the first is the
	// gateways' own.
	netNetworks = 4096
)

var errNoGateway = errors.New("Meshly's private network isn't set up yet: it has no gateway")

func gatewayWait(id string) string { return "gw:" + id }

// netOwner is the network a VPS belongs to: its organization's, or its
// owner's in the community cloud.
func netOwner(orgID, userID string) string {
	if orgID != "" {
		return "org:" + orgID
	}
	return "user:" + userID
}

// netPrefix is network idx's range: the /22 at 100.64.0.0 + idx*1024.
func netPrefix(idx int) netip.Prefix {
	v := (uint32(100)<<24 | uint32(64)<<16) + uint32(idx)*1024
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), 22)
}

// freeAddress is the lowest address in p that isn't used, never one ending
// in .0 or .255, which some programs take for a network's own.
func freeAddress(p netip.Prefix, used map[string]bool) (netip.Addr, bool) {
	for a := p.Addr().Next(); p.Contains(a); a = a.Next() {
		if b := a.As4(); b[3] != 0 && b[3] != 255 && !used[a.String()] {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// forcedEgress: this platform sends all the internet traffic of a VPS in
// organization orgID ("" for the community cloud) through a gateway
// (Config.VPSEgress).
func (s *Server) forcedEgress(orgID string) bool {
	switch s.cfg.VPSEgress {
	case "all":
		return true
	case "community":
		return orgID == ""
	}
	return false
}

// netModeOf is the network a VPS has: what its owner chose, or egress when it
// has its own public address or this platform sends all its traffic through
// a gateway.
func (s *Server) netModeOf(mode, orgID string, publicIP bool) string {
	if publicIP || s.forcedEgress(orgID) {
		return netEgress
	}
	return mode
}

// pickGateway is where a new network goes: of the gateways running (they
// said their key), the one with the fewest networks, other than not; "" for
// none.
func pickGateway(q querier, not string) string {
	var id string
	q.QueryRow(`SELECT g.id FROM gateways g WHERE g.public_key <> '' AND g.id <> ?
ORDER BY (SELECT COUNT(*) FROM vps_networks n WHERE n.gateway_id = g.id), g.created_at LIMIT 1`, not).Scan(&id)
	return id
}

// networkOf is owner's network, made on the gateway with the fewest if it
// is the owner's first. Its row stays locked until tx ends, so two VPSs that
// join at once never take the same address.
func networkOf(tx *sql.Tx, owner string, now int64) (idx int, err error) {
	err = tx.QueryRow(`SELECT idx FROM vps_networks WHERE owner = ? FOR UPDATE`, owner).Scan(&idx)
	if !errors.Is(err, sql.ErrNoRows) {
		return idx, err
	}
	gw := pickGateway(tx, "")
	if gw == "" {
		return 0, errNoGateway
	}
	// Networks are made rarely: one at a time, so two never take one index
	// (and the owner's may have been made meanwhile).
	if _, err := tx.Exec(`LOCK TABLE vps_networks IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return 0, err
	}
	if err := tx.QueryRow(`SELECT idx FROM vps_networks WHERE owner = ?`, owner).Scan(&idx); err == nil {
		return idx, nil
	}
	err = tx.QueryRow(`SELECT MIN(c.i) FROM (SELECT 1 AS i UNION SELECT idx + 1 FROM vps_networks) c
WHERE c.i < ? AND NOT EXISTS (SELECT 1 FROM vps_networks n WHERE n.idx = c.i)`, netNetworks).Scan(&idx)
	if err != nil || idx == 0 {
		return 0, errors.New("every private network is taken")
	}
	if _, err := tx.Exec(`INSERT INTO vps_networks(owner, idx, gateway_id, created_at) VALUES(?,?,?,?)`, owner, idx, gw, now); err != nil {
		return 0, err
	}
	return idx, tx.QueryRow(`SELECT idx FROM vps_networks WHERE owner = ? FOR UPDATE`, owner).Scan(&idx)
}

// joinNetwork gives VPS id its address on its owner's network, kept for its
// life: it says the address.
func joinNetwork(tx *sql.Tx, id string, now int64) (string, error) {
	var ip, orgID, userID, name string
	if err := tx.QueryRow(`SELECT net_ip, COALESCE(org_id, ''), created_by, name FROM vps WHERE id = ? FOR UPDATE`, id).
		Scan(&ip, &orgID, &userID, &name); err != nil {
		return "", err
	}
	if ip != "" {
		return ip, nil
	}
	owner := netOwner(orgID, userID)
	idx, err := networkOf(tx, owner, now)
	if err != nil {
		return "", err
	}
	used := map[string]bool{}
	rows, err := tx.Query(`SELECT net_ip FROM vps WHERE net_owner = ? AND net_ip <> '' AND state <> 'deleted'`, owner)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var a string
		rows.Scan(&a)
		used[a] = true
	}
	rows.Close()
	a, ok := freeAddress(netPrefix(idx), used)
	if !ok {
		return "", errors.New("its private network is full")
	}
	ip = a.String()
	if _, err := tx.Exec(`UPDATE vps SET net_ip = ?, net_owner = ? WHERE id = ?`, ip, owner, id); err != nil {
		return "", err
	}
	tx.Exec(`INSERT INTO vps_address_history(ip, kind, vps_id, vps_name, owner_id, start_at) VALUES(?, 'private', ?, ?, ?, ?)`,
		ip, id, name, userID, now)
	return ip, nil
}

// bumpGatewayOf marks that the peers of the gateway carrying VPS id changed,
// and says which gateway that is ("" for none), to wake once tx commits.
func bumpGatewayOf(tx *sql.Tx, vpsID string) string {
	var gw string
	tx.QueryRow(`SELECT n.gateway_id FROM vps v JOIN vps_networks n ON n.owner = v.net_owner WHERE v.id = ?`, vpsID).Scan(&gw)
	if gw != "" {
		tx.Exec(`UPDATE gateways SET version = version + 1 WHERE id = ?`, gw)
	}
	return gw
}

// machinesOnGateway are the machines running VPSs on gateway gw's networks.
func machinesOnGateway(q querier, gw string) []string {
	rows, err := q.Query(`SELECT DISTINCT v.machine_id FROM vps v JOIN vps_networks n ON n.owner = v.net_owner
WHERE n.gateway_id = ? AND v.machine_id <> '' AND v.state NOT IN ('deleted','lost','waiting')`, gw)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

// applyNet records a VPS's tunnel as its machine says (inside applyVPS):
// the WireGuard key this placement made, and why it couldn't connect. It
// says the gateway to wake when the key is new ("" otherwise).
func applyNet(tx *sql.Tx, rep proto.VPSReport, generation int64, now int64) string {
	var key, netErr string
	var gen int64
	if tx.QueryRow(`SELECT wg_key, wg_gen, net_error FROM vps WHERE id = ?`, rep.ID).Scan(&key, &gen, &netErr) != nil {
		return ""
	}
	if rep.NetError != netErr {
		tx.Exec(`UPDATE vps SET net_error = ? WHERE id = ?`, rep.NetError, rep.ID)
		if rep.NetError != "" {
			vpsEvent(tx, rep.ID, "its private network: "+rep.NetError, now)
		}
	}
	if rep.WGKey == "" || !wgkey.Valid(rep.WGKey) || (rep.WGKey == key && gen == generation) {
		return ""
	}
	tx.Exec(`UPDATE vps SET wg_key = ?, wg_gen = ?, net_handshake = 0 WHERE id = ?`, rep.WGKey, generation, rep.ID)
	return bumpGatewayOf(tx, rep.ID)
}

// --- what gateways do

// handleGatewaySync: a gateway's report in, everything it should do out,
// held up to Hold while nothing changes.
func (s *Server) handleGatewaySync(w http.ResponseWriter, r *http.Request) {
	var id string
	if err := s.db.QueryRow(`SELECT id FROM gateways WHERE token_hash = ?`, hashToken(bearer(r))).Scan(&id); err != nil {
		fail(w, http.StatusUnauthorized, "unknown gateway token")
		return
	}
	var req proto.GatewaySyncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad sync body")
		return
	}
	if !wgkey.Valid(req.PublicKey) {
		fail(w, http.StatusBadRequest, "public_key is not a WireGuard key")
		return
	}
	// The wait channel first, so a change landing before the version is
	// read still wakes this request.
	woken := s.waits.wait(gatewayWait(id))
	version, err := s.gatewayCheckIn(id, &req)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if version == req.HaveVersion {
		select {
		case <-woken:
		case <-time.After(s.cfg.Hold):
		case <-s.stopping:
		case <-r.Context().Done():
			return
		}
	}
	st, err := s.gatewayState(id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// gatewayCheckIn records a gateway's report and says its version. A new key
// reaches every VPS on its networks (their tunnels need it); the first one
// makes it a gateway networks can go on.
func (s *Server) gatewayCheckIn(id string, req *proto.GatewaySyncRequest) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := nowMS()
	var key, gwErr, pin string
	var version int64
	var proxyPort int
	if err := tx.QueryRow(`SELECT public_key, error, version, proxy_port, proxy_pin FROM gateways WHERE id = ? FOR UPDATE`, id).
		Scan(&key, &gwErr, &version, &proxyPort, &pin); err != nil {
		return 0, err
	}
	if req.ProxyPort < 0 || req.ProxyPort > 65535 || len(req.ProxyPin) > 64 {
		req.ProxyPort, req.ProxyPin = 0, ""
	}
	addrs := strings.Join(req.Addresses, ",")
	if _, err := tx.Exec(`UPDATE gateways SET public_key = ?, last_seen = ?, applied = ?, error = ?, addresses = ?, proxy_port = ?, proxy_pin = ? WHERE id = ?`,
		req.PublicKey, now, req.HaveVersion, req.Error, addrs, req.ProxyPort, req.ProxyPin, id); err != nil {
		return 0, err
	}
	if req.Error != gwErr && req.Error != "" {
		log.Printf("gateways: %s can't apply its state: %s", id, req.Error)
	}
	for _, p := range req.Peers {
		if p.Handshake > 0 {
			tx.Exec(`UPDATE vps SET net_handshake = ? WHERE wg_key = ? AND net_handshake < ?`, p.Handshake, p.PublicKey, p.Handshake-30_000)
		}
	}
	var machines []string
	if req.PublicKey != key {
		machines = machinesOnGateway(tx, id)
		log.Printf("gateways: %s's WireGuard key is %s", id, req.PublicKey)
	}
	if req.ProxyPort != proxyPort || req.ProxyPin != pin { // sandboxes' filters reach it there (decision 0064)
		machines = append(machines, egressMachinesOf(tx, id, "")...)
		if req.ProxyPort > 0 {
			log.Printf("gateways: %s takes sandboxes' connections on port %d", id, req.ProxyPort)
		}
	}
	machines = slices.Compact(slices.Sorted(slices.Values(machines)))
	for _, m := range machines {
		bumpVersion(tx, m)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	for _, m := range machines {
		s.waits.wake(m)
	}
	if key == "" {
		s.rehomeNetworks() // networks whose gateway went may come here
	}
	return version, nil
}

// gatewayState is everything gateway id should do.
func (s *Server) gatewayState(id string) (proto.GatewayState, error) {
	st := proto.GatewayState{Peers: []proto.GatewayPeer{}, Addresses: []string{}}
	if err := s.db.QueryRow(`SELECT version FROM gateways WHERE id = ?`, id).Scan(&st.Version); err != nil {
		return st, err
	}
	fw, err := s.gatewayForwards(id) // decision 0071
	if err != nil {
		return st, err
	}
	st.Forwards = fw
	forwarded := map[string]bool{}
	for _, f := range st.Forwards {
		forwarded[f.VPS] = true
	}
	rows, err := s.db.Query(`SELECT v.id, v.wg_key, v.net_ip, n.idx, v.net_mode, COALESCE(v.org_id, ''), COALESCE(i.ip, ''), COALESCE(i.local_ip, ''),
  v.firewall_on, v.firewall
FROM vps v JOIN vps_networks n ON n.owner = v.net_owner LEFT JOIN gateway_ips i ON i.vps_id = v.id AND i.gateway_id = n.gateway_id
WHERE n.gateway_id = ? AND v.wg_key <> '' AND v.wg_gen = v.generation AND v.net_ip <> ''
  AND v.state NOT IN ('deleted','deleting','lost','waiting')
ORDER BY v.net_ip`, id)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var p proto.GatewayPeer
		var idx int
		var mode, orgID, ip, local, wall string
		var wallOn bool
		if err := rows.Scan(&p.VPS, &p.PublicKey, &p.Address, &idx, &mode, &orgID, &ip, &local, &wallOn, &wall); err != nil {
			rows.Close()
			return st, err
		}
		mode = s.netModeOf(mode, orgID, ip != "")
		if mode == "" {
			continue // its owner turned its network off
		}
		p.Network, p.Egress = netPrefix(idx).String(), mode == netEgress
		if ip != "" {
			p.PublicIP = orElse(local, ip)
		}
		if ip != "" || forwarded[p.VPS] {
			p.Firewall = gatewayFirewall(wallOn, wall) // decision 0045
		}
		st.Peers = append(st.Peers, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, err
	}
	if st.Sandboxes, err = s.gatewaySandboxes(id); err != nil { // decision 0064
		return st, err
	}
	rows, err = s.db.Query(`SELECT ip, local_ip FROM gateway_ips WHERE gateway_id = ? ORDER BY ip`, id)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var ip, local string
		rows.Scan(&ip, &local)
		st.Addresses = append(st.Addresses, orElse(local, ip))
		if local != "" {
			if st.Translated == nil {
				st.Translated = map[string]string{}
			}
			st.Translated[local] = ip
		}
	}
	return st, rows.Err()
}

// orElse is a, or b when a is empty.
func orElse(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// rehomeNetworks puts each network whose gateway is gone on a running one
// (the one with the fewest networks): its VPSs keep their addresses and
// connect there. Their machines hear at once.
func (s *Server) rehomeNetworks() {
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	var owners []string
	rows, err := tx.Query(`SELECT owner FROM vps_networks n WHERE NOT EXISTS (SELECT 1 FROM gateways g WHERE g.id = n.gateway_id AND g.public_key <> '')
ORDER BY idx FOR UPDATE`)
	if err != nil {
		return
	}
	for rows.Next() {
		var o string
		rows.Scan(&o)
		owners = append(owners, o)
	}
	rows.Close()
	if len(owners) == 0 {
		return
	}
	moved := map[string]bool{}
	var gateways []string
	for _, o := range owners {
		gw := pickGateway(tx, "")
		if gw == "" {
			break
		}
		tx.Exec(`UPDATE vps_networks SET gateway_id = ? WHERE owner = ?`, gw, o)
		tx.Exec(`UPDATE gateways SET version = version + 1 WHERE id = ?`, gw)
		// Ports of the old gateway's address don't come along (decision 0071).
		closeForwards(tx, `vps_id IN (SELECT id FROM vps WHERE net_owner = ?) AND gateway_id <> ?`, nowMS(), o, gw)
		gateways = append(gateways, gw)
		mr, err := tx.Query(`SELECT DISTINCT machine_id FROM vps WHERE net_owner = ? AND machine_id <> '' AND state NOT IN ('deleted','lost','waiting')`, o)
		if err == nil {
			for mr.Next() {
				var m string
				mr.Scan(&m)
				moved[m] = true
			}
			mr.Close()
		}
		for _, m := range egressMachinesOf(tx, "", o) { // sandboxes leaving from it
			moved[m] = true
		}
	}
	for m := range moved {
		bumpVersion(tx, m)
	}
	if tx.Commit() != nil {
		return
	}
	for m := range moved {
		s.waits.wake(m)
	}
	for _, g := range gateways {
		s.waits.wake(gatewayWait(g))
	}
	log.Printf("gateways: %d network(s) moved to a running gateway", len(gateways))
}

// --- the platform admin's page (/admin/gateways)

type gatewayView struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Region    string          `json:"region,omitempty"`
	Endpoint  string          `json:"endpoint"`
	EgressIP  string          `json:"egress_ip,omitempty"`
	PublicKey string          `json:"public_key,omitempty"`
	Online    bool            `json:"online"`
	LastSeen  int64           `json:"last_seen,omitempty"`
	UpToDate  bool            `json:"up_to_date"` // it applied what it should do now
	Error     string          `json:"error,omitempty"`
	Addresses []string        `json:"addresses,omitempty"` // on its internet-facing interface
	Networks  int             `json:"networks"`
	VPSs      int             `json:"vps"`       // VPSs it carries
	Connected int             `json:"connected"` // of those, heard from lately
	IPs       []gatewayIPView `json:"ips"`
	Created   int64           `json:"created"`
}

type gatewayIPView struct {
	IP          string `json:"ip"`
	LocalIP     string `json:"local_ip,omitempty"`
	VPS         string `json:"vps,omitempty"` // the VPS it is given to
	Owner       string `json:"owner,omitempty"`
	OnInterface bool   `json:"on_interface"` // its gateway has it (its local form) on its interface
}

func (s *Server) gatewayViews() ([]gatewayView, error) {
	rows, err := s.db.Query(`SELECT g.id, g.name, g.region, g.endpoint, g.egress_ip, g.public_key, g.last_seen, g.version = g.applied, g.error,
  g.addresses, g.created_at, (SELECT COUNT(*) FROM vps_networks n WHERE n.gateway_id = g.id)
FROM gateways g ORDER BY g.created_at`)
	if err != nil {
		return nil, err
	}
	out := []gatewayView{}
	now := nowMS()
	for rows.Next() {
		var g gatewayView
		var addrs string
		if err := rows.Scan(&g.ID, &g.Name, &g.Region, &g.Endpoint, &g.EgressIP, &g.PublicKey, &g.LastSeen, &g.UpToDate, &g.Error,
			&addrs, &g.Created, &g.Networks); err != nil {
			rows.Close()
			return nil, err
		}
		g.Online = g.LastSeen > now-gatewayOnline.Milliseconds()
		if addrs != "" {
			g.Addresses = strings.Split(addrs, ",")
		}
		g.IPs = []gatewayIPView{}
		out = append(out, g)
	}
	rows.Close()
	for i := range out {
		g := &out[i]
		if st, err := s.gatewayState(g.ID); err == nil {
			g.VPSs = len(st.Peers)
		}
		s.db.QueryRow(`SELECT COUNT(*) FROM vps v JOIN vps_networks n ON n.owner = v.net_owner
WHERE n.gateway_id = ? AND v.state NOT IN ('deleted','lost','waiting') AND v.net_handshake > ?`, g.ID, now-netConnected.Milliseconds()).Scan(&g.Connected)
		ir, err := s.db.Query(`SELECT i.ip, i.local_ip, COALESCE(v.name, ''), COALESCE(u.email, '') FROM gateway_ips i
LEFT JOIN vps v ON v.id = i.vps_id LEFT JOIN users u ON u.id = v.created_by WHERE i.gateway_id = ? ORDER BY i.created_at`, g.ID)
		if err != nil {
			continue
		}
		for ir.Next() {
			var ip gatewayIPView
			ir.Scan(&ip.IP, &ip.LocalIP, &ip.VPS, &ip.Owner)
			ip.OnInterface = slices.Contains(g.Addresses, orElse(ip.LocalIP, ip.IP))
			g.IPs = append(g.IPs, ip)
		}
		ir.Close()
	}
	return out, nil
}

func (s *Server) handleListGateways(w http.ResponseWriter, r *http.Request, u account) {
	gws, err := s.gatewayViews()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"gateways": gws, "egress": orElse(s.cfg.VPSEgress, "optin")})
}

// gatewayEndpoint is where VPSs' tunnels reach a gateway, host:port, from
// what the admin typed (a name or an address, with or without a port).
func gatewayEndpoint(text string) (string, error) {
	text = strings.TrimSpace(text)
	host, port := text, strconv.Itoa(proto.GatewayPort)
	if h, p, err := net.SplitHostPort(text); err == nil {
		host, port = h, p
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", errors.New("its port is a number from 1 to 65535")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !publicAddr(ip) {
			return "", errors.New("its address must be a public one: VPSs reach it over the internet")
		}
	} else if !validHostname(host) {
		return "", errors.New("give its public address, or a name pointing at it (DNS only, not through Cloudflare's proxy: WireGuard is UDP)")
	}
	return net.JoinHostPort(host, port), nil
}

// validHostname: a DNS name with at least two labels.
func validHostname(h string) bool {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if len(h) > 253 || !strings.Contains(h, ".") {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// publicAddr: an IPv4 address on the internet (none of the private, shared,
// loopback, link-local, multicast or reserved ranges).
func publicAddr(ip netip.Addr) bool {
	if !ip.Is4() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, p := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4"} {
		if netip.MustParsePrefix(p).Contains(ip) {
			return false
		}
	}
	return true
}

//go:embed install-gateway.sh
var gatewayInstallScript string

// handleGatewayInstallScript serves the gateway's installer with this control
// plane's address in it.
func (s *Server) handleGatewayInstallScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	// \r out: a copy checked out with Windows line endings must still run.
	io.WriteString(w, strings.ReplaceAll(strings.ReplaceAll(gatewayInstallScript, "\r", ""), "__SERVER__", s.publicURL()))
}

// gatewayInstall is what the admin runs on a new gateway server. It saves
// the installer in /tmp, so it works from any folder (in one you can't write
// to, such as /home, curl failed with error 23).
func (s *Server) gatewayInstall(token string) string {
	return fmt.Sprintf("curl -fsSL %s/install-gateway.sh -o /tmp/install-gateway.sh && sudo bash /tmp/install-gateway.sh %s", s.publicURL(), token)
}

func (s *Server) handleAddGateway(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Name     string `json:"name"`
		Region   string `json:"region"`
		Endpoint string `json:"endpoint"`
		EgressIP string `json:"egress_ip"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Name, req.Region, req.EgressIP = strings.TrimSpace(req.Name), strings.TrimSpace(req.Region), strings.TrimSpace(req.EgressIP)
	if !plainText(req.Name, 60) || (req.Region != "" && !plainText(req.Region, 60)) {
		fail(w, 400, "name the gateway, and say where it is if you like (each up to 60 characters)")
		return
	}
	ep, err := gatewayEndpoint(req.Endpoint)
	if err != nil {
		fail(w, 400, "endpoint: "+err.Error())
		return
	}
	if req.EgressIP == "" {
		if h, _, _ := net.SplitHostPort(ep); h != "" {
			if ip, err := netip.ParseAddr(h); err == nil {
				req.EgressIP = ip.String()
			}
		}
	} else if ip, err := netip.ParseAddr(req.EgressIP); err != nil || !publicAddr(ip) {
		fail(w, 400, "egress_ip: the public address VPSs' traffic leaves from (usually the server's own)")
		return
	}
	token := newSecret()
	id := newID("gw")
	if _, err := s.db.Exec(`INSERT INTO gateways(id, name, region, endpoint, egress_ip, token_hash, created_by, created_at) VALUES(?,?,?,?,?,?,?,?)`,
		id, req.Name, req.Region, ep, req.EgressIP, hashToken(token), u.ID, nowMS()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("gateways: admin %s added %s (%s, %s)", u.Email, req.Name, id, ep)
	writeJSON(w, 200, map[string]any{"id": id, "token": token, "install": s.gatewayInstall(token)})
}

// handleGatewayToken gives a gateway a new token (to install it again); the
// old one stops working.
func (s *Server) handleGatewayToken(w http.ResponseWriter, r *http.Request, u account) {
	id := r.PathValue("id")
	token := newSecret()
	res, err := s.db.Exec(`UPDATE gateways SET token_hash = ? WHERE id = ?`, hashToken(token), id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 404, "no such gateway")
		return
	}
	log.Printf("gateways: admin %s made a new token for %s", u.Email, id)
	writeJSON(w, 200, map[string]any{"id": id, "token": token, "install": s.gatewayInstall(token)})
}

// handleRemoveGateway: its networks move to another gateway (their VPSs keep
// their addresses); the public addresses it held go with it.
func (s *Server) handleRemoveGateway(w http.ResponseWriter, r *http.Request, u account) {
	id := r.PathValue("id")
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var name string
	if err := tx.QueryRow(`SELECT name FROM gateways WHERE id = ? FOR UPDATE`, id).Scan(&name); err != nil {
		fail(w, 404, "no such gateway")
		return
	}
	now := nowMS()
	var machines []string
	ir, err := tx.Query(`SELECT ip FROM gateway_ips WHERE gateway_id = ? AND vps_id <> ''`, id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	var given []string
	for ir.Next() {
		var ip string
		ir.Scan(&ip)
		given = append(given, ip)
	}
	ir.Close()
	for _, ip := range given {
		if m := releaseIP(tx, ip, "its gateway, "+name+", was removed", now); m != "" {
			machines = append(machines, m)
		}
	}
	machines = append(machines, machinesOnGateway(tx, id)...)
	closeForwards(tx, `gateway_id = ?`, now, id) // its address goes with it (decision 0071)
	tx.Exec(`DELETE FROM vps_forwards WHERE gateway_id = ?`, id)
	tx.Exec(`DELETE FROM gateway_ips WHERE gateway_id = ?`, id)
	tx.Exec(`DELETE FROM gateways WHERE id = ?`, id)
	for _, m := range machines {
		bumpVersion(tx, m)
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	for _, m := range machines {
		s.waits.wake(m)
	}
	s.waits.wake(gatewayWait(id))
	log.Printf("gateways: admin %s removed %s (%s)", u.Email, name, id)
	s.rehomeNetworks()
	writeJSON(w, 200, map[string]string{"removed": id})
}

// releaseIP takes public address ip back from the VPS it was given to (inside
// tx), and says that VPS's machine ("" for none).
func releaseIP(tx *sql.Tx, ip, why string, now int64) string {
	var vpsID, machine string
	if tx.QueryRow(`SELECT i.vps_id, COALESCE(v.machine_id, '') FROM gateway_ips i LEFT JOIN vps v ON v.id = i.vps_id WHERE i.ip = ? FOR UPDATE OF i`, ip).
		Scan(&vpsID, &machine) != nil || vpsID == "" {
		return ""
	}
	tx.Exec(`UPDATE gateway_ips SET vps_id = '', given_at = 0 WHERE ip = ?`, ip)
	tx.Exec(`UPDATE vps_address_history SET end_at = ? WHERE ip = ? AND kind = 'public' AND vps_id = ? AND end_at = 0`, now, ip, vpsID)
	vpsEvent(tx, vpsID, "its public address "+ip+" is no longer its: "+why, now)
	bumpGatewayOf(tx, vpsID)
	return machine
}

func (s *Server) handleAddGatewayIP(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		IP      string `json:"ip"`
		LocalIP string `json:"local_ip"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	ip, err := netip.ParseAddr(strings.TrimSpace(req.IP))
	if err != nil || !publicAddr(ip) {
		fail(w, 400, "ip: a public IPv4 address bought for this gateway")
		return
	}
	local := ""
	if t := strings.TrimSpace(req.LocalIP); t != "" {
		l, err := netip.ParseAddr(t)
		if err != nil || !l.Is4() || l == ip {
			fail(w, 400, "local_ip: the address as it is on the gateway's interface, when the provider translates the public one (AWS: the private address it points to); leave it empty otherwise")
			return
		}
		local = l.String()
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var gwEgress string
	if err := tx.QueryRow(`SELECT egress_ip FROM gateways WHERE id = ? FOR UPDATE`, id).Scan(&gwEgress); err != nil {
		fail(w, 404, "no such gateway")
		return
	}
	if gwEgress == ip.String() {
		fail(w, 409, "that is the gateway's own address, which every VPS sending its traffic through it shares")
		return
	}
	if _, err := tx.Exec(`INSERT INTO gateway_ips(ip, gateway_id, local_ip, created_at) VALUES(?,?,?,?) ON CONFLICT (ip) DO NOTHING`,
		ip.String(), id, local, nowMS()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	var on string
	tx.QueryRow(`SELECT gateway_id FROM gateway_ips WHERE ip = ?`, ip.String()).Scan(&on)
	if on != id {
		fail(w, 409, ip.String()+" is another gateway's")
		return
	}
	tx.Exec(`UPDATE gateways SET version = version + 1 WHERE id = ?`, id)
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.waits.wake(gatewayWait(id))
	log.Printf("gateways: admin %s added %s to %s", u.Email, ip, id)
	s.handleListGateways(w, r, u)
}

func (s *Server) handleRemoveGatewayIP(w http.ResponseWriter, r *http.Request, u account) {
	id, ip := r.PathValue("id"), r.PathValue("ip")
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var on string
	if tx.QueryRow(`SELECT gateway_id FROM gateway_ips WHERE ip = ? FOR UPDATE`, ip).Scan(&on) != nil || on != id {
		fail(w, 404, "this gateway has no such address")
		return
	}
	now := nowMS()
	machine := releaseIP(tx, ip, "Meshly took it back", now)
	tx.Exec(`DELETE FROM gateway_ips WHERE ip = ?`, ip)
	tx.Exec(`UPDATE gateways SET version = version + 1 WHERE id = ?`, id)
	if machine != "" {
		bumpVersion(tx, machine)
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.waits.wake(gatewayWait(id))
	if machine != "" {
		s.waits.wake(machine)
	}
	log.Printf("gateways: admin %s removed %s from %s", u.Email, ip, id)
	s.handleListGateways(w, r, u)
}

// handleAddressHistory answers an abuse report: who had this address (a
// public one, or a private one on some network), at a time or ever.
func (s *Server) handleAddressHistory(w http.ResponseWriter, r *http.Request, u account) {
	ip, err := netip.ParseAddr(strings.TrimSpace(r.URL.Query().Get("ip")))
	if err != nil {
		fail(w, 400, "ip: the address to look up")
		return
	}
	at, _ := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
	q := `SELECT h.ip, h.kind, h.vps_name, COALESCE(u.email, ''), h.start_at, h.end_at FROM vps_address_history h
LEFT JOIN users u ON u.id = h.owner_id WHERE h.ip = ?`
	args := []any{ip.String()}
	if at > 0 {
		q += ` AND h.start_at <= ? AND (h.end_at = 0 OR h.end_at >= ?)`
		args = append(args, at, at)
	}
	rows, err := s.db.Query(q+` ORDER BY h.start_at DESC LIMIT 50`, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	type entry struct {
		IP    string `json:"ip"`
		Kind  string `json:"kind"`
		VPS   string `json:"vps"`
		Owner string `json:"owner"`
		Start int64  `json:"start"`
		End   int64  `json:"end,omitempty"`
	}
	out := []entry{}
	for rows.Next() {
		var e entry
		rows.Scan(&e.IP, &e.Kind, &e.VPS, &e.Owner, &e.Start, &e.End)
		out = append(out, e)
	}
	writeJSON(w, 200, map[string]any{"history": out})
}
