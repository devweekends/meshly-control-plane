package cp

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"fyp/internal/proto"
	"fyp/internal/vpsdisk"
)

// VPS copies ([0021](../../docs/decisions/0021-vps-copies.md)): every minute
// or so a VPS's machine photographs its disk (vpsdisk) and sends the blocks
// that changed, sealed with the VPS's own key, as packs; this file keeps them
// and is the one place that decides which copy counts:
//
//	PUT  packs/{n}   a pack, into the object store (a folder or S3)
//	POST copies      a copy: the packs it added, applied in order only on the
//	                 copy before it (base), and only from the machine that
//	                 keeps the VPS now (its generation): an old machine coming
//	                 back can never overwrite a newer copy ("fenced")
//	GET  copy        the newest copy as a map, for a restore on another machine
//	GET  packs/{id}  one pack, for that restore
//
// Every copyCheckpointEvery copies the copies are merged into a checkpoint,
// and packs no copy needs any more are deleted after copyPackGrace (a restore
// under way still finds them). A VPS whose machine has been offline for its
// move_after_min restarts on another machine from its newest copy (vps.go);
// the old machine keeps its stopped disk, with whatever it hadn't sent, for
// leftoverKeep, then removes it.

const (
	copyCheckpointEvery = 20
	copyPackGrace       = 6 * time.Hour
	copyPackMax         = 40 << 20 // a pack of 512 blocks that didn't compress, sealed
	leftoverKeep        = 7 * 24 * time.Hour
)

// packNameRe is a pack's name as its machine gives it: copy number - index.
var packNameRe = regexp.MustCompile(`^[0-9]{1,18}-[0-9]{1,6}$`)

// newCopyKey makes a VPS's copy key, sealed with SECRETS_KEY; "" without one.
func (s *Server) newCopyKey(id string) string {
	if s.vault == nil {
		return ""
	}
	k := make([]byte, 32)
	rand.Read(k)
	return s.vault.seal("vps-copy:"+id, base64.StdEncoding.EncodeToString(k))
}

// copyKeyOf opens a VPS's copy key for its machine.
func (s *Server) copyKeyOf(id, sealed string) string {
	if s.vault == nil || sealed == "" {
		return ""
	}
	k, err := s.vault.open("vps-copy:"+id, sealed)
	if err != nil {
		log.Printf("vps %s: its copy key doesn't open: %v", id, err)
		return ""
	}
	return k
}

// copyTarget is the VPS a machine's copy request is about.
type copyTarget struct {
	id, machineID, state string
	generation, copySeq  int64
	diskMB               int
}

type querier interface {
	QueryRow(string, ...any) *sql.Row
	Query(string, ...any) (*sql.Rows, error)
}

// copyTargetOf checks that machine keeps VPS id now, at generation: only
// that machine sends copies and restores. lock takes the row for update.
func copyTargetOf(q querier, machine, id, generation string, lock bool) (copyTarget, int, string) {
	var v copyTarget
	sel := `SELECT id, machine_id, state, generation, copy_seq, disk_mb FROM vps WHERE id = ?`
	if lock {
		sel += ` FOR UPDATE`
	}
	if err := q.QueryRow(sel, id).Scan(&v.id, &v.machineID, &v.state, &v.generation, &v.copySeq, &v.diskMB); err != nil {
		return v, 404, "no such VPS"
	}
	gen, _ := strconv.ParseInt(generation, 10, 64)
	switch v.state {
	case vpsDeleting, vpsDeleted, vpsLost, vpsWaiting:
		return v, 409, "fenced"
	}
	if v.machineID != machine || gen != v.generation {
		return v, 409, "fenced"
	}
	return v, 0, ""
}

// copyMachine checks a copy request's machine token, and that copies are on.
func (s *Server) copyMachine(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.copies == nil {
		fail(w, 404, "this control plane keeps no VPS copies")
		return "", false
	}
	m, err := s.machineByToken(r)
	if err != nil {
		fail(w, http.StatusUnauthorized, "unknown machine token")
		return "", false
	}
	return m, true
}

