package cp

// Surviving a machine that dies (decision 0067). A sandbox runs on one
// person's machine, which can be switched off, lose its power or its
// network, or leave the platform at any time. Two things make that cost
// less:
//
//   - A volume's copies (decision 0066's volumes): about every minute that
//     its file changed, its machine sends the blocks that changed to the
//     copies store, sealed with the volume's own key, as a VPS's disk's
//     (vpscopies.go, decision 0021): the same tables (vps_packs, vps_photos)
//     and handlers, by the volume's id (sv_...). When its machine has been
//     offline for sandboxVolumeMoveAfter (or was removed, or can't give it
//     to sandboxes any more and its newest copy is complete), the next
//     sandbox with it moves it: its generation goes up (copies from the old
//     machine are refused from then on), and the machine the sandbox goes
//     to makes it from its newest copy (LabVolume.Restore). The old one is
//     told to remove what it kept (volumesGone), should it come back.
//   - on_machine_loss "restart": a sandbox whose machine goes offline
//     starts again on another (reapLabs), a few times at most, from its
//     template, with its volumes moved once they can. What it had in memory
//     and outside its volumes is lost; its id, links, keys and volumes stay.
//     Its machine stops it once the control plane hasn't answered for
//     proto.SandboxRestartFence, before the control plane starts it
//     elsewhere: it never runs in two places. A paused one waits for its
//     machine, as before: its memory is saved there.
//
// Only machines whose agent does both (proto.HostInfo.SandboxCopies) run a
// sandbox that restarts or make a volume from its copies.

import (
	"database/sql"
	"log"
	"strconv"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	// sandboxVolumeMoveAfter: a volume whose machine has been offline this
	// long moves to another machine when a sandbox needs it.
	sandboxVolumeMoveAfter = 5 * time.Minute
	// sandboxMaxRestarts: a sandbox starts again elsewhere this many times
	// at most; after that, losing its machine fails it.
	sandboxMaxRestarts = 3
)

// volumeCopiesOn says whether the platform keeps volumes' copies: it has a
// copies store, and SECRETS_KEY to seal their keys with.
func (s *Server) volumeCopiesOn() bool { return s.copies != nil && s.vault != nil }

// volumeCopyTargetOf is copyTargetOf for a sandbox volume: one that isn't
// deleted, on the machine that keeps it, at its placement (generation).
func volumeCopyTargetOf(q querier, machine, id, generation string, lock bool) (copyTarget, int, string) {
	v := copyTarget{volume: true}
	var deleted int64
	sel := `SELECT id, machine_id, generation, copy_seq, size_mb, deleted_at FROM sandbox_volumes WHERE id = ?`
	if lock {
		sel += ` FOR UPDATE`
	}
	if err := q.QueryRow(sel, id).Scan(&v.id, &v.machineID, &v.generation, &v.copySeq, &v.diskMB, &deleted); err != nil {
		return v, 404, "no such volume"
	}
	gen, _ := strconv.ParseInt(generation, 10, 64)
	if deleted > 0 || v.machineID != machine || gen != v.generation {
		return v, 409, "fenced"
	}
	return v, 0, ""
}

// volumeCopies are the volumes machineID keeps whose copies it sends: ones
// that hold what sandboxes wrote, on a machine whose agent sends them, when
// the platform keeps copies; not one it is still to make from its copies.
func (s *Server) volumeCopies(machineID string) []proto.VolumeCopy {
	if !s.volumeCopiesOn() {
		return nil
	}
	rows, err := s.db.Query(`SELECT v.id, v.generation, v.copy_seq, v.copy_key, v.size_mb FROM sandbox_volumes v JOIN machines m ON m.id = v.machine_id
WHERE v.machine_id = ? AND v.deleted_at = 0 AND v.formatted AND NOT v.restore AND v.copy_key <> '' AND m.sandbox_copies ORDER BY v.id`, machineID)
	if err != nil {
		return nil
	}
	type row struct {
		c      proto.VolumeCopy
		sealed string
	}
	var rs []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.c.ID, &r.c.Generation, &r.c.CopySeq, &r.sealed, &r.c.SizeMB) == nil {
			rs = append(rs, r)
		}
	}
	rows.Close()
	var out []proto.VolumeCopy
	for _, r := range rs {
		if r.c.CopyKey = s.copyKeyOf(r.c.ID, r.sealed); r.c.CopyKey != "" {
			out = append(out, r.c)
		}
	}
	return out
}

// keyVolumeCopies gives a key to volumes made without one (before this, or
// before the platform had SECRETS_KEY): their copies start then.
func (s *Server) keyVolumeCopies() {
	if s.vault == nil {
		return
	}
	for _, id := range s.ids(`SELECT id FROM sandbox_volumes WHERE copy_key = '' AND deleted_at = 0 ORDER BY id LIMIT 100`) {
		if k := s.newCopyKey(id); k != "" {
			s.db.Exec(`UPDATE sandbox_volumes SET copy_key = ? WHERE id = ? AND copy_key = ''`, k, id)
		}
	}
}

