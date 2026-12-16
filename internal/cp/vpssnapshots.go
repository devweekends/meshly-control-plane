package cp

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/vpsdisk"
)

// Snapshots (decision 0039): a VPS's disk as it was at one moment, kept to
// roll it back to.
//
//   - Taking one: its machine is asked for a copy at once (vps.copy_now, sent
//     as Spec.CopyNow while a snapshot waits). The copy that answers
//     (VPSCopy.Now) is pinned: its full map is kept in vps_snapshots, and its
//     packs are never marked unused while the snapshot is kept (markUnused).
//   - Rolling back: the snapshot becomes the newest copy of a new placement
//     on the same machine. Its machine sets the disk it has aside (kept a
//     day) and restores that copy, as after a move (decision 0023).
//   - Daily: with daily_snapshots on, one a day; the last keepDaily are kept.
//
// Free for now: at most maxSnapshots of one's own per VPS, and the dailies.

const (
	maxSnapshots  = 7                // a VPS's own snapshots, not counting the dailies
	keepDaily     = 7                // daily snapshots kept
	snapshotWait  = 10 * time.Minute // a snapshot whose copy hasn't come by then fails
	snapshotDaily = 24 * time.Hour
	maxSnapName   = 60
)

// snapshotView is a snapshot as its VPS's page shows it.
type snapshotView struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Daily   bool   `json:"daily,omitempty"`
	State   string `json:"state"` // pending, ready or failed
	Error   string `json:"error,omitempty"`
	Created int64  `json:"created"`
	TakenAt int64  `json:"taken_at,omitempty"` // the moment it holds
}

// snapshotsInfo is what a VPS's page says about its snapshots.
type snapshotsInfo struct {
	On    bool           `json:"on"`    // this platform keeps copies, so it can keep snapshots
	Daily bool           `json:"daily"` // one a day, the last keepDaily kept
	Max   int            `json:"max"`   // snapshots of one's own
	Keep  int            `json:"keep"`  // daily ones kept
	Bytes int64          `json:"bytes"` // its copies and snapshots, sealed, in storage
	List  []snapshotView `json:"list"`
}

func (s *Server) snapshotsOf(v vpsRow) snapshotsInfo {
	out := snapshotsInfo{On: s.copies != nil, Daily: v.dailySnapshots, Max: maxSnapshots, Keep: keepDaily, Bytes: v.copyBytes,
		List: []snapshotView{}}
	rows, err := s.db.Query(`SELECT id, name, daily, state, error, created_at, taken_at FROM vps_snapshots WHERE vps_id = ?
ORDER BY created_at DESC, id`, v.id)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sv snapshotView
		if rows.Scan(&sv.ID, &sv.Name, &sv.Daily, &sv.State, &sv.Error, &sv.Created, &sv.TakenAt) == nil {
			out.List = append(out.List, sv)
		}
	}
	return out
}

// keptPacks are the packs VPS id's snapshots hold.
func keptPacks(q querier, id string) (map[int64]bool, error) {
	rows, err := q.Query(`SELECT manifest FROM vps_snapshots WHERE vps_id = ? AND state = 'ready'`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		m, err := vpsdisk.DecodeManifest(b)
		if err != nil {
			return nil, err
		}
		for _, p := range m.Packs {
			out[p.Pack] = true
		}
	}
	return out, rows.Err()
}

// markUnused marks the committed packs of VPS id that neither its newest copy
// (current, its full map) nor any of its snapshots holds: they are deleted
// after copyPackGrace. Call with the VPS's row locked. It updates copy_bytes.
func markUnused(tx *sql.Tx, id string, current vpsdisk.Manifest, now int64) error {
	used, err := keptPacks(tx, id)
	if err != nil {
		return err
	}
	for _, p := range current.Packs {
		used[p.Pack] = true
	}
	rows, err := tx.Query(`SELECT id FROM vps_packs WHERE vps_id = ? AND committed AND unused_at = 0`, id)
	if err != nil {
		return err
	}
	var unused []int64
	for rows.Next() {
		var p int64
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return err
		}
		if !used[p] {
			unused = append(unused, p)
		}
	}
	rows.Close()
	for _, p := range unused {
		if _, err := tx.Exec(`UPDATE vps_packs SET unused_at = ? WHERE id = ?`, now, p); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`UPDATE vps SET copy_bytes = (SELECT COALESCE(SUM(bytes), 0) FROM vps_packs WHERE vps_id = ? AND committed AND unused_at = 0)
WHERE id = ?`, id, id)
	return err
}

// currentMap is VPS id's newest copy as a full map.
func currentMap(q querier, id string) (int64, vpsdisk.Manifest, error) {
	seq, _, m, err := copyMap(q, id)
	if err != nil {
		return 0, vpsdisk.Manifest{}, err
	}
	return seq, vpsdisk.FullManifest(m), nil
}

