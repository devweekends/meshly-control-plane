package cp

import (
	"database/sql"
	"log"
	"time"
)

// Liveness monitor: every 2 s, a machine with no sync for OfflineAfter becomes
// offline (no new work); after LostAfter its instances are lost and moved.

func (s *Server) livenessLoop() {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for range t.C {
		now := nowMS()
		for _, id := range s.ids(`SELECT id FROM machines WHERE status = 'online' AND last_seen < ?`, now-s.cfg.OfflineAfter.Milliseconds()) {
			tx, err := s.db.Begin()
			if err != nil {
				continue
			}
			if setStatus(tx, id, "offline", now) == nil && tx.Commit() == nil {
				log.Printf("liveness: %s offline, no sync for %s", id, s.cfg.OfflineAfter)
			} else {
				tx.Rollback()
			}
		}
		for _, id := range s.ids(`SELECT DISTINCT m.id FROM machines m JOIN instances i ON i.machine_id = m.id
WHERE m.status = 'offline' AND m.last_seen < ? AND i.state IN `+active, now-s.cfg.LostAfter.Milliseconds()) {
			tx, err := s.db.Begin()
			if err != nil {
				continue
			}
			if markLost(tx, id, "lost", now) == nil && bumpVersion(tx, id) == nil && tx.Commit() == nil {
				log.Printf("liveness: %s silent for %s, its instances are lost and will be placed elsewhere", id, s.cfg.LostAfter)
				s.kickAssigner()
			} else {
				tx.Rollback()
			}
		}
	}
}

// setStatus moves a machine between online, offline, unhealthy and removed,
// and keeps its pool time: only time spent online, able to take work, counts.
func setStatus(tx *sql.Tx, machineID, status string, now int64) error {
	var prev string
	var since int64
	if err := tx.QueryRow(`SELECT status, online_since FROM machines WHERE id = ?`, machineID).Scan(&prev, &since); err != nil {
		return err
	}
	if prev == status {
		return nil
	}
	switch {
	case status == "online":
		_, err := tx.Exec(`UPDATE machines SET status = 'online', online_since = ? WHERE id = ?`, now, machineID)
		return err
	case prev == "online" && since > 0:
		_, err := tx.Exec(`UPDATE machines SET status = ?, pool_ms = pool_ms + ?, online_since = 0 WHERE id = ?`,
			status, max(0, now-since), machineID)
		return err
	default:
		_, err := tx.Exec(`UPDATE machines SET status = ?, online_since = 0 WHERE id = ?`, status, machineID)
		return err
	}
}

func (s *Server) ids(q string, args ...any) []string {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

// markLost marks every active instance on the machine lost (or evicted) and
// re-queues their jobs; services get replacement copies from the assigner.
func markLost(tx *sql.Tx, machineID, state string, now int64) error {
	if _, err := tx.Exec(`UPDATE workloads SET state = 'queued'
WHERE kind = 'job' AND state IN ('queued','running')
AND id IN (SELECT workload_id FROM instances WHERE machine_id = ? AND state IN `+active+`)`, machineID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE instances SET state = ?, updated_at = ?, `+endInstance+` WHERE machine_id = ? AND state IN `+active,
		state, now, now, machineID)
	return err
}
