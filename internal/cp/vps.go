package cp

import (
	"crypto/rsa"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// VPSs ([0020](../../docs/decisions/0020-vps-first-version.md)): a Linux box
// with root, a disk that lasts and a way in, on one of the pool's machines.
//
// A VPS is not a workload. A workload's copy can be replaced by a fresh one on
// another machine; a VPS's disk is the point of it, so it is placed once and
// stays on that machine:
//
//	placeVPS      a VPS waiting for a machine gets one (the scheduler's round)
//	desiredVPS    what each machine keeps, and what it must remove for good
//	applyVPS      what the agent reports: creating, running, stopped, failed, removed
//	vpsMachineGone a machine that left the platform takes its VPSs' disks with it
//
// While its machine is offline a VPS waits: nothing moves, nothing is deleted.
// Its agent removes it only when vps_remove lists it (the owner deleted it).
// People reach it through the agent's tunnel (tunnel.go): a terminal in the
// dashboard, and `meshly ssh`.

// Where a VPS is in its life (vps.state).
const (
	vpsWaiting  = "waiting"  // no machine with room yet
	vpsCreating = "creating" // placed; its machine is making it
	vpsRunning  = "running"
	vpsStopped  = "stopped"
	vpsFailed   = "failed"
	vpsDeleting = "deleting" // its owner deleted it; its machine has not removed it yet
	vpsDeleted  = "deleted"
	vpsLost     = "lost" // its machine left the platform, and its disk with it
)

// vpsHolds is when a VPS (alias v) holds its CPU and memory on its machine:
// switched on, and placed and alive.
const vpsHolds = `v.power = 'on' AND v.state IN ('creating','running','stopped')`

// vpsImage is an operating system a VPS can start from.
type vpsImage struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Image string `json:"image"`
}

var vpsImages = []vpsImage{
	{ID: "ubuntu-24.04", Label: "Ubuntu 24.04 LTS", Image: "docker.io/library/ubuntu:24.04"},
	{ID: "debian-12", Label: "Debian 12", Image: "docker.io/library/debian:12"},
}

func vpsImageByID(id string) (vpsImage, bool) {
	for _, im := range vpsImages {
		if im.ID == id {
			return im, true
		}
	}
	return vpsImage{}, false
}

func vpsImageLabel(image string) string {
	for _, im := range vpsImages {
		if im.Image == image {
			return im.Label
		}
	}
	return image
}

// vpsReservedNames are the dashboard's own pages under /vps/.
var vpsReservedNames = map[string]bool{"new": true, "keys": true}

// Limits.
const (
	vpsMinMemMB    = 512 // a package manager needs room
	vpsMaxPerUser  = 10
	sshKeysPerUser = 20
	vpsEventsShown = 30
	// lagGrowsMS: a lag this long says the hub is behind (batches go every 2
	// s when it keeps up), and grows until the next batch lands (vpsView).
	lagGrowsMS = 5000
)

func vpsEvent(tx *sql.Tx, id, what string, now int64) {
	tx.Exec(`INSERT INTO vps_events(vps_id, at, what) VALUES(?,?,?)`, id, now, what)
}

// --- placement

// failMoveAfter: a VPS its machine has failed this long to start, with
// nothing gained, moves to another machine (when that loses nothing);
// failMovesMax such moves in a row at most, before it runs again.
const (
	failMoveAfter = 10 * time.Minute
	failMovesMax  = 3
)

// placeVPS moves VPSs whose machine has been offline past their
// move_after_min (from their newest copy, vpscopies.go), but only to a
// machine with room: with none, a VPS waits for its machine, which continues
// from its own disk and loses nothing (decision 0023). It gives each waiting
// VPS that is switched on a machine with room, one transaction each, and
// stops billing VPSs that no longer run where they can be reached.
func (s *Server) placeVPS() {
	now := nowMS()
	// Its machine is back: a VPS that waited for it is no longer held.
	s.db.Exec(`UPDATE vps v SET move_held = 0 FROM machines m WHERE v.move_held > 0 AND m.id = v.machine_id AND m.status = 'online'`)
	s.finishMoves(now) // planned moves whose machine has drained the VPS (vpsmove.go)
	if s.copies != nil {
		// A VPS its machine has failed to start for failMoveAfter, with
		// nothing gained, goes to another machine from its copy, when its
		// machine saved nothing of it: that loses nothing (O-5 in the VPS
		// move test of 2026-12-25). At most failMovesMax times before it
		// runs again; then it waits for its owner.
		for _, id := range s.ids(`SELECT v.id FROM vps v JOIN machines m ON m.id = v.machine_id
WHERE v.state = 'failed' AND v.power = 'on' AND v.copy_seq > 0 AND v.move_to = '' AND m.status = 'online'
  AND v.failing_since > 0 AND v.failing_since < ? AND v.written_gen < v.generation AND v.fail_moves < ?`,
			now-failMoveAfter.Milliseconds(), failMovesMax) {
			if _, err := s.relocate(id, "", failedMove); err != nil && !errors.Is(err, errNoRoom) {
				log.Printf("vps: moving %s off the machine that can't start it: %v", id, err)
			}
		}
		for _, id := range s.ids(`SELECT v.id FROM vps v JOIN machines m ON m.id = v.machine_id
WHERE v.state IN ('creating','running','stopped','failed') AND v.power = 'on' AND v.copy_seq > 0 AND v.move_after_min > 0
  AND m.status <> 'online' AND m.last_seen + v.move_after_min * 60000 < ?`, now) {
			_, err := s.moveVPS(id, "")
			switch {
			case errors.Is(err, errNoRoom):
				s.holdVPS(id, now)
			case err != nil:
				log.Printf("vps: moving %s: %v", id, err)
			}
		}
	}
	for _, id := range s.ids(`SELECT id FROM vps WHERE state = 'waiting' AND power = 'on' ORDER BY created_at`) {
		if machine, ok := s.placeOneVPS(id); ok {
			s.waits.wake(machine)
		}
	}
	// A VPS whose machine went quiet can't be reached and isn't billed; its
	// lease opens again when the machine reports it running.
	s.db.Exec(`UPDATE leases l SET end_at = ? FROM vps v LEFT JOIN machines m ON m.id = v.machine_id
WHERE l.instance_id = v.id AND l.end_at = 0 AND (v.state <> 'running' OR m.status IS DISTINCT FROM 'online')`, now)
}

// holdVPS records, once, that a VPS whose machine is offline stays there:
// no other machine has room for it.
func (s *Server) holdVPS(id string, now int64) {
	var machine string
	if s.db.QueryRow(`UPDATE vps v SET move_held = ? FROM machines m WHERE v.id = ? AND v.move_held = 0 AND m.id = v.machine_id RETURNING m.name`,
		now, id).Scan(&machine) != nil {
		return // held already
	}
	s.db.Exec(`INSERT INTO vps_events(vps_id, at, what) VALUES(?,?,?)`, id, now, fmt.Sprintf(
		"%s is offline, and no other machine has room for it: it waits for %s, and continues there from its own disk, losing nothing. It moves if a machine with room comes first",
		machine, machine))
	log.Printf("vps: %s stays on %s, which is offline: no other machine has room", id, machine)
}

// vpsPlace is what placing a VPS needs to know about it.
type vpsPlace struct {
	id, name, orgID string
	cpu, mem, disk  int
	copySeq         int64
	writtenGen      int64 // the placement that sent its newest copy or batch (decision 0023)
}

// vpsTarget is a machine a VPS can go to. holds: it keeps the disk of the
// placement that sent the newest copy, so the VPS continues there from that
// disk instead of restoring, and loses nothing.
type vpsTarget struct {
	machineRow
	holds bool
}