// pinSnapshots gives the snapshots of VPS id that wait for a copy-now
// request up to upTo the newest copy, which answers it: its full map is kept
// with them. Call inside the transaction that recorded that copy.
func pinSnapshots(tx *sql.Tx, id string, upTo, now int64) error {
	rows, err := tx.Query(`SELECT id, name, daily FROM vps_snapshots WHERE vps_id = ? AND state = 'pending' AND copy_now <= ?`, id, upTo)
	if err != nil {
		return err
	}
	type waiting struct {
		id, name string
		daily    bool
	}
	var ws []waiting
	for rows.Next() {
		var w waiting
		if err := rows.Scan(&w.id, &w.name, &w.daily); err != nil {
			rows.Close()
			return err
		}
		ws = append(ws, w)
	}
	rows.Close()
	if len(ws) == 0 {
		return nil
	}
	seq, full, err := currentMap(tx, id)
	if err != nil {
		return err
	}
	for _, w := range ws {
		if _, err := tx.Exec(`UPDATE vps_snapshots SET state = 'ready', seq = ?, blocks = ?, manifest = ?, taken_at = ? WHERE id = ?`,
			seq, full.Blocks(), full.Encode(), now, w.id); err != nil {
			return err
		}
		what := "daily snapshot taken"
		if !w.daily {
			what = "snapshot " + snapshotLabel(w.name, now) + " taken"
		}
		vpsEvent(tx, id, what+": its disk as it was then, kept to roll back to", now)
	}
	return nil
}

// snapshotLabel is how a snapshot is named in words: its name, or its time.
func snapshotLabel(name string, at int64) string {
	if name != "" {
		return fmt.Sprintf("%q", name)
	}
	return "of " + time.UnixMilli(at).UTC().Format("2 Jan 15:04 UTC")
}

// askSnapshot starts a snapshot of VPS v: its machine is asked for a copy at
// once. by is who asked ("" for the daily schedule). It answers with the
// snapshot's id, or an HTTP code and why not.
func (s *Server) askSnapshot(v vpsRow, name string, daily bool, by string) (string, int, error) {
	switch {
	case s.copies == nil:
		return "", 409, errors.New("this platform keeps no copies of VPS disks, so it can't keep snapshots")
	case v.moveToName != "":
		return "", 409, errors.New("it is moving to another machine: take a snapshot once it has")
	case v.state != vpsRunning && v.state != vpsStopped:
		return "", 409, errors.New("a snapshot can be taken of a VPS that is running or stopped")
	case v.machineID == "" || v.machineStatus != "online":
		return "", 409, errors.New("its machine is offline, and a snapshot needs a copy from it: try again when it is back")
	case !v.can(proto.VPSCanSnapshot):
		return "", 409, fmt.Errorf("its machine, %s, runs an older Meshly that can't take snapshots: it can once that machine updates", v.machineName)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", 500, err
	}
	defer tx.Rollback()
	var state string
	if err := tx.QueryRow(`SELECT state FROM vps WHERE id = ? FOR UPDATE`, v.id).Scan(&state); err != nil ||
		(state != vpsRunning && state != vpsStopped) {
		return "", 409, errors.New("a snapshot can be taken of a VPS that is running or stopped")
	}
	if !daily {
		var n int
		tx.QueryRow(`SELECT COUNT(*) FROM vps_snapshots WHERE vps_id = ? AND NOT daily AND state <> 'failed'`, v.id).Scan(&n)
		if n >= maxSnapshots {
			return "", 409, fmt.Errorf("a VPS keeps at most %d snapshots of its own: delete one first", maxSnapshots)
		}
	}
	now := nowMS()
	var ask int64
	if err := tx.QueryRow(`UPDATE vps SET copy_now = copy_now + 1, updated_at = ? WHERE id = ? RETURNING copy_now`, now, v.id).Scan(&ask); err != nil {
		return "", 500, err
	}
	id := newID("s")
	if _, err := tx.Exec(`INSERT INTO vps_snapshots(id, vps_id, name, daily, copy_now, created_by, created_at) VALUES(?,?,?,?,?,?,?)`,
		id, v.id, name, daily, ask, by, now); err != nil {
		return "", 500, err
	}
	if !daily {
		vpsEvent(tx, v.id, fmt.Sprintf("snapshot %s asked by %s: %s sends a copy of its disk now", snapshotLabel(name, now), by, v.machineName), now)
	}
	if err := bumpVersion(tx, v.machineID); err != nil {
		return "", 500, err
	}
	if err := tx.Commit(); err != nil {
		return "", 500, err
	}
	s.waits.wake(v.machineID)
	return id, 200, nil
}