// moveSandboxVolume takes a volume off the machine that keeps it (its row
// locked, in tx): the machine its next sandbox goes to makes it from its
// newest copy (or afresh, when it holds nothing yet), copies from the old
// one are refused from now on (its generation goes up), and the old one is
// told to remove what it kept of it (volumesGone).
func moveSandboxVolume(tx *sql.Tx, id, from string, now int64) error {
	var gen int64
	if err := tx.QueryRow(`UPDATE sandbox_volumes SET generation = generation + 1, restore = formatted, machine_id = ''
WHERE id = ? AND machine_id = ? RETURNING generation`, id, from).Scan(&gen); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO sandbox_volume_moves(volume_id, from_machine, generation, at) VALUES (?,?,?,?) ON CONFLICT DO NOTHING`,
		id, from, gen-1, now); err != nil {
		return err
	}
	return bumpVersion(tx, from)
}

// moveSessionVolumes moves a waiting sandbox's volumes off the machine that
// keeps them, when that machine can't run it with them and they can move
// (sandboxVolumeRow.move): a sandbox that starts again because its machine
// died, say. It reports whether they moved, and whether one is to be made
// from its copies (its next machine must be able to).
func (s *Server) moveSessionVolumes(session string) (moved, restore bool) {
	rows, err := s.db.Query(`SELECT `+sandboxVolumeCols+sandboxVolumeFrom+` AND v.session_id = ? AND v.machine_id <> ''`, session)
	if err != nil {
		return false, false
	}
	var vs []sandboxVolumeRow
	for rows.Next() {
		v, err := scanSandboxVolume(rows, s.volumeCopiesOn())
		if err != nil || !v.move {
			rows.Close()
			return false, false
		}
		vs = append(vs, v)
	}
	rows.Close()
	if len(vs) == 0 {
		return false, false
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, false
	}
	defer tx.Rollback()
	now := nowMS()
	for _, v := range vs {
		if err := moveSandboxVolume(tx, v.id, v.machine, now); err != nil {
			return false, false
		}
		restore = restore || v.formatted
	}
	labSessionEvent(tx, session, "session", "warn", "Its volumes move to another machine: the one that kept them can't run it; each is as its newest copy left it")
	if err := tx.Commit(); err != nil {
		return false, false
	}
	log.Printf("labs: %s: its %d volumes move off %s", session, len(vs), vs[0].machine)
	return true, restore
}

// sandboxRestartSet starts a sandbox again (on_machine_loss "restart"):
// placed afresh, a new generation (what its old machine says of it is not
// heard), its time to start as a create's (sandboxStartAllowance, or a
// template's build). Arguments: now, now, the build's allowance, the
// start's.
const sandboxRestartSet = `machine_id = '', state = 'starting', power = 'on', stopping = false, generation = l.generation + 1,
  restarts = l.restarts + 1, restarted_at = ?, progress = '{"step":"queued","percent":0}', paused_mb = 0,
  expires_at = CAST(? AS BIGINT) + CASE WHEN l.template_id <> '' THEN CAST(? AS BIGINT) ELSE CAST(? AS BIGINT) END`

// sandboxRestartWhich: the sessions sandboxRestartSet applies to, besides
// their machine. Argument: sandboxMaxRestarts.
const sandboxRestartWhich = ` l.kind = 'sandbox' AND l.on_machine_loss = 'restart' AND l.state IN ('starting','ready') AND l.restarts < ?`

func sandboxRestartArgs(now int64) []any {
	return []any{now, now, sandboxTemplateBuildMax.Milliseconds(), sandboxStartAllowance.Milliseconds()}
}

// restartLeavingSandboxes starts again elsewhere the sandboxes on a machine
// that leaves (endMachineLabs) that ask to; it returns them.
func restartLeavingSandboxes(tx *sql.Tx, machineID string, now int64) ([]string, error) {
	rows, err := tx.Query(`UPDATE lab_sessions l SET `+sandboxRestartSet+`
WHERE l.machine_id = ? AND`+sandboxRestartWhich+` RETURNING l.id`, append(sandboxRestartArgs(now), machineID, sandboxMaxRestarts)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// copyMachines counts the online machines that may run org's sandboxes and
// can start them again elsewhere and make volumes from their copies.
func (s *Server) copyMachines(org string) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM machines WHERE role = ? AND labs AND sandboxes AND sandbox_trusted AND sandbox_volumes AND sandbox_copies
  AND status = 'online' AND (org_id IS NULL OR org_id = ?)`, proto.RoleLabs, org).Scan(&n)
	return n
}