// vpsTargets is where VPS v can go, best first: an online machine in its
// cloud with room for its disk, CPU and memory, other than exclude (the
// machine it leaves). A machine that keeps an older disk of it qualifies
// only if its agent sets such a disk aside (decision 0023); the one that
// keeps its newest disk comes first, then the one most often online (a VPS
// stays where it lands), then the one with the most room.
func vpsTargets(q querier, v vpsPlace, exclude string, now int64) ([]vpsTarget, error) {
	type info struct {
		room     int
		setAside bool
		oldGen   int64 // the generation of the older disk it keeps; -1: none
		net      bool  // its agent can make a VPS's tunnel to a gateway (decision 0044)
	}
	infos := map[string]info{}
	// A VPS on a private network goes, when it can, where its tunnel can be made.
	var onNet bool
	q.QueryRow(`SELECT net_ip <> '' FROM vps WHERE id = ?`, v.id).Scan(&onNet)
	// Room: what its machine says, less the disks of VPSs being made there,
	// and of others a planned move takes there (decision 0054: their new
	// machine may be filling them already, and gives that room back).
	rr, err := q.Query(`SELECT m.id, m.vps_room_mb - COALESCE((SELECT SUM(v.disk_mb) FROM vps v WHERE v.machine_id = m.id AND v.state = 'creating'), 0)
    - COALESCE((SELECT SUM(w.disk_mb) FROM vps w WHERE w.move_to = m.id AND w.id <> ? AND w.state IN ('running','stopped')), 0),
  m.vps_set_aside, COALESCE((SELECT l.generation FROM vps_leftovers l WHERE l.vps_id = ? AND l.machine_id = m.id), -1),
  (',' || m.vps_can || ',') LIKE '%,net,%'
FROM machines m WHERE m.status = 'online' AND m.vps_store AND m.id <> ?`, v.id, v.id, exclude)
	if err != nil {
		return nil, err
	}
	for rr.Next() {
		var id string
		var in info
		if err := rr.Scan(&id, &in.room, &in.setAside, &in.oldGen, &in.net); err != nil {
			rr.Close()
			return nil, err
		}
		infos[id] = in
	}
	rr.Close()
	rows, err := q.Query(machineQuery + ` AND m.status = 'online' AND m.role = '' ORDER BY m.created_at`)
	if err != nil {
		return nil, err
	}
	var fit []vpsTarget
	for _, m := range scanMachines(rows) {
		in, ok := infos[m.ID]
		// A VPS's disk is an x86 system: an ARM machine (a Mac's VM) can't boot it.
		if !ok || m.orgID != v.orgID || m.FreeCPUMilli < v.cpu || m.FreeMemMB < v.mem || m.RuntimeError != "" || !m.x86() {
			continue
		}
		if in.oldGen >= 0 && !in.setAside {
			continue // an older agent would take that disk for the VPS's own
		}
		holds := in.oldGen >= 0 && v.copySeq > 0 && in.oldGen == v.writtenGen
		// A machine that keeps the newest disk needs no room for another;
		// what that disk may still grow into it counted already.
		if (holds && in.room < 0) || (!holds && in.room < v.disk) {
			continue
		}
		fit = append(fit, vpsTarget{m, holds})
	}
	sort.SliceStable(fit, func(i, j int) bool {
		if fit[i].holds != fit[j].holds {
			return fit[i].holds
		}
		if ni, nj := infos[fit[i].ID].net, infos[fit[j].ID].net; onNet && ni != nj {
			return ni
		}
		ri, rj := fit[i].reliability(now), fit[j].reliability(now)
		if ri != rj {
			return ri > rj
		}
		return unitsOf(fit[i].FreeCPUMilli, fit[i].FreeMemMB) > unitsOf(fit[j].FreeCPUMilli, fit[j].FreeMemMB)
	})
	return fit, nil
}

// placedText is what a VPS's page says when it is placed on target.
func placedText(t vpsTarget, copySeq int64) string {
	switch {
	case t.holds:
		return ": it continues there from its own disk, which holds everything it saved"
	case copySeq > 0:
		return ": it restarts there from its newest copy"
	}
	return ""
}

func (s *Server) placeOneVPS(id string) (string, bool) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", false
	}
	defer tx.Rollback()
	v := vpsPlace{id: id}
	if err := tx.QueryRow(`SELECT name, COALESCE(org_id, ''), cpu_milli, mem_mb, disk_mb, copy_seq, written_gen FROM vps WHERE id = ? AND state = 'waiting' FOR UPDATE`, id).
		Scan(&v.name, &v.orgID, &v.cpu, &v.mem, &v.disk, &v.copySeq, &v.writtenGen); err != nil {
		return "", false
	}
	now := nowMS()
	fit, err := vpsTargets(tx, v, "", now)
	if err != nil || len(fit) == 0 {
		return "", false
	}
	m := fit[0]
	tx.Exec(`SELECT 1 FROM machines WHERE id = ? FOR UPDATE`, m.ID)
	if _, err := tx.Exec(`UPDATE vps SET machine_id = ?, generation = generation + 1, state = 'creating', error = '', move_held = 0, adopting = ?, updated_at = ? WHERE id = ?`,
		m.ID, m.holds, now, id); err != nil {
		return "", false
	}
	// An older disk it keeps is no longer a leftover there: its agent
	// continues from it (the newest), or sets it aside.
	tx.Exec(`DELETE FROM vps_leftovers WHERE vps_id = ? AND machine_id = ?`, id, m.ID)
	vpsEvent(tx, id, "placed on "+m.Name+placedText(m, v.copySeq), now)
	if bumpVersion(tx, m.ID) != nil || tx.Commit() != nil {
		return "", false
	}
	log.Printf("vps: %s placed on %s", v.name, m.ID)
	return m.ID, true
}

// vpsMachineGone: the machine left the platform for good (removed, or joined
// again as a new machine). A VPS with a copy restarts elsewhere from it (or,
// switched off, waits there until it is started); one without is lost, its
// disk gone with the machine.
func vpsMachineGone(tx *sql.Tx, machineID string, now int64) error {
	rows, err := tx.Query(`SELECT id, state, power, copy_seq FROM vps WHERE machine_id = ? AND state NOT IN ('deleted','lost','waiting')`, machineID)
	if err != nil {
		return err
	}
	type gone struct {
		id, state, power string
		copySeq          int64
	}
	var gs []gone
	for rows.Next() {
		var g gone
		rows.Scan(&g.id, &g.state, &g.power, &g.copySeq)
		gs = append(gs, g)
	}
	rows.Close()
	for _, g := range gs {
		switch {
		case g.state == vpsDeleting:
			tx.Exec(`UPDATE vps SET state = 'deleted', deleted_at = ?, updated_at = ? WHERE id = ?`, now, now, g.id)
			vpsEvent(tx, g.id, "deleted (its machine left the platform)", now)
		case g.copySeq > 0:
			next := vpsWaiting
			if g.power != proto.VPSOn {
				next = vpsStopped
			}
			tx.Exec(`UPDATE vps SET machine_id = '', state = ?, error = '', move_held = 0, updated_at = ? WHERE id = ?`, next, now, g.id)
			vpsEvent(tx, g.id, "its machine left the platform: it restarts on another machine from its newest copy", now)
		default:
			tx.Exec(`UPDATE vps SET state = 'lost', error = 'its machine left the platform, and its disk with it', updated_at = ? WHERE id = ?`, now, g.id)
			vpsEvent(tx, g.id, "lost: its machine left the platform", now)
		}
		tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, g.id)
	}
	return nil
}

// --- the agent's side