// handleVPSTakeSnapshot: {"name": "before the upgrade"} (optional).
func (s *Server) handleVPSTakeSnapshot(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	name := strings.Join(strings.Fields(req.Name), " ")
	if len(name) > maxSnapName {
		fail(w, 400, fmt.Sprintf("a snapshot's name is at most %d characters", maxSnapName))
		return
	}
	if _, code, err := s.askSnapshot(v, name, false, u.Email); err != nil {
		fail(w, code, err.Error())
		return
	}
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSDeleteSnapshot deletes a snapshot: the packs only it held are
// deleted after copyPackGrace.
func (s *Server) handleVPSDeleteSnapshot(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var state string
	tx.QueryRow(`SELECT state FROM vps WHERE id = ? FOR UPDATE`, v.id).Scan(&state)
	var name string
	var created int64
	if err := tx.QueryRow(`DELETE FROM vps_snapshots WHERE id = ? AND vps_id = ? RETURNING name, created_at`, r.PathValue("id"), v.id).
		Scan(&name, &created); err != nil {
		fail(w, 404, "this VPS has no such snapshot")
		return
	}
	now := nowMS()
	if _, full, err := currentMap(tx, v.id); err != nil {
		fail(w, 500, err.Error())
		return
	} else if err := markUnused(tx, v.id, full, now); err != nil {
		fail(w, 500, err.Error())
		return
	}
	vpsEvent(tx, v.id, fmt.Sprintf("snapshot %s deleted by %s", snapshotLabel(name, created), u.Email), now)
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSRollBack rolls a VPS back to one of its snapshots: the snapshot
// becomes the newest copy of a new placement on the same machine, which sets
// the disk it had aside (kept a day) and restores that copy. Everything
// written after the snapshot is gone from the VPS.
func (s *Server) handleVPSRollBack(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	switch {
	case v.moveToName != "":
		fail(w, 409, "it is moving to another machine: roll it back once it has")
		return
	case v.state != vpsRunning && v.state != vpsStopped && v.state != vpsFailed:
		fail(w, 409, "a VPS can be rolled back when it is running, stopped or failed")
		return
	case v.machineID == "" || v.machineStatus != "online":
		fail(w, 409, "its machine is offline: roll it back when it is back")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var gen, copySeq, logSeq int64
	var state, machine, moveTo string
	if err := tx.QueryRow(`SELECT generation, copy_seq, log_seq, state, machine_id, move_to FROM vps WHERE id = ? FOR UPDATE`, v.id).
		Scan(&gen, &copySeq, &logSeq, &state, &machine, &moveTo); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if moveTo != "" || machine != v.machineID || (state != vpsRunning && state != vpsStopped && state != vpsFailed) {
		fail(w, 409, "it changed meanwhile: try again")
		return
	}
	var manifest []byte
	var blocks int
	var snapState, name string
	var takenAt int64
	if err := tx.QueryRow(`SELECT COALESCE(manifest, ''), blocks, state, name, taken_at FROM vps_snapshots WHERE id = ? AND vps_id = ?`,
		r.PathValue("id"), v.id).Scan(&manifest, &blocks, &snapState, &name, &takenAt); err != nil {
		fail(w, 404, "this VPS has no such snapshot")
		return
	}
	if snapState != "ready" {
		fail(w, 409, "this snapshot isn't ready: it waits for its copy, or failed")
		return
	}
	m, err := vpsdisk.DecodeManifest(manifest)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	now := nowMS()
	newGen, newSeq := gen+1, copySeq+1
	// The snapshot is its newest copy now. Its log_seq is the hub's newest
	// record: no batch of the log is replayed on top of it, and the new
	// placement's log goes on after it.
	if _, err := tx.Exec(`INSERT INTO vps_photos(vps_id, seq, full_map, generation, blocks, manifest, created_at, log_seq) VALUES(?, ?, TRUE, ?, ?, ?, ?, ?)`,
		v.id, newSeq, newGen, blocks, manifest, now, logSeq); err != nil {
		fail(w, 500, err.Error())
		return
	}
	tx.Exec(`DELETE FROM vps_photos WHERE vps_id = ? AND seq < ?`, v.id, newSeq)
	// A new placement on the same machine, which wrote the newest copy: the
	// disk its machine has is an older placement's, set aside, and the copy
	// is restored (decision 0023).
	if _, err := tx.Exec(`UPDATE vps SET generation = ?, written_gen = ?, copy_seq = ?, copied_at = ?, adopting = FALSE, move_held = 0, error = '',
  state = CASE WHEN power = 'on' THEN 'creating' ELSE 'stopped' END, updated_at = ? WHERE id = ?`,
		newGen, newGen, newSeq, now, now, v.id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, v.id)
	if err := markUnused(tx, v.id, m, now); err != nil {
		fail(w, 500, err.Error())
		return
	}
	vpsEvent(tx, v.id, fmt.Sprintf("rolled back by %s to the snapshot %s, taken %s: it restarts on %s as it was then. "+
		"What it wrote since is gone from it; the disk it had stays aside on %s for a day", u.Email, snapshotLabel(name, takenAt),
		time.UnixMilli(takenAt).UTC().Format("2 Jan 15:04 UTC"), v.machineName, v.machineName), now)
	if err := bumpVersion(tx, machine); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.waits.wake(machine)
	log.Printf("vps: %s rolled back to snapshot %s by %s", v.name, r.PathValue("id"), u.Email)
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// snapshotsOnce, with the copies' rounds: snapshots whose copy didn't come
// fail; daily ones are taken and the oldest let go; a deleted VPS's go.
func (s *Server) snapshotsOnce(now int64) {
	s.db.Exec(`DELETE FROM vps_snapshots WHERE vps_id IN (SELECT id FROM vps WHERE state = 'deleted')`)
	rows, err := s.db.Query(`SELECT id, vps_id, name, daily, created_at FROM vps_snapshots WHERE state = 'pending' AND created_at < ?`,
		now-snapshotWait.Milliseconds())
	if err == nil {
		type late struct {
			id, vps, name string
			daily         bool
			created       int64
		}
		var ls []late
		for rows.Next() {
			var l late
			if rows.Scan(&l.id, &l.vps, &l.name, &l.daily, &l.created) == nil {
				ls = append(ls, l)
			}
		}
		rows.Close()
		for _, l := range ls {
			tx, err := s.db.Begin()
			if err != nil {
				continue
			}
			res, _ := tx.Exec(`UPDATE vps_snapshots SET state = 'failed', error = ? WHERE id = ? AND state = 'pending'`,
				"its machine didn't send a copy within 10 minutes: take another", l.id)
			if n, _ := res.RowsAffected(); n == 1 && !l.daily {
				vpsEvent(tx, l.vps, "snapshot "+snapshotLabel(l.name, l.created)+" failed: its machine didn't send a copy in time", now)
			}
			tx.Commit()
		}
	}
	// Daily ones: about every 24 hours (a failed one is tried again after an hour).
	for _, id := range s.ids(`SELECT v.id FROM vps v JOIN machines m ON m.id = v.machine_id
WHERE v.daily_snapshots AND v.state IN ('running','stopped') AND v.move_to = '' AND m.status = 'online'
  AND NOT EXISTS (SELECT 1 FROM vps_snapshots s WHERE s.vps_id = v.id AND s.daily AND s.state <> 'failed' AND s.created_at > ?)
  AND NOT EXISTS (SELECT 1 FROM vps_snapshots s WHERE s.vps_id = v.id AND s.daily AND s.state = 'failed' AND s.created_at > ?)`,
		now-snapshotDaily.Milliseconds(), now-time.Hour.Milliseconds()) {
		v, err := scanVPS(s.db.QueryRow(`SELECT `+vpsCols+vpsFrom+` WHERE v.id = ?`, id))
		if err != nil {
			continue
		}
		if _, _, err := s.askSnapshot(v, "", true, ""); err != nil {
			log.Printf("vps %s: daily snapshot: %v", v.name, err)
		}
	}
	s.db.Exec(`DELETE FROM vps_snapshots WHERE daily AND state = 'failed' AND created_at < ?`, now-2*snapshotDaily.Milliseconds())
	// The oldest daily ones go once there are more than keepDaily.
	for _, id := range s.ids(`SELECT vps_id FROM vps_snapshots WHERE daily AND state = 'ready' GROUP BY vps_id HAVING COUNT(*) > ?`, keepDaily) {
		if err := s.pruneDaily(id, now); err != nil {
			log.Printf("vps %s: letting old daily snapshots go: %v", id, err)
		}
	}
}

// pruneDaily deletes VPS id's daily snapshots past the newest keepDaily.
func (s *Server) pruneDaily(id string, now int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state string
	if err := tx.QueryRow(`SELECT state FROM vps WHERE id = ? FOR UPDATE`, id).Scan(&state); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM vps_snapshots WHERE vps_id = ? AND daily AND state = 'ready' AND id NOT IN
  (SELECT id FROM vps_snapshots WHERE vps_id = ? AND daily AND state = 'ready' ORDER BY taken_at DESC, id LIMIT ?)`, id, id, keepDaily); err != nil {
		return err
	}
	_, full, err := currentMap(tx, id)
	if err != nil {
		return err
	}
	if err := markUnused(tx, id, full, now); err != nil {
		return err
	}
	return tx.Commit()
}
