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

	"github.com/devweekends/meshly-control-plane/pkg/proto"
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
//
// A move to a machine that can copies first (decision 0054, move_precopy):
// before step 2, while the VPS runs on, its new machine restores its newest
// copy ahead (SyncResponse.VPSPrefetch) and catches up with the copies it
// sends meanwhile. Step 2 begins once that machine holds the newest copy (or
// the one before, after precopyNear), or after precopyMax; then the new
// machine fetches only what the last copy changed, and the VPS is down for
// that, not for its whole disk.

// plannedMoveMax: a planned move not finished this long after its VPS began
// to stop for it is called off, and the VPS starts again where it was.
const plannedMoveMax = time.Hour

// precopyNear: copying first, a new machine one copy behind the newest is
// near enough after this long (a VPS that changes much sends copies about as
// fast as a slow link catches up with them). precopyMax: the VPS stops for
// its move after this long however far its new machine is, which then
// restores the rest from where it got to.
const (
	precopyNear = time.Hour
	precopyMax  = 6 * time.Hour
)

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
// best with room), at once (at 0) or, with a warning first, at at (decision
// 0041). It returns the machine's name.
func (s *Server) planMove(v vpsRow, to, by string, at int64) (string, error) {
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
	case state != vpsRunning && state != vpsStopped && state != vpsFailed:
		// failed: its machine is online but can't start it; it sends what
		// it saved from its disk (O-5 in the VPS move test of 2026-12-25).
		return "", errors.New("only a VPS that is running, stopped or failed can move")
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
	if at <= now {
		at = 0
	}
	// Its new machine copies it first when its agent can (decision 0054).
	// One that is failed is down already: it sends what it saved at once.
	var precopy bool
	tx.QueryRow(`SELECT (',' || vps_can || ',') LIKE '%,`+proto.VPSCanPrecopy+`,%' FROM machines WHERE id = ?`, target.ID).Scan(&precopy)
	precopy = precopy && state != vpsFailed
	if _, err := tx.Exec(`UPDATE vps SET move_to = ?, move_by = ?, move_asked_at = ?, move_at = ?, drained_seq = 0, drained_gen = 0,
  move_precopy = ?, move_ready_seq = 0, move_doing = '', updated_at = ? WHERE id = ?`,
		target.ID, by, now, at, precopy, now, v.id); err != nil {
		return "", err
	}
	when := "it stops"
	if at > 0 {
		when = fmt.Sprintf("at %s it stops", time.UnixMilli(at).UTC().Format("15:04 UTC"))
	}
	switch {
	case precopy && at > 0:
		vpsEvent(tx, v.id, fmt.Sprintf("move to %s asked by %s: %s copies its disk meanwhile; %s on %s, sends what changed since, then starts on %s. Nothing is lost",
			target.Name, by, target.Name, when, v.machineName, target.Name), now)
	case precopy:
		vpsEvent(tx, v.id, fmt.Sprintf("move to %s asked by %s: %s copies its disk first, while it runs on; then it stops on %s, sends what changed since, and starts on %s. Nothing is lost",
			target.Name, by, target.Name, v.machineName, target.Name), now)
	default:
		vpsEvent(tx, v.id, fmt.Sprintf("move to %s asked by %s: %s on %s, sends everything it has saved, then starts on %s. Nothing is lost",
			target.Name, by, when, v.machineName, target.Name), now)
	}
	if err := bumpVersion(tx, machine); err != nil {
		return "", err
	}
	if precopy {
		if err := bumpVersion(tx, target.ID); err != nil { // it fetches ahead from now
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	s.waits.wake(machine)
	if precopy {
		s.waits.wake(target.ID)
	}
	log.Printf("vps: %s moves from %s to %s, asked by %s (copying first: %v)", v.name, machine, target.ID, by, precopy)
	return target.Name, nil
}

// cancelMove calls a planned move off: the VPS starts again where it is.
func cancelMove(tx *sql.Tx, id, why string, now int64) (bool, error) {
	var machine, to string
	tx.QueryRow(`SELECT move_to FROM vps WHERE id = ?`, id).Scan(&to)
	if to != "" {
		bumpVersion(tx, to) // it stops fetching ahead (decision 0054)
	}
	if err := tx.QueryRow(`UPDATE vps SET move_to = '', move_by = '', drained_seq = 0, drained_gen = 0,
  move_precopy = FALSE, move_ready_seq = 0, move_doing = '', updated_at = ? WHERE id = ? AND move_to <> ''
RETURNING machine_id`, now, id).Scan(&machine); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	vpsEvent(tx, id, why, now)
	return true, bumpVersion(tx, machine)
}

// startMoveNow starts a planned move that waits for its time (move_at): its
// machine drains the VPS now. by says who, or why.
func (s *Server) startMoveNow(id, by string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var machine string
	// It stops now however far its new machine is with copying it first
	// (decision 0054): the warning was its time for that.
	if err := tx.QueryRow(`UPDATE vps SET move_at = 0, move_asked_at = ?, move_precopy = FALSE, updated_at = ? WHERE id = ? AND move_to <> '' AND move_at > 0
RETURNING machine_id`, nowMS(), nowMS(), id).Scan(&machine); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // started already, or called off
		}
		return err
	}
	vpsEvent(tx, id, "its planned move starts now ("+by+"): it stops, sends everything it has saved, then starts on the other machine", nowMS())
	if err := bumpVersion(tx, machine); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.waits.wake(machine)
	return nil
}

