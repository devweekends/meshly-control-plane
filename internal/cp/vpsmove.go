package cp

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"fyp/internal/proto"
)

// Planned moves ([0024](../../docs/decisions/0024-vps-planned-move.md)): its
// owner moves a VPS whose machine is online to another machine, losing
// nothing:
//
//  1. the owner asks (POST move, optionally naming the machine): move_to is
//     set, and its machine's spec says Drain;
//  2. its machine stops it, sends a last copy that holds everything it
//     saved, and reports it drained (that copy's number);
//  3. once that copy is still the newest, the scheduler moves it to
//     move_to (or the best machine with room, if move_to has none left),
//     where it is restored from that copy. Its old machine keeps its disk,
//     the same as that copy, as a leftover.
//
// The owner can cancel until step 3 (DELETE move); a move not done within
// plannedMoveMax is called off. A machine that goes offline meanwhile is
// handled as any offline machine (moveVPS), which calls the planned move off.

// plannedMoveMax: a planned move not finished this long after it was asked
// is called off, and the VPS starts again where it was.
const plannedMoveMax = time.Hour

// moveOption is a machine a VPS can move to, for its page.
type moveOption struct {
	Name      string `json:"name"`
	OnlinePct int    `json:"online_pct"` // the share of its life it has been online
}

// moveOptions lists where VPS v could move now, best first.
func (s *Server) moveOptions(v vpsRow) []moveOption {
	fit, err := vpsTargets(s.db, vpsPlace{id: v.id, name: v.name, orgID: v.orgID, cpu: v.cpu, mem: v.mem, disk: v.diskMB,
		copySeq: v.copySeq, writtenGen: v.writtenGen}, v.machineID, nowMS())
	if err != nil {
		return nil
	}
	now := nowMS()
	out := []moveOption{}
	for _, m := range fit {
		out = append(out, moveOption{Name: m.Name, OnlinePct: int(m.reliability(now)*100 + 0.5)})
	}
	return out
}

// machineOnlinePct is the share of its life a machine has been online.
func (s *Server) machineOnlinePct(id string) int {
	ms, err := s.machines(" AND m.id = ?", id)
	if err != nil || len(ms) == 0 {
		return 0
	}
	return int(ms[0].reliability(nowMS())*100 + 0.5)
}

// planMove starts a planned move of VPS v to the machine named to ("": the
// best with room). It returns the machine's name.
func (s *Server) planMove(v vpsRow, to, by string) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var state, machine, moveTo string
	var copySeq int64
	if err := tx.QueryRow(`SELECT state, machine_id, move_to, copy_seq FROM vps WHERE id = ? FOR UPDATE`, v.id).Scan(&state, &machine, &moveTo, &copySeq); err != nil {
		return "", err
	}
	switch {
	case moveTo != "":
		return "", errors.New("it is moving already")
	case state != vpsRunning && state != vpsStopped:
		return "", errors.New("only a VPS that is running or stopped can move")
	case copySeq == 0:
		return "", errors.New("it has no copy yet: it can move once its first copy is saved")
	}
	now := nowMS()
	fit, err := vpsTargets(tx, vpsPlace{id: v.id, name: v.name, orgID: v.orgID, cpu: v.cpu, mem: v.mem, disk: v.diskMB,
		copySeq: copySeq, writtenGen: v.writtenGen}, machine, now)
	if err != nil {
		return "", err
	}
	var target *vpsTarget
	for i := range fit {
		if to == "" || fit[i].Name == to {
			target = &fit[i]
			break
		}
	}
	switch {
	case target == nil && to != "":
		return "", fmt.Errorf("%s has no room for it now, or isn't one of its cloud's machines", to)
	case target == nil:
		return "", errNoRoom
	}
	if _, err := tx.Exec(`UPDATE vps SET move_to = ?, move_by = ?, move_asked_at = ?, drained_seq = 0, drained_gen = 0, updated_at = ? WHERE id = ?`,
		target.ID, by, now, now, v.id); err != nil {
		return "", err
	}
	vpsEvent(tx, v.id, fmt.Sprintf("move to %s asked by %s: it stops on %s, sends everything it has saved, then starts on %s. Nothing is lost",
		target.Name, by, v.machineName, target.Name), now)
	if err := bumpVersion(tx, machine); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	s.waits.wake(machine)
	log.Printf("vps: %s moves from %s to %s, asked by %s", v.name, machine, target.ID, by)
	return target.Name, nil
}

// cancelMove calls a planned move off: the VPS starts again where it is.
func cancelMove(tx *sql.Tx, id, why string, now int64) (bool, error) {
	var machine string
	if err := tx.QueryRow(`UPDATE vps SET move_to = '', move_by = '', drained_seq = 0, drained_gen = 0, updated_at = ? WHERE id = ? AND move_to <> ''
RETURNING machine_id`, now, id).Scan(&machine); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	vpsEvent(tx, id, why, now)
	return true, bumpVersion(tx, machine)
}

