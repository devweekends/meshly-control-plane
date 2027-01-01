package cp

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// A VPS's place on Meshly's private network (decision 0044; the gateways
// themselves are in gateways.go). Its owner turns it on: private, its
// network only (its address, 100.64.x.y, reaches the other VPSs of its
// organization, or of its owner in the community cloud, wherever each runs);
// egress, all its internet traffic through the gateway too, leaving from the
// gateway's address. A VPS may also take a public address of its own, while
// Meshly has free ones: everything sent to it reaches the VPS, and the VPS's
// traffic leaves from it. Its addresses stay the same when it moves.

// metaNetwork is what a VPS reads about its network in its metadata file.
type metaNetwork struct {
	PrivateIP string     `json:"private_ip"`
	Network   string     `json:"network"`
	Gateway   string     `json:"gateway"`             // the gateway's address on it
	EgressIP  string     `json:"egress_ip,omitempty"` // where its internet traffic comes from (egress)
	PublicIP  string     `json:"public_ip,omitempty"` // its own public address
	Peers     []metaPeer `json:"peers"`               // the other VPSs on its network
}

type metaPeer struct {
	Name      string `json:"name"`
	PrivateIP string `json:"private_ip"`
}

// vpsNet is one VPS's network as its machine hears it: spec is nil while it
// has no gateway to connect to.
type vpsNet struct {
	spec *proto.VPSNet
	meta *metaNetwork
}

// machineNets are the networks of the VPSs on a machine, by VPS.
func (s *Server) machineNets(machineID string) map[string]vpsNet {
	s.joinForced(machineID)
	rows, err := s.db.Query(`SELECT v.id, v.net_mode, v.net_ip, v.net_owner, COALESCE(v.org_id, ''), COALESCE(n.idx, -1),
  COALESCE(g.endpoint, ''), COALESCE(g.public_key, ''), COALESCE(g.egress_ip, ''), COALESCE(i.ip, '')
FROM vps v LEFT JOIN vps_networks n ON n.owner = v.net_owner LEFT JOIN gateways g ON g.id = n.gateway_id
LEFT JOIN gateway_ips i ON i.vps_id = v.id
WHERE v.machine_id = ? AND v.net_ip <> '' AND v.state NOT IN ('deleted','deleting','lost','waiting')`, machineID)
	if err != nil {
		return nil
	}
	out := map[string]vpsNet{}
	ownerOf := map[string]string{}
	for rows.Next() {
		var id, mode, ip, owner, orgID, endpoint, key, egressIP, pub string
		var idx int
		if rows.Scan(&id, &mode, &ip, &owner, &orgID, &idx, &endpoint, &key, &egressIP, &pub) != nil {
			continue
		}
		mode = s.netModeOf(mode, orgID, pub != "")
		if mode == "" || idx < 0 {
			continue
		}
		n := vpsNet{meta: &metaNetwork{PrivateIP: ip, Network: netPrefix(idx).String(), Gateway: proto.GatewayAddress, PublicIP: pub}}
		if mode == netEgress {
			n.meta.EgressIP = orElse(pub, egressIP)
		}
		if endpoint != "" && key != "" {
			n.spec = &proto.VPSNet{Address: ip, Network: n.meta.Network, Gateway: endpoint, GatewayKey: key,
				Egress: mode == netEgress, MTU: proto.NetMTU}
		}
		out[id], ownerOf[id] = n, owner
	}
	rows.Close()
	peers := map[string][]metaPeer{}
	for id, n := range out {
		owner := ownerOf[id]
		if _, ok := peers[owner]; !ok {
			peers[owner] = s.netPeers(owner)
		}
		n.meta.Peers = []metaPeer{}
		for _, p := range peers[owner] {
			if p.PrivateIP != n.meta.PrivateIP {
				n.meta.Peers = append(n.meta.Peers, p)
			}
		}
	}
	return out
}

// netPeers are the VPSs on owner's network, by address.
func (s *Server) netPeers(owner string) []metaPeer {
	rows, err := s.db.Query(`SELECT v.name, v.net_ip, v.net_mode, COALESCE(v.org_id, ''), EXISTS (SELECT 1 FROM gateway_ips i WHERE i.vps_id = v.id)
FROM vps v WHERE v.net_owner = ? AND v.net_ip <> '' AND v.state NOT IN ('deleted','deleting','lost') ORDER BY v.net_ip`, owner)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []metaPeer
	for rows.Next() {
		var p metaPeer
		var mode, orgID string
		var pub bool
		if rows.Scan(&p.Name, &p.PrivateIP, &mode, &orgID, &pub) == nil && s.netModeOf(mode, orgID, pub) != "" {
			out = append(out, p)
		}
	}
	return out
}

