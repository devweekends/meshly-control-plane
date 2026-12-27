package cp

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func (a *agentClient) sendLog(vps string, gen, from, to int64, body []byte) (int, proto.VPSLogAnswer) {
	code, b := a.copyCall("POST", fmt.Sprintf(proto.VPSLogPath, vps)+fmt.Sprintf("?generation=%d&from=%d&to=%d", gen, from, to), body)
	var ans proto.VPSLogAnswer
	json.Unmarshal(b, &ans)
	return code, ans
}

func (a *agentClient) copyMapOf(vps string, gen int64) proto.VPSCopyMap {
	code, b := a.copyCall("GET", fmt.Sprintf(proto.VPSCopyPath, vps)+fmt.Sprintf("?generation=%d", gen), nil)
	if code != 200 {
		a.t.Fatalf("copy map: %d %s", code, b)
	}
	var m proto.VPSCopyMap
	json.Unmarshal(b, &m)
	return m
}

// The write log: batches follow the newest copy with nothing missing, only
// from the machine that keeps the VPS; a retry is harmless; a restore gets
// the copy and the batches after it; a photo that holds the log moves it on
// and the batches it holds are cleaned up.
func TestVPSLog(t *testing.T) {
	dir := t.TempDir()
	s, base := newTestServerWith(t, func(c *Config) { c.Copies.URL = dir })
	signup(t, newWeb(t, base), "admin@example.com", roleConsumer, "")
	bob := newDesktop(t, base)
	signup(t, bob, "bob@example.com", roleProvider, "")
	_, k1 := promise(t, bob, "laptop-1")
	_, k2 := promise(t, bob, "laptop-2")
	m1, m2 := enroll(t, base, k1, "laptop-1"), enroll(t, base, k2, "laptop-2")
	m1.sync(proto.SyncRequest{})
	m2.sync(proto.SyncRequest{})
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box"}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	s.assignOnce()
	v, _ := vpsOf(t, carol, "box")
	a, b := m1, m2
	if v.Machine == "laptop-2" {
		a, b = m2, m1
	}
	var id string
	s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)
	a.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning}}})

	// No log before a photo to build on.
	if code, ans := a.sendLog(id, 1, 1, 3, []byte("early")); code != 409 || ans.Error != "base" {
		t.Fatalf("a batch before any copy: %d %+v", code, ans)
	}
	_, p1 := a.putPack(id, 1, "1-0", []byte("pack one"))
	if code, _ := a.commitCopy(id, proto.VPSCopy{Generation: 1, Seq: 1, Full: true, LogSeq: 10,
		Packs: []proto.VPSPackRef{{Pack: p1.PackID, Blocks: []int64{0}}}}); code != 200 {
		t.Fatalf("first copy: %d", code)
	}
	// The photo held records up to 10: the log goes on from 11.
	if code, ans := a.sendLog(id, 1, 12, 20, []byte("gap")); code != 409 || ans.Error != "gap" || ans.LogSeq != 10 {
		t.Fatalf("a batch with a gap: %d %+v", code, ans)
	}
	if code, ans := a.sendLog(id, 1, 11, 20, []byte("batch 11-20")); code != 200 || ans.LogSeq != 20 {
		t.Fatalf("a batch: %d %+v", code, ans)
	}
	// A retry (the answer was lost): taken as done, nothing doubled.
	if code, ans := a.sendLog(id, 1, 11, 20, []byte("batch 11-20")); code != 200 || ans.LogSeq != 20 {
		t.Fatalf("a retry: %d %+v", code, ans)
	}
	// One that overlaps what the hub has: it goes on from the end.
	if code, ans := a.sendLog(id, 1, 15, 30, []byte("batch 15-30")); code != 200 || ans.LogSeq != 30 {
		t.Fatalf("an overlapping batch: %d %+v", code, ans)
	}
	// Not from the other machine, nor from an old generation.
	if code, ans := b.sendLog(id, 1, 31, 40, []byte("x")); code != 409 || ans.Error != "fenced" {
		t.Fatalf("another machine's batch: %d %+v", code, ans)
	}
	if code, ans := a.sendLog(id, 0, 31, 40, []byte("x")); code != 409 || ans.Error != "fenced" {
		t.Fatalf("an old generation's batch: %d %+v", code, ans)
	}
	var kept int
	s.db.QueryRow(`SELECT COUNT(*) FROM vps_log WHERE vps_id = ? AND unused_at = 0`, id).Scan(&kept)
	if kept != 2 {
		t.Fatalf("%d batches kept, want 2 (the retry isn't one)", kept)
	}

	// A restore: the copy, then the batches after it, in order.
	m := a.copyMapOf(id, 1)
	if m.Seq != 1 || m.LogSeq != 10 || len(m.Log) != 2 || m.Log[0].From != 11 || m.Log[1].To != 30 {
		t.Fatalf("restore map: seq %d log_seq %d log %+v", m.Seq, m.LogSeq, m.Log)
	}
	code, body := a.copyCall("GET", fmt.Sprintf(proto.VPSLogBatchPath, id, m.Log[1].ID)+"?generation=1", nil)
	if code != 200 || string(body) != "batch 15-30" {
		t.Fatalf("reading a batch: %d %q", code, body)
	}
	if code, _ := b.copyCall("GET", fmt.Sprintf(proto.VPSLogBatchPath, id, m.Log[1].ID)+"?generation=1", nil); code != 409 {
		t.Fatalf("another machine read a batch: %d", code)
	}

	// A photo that holds the log up to 25: only the batch reaching past it
	// is needed; the other is marked unused.
	_, p2 := a.putPack(id, 1, "2-0", []byte("pack two"))
	if code, _ := a.commitCopy(id, proto.VPSCopy{Generation: 1, Seq: 2, Base: 1, LogSeq: 25,
		Packs: []proto.VPSPackRef{{Pack: p2.PackID, Blocks: []int64{1}}}}); code != 200 {
		t.Fatalf("second copy: %d", code)
	}
	m = a.copyMapOf(id, 1)
	if m.LogSeq != 25 || len(m.Log) != 1 || m.Log[0].To != 30 {
		t.Fatalf("after a photo at 25: log_seq %d log %+v", m.LogSeq, m.Log)
	}
	s.copiesOnce()
	s.db.QueryRow(`SELECT COUNT(*) FROM vps_log WHERE vps_id = ? AND unused_at = 0`, id).Scan(&kept)
	if kept != 1 {
		t.Fatalf("after the clean-up %d batches are in use, want 1", kept)
	}
	// A photo ahead of the log (after the log was reset) moves it on.
	_, p3 := a.putPack(id, 1, "3-0", []byte("pack three"))
	a.commitCopy(id, proto.VPSCopy{Generation: 1, Seq: 3, Base: 2, LogSeq: 100, Packs: []proto.VPSPackRef{{Pack: p3.PackID, Blocks: []int64{2}}}})
	if code, ans := a.sendLog(id, 1, 101, 110, []byte("after the reset")); code != 200 || ans.LogSeq != 110 {
		t.Fatalf("a batch after a photo ahead of the log: %d %+v", code, ans)
	}
	if m = a.copyMapOf(id, 1); m.LogSeq != 100 || len(m.Log) != 1 || m.Log[0].From != 101 {
		t.Fatalf("restore after the reset: %+v", m)
	}
	// A copy that starts the log over below the hub's newest record: the
	// hub's log goes back to it, and later batches are forgotten (the new log
	// will reuse their numbers).
	_, p4 := a.putPack(id, 1, "4-0", []byte("pack four"))
	if code, _ := a.commitCopy(id, proto.VPSCopy{Generation: 1, Seq: 4, Base: 3, LogSeq: 105, LogReset: true,
		Packs: []proto.VPSPackRef{{Pack: p4.PackID, Blocks: []int64{3}}}}); code != 200 {
		t.Fatalf("a copy with a log reset: %d", code)
	}
	if code, ans := a.sendLog(id, 1, 106, 108, []byte("new log")); code != 200 || ans.LogSeq != 108 {
		t.Fatalf("the new log's first batch, reusing numbers: %d %+v", code, ans)
	}
	if m = a.copyMapOf(id, 1); m.LogSeq != 105 || len(m.Log) != 1 || m.Log[0].From != 106 || m.Log[0].To != 108 {
		t.Fatalf("restore after the log reset: %+v", m)
	}

	// The machine's word on how far behind it is reaches the page; the lag
	// budget reaches the machine.
	a.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning, DiskMode: proto.DiskLog,
		LagMS: 7000, BacklogBytes: 3 << 20, UploadBps: 1 << 20, Throttled: true}}})
	v, _ = vpsOf(t, carol, "box")
	if c := v.Copies; c.Mode != "log" || c.LagMS < 7000 || c.LagMS > 9000 || c.BacklogBytes != 3<<20 || !c.Throttled || c.LagBudget != 300 || c.LoggedAt == 0 {
		t.Fatalf("the page's copies: %+v", c)
	}
	// While the hub is behind, the lag grows from the machine's report: the
	// page adds the time since it (O-6 in the VPS move test of 2026-12-25).
	s.db.Exec(`UPDATE vps SET seen_at = seen_at - 3000 WHERE id = ?`, id)
	if v, _ = vpsOf(t, carol, "box"); v.Copies.LagMS < 10000 || v.Copies.LagMS > 12000 {
		t.Fatalf("the lag 3 s after a report of 7 s: %d ms", v.Copies.LagMS)
	}
	if code := carol.do("PUT", "/api/v1/vps/box/settings", map[string]any{"lag_budget": 5000}, nil); code != 400 {
		t.Fatalf("a lag budget of 5000 s: %d", code)
	}
	if code := carol.do("PUT", "/api/v1/vps/box/settings", map[string]any{"lag_budget": 30}, nil); code != 200 {
		t.Fatalf("a lag budget of 30 s: %d", code)
	}
	d, _ := a.sync(proto.SyncRequest{})
	if sp, _ := vpsSpecOf(d, "box"); sp.LagBudget != 30 || sp.LogSeq != 108 {
		t.Fatalf("the machine's spec: lag budget %d, log_seq %d", sp.LagBudget, sp.LogSeq)
	}

	// Deleted: its batches go at the next clean-up, like its packs, not
	// hours later (nothing can restore it any more).
	carol.do("DELETE", "/api/v1/vps/box", nil, nil)
	a.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, State: proto.VPSRemoved}}})
	s.copiesOnce()
	var left int
	s.db.QueryRow(`SELECT COUNT(*) FROM vps_log WHERE vps_id = ?`, id).Scan(&left)
	if n := batchFiles(dir); left != 0 || n != 0 {
		t.Fatalf("after the VPS was deleted: %d batches listed, %d files", left, n)
	}
}

func batchFiles(dir string) int {
	n := 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(p) == ".batch" {
			n++
		}
		return nil
	})
	return n
}