// desiredVPS is what machineID keeps (with its owner's SSH keys) and what it
// must remove for good.
func (s *Server) desiredVPS(machineID string) ([]proto.VPSSpec, []string, error) {
	rows, err := s.db.Query(`SELECT v.id, v.name, v.image, v.tier, v.cpu_milli, v.mem_mb, v.disk_mb, v.power, v.restart_seq, v.generation, v.state,
  v.created_by, v.copy_seq, v.copy_key, v.log_seq, v.lag_budget, v.written_gen, v.move_to <> '', v.startup, v.systemd_seq,
  v.rescue, v.setup, v.size, v.move_asked_at,
  CASE WHEN EXISTS (SELECT 1 FROM vps_snapshots s WHERE s.vps_id = v.id AND s.state = 'pending') THEN v.copy_now ELSE 0 END, v.move_at,
  v.move_precopy
FROM vps v WHERE v.machine_id = ? AND v.state NOT IN ('deleted','lost','waiting') ORDER BY v.created_at`, machineID)
	if err != nil {
		return nil, nil, err
	}
	var keep []proto.VPSSpec
	var remove []string
	owners, keys := map[string]string{}, map[string]string{}
	metas := map[string]vpsMetadata{}
	for rows.Next() {
		var sp proto.VPSSpec
		var state, owner, key, size string
		var moveAsked, moveAt int64
		var moving, precopy bool
		if err := rows.Scan(&sp.ID, &sp.Name, &sp.Image, &sp.Tier, &sp.CPUMilli, &sp.MemMB, &sp.DiskMB, &sp.Power, &sp.Restart, &sp.Generation, &state,
			&owner, &sp.CopySeq, &key, &sp.LogSeq, &sp.LagBudget, &sp.AdoptGen, &moving, &sp.Startup, &sp.Systemd,
			&sp.Rescue, &sp.Setup, &size, &moveAsked, &sp.CopyNow, &moveAt, &precopy); err != nil {
			rows.Close()
			return nil, nil, err
		}
		// A planned move drains it once its warning time is up (decision 0041),
		// and once its new machine has copied it first (decision 0054);
		// meanwhile its programs read when it will in its metadata.
		sp.Drain = moving && moveAt == 0 && !precopy
		meta := vpsMetadata{ID: sp.ID, Name: sp.Name, Image: sp.Image, Size: size, CPUMilli: sp.CPUMilli, MemMB: sp.MemMB,
			DiskMB: sp.DiskMB, Generation: sp.Generation, Links: []metaLink{}}
		if moving {
			at := moveAsked
			if moveAt > 0 {
				at = moveAt
			}
			meta.Maintenance = &metaMaintenance{Kind: "planned_move", At: time.UnixMilli(at).UTC().Format(time.RFC3339)}
		}
		metas[sp.ID] = meta
		if sp.CopySeq == 0 {
			sp.AdoptGen = 0 // nothing is copied: there is no newer disk than its own
		}
		if state == vpsDeleting {
			remove = append(remove, sp.ID)
			continue
		}
		owners[sp.ID], keys[sp.ID] = owner, key
		keep = append(keep, sp)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	links := s.machineLinks(machineID)
	nets := s.machineNets(machineID) // decision 0044 (vpsnet.go)
	for i := range keep {
		keep[i].Keys = s.sshKeysOf(owners[keep[i].ID])
		if s.copies != nil {
			if k := s.copyKeyOf(keep[i].ID, keys[keep[i].ID]); k != "" {
				keep[i].CopyKey, keep[i].CopyEvery = k, int(s.cfg.CopyEvery/time.Second)
			}
		}
		meta := metas[keep[i].ID]
		if l := links[keep[i].ID]; l != nil {
			meta.Links = l
		}
		if n, ok := nets[keep[i].ID]; ok {
			keep[i].Net, meta.Network = n.spec, n.meta
		}
		keep[i].Metadata, _ = json.Marshal(meta)
	}
	// Old disks of VPSs that moved away: removed once their time is up, or at
	// once when the VPS was deleted. Never while one may be the newest disk
	// (decision 0023: no newer placement has sent a copy), and never on the
	// machine the VPS runs on now.
	remove = append(remove, s.ids(`SELECT l.vps_id FROM vps_leftovers l JOIN vps v ON v.id = l.vps_id
WHERE l.machine_id = ? AND (v.state = 'deleted'
  OR (v.machine_id <> l.machine_id AND l.remove_after > 0 AND l.remove_after < ? AND v.written_gen > l.generation))`, machineID, nowMS())...)
	return keep, remove, nil
}

// sshKeysOf is a person's public keys, as authorized_keys lines.
func (s *Server) sshKeysOf(userID string) []string {
	rows, err := s.db.Query(`SELECT public_key FROM ssh_keys WHERE user_id = ? ORDER BY created_at`, userID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		rows.Scan(&k)
		out = append(out, k)
	}
	return out
}

// applyVPS records what the agent says about its VPSs, inside the sync's
// transaction. A report about another machine's VPS, or an older placement, is
// ignored. It says whether the machine's desired state changed, and the
// gateways whose peers did (to wake once it commits).
func applyVPS(tx *sql.Tx, machineID string, reps []proto.VPSReport, now int64) (changed bool, gateways []string) {
	for _, rep := range reps {
		// An old disk left here when its VPS moved away, now removed.
		if rep.State == proto.VPSRemoved {
			if res, err := tx.Exec(`DELETE FROM vps_leftovers WHERE vps_id = ? AND machine_id = ?`, rep.ID, machineID); err == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					changed = true
					continue
				}
			}
		}
		var state, hostKey, boot, failedUnits, bootNote, doing, listening, setupState string
		var started, generation int64
		var setupExit int
		err := tx.QueryRow(`SELECT state, host_key, started_at, generation, boot, failed_units, boot_note, doing, listening, setup_state, setup_exit
FROM vps WHERE id = ? AND machine_id = ? FOR UPDATE`,
			rep.ID, machineID).Scan(&state, &hostKey, &started, &generation, &boot, &failedUnits, &bootNote, &doing, &listening, &setupState, &setupExit)
		if err != nil || state == vpsDeleted || state == vpsLost || state == vpsWaiting {
			continue
		}
		// A report about an older placement says nothing about this one. A
		// removal is the exception: the agent no longer has the container that
		// carried the generation, and a deleted VPS is gone wherever it was.
		if rep.Generation != generation && !(state == vpsDeleting && rep.State == proto.VPSRemoved) {
			continue
		}
		tx.Exec(`UPDATE vps SET seen_at = ?, disk_mode = ?, lag_ms = ?, backlog_bytes = ?, upload_bps = ?, throttled = ?, failing_since = ? WHERE id = ?`,
			now, rep.DiskMode, rep.LagMS, rep.BacklogBytes, rep.UploadBps, rep.Throttled, max(rep.FailingSince, 0), rep.ID)
		if rep.Drained && rep.DrainedSeq > 0 { // a planned move's last copy (vpsmove.go)
			tx.Exec(`UPDATE vps SET drained_seq = ?, drained_gen = ? WHERE id = ? AND move_to <> ''`, rep.DrainedSeq, generation, rep.ID)
		}
		if rep.HostKey != "" && rep.HostKey != hostKey {
			tx.Exec(`UPDATE vps SET host_key = ? WHERE id = ?`, rep.HostKey, rep.ID)
		}
		applyBoot(tx, rep, boot, failedUnits, bootNote, now)
		applySetup(tx, rep, setupState, setupExit, now)
		if gw := applyNet(tx, rep, generation, now); gw != "" { // decision 0044 (gateways.go)
			gateways = append(gateways, gw)
		}
		if rep.Doing != doing {
			tx.Exec(`UPDATE vps SET doing = ? WHERE id = ?`, rep.Doing, rep.ID)
		}
		if l := listenJSON(rep.Listening); l != listening {
			tx.Exec(`UPDATE vps SET listening = ? WHERE id = ?`, l, rep.ID)
		}
		if state == vpsDeleting {
			if rep.State == proto.VPSRemoved {
				tx.Exec(`UPDATE vps SET state = 'deleted', deleted_at = ?, updated_at = ? WHERE id = ?`, now, now, rep.ID)
				tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, rep.ID)
				vpsEvent(tx, rep.ID, "deleted: its disk is gone", now)
				changed = true // vps_remove no longer lists it
			}
			continue
		}
		next := state
		switch rep.State {
		case proto.VPSCreating:
			next = vpsCreating
		case proto.VPSRunning:
			next = vpsRunning
		case proto.VPSStopped:
			next = vpsStopped
		case proto.VPSFailed:
			next = vpsFailed
		}
		if next != state {
			tx.Exec(`UPDATE vps SET state = ?, error = ?, updated_at = ? WHERE id = ?`, next, rep.Error, now, rep.ID)
			what := next
			if rep.Error != "" {
				what += ": " + rep.Error
			}
			vpsEvent(tx, rep.ID, what, now)
		}
		if next == vpsRunning {
			if started == 0 {
				tx.Exec(`UPDATE vps SET started_at = ? WHERE id = ?`, now, rep.ID)
			}
			if state != vpsRunning {
				tx.Exec(`UPDATE vps SET fail_moves = 0 WHERE id = ? AND fail_moves <> 0`, rep.ID) // it runs: moves for failing start over (O-5)
			}
			openVPSLease(tx, rep.ID, now)
		} else {
			tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, rep.ID)
		}
	}
	return changed, gateways
}

