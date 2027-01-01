package cp

// A sandbox's fixed outgoing address (decision 0064): its internet leaves
// from a gateway's address (decision 0044), wherever it runs, never from its
// machine's home or office connection. Its machine's filter asks the gateway
// for each connection over TLS (gateway/proxy.go); the gateway knows the
// sandbox by its token.
//
//   - Every sandbox with the internet has one (decision 0081): a sandbox
//     has the internet by default, and it reaches it only through its
//     owner's gateway. With no gateway running, a sandbox made without
//     saying has no internet, and one that asks for it is refused.
//   - The gateway is its owner's private network's (an organization's, or a
//     person's in the community cloud): the same one, and the same address,
//     as their VPSs'.
//   - Its token is made when it is made and kept with it. The machine gets it
//     in its spec (LabSpec.Egress) with the gateway's proxy and pin; the
//     gateway gets its hash in its state while the sandbox lives.

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"strconv"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// labNetOwner is a lab_sessions row's network owner (netOwner) in SQL, for
// queries FROM lab_sessions.
const labNetOwner = `CASE WHEN COALESCE(lab_sessions.org_id, '') <> '' THEN 'org:' || lab_sessions.org_id ELSE 'user:' || lab_sessions.owner_id END`

func newEgressToken() string {
	b := make([]byte, 24)
	rand.Read(b)
	return "sbe_" + hex.EncodeToString(b)
}

// egressGateway is the gateway an owner's sandboxes would leave from, and
// its address: their network's, or, before they have one, the gateway a new
// network would go on. "" for none running.
func (s *Server) egressGateway(orgID, userID string) (id, address string) {
	err := s.db.QueryRow(`SELECT g.id, g.egress_ip FROM vps_networks n JOIN gateways g ON g.id = n.gateway_id WHERE n.owner = ? AND g.public_key <> ''`,
		netOwner(orgID, userID)).Scan(&id, &address)
	if err == nil {
		return id, address
	}
	if id = pickGateway(s.db, ""); id != "" {
		s.db.QueryRow(`SELECT egress_ip FROM gateways WHERE id = ?`, id).Scan(&address)
	}
	return id, address
}

// readyGateway is egressGateway's gateway if it takes sandboxes'
// connections (it reported its proxy's port and pin), else "": a gateway
// added but not updated to one with the proxy, or with TCP 443 closed,
// carries no sandbox's internet, so sandboxes mustn't be told they have it.
func (s *Server) readyGateway(orgID, userID string) (id, address string) {
	id, address = s.egressGateway(orgID, userID)
	if id == "" {
		return "", address
	}
	var port int
	var pin string
	s.db.QueryRow(`SELECT proxy_port, proxy_pin FROM gateways WHERE id = ?`, id).Scan(&port, &pin)
	if port <= 0 || pin == "" {
		return "", address
	}
	return id, address
}

