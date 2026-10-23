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

// Machine registry: every laptop that joined, who provides it, what it offers,
// whether it is alive and healthy, and what its host reporter last measured.

func (s *Server) handleCreateKey(w http.ResponseWriter, r *http.Request) {
	var req proto.KeyRequest
	json.NewDecoder(r.Body).Decode(&req)
	k, err := s.createKey("", req.Uses, req.TTLHours)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, k)
}

// createKey makes an enrollment key. A key made for a provider (ownerID set)
// makes every laptop that joins with it theirs.
func (s *Server) createKey(ownerID string, uses, ttlHours int) (proto.KeyResponse, error) {
	if uses <= 0 {
		uses = 5
	}
	if ttlHours <= 0 {
		ttlHours = 24
	}
	k := proto.KeyResponse{Key: "ek_" + newSecret()[:20], ExpiresAt: time.Now().Add(time.Duration(ttlHours) * time.Hour).UnixMilli()}
	_, err := s.db.Exec(`INSERT INTO keys(key, uses_left, expires_at, owner_id) VALUES(?,?,?,?)`, k.Key, uses, k.ExpiresAt, ownerID)
	return k, err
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
	var ownerID string
	err = tx.QueryRow(`SELECT uses_left, expires_at, owner_id FROM keys WHERE key = ?`, req.Key).Scan(&uses, &exp, &ownerID)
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
	if _, err := tx.Exec(`INSERT INTO machines(id,name,token_hash,cpu_milli,mem_mb,host_free_cpu,host_free_mem,status,last_seen,version,created_at,owner_id,online_since)
VALUES(?,?,?,?,?,?,?,'online',?,1,?,?,?)`, id, req.Name, hashToken(token), req.CPUMilli, req.MemMB, req.CPUMilli, req.MemMB, now, now, ownerID, now); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("machine %s (%s) enrolled: offers %d mCPU, %d MB, provider %q", id, req.Name, req.CPUMilli, req.MemMB, ownerID)
	s.kickAssigner()
	writeJSON(w, http.StatusOK, proto.EnrollResponse{MachineID: id, Token: token, Mode: proto.ModeMeshly})
}

func (s *Server) machineByToken(r *http.Request) (string, error) {
	var id string
	err := s.db.QueryRow(`SELECT id FROM machines WHERE token_hash = ? AND status != 'removed'`, hashToken(bearer(r))).Scan(&id)
	return id, err
}

// recordCheckIn is run for every sync: last-seen time, host and device
// measurements, the owner's current offer (it may have changed in the desktop
// app), and health. A machine whose container runtime is broken is unhealthy:
// it gets no new work and what it ran is moved at once (moved = true).
func recordCheckIn(tx *sql.Tx, machineID string, req *proto.SyncRequest, now int64) (prev string, moved bool, err error) {
	h := req.Host
	if err = tx.QueryRow(`SELECT status FROM machines WHERE id = ?`, machineID).Scan(&prev); err != nil {
		return
	}
	_, err = tx.Exec(`UPDATE machines SET last_seen = ?, runtime_error = ?,
  host_free_cpu = ?, host_free_mem = ?, host_busy_pct = ?, host_mem_total = ?, host_mem_avail = ? WHERE id = ?`,
		now, req.RuntimeError, h.FreeCPUMilli, h.FreeMemMB, h.CPUBusyPct, h.MemTotalMB, h.MemAvailMB, machineID)
	if err == nil && h.Device != nil {
		_, err = tx.Exec(`UPDATE machines SET dev_busy_pct = ?, dev_mem_total = ?, dev_mem_avail = ? WHERE id = ?`,
			h.Device.CPUBusyPct, h.Device.MemTotalMB, h.Device.MemAvailMB, machineID)
	}
	if err == nil && req.OfferCPUMilli > 0 && req.OfferMemMB > 0 {
		_, err = tx.Exec(`UPDATE machines SET cpu_milli = ?, mem_mb = ? WHERE id = ?`, req.OfferCPUMilli, req.OfferMemMB, machineID)
	}
	if err != nil {
		return
	}
	target := "online"
	if req.RuntimeError != "" {
		target = "unhealthy"
	}
	if err = setStatus(tx, machineID, target, now); err != nil {
		return
	}
	if target == "unhealthy" && prev != "unhealthy" {
		err = markLost(tx, machineID, "lost", now)
		moved = err == nil
	}
	return
}

