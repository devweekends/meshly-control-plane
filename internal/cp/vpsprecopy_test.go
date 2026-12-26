package cp

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// syncAhead is a check-in from an agent that copies a VPS first, ahead of a
// planned move to it (decision 0054), with what it says about those copies.
func (g *stayRig) syncAhead(a *agentClient, roomMB int, ahead []proto.VPSPrefetchReport, reps ...proto.VPSReport) proto.SyncResponse {
	if roomMB == 0 {
		roomMB = 100_000
	}
	d, _ := a.sync(proto.SyncRequest{VPS: reps, VPSPrefetch: ahead, Host: proto.HostReport{MemTotalMB: 8000, MemAvailMB: 6000,
		FreeCPUMilli: 4000, FreeMemMB: 4000, HWCPUMilli: 8000, HWMemMB: 16000, VPSStore: true, VPSRoomMB: roomMB, VPSSetAside: true,
		VPSCan: []string{proto.VPSCanPrecopy}}})
	return d
}

func (g *stayRig) holds(seq int64, doing string) []proto.VPSPrefetchReport {
	return []proto.VPSPrefetchReport{{ID: g.id, Generation: 1, Seq: seq, Doing: doing}}
}

func (g *stayRig) drain(a *agentClient) bool {
	sp, _ := vpsSpecOf(g.running(a, 1), "box")
	return sp.Drain
}