// applyBoot records how a VPS boots, as its machine says (decision 0035), and
// tells its page what changed: systemd turned on, services that failed, why
// it boots basic. Boot is only known while it has a container; the note at
// any time.
func applyBoot(tx *sql.Tx, rep proto.VPSReport, boot, failedUnits, bootNote string, now int64) {
	failed := strings.Join(rep.FailedUnits, ",")
	if rep.Boot != "" && (rep.Boot != boot || failed != failedUnits) {
		tx.Exec(`UPDATE vps SET boot = ?, failed_units = ? WHERE id = ?`, rep.Boot, failed, rep.ID)
		if rep.Boot == proto.BootSystemd && boot == proto.BootBasic {
			vpsEvent(tx, rep.ID, "it starts with systemd now: the services enabled in it start by themselves at every boot", now)
		}
		if failed != "" && failed != failedUnits {
			vpsEvent(tx, rep.ID, "after it started, these services failed: "+strings.Join(rep.FailedUnits, ", ")+
				" (systemctl status NAME says why)", now)
		}
	}
	if rep.Note != bootNote {
		tx.Exec(`UPDATE vps SET boot_note = ? WHERE id = ?`, rep.Note, rep.ID)
		if rep.Note != "" {
			vpsEvent(tx, rep.ID, rep.Note, now)
		}
	}
}

// applySetup records how a VPS's setup script went, as its machine says
// (decision 0037), and notes in its activity when it finished. A machine
// that doesn't say (it hasn't looked yet, or predates setup scripts)
// changes nothing; removing the script clears it (setSetup).
func applySetup(tx *sql.Tx, rep proto.VPSReport, state string, exit int, now int64) {
	if rep.Setup == "" || (rep.Setup == state && rep.SetupExit == exit) {
		return
	}
	tx.Exec(`UPDATE vps SET setup_state = ?, setup_exit = ? WHERE id = ?`, rep.Setup, rep.SetupExit, rep.ID)
	switch rep.Setup {
	case proto.SetupDone:
		vpsEvent(tx, rep.ID, "its setup script finished", now)
	case proto.SetupFailed:
		vpsEvent(tx, rep.ID, fmt.Sprintf("its setup script failed (exit code %d): what it printed is in /var/log/meshly-setup.log", rep.SetupExit), now)
	}
}

// listenJSON is the ports a VPS's programs listen on, as kept: "" for none.
func listenJSON(ps []proto.ListenPort) string {
	if len(ps) == 0 {
		return ""
	}
	b, _ := json.Marshal(ps)
	return string(b)
}

// openVPSLease starts billing a running VPS, as a primary copy is billed.
func openVPSLease(tx *sql.Tx, id string, now int64) {
	tx.Exec(`INSERT INTO leases(id, instance_id, workload_id, machine_id, consumer_id, provider_id, org_id, units, role, start_at, billed_until)
SELECT ?, v.id, v.id, v.machine_id, v.created_by, m.owner_id, v.org_id, v.units, 'vps', ?, ?
FROM vps v JOIN machines m ON m.id = v.machine_id
WHERE v.id = ? AND NOT EXISTS (SELECT 1 FROM leases l WHERE l.instance_id = v.id AND l.end_at = 0)`, newID("l"), now, now, id)
}

// --- views

type vpsRow struct {
	id, name, image, tier, size, power, state, errText, machineID, machineName, machineStatus, hostKey string
	createdBy, ownerEmail, orgID, orgName                                                              string
	cpu, mem, units, diskMB, moveAfterMin                                                              int
	generation, restart, seen, started, created, updated                                               int64
	copySeq, copiedAt, copyBytes, machineSeen                                                          int64
	// the write log (decision 0022)
	diskMode                          string
	lagBudget                         int
	loggedAt, lagMS, backlog, uploadB int64
	throttled                         bool
	// decision 0023
	writtenGen, moveHeld int64
	adopting             bool
	// a planned move (decision 0024)
	moveToName string
	moveAsked  int64
	moveAt     int64 // it starts then (decision 0041); 0: at once
	// how it boots (decision 0035)
	startup, boot, failedUnits, bootNote, doing string
	listening                                   string // decision 0036 (JSON)
	systemdSeq                                  int64
	machineSystemd                              bool
	// inside it (decision 0037)
	rescue                        bool
	setup, setupState, machineCan string
	setupExit                     int
	dailySnapshots                bool // decision 0039
	// its addresses (decision 0044): netIP is kept for life, whether or not
	// its network is on; publicIP is its own, if it has one
	netMode, netIP, publicIP string
	protected, firewallOn    bool // decision 0045
	// a planned move that copies first (decision 0054)
	movePrecopy  bool
	moveReadySeq int64
	moveDoing    string
}

// machineCan says whether the agent of v's machine can do what (proto.VPSCan*).
func (v vpsRow) can(what string) bool {
	return slices.Contains(strings.Split(v.machineCan, ","), what)
}

const vpsCols = `v.id, v.name, v.image, v.tier, v.size, v.power, v.state, v.error, v.machine_id, COALESCE(m.name, ''), COALESCE(m.status, ''),
  v.host_key, v.created_by, COALESCE(u.email, ''), COALESCE(v.org_id, ''), COALESCE(o.name, ''), v.cpu_milli, v.mem_mb, v.units,
  v.disk_mb, v.move_after_min, v.generation, v.restart_seq, v.seen_at, v.started_at, v.created_at, v.updated_at,
  v.copy_seq, v.copied_at, v.copy_bytes, COALESCE(m.last_seen, 0),
  v.disk_mode, v.lag_budget, v.logged_at, v.lag_ms, v.backlog_bytes, v.upload_bps, v.throttled,
  v.written_gen, v.move_held, v.adopting, COALESCE((SELECT t.name FROM machines t WHERE t.id = v.move_to), ''), v.move_asked_at,
  v.startup, v.boot, v.failed_units, v.boot_note, v.doing, v.systemd_seq, COALESCE(m.vps_systemd, FALSE), v.listening,
  v.rescue, v.setup, v.setup_state, COALESCE(m.vps_can, ''), v.setup_exit, v.daily_snapshots, v.move_at,
  v.net_mode, v.net_ip, COALESCE((SELECT i.ip FROM gateway_ips i WHERE i.vps_id = v.id LIMIT 1), ''), v.protected, v.firewall_on,
  v.move_precopy, v.move_ready_seq, v.move_doing`

const vpsFrom = ` FROM vps v LEFT JOIN machines m ON m.id = v.machine_id LEFT JOIN users u ON u.id = v.created_by LEFT JOIN orgs o ON o.id = v.org_id`

