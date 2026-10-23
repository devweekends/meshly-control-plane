package cp

import (
	"database/sql"
	"time"
)

// Capacity tracker. Laptops are not cut into pieces: a machine's free capacity
// is the smaller of
//
//	(what the owner offered − what our instances already reserve) and
//	(what the host reporter measured as free after the owner's reserve).
//
// So when the owner starts using the laptop heavily, free capacity drops at the
// next sync, and several consumers' instances can share one laptop.

type placement struct {
	machineID string
}

// failedRecently is how long a machine where an instance failed to start (or
// kept crashing) is skipped for that workload, so a broken laptop does not take
// the same app again and again.
const failedRecently = 10 * time.Minute

// findMachine returns an online machine with room for cpu/mem. Copies of one
// service go on different machines; a retry avoids machines where the workload
// was lost or evicted, and skips machines where it recently failed.
func findMachine(tx *sql.Tx, workloadID string, cpu, mem int) (placement, error) {
	var p placement
	err := tx.QueryRow(`
SELECT id FROM (
  SELECT m.id, m.created_at,
    MIN(m.cpu_milli - COALESCE(SUM(w.cpu_milli), 0), m.host_free_cpu) AS free_cpu,
    MIN(m.mem_mb   - COALESCE(SUM(w.mem_mb), 0),    m.host_free_mem) AS free_mem,
    (SELECT COUNT(*) FROM instances x WHERE x.workload_id = ? AND x.machine_id = m.id AND x.state IN ('lost','evicted')) AS bad_here,
    (SELECT COUNT(*) FROM instances f WHERE f.workload_id = ? AND f.machine_id = m.id AND f.state = 'failed' AND f.updated_at > ?) AS failed_here,
    (SELECT COUNT(*) FROM instances y WHERE y.workload_id = ? AND y.machine_id = m.id AND y.state IN `+active+`) AS mine_here
  FROM machines m
  LEFT JOIN instances i ON i.machine_id = m.id AND i.state IN `+active+`
  LEFT JOIN workloads w ON w.id = i.workload_id
  WHERE m.status = 'online'
  GROUP BY m.id
) WHERE free_cpu >= ? AND free_mem >= ? AND mine_here = 0 AND failed_here = 0
ORDER BY bad_here, created_at LIMIT 1`, workloadID, workloadID, nowMS()-failedRecently.Milliseconds(), workloadID, cpu, mem).Scan(&p.machineID)
	return p, err
}