// joinForced gives each VPS on a machine whose traffic this platform sends
// through a gateway (Config.VPSEgress) its address, once a gateway runs.
func (s *Server) joinForced(machineID string) {
	if s.cfg.VPSEgress != "all" && s.cfg.VPSEgress != "community" {
		return
	}
	q := `SELECT id FROM vps WHERE machine_id = ? AND net_ip = '' AND state NOT IN ('deleted','deleting','lost','waiting')`
	if s.cfg.VPSEgress == "community" {
		q += ` AND COALESCE(org_id, '') = ''`
	}
	ids := s.ids(q, machineID)
	if len(ids) == 0 || pickGateway(s.db, "") == "" {
		return
	}
	for _, id := range ids {
		tx, err := s.db.Begin()
		if err != nil {
			return
		}
		if _, err := joinNetwork(tx, id, nowMS()); err != nil {
			tx.Rollback()
			log.Printf("gateways: %s can't join its network: %v", id, err)
			return
		}
		tx.Commit()
	}
}

// leaveNetwork: VPS id is being deleted. Its public address goes back to the
// free ones, and its private address is free once it is gone. It says the
// gateway to wake.
func leaveNetwork(tx *sql.Tx, id string, now int64) string {
	var ip string
	if tx.QueryRow(`SELECT ip FROM gateway_ips WHERE vps_id = ?`, id).Scan(&ip) == nil {
		releaseIP(tx, ip, "the VPS was deleted", now)
	}
	closeForwards(tx, `vps_id = ?`, now, id) // decision 0071
	tx.Exec(`UPDATE vps_address_history SET end_at = ? WHERE vps_id = ? AND end_at = 0`, now, id)
	return bumpGatewayOf(tx, id)
}

// netInfo is what a VPS's page says about its network.
type netInfo struct {
	Mode          string        `json:"mode"`             // what it has: "", private or egress
	Chosen        string        `json:"chosen"`           // what its owner chose
	Forced        bool          `json:"forced,omitempty"` // this platform sends all its traffic through a gateway
	Available     bool          `json:"available"`        // Meshly has a gateway running
	Address       string        `json:"address,omitempty"`
	Network       string        `json:"network,omitempty"`
	Gateway       string        `json:"gateway,omitempty"` // its gateway's name (and where it is)
	GatewayOnline bool          `json:"gateway_online,omitempty"`
	EgressIP      string        `json:"egress_ip,omitempty"`
	PublicIP      string        `json:"public_ip,omitempty"`
	Connected     bool          `json:"connected"`
	Handshake     int64         `json:"handshake,omitempty"` // when its gateway last heard from it
	Error         string        `json:"error,omitempty"`     // why its machine couldn't connect it
	MachineCan    bool          `json:"machine_can"`         // its machine's agent can make its tunnel
	FreeIPs       int           `json:"free_ips"`            // public addresses it could take now (0 when Meshly gives out none)
	IPsOffered    bool          `json:"ips_offered"`         // Meshly gives out public addresses of their own (Config.VPSPublicIPs)
	Door          string        `json:"door,omitempty"`      // the gateway's shared address, where its forwarded ports are (decision 0071)
	Forwards      []forwardView `json:"forwards"`            // its ports there
	SSHDoor       string        `json:"ssh_door,omitempty"`  // the SSH door's address, for ssh -J
	ForwardsOn    bool          `json:"forwards_on"`         // people may open ports on the shared address (Config.VPSForwards)
	Peers         []metaPeer    `json:"peers,omitempty"`
}

