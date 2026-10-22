package cp

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"fyp/internal/proto"
)

// Machine registry: every machine that joined, what it offers, whether it is
// alive, and (Meshly) what its host reporter last measured.

func (s *Server) handleCreateKey(w http.ResponseWriter, r *http.Request) {
	var req proto.KeyRequest
	json.NewDecoder(r.Body).Decode(&req)
	if req.Uses <= 0 {
		req.Uses = 5
	}
	if req.TTLHours <= 0 {
		req.TTLHours = 24
	}
	key := "ek_" + newSecret()[:20]
	exp := time.Now().Add(time.Duration(req.TTLHours) * time.Hour).UnixMilli()
	if _, err := s.db.Exec(`INSERT INTO keys(key, uses_left, expires_at) VALUES(?,?,?)`, key, req.Uses, exp); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, proto.KeyResponse{Key: key, ExpiresAt: exp})
}

func (s *Server) handleEnroll(w http.ResponseWriter, r *http.Request) {
	var req proto.EnrollRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Key == "" || req.CPUMilli <= 0 || req.MemMB <= 0 {
		fail(w, http.StatusBadRequest, "key, cpu_milli and mem_mb are required")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var uses int
	var exp int64
	var orgID string // set for an organization's key (portal)
	err = tx.QueryRow(`SELECT uses_left, expires_at, org_id FROM keys WHERE key = ?`, req.Key).Scan(&uses, &exp, &orgID)
	if errors.Is(err, sql.ErrNoRows) || uses <= 0 || exp < nowMS() {
		fail(w, http.StatusForbidden, "enrollment key is unknown, used up or expired")
		return
	} else if err != nil {
		fail(w, 500, err.Error())
		return
	}
	id, token := newID("m"), newSecret()
	if req.Name == "" {
		req.Name = id
	}
	now := nowMS()
	tx.Exec(`UPDATE keys SET uses_left = uses_left - 1 WHERE key = ?`, req.Key)
	if _, err := tx.Exec(`INSERT INTO machines(id,name,token_hash,cpu_milli,mem_mb,host_free_cpu,host_free_mem,status,last_seen,version,created_at,org_id)
VALUES(?,?,?,?,?,?,?,'online',?,1,?,?)`, id, req.Name, hashToken(token), req.CPUMilli, req.MemMB, req.CPUMilli, req.MemMB, now, now, orgID); err != nil {
		fail(w, 500, err.Error())
		return
	}
	// A server that joins with an organization's key belongs to it at once: it is
	// cut into units of the organization's app size, all owned by the organization.
	units, org := 0, ""
	if orgID != "" && !s.meshly() {
		if units, org, err = addOrgUnits(tx, id, orgID, req.CPUMilli, req.MemMB, now); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("machine %s (%s) enrolled: offers %d mCPU, %d MB", id, req.Name, req.CPUMilli, req.MemMB)
	if org != "" {
		log.Printf("machine %s belongs to organization %s: %d unit(s) created", id, org, units)
	}
	s.kickAssigner()
	writeJSON(w, http.StatusOK, proto.EnrollResponse{MachineID: id, Token: token, Mode: s.cfg.Mode})
}

func (s *Server) machineByToken(r *http.Request) (string, error) {
	var id string
	err := s.db.QueryRow(`SELECT id FROM machines WHERE token_hash = ?`, hashToken(bearer(r))).Scan(&id)
	return id, err
}

// recordCheckIn is run for every sync: last-seen time, status, host measurements,
// and the owner's current offer (it may have changed in the desktop app).
func recordCheckIn(tx *sql.Tx, machineID string, req *proto.SyncRequest, now int64) (wasOffline bool, err error) {
	h := req.Host
	var prev string
	tx.QueryRow(`SELECT status FROM machines WHERE id = ?`, machineID).Scan(&prev)
	_, err = tx.Exec(`UPDATE machines SET last_seen = ?, status = 'online',
  host_free_cpu = ?, host_free_mem = ?, host_busy_pct = ?, host_mem_total = ?, host_mem_avail = ? WHERE id = ?`,
		now, h.FreeCPUMilli, h.FreeMemMB, h.CPUBusyPct, h.MemTotalMB, h.MemAvailMB, machineID)
	if err == nil && req.OfferCPUMilli > 0 && req.OfferMemMB > 0 {
		_, err = tx.Exec(`UPDATE machines SET cpu_milli = ?, mem_mb = ? WHERE id = ?`, req.OfferCPUMilli, req.OfferMemMB, machineID)
	}
	if err == nil {
		err = logHeartbeat(tx, machineID, h, now)
	}
	return prev == "offline", err
}

// Heartbeat log: every check-in, kept for Meshly's availability model later.
func logHeartbeat(tx *sql.Tx, machineID string, h proto.HostReport, now int64) error {
	_, err := tx.Exec(`INSERT INTO heartbeats(machine_id, at, cpu_busy_pct, mem_avail_mb) VALUES(?,?,?,?)`,
		machineID, now, h.CPUBusyPct, h.MemAvailMB)
	return err
}

func (s *Server) handleMachines(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`
SELECT m.id, m.name, m.status, m.cpu_milli, m.mem_mb, m.last_seen, m.version,
  m.host_free_cpu, m.host_free_mem, m.host_busy_pct, m.host_mem_total, m.host_mem_avail,
  m.cpu_milli - COALESCE((SELECT SUM(COALESCE(u.cpu_milli, w.cpu_milli)) FROM instances i JOIN workloads w ON w.id = i.workload_id
      LEFT JOIN units u ON u.id = i.unit_id WHERE i.machine_id = m.id AND i.state IN `+active+`), 0),
  m.mem_mb - COALESCE((SELECT SUM(COALESCE(u.mem_mb, w.mem_mb)) FROM instances i JOIN workloads w ON w.id = i.workload_id
      LEFT JOIN units u ON u.id = i.unit_id WHERE i.machine_id = m.id AND i.state IN `+active+`), 0),
  (SELECT COUNT(*) FROM units u WHERE u.machine_id = m.id)
FROM machines m ORDER BY m.created_at`)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []proto.MachineView{}
	for rows.Next() {
		var m proto.MachineView
		rows.Scan(&m.ID, &m.Name, &m.Status, &m.CPUMilli, &m.MemMB, &m.LastSeen, &m.Version,
			&m.Host.FreeCPUMilli, &m.Host.FreeMemMB, &m.Host.CPUBusyPct, &m.Host.MemTotalMB, &m.Host.MemAvailMB,
			&m.FreeCPUMilli, &m.FreeMemMB, &m.Units)
		if s.cfg.Mode == proto.ModeMeshly {
			m.FreeCPUMilli = min(m.FreeCPUMilli, m.Host.FreeCPUMilli)
			m.FreeMemMB = min(m.FreeMemMB, m.Host.FreeMemMB)
		}
		out = append(out, m)
	}
	writeJSON(w, 200, out)
}

// machineID resolves a machine given by id or name.
func (s *Server) machineID(tx *sql.Tx, idOrName string) (string, error) {
	var id string
	err := tx.QueryRow(`SELECT id FROM machines WHERE id = ? OR name = ? LIMIT 1`, idOrName, idOrName).Scan(&id)
	return id, err
}
