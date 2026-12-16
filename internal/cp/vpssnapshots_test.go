package cp

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Snapshots (decision 0039): one is taken from a copy its machine sends at
// once; its packs outlive checkpoints and full copies; an unchanged copy
// answers one too; rolling back makes it the newest copy of a new placement
// on the same machine; deleting one lets its packs go; old agents, limits,
// lateness and the daily schedule.
func TestVPSSnapshots(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("bob-laptop") // its agent predates snapshots
	g.create()
	host := proto.HostReport{MemTotalMB: 8000, MemAvailMB: 6000, FreeCPUMilli: 4000, FreeMemMB: 4000, HWCPUMilli: 8000, HWMemMB: 16000,
		VPSStore: true, VPSRoomMB: 100_000, VPSSetAside: true, VPSCan: []string{proto.VPSCanSnapshot}}
	sync := func(gen int64, state string) proto.SyncResponse {
		t.Helper()
		d, _ := a.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: g.id, Generation: gen, State: state}}, Host: host})
		return d
	}
	seqNow := func() (seq int64) {
		g.s.db.QueryRow(`SELECT copy_seq FROM vps WHERE id = ?`, g.id).Scan(&seq)
		return
	}
	// commit sends a copy from generation gen writing these blocks, one pack
	// each, answering copy-now request now; it gives the packs' ids.
	commit := func(gen int64, full bool, now int64, blocks ...int64) []int64 {
		t.Helper()
		seq := seqNow()
		var refs []proto.VPSPackRef
		var ids []int64
		for i, b := range blocks {
			code, p := a.putPack(g.id, gen, fmt.Sprintf("%d-%d", seq+1, i), []byte(fmt.Sprintf("pack %d %d", seq+1, b)))
			if code != 200 {
				t.Fatalf("pack: %d %+v", code, p)
			}
			refs = append(refs, proto.VPSPackRef{Pack: p.PackID, Blocks: []int64{b}})
			ids = append(ids, p.PackID)
		}
		if code, ans := a.commitCopy(g.id, proto.VPSCopy{Generation: gen, Seq: seq + 1, Base: seq, Full: full, Packs: refs, Now: now}); code != 200 {
			t.Fatalf("copy: %d %+v", code, ans)
		}
		return ids
	}
	unused := func(pack int64) bool {
		var at int64
		g.s.db.QueryRow(`SELECT unused_at FROM vps_packs WHERE id = ?`, pack).Scan(&at)
		return at > 0
	}
	snaps := func() []snapshotView {
		v := g.view()
		if v.Snapshots == nil {
			t.Fatal("no snapshots on its page")
		}
		return v.Snapshots.List
	}
	copyNow := func(d proto.SyncResponse) int64 {
		sp, _ := vpsSpecOf(d, "box")
		return sp.CopyNow
	}

	g.running(a, 1)
	first := commit(1, true, 0, 0, 1) // blocks 0 and 1
	var e struct {
		Error string `json:"error"`
	}
	if code := g.carol.do("POST", "/api/v1/vps/box/snapshots", map[string]any{"name": "before"}, &e); code != 409 || !strings.Contains(e.Error, "older Meshly") {
		t.Fatalf("an old agent: %d %q", code, e.Error)
	}
	sync(1, proto.VPSRunning) // its agent can now
	if code := g.carol.do("POST", "/api/v1/vps/box/snapshots", map[string]any{"name": "  before   the upgrade "}, nil); code != 200 {
		t.Fatalf("take: %d", code)
	}
	if l := snaps(); len(l) != 1 || l[0].State != "pending" || l[0].Name != "before the upgrade" {
		t.Fatalf("pending: %+v", l)
	}
	if n := copyNow(sync(1, proto.VPSRunning)); n != 1 {
		t.Fatalf("copy now asked: %d", n)
	}
	// Its machine answers: the snapshot holds block 0's new pack and block 1's old one.
	answered := commit(1, false, 1, 0)
	l := snaps()
	if len(l) != 1 || l[0].State != "ready" || l[0].TakenAt == 0 {
		t.Fatalf("ready: %+v", l)
	}
	before := l[0].ID
	if n := copyNow(sync(1, proto.VPSRunning)); n != 0 {
		t.Fatalf("copy now still asked: %d", n)
	}

	// Later copies, a checkpoint and a full copy: what the snapshot holds stays.
	later := commit(1, false, 0, 0, 1)
	if err := g.s.checkpoint(g.id); err != nil {
		t.Fatal(err)
	}
	if !unused(first[0]) || unused(first[1]) || unused(answered[0]) || unused(later[0]) || unused(later[1]) {
		t.Fatalf("after a checkpoint: %v %v %v %v %v", unused(first[0]), unused(first[1]), unused(answered[0]), unused(later[0]), unused(later[1]))
	}
	full := commit(1, true, 0, 0)
	if unused(first[1]) || unused(answered[0]) || !unused(later[0]) || !unused(later[1]) || unused(full[0]) {
		t.Fatal("a full copy let a snapshot's packs go, or kept others")
	}

	// An unchanged copy answers a snapshot: it holds the newest copy.
	if code := g.carol.do("POST", "/api/v1/vps/box/snapshots", map[string]any{}, nil); code != 200 {
		t.Fatalf("take again: %d", code)
	}
	seq := seqNow()
	if code, ans := a.commitCopy(g.id, proto.VPSCopy{Generation: 1, Seq: seq, Base: seq, Unchanged: true, Now: 2}); code != 200 {
		t.Fatalf("unchanged: %d %+v", code, ans)
	}
	var same string
	for _, sv := range snaps() {
		if sv.ID != before {
			same = sv.ID
			if sv.State != "ready" {
				t.Fatalf("the unchanged copy's snapshot: %+v", sv)
			}
		}
	}

	// Roll back to the first: a new placement, its newest copy the snapshot.
	var v vpsView
	if code := g.carol.do("POST", "/api/v1/vps/box/snapshots/"+before+"/restore", nil, &v); code != 200 || v.State != vpsCreating {
		t.Fatalf("roll back: %d %s", code, v.State)
	}
	if gen, written := g.generation(); gen != 2 || written != 2 {
		t.Fatalf("generation %d, written by %d", gen, written)
	}
	d := sync(1, proto.VPSRunning) // an old placement's report changes nothing
	sp, _ := vpsSpecOf(d, "box")
	if sp.Generation != 2 || sp.AdoptGen != 2 || sp.CopySeq != seq+1 {
		t.Fatalf("spec after rolling back: %+v", sp)
	}
	mp := a.copyMapOf(g.id, 2)
	got := map[int64]int64{}
	for _, p := range mp.Packs {
		for _, b := range p.Blocks {
			got[b] = p.Pack
		}
	}
	if mp.Seq != seq+1 || len(got) != 2 || got[0] != answered[0] || got[1] != first[1] || len(mp.Log) != 0 {
		t.Fatalf("its copy after rolling back: %+v", mp)
	}
	if code, _ := a.commitCopy(g.id, proto.VPSCopy{Generation: 1, Seq: seq + 1, Base: seq}); code == 200 {
		t.Fatal("the old placement still sent a copy")
	}
	if g.events("rolled back by carol@example.com") != 1 || unused(full[0]) {
		t.Fatal("no word of it in its activity, or the other snapshot's pack went")
	}

	// Deleting the other snapshot lets the pack only it held go.
	if code := g.carol.do("DELETE", "/api/v1/vps/box/snapshots/"+same, nil, nil); code != 200 || !unused(full[0]) || unused(answered[0]) {
		t.Fatalf("delete: %d %v %v", code, unused(full[0]), unused(answered[0]))
	}

	// Seven of one's own at most; failed ones don't count.
	sync(2, proto.VPSRunning)
	for i := 0; i < maxSnapshots-1; i++ {
		g.s.db.Exec(`INSERT INTO vps_snapshots(id, vps_id, name, copy_now, state, created_at) VALUES(?, ?, 'x', 0, 'ready', ?)`,
			fmt.Sprintf("s-fill-%d", i), g.id, nowMS())
	}
	g.s.db.Exec(`INSERT INTO vps_snapshots(id, vps_id, name, copy_now, state, created_at) VALUES('s-failed', ?, 'x', 0, 'failed', ?)`, g.id, nowMS())
	if code := g.carol.do("POST", "/api/v1/vps/box/snapshots", map[string]any{}, &e); code != 409 || !strings.Contains(e.Error, "at most 7") {
		t.Fatalf("an eighth: %d %q", code, e.Error)
	}
	g.s.db.Exec(`DELETE FROM vps_snapshots WHERE id LIKE 's-fill-%'`)

	// One whose copy doesn't come fails.
	g.carol.do("POST", "/api/v1/vps/box/snapshots", map[string]any{"name": "late"}, nil)
	g.s.db.Exec(`UPDATE vps_snapshots SET created_at = ? WHERE name = 'late'`, nowMS()-snapshotWait.Milliseconds()-1000)
	g.s.snapshotsOnce(nowMS())
	var lateState string
	g.s.db.QueryRow(`SELECT state FROM vps_snapshots WHERE name = 'late'`).Scan(&lateState)
	if lateState != "failed" || g.events("snapshot \"late\" failed") != 1 {
		t.Fatalf("a late one: %s", lateState)
	}

	// Daily: one is asked, taken from the copy that answers, and only the last 7 kept.
	if code := g.carol.do("PUT", "/api/v1/vps/box/settings", map[string]any{"daily_snapshots": true}, &v); code != 200 || !v.Snapshots.Daily {
		t.Fatalf("daily on: %d", code)
	}
	g.s.snapshotsOnce(nowMS())
	var dailyID string
	var ask int64
	if err := g.s.db.QueryRow(`SELECT id, copy_now FROM vps_snapshots WHERE daily AND state = 'pending'`).Scan(&dailyID, &ask); err != nil {
		t.Fatalf("no daily snapshot asked: %v", err)
	}
	g.s.snapshotsOnce(nowMS()) // not twice
	var n int
	g.s.db.QueryRow(`SELECT COUNT(*) FROM vps_snapshots WHERE daily`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d daily snapshots asked", n)
	}
	commit(2, false, ask, 1)
	var dailyState string
	g.s.db.QueryRow(`SELECT state FROM vps_snapshots WHERE id = ?`, dailyID).Scan(&dailyState)
	if dailyState != "ready" {
		t.Fatalf("the daily one: %s", dailyState)
	}
	_, cur, _ := currentMap(g.s.db, g.id)
	for i := 0; i < keepDaily; i++ {
		g.s.db.Exec(`INSERT INTO vps_snapshots(id, vps_id, daily, copy_now, state, manifest, created_at, taken_at) VALUES(?, ?, TRUE, 0, 'ready', ?, ?, ?)`,
			fmt.Sprintf("s-old-%d", i), g.id, cur.Encode(), nowMS(), nowMS()-int64(i+1)*time.Hour.Milliseconds())
	}
	g.s.snapshotsOnce(nowMS())
	g.s.db.QueryRow(`SELECT COUNT(*) FROM vps_snapshots WHERE daily AND state = 'ready'`).Scan(&n)
	var oldest int
	g.s.db.QueryRow(`SELECT COUNT(*) FROM vps_snapshots WHERE id = 's-old-6'`).Scan(&oldest)
	if n != keepDaily || oldest != 0 {
		t.Fatalf("%d daily kept (the oldest %d)", n, oldest)
	}

	// A deleted VPS's snapshots go with it.
	g.s.db.Exec(`UPDATE vps SET state = 'deleted' WHERE id = ?`, g.id)
	g.s.copiesOnce()
	g.s.db.QueryRow(`SELECT COUNT(*) FROM vps_snapshots WHERE vps_id = ?`, g.id).Scan(&n)
	if n != 0 {
		t.Fatalf("%d snapshots outlived their VPS", n)
	}
}
