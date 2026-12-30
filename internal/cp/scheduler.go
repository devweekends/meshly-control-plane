package cp

import (
	"database/sql"
	"log"
	"sort"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Scheduler: decides which machine gets each copy of a workload. It runs on
// every change and every 5 s, one placement per transaction.
//
// Where a copy may go and which machine is best is a Strategy:
//
//	Community  machines of the community cloud (no organization)
//	Org        machines of the workload's organization
//	Standby    a warm standby copy: the workload's pool, away from its primary
//
// Copies of one workload never share a machine. A workload's mode says how many
// copies it wants: spot (one), standby (one plus a warm standby that takes over
// when the primary is lost), active (several, all serving through Piko).

type workloadRow struct {
	id, name, kind, state, owner, mode, orgID string
	image                                     string
	replicas, retries, cpu, mem               int
	digest                                    string // the build new copies run ("" = the tag)
	rolloutAt                                 int64  // a redeploy is replacing copies (rollout.go)
	configRev                                 int64  // during a redeploy: the change copies should have started with
	savedConfig                               string // during a redeploy: the variables and secrets to go back to
}

// candidate is an online machine, seen from one workload.
type candidate struct {
	machineRow
	badHere    int // copies lost or evicted here before
	failedHere int // copies that failed here recently
	mineHere   int // active copies here now
}

// Strategy picks machines for a workload's copies.
type Strategy interface {
	Name() string
	// Eligible says whether c may host a copy of w at all.
	Eligible(w workloadRow, c candidate) bool
	// Score ranks eligible machines with room: higher is better. peers are the
	// machines already running copies of w.
	Score(w workloadRow, c candidate, peers []candidate, now int64) float64
}

type communityStrategy struct{}

func (communityStrategy) Name() string { return "community" }
func (communityStrategy) Eligible(w workloadRow, c candidate) bool {
	return c.orgID == ""
}

// Score prefers machines that are usually online, then fills machines already
// in use before waking idle ones (bin packing), and keeps copies apart.
func (communityStrategy) Score(w workloadRow, c candidate, peers []candidate, now int64) float64 {
	return 100*c.reliability(now) + packing(c) + apart(c, peers, 30, 20)
}

type orgStrategy struct{}

func (orgStrategy) Name() string { return "org" }
func (orgStrategy) Eligible(w workloadRow, c candidate) bool {
	return c.orgID != "" && c.orgID == w.orgID
}
func (orgStrategy) Score(w workloadRow, c candidate, peers []candidate, now int64) float64 {
	return 100*c.reliability(now) + packing(c) + apart(c, peers, 30, 20)
}

// standbyStrategy places a warm standby: in the same pool as its primary, but on
// a different provider and network when there is one, on the emptiest machine.
type standbyStrategy struct{ base Strategy }

func (s standbyStrategy) Name() string                             { return "standby" }
func (s standbyStrategy) Eligible(w workloadRow, c candidate) bool { return s.base.Eligible(w, c) }
func (s standbyStrategy) Score(w workloadRow, c candidate, peers []candidate, now int64) float64 {
	return 100*c.reliability(now) + float64(unitsOf(c.FreeCPUMilli, c.FreeMemMB)) + apart(c, peers, 60, 40)
}

// packing: the fuller the machine already is, the higher (0 to 10).
func packing(c candidate) float64 {
	total := unitsOf(c.CPUMilli, c.MemMB)
	if total == 0 {
		return 0
	}
	return 10 * float64(c.usedUnits) / float64(total)
}

// apart penalizes sharing a provider or a network with copies already placed.
// Soft, not a rule: a demo may well have all its laptops in one house.
func apart(c candidate, peers []candidate, sameProvider, sameNetwork float64) float64 {
	score := 0.0
	for _, p := range peers {
		if p.ownerID != "" && p.ownerID == c.ownerID {
			score -= sameProvider
		}
		if p.publicIP != "" && p.publicIP == c.publicIP {
			score -= sameNetwork
		}
	}
	return score
}

// poolStrategy is where a workload's copies may run.
func poolStrategy(w workloadRow) Strategy {
	if w.orgID != "" {
		return orgStrategy{}
	}
	return communityStrategy{}
}

// failedRecently is how long a machine where a copy failed to start (or kept
// crashing) is skipped for that workload, so a broken machine does not take the
// same app again and again.
const failedRecently = 10 * time.Minute

func (s *Server) kickAssigner() {
	select {
	case s.assign <- struct{}{}:
	default:
	}
}

func (s *Server) assignLoop() { s.loop(5*time.Second, s.assign, s.assignOnce) }

func (s *Server) assignOnce() {
	rows, err := s.db.Query(`SELECT id, name, kind, state, owner, mode, COALESCE(org_id, ''), replicas, retries, cpu_milli, mem_mb,
  digest, rollout_at, image FROM workloads WHERE state IN ('active','queued') ORDER BY created_at`)
	if err != nil {
		log.Printf("scheduler: %v", err)
		return
	}
	var ws []workloadRow
	for rows.Next() {
		var w workloadRow
		rows.Scan(&w.id, &w.name, &w.kind, &w.state, &w.owner, &w.mode, &w.orgID, &w.replicas, &w.retries, &w.cpu, &w.mem,
			&w.digest, &w.rolloutAt, &w.image)
		ws = append(ws, w)
	}
	rows.Close()
	s.assignBuilds()
	s.placeVPS()
	s.placeLabs()
	for _, w := range ws {
		// A redeploy goes first: a new build that failed is rolled back before
		// anything else is placed on it.
		for s.rolloutStep(w) || s.placeOne(w) {
		}
	}
}

// wants is how many primaries and standbys w should have.
func (w workloadRow) wants() (primaries, standbys int) {
	switch w.mode {
	case proto.ModeActive:
		return max(w.replicas, 1), 0
	case proto.ModeStandby:
		return 1, 1
	}
	return 1, 0
}

// placeOne makes at most one change for w: promote a standby, place a primary,
// or place a standby. Machine rows are locked while choosing, so a placement
// and the capacity it uses cannot interleave with another.
func (s *Server) placeOne(w workloadRow) bool {
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	now := nowMS()

	var primaries, standbys, attempts int
	tx.QueryRow(`SELECT COUNT(*) FILTER (WHERE role = 'primary'), COUNT(*) FILTER (WHERE role = 'standby')
FROM instances WHERE workload_id = ? AND state IN `+active, w.id).Scan(&primaries, &standbys)
	tx.QueryRow(`SELECT COALESCE(MAX(attempt), 0) FROM instances WHERE workload_id = ?`, w.id).Scan(&attempts)
	tx.QueryRow(`SELECT digest FROM workloads WHERE id = ?`, w.id).Scan(&w.digest) // a redeploy may have just changed it

	role, strategy := proto.RolePrimary, poolStrategy(w)
	switch {
	case w.kind == proto.KindJob:
		if w.state != "queued" || primaries+standbys > 0 {
			return false
		}
		if attempts >= w.retries+1 {
			tx.Exec(`UPDATE workloads SET state = 'failed' WHERE id = ?`, w.id)
			tx.Commit()
			log.Printf("job %s failed: all %d attempts used", w.name, attempts)
			return false
		}
	default:
		wantP, wantS := w.wants()
		switch {
		case primaries < wantP:
			s.openFailover(tx, w, now)
			if machine, ok := s.promoteStandby(tx, w, now); ok {
				if tx.Commit() != nil {
					return false
				}
				s.waits.wake(machine)
				return true
			}
		case standbys < wantS:
			role, strategy = proto.RoleStandby, standbyStrategy{base: strategy}
		default:
			return false
		}
	}

	c, ok := s.pick(tx, w, strategy, now)
	if !ok {
		tx.Commit()  // keeps a failover record opened above
		return false // no room right now; tried again on the next change or tick
	}
	id, err := addCopy(tx, w, c.ID, role, attempts+1, now)
	if err != nil {
		log.Printf("scheduler: %v", err)
		return false
	}
	if role == proto.RolePrimary {
		tx.Exec(`UPDATE failovers SET to_instance = ?, to_machine = ?, how = 'new copy' WHERE workload_id = ? AND `+awaitingCopy, id, c.ID, w.id, w.id)
	}
	if bumpVersion(tx, c.ID) != nil || tx.Commit() != nil {
		return false
	}
	log.Printf("scheduler (%s): %s %s attempt %d (%s) -> %s", strategy.Name(), w.name, role, attempts+1, id, c.ID)
	s.waits.wake(c.ID)
	return true
}

// addCopy records a new copy of w on machine, running w's build. The caller
// bumps the machine's version, commits and wakes it.
func addCopy(tx *sql.Tx, w workloadRow, machine, role string, attempt int, now int64) (string, error) {
	id := newID("i")
	_, err := tx.Exec(`INSERT INTO instances(id, workload_id, machine_id, role, attempt, state, digest, config_rev, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, 'assigned', ?, (SELECT config_rev FROM workloads WHERE id = ?), ?, ?)`, id, w.id, machine, role, attempt, w.digest, w.id, now, now)
	return id, err
}

// pick chooses the best machine with room for w under strategy, or none.
func (s *Server) pick(tx *sql.Tx, w workloadRow, strategy Strategy, now int64) (candidate, bool) {
	// Builders run no apps. A machine that joined but has not checked in yet
	// (synced_at) has not said its CPU type, and no type counts as x86
	// (arch.go): an ARM one would be given an app it can't run.
	rows, err := tx.Query(machineQuery + ` AND m.status = 'online' AND m.synced_at > 0 AND m.role = '' ORDER BY m.created_at`)
	if err != nil {
		log.Printf("scheduler: %v", err)
		return candidate{}, false
	}
	ms := scanMachines(rows)
	type here struct{ bad, failed, mine int }
	counts := map[string]*here{}
	r2, err := tx.Query(`SELECT machine_id, state, updated_at, digest FROM instances WHERE workload_id = ?`, w.id)
	if err != nil {
		return candidate{}, false
	}
	for r2.Next() {
		var m, state, digest string
		var at int64
		r2.Scan(&m, &state, &at, &digest)
		h := counts[m]
		if h == nil {
			h = &here{}
			counts[m] = h
		}
		switch {
		case state == proto.StateLost || state == proto.StateEvicted:
			h.bad++
		case state == proto.StateFailed && at > now-failedRecently.Milliseconds() && digest == w.digest:
			// Only this build's failures: a redeploy that failed here and was
			// rolled back says nothing about the machine and the old build.
			h.failed++
		case state == proto.StateAssigned || state == proto.StateStarting || state == proto.StateRunning:
			h.mine++
		}
	}
	r2.Close()
	var all, peers []candidate
	for _, m := range ms {
		c := candidate{machineRow: m}
		if h := counts[m.ID]; h != nil {
			c.badHere, c.failedHere, c.mineHere = h.bad, h.failed, h.mine
		}
		if c.mineHere > 0 {
			peers = append(peers, c)
		}
		all = append(all, c)
	}
	var fit []candidate
	var platforms []string
	platformsRead := false
	for _, c := range all {
		if c.mineHere != 0 || c.failedHere != 0 || c.FreeCPUMilli < w.cpu || c.FreeMemMB < w.mem || !strategy.Eligible(w, c) {
			continue
		}
		if !c.x86() { // an ARM server or a Mac's VM: only a build for its CPU (arch.go)
			if !platformsRead {
				platforms, platformsRead = imagePlatforms(tx, w.image, w.digest), true
			}
			if !runsOn(platforms, c.arch) {
				continue
			}
		}
		fit = append(fit, c)
	}
	if len(fit) == 0 {
		return candidate{}, false
	}
	sort.SliceStable(fit, func(i, j int) bool {
		if fit[i].badHere != fit[j].badHere {
			return fit[i].badHere < fit[j].badHere
		}
		return strategy.Score(w, fit[i], peers, now) > strategy.Score(w, fit[j], peers, now)
	})
	// Lock the chosen machine's row: its free capacity cannot change under us.
	tx.Exec(`SELECT 1 FROM machines WHERE id = ? FOR UPDATE`, fit[0].ID)
	return fit[0], true
}

// openFailover records that w lost a primary that was serving, once per lost
// copy. down_at is when it really went quiet: for a lost machine, its last
// sync. The record is completed when another copy serves (serving_at).
func (s *Server) openFailover(tx *sql.Tx, w workloadRow, now int64) bool {
	var inst, machine, state, errText string
	var updated, lastSeen int64
	err := tx.QueryRow(`SELECT i.id, i.machine_id, i.state, i.error, i.updated_at, COALESCE(m.last_seen, i.updated_at)
FROM instances i LEFT JOIN machines m ON m.id = i.machine_id
WHERE i.workload_id = ? AND i.role = 'primary' AND i.started_at > 0 AND i.state IN ('lost','failed','evicted')
  AND NOT EXISTS (SELECT 1 FROM failovers f WHERE f.from_instance = i.id)
ORDER BY i.updated_at DESC LIMIT 1`, w.id).Scan(&inst, &machine, &state, &errText, &updated, &lastSeen)
	if err != nil {
		return false
	}
	down := updated
	if state == proto.StateLost {
		down = min(lastSeen, updated)
	}
	reason := state
	if errText != "" {
		reason += ": " + errText
	}
	_, err = tx.Exec(`INSERT INTO failovers(workload_id, from_instance, from_machine, reason, down_at, detected_at)
VALUES(?,?,?,?,?,?) ON CONFLICT (from_instance) DO NOTHING`, w.id, inst, machine, reason, down, updated)
	return err == nil
}

// awaitingCopy: a failover still waiting for the copy that takes over, with
// no such copy yet, or one that ended before it served. It then follows the
// next copy: tied to the dead one, it waited for ever while the app served
// again (decision 0031). Its argument is the workload's id.
const awaitingCopy = `serving_at = 0 AND (to_instance = '' OR to_instance IN
  (SELECT id FROM instances WHERE workload_id = ? AND state NOT IN ` + active + `))`

// promoteStandby turns w's warm standby into its primary. It returns the
// standby's machine: once committed, waking it makes the agent open the tunnel.
func (s *Server) promoteStandby(tx *sql.Tx, w workloadRow, now int64) (string, bool) {
	var id, machine string
	var started int64
	err := tx.QueryRow(`SELECT id, machine_id, started_at FROM instances WHERE workload_id = ? AND role = 'standby' AND state IN `+active+`
ORDER BY (state = 'running') DESC, created_at LIMIT 1`, w.id).Scan(&id, &machine, &started)
	if err != nil {
		return "", false
	}
	makePrimary(tx, id, started, now)
	tx.Exec(`UPDATE failovers SET to_instance = ?, to_machine = ?, how = 'standby promoted' WHERE workload_id = ? AND `+awaitingCopy, id, machine, w.id, w.id)
	if bumpVersion(tx, machine) != nil {
		return "", false
	}
	log.Printf("scheduler: %s standby %s on %s promoted to primary", w.name, id, machine)
	return machine, true
}

// makePrimary turns a standby copy into a primary: its machine opens the
// tunnel once it hears. Billing follows the role: the standby lease ends, a
// primary one starts.
func makePrimary(tx *sql.Tx, id string, started, now int64) {
	tx.Exec(`UPDATE instances SET role = 'primary', updated_at = ? WHERE id = ?`, now, id)
	if started > 0 {
		tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, id)
		openLease(tx, id, now)
	}
}
