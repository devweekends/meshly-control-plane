package cp

import (
	"database/sql"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Ports of a gateway's shared address (decision 0071). Instead of a public
// address of its own, a VPS gets a port of its gateway's address for each of
// its own ports it opens to the internet: what comes to door:20417 goes to
// the VPS's port 5432. One address serves thousands of VPSs, so the gateway
// never needs more addresses, nor a bigger server to hold them.
//
// Meshly picks the gateway's port, never its owner: on shared addresses
// elsewhere, letting people pick meant taking each other's. A closed port
// is given again only after forwardCoolDown, so the next VPS doesn't get the
// last one's visitors.
//
// The VPS's answers must leave the way its visitors came, so a VPS with a
// port open sends all its traffic through the gateway (egress), as one with
// a public address does. It then sees its visitors' real addresses, and its
// firewall (decision 0045) decides what gets in.

const (
	vpsForwardsPerVPS    = 5
	vpsForwardsPerPerson = 10
	forwardCoolDown      = 30 * 24 * time.Hour
	forwardNoteMax       = 80
)

// forwardView is one of a VPS's ports on its gateway's address.
type forwardView struct {
	Proto   string `json:"proto"`   // tcp or udp
	Port    int    `json:"port"`    // on the gateway's address
	ToPort  int    `json:"to_port"` // the VPS's own
	Address string `json:"address"` // what people connect to: door:port
	Note    string `json:"note,omitempty"`
	Opened  int64  `json:"opened_at"`
}

// doorOf is gateway gw's shared address, as the internet knows it: where
// its forwarded ports are. "" when it has none to say.
func (s *Server) doorOf(gw string) string {
	if gw == "" {
		return ""
	}
	var egress, endpoint string
	s.db.QueryRow(`SELECT egress_ip, endpoint FROM gateways WHERE id = ?`, gw).Scan(&egress, &endpoint)
	if egress != "" {
		return egress
	}
	if h, _, err := net.SplitHostPort(endpoint); err == nil {
		return h
	}
	return endpoint
}

// forwardsOf are VPS id's open ports on its gateway's address door.
func (s *Server) forwardsOf(id, door string) []forwardView {
	out := []forwardView{}
	rows, err := s.db.Query(`SELECT f.proto, f.port, f.to_port, f.note, f.opened_at FROM vps_forwards f
JOIN vps v ON v.id = f.vps_id JOIN vps_networks n ON n.owner = v.net_owner AND n.gateway_id = f.gateway_id
WHERE f.vps_id = ? ORDER BY f.opened_at, f.port`, id)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var f forwardView
		if rows.Scan(&f.Proto, &f.Port, &f.ToPort, &f.Note, &f.Opened) == nil {
			if door != "" {
				f.Address = net.JoinHostPort(door, strconv.Itoa(f.Port))
			}
			out = append(out, f)
		}
	}
	return out
}

