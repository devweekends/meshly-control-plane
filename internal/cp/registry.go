package cp

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Machine registry: every machine that joined (a provider's laptop or an
// organization's server), who provides it, what it offers, whether it is alive
// and healthy, and what its host reporter last measured.

func (s *Server) handleCreateKey(w http.ResponseWriter, r *http.Request) {
	var req proto.KeyRequest
	json.NewDecoder(r.Body).Decode(&req)
	k, err := s.createKey("", "", "", req.Uses, time.Duration(max(req.TTLHours, 0))*time.Hour)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, k)
}

// createKey makes an enrollment key. A key made for a capacity promise makes
// the machine that joins with it that promise's machine, owned by its provider
// and in its organization (or the community cloud).
func (s *Server) createKey(ownerID, orgID, capacityID string, uses int, ttl time.Duration) (proto.KeyResponse, error) {
	if uses <= 0 {
		uses = 5
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	k := proto.KeyResponse{Key: "ek_" + newSecret()[:20], ExpiresAt: time.Now().Add(ttl).UnixMilli()}
	_, err := s.db.Exec(`INSERT INTO keys(key, uses_left, expires_at, owner_id, org_id, capacity_id) VALUES(?,?,?,?,?,?)`,
		k.Key, uses, k.ExpiresAt, ownerID, nullStr(orgID), capacityID)
	return k, err
}

// maxOffer is the most a machine may offer: its cores less a tenth, and its
// memory less what its owner keeps (the larger of 512 MB and a tenth).
func maxOffer(hwCPU, hwMem int) (int, int) {
	return hwCPU - hwCPU/10, hwMem - max(512, hwMem/10)
}

// capOffer limits an offer to what the hardware can give, when it is known.
func capOffer(cpu, mem, hwCPU, hwMem int) (int, int) {
	if hwCPU > 0 && hwMem > 0 {
		mc, mm := maxOffer(hwCPU, hwMem)
		cpu, mem = min(cpu, max(mc, unitCPU)), min(mem, max(mm, unitMem))
	}
	return cpu, mem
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
	var ownerID, capID string
	var orgID sql.NullString
	err = tx.QueryRow(`SELECT uses_left, expires_at, owner_id, org_id, capacity_id FROM keys WHERE key = ? FOR UPDATE`, req.Key).
		Scan(&uses, &exp, &ownerID, &orgID, &capID)
	// A person's server key (orgs.go): any number of servers, until they
	// replace it. The server is theirs, in their organization.
	serverKey := false
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRow(`SELECT id, org_id FROM users WHERE server_key = ? AND org_id IS NOT NULL AND org_role IN (?, ?)`,
			req.Key, orgAdmin, orgMaintainer).Scan(&ownerID, &orgID)
		serverKey = err == nil
	}
	if errors.Is(err, sql.ErrNoRows) || (!serverKey && (uses <= 0 || exp < nowMS())) {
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
	cpu, mem := capOffer(req.CPUMilli, req.MemMB, req.HWCPUMilli, req.HWMemMB)
	if !serverKey {
		tx.Exec(`UPDATE keys SET uses_left = uses_left - 1 WHERE key = ?`, req.Key)
	}
	// A builder's key makes a builder: no app is ever placed on it.
	var old sql.NullString
	var role string
	if capID != "" {
		tx.QueryRow(`SELECT machine_id, role FROM capacity WHERE id = ?`, capID).Scan(&old, &role)
	}
	if _, err := tx.Exec(`INSERT INTO machines(id,name,token_hash,owner_id,org_id,os,public_ip,cpu_milli,mem_mb,hw_cpu_milli,hw_mem_mb,
  host_free_cpu,host_free_mem,status,last_seen,version,created_at,online_since,role)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,'online',?,1,?,?,?)`, id, req.Name, hashToken(token), ownerID, orgID, req.OS, s.clientIP(r),
		cpu, mem, req.HWCPUMilli, req.HWMemMB, cpu, mem, now, now, now, role); err != nil {
		fail(w, 500, err.Error())
		return
	}
	// The machine fulfils its capacity promise. A key made without one (a
	// server key, or the admin CLI's) still gets a promise, so every machine
	// has a capacity status.
	if capID != "" {
		if old.Valid && old.String != "" {
			// Joining again with a new key: the old machine leaves for good.
			if err := retireMachine(tx, old.String, now); err != nil {
				fail(w, 500, err.Error())
				return
			}
		}
		tx.Exec(`UPDATE capacity SET machine_id = ?, withdrawn_at = 0 WHERE id = ?`, id, capID)
	} else {
		tx.Exec(`INSERT INTO capacity(id,name,owner_id,org_id,machine_id,cpu_milli,mem_mb,created_at) VALUES(?,?,?,?,?,?,?,?)`,
			newID("c"), req.Name, ownerID, orgID, id, cpu, mem, now)
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("machine %s (%s, %s) enrolled: offers %d mCPU, %d MB, provider %q, org %q", id, req.Name, req.OS, cpu, mem, ownerID, orgID.String)
	s.kickAssigner()
	writeJSON(w, http.StatusOK, proto.EnrollResponse{MachineID: id, Token: token, Mode: proto.ModeMeshly})
}

// clientIP is the address a request came from: the one the proxy in front
// vouches for (CLIENT_IP_HEADER) when there is one, or else, behind nginx, the
// first address in X-Forwarded-For (or X-Real-IP), which the sender may have
// written. Copies of one app prefer machines on different networks, so a
// house's power cut cannot take them all down.
func (s *Server) clientIP(r *http.Request) string {
	if ip := s.visitorIP(r); ip != "" {
		return ip
	}
	if f := r.Header.Get("X-Forwarded-For"); f != "" {
		return strings.TrimSpace(strings.Split(f, ",")[0])
	}
	if ip := r.Header.Get("X-Real-IP"); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) machineByToken(r *http.Request) (string, error) {
	var id string
	err := s.db.QueryRow(`SELECT id FROM machines WHERE token_hash = ? AND status != 'removed'`, hashToken(bearer(r))).Scan(&id)
	return id, err
}

// recordCheckIn is run for every sync: last-seen time, host and device
// measurements, the owner's current offer (it may have changed in the desktop
// app, and is capped by the hardware), and health. A machine whose container
// runtime is broken is unhealthy: it gets no new work and what it ran is moved
// at once (moved = true).
func recordCheckIn(tx *sql.Tx, machineID string, req *proto.SyncRequest, ip string, now int64) (prev string, moved bool, err error) {
	h := req.Host
	if err = tx.QueryRow(`SELECT status FROM machines WHERE id = ? FOR UPDATE`, machineID).Scan(&prev); err != nil {
		return
	}
	_, err = tx.Exec(`UPDATE machines SET last_seen = ?, synced_at = ?, runtime_error = ?, public_ip = ?,
  host_free_cpu = ?, host_free_mem = ?, host_busy_pct = ?, host_mem_total = ?, host_mem_avail = ? WHERE id = ?`,
		now, now, req.RuntimeError, ip, h.FreeCPUMilli, h.FreeMemMB, h.CPUBusyPct, h.MemTotalMB, h.MemAvailMB, machineID)
	if err == nil && h.HWCPUMilli > 0 && h.HWMemMB > 0 {
		_, err = tx.Exec(`UPDATE machines SET hw_cpu_milli = ?, hw_mem_mb = ? WHERE id = ?`, h.HWCPUMilli, h.HWMemMB, machineID)
	}
	if err == nil { // whether it can keep VPS disks (vpscopies.go)
		_, err = tx.Exec(`UPDATE machines SET vps_store = ?, vps_room_mb = ?, vps_store_error = ?, vps_set_aside = ?, vps_systemd = ?, vps_can = ? WHERE id = ?`,
			h.VPSStore, h.VPSRoomMB, h.VPSStoreError, h.VPSSetAside, h.VPSSystemd, strings.Join(h.VPSCan, ","), machineID)
	}
	if err == nil { // whether it can run lab sessions (labs.go)
		labs, labsError, version := h.Labs, h.LabsError, cleanVersion(h.AgentVersion)
		if why := labAgentTooOld(version); labs && why != "" {
			labs, labsError = false, why // an agent with a fault that breaks labs (versions.go)
		}
		labsVM := "" // the CPU's own, also for agents from before PVM
		if h.LabsVM == proto.LabsVMPVM {
			labsVM = proto.LabsVMPVM
		}
		_, err = tx.Exec(`UPDATE machines SET labs = ?, labs_error = ?, arch = ?, labs_vm = ?, sandboxes = ?, sandbox_internet = ?, sandbox_pause = ?, sandbox_preview = ?,
  sandbox_secrets = ?, sandbox_egress = ?, sandbox_dockerfile = ?, sandbox_volumes = ?, sandbox_copies = ?, agent_version = ? WHERE id = ?`,
			labs, labsError, h.Arch, labsVM, h.Sandboxes, h.Sandboxes && h.SandboxInternet, h.Sandboxes && h.SandboxPause, h.Sandboxes && h.SandboxPreview,
			h.Sandboxes && h.SandboxInternet && h.SandboxSecrets, h.Sandboxes && h.SandboxInternet && h.SandboxEgress, h.Sandboxes && h.SandboxDockerfile,
			h.Sandboxes && h.SandboxVolumes, h.Sandboxes && h.SandboxVolumes && h.SandboxCopies, version, machineID)
	}
	if err == nil { // how far it is with the labs' downloads (labprefetch.go)
		err = recordLabsPrefetch(tx, machineID, req.LabsPrefetch)
	}
	if err == nil && h.Device != nil {
		_, err = tx.Exec(`UPDATE machines SET dev_busy_pct = ?, dev_mem_total = ?, dev_mem_avail = ? WHERE id = ?`,
			h.Device.CPUBusyPct, h.Device.MemTotalMB, h.Device.MemAvailMB, machineID)
	}
	if err == nil && req.OfferCPUMilli > 0 && req.OfferMemMB > 0 {
		cpu, mem := capOffer(req.OfferCPUMilli, req.OfferMemMB, h.HWCPUMilli, h.HWMemMB)
		_, err = tx.Exec(`UPDATE machines SET cpu_milli = ?, mem_mb = ? WHERE id = ?`, cpu, mem, machineID)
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

// machineQuery lists machines with what their instances and switched-on VPSs
// reserve, so free capacity can be worked out the same way the scheduler does.
const machineQuery = `
SELECT m.id, m.name, m.status, m.cpu_milli, m.mem_mb, m.last_seen, m.version,
  m.host_free_cpu, m.host_free_mem, m.host_busy_pct, m.host_mem_total, m.host_mem_avail,
  m.dev_busy_pct, m.dev_mem_total, m.dev_mem_avail, m.runtime_error,
  COALESCE((SELECT SUM(w.cpu_milli) FROM instances i JOIN workloads w ON w.id = i.workload_id WHERE i.machine_id = m.id AND i.state IN ` + active + `), 0)
    + COALESCE((SELECT SUM(v.cpu_milli) FROM vps v WHERE v.machine_id = m.id AND ` + vpsHolds + `), 0),
  COALESCE((SELECT SUM(w.mem_mb) FROM instances i JOIN workloads w ON w.id = i.workload_id WHERE i.machine_id = m.id AND i.state IN ` + active + `), 0)
    + COALESCE((SELECT SUM(v.mem_mb) FROM vps v WHERE v.machine_id = m.id AND ` + vpsHolds + `), 0),
  COALESCE((SELECT SUM(w.units) FROM instances i JOIN workloads w ON w.id = i.workload_id WHERE i.machine_id = m.id AND i.state IN ` + active + `), 0)
    + COALESCE((SELECT SUM(v.units) FROM vps v WHERE v.machine_id = m.id AND ` + vpsHolds + `), 0),
  (SELECT COUNT(*) FROM instances i WHERE i.machine_id = m.id AND i.state IN ` + active + `),
  COALESCE(u.email, ''), m.owner_id, COALESCE(m.org_id, ''), COALESCE(o.name, ''), m.os, m.public_ip,
  m.hw_cpu_milli, m.hw_mem_mb, m.pool_ms, m.online_since, m.synced_at, m.created_at, m.role, m.arch, m.agent_version
FROM machines m LEFT JOIN users u ON u.id = m.owner_id LEFT JOIN orgs o ON o.id = m.org_id
WHERE m.status != 'removed'`

type machineRow struct {
	proto.MachineView
	ownerID, orgID, orgName string
	os, publicIP            string
	arch                    string // its CPU type, amd64 or arm64 ("" from older agents: x86)
	agentVersion            string // its agent's release ("" from agents older than v0.1.0)
	hwCPU, hwMem            int
	usedUnits               int
	poolMS, onlineSince     int64
	syncedAt, createdAt     int64
}

func scanMachines(rows *sql.Rows) []machineRow {
	defer rows.Close()
	out := []machineRow{}
	for rows.Next() {
		var m machineRow
		var dev proto.DeviceReport
		var usedCPU, usedMem int
		if err := rows.Scan(&m.ID, &m.Name, &m.Status, &m.CPUMilli, &m.MemMB, &m.LastSeen, &m.Version,
			&m.Host.FreeCPUMilli, &m.Host.FreeMemMB, &m.Host.CPUBusyPct, &m.Host.MemTotalMB, &m.Host.MemAvailMB,
			&dev.CPUBusyPct, &dev.MemTotalMB, &dev.MemAvailMB, &m.RuntimeError,
			&usedCPU, &usedMem, &m.usedUnits, &m.Running, &m.Provider, &m.ownerID, &m.orgID, &m.orgName, &m.os, &m.publicIP,
			&m.hwCPU, &m.hwMem, &m.poolMS, &m.onlineSince, &m.syncedAt, &m.createdAt, &m.Role, &m.arch, &m.agentVersion); err != nil {
			log.Printf("registry: %v", err)
			continue
		}
		if dev.MemTotalMB > 0 {
			m.Host.Device = &dev
		}
		m.Host.HWCPUMilli, m.Host.HWMemMB = m.hwCPU, m.hwMem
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

// reliability is the share of its life a machine has spent online: the
// scheduler prefers machines that are usually there.
func (m machineRow) reliability(now int64) float64 {
	life := now - m.createdAt
	if life <= 0 {
		return 1
	}
	return min(1, float64(m.poolTime(now))/float64(life))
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

// retireMachine takes a machine out of the pool for good inside tx: its token
// stops working and whatever ran on it moves elsewhere. The row stays for history.
func retireMachine(tx *sql.Tx, id string, now int64) error {
	if err := markLost(tx, id, "lost", now); err != nil {
		return err
	}
	if err := vpsMachineGone(tx, id, now); err != nil {
		return err
	}
	if err := setStatus(tx, id, "removed", now); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE machines SET token_hash = ? WHERE id = ?`, "removed-"+newSecret(), id)
	return err
}

// removeMachine retires a machine named by id or name.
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
	if err := retireMachine(tx, id, nowMS()); err != nil {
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
