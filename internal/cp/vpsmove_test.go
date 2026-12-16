package cp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// A planned move (decision 0024): its owner moves a running VPS to another
// machine. Its machine is told to drain it (stop, last copy); once that copy
// is the newest, it moves there, restored from that copy, losing nothing.
// It can be cancelled until then, and is called off after an hour.
func TestVPSPlannedMove(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	var e struct{ Error string }
	if code := g.carol.do("POST", "/api/v1/vps/box/move", nil, &e); code != 409 || !strings.Contains(e.Error, "No other machine has room") {
		t.Fatalf("a move with nowhere to go: %d %q", code, e.Error)
	}
	g.machine("laptop-2")
	b := g.machine("laptop-3")
	if c := g.view().Copies; len(c.MoveOptions) != 2 || c.MachineOnlinePct == 0 || c.MoveOptions[0].OnlinePct == 0 {
		t.Fatalf("where it could move: %+v", c)
	}
	if code := g.carol.do("POST", "/api/v1/vps/box/move", map[string]string{"to": "laptop-9"}, &e); code != 409 || !strings.Contains(e.Error, "laptop-9") {
		t.Fatalf("a move to a machine that isn't there: %d %q", code, e.Error)
	}

	// Asked, to laptop-3: its machine drains it; a second ask is refused.
	if code := g.carol.do("POST", "/api/v1/vps/box/move", map[string]string{"to": "laptop-3"}, nil); code != 200 {
		t.Fatalf("move: %d", code)
	}
	if c := g.view().Copies; c.MovingTo != "laptop-3" || c.MovingSince == 0 || len(c.MoveOptions) != 0 {
		t.Fatalf("moving: %+v", c)
	}
	if sp, _ := vpsSpecOf(g.running(a, 1), "box"); !sp.Drain {
		t.Fatalf("its machine isn't told to drain it: %+v", sp)
	}
	if code := g.carol.do("POST", "/api/v1/vps/box/move", nil, &e); code != 409 || !strings.Contains(e.Error, "moving already") {
		t.Fatalf("a second move: %d %q", code, e.Error)
	}
	// Cancelled: it runs on.
	if code := g.carol.do("DELETE", "/api/v1/vps/box/move", nil, nil); code != 200 {
		t.Fatalf("cancel: %d", code)
	}
	if sp, _ := vpsSpecOf(g.running(a, 1), "box"); sp.Drain || g.view().Copies.MovingTo != "" {
		t.Fatalf("cancelled, still draining: %+v", sp)
	}

	// Asked again.
	if code := g.carol.do("POST", "/api/v1/vps/box/move", map[string]string{"to": "laptop-3"}, nil); code != 200 {
		t.Fatalf("move again: %d", code)
	}
	// Stopped, its last copy sent: but a report about an older copy isn't enough.
	g.copy(a, 1)
	stopped := proto.VPSReport{ID: g.id, Generation: 1, State: proto.VPSStopped, Drained: true, DrainedSeq: 1}
	g.sync(a, stopped)
	g.s.assignOnce()
	if v := g.view(); v.Machine != "laptop-1" {
		t.Fatalf("moved on a copy that isn't the newest: %+v", v)
	}
	stopped.DrainedSeq = 2
	g.sync(a, stopped)
	g.s.assignOnce()
	v := g.view()
	if v.Machine == "laptop-1" || v.Status != vpsCreating || v.Copies.MovingTo != "" || v.Copies.Continues {
		t.Fatalf("drained, not moved: %+v", v)
	}
	if gen, _, ok := g.leftover(a); !ok || gen != 1 {
		t.Fatal("its old disk isn't kept as a leftover")
	}
	if g.events("sent everything it had saved, so nothing is lost") != 1 {
		t.Fatalf("events: %+v", v.Events)
	}
	if v.Machine != "laptop-3" {
		t.Fatalf("not on the machine it was asked to go to: %s", v.Machine)
	}
	if sp, _ := vpsSpecOf(g.sync(b), "box"); sp.Generation != 2 || sp.CopySeq != 2 || sp.Drain {
		t.Fatalf("the new machine's spec: %+v", sp)
	}
	if d := g.sync(a); len(d.VPS) != 0 {
		t.Fatalf("the old machine still keeps it: %+v", d.VPS)
	}
}

