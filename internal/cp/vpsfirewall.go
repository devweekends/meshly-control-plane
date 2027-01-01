package cp

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// A VPS's firewall, delete protection and public address moves (decision
// 0045): what makes a VPS feel like a cloud server one looks after.
//
// The firewall is a cloud's security group for its public address: off,
// everything sent there reaches it (as before); on, only what its rules let
// in, checked on its gateway before anything crosses a tunnel. Answers to
// its own connections always get in, and its owner's other VPSs reach it on
// their private network whatever the rules say. Its links (decision 0036)
// and SSH through Meshly don't use its public address, so the firewall never
// shuts its owner out.

// maxFirewallNote is how long a rule's note may be.
const maxFirewallNote = 100

// firewallInfo is what a VPS's page says about its firewall.
type firewallInfo struct {
	On      bool                 `json:"on"`
	Rules   []proto.FirewallRule `json:"rules"`
	Max     int                  `json:"max"`
	Applies bool                 `json:"applies"` // it has a public address, or ports open on the shared one, for the rules to guard
}

// firewallRules reads a VPS's stored rules ("" or bad JSON: none).
func firewallRules(stored string) []proto.FirewallRule {
	rules := []proto.FirewallRule{}
	json.Unmarshal([]byte(stored), &rules)
	if rules == nil {
		rules = []proto.FirewallRule{}
	}
	return rules
}

func (s *Server) firewallOf(v vpsRow) *firewallInfo {
	var stored string
	s.db.QueryRow(`SELECT firewall FROM vps WHERE id = ?`, v.id).Scan(&stored)
	return &firewallInfo{On: v.firewallOn, Rules: firewallRules(stored), Max: proto.FirewallMax, Applies: v.publicIP != "" || s.hasForwards(v.id)}
}

// gatewayFirewall is what a gateway gets of a VPS's firewall: nil when it
// is off, its rules without their notes when it is on.
func gatewayFirewall(on bool, stored string) *proto.Firewall {
	if !on {
		return nil
	}
	fw := &proto.Firewall{Rules: []proto.FirewallRule{}}
	for _, r := range firewallRules(stored) {
		fw.Rules = append(fw.Rules, proto.FirewallRule{Proto: r.Proto, Ports: r.Ports, From: r.From})
	}
	return fw
}

// cleanRules checks rules as the API gets them and puts them in one form:
// ports "22" or "8000-8100", From a range ("" for anywhere).
func cleanRules(in []proto.FirewallRule) ([]proto.FirewallRule, error) {
	if len(in) > proto.FirewallMax {
		return nil, fmt.Errorf("a firewall has at most %d rules", proto.FirewallMax)
	}
	out := []proto.FirewallRule{}
	seen := map[string]bool{}
	for i, r := range in {
		r.Proto = strings.ToLower(strings.TrimSpace(r.Proto))
		m, err := r.Match()
		if err != nil {
			return nil, fmt.Errorf("rule %d: %v", i+1, err)
		}
		note := strings.TrimSpace(r.Note)
		if len(note) > maxFirewallNote || strings.ContainsAny(note, "\x00\r\n") {
			return nil, fmt.Errorf("rule %d: a note is one line of at most %d characters", i+1, maxFirewallNote)
		}
		c := proto.FirewallRule{Proto: m.Proto, From: m.From, Note: note}
		if m.Proto != "icmp" {
			c.Ports = fmt.Sprint(m.Lo)
			if m.Hi != m.Lo {
				c.Ports += fmt.Sprintf("-%d", m.Hi)
			}
		}
		key := c.Proto + " " + c.Ports + " " + c.From
		if seen[key] {
			continue // the same rule twice lets in nothing more
		}
		seen[key] = true
		out = append(out, c)
	}
	return out, nil
}

// firewallText is what its activity says about a new firewall.
func firewallText(on bool, rules []proto.FirewallRule, by string) string {
	if !on {
		return "its firewall turned off by " + by + ": everything sent to its public address reaches it"
	}
	if len(rules) == 0 {
		return "its firewall turned on by " + by + " with no rules: nothing gets in at its public address"
	}
	var parts []string
	for _, r := range rules {
		p := r.Proto
		if r.Proto == "icmp" {
			p = "ping"
		} else {
			p += " " + r.Ports
		}
		if r.From != "" {
			p += " from " + r.From
		}
		parts = append(parts, p)
	}
	return "its firewall set by " + by + ": only " + strings.Join(parts, ", ") + " get in at its public address"
}

