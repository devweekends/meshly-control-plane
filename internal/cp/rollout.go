package cp

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"time"

	"fyp/internal/proto"
)

// Redeploy: an app's owner pushed a new build to the same tag and wants it
// live, at the same address. The control plane asks the registry what the tag
// points to now (images.go). A new digest becomes the app's target, and its
// copies are replaced one at a time, each new copy started before an old one
// stops:
//
//   - a copy runs the target build, or it is old;
//   - an old primary stops only once a new primary serves (running, its tunnel
//     up). Piko load-balances an app's tunnels, so for a moment old and new
//     serve the same URL side by side, and visitors never meet a gap;
//   - when no machine has room for one more copy, an old copy makes way first:
//     with several copies the others serve meanwhile; a single one leaves a
//     short gap;
//   - a new copy that fails, or does not move on for rolloutStuck, ends the
//     redeploy: the app goes back to the build it ran before, whose copies
//     still serve, and its page says why.
//
// Like the scheduler it is level-triggered: each pass looks at the copies and
// makes at most one change, so a restarted control plane carries on.

// rolloutStuck is how long a new copy may go without moving on (downloaded,
// running, serving) before the redeploy is given up: a first download of a big
// image on home internet takes minutes.
const rolloutStuck = 15 * time.Minute

// rolloutCopy is an active copy, as a redeploy sees it.
type rolloutCopy struct {
	id, machine, role, state, digest string
	tunnel                           bool
	started, updated                 int64
}

// ready: a primary serves visitors; a standby runs warm.
func (c rolloutCopy) ready() bool {
	return c.state == proto.StateRunning && (c.role == proto.RoleStandby || c.tunnel)
}

