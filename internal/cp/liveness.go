package cp

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Liveness monitor, every 2 s:
//   - a machine with no sync for OfflineAfter becomes offline (no new work);
//     after LostAfter its instances are lost and moved;
//   - faster: a machine silent for FastDownAfter whose apps' Piko tunnels are
//     all gone is down now, so its apps fail over in seconds, not minutes;
//   - an organization's lease that has run out stops its app.

func (s *Server) livenessLoop() { s.loop(2*time.Second, nil, s.livenessOnce) }

func (s *Server) livenessOnce() {
	now := nowMS()
	s.expireBuilds(now)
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
		s.machineDown(id, fmt.Sprintf("silent for %s", s.cfg.LostAfter))
	}
	s.pikoHealth(now)
	for _, name := range s.ids(`SELECT name FROM workloads WHERE lease_until > 0 AND lease_until < ? AND state IN ('active','queued')`, now) {
		if _, err := s.stopWorkload(name, "expired"); err == nil {
			log.Printf("leases: %s's lease ended: stopped", name)
		}
	}
}

// machineDown marks a machine offline and its instances lost, so the scheduler
// promotes standbys and places replacements at once.
func (s *Server) machineDown(id, why string) {
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	now := nowMS()
	if setStatus(tx, id, "offline", now) != nil || markLost(tx, id, "lost", now) != nil || bumpVersion(tx, id) != nil || tx.Commit() != nil {
		return
	}
	log.Printf("liveness: %s down (%s): its instances are lost and move elsewhere", id, why)
	s.kickAssigner()
}

// pikoHealth asks Piko how many tunnels each app has. A machine that has gone
// quiet (no sync for FastDownAfter) and whose apps are all missing tunnels has
// dropped off the network: it is down now, without waiting for LostAfter.
// Copies of one app share its endpoint, so an app counts as missing a tunnel
// when Piko has fewer than the machines that reported one.
func (s *Server) pikoHealth(now int64) {
	if s.cfg.PikoAdmin == "" {
		return
	}
	counts, err := s.pikoEndpoints()
	if err != nil {
		return
	}
	rows, err := s.db.Query(`SELECT m.id, w.name FROM machines m
JOIN instances i ON i.machine_id = m.id AND i.state = 'running' AND i.tunnel AND i.role = 'primary'
JOIN workloads w ON w.id = i.workload_id
WHERE m.status IN ('online','offline') AND m.last_seen < ?`, now-s.cfg.FastDownAfter.Milliseconds())
	if err != nil {
		return
	}
	serving := map[string][]string{} // quiet machine -> its tunneled apps
	for rows.Next() {
		var m, ep string
		rows.Scan(&m, &ep)
		serving[m] = append(serving[m], ep)
	}
	rows.Close()
	for m, eps := range serving {
		gone := true
		for _, ep := range eps {
			var expected int
			s.db.QueryRow(`SELECT COUNT(*) FROM instances i JOIN workloads w ON w.id = i.workload_id
WHERE w.name = ? AND i.state = 'running' AND i.tunnel AND i.role = 'primary'`, ep).Scan(&expected)
			if counts[ep] >= expected {
				gone = false
				break
			}
		}
		if gone {
			s.machineDown(m, "no sync and its Piko tunnels are gone")
		}
	}
}

// pikoEndpoints reads Piko's status API: endpoint -> connected tunnels.
func (s *Server) pikoEndpoints() (map[string]int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(s.cfg.PikoAdmin, "/")+"/status/upstream/endpoints", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("piko status: %s", resp.Status)
	}
	out := map[string]int{}
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// setStatus moves a machine between online, offline, unhealthy and removed,
// and keeps its pool time: only time spent online, able to take work, counts.
func setStatus(tx *sql.Tx, machineID, status string, now int64) error {
	var prev, role, org string
	var since int64
	if err := tx.QueryRow(`SELECT status, online_since, role, COALESCE(org_id, '') FROM machines WHERE id = ?`, machineID).
		Scan(&prev, &since, &role, &org); err != nil {
		return err
	}
	if prev == status {
		return nil
	}
	if role == proto.RoleLabs {
		labMachineStatus(tx, org, machineID, status)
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
		log.Printf("query: %v", err)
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
// re-queues their jobs; services get their standby promoted or a replacement.
func markLost(tx *sql.Tx, machineID, state string, now int64) error {
	if _, err := tx.Exec(`UPDATE workloads SET state = 'queued'
WHERE kind = 'job' AND state IN ('queued','running')
AND id IN (SELECT workload_id FROM instances WHERE machine_id = ? AND state IN `+active+`)`, machineID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE instances SET state = ?, tunnel = FALSE, updated_at = ?, `+endInstance+` WHERE machine_id = ? AND state IN `+active,
		state, now, now, machineID)
	if err != nil {
		return err
	}
	return requeueBuilds(tx, machineID) // a builder's builds go to another one
}