// A planned move that doesn't finish within an hour is called off, and a
// machine that goes offline meanwhile is moved as any offline machine is.
func TestVPSPlannedMoveCalledOff(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	g.machine("laptop-2")
	if code := g.carol.do("POST", "/api/v1/vps/box/move", nil, nil); code != 200 {
		t.Fatalf("move: %d", code)
	}
	g.s.db.Exec(`UPDATE vps SET move_asked_at = ? WHERE id = ?`, nowMS()-2*time.Hour.Milliseconds(), g.id)
	g.s.assignOnce()
	if v := g.view(); v.Copies.MovingTo != "" || g.events("called off") != 1 {
		t.Fatalf("not called off: %+v", v.Copies)
	}
	if sp, _ := vpsSpecOf(g.running(a, 1), "box"); sp.Drain {
		t.Fatal("still draining after the move was called off")
	}
	// Asked again, then its machine goes offline: the offline move takes over.
	g.carol.do("POST", "/api/v1/vps/box/move", nil, nil)
	g.offline(a)
	g.s.assignOnce()
	if v := g.view(); v.Machine != "laptop-2" || v.Copies.MovingTo != "" {
		t.Fatalf("offline while moving: %+v", v)
	}
}

// A machine's owner moves its VPSs away before switching it off (decision
// 0041): each becomes a planned move to a machine with room, after a warning
// its programs read in their metadata; the VPS's owner can start it at once;
// when the warning time is up, its machine drains it.
func TestVPSWarnedMove(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	g.machine("laptop-2")
	dave := newDesktop(t, g.base)
	signup(t, dave, "dave@example.com", roleProvider, "")
	if code := dave.do("POST", "/api/v1/machines/"+a.id+"/move-vps", nil, nil); code != 404 {
		t.Fatalf("someone else's machine: %d", code)
	}
	var out struct {
		VPS []moveResult `json:"vps"`
	}
	if code := g.bob.do("POST", "/api/v1/machines/"+a.id+"/move-vps", nil, &out); code != 200 || len(out.VPS) != 1 ||
		out.VPS[0].To != "laptop-2" || out.VPS[0].At < nowMS()+moveWarning.Milliseconds()-5000 {
		t.Fatalf("move away: %d %+v", code, out)
	}
	at := out.VPS[0].At
	sp, _ := vpsSpecOf(g.running(a, 1), "box")
	var meta vpsMetadata
	json.Unmarshal(sp.Metadata, &meta)
	if sp.Drain || meta.Maintenance == nil || meta.Maintenance.Kind != "planned_move" ||
		meta.Maintenance.At != time.UnixMilli(at).UTC().Format(time.RFC3339) {
		t.Fatalf("before its time: drain %v, metadata %s", sp.Drain, sp.Metadata)
	}
	if c := g.view().Copies; c.MovingTo != "laptop-2" || c.MoveStartsAt != at {
		t.Fatalf("its page: %+v", c)
	}
	if g.events("asked by the owner of laptop-1") != 1 || g.events("bob@example.com") != 0 {
		t.Fatal("its activity should say the machine's owner asked, not who they are")
	}
	out.VPS = nil
	if g.bob.do("POST", "/api/v1/machines/"+a.id+"/move-vps", nil, &out); len(out.VPS) != 1 || out.VPS[0].Why != "it is moving already" {
		t.Fatalf("asked twice: %+v", out)
	}
	// Its owner starts it now.
	if code := g.carol.do("POST", "/api/v1/vps/box/move", nil, nil); code != 200 {
		t.Fatalf("move now: %d", code)
	}
	if sp, _ := vpsSpecOf(g.running(a, 1), "box"); !sp.Drain {
		t.Fatalf("not drained when its owner said now: %+v", sp)
	}
	// Called off, asked again, and this time its time comes.
	g.carol.do("DELETE", "/api/v1/vps/box/move", nil, nil)
	g.bob.do("POST", "/api/v1/machines/"+a.id+"/move-vps", nil, nil)
	if sp, _ := vpsSpecOf(g.running(a, 1), "box"); sp.Drain {
		t.Fatal("drained before its time")
	}
	g.s.db.Exec(`UPDATE vps SET move_at = ? WHERE id = ?`, nowMS()-1000, g.id)
	g.s.finishMoves(nowMS())
	if sp, _ := vpsSpecOf(g.running(a, 1), "box"); !sp.Drain {
		t.Fatalf("not drained when its time came: %+v", sp)
	}
}