func (s *Server) netOf(v vpsRow) *netInfo {
	n := &netInfo{Forced: s.forcedEgress(v.orgID), MachineCan: v.can(proto.VPSCanNet), Available: pickGateway(s.db, "") != "", Peers: []metaPeer{},
		Forwards: []forwardView{}}
	var mode, ip, owner, gwID, gwName, gwRegion, egressIP, pub string
	var idx int
	var seen, handshake int64
	err := s.db.QueryRow(`SELECT v.net_mode, v.net_ip, v.net_owner, v.net_error, v.net_handshake, COALESCE(n.idx, -1), COALESCE(g.id, ''),
  COALESCE(g.name, ''), COALESCE(g.region, ''), COALESCE(g.egress_ip, ''), COALESCE(g.last_seen, 0), COALESCE((SELECT i.ip FROM gateway_ips i WHERE i.vps_id = v.id), '')
FROM vps v LEFT JOIN vps_networks n ON n.owner = v.net_owner LEFT JOIN gateways g ON g.id = n.gateway_id WHERE v.id = ?`, v.id).
		Scan(&mode, &ip, &owner, &n.Error, &handshake, &idx, &gwID, &gwName, &gwRegion, &egressIP, &seen, &pub)
	if err != nil {
		return n
	}
	n.Chosen, n.Mode, n.Address, n.PublicIP = mode, s.netModeOf(mode, v.orgID, pub != ""), ip, pub
	now := nowMS()
	if idx >= 0 {
		n.Network = netPrefix(idx).String()
	}
	if gwName != "" {
		n.Gateway, n.GatewayOnline = gwName, seen > now-gatewayOnline.Milliseconds()
		if gwRegion != "" {
			n.Gateway += " (" + gwRegion + ")"
		}
	}
	if n.Mode == netEgress {
		n.EgressIP = orElse(pub, egressIP)
	}
	if n.Mode != "" && handshake > 0 {
		n.Handshake, n.Connected = handshake, handshake > now-netConnected.Milliseconds() && v.state == vpsRunning
	}
	n.IPsOffered, n.SSHDoor, n.ForwardsOn = s.cfg.VPSPublicIPs > 0, s.sshDoorHost(), s.cfg.VPSForwards
	switch {
	case !n.IPsOffered:
	case gwID != "":
		s.db.QueryRow(`SELECT COUNT(*) FROM gateway_ips WHERE gateway_id = ? AND vps_id = ''`, gwID).Scan(&n.FreeIPs)
	default:
		s.db.QueryRow(`SELECT COUNT(*) FROM gateway_ips i JOIN gateways g ON g.id = i.gateway_id WHERE g.public_key <> '' AND i.vps_id = ''`).Scan(&n.FreeIPs)
	}
	n.Door = s.doorOf(gwID)
	n.Forwards = s.forwardsOf(v.id, n.Door)
	if n.Mode != "" && owner != "" {
		for _, p := range s.netPeers(owner) {
			if p.PrivateIP != ip {
				n.Peers = append(n.Peers, p)
			}
		}
	}
	return n
}

// netModeText is what a VPS's activity says when its owner changes its network.
func netModeText(mode, address, by string) string {
	switch mode {
	case netPrivate:
		return "on its private network at " + address + ", turned on by " + by
	case netEgress:
		return "on its private network at " + address + ", and all its internet traffic goes through Meshly's gateway, turned on by " + by
	}
	return "its private network turned off by " + by + ": it keeps its address for when it is turned on again"
}