// Decision 0054: a planned move to a machine whose agent copies first. The
// VPS runs on while that machine fetches its newest copy, and catches up with
// the copies it sends meanwhile; it stops only once that machine holds the
// newest, and the move then needs only what the last copy changed.
func TestVPSPlannedMoveCopiesFirst(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	b := g.machine("laptop-2")
	g.syncAhead(b, 0, nil)
	c := g.machine("laptop-3") // an agent that doesn't copy first

	if code := g.carol.do("POST", "/api/v1/vps/box/move", map[string]string{"to": "laptop-2"}, nil); code != 200 {
		t.Fatalf("move: %d", code)
	}
	if g.drain(a) {
		t.Fatal("it stops before its new machine has copied it")
	}
	if cp := g.view().Copies; cp.MovingTo != "laptop-2" || !cp.MoveCopying || cp.MoveCopied != 0 {
		t.Fatalf("its page while copying first: %+v", cp)
	}
	if g.events("copies its disk first, while it runs on") != 1 {
		t.Fatalf("events: %+v", g.view().Events)
	}
	d := g.syncAhead(b, 0, nil)
	if len(d.VPSPrefetch) != 1 {
		t.Fatalf("what laptop-2 fetches ahead: %+v", d.VPSPrefetch)
	}
	if p := d.VPSPrefetch[0]; p.ID != g.id || p.Name != "box" || p.Generation != 1 || p.CopySeq != 1 || p.CopyKey == "" || p.DiskMB == 0 {
		t.Fatalf("what laptop-2 fetches ahead: %+v", p)
	}
	if d := g.sync(c); len(d.VPSPrefetch) != 0 {
		t.Fatalf("laptop-3 fetches: %+v", d.VPSPrefetch)
	}

	// laptop-2 reads its copies at its generation; laptop-3 doesn't; neither
	// writes them.
	mp := b.copyMapOf(g.id, 1)
	if mp.Seq != 1 || len(mp.Packs) != 1 {
		t.Fatalf("the map laptop-2 reads: %+v", mp)
	}
	pack := fmt.Sprintf(proto.VPSPackPath, g.id, strconv.FormatInt(mp.Packs[0].Pack, 10)) + "?generation=1"
	if code, body := b.copyCall("GET", pack, nil); code != 200 || string(body) != "pack" {
		t.Fatalf("a pack laptop-2 reads: %d %q", code, body)
	}
	if code, _ := c.copyCall("GET", pack, nil); code != 409 {
		t.Fatalf("a pack laptop-3 reads: %d", code)
	}
	if code, _ := c.copyCall("GET", fmt.Sprintf(proto.VPSCopyPath, g.id)+"?generation=1", nil); code != 409 {
		t.Fatalf("the map laptop-3 reads: %d", code)
	}
	if code, _ := b.putPack(g.id, 1, "9-0", []byte("not its own")); code != 409 {
		t.Fatalf("laptop-2 sends a pack of a VPS it doesn't keep: %d", code)
	}

	// laptop-1 sends copy 2 meanwhile, and laptop-2 holds copy 1: not yet.
	g.copy(a, 1)
	g.syncAhead(b, 0, g.holds(1, "3.0 MB of 12 MB (25%)"))
	g.syncAhead(c, 0, []proto.VPSPrefetchReport{{ID: g.id, Generation: 1, Seq: 99}}) // not its move: ignored
	g.s.assignOnce()
	if g.drain(a) {
		t.Fatal("it stops with laptop-2 a copy behind")
	}
	if cp := g.view().Copies; cp.MoveCopied != 1 || cp.MoveProgress != "3.0 MB of 12 MB (25%)" {
		t.Fatalf("its page: %+v", cp)
	}
	// It holds copy 2, the newest: laptop-1 stops it and sends what changed.
	g.syncAhead(b, 0, g.holds(2, ""))
	g.s.assignOnce()
	if !g.drain(a) {
		t.Fatal("it doesn't stop once laptop-2 holds its newest copy")
	}
	if g.events("laptop-2 holds its disk as it was at copy 2") != 1 {
		t.Fatalf("events: %+v", g.view().Events)
	}
	if d := g.syncAhead(b, 0, nil); len(d.VPSPrefetch) != 0 {
		t.Fatalf("still fetched ahead while it stops: %+v", d.VPSPrefetch)
	}
	if code, _ := b.copyCall("GET", pack, nil); code != 409 {
		t.Fatalf("laptop-2 reads its packs while it stops: %d", code)
	}
	if cp := g.view().Copies; cp.MovingTo != "laptop-2" || cp.MoveCopying {
		t.Fatalf("its page while it stops: %+v", cp)
	}

	// Its last copy: then it moves, and starts on laptop-2 from that copy.
	g.copy(a, 1)
	g.sync(a, proto.VPSReport{ID: g.id, Generation: 1, State: proto.VPSStopped, Drained: true, DrainedSeq: 3})
	g.s.assignOnce()
	if v := g.view(); v.Machine != "laptop-2" || v.Copies.MovingTo != "" || v.Copies.MoveCopying {
		t.Fatalf("after the move: %+v", v)
	}
	if sp, _ := vpsSpecOf(g.syncAhead(b, 0, nil), "box"); sp.Generation != 2 || sp.CopySeq != 3 || sp.Drain {
		t.Fatalf("laptop-2's spec: %+v", sp)
	}
}