// rolloutStep makes at most one change towards every copy of w running its
// target build, and reports whether it made one.
func (s *Server) rolloutStep(w workloadRow) bool {
	if w.rolloutAt == 0 || w.kind != proto.KindService {
		return false
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	now := nowMS()
	var from string
	var since int64
	// The app's row stays locked: a redeploy changing its target waits for this step.
	if tx.QueryRow(`SELECT digest, rollout_from, rollout_at FROM workloads WHERE id = ? AND state = 'active' FOR UPDATE`, w.id).
		Scan(&w.digest, &from, &since) != nil || since == 0 {
		return false
	}
	// A copy of the new build that failed ends the redeploy. (Going back to the
	// build that ran before, nothing is new, so nothing rolls back.)
	fresh := w.digest != from
	if fresh {
		var why string
		if tx.QueryRow(`SELECT error FROM instances WHERE workload_id = ? AND digest = ? AND state = 'failed' AND created_at >= ?
ORDER BY updated_at DESC LIMIT 1`, w.id, w.digest, since).Scan(&why) == nil {
			if why == "" {
				why = "a copy of it did not start"
			}
			return s.rollBack(tx, w, from, "the new build failed: "+why, now)
		}
	}
	rows, err := tx.Query(`SELECT id, machine_id, role, state, tunnel, digest, started_at, updated_at FROM instances
WHERE workload_id = ? AND state IN `+active+` ORDER BY created_at`, w.id)
	if err != nil {
		return false
	}
	var oldP, oldS, newP, newS []rolloutCopy
	pending, stuck := false, false
	for rows.Next() {
		var c rolloutCopy
		rows.Scan(&c.id, &c.machine, &c.role, &c.state, &c.tunnel, &c.digest, &c.started, &c.updated)
		switch {
		case c.digest != w.digest && c.role == proto.RoleStandby:
			oldS = append(oldS, c)
		case c.digest != w.digest:
			oldP = append(oldP, c)
		case !c.ready():
			pending = true
			stuck = stuck || (fresh && now-c.updated > rolloutStuck.Milliseconds())
		case c.role == proto.RoleStandby:
			newS = append(newS, c)
		default:
			newP = append(newP, c)
		}
	}
	rows.Close()
	if stuck {
		return s.rollBack(tx, w, from, "a copy of the new build did not serve within 15 minutes", now)
	}
	wantP, _ := w.wants()
	switch {
	case len(oldP)+len(oldS) == 0:
		// Every copy runs the new build: done once one of them serves.
		if !pending && len(newP) > 0 {
			tx.Exec(`UPDATE workloads SET rollout_at = 0, rollout_from = '' WHERE id = ?`, w.id)
			if tx.Commit() == nil {
				log.Printf("redeploy: every copy of %s runs %s", w.name, shortDigest(w.digest))
			}
		}
		return false
	case pending:
		return false // a new copy is on its way: one change at a time
	case len(oldS) > 0:
		// A standby serves nobody: it is replaced first.
		return s.replaceStandby(tx, w, oldS[0], now)
	case len(newP) > 0 && len(oldP)+len(newP) > wantP:
		// A new primary serves beside the old ones: one old one can go.
		return s.stopCopy(tx, firstToStop(oldP), now)
	case len(newS) > 0:
		// The new standby runs warm: it becomes a primary beside the old one.
		makePrimary(tx, newS[0].id, newS[0].started, now)
		log.Printf("redeploy: %s's new standby %s becomes a primary", w.name, newS[0].id)
		return s.commitWake(tx, newS[0].machine)
	}
	// One more primary on the new build, beside the old ones.
	if c, ok := s.pick(tx, w, poolStrategy(w), now); ok {
		id, err := addCopy(tx, w, c.ID, proto.RolePrimary, nextAttempt(tx, w.id), now)
		if err != nil {
			return false
		}
		log.Printf("redeploy: %s gets %s on %s, beside its old copies", w.name, id, c.ID)
		return s.commitWake(tx, c.ID)
	}
	// No machine has room for one more: an old copy makes way. With others
	// serving, visitors do not notice; a single copy leaves a short gap.
	if serving(oldP, newP) >= 2 || wantP == 1 {
		log.Printf("redeploy: no room for one more copy of %s: an old one makes way", w.name)
		return s.stopCopy(tx, firstToStop(oldP), now)
	}
	return false
}

// serving counts the primaries that serve visitors now.
func serving(sets ...[]rolloutCopy) int {
	n := 0
	for _, set := range sets {
		for _, c := range set {
			if c.role == proto.RolePrimary && c.ready() {
				n++
			}
		}
	}
	return n
}

// firstToStop is the old copy to stop next: one that serves nobody, or else the oldest.
func firstToStop(cs []rolloutCopy) rolloutCopy {
	for _, c := range cs {
		if !c.ready() {
			return c
		}
	}
	return cs[0]
}

func nextAttempt(tx *sql.Tx, workloadID string) int {
	var n int
	tx.QueryRow(`SELECT COALESCE(MAX(attempt), 0) FROM instances WHERE workload_id = ?`, workloadID).Scan(&n)
	return n + 1
}

// stopCopy ends one copy: its machine drops it at once.
func (s *Server) stopCopy(tx *sql.Tx, c rolloutCopy, now int64) bool {
	tx.Exec(`UPDATE instances SET state = 'stopped', tunnel = FALSE, updated_at = ?, `+endInstance+` WHERE id = ?`, now, now, c.id)
	return s.commitWake(tx, c.machine)
}

// replaceStandby stops an old standby and, where there is room, places a new
// one in the same step.
func (s *Server) replaceStandby(tx *sql.Tx, w workloadRow, old rolloutCopy, now int64) bool {
	tx.Exec(`UPDATE instances SET state = 'stopped', tunnel = FALSE, updated_at = ?, `+endInstance+` WHERE id = ?`, now, now, old.id)
	machines := []string{old.machine}
	if c, ok := s.pick(tx, w, standbyStrategy{base: poolStrategy(w)}, now); ok {
		if id, err := addCopy(tx, w, c.ID, proto.RoleStandby, nextAttempt(tx, w.id), now); err == nil {
			log.Printf("redeploy: %s's standby replaced by %s on %s", w.name, id, c.ID)
			machines = append(machines, c.ID)
		}
	}
	return s.commitWake(tx, machines...)
}

// rollBack ends a redeploy whose new build failed: its copies stop, and the
// app's target goes back to the build it ran before, which the scheduler
// places wherever a copy is missing. why shows on the app's page.
func (s *Server) rollBack(tx *sql.Tx, w workloadRow, from, why string, now int64) bool {
	var machines []string
	rows, err := tx.Query(`SELECT DISTINCT machine_id FROM instances WHERE workload_id = ? AND digest = ? AND state IN `+active, w.id, w.digest)
	if err != nil {
		return false
	}
	for rows.Next() {
		var m string
		rows.Scan(&m)
		machines = append(machines, m)
	}
	rows.Close()
	tx.Exec(`UPDATE instances SET state = 'stopped', tunnel = FALSE, updated_at = ?, `+endInstance+` WHERE workload_id = ? AND digest = ? AND state IN `+active,
		now, now, w.id, w.digest)
	tx.Exec(`UPDATE workloads SET digest = ?, digest_at = ?, rollout_at = 0, rollout_from = '', rollout_error = ? WHERE id = ?`, from, now, why, w.id)
	if !s.commitWake(tx, machines...) {
		return false
	}
	log.Printf("redeploy: %s back on its previous build: %s", w.name, why)
	return true
}

// commitWake bumps the machines' versions, commits, and wakes their held syncs.
func (s *Server) commitWake(tx *sql.Tx, machines ...string) bool {
	for _, m := range machines {
		if bumpVersion(tx, m) != nil {
			return false
		}
	}
	if tx.Commit() != nil {
		return false
	}
	for _, m := range machines {
		s.waits.wake(m)
	}
	return true
}

// redeploy makes digest the app's target build and reports whether anything
// changed, and whether copies are being replaced. An app with no copy placed
// just gets its next ones on the new build. A failed app runs again: its
// failures were another build's, or its machines'.
func (s *Server) redeploy(id, digest string) (changed, rolling bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback()
	var state, target, from string
	var since int64
	if err := tx.QueryRow(`SELECT state, digest, rollout_from, rollout_at FROM workloads WHERE id = ? FOR UPDATE`, id).
		Scan(&state, &target, &from, &since); err != nil {
		return false, false, err
	}
	if digest == target && state != "failed" {
		return false, since > 0, nil
	}
	if digest != target {
		if since == 0 {
			from = target // what serves now, and where a failed redeploy goes back to
		}
		var live int
		tx.QueryRow(`SELECT COUNT(*) FROM instances WHERE workload_id = ? AND state IN `+active, id).Scan(&live)
		since = 0
		if live > 0 {
			since = nowMS()
		}
	}
	if since == 0 {
		from = ""
	}
	if _, err := tx.Exec(`UPDATE workloads SET state = 'active', digest = ?, digest_at = ?, rollout_at = ?, rollout_from = ?, rollout_error = ''
WHERE id = ?`, digest, nowMS(), since, from, id); err != nil {
		return false, false, err
	}
	if err := tx.Commit(); err != nil {
		return false, false, err
	}
	s.kickAssigner()
	return true, since > 0, nil
}

// handleRedeploy asks the registry again what the app's image tag points to.
// A new build replaces the copies one at a time, at the same address. The same
// build changes nothing, unless the app had failed: then it runs again.
func (s *Server) handleRedeploy(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	switch {
	case rec.kind != proto.KindService:
		fail(w, 400, "only services can be redeployed: run the job again instead")
		return
	case rec.state == "expired":
		fail(w, 409, "its organization's lease ended: deploy it again")
		return
	}
	if rec.source != "" { // built from source: build the branch's newest commit, rolled out when done
		id, code, err := s.rebuild(r.Context(), rec, u.ID)
		if err != nil {
			fail(w, code, err.Error())
			return
		}
		log.Printf("web: %s redeployed %s: build %s", u.Email, rec.name, id)
		writeJSON(w, 200, map[string]any{"updated": false, "rolling": false, "build": id})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), imageCheckTimeout)
	digest, err := s.digestOf(ctx, rec.image)
	cancel()
	if err != nil {
		fail(w, http.StatusBadGateway, "could not check "+rec.image+": "+err.Error())
		return
	}
	changed, rolling, err := s.redeploy(rec.id, digest)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if changed {
		log.Printf("web: %s redeployed %s at %s", u.Email, rec.name, shortDigest(digest))
	}
	writeJSON(w, 200, map[string]any{"updated": changed, "rolling": rolling, "digest": digest})
}
