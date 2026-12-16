package cp

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Decision 0023: a VPS moves only to a machine with room; a machine that
// keeps the disk of the placement that saved last continues from it; one
// that keeps an older disk is told it is older.

// stayRig is a platform with copies, Bob's machines and Carol's VPS "box".
type stayRig struct {
	t     *testing.T
	s     *Server
	base  string
	bob   *client
	carol *client
	id    string
}

func newStayRig(t *testing.T) *stayRig {
	dir := t.TempDir()
	s, base := newTestServerWith(t, func(c *Config) { c.Copies.URL = dir })
	signup(t, newWeb(t, base), "admin@example.com", roleConsumer, "")
	g := &stayRig{t: t, s: s, base: base, bob: newDesktop(t, base), carol: newDesktop(t, base)}
	signup(t, g.bob, "bob@example.com", roleProvider, "")
	signup(t, g.carol, "carol@example.com", roleConsumer, "")
	return g
}

// machine enrolls one of Bob's machines; its agent sets older disks aside.
func (g *stayRig) machine(name string) *agentClient {
	_, k := promise(g.t, g.bob, name)
	a := enroll(g.t, g.base, k, name)
	g.sync(a)
	return a
}

// sync is a check-in from a new agent (one that sets older disks aside).
func (g *stayRig) sync(a *agentClient, reps ...proto.VPSReport) proto.SyncResponse {
	d, _ := a.sync(proto.SyncRequest{VPS: reps, Host: proto.HostReport{MemTotalMB: 8000, MemAvailMB: 6000, FreeCPUMilli: 4000,
		FreeMemMB: 4000, HWCPUMilli: 8000, HWMemMB: 16000, VPSStore: true, VPSRoomMB: 100_000, VPSSetAside: true}})
	return d
}

func (g *stayRig) create() {
	if code := g.carol.do("POST", "/api/v1/vps", map[string]any{"name": "box"}, nil); code != 200 {
		g.t.Fatalf("create: %d", code)
	}
	g.s.assignOnce()
	g.s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&g.id)
}

// running reports box running at gen on a.
func (g *stayRig) running(a *agentClient, gen int64) proto.SyncResponse {
	return g.sync(a, proto.VPSReport{ID: g.id, Generation: gen, State: proto.VPSRunning})
}

// copy sends a copy of box from a at gen: the next copy after the hub's newest.
func (g *stayRig) copy(a *agentClient, gen int64) {
	g.t.Helper()
	var seq int64
	g.s.db.QueryRow(`SELECT copy_seq FROM vps WHERE id = ?`, g.id).Scan(&seq)
	code, p := a.putPack(g.id, gen, fmt.Sprintf("%d-0", seq+1), []byte("pack"))
	if code != 200 {
		g.t.Fatalf("pack from generation %d: %d %+v", gen, code, p)
	}
	if code, ans := a.commitCopy(g.id, proto.VPSCopy{Generation: gen, Seq: seq + 1, Base: seq, Full: seq == 0,
		Packs: []proto.VPSPackRef{{Pack: p.PackID, Blocks: []int64{0}}}}); code != 200 {
		g.t.Fatalf("copy from generation %d: %d %+v", gen, code, ans)
	}
}

// offline makes a's machine quiet for longer than box's move_after_min.
func (g *stayRig) offline(a *agentClient) {
	g.s.db.Exec(`UPDATE machines SET status = 'offline', last_seen = ? WHERE id = ?`, nowMS()-6*time.Minute.Milliseconds(), a.id)
}

func (g *stayRig) view() vpsView {
	v, _ := vpsOf(g.t, g.carol, "box")
	return v
}

func (g *stayRig) generation() (gen, written int64) {
	g.s.db.QueryRow(`SELECT generation, written_gen FROM vps WHERE id = ?`, g.id).Scan(&gen, &written)
	return
}

func (g *stayRig) leftover(a *agentClient) (gen, removeAfter int64, ok bool) {
	ok = g.s.db.QueryRow(`SELECT generation, remove_after FROM vps_leftovers WHERE vps_id = ? AND machine_id = ?`, g.id, a.id).
		Scan(&gen, &removeAfter) == nil
	return
}

func (g *stayRig) events(sub string) int {
	n := 0
	for _, e := range g.view().Events {
		if strings.Contains(e.What, sub) {
			n++
		}
	}
	return n
}