// handleVPSNetwork turns a VPS's network on (private, or egress) or off.
func (s *Server) handleVPSNetwork(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Mode string `json:"mode"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	var pub string
	s.db.QueryRow(`SELECT ip FROM gateway_ips WHERE vps_id = ?`, v.id).Scan(&pub)
	switch {
	case req.Mode != "" && req.Mode != netPrivate && req.Mode != netEgress:
		fail(w, 400, "mode: private (its network only), egress (all its internet traffic through Meshly's gateway too), or empty to turn it off")
		return
	case v.state == vpsDeleting || v.state == vpsLost:
		fail(w, 409, "this VPS is "+v.state)
		return
	case s.forcedEgress(v.orgID) && req.Mode != netEgress:
		fail(w, 409, "on this platform all of this VPS's internet traffic goes through Meshly's gateway: that can't be turned off")
		return
	case pub != "" && req.Mode != netEgress:
		fail(w, 409, "it has its own public address, "+pub+", which its traffic leaves from: give that back first")
		return
	case req.Mode != netEgress && s.hasForwards(v.id):
		fail(w, 409, "ports of the gateway's address lead to it, and their answers go back through the gateway: close them first")
		return
	case req.Mode != "" && v.machineID != "" && v.machineStatus == "online" && !v.can(proto.VPSCanNet):
		fail(w, 409, fmt.Sprintf("its machine, %s, can't make the tunnel yet: it needs Meshly's newest agent and WireGuard's tools (apt install wireguard-tools)", v.machineName))
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	now := nowMS()
	address := ""
	if req.Mode != "" {
		if address, err = joinNetwork(tx, v.id, now); err != nil {
			fail(w, 409, err.Error())
			return
		}
	}
	tx.Exec(`UPDATE vps SET net_mode = ?, updated_at = ? WHERE id = ?`, req.Mode, now, v.id)
	vpsEvent(tx, v.id, netModeText(req.Mode, address, u.Email), now)
	gw := bumpGatewayOf(tx, v.id)
	if v.machineID != "" {
		bumpVersion(tx, v.machineID)
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.wakeNet(v.machineID, gw)
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

func (s *Server) wakeNet(machine, gateway string) {
	if machine != "" {
		s.waits.wake(machine)
	}
	if gateway != "" {
		s.waits.wake(gatewayWait(gateway))
	}
}

// noPublicIPs: why a VPS can't take a public address of its own when this
// platform gives out none (Config.VPSPublicIPs, decision 0071).
const noPublicIPs = "Meshly gives VPSs no public addresses of their own any more: reach this one through its links (websites), " +
	"the SSH door (ssh -J), or a port of its gateway's shared address (Networking tab)"

// handleVPSTakeIP gives a VPS a public address of its own, from those free on
// its gateway. Its traffic goes through the gateway from then on.
func (s *Server) handleVPSTakeIP(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	switch {
	case s.cfg.VPSPublicIPs == 0:
		fail(w, 409, noPublicIPs)
		return
	case v.state == vpsDeleting || v.state == vpsLost:
		fail(w, 409, "this VPS is "+v.state)
		return
	case v.orgID == "" && s.refuseNoCredits(w, v.createdBy, "it can't take a public address (one costs credits every hour)"):
		return
	case v.machineID != "" && v.machineStatus == "online" && !v.can(proto.VPSCanNet):
		fail(w, 409, fmt.Sprintf("its machine, %s, can't make the tunnel yet: it needs Meshly's newest agent and WireGuard's tools (apt install wireguard-tools)", v.machineName))
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	now := nowMS()
	if _, err := joinNetwork(tx, v.id, now); err != nil {
		fail(w, 409, err.Error())
		return
	}
	var have string
	if tx.QueryRow(`SELECT ip FROM gateway_ips WHERE vps_id = ?`, v.id).Scan(&have) == nil {
		fail(w, 409, "it has one already: "+have)
		return
	}
	var held int
	tx.QueryRow(`SELECT COUNT(*) FROM gateway_ips i JOIN vps v ON v.id = i.vps_id WHERE v.created_by = ?`, v.createdBy).Scan(&held)
	if limit := s.cfg.VPSPublicIPs; held >= limit {
		msg := fmt.Sprintf("one person's VPSs may hold %d public addresses at once: give one back first", limit)
		if limit == 0 {
			msg = noPublicIPs
		}
		fail(w, 409, msg)
		return
	}
	var gw, pub string
	tx.QueryRow(`SELECT n.gateway_id FROM vps v JOIN vps_networks n ON n.owner = v.net_owner WHERE v.id = ?`, v.id).Scan(&gw)
	if err := tx.QueryRow(`SELECT ip FROM gateway_ips WHERE gateway_id = ? AND vps_id = '' ORDER BY created_at, ip LIMIT 1 FOR UPDATE SKIP LOCKED`, gw).
		Scan(&pub); err != nil {
		fail(w, 409, "Meshly has no free public address on this VPS's gateway right now")
		return
	}
	tx.Exec(`UPDATE gateway_ips SET vps_id = ?, given_at = ? WHERE ip = ?`, v.id, now, pub)
	tx.Exec(`INSERT INTO vps_address_history(ip, kind, vps_id, vps_name, owner_id, start_at) VALUES(?, 'public', ?, ?, ?, ?)`,
		pub, v.id, v.name, v.createdBy, now)
	vpsEvent(tx, v.id, "its own public address is "+pub+", taken by "+u.Email+
		": what is sent to it reaches this VPS (its own firewall decides what answers), and its internet traffic leaves from it", now)
	gw = bumpGatewayOf(tx, v.id)
	if v.machineID != "" {
		bumpVersion(tx, v.machineID)
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("gateways: %s took %s for %s", u.Email, pub, v.name)
	s.wakeNet(v.machineID, gw)
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSReleaseIP gives a VPS's public address back.
func (s *Server) handleVPSReleaseIP(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var pub string
	if tx.QueryRow(`SELECT ip FROM gateway_ips WHERE vps_id = ?`, v.id).Scan(&pub) != nil {
		fail(w, 409, "it has no public address of its own")
		return
	}
	releaseIP(tx, pub, "given back by "+u.Email, nowMS())
	var gw string
	tx.QueryRow(`SELECT n.gateway_id FROM vps v JOIN vps_networks n ON n.owner = v.net_owner WHERE v.id = ?`, v.id).Scan(&gw)
	if v.machineID != "" {
		bumpVersion(tx, v.machineID)
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("gateways: %s gave %s back from %s", u.Email, pub, v.name)
	s.wakeNet(v.machineID, gw)
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}