// machineQuery lists machines with what their instances reserve, so free
// capacity can be worked out the same way the assigner does.
const machineQuery = `
SELECT m.id, m.name, m.status, m.cpu_milli, m.mem_mb, m.last_seen, m.version,
  m.host_free_cpu, m.host_free_mem, m.host_busy_pct, m.host_mem_total, m.host_mem_avail,
  m.dev_busy_pct, m.dev_mem_total, m.dev_mem_avail, m.runtime_error,
  COALESCE((SELECT SUM(w.cpu_milli) FROM instances i JOIN workloads w ON w.id = i.workload_id WHERE i.machine_id = m.id AND i.state IN ` + active + `), 0),
  COALESCE((SELECT SUM(w.mem_mb) FROM instances i JOIN workloads w ON w.id = i.workload_id WHERE i.machine_id = m.id AND i.state IN ` + active + `), 0),
  (SELECT COUNT(*) FROM instances i WHERE i.machine_id = m.id AND i.state IN ` + active + `),
  COALESCE(u.email, ''), m.owner_id, m.pool_ms, m.online_since
FROM machines m LEFT JOIN users u ON u.id = m.owner_id
WHERE m.status != 'removed'`

type machineRow struct {
	proto.MachineView
	ownerID     string
	poolMS      int64
	onlineSince int64
}

func scanMachines(rows *sql.Rows) []machineRow {
	defer rows.Close()
	out := []machineRow{}
	for rows.Next() {
		var m machineRow
		var dev proto.DeviceReport
		var usedCPU, usedMem int
		rows.Scan(&m.ID, &m.Name, &m.Status, &m.CPUMilli, &m.MemMB, &m.LastSeen, &m.Version,
			&m.Host.FreeCPUMilli, &m.Host.FreeMemMB, &m.Host.CPUBusyPct, &m.Host.MemTotalMB, &m.Host.MemAvailMB,
			&dev.CPUBusyPct, &dev.MemTotalMB, &dev.MemAvailMB, &m.RuntimeError,
			&usedCPU, &usedMem, &m.Running, &m.Provider, &m.ownerID, &m.poolMS, &m.onlineSince)
		if dev.MemTotalMB > 0 {
			m.Host.Device = &dev
		}
		m.FreeCPUMilli = max(0, min(m.CPUMilli-usedCPU, m.Host.FreeCPUMilli))
		m.FreeMemMB = max(0, min(m.MemMB-usedMem, m.Host.FreeMemMB))
		out = append(out, m)
	}
	return out
}

// poolTime is how long the machine has been in the pool, able to take work.
func (m machineRow) poolTime(now int64) int64 {
	if m.Status == "online" && m.onlineSince > 0 {
		return m.poolMS + max(0, now-m.onlineSince)
	}
	return m.poolMS
}

func (s *Server) machines(where string, args ...any) ([]machineRow, error) {
	rows, err := s.db.Query(machineQuery+where+` ORDER BY m.created_at`, args...)
	if err != nil {
		return nil, err
	}
	return scanMachines(rows), nil
}

func (s *Server) handleMachines(w http.ResponseWriter, r *http.Request) {
	ms, err := s.machines("")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	out := make([]proto.MachineView, len(ms))
	for i, m := range ms {
		out[i] = m.MachineView
	}
	writeJSON(w, 200, out)
}

// removeMachine takes a laptop out of the pool for good: its token stops
// working and whatever ran on it moves elsewhere. The row stays for history.
func (s *Server) removeMachine(idOrName string) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var id string
	if err := tx.QueryRow(`SELECT id FROM machines WHERE (id = ? OR name = ?) AND status != 'removed' LIMIT 1`, idOrName, idOrName).Scan(&id); err != nil {
		return "", errors.New("no such machine")
	}
	now := nowMS()
	if err := markLost(tx, id, "lost", now); err != nil {
		return "", err
	}
	if err := setStatus(tx, id, "removed", now); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE machines SET token_hash = ? WHERE id = ?`, "removed-"+newSecret(), id); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	log.Printf("registry: %s removed from the pool", id)
	s.kickAssigner()
	return id, nil
}

func (s *Server) handleRemoveMachine(w http.ResponseWriter, r *http.Request) {
	id, err := s.removeMachine(r.PathValue("id"))
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"removed": id})
}