// handleVPSFirewall: PUT {"on": bool, "rules": [...]}, the whole firewall.
func (s *Server) handleVPSFirewall(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		On    bool                 `json:"on"`
		Rules []proto.FirewallRule `json:"rules"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if v.state == vpsDeleting || v.state == vpsLost {
		fail(w, 409, "this VPS is "+v.state)
		return
	}
	rules, err := cleanRules(req.Rules)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	b, _ := json.Marshal(rules)
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	now := nowMS()
	var was string
	var wasOn bool
	tx.QueryRow(`SELECT firewall, firewall_on FROM vps WHERE id = ? FOR UPDATE`, v.id).Scan(&was, &wasOn)
	if was == string(b) && wasOn == req.On {
		writeJSON(w, 200, s.vpsView(v, true))
		return
	}
	tx.Exec(`UPDATE vps SET firewall = ?, firewall_on = ?, updated_at = ? WHERE id = ?`, string(b), req.On, now, v.id)
	vpsEvent(tx, v.id, firewallText(req.On, rules, u.Email), now)
	gw := bumpGatewayOf(tx, v.id)
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("vps: %s's firewall changed by %s (on: %t, %d rules)", v.name, u.Email, req.On, len(rules))
	s.wakeNet("", gw)
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSProtection: PUT {"on": bool}. With it on, the VPS can't be
// deleted, by mistake or otherwise, until it is turned off.
func (s *Server) handleVPSProtection(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		On bool `json:"on"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if v.protected != req.On {
		tx, err := s.db.Begin()
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		defer tx.Rollback()
		now := nowMS()
		tx.Exec(`UPDATE vps SET protected = ?, updated_at = ? WHERE id = ?`, req.On, now, v.id)
		what := "delete protection turned off by " + u.Email
		if req.On {
			what = "delete protection turned on by " + u.Email + ": it can't be deleted until that is turned off"
		}
		vpsEvent(tx, v.id, what, now)
		if err := tx.Commit(); err != nil {
			fail(w, 500, err.Error())
			return
		}
		v, _ = s.ownVPS(v.name, u)
	}
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSMoveIP: POST {"to": "other"} moves a VPS's public address to
// another VPS of the same owner, as a cloud's fixed addresses move between
// servers: what is sent to it reaches the other one from then on. The other
// one joins the network, and its traffic goes through the gateway too.
func (s *Server) handleVPSMoveIP(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		To string `json:"to"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	from, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	to, err := s.ownVPS(strings.TrimSpace(req.To), u)
	switch {
	case err != nil:
		fail(w, 404, "to: no such VPS of yours")
		return
	case to.id == from.id:
		fail(w, 400, "to: another VPS")
		return
	case netOwner(to.orgID, to.createdBy) != netOwner(from.orgID, from.createdBy):
		fail(w, 409, to.name+" is on another private network: an address moves only between VPSs of one owner")
		return
	case to.state == vpsDeleting || to.state == vpsLost:
		fail(w, 409, to.name+" is "+to.state)
		return
	case to.publicIP != "":
		fail(w, 409, to.name+" has one already: "+to.publicIP)
		return
	case to.machineID != "" && to.machineStatus == "online" && !to.can(proto.VPSCanNet):
		fail(w, 409, fmt.Sprintf("%s's machine, %s, can't make the tunnel yet: it needs Meshly's newest agent and WireGuard's tools (apt install wireguard-tools)", to.name, to.machineName))
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	now := nowMS()
	var pub, gw string
	if tx.QueryRow(`SELECT ip, gateway_id FROM gateway_ips WHERE vps_id = ? FOR UPDATE`, from.id).Scan(&pub, &gw) != nil {
		fail(w, 409, from.name+" has no public address of its own")
		return
	}
	if _, err := joinNetwork(tx, to.id, now); err != nil {
		fail(w, 409, err.Error())
		return
	}
	var toGW string
	tx.QueryRow(`SELECT n.gateway_id FROM vps v JOIN vps_networks n ON n.owner = v.net_owner WHERE v.id = ?`, to.id).Scan(&toGW)
	if toGW != gw {
		fail(w, 409, "the address belongs to another gateway than "+to.name+"'s network")
		return
	}
	releaseIP(tx, pub, "moved to "+to.name+" by "+u.Email, now)
	tx.Exec(`UPDATE gateway_ips SET vps_id = ?, given_at = ? WHERE ip = ?`, to.id, now, pub)
	tx.Exec(`INSERT INTO vps_address_history(ip, kind, vps_id, vps_name, owner_id, start_at) VALUES(?, 'public', ?, ?, ?, ?)`,
		pub, to.id, to.name, to.createdBy, now)
	vpsEvent(tx, to.id, "its own public address is "+pub+", moved from "+from.name+" by "+u.Email+
		": what is sent to it reaches this VPS, and its internet traffic leaves from it", now)
	bumpGatewayOf(tx, to.id)
	for _, m := range []string{from.machineID, to.machineID} {
		if m != "" {
			bumpVersion(tx, m)
		}
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("gateways: %s moved %s from %s to %s", u.Email, pub, from.name, to.name)
	s.wakeNet(from.machineID, gw)
	s.wakeNet(to.machineID, "")
	to, _ = s.ownVPS(to.name, u)
	writeJSON(w, 200, s.vpsView(to, true))
}
