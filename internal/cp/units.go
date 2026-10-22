package cp

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"

	"fyp/internal/proto"
)

// Unit manager (Atrium only): an admin cuts a server's offer into units and gives
// each to an owner. A workload runs inside its owner's free units and takes the
// unit's size. Revoking a unit stops whatever runs in it and frees it.

func (s *Server) atriumOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.meshly() {
			fail(w, http.StatusConflict, "units exist only in Atrium mode; Meshly places work by live spare capacity")
			return
		}
		h(w, r)
	}
}

// addOrgUnits cuts a server that joined with an organization's key into as many
// units of the organization's app size as its offer holds, all owned by the
// organization (its slug is the owner). A server smaller than one unit becomes
// a single unit of its whole offer.
func addOrgUnits(tx *sql.Tx, machineID, orgID string, cpu, mem int, now int64) (int, string, error) {
	var slug string
	var unitCPU, unitMem int
	if err := tx.QueryRow(`SELECT slug, unit_cpu, unit_mem FROM orgs WHERE id = ?`, orgID).Scan(&slug, &unitCPU, &unitMem); err != nil {
		return 0, "", fmt.Errorf("organization of this key: %w", err)
	}
	n := min(cpu/unitCPU, mem/unitMem)
	if n < 1 {
		n, unitCPU, unitMem = 1, cpu, mem
	}
	for i := 0; i < n; i++ {
		if _, err := tx.Exec(`INSERT INTO units(id, machine_id, cpu_milli, mem_mb, owner, created_at) VALUES(?,?,?,?,?,?)`,
			newID("unit"), machineID, unitCPU, unitMem, slug, now+int64(i)); err != nil {
			return 0, "", err
		}
	}
	return n, slug, nil
}

func (s *Server) handleCreateUnits(w http.ResponseWriter, r *http.Request) {
	var req proto.UnitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Machine == "" {
		fail(w, 400, "machine is required")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	mid, err := s.machineID(tx, req.Machine)
	if err != nil {
		fail(w, 404, "no such machine")
		return
	}
	var offCPU, offMem int
	tx.QueryRow(`SELECT cpu_milli, mem_mb FROM machines WHERE id = ?`, mid).Scan(&offCPU, &offMem)
	usedCPU, usedMem := unitsOnMachine(tx, mid)
	count := 1
	if req.Count > 0 {
		// Split whatever is not cut yet into Count equal units.
		count = req.Count
		req.CPUMilli = (offCPU - usedCPU) / count
		req.MemMB = (offMem - usedMem) / count
	}
	if req.CPUMilli <= 0 || req.MemMB <= 0 {
		fail(w, 400, "nothing left to cut on this machine, or the unit size is zero")
		return
	}
	if usedCPU+req.CPUMilli*count > offCPU || usedMem+req.MemMB*count > offMem {
		fail(w, 400, fmt.Sprintf("units would exceed the machine's offer (%d mCPU, %d MB; %d mCPU, %d MB already cut)", offCPU, offMem, usedCPU, usedMem))
		return
	}
	now := nowMS()
	var out []proto.UnitView
	for i := 0; i < count; i++ {
		id := newID("unit")
		if _, err := tx.Exec(`INSERT INTO units(id, machine_id, cpu_milli, mem_mb, owner, created_at) VALUES(?,?,?,?,?,?)`,
			id, mid, req.CPUMilli, req.MemMB, req.Owner, now+int64(i)); err != nil {
			fail(w, 500, err.Error())
			return
		}
		out = append(out, proto.UnitView{ID: id, Machine: req.Machine, CPUMilli: req.CPUMilli, MemMB: req.MemMB, Owner: req.Owner})
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("created %d unit(s) of %d mCPU / %d MB on %s", count, req.CPUMilli, req.MemMB, mid)
	s.kickAssigner()
	writeJSON(w, 200, out)
}

func (s *Server) handleListUnits(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`SELECT u.id, m.name, u.cpu_milli, u.mem_mb, u.owner,
  COALESCE((SELECT w.name FROM instances i JOIN workloads w ON w.id = i.workload_id
            WHERE i.unit_id = u.id AND i.state IN `+active+` LIMIT 1), '')
FROM units u JOIN machines m ON m.id = u.machine_id ORDER BY m.created_at, u.created_at`)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []proto.UnitView{}
	for rows.Next() {
		var u proto.UnitView
		rows.Scan(&u.ID, &u.Machine, &u.CPUMilli, &u.MemMB, &u.Owner, &u.Workload)
		out = append(out, u)
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleAssignUnit(w http.ResponseWriter, r *http.Request) {
	var req proto.UnitAssign
	json.NewDecoder(r.Body).Decode(&req)
	if req.Owner == "" {
		fail(w, 400, "owner is required")
		return
	}
	res, err := s.db.Exec(`UPDATE units SET owner = ? WHERE id = ?`, req.Owner, r.PathValue("id"))
	if n, _ := res.RowsAffected(); err != nil || n == 0 {
		fail(w, 404, "no such unit")
		return
	}
	log.Printf("unit %s given to %s", r.PathValue("id"), req.Owner)
	s.kickAssigner()
	writeJSON(w, 200, map[string]string{"unit": r.PathValue("id"), "owner": req.Owner})
}

// handleRevokeUnit takes a unit back: whatever runs in it is stopped (the agent
// removes the container on its next sync) and the unit has no owner again.
func (s *Server) handleRevokeUnit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var mid string
	if err := tx.QueryRow(`SELECT machine_id FROM units WHERE id = ?`, id).Scan(&mid); err != nil {
		fail(w, 404, "no such unit")
		return
	}
	tx.Exec(`UPDATE instances SET state = 'stopped', error = 'unit revoked', updated_at = ? WHERE unit_id = ? AND state IN `+active, nowMS(), id)
	tx.Exec(`UPDATE units SET owner = '' WHERE id = ?`, id)
	bumpVersion(tx, mid)
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.waits.wake(mid)
	log.Printf("unit %s revoked: its instance stopped, unit free", id)
	s.kickAssigner()
	writeJSON(w, 200, map[string]string{"revoked": id})
}