// One machine goes offline for longer than move_after_min and no other has
// room: the VPS stays on it (nothing moved, nothing thrown away), Move now
// says why, and when the machine is back the VPS simply goes on there. A
// machine with room that comes later takes it.
func TestVPSStaysWhenNoOtherMachineHasRoom(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)

	g.offline(a)
	g.s.assignOnce()
	g.s.assignOnce()
	v := g.view()
	if v.Machine != "laptop-1" || v.Status != "host_offline" {
		t.Fatalf("it moved to nowhere: %+v", v)
	}
	if gen, _ := g.generation(); gen != 1 {
		t.Fatalf("generation %d: it was placed again", gen)
	}
	if _, _, ok := g.leftover(a); ok {
		t.Fatal("its own disk was made a leftover")
	}
	if n := g.events("no other machine has room"); n != 1 {
		t.Fatalf("%d events say it waits for its machine, want 1", n)
	}
	// Its page says why it waits, and that nothing is lost.
	if c := g.view().Copies; !c.Held || c.MoveTo != "" || c.SavedAt == 0 {
		t.Fatalf("the page while it waits: %+v", c)
	}
	var e struct{ Error string }
	if code := g.carol.do("POST", "/api/v1/vps/box/move", nil, &e); code != 409 || !strings.Contains(e.Error, "No other machine has room") ||
		!strings.Contains(e.Error, "losing nothing") {
		t.Fatalf("move now with nowhere to go: %d %q", code, e.Error)
	}

	// Back: the same placement goes on, from its own disk.
	d := g.running(a, 1)
	if sp, ok := vpsSpecOf(d, "box"); !ok || sp.Generation != 1 || sp.AdoptGen != 1 {
		t.Fatalf("its machine, back: %+v", d.VPS)
	}
	g.s.assignOnce()
	var held int64
	g.s.db.QueryRow(`SELECT move_held FROM vps WHERE id = ?`, g.id).Scan(&held)
	if held != 0 || g.view().Status != vpsRunning {
		t.Fatalf("back, still held (%d) or not running: %+v", held, g.view())
	}

	// Offline again, and this time a machine with room comes: it moves there.
	g.offline(a)
	g.s.assignOnce()
	b := g.machine("laptop-2")
	if c := g.view().Copies; c.MoveTo != "laptop-2" {
		t.Fatalf("the page doesn't say where it would go: %+v", c)
	}
	g.s.assignOnce()
	if v := g.view(); v.Machine != "laptop-2" || v.Status != vpsCreating {
		t.Fatalf("a machine with room came: %+v", v)
	}
	if gen, removeAfter, ok := g.leftover(a); !ok || gen != 1 || removeAfter != 0 {
		t.Fatalf("the old disk: leftover %v, generation %d, remove after %d", ok, gen, removeAfter)
	}
	if sp, _ := vpsSpecOf(g.sync(b), "box"); sp.Generation != 2 || sp.AdoptGen != 1 || sp.CopySeq != 1 {
		t.Fatalf("the new machine's spec: %+v", sp)
	}
}

// The VPS left laptop-1 for laptop-2, which never saved anything; laptop-2
// goes too, and laptop-1 is back: laptop-1's disk is the newest there is,
// so the VPS goes back to it and continues from it (AdoptGen = its
// placement). Had laptop-2 saved anything, laptop-1 would be told its disk
// is older (AdoptGen = laptop-2's placement) and restore instead.
func TestVPSComesBackToTheNewestDisk(t *testing.T) {
	for _, laptop2Saves := range []bool{false, true} {
		t.Run(fmt.Sprintf("laptop-2 saves %v", laptop2Saves), func(t *testing.T) {
			g := newStayRig(t)
			a := g.machine("laptop-1")
			g.create()
			g.running(a, 1)
			g.copy(a, 1)
			b := g.machine("laptop-2") // placed on laptop-1 already: laptop-2 has nothing

			// laptop-1 goes; the VPS moves to laptop-2.
			g.offline(a)
			g.s.assignOnce()
			if v := g.view(); v.Machine != "laptop-2" {
				t.Fatalf("not moved to laptop-2: %+v", v)
			}
			g.running(b, 2)
			if laptop2Saves {
				g.copy(b, 2)
			}
			// laptop-2 goes, laptop-1 is back.
			g.sync(a)
			g.offline(b)
			g.s.assignOnce()
			if v := g.view(); v.Machine != "laptop-1" {
				t.Fatalf("not back on laptop-1: %+v", v)
			}
			if c := g.view().Copies; c.Continues == laptop2Saves {
				t.Fatalf("the page says it continues from its own disk: %v, want %v", c.Continues, !laptop2Saves)
			}
			gen, written := g.generation()
			sp, _ := vpsSpecOf(g.sync(a), "box")
			if gen != 3 || sp.Generation != 3 {
				t.Fatalf("generation %d, spec %+v", gen, sp)
			}
			if _, _, ok := g.leftover(a); ok {
				t.Fatal("laptop-1's disk is still a leftover where the VPS runs")
			}
			if lgen, _, ok := g.leftover(b); !ok || lgen != 2 {
				t.Fatalf("laptop-2's disk: leftover %v, generation %d", ok, lgen)
			}
			if !laptop2Saves {
				if written != 1 || sp.AdoptGen != 1 || g.events("continues on laptop-1 from its own disk") != 1 {
					t.Fatalf("laptop-1's disk is the newest: written %d, spec %+v, events %+v", written, sp, g.view().Events)
				}
			} else if written != 2 || sp.AdoptGen != 2 || g.events("from its newest copy") == 0 {
				t.Fatalf("laptop-2 saved last: written %d, spec %+v", written, sp)
			}
			// laptop-1's old copies can't come in under the new placement's
			// name, nor laptop-2's.
			if code, ans := b.commitCopy(g.id, proto.VPSCopy{Generation: 2, Seq: 9, Base: 8}); code != 409 || ans.Error != "fenced" {
				t.Fatalf("laptop-2's copy after it lost the VPS: %d %+v", code, ans)
			}
			// It never lists the VPS for removal where it runs.
			g.s.db.Exec(`INSERT INTO vps_leftovers(vps_id, machine_id, generation, remove_after) VALUES(?, ?, 1, 1)`, g.id, a.id)
			g.s.db.Exec(`UPDATE vps SET written_gen = 9 WHERE id = ?`, g.id)
			if d := g.sync(a); len(d.VPSRemove) != 0 {
				t.Fatalf("listed for removal where it runs: %v", d.VPSRemove)
			}
		})
	}
}