// One copy behind is near enough after precopyNear; after precopyMax it stops
// however far its new machine got; a move called off stops the fetching, and
// plannedMoveMax counts from when it stopped.
func TestVPSCopyFirstNearEnoughAndLongEnough(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	b := g.machine("laptop-2")
	g.syncAhead(b, 0, nil)
	if code := g.carol.do("POST", "/api/v1/vps/box/move", nil, nil); code != 200 {
		t.Fatalf("move: %d", code)
	}
	g.copy(a, 1)
	g.syncAhead(b, 0, g.holds(1, ""))
	g.s.finishMoves(nowMS())
	if g.drain(a) {
		t.Fatal("it stops at once with laptop-2 a copy behind")
	}
	g.s.db.Exec(`UPDATE vps SET move_asked_at = ? WHERE id = ?`, nowMS()-precopyNear.Milliseconds()-1000, g.id)
	g.s.finishMoves(nowMS())
	if !g.drain(a) || g.events("holds its disk as it was at copy 1") != 1 {
		t.Fatalf("a copy behind for an hour: drain %v, events %+v", g.drain(a), g.view().Events)
	}
	// plannedMoveMax counts from when it stopped: not called off now.
	g.s.finishMoves(nowMS())
	if g.view().Copies.MovingTo != "laptop-2" {
		t.Fatal("called off as soon as it stopped")
	}

	// Called off: laptop-2 stops fetching it.
	if code := g.carol.do("DELETE", "/api/v1/vps/box/move", nil, nil); code != 200 {
		t.Fatalf("cancel: %d", code)
	}
	if d := g.syncAhead(b, 0, nil); len(d.VPSPrefetch) != 0 || g.drain(a) {
		t.Fatalf("called off, still fetched: %+v", d.VPSPrefetch)
	}
	// Asked again; laptop-2 fetches nothing in 6 hours: it stops anyway.
	if code := g.carol.do("POST", "/api/v1/vps/box/move", nil, nil); code != 200 {
		t.Fatalf("move again: %d", code)
	}
	if !g.view().Copies.MoveCopying {
		t.Fatal("asked again, not copying first")
	}
	g.s.db.Exec(`UPDATE vps SET move_asked_at = ? WHERE id = ?`, nowMS()-precopyMax.Milliseconds()-1000, g.id)
	g.s.finishMoves(nowMS())
	if !g.drain(a) || g.events("first took 6h") != 1 {
		t.Fatalf("after 6 hours: drain %v, events %+v", g.drain(a), g.view().Events)
	}
}

// The disk of a VPS that copies first to a machine is counted against that
// machine's room from the start, so it isn't given away meanwhile.
func TestVPSCopyFirstHoldsItsRoom(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	var v vpsPlace
	g.s.db.QueryRow(`SELECT id, name, COALESCE(org_id, ''), cpu_milli, mem_mb, disk_mb, copy_seq, written_gen FROM vps WHERE id = ?`, g.id).
		Scan(&v.id, &v.name, &v.orgID, &v.cpu, &v.mem, &v.disk, &v.copySeq, &v.writtenGen)
	b := g.machine("laptop-2")
	g.syncAhead(b, v.disk+100, nil) // room for one disk of its size
	if code := g.carol.do("POST", "/api/v1/vps/box/move", nil, nil); code != 200 {
		t.Fatalf("move: %d", code)
	}
	on := func(fit []vpsTarget) bool {
		for _, f := range fit {
			if f.ID == b.id {
				return true
			}
		}
		return false
	}
	other := v
	other.id, other.name, other.copySeq, other.writtenGen = "v-other", "other", 0, 0
	if fit, err := vpsTargets(g.s.db, other, a.id, nowMS()); err != nil || on(fit) {
		t.Fatalf("another VPS of its size may go to laptop-2: %v", err)
	}
	if fit, err := vpsTargets(g.s.db, v, a.id, nowMS()); err != nil || !on(fit) {
		t.Fatalf("its own room on laptop-2 is counted twice: %v", err)
	}
}