// finishMoves starts planned moves whose time has come (decision 0041),
// moves the VPSs whose machine has drained them (their last copy is still
// the newest), and calls off planned moves past plannedMoveMax.
func (s *Server) finishMoves(now int64) {
	for _, id := range s.ids(`SELECT id FROM vps WHERE move_to <> '' AND move_at > 0 AND move_at <= ?`, now) {
		if err := s.startMoveNow(id, "its warning time is up"); err != nil {
			log.Printf("vps: starting the planned move of %s: %v", id, err)
		}
	}
	// Moves that copy first (decision 0054): the VPS stops once its new
	// machine holds its newest copy, or near enough, or has had long enough.
	for _, id := range s.ids(`SELECT id FROM vps WHERE move_to <> '' AND move_precopy AND move_at = 0 AND (
  (move_ready_seq > 0 AND move_ready_seq >= copy_seq)
  OR (move_ready_seq > 0 AND move_ready_seq >= copy_seq - 1 AND move_asked_at < ?)
  OR move_asked_at < ?)`, now-precopyNear.Milliseconds(), now-precopyMax.Milliseconds()) {
		if err := s.startDrain(id, now); err != nil {
			log.Printf("vps: stopping %s for its planned move: %v", id, err)
		}
	}
	for _, id := range s.ids(`SELECT id FROM vps WHERE move_to <> '' AND drained_seq > 0 AND drained_seq = copy_seq AND drained_gen = generation
  AND state = 'stopped'`) {
		if err := s.finishMove(id, now); err != nil {
			log.Printf("vps: finishing the move of %s: %v", id, err)
		}
	}
	for _, id := range s.ids(`SELECT id FROM vps WHERE move_to <> '' AND move_at = 0 AND NOT move_precopy AND move_asked_at < ?`, now-plannedMoveMax.Milliseconds()) {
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
  move_to = '', move_by = '', drained_seq = 0, drained_gen = 0, move_precopy = FALSE, move_ready_seq = 0, move_doing = '',
  updated_at = ? WHERE id = ?`, to.ID, to.holds, now, id); err != nil {
		return err
	}
	tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, id)
	vpsEvent(tx, id, fmt.Sprintf("moved by %s: it stopped on %s and sent everything it had saved, so nothing is lost. It starts on %s from that copy",
		moveBy, name, to.Name), now)
	if to.ID != moveTo {
		log.Printf("vps: %s goes to %s, not %s (no room there any more): what %s fetched ahead is of no use", id, to.ID, moveTo, moveTo)
	}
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

// startDrain ends a planned move's copying first (decision 0054): its
// machine stops the VPS now and sends what changed since.
func (s *Server) startDrain(id string, now int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var machine, moveTo string
	var ready, copySeq, asked int64
	if err := tx.QueryRow(`SELECT machine_id, move_to, move_ready_seq, copy_seq, move_asked_at FROM vps
WHERE id = ? AND move_to <> '' AND move_precopy FOR UPDATE`, id).Scan(&machine, &moveTo, &ready, &copySeq, &asked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // started already, or called off
		}
		return err
	}
	var to string
	tx.QueryRow(`SELECT name FROM machines WHERE id = ?`, moveTo).Scan(&to)
	why := fmt.Sprintf("%s holds its disk as it was at copy %d: it stops now, sends what changed since, and starts on %s", to, ready, to)
	if ready == 0 || ready < copySeq-1 {
		why = fmt.Sprintf("copying its disk to %s first took %s: it stops now, and %s fetches the rest after", to,
			(time.Duration(now-asked) * time.Millisecond).Round(time.Minute), to)
	}
	// plannedMoveMax counts from now: the VPS is down from here.
	if _, err := tx.Exec(`UPDATE vps SET move_precopy = FALSE, move_asked_at = ?, updated_at = ? WHERE id = ?`, now, now, id); err != nil {
		return err
	}
	vpsEvent(tx, id, why, now)
	if err := bumpVersion(tx, machine); err != nil {
		return err
	}
	if err := bumpVersion(tx, moveTo); err != nil { // it fetches no more ahead
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.waits.wake(machine)
	s.waits.wake(moveTo)
	log.Printf("vps: %s stops for its move to %s (%s holds copy %d of %d)", id, moveTo, moveTo, ready, copySeq)
	return nil
}

// prefetchFor lists the VPSs moving to machine that it fetches ahead of
// their moves (decision 0054).
func (s *Server) prefetchFor(machine string) []proto.VPSPrefetch {
	if s.copies == nil {
		return nil
	}
	rows, err := s.db.Query(`SELECT id, name, generation, copy_key, disk_mb, copy_seq FROM vps
WHERE move_to = ? AND move_precopy AND copy_seq > 0 AND state IN ('running','stopped') ORDER BY created_at`, machine)
	if err != nil {
		return nil
	}
	type row struct {
		p   proto.VPSPrefetch
		key string
	}
	var rs []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.p.ID, &r.p.Name, &r.p.Generation, &r.key, &r.p.DiskMB, &r.p.CopySeq) == nil {
			rs = append(rs, r)
		}
	}
	rows.Close()
	var out []proto.VPSPrefetch
	for _, r := range rs {
		if r.p.CopyKey = s.copyKeyOf(r.p.ID, r.key); r.p.CopyKey != "" {
			out = append(out, r.p)
		}
	}
	return out
}

// applyPrefetch keeps what a machine says about the VPSs it fetches ahead of
// their moves there. It says whether one holds its VPS's newest copy now
// (the scheduler then stops that VPS for its move at once).
func applyPrefetch(tx *sql.Tx, machine string, reps []proto.VPSPrefetchReport) bool {
	ready := false
	for _, r := range reps {
		doing := r.Doing
		if r.Error != "" {
			doing = "its last try stopped: " + r.Error
		}
		if len(doing) > 300 {
			doing = doing[:300]
		}
		seq := max(r.Seq, 0)
		var copySeq int64
		if tx.QueryRow(`UPDATE vps SET move_ready_seq = ?, move_doing = ? WHERE id = ? AND move_to = ? AND move_precopy AND generation = ?
  AND (move_ready_seq <> ? OR move_doing <> ?) RETURNING copy_seq`, seq, doing, r.ID, machine, r.Generation, seq, doing).Scan(&copySeq) == nil &&
			seq > 0 && seq >= copySeq {
			ready = true
		}
	}
	return ready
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
	// One that waits to start (its machine's owner is taking it away) starts now.
	if v.moveToName != "" && v.moveAt > nowMS() {
		if err := s.startMoveNow(v.id, "its owner, "+u.Email); err != nil {
			fail(w, 500, err.Error())
			return
		}
		v, _ = s.ownVPS(v.name, u)
		writeJSON(w, 200, s.vpsView(v, true))
		return
	}
	if _, err := s.planMove(v, req.To, u.Email, 0); err != nil {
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

// moveWarning is how long before a move its machine's owner asks for the
// VPS's programs are told (decision 0041), in /run/meshly/metadata.json.
const moveWarning = 10 * time.Minute

// moveResult is what happens to one VPS when its machine's owner moves them
// away.
type moveResult struct {
	Name string `json:"name"`
	To   string `json:"to,omitempty"`
	At   int64  `json:"at,omitempty"`  // when it stops and moves
	Why  string `json:"why,omitempty"` // why it doesn't
}

// handleMachineMoveVPS: a machine's owner is about to switch it off, or take
// it away. Its VPSs move to machines with room as planned moves that lose
// nothing, after moveWarning, so their programs can get ready. It answers
// what moves where, and what can't and why. VPSs' owners see who asked as
// the machine's owner, not by name.
func (s *Server) handleMachineMoveVPS(w http.ResponseWriter, r *http.Request, u account) {
	ms, err := s.machines(` AND m.id = ?`, r.PathValue("id"))
	if err != nil || len(ms) == 0 || (ms[0].ownerID != u.ID && !u.manages(ms[0].orgID)) {
		fail(w, 404, "no such machine")
		return
	}
	m := ms[0]
	if s.copies == nil {
		fail(w, 409, "this platform keeps no VPS copies, so VPSs can't move")
		return
	}
	rows, err := s.db.Query(`SELECT `+vpsCols+vpsFrom+` WHERE v.machine_id = ? AND v.state NOT IN ('deleted','lost','waiting','deleting')
ORDER BY v.created_at`, m.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	var vs []vpsRow
	for rows.Next() {
		if v, err := scanVPS(rows); err == nil {
			vs = append(vs, v)
		}
	}
	rows.Close()
	out := []moveResult{}
	at := nowMS() + moveWarning.Milliseconds()
	for _, v := range vs {
		if v.moveToName != "" {
			out = append(out, moveResult{Name: v.name, To: v.moveToName, Why: "it is moving already"})
			continue
		}
		to, err := s.planMove(v, "", "the owner of "+m.Name, at)
		if err != nil {
			why := err.Error()
			if errors.Is(err, errNoRoom) {
				why = "no other machine has room for it now"
			}
			out = append(out, moveResult{Name: v.name, Why: why})
			continue
		}
		out = append(out, moveResult{Name: v.name, To: to, At: at})
	}
	log.Printf("vps: %s's owner moves its %d VPS(s) away", m.Name, len(vs))
	writeJSON(w, 200, map[string]any{"vps": out})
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