// A machine whose agent can't set an older disk aside never gets back a VPS
// it keeps a leftover of: it would take that disk for the VPS's own.
func TestVPSNotBackToAnOlderAgent(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	b := g.machine("laptop-2")
	g.offline(a)
	g.s.assignOnce()
	g.running(b, 2)
	a.sync(proto.SyncRequest{}) // back, an older agent (no vps_set_aside)
	g.offline(b)
	g.s.assignOnce()
	if v := g.view(); v.Machine != "laptop-2" || v.Status != "host_offline" {
		t.Fatalf("it went back to an agent that would take its old disk: %+v", v)
	}
}

// A leftover is kept while it may be the newest disk (nothing newer saved),
// however long; once a newer placement saves, its time starts, and then it
// is removed from its machine.
func TestVPSLeftoverKeptWhileNewest(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	b := g.machine("laptop-2")
	g.offline(a)
	g.s.assignOnce()
	g.running(b, 2)
	// Old rows from before decision 0023 carry a time already.
	g.s.db.Exec(`UPDATE vps_leftovers SET remove_after = 1 WHERE vps_id = ?`, g.id)
	g.s.copiesOnce()
	if d := g.sync(a); len(d.VPSRemove) != 0 {
		t.Fatalf("the newest disk was listed for removal: %v", d.VPSRemove)
	}
	g.s.db.Exec(`UPDATE vps_leftovers SET remove_after = 0 WHERE vps_id = ?`, g.id)
	g.copy(b, 2)
	g.s.copiesOnce()
	_, removeAfter, _ := g.leftover(a)
	if removeAfter < nowMS()+leftoverKeep.Milliseconds()-time.Minute.Milliseconds() {
		t.Fatalf("its time didn't start when laptop-2 saved: %d", removeAfter)
	}
	g.s.db.Exec(`UPDATE vps_leftovers SET remove_after = 1 WHERE vps_id = ?`, g.id)
	if d := g.sync(a); len(d.VPSRemove) != 1 || d.VPSRemove[0] != g.id {
		t.Fatalf("its time is up: %v", d.VPSRemove)
	}
}

// A VPS waiting for a machine whose newest disk is a leftover (moved to
// nowhere before decision 0023, as on 2026-11-20): its page says where that
// disk is, and the machine is chosen as soon as it is back.
func TestVPSWaitingForItsNewestDisk(t *testing.T) {
	g := newStayRig(t)
	a := g.machine("laptop-1")
	g.create()
	g.running(a, 1)
	g.copy(a, 1)
	// As the old code left it: off its machine, its disk a leftover there.
	g.s.db.Exec(`UPDATE vps SET machine_id = '', state = 'waiting' WHERE id = ?`, g.id)
	g.s.db.Exec(`INSERT INTO vps_leftovers(vps_id, machine_id, generation, remove_after) VALUES(?, ?, 1, ?)`, g.id, a.id, nowMS()+1000)
	g.offline(a)
	g.s.assignOnce()
	if c := g.view().Copies; g.view().Status != vpsWaiting || c.NewestOn != "laptop-1" || c.NewestOnStatus != "offline" {
		t.Fatalf("waiting: %s %+v", g.view().Status, c)
	}
	g.sync(a)
	g.s.assignOnce()
	if v := g.view(); v.Machine != "laptop-1" || !v.Copies.Continues {
		t.Fatalf("back: %+v", v)
	}
	if sp, _ := vpsSpecOf(g.sync(a), "box"); sp.Generation != 2 || sp.AdoptGen != 1 {
		t.Fatalf("its spec: %+v", sp)
	}
}