func scanVPS(sc interface{ Scan(...any) error }) (vpsRow, error) {
	var v vpsRow
	err := sc.Scan(&v.id, &v.name, &v.image, &v.tier, &v.size, &v.power, &v.state, &v.errText, &v.machineID, &v.machineName, &v.machineStatus,
		&v.hostKey, &v.createdBy, &v.ownerEmail, &v.orgID, &v.orgName, &v.cpu, &v.mem, &v.units,
		&v.diskMB, &v.moveAfterMin, &v.generation, &v.restart, &v.seen, &v.started, &v.created, &v.updated,
		&v.copySeq, &v.copiedAt, &v.copyBytes, &v.machineSeen,
		&v.diskMode, &v.lagBudget, &v.loggedAt, &v.lagMS, &v.backlog, &v.uploadB, &v.throttled,
		&v.writtenGen, &v.moveHeld, &v.adopting, &v.moveToName, &v.moveAsked,
		&v.startup, &v.boot, &v.failedUnits, &v.bootNote, &v.doing, &v.systemdSeq, &v.machineSystemd, &v.listening,
		&v.rescue, &v.setup, &v.setupState, &v.machineCan, &v.setupExit, &v.dailySnapshots, &v.moveAt,
		&v.netMode, &v.netIP, &v.publicIP, &v.protected, &v.firewallOn,
		&v.movePrecopy, &v.moveReadySeq, &v.moveDoing)
	return v, err
}

// status is what the page shows: its state, or host_offline while its machine
// can't be reached (it waits there; nothing moves).
func (v vpsRow) status() string {
	switch v.state {
	case vpsCreating, vpsRunning, vpsStopped, vpsFailed:
		if v.machineStatus != "online" {
			return "host_offline"
		}
	}
	return v.state
}

// reachable: a terminal or SSH session can be opened.
func (v vpsRow) reachable() bool {
	return v.state == vpsRunning && v.machineStatus == "online" && v.power == proto.VPSOn
}

type vpsView struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Image         string         `json:"image"`
	ImageLabel    string         `json:"image_label"`
	Tier          string         `json:"tier"`
	Size          string         `json:"size"`
	CPUMilli      int            `json:"cpu_milli"`
	MemMB         int            `json:"mem_mb"`
	Units         int            `json:"units"`
	Power         string         `json:"power"`
	State         string         `json:"state"`
	Status        string         `json:"status"`
	Error         string         `json:"error,omitempty"`
	Machine       string         `json:"machine,omitempty"`
	MachineStatus string         `json:"machine_status,omitempty"`
	Owner         string         `json:"owner,omitempty"`
	OrgName       string         `json:"org_name,omitempty"`
	Community     bool           `json:"community"`
	Created       int64          `json:"created"`
	Started       int64          `json:"started,omitempty"`
	Updated       int64          `json:"updated"`
	Seen          int64          `json:"seen,omitempty"`
	Credits       float64        `json:"credits"`
	Reachable     bool           `json:"reachable"`
	HostKey       string         `json:"host_key,omitempty"`
	DiskMB        int            `json:"disk_mb"`
	PrivateIP     string         `json:"private_ip,omitempty"` // on its private network, while that is on (decision 0044)
	PublicIP      string         `json:"public_ip,omitempty"`  // its own public address
	Protected     bool           `json:"delete_protection"`    // it can't be deleted until this is off
	FirewallOn    bool           `json:"firewall_on"`          // its public address lets in only what its rules allow (decision 0045)
	Copies        copiesInfo     `json:"copies"`
	Boot          bootInfo       `json:"boot"`
	Ports         *portsInfo     `json:"ports,omitempty"`     // its page only (links.go)
	Snapshots     *snapshotsInfo `json:"snapshots,omitempty"` // its page only (vpssnapshots.go)
	Network       *netInfo       `json:"network,omitempty"`   // its page only (vpsnet.go, decision 0044)
	Firewall      *firewallInfo  `json:"firewall,omitempty"`  // its page only (vpsfirewall.go, decision 0045)
	SSH           *sshInfo       `json:"ssh,omitempty"`
	Events        []vpsEntry     `json:"events,omitempty"`
}

// bootInfo is how a VPS boots (decision 0035). Mode is systemd or basic, as
// its machine last said ("" before it first ran); Startup the command its
// owner wants kept running (its page only); FailedUnits systemd's services
// that failed since it last started; Note why it boots basic when it could
// have systemd; MachineSystemd that its machine can start it with systemd.
type bootInfo struct {
	Mode           string   `json:"mode,omitempty"`
	Startup        string   `json:"startup,omitempty"`
	FailedUnits    []string `json:"failed_units,omitempty"`
	Note           string   `json:"note,omitempty"`
	MachineSystemd bool     `json:"machine_systemd"`
	Installing     bool     `json:"installing,omitempty"` // its machine is installing systemd into its disk
	// Decision 0037: Rescue says its owner asked for rescue mode (Mode says
	// rescue once it runs that way); Setup is its setup script (its page
	// only), SetupState and SetupExit how it went; MachineCan what its
	// machine's agent can do (proto.VPSCan*).
	Rescue     bool     `json:"rescue,omitempty"`
	Setup      string   `json:"setup,omitempty"`
	SetupState string   `json:"setup_state,omitempty"`
	SetupExit  int      `json:"setup_exit,omitempty"`
	MachineCan []string `json:"machine_can,omitempty"`
}

// copiesInfo is what the page says about a VPS's copies.
type copiesInfo struct {
	On           bool  `json:"on"`                  // this platform keeps copies
	EverySeconds int   `json:"every_s,omitempty"`   // how often its machine sends them
	Seq          int64 `json:"seq,omitempty"`       // how many it has made
	CopiedAt     int64 `json:"copied_at,omitempty"` // when the newest was last known to match its disk
	Bytes        int64 `json:"bytes,omitempty"`     // kept, sealed
	MoveAfterMin int   `json:"move_after_min"`      // how long its machine may be offline before it moves (0 = it waits)
	MoveAt       int64 `json:"move_at,omitempty"`   // its machine is offline: when it moves, unless the machine is back
	// The write log (decision 0022): Live says every write goes to the hub
	// within seconds (Mode "log"); "photos" that only copies do. LoggedAt is
	// when the hub last got a batch; LagMS how long the oldest saved write it
	// doesn't have has waited; BacklogBytes what waits; UploadBps how fast it
	// goes; Throttled that writes are slowed to keep within LagBudget seconds
	// (0: never slowed).
	Mode         string `json:"mode,omitempty"`
	Live         bool   `json:"live,omitempty"`
	LoggedAt     int64  `json:"logged_at,omitempty"`
	LagMS        int64  `json:"lag_ms,omitempty"`
	BacklogBytes int64  `json:"backlog_bytes,omitempty"`
	UploadBps    int64  `json:"upload_bps,omitempty"`
	Throttled    bool   `json:"throttled,omitempty"`
	LagBudget    int    `json:"lag_budget"`
	// What the page tells its owner while it waits or moves (decision
	// 0023). SavedAt: when the platform last had all it saved (a copy or a
	// batch). Held: its machine is offline long enough for it to move, but
	// no other machine has room, so it waits there. MoveTo: the machine it
	// would restart on now (its page only). NewestOn: the machine that keeps
	// its newest disk while it waits for a machine (a leftover), and that
	// machine's status. Continues: it is being placed on a machine that
	// keeps its newest disk, and continues from it.
	SavedAt        int64  `json:"saved_at,omitempty"`
	Held           bool   `json:"held,omitempty"`
	MoveTo         string `json:"move_to,omitempty"`
	NewestOn       string `json:"newest_on,omitempty"`
	NewestOnStatus string `json:"newest_on_status,omitempty"`
	Continues      bool   `json:"continues,omitempty"`
	// A planned move (decision 0024): MovingTo is the machine it is moving
	// to, asked at MovingSince. MoveOptions (its page only, its machine
	// online) are where it could move now, best first; MachineOnlinePct how
	// much of its life its machine has been online.
	MovingTo         string       `json:"moving_to,omitempty"`
	MovingSince      int64        `json:"moving_since,omitempty"`
	MoveStartsAt     int64        `json:"move_starts_at,omitempty"` // a move that waits for its warning time (decision 0041)
	MoveOptions      []moveOption `json:"move_options,omitempty"`
	MachineOnlinePct int          `json:"machine_online_pct,omitempty"`
	// A planned move that copies first (decision 0054): MoveCopying while its
	// new machine fetches it ahead and it runs on; MoveCopied the copy that
	// machine holds in full; MoveProgress how far it is with the next.
	MoveCopying  bool   `json:"move_copying,omitempty"`
	MoveCopied   int64  `json:"move_copied,omitempty"`
	MoveProgress string `json:"move_progress,omitempty"`
	// Restoring: how far its machine is with restoring its disk from its
	// copy, as "420 of 940 MB (45%)" (while it is being made).
	Restoring string `json:"restoring,omitempty"`
}