// finishMoves moves the VPSs whose machine has drained them (their last copy
// is still the newest), and calls off planned moves past plannedMoveMax.
func (s *Server) finishMoves(now int64) {
	for _, id := range s.ids(`SELECT id FROM vps WHERE move_to <> '' AND drained_seq > 0 AND drained_seq = copy_seq AND drained_gen = generation
  AND state = 'stopped'`) {
		if err := s.finishMove(id, now); err != nil {
			log.Printf("vps: finishing the move of %s: %v", id, err)
		}
	}
	for _, id := range s.ids(`SELECT id FROM vps WHERE move_to <> '' AND move_asked_at < ?`, now-plannedMoveMax.Milliseconds()) {
		tx, err := s.db.Begin()
		if err != nil {
			return
		}
		var machine string
		tx.QueryRow(`SELECT machine_id FROM vps WHERE id = ?`, id).Scan(&machine)
		if ok, err := cancelMove(tx, id, fmt.Sprintf("the move didn't finish within %s, so it is called off: it starts again where it was", plannedMoveMax), now); err == nil && ok && tx.Commit() == nil {
			s.waits.wake(machine)
		}
		tx.Rollback()
	}
}

// finishMove moves a drained VPS to move_to (or, if that has no room any
// more, the best machine that has), restored there from its last copy,
// which holds everything it saved. With no machine at all, the move is off.
func (s *Server) finishMove(id string, now int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	v := vpsPlace{id: id}
	var machine, name, moveTo, moveBy, state string
	var gen, drainedSeq, drainedGen int64
	if err := tx.QueryRow(`SELECT v.name, COALESCE(v.org_id, ''), v.cpu_milli, v.mem_mb, v.disk_mb, v.copy_seq, v.written_gen,
  v.machine_id, v.state, v.generation, v.move_to, v.move_by, v.drained_seq, v.drained_gen, COALESCE(m.name, '')
FROM vps v LEFT JOIN machines m ON m.id = v.machine_id WHERE v.id = ? FOR UPDATE OF v`, id).
		Scan(&v.name, &v.orgID, &v.cpu, &v.mem, &v.disk, &v.copySeq, &v.writtenGen,
			&machine, &state, &gen, &moveTo, &moveBy, &drainedSeq, &drainedGen, &name); err != nil {
		return err
	}
	if moveTo == "" || drainedSeq != v.copySeq || drainedGen != gen || state != vpsStopped {
		return nil // called off, or a newer copy came: not drained any more
	}
	fit, err := vpsTargets(tx, v, machine, now)
	if err != nil {
		return err
	}
	var to *vpsTarget
	for i := range fit {
		if fit[i].ID == moveTo {
			to = &fit[i]
		}
	}
	if to == nil && len(fit) > 0 {
		to = &fit[0]
	}
	if to == nil {
		if _, err := cancelMove(tx, id, "the move is off: no other machine has room for it any more, so it starts again on "+name, now); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		s.waits.wake(machine)
		return nil
	}
	tx.Exec(`SELECT 1 FROM machines WHERE id = ? FOR UPDATE`, to.ID)
	if _, err := tx.Exec(`INSERT INTO vps_leftovers(vps_id, machine_id, generation, remove_after) VALUES(?,?,?,0)
ON CONFLICT (vps_id, machine_id) DO UPDATE SET generation = EXCLUDED.generation, remove_after = 0`, id, machine, gen); err != nil {
		return err
	}
	tx.Exec(`DELETE FROM vps_leftovers WHERE vps_id = ? AND machine_id = ?`, id, to.ID)
	if _, err := tx.Exec(`UPDATE vps SET machine_id = ?, generation = generation + 1, state = 'creating', error = '', move_held = 0, adopting = ?,
  move_to = '', move_by = '', drained_seq = 0, drained_gen = 0, updated_at = ? WHERE id = ?`, to.ID, to.holds, now, id); err != nil {
		return err
	}
	tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, id)
	vpsEvent(tx, id, fmt.Sprintf("moved by %s: it stopped on %s and sent everything it had saved, so nothing is lost. It starts on %s from that copy",
		moveBy, name, to.Name), now)
	if err := bumpVersion(tx, machine); err != nil {
		return err
	}
	if err := bumpVersion(tx, to.ID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	log.Printf("vps: %s moved from %s to %s (planned)", id, machine, to.ID)
	s.waits.wake(to.ID)
	return nil
}

// drainedReported says whether any report says a VPS is drained (the
// scheduler then finishes its move at once).
func drainedReported(reps []proto.VPSReport) bool {
	for _, r := range reps {
		if r.Drained {
			return true
		}
	}
	return false
}

// handlePlannedMove: POST move on a VPS whose machine is online,
// {"to": "<machine name>"} optional.
func (s *Server) handlePlannedMove(w http.ResponseWriter, r *http.Request, u account, v vpsRow) {
	var req struct {
		To string `json:"to"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		fail(w, 400, "the body is {\"to\": \"machine name\"}, or nothing")
		return
	}
	if s.copies == nil {
		fail(w, 409, "this platform keeps no VPS copies, so VPSs can't move")
		return
	}
	if _, err := s.planMove(v, req.To, u.Email); err != nil {
		if errors.Is(err, errNoRoom) {
			fail(w, 409, "No other machine has room for it now.")
			return
		}
		fail(w, 409, err.Error())
		return
	}
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleCancelMove: DELETE move calls a planned move off.
func (s *Server) handleCancelMove(w http.ResponseWriter, r *http.Request, u account) {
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
	ok, err := cancelMove(tx, v.id, "move cancelled by "+u.Email+": it starts again on "+v.machineName, nowMS())
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if !ok {
		fail(w, 409, "it isn't moving")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.waits.wake(v.machineID)
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}
