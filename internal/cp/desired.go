package cp

import (
	"database/sql"
	"sync"

	"fyp/internal/proto"
)

// Desired-state store: what should run on each machine, with a version number
// that goes up on every change. Every sync reply carries the whole list.

func bumpVersion(tx *sql.Tx, machineID string) error {
	_, err := tx.Exec(`UPDATE machines SET version = version + 1 WHERE id = ?`, machineID)
	return err
}

func desiredInstances(db *sql.DB, machineID string) ([]proto.InstanceSpec, error) {
	rows, err := db.Query(`
SELECT i.id, w.name, w.kind, w.image, w.cmd, w.env, w.port, w.cpu_milli, w.mem_mb, i.attempt, w.created_by, i.role, w.logs_until > ?
FROM instances i
JOIN workloads w ON w.id = i.workload_id
WHERE i.machine_id = ? AND i.state IN `+active+` ORDER BY i.created_at`, nowMS(), machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.InstanceSpec{}
	for rows.Next() {
		var s proto.InstanceSpec
		var cmd, env string
		if err := rows.Scan(&s.ID, &s.Workload, &s.Kind, &s.Image, &cmd, &env, &s.Port, &s.CPUMilli, &s.MemMB, &s.Attempt,
			&s.Owner, &s.Role, &s.FollowLogs); err != nil {
			return nil, err
		}
		s.Cmd = decodeCmd(cmd)
		if e := decodeEnv(env); len(e) > 0 {
			s.Env = e
		}
		if s.Kind == proto.KindService {
			s.Endpoint = s.Workload
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (s *Server) desired(machineID string) (proto.SyncResponse, error) {
	resp := proto.SyncResponse{Mode: proto.ModeMeshly}
	if err := s.db.QueryRow(`SELECT version FROM machines WHERE id = ?`, machineID).Scan(&resp.Version); err != nil {
		return resp, err
	}
	insts, err := desiredInstances(s.db, machineID)
	if err != nil {
		return resp, err
	}
	resp.Instances = insts
	resp.PikoToken, resp.PikoTokenExp = s.pikoToken(endpointsOf(insts))
	return resp, nil
}

// notifier wakes a machine's held sync request when its desired state changes.
type notifier struct {
	mu    sync.Mutex
	chans map[string]chan struct{}
}

func newNotifier() *notifier { return &notifier{chans: map[string]chan struct{}{}} }

func (n *notifier) wait(id string) <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	ch, ok := n.chans[id]
	if !ok {
		ch = make(chan struct{})
		n.chans[id] = ch
	}
	return ch
}

func (n *notifier) wake(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if ch, ok := n.chans[id]; ok {
		close(ch)
		delete(n.chans, id)
	}
}
