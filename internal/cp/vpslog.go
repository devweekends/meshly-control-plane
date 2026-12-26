package cp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// VPS write log (decision 0022): between photos, a VPS's machine sends what
// its disk was written in batches of a few seconds, each the newest bytes of
// every block written in it, sealed with the VPS's key. A batch is kept only
// if it comes from the machine that keeps the VPS now (its generation, as
// for copies) and follows the hub's newest record with nothing missing, so
// that the newest copy plus the batches after it, applied in order, is
// always the disk as it was at some flush: a restore never gets half a
// history. A new photo holds the log up to its log_seq; batches it holds
// are then unused and deleted a while later.

// logBatchMax is the most a batch may weigh, sealed.
const logBatchMax = 48 << 20

// handleVPSLog keeps one batch of a VPS's write log.
func (s *Server) handleVPSLog(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.copyMachine(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	from, err1 := strconv.ParseInt(q.Get("from"), 10, 64)
	to, err2 := strconv.ParseInt(q.Get("to"), 10, 64)
	if err1 != nil || err2 != nil || from < 1 || to < from {
		fail(w, 400, "a batch needs from and to, its first and last record")
		return
	}
	v, code, msg := copyTargetOf(s.db, machine, r.PathValue("id"), q.Get("generation"), false)
	if code != 0 {
		writeJSON(w, code, proto.VPSLogAnswer{Error: msg})
		return
	}
	var logSeq int64
	s.db.QueryRow(`SELECT log_seq FROM vps WHERE id = ?`, v.id).Scan(&logSeq)
	if a, code := logAnswer(v, logSeq, from, to); code != 0 {
		writeJSON(w, code, a)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, logBatchMax))
	if err != nil {
		fail(w, 413, "a batch is at most 48 MB")
		return
	}
	var nonce [6]byte
	rand.Read(nonce[:])
	key := fmt.Sprintf("vps/%s/%d/log/%d-%d-%s.batch", v.id, v.generation, from, to, hex.EncodeToString(nonce[:]))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	// Stored before the row is locked: a slow store holds up nothing else.
	if err := s.copies.Put(ctx, key, body); err != nil {
		log.Printf("vps %s: keeping a log batch: %v", v.id, err)
		fail(w, 502, "the copies' store didn't take it: try again")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	now := nowMS()
	// Again, under the row's lock: a move or another batch may have come.
	var a proto.VPSLogAnswer
	if v, code, msg = copyTargetOf(tx, machine, v.id, q.Get("generation"), true); code != 0 {
		a = proto.VPSLogAnswer{Error: msg}
	} else {
		tx.QueryRow(`SELECT log_seq FROM vps WHERE id = ?`, v.id).Scan(&logSeq)
		a, code = logAnswer(v, logSeq, from, to)
	}
	if code != 0 || a.LogSeq >= to {
		// Refused, or a retry of one kept meanwhile: the object goes.
		tx.Exec(`INSERT INTO vps_log(vps_id, generation, from_seq, to_seq, key, bytes, created_at, unused_at) VALUES(?,?,?,?,?,?,?,?)`,
			v.id, v.generation, from, to, key, len(body), now, now)
		tx.Commit()
		if code == 0 {
			code = 200
		}
		writeJSON(w, code, a)
		return
	}
	if _, err := tx.Exec(`INSERT INTO vps_log(vps_id, generation, from_seq, to_seq, key, bytes, created_at) VALUES(?,?,?,?,?,?,?)`,
		v.id, v.generation, from, to, key, len(body), now); err != nil {
		fail(w, 500, err.Error())
		return
	}
	// written_gen: this placement sent the newest batch (decision 0023).
	if _, err := tx.Exec(`UPDATE vps SET log_seq = ?, logged_at = ?, written_gen = ? WHERE id = ?`, to, now, v.generation, v.id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, proto.VPSLogAnswer{LogSeq: to})
}

// logAnswer says whether a batch from..to can follow the hub's newest
// record logSeq: a non-zero code refuses it; an answer with LogSeq >= to
// says the hub has it all already (a retry).
func logAnswer(v copyTarget, logSeq, from, to int64) (proto.VPSLogAnswer, int) {
	switch {
	case v.copySeq == 0:
		return proto.VPSLogAnswer{Error: "base", LogSeq: logSeq}, 409 // a log needs a photo under it
	case to <= logSeq:
		return proto.VPSLogAnswer{LogSeq: logSeq}, 0
	case from > logSeq+1:
		return proto.VPSLogAnswer{Error: "gap", LogSeq: logSeq}, 409
	}
	return proto.VPSLogAnswer{LogSeq: logSeq}, 0
}

// logAfter is the batches a restore applies after a copy that holds the log
// up to after: those that reach past it, in order, as far as they follow on
// from each other with nothing missing.
func logAfter(q querier, id string, after int64) ([]proto.VPSLogRef, error) {
	rows, err := q.Query(`SELECT id, from_seq, to_seq FROM vps_log WHERE vps_id = ? AND unused_at = 0 AND to_seq > ?
ORDER BY from_seq, to_seq DESC`, id, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.VPSLogRef
	end := after
	for rows.Next() {
		var b proto.VPSLogRef
		if err := rows.Scan(&b.ID, &b.From, &b.To); err != nil {
			return nil, err
		}
		if b.To <= end {
			continue // covered by one before it
		}
		if b.From > end+1 {
			log.Printf("vps %s: its log is missing records %d..%d: a restore stops at %d", id, end+1, b.From-1, end)
			break
		}
		out = append(out, b)
		end = b.To
	}
	return out, rows.Err()
}

// handleVPSLogBatch hands a restore one batch, as it was sent (sealed).
func (s *Server) handleVPSLogBatch(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.copyMachine(w, r)
	if !ok {
		return
	}
	v, code, msg := copyTargetOf(s.db, machine, r.PathValue("id"), r.URL.Query().Get("generation"), false)
	if code != 0 {
		writeJSON(w, code, proto.VPSLogAnswer{Error: msg})
		return
	}
	var key string
	if err := s.db.QueryRow(`SELECT key FROM vps_log WHERE id = ? AND vps_id = ?`, r.PathValue("batch"), v.id).Scan(&key); err != nil {
		fail(w, 404, "no such batch")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	b, err := s.copies.Get(ctx, key)
	if err != nil {
		log.Printf("vps %s: reading log batch %s: %v", v.id, key, err)
		fail(w, 502, "the copies' store didn't give it: try again")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}

// logBatchGrace is how long a batch is kept once a newer copy holds it. A
// restore lists the batches after the copy it restores, and only the
// machine restoring can send a newer copy, so none it needs is marked
// unused while it runs; the grace only covers the moments between. It was
// copyPackGrace (6 hours): the hub kept everything a VPS wrote in the last
// six hours, 4 GB of batches for a VPS of 0.9 GB in the lab (O-3 in the VPS
// move test of 2026-12-25). Packs keep the longer grace: a planned move's
// target fetches them while the VPS runs on and sends newer copies
// (decision 0054).
const logBatchGrace = 30 * time.Minute

// logCleanup marks unused the batches the newest copy of each VPS holds
// (deleted after logBatchGrace), and deletes those of deleted VPSs at once,
// as their packs are: nothing can restore those any more.
func (s *Server) logCleanup(now int64) {
	s.db.Exec(`UPDATE vps_log SET unused_at = 1 WHERE vps_id IN (SELECT id FROM vps WHERE state = 'deleted') AND unused_at <> 1`)
	s.db.Exec(`UPDATE vps_log l SET unused_at = ? FROM vps v WHERE l.vps_id = v.id AND l.unused_at = 0
  AND l.to_seq <= (SELECT COALESCE(MAX(p.log_seq), 0) FROM vps_photos p WHERE p.vps_id = v.id AND p.seq = v.copy_seq)`, now)
	rows, err := s.db.Query(`SELECT id, key FROM vps_log WHERE unused_at > 0 AND unused_at < ?`, now-logBatchGrace.Milliseconds())
	if err != nil {
		return
	}
	type gone struct {
		id  int64
		key string
	}
	var old []gone
	for rows.Next() {
		var g gone
		if rows.Scan(&g.id, &g.key) == nil {
			old = append(old, g)
		}
	}
	rows.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, g := range old {
		if err := s.copies.Delete(ctx, g.key); err != nil {
			log.Printf("vps log: deleting %s: %v", g.key, err)
			continue
		}
		s.db.Exec(`DELETE FROM vps_log WHERE id = ?`, g.id)
	}
}
