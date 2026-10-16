package cp

import (
	"database/sql"
	"errors"
	"log"
	"time"

	"fyp/internal/proto"
)

// Assigner (the MVP scheduler): decides which machine, and in Atrium which unit,
// gets each instance. It runs on every change and every 5 s. Later strategies
// (bin packing, Meshly's availability-aware scoring) replace findMeshlyMachine.

type workloadRow struct {
	id, name, kind, state, owner string
	replicas, retries, cpu, mem  int
}

func (s *Server) kickAssigner() {
	select {
	case s.assign <- struct{}{}:
	default:
	}
}

func (s *Server) assignLoop() {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.assign:
		case <-t.C:
		}
		s.assignOnce()
	}
}

func (s *Server) assignOnce() {
	rows, err := s.db.Query(`SELECT id, name, kind, state, owner, replicas, retries, cpu_milli, mem_mb
FROM workloads WHERE state IN ('active','queued') ORDER BY created_at`)
	if err != nil {
		log.Printf("assigner: %v", err)
		return
	}
	var ws []workloadRow
	for rows.Next() {
		var w workloadRow
		rows.Scan(&w.id, &w.name, &w.kind, &w.state, &w.owner, &w.replicas, &w.retries, &w.cpu, &w.mem)
		ws = append(ws, w)
	}
	rows.Close()
	for _, w := range ws {
		for s.placeOne(w) {
		}
	}
}

// placeOne places at most one instance of w. The capacity check and the
// reservation happen in one transaction on the single database connection,
// so two placements can never both take the last free capacity.
func (s *Server) placeOne(w workloadRow) bool {
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()

	var running, attempts int
	tx.QueryRow(`SELECT COUNT(*) FROM instances WHERE workload_id = ? AND state IN `+active, w.id).Scan(&running)
	tx.QueryRow(`SELECT COALESCE(MAX(attempt), 0) FROM instances WHERE workload_id = ?`, w.id).Scan(&attempts)

	need := 0
	switch {
	case w.kind == proto.KindService:
		need = w.replicas - running
	case w.state == "queued" && running == 0:
		if attempts >= w.retries+1 {
			tx.Exec(`UPDATE workloads SET state = 'failed' WHERE id = ?`, w.id)
			tx.Commit()
			log.Printf("job %s failed: all %d attempts used", w.name, attempts)
			return false
		}
		need = 1
	}
	if need <= 0 {
		return false
	}

	var p placement
	if s.meshly() {
		p, err = findMeshlyMachine(tx, w.id, w.cpu, w.mem)
	} else {
		p, err = findAtriumUnit(tx, w.id, w.owner)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false // no room right now; tried again on the next change or tick
	} else if err != nil {
		log.Printf("assigner: %v", err)
		return false
	}

	id, now := newID("i"), nowMS()
	if _, err := tx.Exec(`INSERT INTO instances(id, workload_id, machine_id, unit_id, attempt, state, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, 'assigned', ?, ?)`, id, w.id, p.machineID, p.unitID, attempts+1, now, now); err != nil {
		log.Printf("assigner: %v", err)
		return false
	}
	if bumpVersion(tx, p.machineID) != nil || tx.Commit() != nil {
		return false
	}
	where := p.machineID
	if p.unitID != "" {
		where += " in " + p.unitID
	}
	log.Printf("assigner: %s attempt %d (%s) -> %s", w.name, attempts+1, id, where)
	s.waits.wake(p.machineID)
	return true
}
