package cp

import (
	"database/sql"

	"fyp/internal/proto"
)

// Capacity tracker. The two products decide "is there room?" differently:
//
//   Meshly: no units. A machine's free capacity is the smaller of
//     (what the owner offered − what our instances already reserve) and
//     (what the host reporter measured as free after the owner's reserve).
//     So if the owner starts using the laptop heavily, free capacity drops at the next sync.
//
//   Atrium: capacity is handed out as units. An instance needs a free unit that
//     belongs to the workload's owner; the unit sets its size.

type placement struct {
	machineID string
	unitID    string // Atrium only
}

// findMeshlyMachine returns an online machine with room for cpu/mem. Copies of
// one service go on different machines; a retried job avoids machines where it was lost.
func findMeshlyMachine(tx *sql.Tx, workloadID string, cpu, mem int) (placement, error) {
	var p placement
	err := tx.QueryRow(`
SELECT id FROM (
  SELECT m.id, m.created_at,
    MIN(m.cpu_milli - COALESCE(SUM(w.cpu_milli), 0), m.host_free_cpu) AS free_cpu,
    MIN(m.mem_mb   - COALESCE(SUM(w.mem_mb), 0),    m.host_free_mem) AS free_mem,
    (SELECT COUNT(*) FROM instances x WHERE x.workload_id = ? AND x.machine_id = m.id AND x.state IN ('lost','evicted')) AS bad_here,
    (SELECT COUNT(*) FROM instances y WHERE y.workload_id = ? AND y.machine_id = m.id AND y.state IN `+active+`) AS mine_here
  FROM machines m
  LEFT JOIN instances i ON i.machine_id = m.id AND i.state IN `+active+`
  LEFT JOIN workloads w ON w.id = i.workload_id
  WHERE m.status = 'online'
  GROUP BY m.id
) WHERE free_cpu >= ? AND free_mem >= ? AND mine_here = 0
ORDER BY bad_here, created_at LIMIT 1`, workloadID, workloadID, cpu, mem).Scan(&p.machineID)
	return p, err
}

// findAtriumUnit returns a free unit owned by owner on an online machine that
// does not already run a copy of this workload.
func findAtriumUnit(tx *sql.Tx, workloadID, owner string) (placement, error) {
	var p placement
	err := tx.QueryRow(`
SELECT u.id, u.machine_id FROM units u JOIN machines m ON m.id = u.machine_id
WHERE u.owner = ? AND m.status = 'online'
  AND NOT EXISTS (SELECT 1 FROM instances i WHERE i.unit_id = u.id AND i.state IN `+active+`)
  AND NOT EXISTS (SELECT 1 FROM instances j WHERE j.workload_id = ? AND j.machine_id = u.machine_id AND j.state IN `+active+`)
ORDER BY (SELECT COUNT(*) FROM instances x WHERE x.workload_id = ? AND x.machine_id = u.machine_id AND x.state = 'lost'),
  u.created_at
LIMIT 1`, owner, workloadID, workloadID).Scan(&p.unitID, &p.machineID)
	return p, err
}

// unitsCPUOnMachine is how much of a machine's offer is already cut into units.
func unitsOnMachine(tx *sql.Tx, machineID string) (cpu, mem int) {
	tx.QueryRow(`SELECT COALESCE(SUM(cpu_milli),0), COALESCE(SUM(mem_mb),0) FROM units WHERE machine_id = ?`, machineID).Scan(&cpu, &mem)
	return
}

func (s *Server) meshly() bool { return s.cfg.Mode == proto.ModeMeshly }