// handleVPSPutPack keeps one pack of a copy that isn't recorded yet.
func (s *Server) handleVPSPutPack(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.copyMachine(w, r)
	if !ok {
		return
	}
	v, code, msg := copyTargetOf(s.db, machine, r.PathValue("id"), r.URL.Query().Get("generation"), false)
	if code != 0 {
		writeJSON(w, code, proto.VPSCopyAnswer{Error: msg, CopySeq: v.copySeq})
		return
	}
	name := r.PathValue("pack")
	if !packNameRe.MatchString(name) {
		fail(w, 400, "a pack's name is copy-index, e.g. 12-0")
		return
	}
	key := fmt.Sprintf("vps/%s/%d/%s.pack", v.id, v.generation, name)
	var committed bool
	if s.db.QueryRow(`SELECT committed FROM vps_packs WHERE key = ?`, key).Scan(&committed) == nil && committed {
		fail(w, 409, "that pack is part of a copy already")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, copyPackMax))
	if err != nil {
		fail(w, 413, "a pack is at most 40 MB")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	if err := s.copies.Put(ctx, key, body); err != nil {
		log.Printf("vps %s: keeping a pack: %v", v.id, err)
		fail(w, 502, "the copies' store didn't take it: try again")
		return
	}
	var id int64
	if err := s.db.QueryRow(`INSERT INTO vps_packs(vps_id, key, bytes, generation, created_at) VALUES(?,?,?,?,?)
ON CONFLICT (key) DO UPDATE SET bytes = EXCLUDED.bytes, created_at = EXCLUDED.created_at WHERE NOT vps_packs.committed RETURNING id`,
		v.id, key, len(body), v.generation, nowMS()).Scan(&id); err != nil {
		fail(w, 409, "that pack is part of a copy already")
		return
	}
	writeJSON(w, 200, proto.VPSCopyAnswer{CopySeq: v.copySeq, PackID: id})
}