// O-5 in the VPS move test of 2026-12-25: a VPS its machine can't start, and
// of which that machine saved nothing, moves to another machine by itself
// after failMoveAfter, losing nothing; at most failMovesMax times in a row.
// Its owner can move it at once.
func TestVPSFailingMovesByItself(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	b := g.machine("laptop-2")
	g.offline(a)
	g.s.assignOnce()
	if v := g.view(); v.Machine != "laptop-2" {
		t.Fatalf("not moved off laptop-1: %+v", v)
	}
	failing := func(m *agentClient, gen int64, since time.Duration) {
		g.sync(m, proto.VPSReport{ID: g.id, Generation: gen, State: proto.VPSFailed, Error: "creating: restoring its newest copy: no space left on device",
			FailingSince: nowMS() - since.Milliseconds()})
	}
	failing(b, 2, 5*time.Minute)
	c := g.machine("laptop-3")
	g.s.assignOnce()
	if v := g.view(); v.Machine != "laptop-2" || v.Status != vpsFailed {
		t.Fatalf("moved after 5 minutes: %+v", v)
	}
	failing(b, 2, 11*time.Minute)
	g.s.assignOnce()
	v := g.view()
	if v.Machine != "laptop-3" || v.Status != vpsCreating {
		t.Fatalf("failing 11 minutes, not moved: %+v", v)
	}
	if g.events("laptop-2 couldn't start it for 11m0s") != 1 || g.events("Nothing is lost") == 0 {
		t.Fatalf("events: %+v", v.Events)
	}
	var moves int
	g.s.db.QueryRow(`SELECT fail_moves FROM vps WHERE id = ?`, g.id).Scan(&moves)
	if gen, _ := g.generation(); gen != 3 || moves != 1 {
		t.Fatalf("generation %d, %d moves for failing", gen, moves)
	}
	if sp, _ := vpsSpecOf(g.sync(c), "box"); sp.Generation != 3 || sp.CopySeq != 1 {
		t.Fatalf("laptop-3's spec: %+v", sp)
	}

	// After failMovesMax of them it stays, for its owner to see to.
	g.s.db.Exec(`UPDATE vps SET fail_moves = ? WHERE id = ?`, failMovesMax, g.id)
	failing(c, 3, 30*time.Minute)
	g.s.assignOnce()
	if v := g.view(); v.Machine != "laptop-3" {
		t.Fatalf("moved again after %d moves: %+v", failMovesMax, v)
	}
	// Its owner moves it: at once, from its copy, as laptop-3 saved nothing.
	if code := g.carol.do("POST", "/api/v1/vps/box/move", nil, nil); code != 200 {
		t.Fatalf("its owner's move: %d", code)
	}
	if v := g.view(); v.Machine == "laptop-3" || v.Status != vpsCreating {
		t.Fatalf("after its owner's move: %+v", v)
	}
	if g.events("moved by carol@example.com: laptop-3 couldn't start it") != 1 {
		t.Fatalf("events: %+v", g.view().Events)
	}
	// It runs: moves for failing start over.
	gen, _ := g.generation()
	var m *agentClient
	for _, x := range []*agentClient{a, b} {
		if x.machineName(g.s) == g.view().Machine {
			m = x
		}
	}
	g.sync(m, proto.VPSReport{ID: g.id, Generation: gen, State: proto.VPSRunning})
	g.s.db.QueryRow(`SELECT fail_moves FROM vps WHERE id = ?`, g.id).Scan(&moves)
	if moves != 0 {
		t.Fatalf("running, %d moves for failing", moves)
	}
}

// A failed VPS whose machine saved some of it doesn't move by itself: moving
// it from its copy would lose that. Its owner's move is a planned one: its
// machine sends what it saved first, with no copying ahead (it is down).
func TestVPSFailedThatSavedMovesPlanned(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	b := g.machine("laptop-2")
	g.syncAhead(b, 0, nil)
	failed := proto.VPSReport{ID: g.id, Generation: 1, State: proto.VPSFailed, Error: "starting: exit status 125",
		FailingSince: nowMS() - time.Hour.Milliseconds()}
	g.sync(a, failed)
	g.s.assignOnce()
	if v := g.view(); v.Machine != "laptop-1" {
		t.Fatalf("moved from its copy, losing what laptop-1 saved: %+v", v)
	}
	if code := g.carol.do("POST", "/api/v1/vps/box/move", nil, nil); code != 200 {
		t.Fatalf("its owner's move: %d", code)
	}
	if cp := g.view().Copies; cp.MovingTo != "laptop-2" || cp.MoveCopying {
		t.Fatalf("its page: %+v", cp)
	}
	if sp, _ := vpsSpecOf(g.sync(a, failed), "box"); !sp.Drain {
		t.Fatalf("laptop-1 isn't told to send what it saved: %+v", sp)
	}
	if d := g.syncAhead(b, 0, nil); len(d.VPSPrefetch) != 0 {
		t.Fatalf("fetched ahead for a VPS that is down: %+v", d.VPSPrefetch)
	}
}