// giveEgress gives sandbox id a token for its owner's gateway (inside tx),
// making the owner's network if it is their first, and says which gateway to
// wake once tx commits.
func giveEgress(tx *sql.Tx, id, orgID, userID string, now int64) (string, error) {
	owner := netOwner(orgID, userID)
	if _, err := networkOf(tx, owner, now); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE lab_sessions SET egress_token = ? WHERE id = ? AND egress_token = ''`, newEgressToken(), id); err != nil {
		return "", err
	}
	var gw string
	tx.QueryRow(`SELECT gateway_id FROM vps_networks WHERE owner = ?`, owner).Scan(&gw)
	if gw != "" {
		tx.Exec(`UPDATE gateways SET version = version + 1 WHERE id = ?`, gw)
	}
	return gw, nil
}

// giveEgressNow gives sandbox b, made without the internet, its token as it
// gets the internet (every sandbox's internet leaves from a gateway); or
// answers why it can't have it.
func (s *Server) giveEgressNow(w http.ResponseWriter, b sandboxRow) bool {
	if b.machine != "" {
		var can bool
		s.db.QueryRow(`SELECT sandbox_egress FROM machines WHERE id = ?`, b.machine).Scan(&can)
		if !can {
			labFail(w, http.StatusConflict, "conflict", "sandboxes reach the internet only through Meshly's gateway, and this sandbox's machine can't send it there (its agent needs an update): start a new sandbox, and it goes to one that can")
			return false
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		labFail(w, 500, "internal", err.Error())
		return false
	}
	defer tx.Rollback()
	gw, err := giveEgress(tx, b.id, b.org, b.owner, nowMS())
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		labFail(w, 500, "internal", err.Error())
		return false
	}
	if gw != "" {
		s.waits.wake(gatewayWait(gw))
	}
	return true
}

// specEgress is how sandbox id's filter reaches its gateway: with Gateway
// empty while the gateway doesn't take sandboxes' connections yet (an older
// gateway, or it hasn't said where), so the filter makes none.
func (s *Server) specEgress(id, token string) *proto.LabEgress {
	e := &proto.LabEgress{Token: token}
	var endpoint, pin string
	var port int
	err := s.db.QueryRow(`SELECT g.endpoint, g.proxy_port, g.proxy_pin, g.egress_ip FROM lab_sessions
JOIN vps_networks n ON n.owner = `+labNetOwner+` JOIN gateways g ON g.id = n.gateway_id WHERE lab_sessions.id = ?`, id).
		Scan(&endpoint, &port, &pin, &e.Address)
	if err != nil || port <= 0 || pin == "" {
		return e
	}
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		host = endpoint
	}
	e.Gateway, e.Pin = net.JoinHostPort(host, strconv.Itoa(port)), pin
	return e
}

// gatewaySandboxes are the sandboxes gateway id makes connections for: live
// ones with a token, on its networks.
func (s *Server) gatewaySandboxes(id string) ([]proto.GatewaySandbox, error) {
	rows, err := s.db.Query(`SELECT lab_sessions.id, lab_sessions.owner_id, lab_sessions.egress_token FROM lab_sessions
JOIN vps_networks n ON n.owner = `+labNetOwner+`
WHERE n.gateway_id = ? AND lab_sessions.kind = 'sandbox' AND lab_sessions.egress_token <> ''
  AND lab_sessions.state IN ('starting','ready','stopped') ORDER BY lab_sessions.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.GatewaySandbox
	for rows.Next() {
		var sb proto.GatewaySandbox
		var token string
		if err := rows.Scan(&sb.ID, &sb.Owner, &token); err != nil {
			return nil, err
		}
		sb.TokenHash = hashToken(token)
		out = append(out, sb)
	}
	return out, rows.Err()
}

// egressMachinesOf are the machines running sandboxes with a token whose
// owner's network is owner's, or, with owner "", on gateway gw's networks:
// their specs name the gateway, so they hear when it changes.
func egressMachinesOf(q querier, gw, owner string) []string {
	rows, err := q.Query(`SELECT DISTINCT lab_sessions.machine_id FROM lab_sessions
JOIN vps_networks n ON n.owner = `+labNetOwner+`
WHERE (n.gateway_id = ? OR n.owner = ?) AND lab_sessions.kind = 'sandbox' AND lab_sessions.egress_token <> ''
  AND lab_sessions.machine_id <> '' AND lab_sessions.state IN ('starting','ready','stopped')`, gw, owner)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		rows.Scan(&m)
		out = append(out, m)
	}
	return out
}

// egressMachines counts the online machines that may run org's sandboxes and
// send their internet through a gateway.
func (s *Server) egressMachines(org string) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM machines WHERE role = ? AND labs AND sandboxes AND sandbox_trusted AND sandbox_internet AND sandbox_egress
  AND status = 'online' AND (org_id IS NULL OR org_id = ?)`, proto.RoleLabs, org).Scan(&n)
	return n
}

// errEgressNotYet: a sandbox asked for the internet on a platform with no
// gateway running: sandboxes reach the internet only through one.
var errEgressNotYet = errors.New(`sandboxes reach the internet only through Meshly's gateway, and none takes their connections yet (the platform's admin runs an up-to-date meshly-gateway with TCP 443 open: Admin, Gateways): start this sandbox with "internet": false`)
