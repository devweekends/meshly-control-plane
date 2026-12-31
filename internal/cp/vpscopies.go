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
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/vpsdisk"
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
// move_after_min restarts on another machine from its newest copy (vps.go),
// if one has room; otherwise it waits for its machine (decision 0023). The
// old machine keeps its stopped disk, with whatever it hadn't sent, until a
// newer placement has sent copies and leftoverKeep has passed; if the VPS
// comes back to it first, it continues from that disk when the disk is still
// the newest (written_gen), and sets it aside otherwise.

const (
	copyCheckpointEvery = 20
	copyPackGrace       = 6 * time.Hour
	copyPackMax         = 40 << 20 // a pack of 512 blocks that didn't compress, sealed
	// leftoverKeep: how long an old machine keeps a VPS's old disk once a
	// newer placement has saved (decision 0023: until then it may be the
	// newest, and is kept however long that takes).
	leftoverKeep = 24 * time.Hour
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

// checkCopyKeys says once, at start, when VPSs have copies this control
// plane can't open: their keys are sealed with another SECRETS_KEY, or VPS
// copies are off. A machine that has to make such a VPS again from its
// copies refuses to (it was made blank instead: O-15 in the VPS move test of
// 2026-12-28), so the VPS fails there; whoever started the control plane
// hears why at once, not from each VPS's page.
func (s *Server) checkCopyKeys() {
	rows, err := s.db.Query(`SELECT id, copy_key FROM vps WHERE copy_seq > 0 AND state <> 'deleted' ORDER BY id`)
	if err != nil {
		return
	}
	defer rows.Close()
	total, sealed := 0, []string{}
	for rows.Next() {
		var id, key string
		if rows.Scan(&id, &key) != nil {
			continue
		}
		total++
		if s.copies == nil || s.vault == nil || key == "" {
			sealed = append(sealed, id)
		} else if _, err := s.vault.open("vps-copy:"+id, key); err != nil {
			sealed = append(sealed, id)
		}
	}
	if len(sealed) == 0 {
		return
	}
	some := sealed
	if len(some) > 5 {
		some = append(some[:5:5], "...")
	}
	why := "their copy keys don't open with this SECRETS_KEY: was it changed?"
	if s.copies == nil {
		why = "VPS copies are off here (-vps-copies, or no SECRETS_KEY)"
	}
	log.Printf("VPS copies: %d of the %d VPSs with copies can't be made again from them (%s): %s. "+
		"Those that run on their own disks go on; one that must be made again from its copies (a move, a new machine) "+
		"fails with that reason, rather than start blank", len(sealed), total, strings.Join(some, ", "), why)
}

// copyTarget is the VPS a machine's copy request is about, or the sandbox
// volume (decision 0067: a volume's copies are a VPS disk's, kept in the
// same tables by its id, sv_...).
type copyTarget struct {
	id, machineID, state string
	generation, copySeq  int64
	diskMB               int
	volume               bool
}

// table is where the target's copy columns are (copy_seq, copied_at,
// copy_bytes, generation).
func (v copyTarget) table() string {
	if v.volume {
		return "sandbox_volumes"
	}
	return "vps"
}

// packKey is where one of its packs is kept in the copies' store.
func (v copyTarget) packKey(name string) string {
	if v.volume {
		return fmt.Sprintf("volumes/%s/%d/%s.pack", v.id, v.generation, name)
	}
	return fmt.Sprintf("vps/%s/%d/%s.pack", v.id, v.generation, name)
}

// isVolumeCopy says whether a copy request is about a sandbox volume: its
// id is a volume's, on the volumes' paths (a VPS's paths never take one).
func isVolumeCopy(r *http.Request) (volume, ok bool) {
	volume = strings.HasPrefix(r.URL.Path, "/agent/v1/volumes/")
	return volume, volume == strings.HasPrefix(r.PathValue("id"), sandboxVolumeIDPrefix)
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

// copyTargetFor is copyTargetOf for a VPS, volumeCopyTargetOf for a sandbox
// volume: the copy handlers take both (decision 0067); the write log's only
// a VPS.
func copyTargetFor(q querier, machine, id, generation string, lock bool) (copyTarget, int, string) {
	if strings.HasPrefix(id, sandboxVolumeIDPrefix) {
		return volumeCopyTargetOf(q, machine, id, generation, lock)
	}
	return copyTargetOf(q, machine, id, generation, lock)
}

// copyReaderOf is copyTargetFor for reading a VPS's copies (its map and its
// packs): its own machine, or, at the same generation, the machine a planned
// move takes it to while that fetches it ahead (decision 0054).
func copyReaderOf(q querier, machine, id, generation string) (copyTarget, int, string) {
	v, code, msg := copyTargetFor(q, machine, id, generation, false)
	if code != 409 || v.volume {
		return v, code, msg
	}
	gen, _ := strconv.ParseInt(generation, 10, 64)
	var ahead bool
	q.QueryRow(`SELECT move_to = ? AND move_precopy AND generation = ? AND state IN ('running','stopped') FROM vps WHERE id = ?`,
		machine, gen, id).Scan(&ahead)
	if ahead {
		return v, 0, ""
	}
	return v, code, msg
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
	if _, ok := isVolumeCopy(r); !ok {
		fail(w, 404, "no such VPS or volume")
		return
	}
	v, code, msg := copyTargetFor(s.db, machine, r.PathValue("id"), r.URL.Query().Get("generation"), false)
	if code != 0 {
		writeJSON(w, code, proto.VPSCopyAnswer{Error: msg, CopySeq: v.copySeq})
		return
	}
	name := r.PathValue("pack")
	if !packNameRe.MatchString(name) {
		fail(w, 400, "a pack's name is copy-index, e.g. 12-0")
		return
	}
	key := v.packKey(name)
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
	if _, ok := isVolumeCopy(r); !ok {
		fail(w, 404, "no such VPS or volume")
		return
	}
	var c proto.VPSCopy
	if !readJSONUpTo(w, r, &c, 16<<20) {
		return
	}
	if (c.LogSeq != 0 || c.LogReset || c.Now != 0) && strings.HasPrefix(r.PathValue("id"), sandboxVolumeIDPrefix) {
		fail(w, 400, "a volume's copies have no write log and no snapshots")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	v, code, msg := copyTargetFor(tx, machine, r.PathValue("id"), strconv.FormatInt(c.Generation, 10), true)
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
		tx.Exec(`UPDATE `+v.table()+` SET copied_at = ? WHERE id = ?`, now, v.id)
		// Its newest copy still matches its disk: a snapshot waiting for this
		// copy holds that one (decision 0039).
		if c.Now > 0 {
			if err := pinSnapshots(tx, v.id, c.Now, now); err != nil {
				fail(w, 500, err.Error())
				return
			}
		}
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
			fail(w, 400, fmt.Sprintf("pack %d isn't one of its uploaded packs", p.Pack))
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
	switch {
	case v.volume:
	case c.LogReset:
		tx.Exec(`UPDATE vps SET log_seq = ? WHERE id = ?`, c.LogSeq, v.id)
		tx.Exec(`UPDATE vps_log SET unused_at = ? WHERE vps_id = ? AND to_seq > ? AND unused_at = 0`, now, v.id, c.LogSeq)
	default:
		tx.Exec(`UPDATE vps SET log_seq = GREATEST(log_seq, ?) WHERE id = ?`, c.LogSeq, v.id)
	}
	if c.Full {
		tx.Exec(`DELETE FROM vps_photos WHERE vps_id = ? AND seq < ?`, v.id, c.Seq)
		// Every older pack is unused now, except those a snapshot holds
		// (decision 0039). This copy's own packs aren't committed yet.
		if err := markUnused(tx, v.id, m, now); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	for _, p := range m.Packs {
		tx.Exec(`UPDATE vps_packs SET committed = TRUE WHERE id = ?`, p.Pack)
	}
	// written_gen: this placement sent the newest copy (decision 0023).
	if v.volume {
		tx.Exec(`UPDATE sandbox_volumes SET copy_seq = ?, copied_at = ?, copy_bytes = (SELECT COALESCE(SUM(bytes), 0) FROM vps_packs
  WHERE vps_id = ? AND committed AND unused_at = 0) WHERE id = ?`, c.Seq, now, v.id, v.id)
	} else {
		tx.Exec(`UPDATE vps SET copy_seq = ?, copied_at = ?, written_gen = ?, copy_bytes = (SELECT COALESCE(SUM(bytes), 0) FROM vps_packs
  WHERE vps_id = ? AND committed AND unused_at = 0) WHERE id = ?`, c.Seq, now, v.generation, v.id, v.id)
	}
	if v.copySeq == 0 && !v.volume {
		var bytes int64
		tx.QueryRow(`SELECT copy_bytes FROM vps WHERE id = ?`, v.id).Scan(&bytes)
		vpsEvent(tx, v.id, fmt.Sprintf("first copy kept: %s of its disk, sealed with its own key", mbText(bytes)), now)
	}
	// A snapshot waiting for this copy holds it (decision 0039).
	if c.Now > 0 {
		if err := pinSnapshots(tx, v.id, c.Now, now); err != nil {
			fail(w, 500, err.Error())
			return
		}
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
	if _, ok := isVolumeCopy(r); !ok {
		fail(w, 404, "no such VPS or volume")
		return
	}
	v, code, msg := copyReaderOf(s.db, machine, r.PathValue("id"), r.URL.Query().Get("generation"))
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
	if !v.volume {
		if out.Log, err = logAfter(s.db, v.id, logSeq); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	writeJSON(w, 200, out)
}

// handleVPSGetPack hands a restore one pack, as it was uploaded (sealed).
func (s *Server) handleVPSGetPack(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.copyMachine(w, r)
	if !ok {
		return
	}
	if _, ok := isVolumeCopy(r); !ok {
		fail(w, 404, "no such VPS or volume")
		return
	}
	v, code, msg := copyReaderOf(s.db, machine, r.PathValue("id"), r.URL.Query().Get("generation"))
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
	// Sandbox volumes' copies too (decision 0067).
	for _, id := range s.ids(`SELECT v.id FROM sandbox_volumes v WHERE v.copy_seq > 0 AND v.deleted_at = 0
  AND (SELECT COUNT(*) FROM vps_photos p WHERE p.vps_id = v.id AND NOT p.full_map
       AND p.seq > COALESCE((SELECT MAX(f.seq) FROM vps_photos f WHERE f.vps_id = v.id AND f.full_map), 0)) >= ?`, copyCheckpointEvery) {
		if err := s.checkpoint(id); err != nil {
			log.Printf("sandbox volume %s: checkpoint: %v", id, err)
		}
	}
	s.keyVolumeCopies()
	now := nowMS()
	// A deleted VPS's copies go at once: nothing can restore it any more. A
	// deleted volume's too.
	s.db.Exec(`UPDATE vps_packs SET unused_at = 1 WHERE vps_id IN (SELECT id FROM vps WHERE state = 'deleted') AND unused_at <> 1`)
	s.db.Exec(`DELETE FROM vps_photos WHERE vps_id IN (SELECT id FROM vps WHERE state = 'deleted')`)
	s.db.Exec(`UPDATE vps_packs SET unused_at = 1 WHERE vps_id IN (SELECT id FROM sandbox_volumes WHERE deleted_at > 0) AND unused_at <> 1`)
	s.db.Exec(`DELETE FROM vps_photos WHERE vps_id IN (SELECT id FROM sandbox_volumes WHERE deleted_at > 0)`)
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
	s.snapshotsOnce(now) // decision 0039 (vpssnapshots.go)
	// A leftover's time starts once a newer placement has sent a copy or a
	// batch: until then it may be the newest disk there is (decision 0023).
	s.db.Exec(`UPDATE vps_leftovers l SET remove_after = ? FROM vps v WHERE v.id = l.vps_id AND l.remove_after = 0 AND v.written_gen > l.generation`,
		now+leftoverKeep.Milliseconds())
	// Leftovers on machines that left are forgotten: their disks went with them.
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
	table := "vps"
	if strings.HasPrefix(id, sandboxVolumeIDPrefix) {
		table = "sandbox_volumes"
	}
	if err := tx.QueryRow(`SELECT generation, copy_seq FROM `+table+` WHERE id = ? FOR UPDATE`, id).Scan(&gen, &copySeq); err != nil {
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
	// Packs neither this map nor a snapshot (decision 0039) holds.
	if err := markUnused(tx, id, full, now); err != nil {
		return err
	}
	return tx.Commit()
}

// --- moving a VPS off a machine that is gone

// errNoRoom: no other machine can take the VPS now. It stays where it is,
// waiting for its machine (decision 0023): moving it to nowhere would only
// throw away its newest disk.
var errNoRoom = errors.New("no other machine has room for it")

// moveVPS restarts a VPS on another machine from its newest copy, in one
// step: only when one has room (errNoRoom otherwise), preferring a machine
// that keeps its newest disk (it continues from that, losing nothing). Its
// old machine keeps its stopped disk, with whatever it hadn't sent, as a
// leftover until a newer placement has sent copies (decision 0023). by is
// who asked ("" = the platform, after move_after_min). It returns the
// machine it goes to.
func (s *Server) moveVPS(id, by string) (string, error) { return s.relocate(id, by, "") }

// failedMove: relocate moves a VPS off a machine that is online but can't
// start it, which saved nothing of it (O-5 in the VPS move test of
// 2026-12-25), not off one that is offline.
const failedMove = "failed"

// relocate is moveVPS; cause failedMove says its machine is online, and
// failed to start it.
func (s *Server) relocate(id, by, cause string) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	v := vpsPlace{id: id}
	var machine, name, state, errText string
	var gen, copiedAt, loggedAt, lastSeen, failingSince int64
	if err := tx.QueryRow(`SELECT v.name, COALESCE(v.org_id, ''), v.cpu_milli, v.mem_mb, v.disk_mb, v.copy_seq, v.written_gen,
  v.machine_id, v.state, v.generation, v.copied_at, v.logged_at, COALESCE(m.name, ''), COALESCE(m.last_seen, 0), v.error, v.failing_since
FROM vps v LEFT JOIN machines m ON m.id = v.machine_id WHERE v.id = ? FOR UPDATE OF v`, id).
		Scan(&v.name, &v.orgID, &v.cpu, &v.mem, &v.disk, &v.copySeq, &v.writtenGen,
			&machine, &state, &gen, &copiedAt, &loggedAt, &name, &lastSeen, &errText, &failingSince); err != nil {
		return "", err
	}
	if machine == "" || v.copySeq == 0 {
		return "", errors.New("it has no copy to restart from")
	}
	switch state {
	case vpsDeleting, vpsDeleted, vpsLost, vpsWaiting:
		return "", errors.New("it is " + state)
	}
	if cause == failedMove && (state != vpsFailed || v.writtenGen >= gen) {
		// Its machine has saved some of it: moving it from the copy would
		// lose that. A planned move sends it first (handleMoveVPS).
		return "", errors.New("its machine has saved some of it that isn't copied yet")
	}
	now := nowMS()
	fit, err := vpsTargets(tx, v, machine, now)
	if err != nil {
		return "", err
	}
	if len(fit) == 0 {
		return "", errNoRoom
	}
	to := fit[0]
	// A planned move's new machine, fetching it ahead (decision 0054), has
	// much of it already: it goes there, unless one keeps its newest disk.
	var planned string
	tx.QueryRow(`SELECT move_to FROM vps WHERE id = ? AND move_precopy`, id).Scan(&planned)
	for _, f := range fit {
		if f.ID == planned && !to.holds {
			to = f
		}
	}
	tx.Exec(`SELECT 1 FROM machines WHERE id = ? FOR UPDATE`, to.ID)
	if _, err := tx.Exec(`INSERT INTO vps_leftovers(vps_id, machine_id, generation, remove_after) VALUES(?,?,?,0)
ON CONFLICT (vps_id, machine_id) DO UPDATE SET generation = EXCLUDED.generation, remove_after = 0`, id, machine, gen); err != nil {
		return "", err
	}
	tx.Exec(`DELETE FROM vps_leftovers WHERE vps_id = ? AND machine_id = ?`, id, to.ID)
	// A planned move of it (decision 0024) is overtaken: it moves now.
	failMoves := 0
	if cause == failedMove && by == "" {
		failMoves = 1 // the platform's own: counted (failMovesMax)
	}
	if _, err := tx.Exec(`UPDATE vps SET machine_id = ?, generation = generation + 1, state = 'creating', error = '', move_held = 0, adopting = ?,
  move_to = '', move_by = '', drained_seq = 0, drained_gen = 0, move_precopy = FALSE, move_ready_seq = 0, move_doing = '',
  failing_since = 0, fail_moves = fail_moves + ?, updated_at = ? WHERE id = ?`, to.ID, to.holds, failMoves, now, id); err != nil {
		return "", err
	}
	if planned != "" && planned != to.ID {
		bumpVersion(tx, planned) // it stops fetching ahead
	}
	tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, id)
	who := "the platform"
	if by != "" {
		who = by
	}
	how := fmt.Sprintf("it restarts on %s from its newest copy", to.Name)
	if saved := max(copiedAt, loggedAt); lastSeen > 0 && saved > 0 {
		how += fmt.Sprintf(", saved %s before %s went quiet", time.Duration(max(0, lastSeen-saved))*time.Millisecond/time.Second*time.Second, name)
	}
	if to.holds {
		how = fmt.Sprintf("it continues on %s from its own disk there, which holds everything it saved", to.Name)
	}
	if cause == failedMove {
		long := ""
		if failingSince > 0 {
			long = " for " + (time.Duration(max(0, now-failingSince)) * time.Millisecond).Round(time.Minute).String()
		}
		then := fmt.Sprintf("it restarts on %s from its newest copy", to.Name)
		if to.holds {
			then = fmt.Sprintf("it continues on %s from its own disk there", to.Name)
		}
		vpsEvent(tx, id, fmt.Sprintf("moved by %s: %s couldn't start it%s (%s), so %s. Nothing is lost: %s saved nothing of it",
			who, name, long, errText, then, name), now)
	} else {
		vpsEvent(tx, id, fmt.Sprintf("moved by %s: %s is offline, so %s. Anything %s hadn't sent yet stays on its disk there until a day after the VPS is saved on %s",
			who, name, how, name, to.Name), now)
	}
	if err := bumpVersion(tx, machine); err != nil {
		return "", err
	}
	if err := bumpVersion(tx, to.ID); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	log.Printf("vps: %s moves off %s to %s (by %s)", id, machine, to.ID, who)
	s.waits.wake(to.ID)
	return to.Name, nil
}

// handleMoveVPS: its owner moves it now. Off a machine that is offline,
// from its newest copy, when another machine has room; from one that is
// online, as a planned move that loses nothing (vpsmove.go).
func (s *Server) handleMoveVPS(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	cause := ""
	switch {
	case v.machineStatus == "online" && v.state == vpsFailed && v.copySeq > 0 && v.writtenGen < v.generation:
		// Its machine can't start it and saved nothing of it: it moves from
		// its copy at once, losing nothing (O-5 in the VPS move test of
		// 2026-12-25). One that saved some goes as a planned move, below.
		cause = failedMove
	case v.machineStatus == "online":
		s.handlePlannedMove(w, r, u, v)
		return
	case v.copySeq == 0:
		fail(w, 409, "it has no copy to restart from")
		return
	}
	if _, err := s.relocate(v.id, u.Email, cause); err != nil {
		switch {
		case errors.Is(err, errNoRoom) && cause == failedMove:
			fail(w, 409, fmt.Sprintf("No other machine has room for it now. %s tries again every minute.", v.machineName))
			return
		case errors.Is(err, errNoRoom):
			fail(w, 409, fmt.Sprintf("No other machine has room for it now. It continues on %s when %s is back, from its own disk, losing nothing.",
				v.machineName, v.machineName))
			return
		}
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
		// Startup: the command its machine keeps running in it (decision
		// 0035); "" for none.
		Startup *string `json:"startup"`
		// Setup: a script run once, the first time it starts after the script
		// was set or changed (decision 0037); "" for none.
		Setup *string `json:"setup"`
		// DailySnapshots: a snapshot a day, the last 7 kept (decision 0039).
		DailySnapshots *bool `json:"daily_snapshots"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if req.Startup != nil {
		cmd := strings.TrimSpace(strings.ReplaceAll(*req.Startup, "\r\n", "\n"))
		switch {
		case len(cmd) > maxStartup:
			fail(w, 400, fmt.Sprintf("a startup command is at most %d characters: put a longer one in a script, and start that", maxStartup))
			return
		case strings.ContainsRune(cmd, 0):
			fail(w, 400, "a startup command can't hold a NUL character")
			return
		}
		if cmd != v.startup && !s.setStartup(w, v, cmd, u) {
			return
		}
	}
	if req.Setup != nil {
		script := strings.TrimSpace(strings.ReplaceAll(*req.Setup, "\r\n", "\n"))
		if err := checkSetup(script); err != nil {
			fail(w, 400, err.Error())
			return
		}
		if script != v.setup && !s.setSetup(w, v, script, u) {
			return
		}
	}
	if req.DailySnapshots != nil && *req.DailySnapshots != v.dailySnapshots {
		if *req.DailySnapshots && s.copies == nil {
			fail(w, 409, "this platform keeps no copies of VPS disks, so it can't keep snapshots")
			return
		}
		what := "daily snapshots turned off by " + u.Email + ": those taken stay until deleted"
		if *req.DailySnapshots {
			what = fmt.Sprintf("daily snapshots turned on by %s: one a day, the last %d kept", u.Email, keepDaily)
		}
		tx, err := s.db.Begin()
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		defer tx.Rollback()
		now := nowMS()
		tx.Exec(`UPDATE vps SET daily_snapshots = ?, updated_at = ? WHERE id = ?`, *req.DailySnapshots, now, v.id)
		vpsEvent(tx, v.id, what, now)
		if err := tx.Commit(); err != nil {
			fail(w, 500, err.Error())
			return
		}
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