type sshInfo struct {
	Command   string `json:"command"`    // meshly ssh NAME
	Config    string `json:"config"`     // a ~/.ssh/config block for plain ssh
	KnownHost string `json:"known_host"` // its host key, as a known_hosts line
	Keys      int    `json:"keys"`       // how many keys the owner has
	// AuthorizedKeys are the owner's public keys as authorized_keys lines,
	// for an SSH server of its own on its public address (decision 0045).
	AuthorizedKeys string `json:"authorized_keys,omitempty"`
}

type vpsEntry struct {
	At   int64  `json:"at"`
	What string `json:"what"`
}

func vpsHostAlias(name string) string { return name + ".meshly" }

// vpsMoveTarget is the machine a VPS would restart on if it moved now, or
// "" when no other machine has room.
func (s *Server) vpsMoveTarget(v vpsRow) string {
	fit, err := vpsTargets(s.db, vpsPlace{id: v.id, name: v.name, orgID: v.orgID, cpu: v.cpu, mem: v.mem, disk: v.diskMB,
		copySeq: v.copySeq, writtenGen: v.writtenGen}, v.machineID, nowMS())
	if err != nil || len(fit) == 0 {
		return ""
	}
	return fit[0].Name
}

func (s *Server) vpsView(v vpsRow, details bool) vpsView {
	out := vpsView{ID: v.id, Name: v.name, Image: v.image, ImageLabel: vpsImageLabel(v.image), Tier: v.tier, Size: v.size, CPUMilli: v.cpu, MemMB: v.mem,
		Units: v.units, Power: v.power, State: v.state, Status: v.status(), Error: v.errText, Machine: v.machineName,
		MachineStatus: v.machineStatus, Owner: v.ownerEmail, OrgName: v.orgName, Community: v.orgID == "", Created: v.created,
		Started: v.started, Updated: v.updated, Seen: v.seen, Reachable: v.reachable(), HostKey: v.hostKey, DiskMB: v.diskMB,
		Copies: copiesInfo{On: s.copies != nil, Seq: v.copySeq, CopiedAt: v.copiedAt, Bytes: v.copyBytes, MoveAfterMin: v.moveAfterMin}}
	if out.Copies.On {
		out.Copies.EverySeconds = int(s.cfg.CopyEvery / time.Second)
		c := &out.Copies
		c.Mode, c.LoggedAt, c.LagMS, c.BacklogBytes, c.UploadBps, c.Throttled, c.LagBudget =
			v.diskMode, v.loggedAt, v.lagMS, v.backlog, v.uploadB, v.throttled, v.lagBudget
		// The lag is as its machine last said, at a sync (every 10 s or so).
		// While the hub is behind, the oldest write it lacks waits on until a
		// batch lands: the lag now is at most that plus the time since, which
		// the page shows, so it never says less than could be lost (O-6 in the
		// VPS move test of 2026-12-25).
		if v.lagMS >= lagGrowsMS && v.seen > 0 && v.machineStatus == "online" {
			c.LagMS += max(0, nowMS()-v.seen)
		}
		c.Live = v.diskMode == proto.DiskLog && v.status() == vpsRunning
		if v.status() == "host_offline" && v.copySeq > 0 && v.moveAfterMin > 0 && v.power == proto.VPSOn && v.machineSeen > 0 {
			out.Copies.MoveAt = v.machineSeen + int64(v.moveAfterMin)*time.Minute.Milliseconds()
		}
		c.SavedAt, c.Held, c.Continues = max(v.copiedAt, v.loggedAt), v.moveHeld > 0, v.state == vpsCreating && v.adopting
		c.MovingTo, c.MovingSince = v.moveToName, v.moveAsked
		if c.MovingTo == "" {
			c.MovingSince = 0
		} else if v.moveAt > 0 {
			c.MoveStartsAt = v.moveAt
		}
		// Copying first (decision 0054): how far its new machine is.
		if c.MovingTo != "" && v.movePrecopy {
			c.MoveCopying, c.MoveCopied, c.MoveProgress = true, v.moveReadySeq, v.moveDoing
		}
		// Being restored on its machine (restore.go): how far.
		if v.state == vpsCreating && strings.HasPrefix(v.doing, proto.DoingRestore) {
			c.Restoring = strings.TrimPrefix(strings.TrimPrefix(v.doing, proto.DoingRestore), ": ")
		}
		if details && v.copySeq > 0 && v.machineStatus == "online" && c.MovingTo == "" && (v.state == vpsRunning || v.state == vpsStopped) {
			c.MoveOptions, c.MachineOnlinePct = s.moveOptions(v), s.machineOnlinePct(v.machineID)
		}
		if details && v.copySeq > 0 {
			if v.status() == "host_offline" && v.power == proto.VPSOn {
				c.MoveTo = s.vpsMoveTarget(v)
			}
			if v.state == vpsWaiting {
				s.db.QueryRow(`SELECT m.name, m.status FROM vps_leftovers l JOIN machines m ON m.id = l.machine_id
WHERE l.vps_id = ? AND l.generation = ? AND m.status <> 'removed'`, v.id, v.writtenGen).Scan(&c.NewestOn, &c.NewestOnStatus)
			}
		}
	}
	var mc int64
	s.db.QueryRow(`SELECT COALESCE(SUM(-x.delta_mc), 0) FROM credit_ledger x JOIN leases l ON l.id = x.lease_id
WHERE l.instance_id = ? AND x.delta_mc < 0`, v.id).Scan(&mc)
	out.Credits = float64(mc) / 1000
	if s.netModeOf(v.netMode, v.orgID, v.publicIP != "") != "" {
		out.PrivateIP = v.netIP
	}
	out.PublicIP, out.Protected, out.FirewallOn = v.publicIP, v.protected, v.firewallOn
	out.Boot = bootInfo{Mode: v.boot, Note: v.bootNote, MachineSystemd: v.machineSystemd,
		Installing: v.doing == proto.DoingSystemd && v.state == vpsCreating,
		Rescue:     v.rescue, SetupState: v.setupState, SetupExit: v.setupExit}
	if v.failedUnits != "" {
		out.Boot.FailedUnits = strings.Split(v.failedUnits, ",")
	}
	if v.machineCan != "" {
		out.Boot.MachineCan = strings.Split(v.machineCan, ",")
	}
	if !details {
		return out
	}
	out.Boot.Startup, out.Boot.Setup = v.startup, v.setup
	ports := s.portsOf(v)
	out.Ports = &ports
	snaps := s.snapshotsOf(v)
	out.Snapshots = &snaps
	out.Network = s.netOf(v)
	out.Firewall = s.firewallOf(v)
	alias := vpsHostAlias(v.name)
	info := &sshInfo{Command: "meshly ssh " + v.name,
		Config: fmt.Sprintf("Host %s\n  User root\n  HostKeyAlias %s\n  ProxyCommand meshly ssh --stdio %s\n", alias, alias, v.name)}
	if v.hostKey != "" {
		info.KnownHost = alias + " " + v.hostKey
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM ssh_keys WHERE user_id = ?`, v.createdBy).Scan(&info.Keys)
	if keys := s.sshKeysOf(v.createdBy); len(keys) > 0 {
		info.AuthorizedKeys = strings.Join(keys, "\n") + "\n"
	}
	out.SSH = info
	rows, err := s.db.Query(`SELECT at, what FROM vps_events WHERE vps_id = ? ORDER BY at DESC, id DESC LIMIT ?`, v.id, vpsEventsShown)
	if err == nil {
		for rows.Next() {
			var e vpsEntry
			rows.Scan(&e.At, &e.What)
			out.Events = append(out.Events, e)
		}
		rows.Close()
	}
	return out
}

// --- API

// ownVPS loads a VPS its owner, or an admin of its cloud, may see and use.
func (s *Server) ownVPS(name string, u account) (vpsRow, error) {
	v, err := scanVPS(s.db.QueryRow(`SELECT `+vpsCols+vpsFrom+` WHERE v.name = ? AND v.state NOT IN ('deleted')
ORDER BY (v.state = 'lost'), v.created_at DESC LIMIT 1`, name))
	if err != nil || (v.createdBy != u.ID && !u.manages(v.orgID)) {
		return v, errors.New("no such VPS")
	}
	return v, nil
}

// handleListVPS: the person's own VPSs; ?all=1 lets an admin see every one in the scope.
func (s *Server) handleListVPS(w http.ResponseWriter, r *http.Request, u account) {
	where, args := ` AND v.created_by = ?`, []any{u.ID}
	if (u.IsAdmin || u.runsOrg()) && r.URL.Query().Get("all") != "" {
		cond, a := s.scopeOf(r, u).cond("v.org_id")
		where, args = ` AND `+cond, a
	}
	rows, err := s.db.Query(`SELECT `+vpsCols+vpsFrom+` WHERE v.state <> 'deleted'`+where+` ORDER BY v.created_at DESC`, args...)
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
	out := []vpsView{}
	for _, v := range vs {
		out = append(out, s.vpsView(v, false))
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleGetVPS(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSOptions: the systems and sizes a VPS can have.
func (s *Server) handleVPSOptions(w http.ResponseWriter, r *http.Request, u account) {
	writeJSON(w, 200, map[string]any{"images": vpsImages, "sizes": sizesView(), "custom_size": customLimits(), "min_mem_mb": vpsMinMemMB,
		"disk_gb": []int{10, 20, 40}, "copies": s.copies != nil, "copy_every_s": int(s.cfg.CopyEvery / time.Second)})
}

type vpsRequest struct {
	Name     string `json:"name"`
	Image    string `json:"image"` // an id from vpsImages
	Size     string `json:"size"`
	CPUMilli int    `json:"cpu_milli"` // custom size only
	MemMB    int    `json:"mem_mb"`
	DiskGB   int    `json:"disk_gb"` // 10 (default), 20 or 40
	// Setup and Startup (decisions 0035, 0037), optional: a script run once
	// when it first starts, and a command kept running in it.
	Setup   string `json:"setup"`
	Startup string `json:"startup"`
}

func (req *vpsRequest) check() (im vpsImage, cpu, mem, units int, err error) {
	req.Name = strings.TrimSpace(req.Name)
	if req.Size == "" {
		req.Size = "medium"
	}
	if req.Image == "" {
		req.Image = vpsImages[0].ID
	}
	im, ok := vpsImageByID(req.Image)
	var sizeErr error
	cpu, mem, units, sizeErr = vpsSize(req.Size, req.CPUMilli, req.MemMB)
	switch {
	case !appNameRe.MatchString(req.Name):
		err = errors.New("a name is 1 to 30 lowercase letters, digits and dashes, starting with a letter")
	case vpsReservedNames[req.Name]:
		err = errors.New(req.Name + " is a page of the dashboard: pick another name")
	case !ok:
		err = errors.New("pick one of the systems offered")
	case sizeErr != nil:
		err = sizeErr
	case req.DiskGB != 0 && !vpsDiskSizes[req.DiskGB]:
		err = errors.New("a disk is 10, 20 or 40 GB")
	case len(strings.TrimSpace(req.Startup)) > maxStartup:
		err = fmt.Errorf("a startup command is at most %d characters: put a longer one in a script, and start that", maxStartup)
	case strings.ContainsRune(req.Startup, 0):
		err = errors.New("a startup command can't hold a NUL character")
	default:
		err = checkSetup(strings.TrimSpace(req.Setup))
	}
	req.Setup = strings.TrimSpace(strings.ReplaceAll(req.Setup, "\r\n", "\n"))
	req.Startup = strings.TrimSpace(strings.ReplaceAll(req.Startup, "\r\n", "\n"))
	if req.DiskGB == 0 {
		req.DiskGB = 10
	}
	return
}

// vpsSize is the CPU, memory and credits a VPS of a size has: small, medium
// or large, or custom with cpu and mem as asked.
func vpsSize(size string, cpu, mem int) (int, int, int, error) {
	if n, ok := appSizes[size]; ok {
		cpu, mem = n*unitCPU, n*unitMem
	}
	switch {
	case appSizes[size] == 0 && size != "custom":
		return 0, 0, 0, errors.New("size must be small, medium, large or custom")
	case cpu < customMinCPU || cpu > customMaxCPU || mem > customMaxMem:
		return 0, 0, 0, fmt.Errorf("a custom size is %g to %d cores and up to %d GB", float64(customMinCPU)/1000, customMaxCPU/1000, customMaxMem/1024)
	case mem < vpsMinMemMB:
		return 0, 0, 0, fmt.Errorf("a VPS needs at least %d MB of memory: pick medium or larger", vpsMinMemMB)
	}
	return cpu, mem, max(1, (cpu+unitCPU-1)/unitCPU, (mem+unitMem-1)/unitMem), nil
}

// vpsDiskSizes are the disks a VPS can have, in GB. A disk is sparse: it
// takes the room on its machine (and in the copies) of what is on it.
var vpsDiskSizes = map[int]bool{10: true, 20: true, 40: true}

func (s *Server) handleCreateVPS(w http.ResponseWriter, r *http.Request, u account) {
	var req vpsRequest
	if !readJSON(w, r, &req) {
		return
	}
	im, cpu, mem, units, err := req.check()
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if u.OrgID == "" && s.refuseRunway(w, u.ID, int64(units)*ratePrimaryMC, "this VPS can't start") {
		return // in the community cloud its creator pays (billing.go)
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var taken, mine int
	tx.QueryRow(`SELECT COUNT(*) FROM vps WHERE name = ? AND state NOT IN ('deleted','lost')`, req.Name).Scan(&taken)
	tx.QueryRow(`SELECT COUNT(*) FROM vps WHERE created_by = ? AND state NOT IN ('deleted','lost')`, u.ID).Scan(&mine)
	switch {
	case taken > 0:
		fail(w, 409, "a VPS called "+req.Name+" exists: pick another name")
		return
	case mine >= vpsMaxPerUser:
		fail(w, 409, fmt.Sprintf("you have %d VPSs, the most one person may have", mine))
		return
	}
	id, now := newID("v"), nowMS()
	setupState := ""
	if req.Setup != "" {
		setupState = proto.SetupWaiting
	}
	if _, err := tx.Exec(`INSERT INTO vps(id, name, image, tier, size, cpu_milli, mem_mb, units, disk_mb, copy_key, created_by, org_id, created_at, updated_at,
  setup, setup_state, startup)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, req.Name, im.Image, proto.VPSTierContainer, req.Size, cpu, mem, units, req.DiskGB*1024, s.newCopyKey(id),
		u.ID, nullStr(u.OrgID), now, now, req.Setup, setupState, req.Startup); err != nil {
		fail(w, 500, err.Error())
		return
	}
	vpsEvent(tx, id, "created by "+u.Email, now)
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("vps: %s created by %s (%s, %d mCPU, %d MB, org %q)", req.Name, u.Email, im.Image, cpu, mem, u.OrgID)
	s.kickAssigner()
	v, err := s.ownVPS(req.Name, u)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSPower: {"action": "start" | "stop" | "reboot"}.
func (s *Server) handleVPSPower(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Action string `json:"action"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	switch v.state {
	case vpsDeleting, vpsLost:
		fail(w, 409, "this VPS is "+v.state)
		return
	}
	if req.Action == "start" && s.isSuspended(v.createdBy) {
		fail(w, 409, "this VPS can't start: "+suspendedNote)
		return
	}
	if req.Action == "start" && v.orgID == "" && s.refuseRunway(w, v.createdBy, int64(v.units)*ratePrimaryMC, "this VPS can't start") {
		return
	}
	var q, what string
	switch req.Action {
	case "start":
		// Starting one that failed asks its machine to try again now, not at
		// its next retry. One with no machine (its machine left the platform
		// while it was off) waits for one, and restarts there from its copy.
		q, what = `UPDATE vps SET power = 'on', restart_seq = restart_seq + CASE WHEN state = 'failed' THEN 1 ELSE 0 END,
  state = CASE WHEN machine_id = '' AND state = 'stopped' THEN 'waiting' ELSE state END, updated_at = ? WHERE id = ?`,
			"start asked by "+u.Email
	case "stop":
		q, what = `UPDATE vps SET power = 'off', updated_at = ? WHERE id = ?`, "stop asked by "+u.Email
	case "reboot":
		if v.power != proto.VPSOn || v.state == vpsWaiting {
			fail(w, 409, "only a VPS that is on can be rebooted")
			return
		}
		q, what = `UPDATE vps SET restart_seq = restart_seq + 1, updated_at = ? WHERE id = ?`, "reboot asked by "+u.Email
	default:
		fail(w, 400, "action must be start, stop or reboot")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	now := nowMS()
	tx.Exec(q, now, v.id)
	if req.Action == "start" && v.state == vpsFailed {
		tx.Exec(`UPDATE vps SET error = '' WHERE id = ?`, v.id) // its machine tries again
	}
	vpsEvent(tx, v.id, what, now)
	if v.machineID != "" {
		if err := bumpVersion(tx, v.machineID); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if v.machineID != "" {
		s.waits.wake(v.machineID)
	}
	s.kickAssigner() // a stopped VPS frees room; a started one may be placed
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleDeleteVPS removes a VPS for good: its machine removes it, disk
// included, then it is deleted. One never placed is deleted at once.
func (s *Server) handleDeleteVPS(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if v.protected {
		fail(w, 409, v.name+" has delete protection on: turn it off in its settings first")
		return
	}
	if err := s.deleteVPS(v, u.Email); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("vps: %s deleted by %s", v.name, u.Email)
	writeJSON(w, 200, map[string]string{"deleted": v.name})
}

// deleteVPS deletes a VPS, for by, whom its events name.
func (s *Server) deleteVPS(v vpsRow, by string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowMS()
	if v.machineID == "" || v.state == vpsWaiting || v.state == vpsLost || v.machineStatus == "removed" || v.machineStatus == "" {
		tx.Exec(`UPDATE vps SET state = 'deleted', power = 'off', deleted_at = ?, updated_at = ? WHERE id = ?`, now, now, v.id)
		vpsEvent(tx, v.id, "deleted by "+by, now)
	} else {
		tx.Exec(`UPDATE vps SET state = 'deleting', power = 'off', move_to = '', move_precopy = FALSE, updated_at = ? WHERE id = ?`, now, v.id)
		tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, v.id)
		vpsEvent(tx, v.id, "deleted by "+by+": waiting for "+v.machineName+" to remove it", now)
		if err := bumpVersion(tx, v.machineID); err != nil {
			return err
		}
	}
	// Its links and custom domains go with it (decision 0036), and its
	// addresses (decision 0044).
	tx.Exec(`DELETE FROM vps_ports WHERE vps_id = ?`, v.id)
	gateway := leaveNetwork(tx, v.id, now)
	hosts, err := deleteVPSClaims(tx, v.id, 0)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.domainsFreed(hosts)
	if v.machineID != "" {
		s.waits.wake(v.machineID)
	}
	if gateway != "" {
		s.waits.wake(gatewayWait(gateway))
	}
	s.kickAssigner()
	return nil
}

// --- SSH keys

type sshKeyView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Created     int64  `json:"created"`
}

func (s *Server) handleListSSHKeys(w http.ResponseWriter, r *http.Request, u account) {
	rows, err := s.db.Query(`SELECT id, name, public_key, fingerprint, created_at FROM ssh_keys WHERE user_id = ? ORDER BY created_at`, u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []sshKeyView{}
	for rows.Next() {
		var k sshKeyView
		var pub string
		rows.Scan(&k.ID, &k.Name, &pub, &k.Fingerprint, &k.Created)
		k.Type, _, _ = strings.Cut(pub, " ")
		out = append(out, k)
	}
	writeJSON(w, 200, out)
}

// parseSSHKey checks a pasted public key and returns it as one clean
// authorized_keys line (type and key, without the comment) and its fingerprint.
func parseSSHKey(text string) (line, fingerprint, comment string, err error) {
	text = strings.TrimSpace(text)
	if strings.Contains(text, "PRIVATE KEY") {
		return "", "", "", errors.New("that is a private key: paste the public one (the .pub file), and keep the private key to yourself")
	}
	if strings.Count(text, "\n") > 0 {
		return "", "", "", errors.New("paste one public key, on one line")
	}
	key, comment, options, _, err := ssh.ParseAuthorizedKey([]byte(text))
	if err != nil {
		return "", "", "", errors.New("that is not an SSH public key: it starts with ssh-ed25519, ecdsa-sha2-… or ssh-rsa")
	}
	if len(options) > 0 {
		return "", "", "", errors.New("paste the key without options in front of it")
	}
	switch key.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoSKED25519, ssh.KeyAlgoSKECDSA256:
	case ssh.KeyAlgoRSA:
		ck, ok := key.(ssh.CryptoPublicKey)
		if pk, isRSA := ck.CryptoPublicKey().(*rsa.PublicKey); !ok || !isRSA || pk.N.BitLen() < 2048 {
			return "", "", "", errors.New("an RSA key must have at least 2048 bits; ed25519 is better")
		}
	default:
		return "", "", "", errors.New("that kind of key is not accepted (" + key.Type() + "): use ed25519")
	}
	line = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	return line, ssh.FingerprintSHA256(key), comment, nil
}

func (s *Server) handleAddSSHKey(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Name      string `json:"name"`
		PublicKey string `json:"public_key"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	line, fp, comment, err := parseSSHKey(req.PublicKey)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = strings.TrimSpace(comment)
	}
	if name == "" {
		name = "key"
	}
	if len(name) > 60 {
		name = name[:60]
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM ssh_keys WHERE user_id = ?`, u.ID).Scan(&n)
	if n >= sshKeysPerUser {
		fail(w, 409, fmt.Sprintf("you have %d keys, the most one person may have", n))
		return
	}
	id := newID("k")
	if _, err := s.db.Exec(`INSERT INTO ssh_keys(id, user_id, name, public_key, fingerprint, created_at) VALUES(?,?,?,?,?,?)`,
		id, u.ID, name, line, fp, nowMS()); err != nil {
		if strings.Contains(err.Error(), "duplicate") || strings.Contains(err.Error(), "unique") {
			fail(w, 409, "you added this key already")
			return
		}
		fail(w, 500, err.Error())
		return
	}
	s.keysChanged(u.ID)
	t, _, _ := strings.Cut(line, " ")
	writeJSON(w, 200, sshKeyView{ID: id, Name: name, Type: t, Fingerprint: fp, Created: nowMS()})
}

func (s *Server) handleDeleteSSHKey(w http.ResponseWriter, r *http.Request, u account) {
	res, err := s.db.Exec(`DELETE FROM ssh_keys WHERE id = ? AND user_id = ?`, r.PathValue("id"), u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 404, "no such key")
		return
	}
	s.keysChanged(u.ID)
	writeJSON(w, 200, map[string]string{"deleted": r.PathValue("id")})
}

// keysChanged tells the machines that keep a person's VPSs: their SSH servers
// take the new list at once.
func (s *Server) keysChanged(userID string) {
	machines := s.ids(`SELECT DISTINCT machine_id FROM vps WHERE created_by = ? AND machine_id <> '' AND state NOT IN ('deleted','lost','waiting')`, userID)
	for _, m := range machines {
		s.db.Exec(`UPDATE machines SET version = version + 1 WHERE id = ?`, m)
		s.waits.wake(m)
	}
}