// handleVPSCommitCopy records a copy: packs uploaded before, now part of it.
func (s *Server) handleVPSCommitCopy(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.copyMachine(w, r)
	if !ok {
		return
	}
	var c proto.VPSCopy
	if !readJSONUpTo(w, r, &c, 16<<20) {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	v, code, msg := copyTargetOf(tx, machine, r.PathValue("id"), strconv.FormatInt(c.Generation, 10), true)
	if code != 0 {
		writeJSON(w, code, proto.VPSCopyAnswer{Error: msg, CopySeq: v.copySeq})
		return
	}
	now := nowMS()
	if c.Base != v.copySeq || (!c.Unchanged && c.Seq != v.copySeq+1) {
		writeJSON(w, 409, proto.VPSCopyAnswer{Error: "base", CopySeq: v.copySeq})
		return
	}
	if c.Unchanged {
		tx.Exec(`UPDATE vps SET copied_at = ? WHERE id = ?`, now, v.id)
		if err := tx.Commit(); err != nil {
			fail(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, proto.VPSCopyAnswer{CopySeq: v.copySeq})
		return
	}
	m := vpsdisk.Manifest{Zeros: c.Zeros}
	for _, p := range c.Packs {
		if p.Pos != nil {
			fail(w, 400, "a copy's packs hold their blocks in order")
			return
		}
		m.Packs = append(m.Packs, vpsdisk.PackRef{Pack: p.Pack, Blocks: p.Blocks})
	}
	if err := m.Check(vpsdisk.Blocks(int64(v.diskMB) << 20)); err != nil {
		fail(w, 400, err.Error())
		return
	}
	for _, p := range m.Packs {
		var n int
		tx.QueryRow(`SELECT COUNT(*) FROM vps_packs WHERE id = ? AND vps_id = ? AND generation = ? AND NOT committed`, p.Pack, v.id, v.generation).Scan(&n)
		if n != 1 {
			fail(w, 400, fmt.Sprintf("pack %d isn't one of this VPS's uploaded packs", p.Pack))
			return
		}
	}
	// A full copy is the whole disk: a checkpoint, after which nothing older is needed.
	if c.LogSeq < 0 {
		fail(w, 400, "log_seq can't be negative")
		return
	}
	if _, err := tx.Exec(`INSERT INTO vps_photos(vps_id, seq, full_map, generation, blocks, manifest, created_at, log_seq) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		v.id, c.Seq, c.Full, v.generation, m.Blocks(), m.Encode(), now, c.LogSeq); err != nil {
		fail(w, 500, err.Error())
		return
	}
	// The photo holds the log up to its log_seq: the hub's log goes on from
	// there if it was behind (records the photo holds needn't come at all).
	// A machine whose log started over takes the hub's log back to the photo:
	// batches past it are from the old log, and its next one may reuse
	// their numbers.
	if c.LogReset {
		tx.Exec(`UPDATE vps SET log_seq = ? WHERE id = ?`, c.LogSeq, v.id)
		tx.Exec(`UPDATE vps_log SET unused_at = ? WHERE vps_id = ? AND to_seq > ? AND unused_at = 0`, now, v.id, c.LogSeq)
	} else {
		tx.Exec(`UPDATE vps SET log_seq = GREATEST(log_seq, ?) WHERE id = ?`, c.LogSeq, v.id)
	}
	if c.Full {
		tx.Exec(`DELETE FROM vps_photos WHERE vps_id = ? AND seq < ?`, v.id, c.Seq)
		tx.Exec(`UPDATE vps_packs SET unused_at = ? WHERE vps_id = ? AND committed AND unused_at = 0`, now, v.id)
	}
	for _, p := range m.Packs {
		tx.Exec(`UPDATE vps_packs SET committed = TRUE WHERE id = ?`, p.Pack)
	}
	tx.Exec(`UPDATE vps SET copy_seq = ?, copied_at = ?, copy_bytes = (SELECT COALESCE(SUM(bytes), 0) FROM vps_packs
  WHERE vps_id = ? AND committed AND unused_at = 0) WHERE id = ?`, c.Seq, now, v.id, v.id)
	if v.copySeq == 0 {
		var bytes int64
		tx.QueryRow(`SELECT copy_bytes FROM vps WHERE id = ?`, v.id).Scan(&bytes)
		vpsEvent(tx, v.id, fmt.Sprintf("first copy kept: %s of its disk, sealed with its own key", mbText(bytes)), now)
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, proto.VPSCopyAnswer{CopySeq: c.Seq})
}

func mbText(bytes int64) string {
	if bytes < 1<<20 {
		return fmt.Sprintf("%d KB", max(1, bytes>>10))
	}
	return fmt.Sprintf("%.1f MB", float64(bytes)/(1<<20))
}

// copyMap is a VPS's newest copy: where each block's newest data is, and
// the newest write-log record that copy holds (decision 0022).
func copyMap(q querier, id string) (seq, logSeq int64, _ map[int64]vpsdisk.Loc, _ error) {
	var layers []vpsdisk.Manifest
	var full []byte
	err := q.QueryRow(`SELECT seq, log_seq, manifest FROM vps_photos WHERE vps_id = ? AND full_map ORDER BY seq DESC LIMIT 1`, id).Scan(&seq, &logSeq, &full)
	switch {
	case err == nil:
		m, err := vpsdisk.DecodeManifest(full)
		if err != nil {
			return 0, 0, nil, err
		}
		layers = append(layers, m)
	case errors.Is(err, sql.ErrNoRows):
	default:
		return 0, 0, nil, err
	}
	rows, err := q.Query(`SELECT seq, log_seq, manifest FROM vps_photos WHERE vps_id = ? AND NOT full_map AND seq > ? ORDER BY seq`, id, seq)
	if err != nil {
		return 0, 0, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&seq, &logSeq, &b); err != nil {
			return 0, 0, nil, err
		}
		m, err := vpsdisk.DecodeManifest(b)
		if err != nil {
			return 0, 0, nil, err
		}
		layers = append(layers, m)
	}
	return seq, logSeq, vpsdisk.Merge(layers...), rows.Err()
}

// handleVPSCopyMap is what a restore needs: every block's newest pack.
func (s *Server) handleVPSCopyMap(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.copyMachine(w, r)
	if !ok {
		return
	}
	v, code, msg := copyTargetOf(s.db, machine, r.PathValue("id"), r.URL.Query().Get("generation"), false)
	if code != 0 {
		writeJSON(w, code, proto.VPSCopyAnswer{Error: msg, CopySeq: v.copySeq})
		return
	}
	seq, logSeq, m, err := copyMap(s.db, v.id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	out := proto.VPSCopyMap{Seq: seq, DiskMB: v.diskMB, BlockSize: vpsdisk.BlockSize, Packs: []proto.VPSPackRef{}, LogSeq: logSeq}
	for _, p := range vpsdisk.FullManifest(m).Packs {
		out.Packs = append(out.Packs, proto.VPSPackRef{Pack: p.Pack, Blocks: p.Blocks, Pos: p.Pos})
	}
	if out.Log, err = logAfter(s.db, v.id, logSeq); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// handleVPSGetPack hands a restore one pack, as it was uploaded (sealed).
func (s *Server) handleVPSGetPack(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.copyMachine(w, r)
	if !ok {
		return
	}
	v, code, msg := copyTargetOf(s.db, machine, r.PathValue("id"), r.URL.Query().Get("generation"), false)
	if code != 0 {
		writeJSON(w, code, proto.VPSCopyAnswer{Error: msg, CopySeq: v.copySeq})
		return
	}
	var key string
	if err := s.db.QueryRow(`SELECT key FROM vps_packs WHERE id = ? AND vps_id = ? AND committed`, r.PathValue("pack"), v.id).Scan(&key); err != nil {
		fail(w, 404, "no such pack")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	b, err := s.copies.Get(ctx, key)
	if err != nil {
		log.Printf("vps %s: reading pack %s: %v", v.id, key, err)
		fail(w, 502, "the copies' store didn't give it: try again")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}

// --- checkpoints and clean-up, every copiesEvery

const copiesEvery = 30 * time.Second

func (s *Server) copiesLoop() { s.loop(copiesEvery, nil, s.copiesOnce) }

func (s *Server) copiesOnce() {
	if s.copies == nil {
		return
	}
	for _, id := range s.ids(`SELECT v.id FROM vps v WHERE v.copy_seq > 0 AND v.state NOT IN ('deleted')
  AND (SELECT COUNT(*) FROM vps_photos p WHERE p.vps_id = v.id AND NOT p.full_map
       AND p.seq > COALESCE((SELECT MAX(f.seq) FROM vps_photos f WHERE f.vps_id = v.id AND f.full_map), 0)) >= ?`, copyCheckpointEvery) {
		if err := s.checkpoint(id); err != nil {
			log.Printf("vps %s: checkpoint: %v", id, err)
		}
	}
	now := nowMS()
	// A deleted VPS's copies go at once: nothing can restore it any more.
	s.db.Exec(`UPDATE vps_packs SET unused_at = 1 WHERE vps_id IN (SELECT id FROM vps WHERE state = 'deleted') AND unused_at <> 1`)
	s.db.Exec(`DELETE FROM vps_photos WHERE vps_id IN (SELECT id FROM vps WHERE state = 'deleted')`)
	rows, err := s.db.Query(`SELECT id, key FROM vps_packs WHERE (unused_at > 0 AND unused_at < ?) OR (NOT committed AND created_at < ?)
ORDER BY id LIMIT 500`, now-copyPackGrace.Milliseconds(), now-copyPackGrace.Milliseconds())
	if err != nil {
		return
	}
	type gone struct {
		id  int64
		key string
	}
	var gs []gone
	for rows.Next() {
		var g gone
		rows.Scan(&g.id, &g.key)
		gs = append(gs, g)
	}
	rows.Close()
	for _, g := range gs {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		err := s.copies.Delete(ctx, g.key)
		cancel()
		if err != nil {
			log.Printf("copies: deleting %s: %v", g.key, err)
			continue
		}
		s.db.Exec(`DELETE FROM vps_packs WHERE id = ?`, g.id)
	}
	s.logCleanup(now)
	// Leftovers past their time on machines that left are forgotten.
	s.db.Exec(`DELETE FROM vps_leftovers l WHERE remove_after < ? AND NOT EXISTS
  (SELECT 1 FROM machines m WHERE m.id = l.machine_id AND m.status <> 'removed')`, now)
}

// checkpoint merges a VPS's copies into one (so a restore reads a few, not
// hundreds), and marks the packs no copy needs any more.
func (s *Server) checkpoint(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var gen, copySeq int64
	if err := tx.QueryRow(`SELECT generation, copy_seq FROM vps WHERE id = ? FOR UPDATE`, id).Scan(&gen, &copySeq); err != nil {
		return err
	}
	seq, logSeq, m, err := copyMap(tx, id)
	if err != nil {
		return err
	}
	if seq != copySeq {
		return fmt.Errorf("its copies end at %d, not %d", seq, copySeq)
	}
	full := vpsdisk.FullManifest(m)
	now := nowMS()
	if _, err := tx.Exec(`INSERT INTO vps_photos(vps_id, seq, full_map, generation, blocks, manifest, created_at, log_seq) VALUES(?, ?, TRUE, ?, ?, ?, ?, ?)
ON CONFLICT DO NOTHING`, id, seq, gen, full.Blocks(), full.Encode(), now, logSeq); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM vps_photos WHERE vps_id = ? AND (seq < ? OR (NOT full_map AND seq <= ?))`, id, seq, seq); err != nil {
		return err
	}
	used := map[int64]bool{}
	for _, p := range full.Packs {
		used[p.Pack] = true
	}
	var unused []int64
	rows, err := tx.Query(`SELECT id FROM vps_packs WHERE vps_id = ? AND committed AND unused_at = 0`, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var p int64
		rows.Scan(&p)
		if !used[p] {
			unused = append(unused, p)
		}
	}
	rows.Close()
	for _, p := range unused {
		tx.Exec(`UPDATE vps_packs SET unused_at = ? WHERE id = ?`, now, p)
	}
	tx.Exec(`UPDATE vps SET copy_bytes = (SELECT COALESCE(SUM(bytes), 0) FROM vps_packs WHERE vps_id = ? AND committed AND unused_at = 0) WHERE id = ?`, id, id)
	return tx.Commit()
}

// --- moving a VPS off a machine that is gone

// moveVPS restarts a VPS elsewhere from its newest copy: its old machine
// keeps its stopped disk, with whatever it hadn't sent, for leftoverKeep. by
// is who asked ("" = the platform, after move_after_min).
func (s *Server) moveVPS(id, by string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var machine, name, state string
	var gen, copySeq, copiedAt, lastSeen int64
	if err := tx.QueryRow(`SELECT v.machine_id, v.state, v.generation, v.copy_seq, v.copied_at, COALESCE(m.name, ''), COALESCE(m.last_seen, 0)
FROM vps v LEFT JOIN machines m ON m.id = v.machine_id WHERE v.id = ? FOR UPDATE OF v`, id).
		Scan(&machine, &state, &gen, &copySeq, &copiedAt, &name, &lastSeen); err != nil {
		return err
	}
	if machine == "" || copySeq == 0 {
		return errors.New("it has no copy to restart from")
	}
	switch state {
	case vpsDeleting, vpsDeleted, vpsLost, vpsWaiting:
		return errors.New("it is " + state)
	}
	now := nowMS()
	if _, err := tx.Exec(`INSERT INTO vps_leftovers(vps_id, machine_id, generation, remove_after) VALUES(?,?,?,?)
ON CONFLICT (vps_id, machine_id) DO UPDATE SET generation = EXCLUDED.generation, remove_after = EXCLUDED.remove_after`,
		id, machine, gen, now+leftoverKeep.Milliseconds()); err != nil {
		return err
	}
	tx.Exec(`UPDATE vps SET machine_id = '', state = 'waiting', error = '', updated_at = ? WHERE id = ?`, now, id)
	tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, id)
	who := "the platform"
	if by != "" {
		who = by
	}
	gap := "the newest copy"
	if lastSeen > 0 && copiedAt > 0 {
		gap = fmt.Sprintf("its newest copy, taken %s before %s went quiet", time.Duration(max(0, lastSeen-copiedAt))*time.Millisecond/time.Second*time.Second, name)
	}
	vpsEvent(tx, id, fmt.Sprintf("moved by %s: %s is offline, so it restarts on another machine from %s. What changed after that stays on %s for 7 days",
		who, name, gap, name), now)
	if err := bumpVersion(tx, machine); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	log.Printf("vps: %s moves off %s (by %s)", id, machine, who)
	s.kickAssigner()
	return nil
}

// handleMoveVPS: its owner moves it now, from its newest copy, off a machine
// that is offline.
func (s *Server) handleMoveVPS(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	switch {
	case v.machineStatus == "online":
		fail(w, 409, "its machine is online: it doesn't need to move")
		return
	case v.copySeq == 0:
		fail(w, 409, "it has no copy to restart from")
		return
	}
	if err := s.moveVPS(v.id, u.Email); err != nil {
		fail(w, 409, err.Error())
		return
	}
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSSettings changes how long its machine may be offline before it
// moves: {"move_after_min": 0 to 60}, 0 = wait for the machine.
func (s *Server) handleVPSSettings(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		MoveAfterMin *int `json:"move_after_min"`
		// LagBudget: seconds it may fall behind the hub before its writes are
		// slowed (decision 0022); 0 never slows them.
		LagBudget *int `json:"lag_budget"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if req.MoveAfterMin != nil {
		if *req.MoveAfterMin < 0 || *req.MoveAfterMin > 60 {
			fail(w, 400, "move_after_min is 0 (wait for its machine) to 60")
			return
		}
		s.db.Exec(`UPDATE vps SET move_after_min = ?, updated_at = ? WHERE id = ?`, *req.MoveAfterMin, nowMS(), v.id)
	}
	if req.LagBudget != nil {
		if *req.LagBudget < 0 || *req.LagBudget > 3600 {
			fail(w, 400, "lag_budget is 0 (never slow its disk) to 3600 seconds")
			return
		}
		s.db.Exec(`UPDATE vps SET lag_budget = ?, updated_at = ? WHERE id = ?`, *req.LagBudget, nowMS(), v.id)
		if v.machineID != "" {
			s.waits.wake(v.machineID) // its machine hears of it at once
		}
	}
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}
