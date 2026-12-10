package cp

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"
)

// Custom domains for VPS ports (decision 0036). A shared port of a VPS can
// answer on its owner's own name too, such as shop.example.com, as an app
// can: the same claims, TXT proof, checks and certificates (domains.go,
// domains_serve.go). A claim names the VPS and its port instead of an app
// (its workload_id is ''), and the name serves while that port is shared:
// visits go the way the port's link goes, through its machine's tunnel
// (links.go). Stop sharing the port, or delete the VPS, and its domains go
// with it.

// domainVPSPort loads the VPS and shared port a domain request is about, or
// answers why not.
func (s *Server) domainVPSPort(w http.ResponseWriter, r *http.Request, u account) (vpsRow, int, bool) {
	if !s.domainsOn() {
		fail(w, 400, "custom domains are off on this server")
		return vpsRow{}, 0, false
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return v, 0, false
	}
	port, err := strconv.Atoi(r.PathValue("port"))
	var shared bool
	if err == nil {
		s.db.QueryRow(`SELECT TRUE FROM vps_ports WHERE vps_id = ? AND port = ?`, v.id, port).Scan(&shared)
	}
	if !shared {
		fail(w, 404, "this VPS doesn't share that port: share it first")
		return v, 0, false
	}
	return v, port, true
}

// vpsClaimOf finds a claim of host for port of VPS id.
func (s *Server) vpsClaimOf(id string, port int, host string) (domainRec, error) {
	return scanDomain(s.db.QueryRow(`SELECT `+domainCols+` FROM domains WHERE vps_id = ? AND vps_port = ? AND host = ?`,
		id, port, pathHost(host)))
}

// addVPSClaim records a pending claim of host for port of VPS v.
func (s *Server) addVPSClaim(v vpsRow, port int, host string, u account) (string, int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", 500, err
	}
	defer tx.Rollback()
	// One claim at a time per VPS, so two at once can't both pass the limit;
	// none while it is deleted, or its port no longer shared (both take its
	// claims, holding this row too).
	var state string
	if err := tx.QueryRow(`SELECT state FROM vps WHERE id = ? FOR UPDATE`, v.id).Scan(&state); err != nil ||
		state == vpsDeleting || state == vpsDeleted || state == vpsLost {
		return "", 404, errors.New("no such VPS")
	}
	var shared, mine, verified bool
	var n int
	tx.QueryRow(`SELECT TRUE FROM vps_ports WHERE vps_id = ? AND port = ?`, v.id, port).Scan(&shared)
	if !shared {
		return "", 404, errors.New("this VPS doesn't share that port: share it first")
	}
	if err := tx.QueryRow(`SELECT (SELECT COUNT(*) FROM domains WHERE vps_id = ?),
  EXISTS(SELECT 1 FROM domains WHERE vps_id = ? AND host = ?), EXISTS(SELECT 1 FROM domains WHERE host = ? AND status = 'verified')`,
		v.id, v.id, host, host).Scan(&n, &mine, &verified); err != nil {
		return "", 500, err
	}
	switch {
	case mine:
		return "", 409, errors.New("this VPS already has that domain")
	case verified:
		return "", 409, errors.New("this domain is already connected to an app or a VPS")
	case n >= maxDomainsPerApp:
		return "", 400, fmt.Errorf("a VPS can have at most %d domains", maxDomainsPerApp)
	}
	id := newID("d")
	if _, err := tx.Exec(`INSERT INTO domains(id, host, workload_id, vps_id, vps_port, created_by, org_id, token, created_at)
VALUES(?,?,'',?,?,?,?,?,?)`, id, host, v.id, port, u.ID, nullStr(v.orgID), domainToken(), nowMS()); err != nil {
		if isUnique(err) {
			return "", 409, errors.New("this VPS already has that domain")
		}
		return "", 500, err
	}
	if err := tx.Commit(); err != nil {
		return "", 500, err
	}
	return id, 201, nil
}

// deleteVPSClaims deletes VPS id's claims inside tx: those of one port, or
// all of them (port 0). It returns their hosts for domainsFreed once tx
// commits.
func deleteVPSClaims(tx *sql.Tx, id string, port int) ([]string, error) {
	q, args := `DELETE FROM domains WHERE vps_id = ? RETURNING host`, []any{id}
	if port > 0 {
		q, args = `DELETE FROM domains WHERE vps_id = ? AND vps_port = ? RETURNING host`, []any{id, port}
	}
	rows, err := tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		hosts = append(hosts, h)
	}
	return hosts, rows.Err()
}

// handleListVPSDomains: a shared port's claims, newest first.
func (s *Server) handleListVPSDomains(w http.ResponseWriter, r *http.Request, u account) {
	v, port, ok := s.domainVPSPort(w, r, u)
	if !ok {
		return
	}
	rows, err := s.db.Query(`SELECT `+domainCols+` FROM domains WHERE vps_id = ? AND vps_port = ? ORDER BY created_at DESC, id`, v.id, port)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	var ds []domainRec
	for rows.Next() {
		if d, err := scanDomain(rows); err == nil {
			ds = append(ds, d)
		}
	}
	rows.Close()
	out := make([]domainView, 0, len(ds))
	for _, d := range ds {
		out = append(out, s.viewDomain(d))
	}
	writeJSON(w, 200, out)
}

// handleAddVPSDomain claims a host for a shared port and checks it at once,
// so a TXT record made beforehand verifies it straight away.
func (s *Server) handleAddVPSDomain(w http.ResponseWriter, r *http.Request, u account) {
	v, port, ok := s.domainVPSPort(w, r, u)
	if !ok {
		return
	}
	var req struct {
		Host string `json:"host"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	host, err := normalizeHost(req.Host)
	if err == nil && s.platformHost(host) {
		err = errors.New("that name belongs to this platform")
	}
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	id, code, err := s.addVPSClaim(v, port, host, u)
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	log.Printf("web: %s added the domain %s to port %d of %s", u.Email, host, port, v.name)
	s.sessionEvent(v, fmt.Sprintf("domain %s added to port %d by %s: it serves once its DNS records are in place", host, port, u.Email))
	s.checkAndReply(w, 201, id)
}

// handleCheckVPSDomain checks a claim now, at most once every checkNowEvery.
func (s *Server) handleCheckVPSDomain(w http.ResponseWriter, r *http.Request, u account) {
	v, port, ok := s.domainVPSPort(w, r, u)
	if !ok {
		return
	}
	d, err := s.vpsClaimOf(v.id, port, r.PathValue("host"))
	if err != nil {
		fail(w, 404, "this port has no such domain")
		return
	}
	if !s.dom.mayCheckNow(d.id, time.Now()) {
		fail(w, http.StatusTooManyRequests, "wait a few seconds")
		return
	}
	s.checkAndReply(w, 200, d.id)
}

// handleRemoveVPSDomain deletes a claim. A verified host stops serving at once.
func (s *Server) handleRemoveVPSDomain(w http.ResponseWriter, r *http.Request, u account) {
	v, port, ok := s.domainVPSPort(w, r, u)
	if !ok {
		return
	}
	host := pathHost(r.PathValue("host"))
	res, err := s.db.Exec(`DELETE FROM domains WHERE vps_id = ? AND vps_port = ? AND host = ?`, v.id, port, host)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 404, "this port has no such domain")
		return
	}
	s.domainsFreed([]string{host})
	log.Printf("web: %s removed the domain %s from port %d of %s", u.Email, host, port, v.name)
	s.sessionEvent(v, fmt.Sprintf("domain %s removed from port %d by %s", host, port, u.Email))
	w.WriteHeader(http.StatusNoContent)
}