// hasForwards: VPS id has a port open on its gateway's address.
func (s *Server) hasForwards(id string) bool {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM vps_forwards WHERE vps_id = ?`, id).Scan(&n)
	return n > 0
}

// gatewayForwards are the ports gateway gw forwards: those of VPSs whose
// network it carries and that have a private address.
func (s *Server) gatewayForwards(gw string) ([]proto.GatewayForward, error) {
	rows, err := s.db.Query(`SELECT f.vps_id, f.proto, f.port, v.net_ip, f.to_port FROM vps_forwards f
JOIN vps v ON v.id = f.vps_id JOIN vps_networks n ON n.owner = v.net_owner AND n.gateway_id = f.gateway_id
WHERE f.gateway_id = ? AND v.net_ip <> '' AND v.state NOT IN ('deleted','deleting','lost','waiting')
ORDER BY f.proto, f.port`, gw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.GatewayForward
	for rows.Next() {
		var f proto.GatewayForward
		if err := rows.Scan(&f.VPS, &f.Proto, &f.Port, &f.Address, &f.ToPort); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// forwardKey is how the address history names a forwarded port, so an abuse
// report about door:port finds the VPS that had it.
func forwardKey(door string, port int, pr string) string {
	return net.JoinHostPort(door, strconv.Itoa(port)) + "/" + pr
}

// closeForwards closes the open ports that where (with args) picks, inside
// tx: their rows stay, for the cool-down. The caller wakes the gateways.
func closeForwards(tx *sql.Tx, where string, now int64, args ...any) {
	rows, err := tx.Query(`SELECT gateway_id, proto, port, vps_id, to_port FROM vps_forwards WHERE vps_id <> '' AND `+where, args...)
	if err != nil {
		return
	}
	type fw struct {
		gw, pr, vps string
		port, to    int
	}
	var all []fw
	for rows.Next() {
		var f fw
		if rows.Scan(&f.gw, &f.pr, &f.port, &f.vps, &f.to) == nil {
			all = append(all, f)
		}
	}
	rows.Close()
	for _, f := range all {
		tx.Exec(`UPDATE vps_forwards SET vps_id = '', closed_at = ? WHERE gateway_id = ? AND proto = ? AND port = ?`, now, f.gw, f.pr, f.port)
		tx.Exec(`UPDATE vps_address_history SET end_at = ? WHERE kind = 'forward' AND vps_id = ? AND ip LIKE ? AND end_at = 0`,
			now, f.vps, "%:"+strconv.Itoa(f.port)+"/"+f.pr)
		vpsEvent(tx, f.vps, fmt.Sprintf("port %d (%s) of its gateway's address no longer leads to its port %d", f.port, f.pr, f.to), now)
		tx.Exec(`UPDATE gateways SET version = version + 1 WHERE id = ?`, f.gw)
	}
}

// handleVPSOpenPort opens one of a VPS's ports to the internet, at a port of
// its gateway's shared address that Meshly picks.
func (s *Server) handleVPSOpenPort(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Proto  string `json:"proto"`
		ToPort int    `json:"to_port"`
		Note   string `json:"note"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Proto == "" {
		req.Proto = "tcp"
	}
	req.Note = strings.TrimSpace(req.Note)
	switch {
	case req.Proto != "tcp" && req.Proto != "udp":
		fail(w, 400, "proto: tcp or udp")
		return
	case req.ToPort < 1 || req.ToPort > 65535:
		fail(w, 400, "to_port: the VPS's own port, 1 to 65535")
		return
	case req.ToPort == 25 && req.Proto == "tcp":
		fail(w, 400, "port 25 (mail) can't be opened through a shared address")
		return
	case len(req.Note) > forwardNoteMax || strings.ContainsFunc(req.Note, func(r rune) bool { return r < ' ' }):
		fail(w, 400, fmt.Sprintf("note: at most %d characters on one line", forwardNoteMax))
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	switch {
	case !s.cfg.VPSForwards:
		fail(w, 409, "ports from the internet aren't switched on on this platform yet: reach it with meshly ssh, the browser terminal or a link")
		return
	case v.state == vpsDeleting || v.state == vpsLost:
		fail(w, 409, "this VPS is "+v.state)
		return
	case v.orgID == "" && s.refuseNoCredits(w, v.createdBy, "it can't open a port to the internet"):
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
	address, err := joinNetwork(tx, v.id, now)
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	var gw string
	tx.QueryRow(`SELECT n.gateway_id FROM vps v JOIN vps_networks n ON n.owner = v.net_owner WHERE v.id = ?`, v.id).Scan(&gw)
	if gw == "" {
		fail(w, 409, "Meshly has no gateway running for this VPS's network yet")
		return
	}
	var mine, theirs, same int
	tx.QueryRow(`SELECT COUNT(*) FROM vps_forwards WHERE vps_id = ?`, v.id).Scan(&mine)
	tx.QueryRow(`SELECT COUNT(*) FROM vps_forwards f JOIN vps v ON v.id = f.vps_id WHERE v.created_by = ?`, v.createdBy).Scan(&theirs)
	tx.QueryRow(`SELECT COUNT(*) FROM vps_forwards WHERE vps_id = ? AND proto = ? AND to_port = ?`, v.id, req.Proto, req.ToPort).Scan(&same)
	switch {
	case same > 0:
		fail(w, 409, fmt.Sprintf("its port %d (%s) is open already", req.ToPort, req.Proto))
		return
	case mine >= vpsForwardsPerVPS:
		fail(w, 409, fmt.Sprintf("a VPS may have %d ports open: close one first", vpsForwardsPerVPS))
		return
	case theirs >= vpsForwardsPerPerson:
		fail(w, 409, fmt.Sprintf("one person's VPSs may have %d ports open: close one first", vpsForwardsPerPerson))
		return
	}
	// A free port of the gateway's: never used, or closed long enough ago.
	port, free := 0, now-forwardCoolDown.Milliseconds()
	for try := 0; try < 64 && port == 0; try++ {
		p := proto.ForwardPortLo + rand.IntN(proto.ForwardPortHi-proto.ForwardPortLo+1)
		res, err := tx.Exec(`INSERT INTO vps_forwards(gateway_id, proto, port, vps_id, to_port, note, opened_by, opened_at, closed_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, 0)
ON CONFLICT (gateway_id, proto, port) DO UPDATE SET vps_id = EXCLUDED.vps_id, to_port = EXCLUDED.to_port, note = EXCLUDED.note,
  opened_by = EXCLUDED.opened_by, opened_at = EXCLUDED.opened_at, closed_at = 0
WHERE vps_forwards.vps_id = '' AND vps_forwards.closed_at < ?`, gw, req.Proto, p, v.id, req.ToPort, req.Note, u.ID, now, free)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		if n, _ := res.RowsAffected(); n == 1 {
			port = p
		}
	}
	if port == 0 {
		fail(w, 503, "this VPS's gateway has no free port right now: try again in a moment")
		return
	}
	door := s.doorOf(gw)
	tx.Exec(`INSERT INTO vps_address_history(ip, kind, vps_id, vps_name, owner_id, start_at) VALUES(?, 'forward', ?, ?, ?, ?)`,
		forwardKey(door, port, req.Proto), v.id, v.name, v.createdBy, now)
	vpsEvent(tx, v.id, fmt.Sprintf("port %d (%s) of its gateway's address %s leads to its port %d, opened by %s", port, req.Proto, door, req.ToPort, u.Email), now)
	// Its answers go back through the gateway.
	if res, _ := tx.Exec(`UPDATE vps SET net_mode = ?, updated_at = ? WHERE id = ? AND net_mode <> ?`, netEgress, now, v.id, netEgress); res != nil {
		if n, _ := res.RowsAffected(); n == 1 {
			vpsEvent(tx, v.id, netModeText(netEgress, address, u.Email), now)
		}
	}
	gw = bumpGatewayOf(tx, v.id)
	if v.machineID != "" {
		bumpVersion(tx, v.machineID)
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("gateways: %s opened %s:%d/%s for %s:%d", u.Email, door, port, req.Proto, v.name, req.ToPort)
	s.wakeNet(v.machineID, gw)
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSClosePort closes one of a VPS's ports on its gateway's address:
// DELETE .../forwards/{proto}/{port}, the gateway's port.
func (s *Server) handleVPSClosePort(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	pr := r.PathValue("proto")
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || (pr != "tcp" && pr != "udp") {
		fail(w, 400, "which port: .../forwards/tcp/20417")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var n int
	tx.QueryRow(`SELECT COUNT(*) FROM vps_forwards WHERE vps_id = ? AND proto = ? AND port = ?`, v.id, pr, port).Scan(&n)
	if n == 0 {
		fail(w, 404, fmt.Sprintf("port %d (%s) doesn't lead to this VPS", port, pr))
		return
	}
	closeForwards(tx, `vps_id = ? AND proto = ? AND port = ?`, nowMS(), v.id, pr, port)
	var gw string
	tx.QueryRow(`SELECT n.gateway_id FROM vps v JOIN vps_networks n ON n.owner = v.net_owner WHERE v.id = ?`, v.id).Scan(&gw)
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("gateways: %s closed port %d/%s of %s", u.Email, port, pr, v.name)
	s.wakeNet("", gw)
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}
