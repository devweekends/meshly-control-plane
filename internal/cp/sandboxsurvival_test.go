package cp

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func (a *agentClient) volPut(vol string, gen int64, name string, body []byte) (int, proto.VPSCopyAnswer) {
	code, b := a.copyCall("PUT", fmt.Sprintf(proto.VolumePackPath, vol, name)+"?generation="+strconv.FormatInt(gen, 10), body)
	var ans proto.VPSCopyAnswer
	json.Unmarshal(b, &ans)
	return code, ans
}

func (a *agentClient) volCommit(vol string, c proto.VPSCopy) (int, proto.VPSCopyAnswer) {
	b, _ := json.Marshal(c)
	code, out := a.copyCall("POST", fmt.Sprintf(proto.VolumeCopiesPath, vol), b)
	var ans proto.VPSCopyAnswer
	json.Unmarshal(out, &ans)
	return code, ans
}

func (a *agentClient) volMap(vol string, gen int64) (int, proto.VPSCopyMap) {
	code, b := a.copyCall("GET", fmt.Sprintf(proto.VolumeCopyPath, vol)+"?generation="+strconv.FormatInt(gen, 10), nil)
	var m proto.VPSCopyMap
	json.Unmarshal(b, &m)
	return code, m
}

// Decision 0067: a volume's copies come only from the machine that keeps it,
// on the volumes' paths; a sandbox that asks to start again elsewhere does
// when its machine goes offline, and its volume moves once that machine has
// been gone a while: made from its newest copy where the sandbox goes, the
// old machine refused from then on and told to remove its file. A sandbox
// that doesn't ask fails, as before; a fresh one moves a volume too.
func TestVolumeCopiesAndMoves(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.Copies.URL = t.TempDir() })
	sandboxRegistry(t, s)
	admin, alice := newWeb(t, base), newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var k sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &k)
	agents := map[string]*agentClient{}
	for _, m := range []struct {
		id  string
		mem int
	}{{"m-a", 16384}, {"m-b", 4096}} {
		tok := "tok-" + m.id
		if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted)
VALUES (?, ?, ?, 4000, ?, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE)`, m.id, m.id, hashToken(tok), m.mem, nowMS(), nowMS(), nowMS()); err != nil {
			t.Fatal(err)
		}
		agents[m.id] = &agentClient{t: t, base: base, id: m.id, token: tok}
	}
	ma, mb := agents["m-a"], agents["m-b"]
	checkIn := func(machine string, copies bool) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		req := &proto.SyncRequest{Host: proto.HostReport{Labs: true, Arch: "amd64", AgentVersion: "v0.2.1", Sandboxes: true, SandboxVolumes: true, SandboxCopies: copies}}
		if _, _, err := recordCheckIn(tx, machine, req, "", nowMS()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	report := func(machine, id string, gen int64, state string) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		applyLabs(tx, machine, []proto.LabReport{{ID: id, Generation: gen, State: state}})
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	specOf := func(machine, id string) (proto.LabSpec, bool) {
		t.Helper()
		want, err := s.desiredLabs(machine)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range want {
			if l.ID == id {
				return l, true
			}
		}
		return proto.LabSpec{}, false
	}
	sandbox := func(id string) sandboxView {
		t.Helper()
		var v sandboxView
		if c := sbCall(t, base, k.Key, "GET", "/sandbox/v1/sandboxes/"+id, nil, &v); c != 200 {
			t.Fatalf("get %s: %d", id, c)
		}
		return v
	}
	vol := func() sandboxVolumeView {
		t.Helper()
		var v sandboxVolumeView
		if c := sbCall(t, base, k.Key, "GET", "/sandbox/v1/volumes/data", nil, &v); c != 200 {
			t.Fatalf("get data: %d", c)
		}
		return v
	}
	where := func(id string) (machine string, gen int64) {
		s.db.QueryRow(`SELECT machine_id, generation FROM lab_sessions WHERE id = ?`, id).Scan(&machine, &gen)
		return
	}
	offlineFor := func(machine string, d time.Duration) {
		s.db.Exec(`UPDATE machines SET status = 'offline', last_seen = ? WHERE id = ?`, nowMS()-d.Milliseconds(), machine)
	}
	var e labErr

	// Asked for, a sandbox that starts again elsewhere needs a machine that
	// can; a bad choice is refused.
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/volumes", map[string]any{"name": "data", "size_gb": 1}, nil); c != 201 {
		t.Fatalf("make data: %d", c)
	}
	withData := map[string]any{"volumes": []map[string]string{{"name": "data", "path": "/data"}}, "on_machine_loss": "restart"}
	checkIn("m-a", false)
	checkIn("m-b", false)
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", withData, &e); c != 503 || !strings.Contains(e.Error, "on_machine_loss") {
		t.Fatalf("no machine can restart sandboxes: %d %+v", c, e)
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"on_machine_loss": "move"}, &e); c != 400 || e.Field != "on_machine_loss" {
		t.Fatalf("a bad on_machine_loss: %d %+v", c, e)
	}
	checkIn("m-a", true)
	checkIn("m-b", true)
	var a sandboxView
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", withData, &a); c != 201 || a.OnMachineLoss != "restart" || a.Restarts != 0 {
		t.Fatalf("a sandbox that restarts: %d %+v", c, a)
	}
	s.placeLabs()
	if m, _ := where(a.ID); m != "m-a" {
		t.Fatalf("placed on %q", m)
	}
	spec, _ := specOf("m-a", a.ID)
	if lv := spec.Volumes[0]; !spec.Restart || lv.Generation != 1 || lv.Restore || lv.CopyKey != "" {
		t.Fatalf("its spec: %+v %+v", spec, lv)
	}
	if len(s.volumeCopies("m-a")) != 0 {
		t.Fatal("a volume that holds nothing yet is copied")
	}
	report("m-a", a.ID, 1, proto.LabReady)
	var id string
	s.db.QueryRow(`SELECT id FROM sandbox_volumes WHERE name = 'data'`).Scan(&id)

	// Its machine copies it, on the volumes' paths, and no other machine.
	list := s.volumeCopies("m-a")
	if len(list) != 1 || list[0].ID != id || list[0].Generation != 1 || list[0].CopyKey == "" || list[0].SizeMB != 1024 {
		t.Fatalf("its copies: %+v", list)
	}
	if len(s.volumeCopies("m-b")) != 0 {
		t.Fatal("another machine copies it")
	}
	if code, _ := ma.putPack(id, 1, "1-0", []byte("x")); code != 404 {
		t.Fatalf("a volume on the VPS paths: %d", code)
	}
	if code, ans := mb.volPut(id, 1, "1-0", []byte("x")); code != 409 || ans.Error != "fenced" {
		t.Fatalf("another machine's pack: %d %+v", code, ans)
	}
	code, p1 := ma.volPut(id, 1, "1-0", []byte("pack one"))
	if code != 200 || p1.PackID == 0 {
		t.Fatalf("its pack: %d %+v", code, p1)
	}
	if code, _ := ma.volCommit(id, proto.VPSCopy{Generation: 1, Seq: 1, Full: true, LogSeq: 3,
		Packs: []proto.VPSPackRef{{Pack: p1.PackID, Blocks: []int64{0, 1}}}}); code != 400 {
		t.Fatalf("a volume's copy with a write log: %d", code)
	}
	if code, ans := ma.volCommit(id, proto.VPSCopy{Generation: 1, Seq: 1, Full: true,
		Packs: []proto.VPSPackRef{{Pack: p1.PackID, Blocks: []int64{0, 1}}}}); code != 200 || ans.CopySeq != 1 {
		t.Fatalf("its first copy: %d %+v", code, ans)
	}
	if v := vol(); v.CopiedAt == "" {
		t.Fatalf("copied_at: %+v", v)
	}

	// Its machine goes offline: the sandbox starts again, but its volume
	// moves only once the machine has been gone a while.
	offlineFor("m-a", 3*time.Minute)
	s.reapLabs()
	if m, gen := where(a.ID); m != "" || gen != 2 {
		t.Fatalf("after its machine went offline: on %q at %d", m, gen)
	}
	if v := sandbox(a.ID); v.State != "starting" || v.Restarts != 1 {
		t.Fatalf("starting again: %+v", v)
	}
	s.placeLabs()
	if m, _ := where(a.ID); m != "" {
		t.Fatalf("placed on %q before its volume could move", m)
	}
	if v := vol(); !strings.Contains(v.Unavailable, "another machine from") {
		t.Fatalf("while its machine is offline: %+v", v)
	}
	offlineFor("m-a", 6*time.Minute)
	s.placeLabs()
	if m, _ := where(a.ID); m != "m-b" {
		t.Fatalf("placed on %q after its volume could move", m)
	}
	spec, _ = specOf("m-b", a.ID)
	if lv := spec.Volumes[0]; lv.Generation != 2 || !lv.Restore || lv.New || lv.CopySeq != 1 || lv.CopyKey != list[0].CopyKey {
		t.Fatalf("its volume where it starts again: %+v", lv)
	}
	if code, ans := ma.volCommit(id, proto.VPSCopy{Generation: 1, Seq: 2, Base: 1}); code != 409 || ans.Error != "fenced" {
		t.Fatalf("the old machine's copy: %d %+v", code, ans)
	}
	if code, _ := ma.volMap(id, 1); code != 409 {
		t.Fatalf("the old machine reads its copy: %d", code)
	}
	if code, mp := mb.volMap(id, 2); code != 200 || mp.Seq != 1 || mp.DiskMB != 1024 || len(mp.Packs) != 1 {
		t.Fatalf("what the new machine restores: %d %+v", code, mp)
	}
	if !slices.Contains(s.volumesGone("m-a"), id) || len(s.volumesGone("m-b")) != 0 {
		t.Fatalf("to remove: m-a %v, m-b %v", s.volumesGone("m-a"), s.volumesGone("m-b"))
	}
	if len(s.volumeCopies("m-b")) != 0 {
		t.Fatal("copied before it is made")
	}
	report("m-b", a.ID, 2, proto.LabReady)
	if spec, _ := specOf("m-b", a.ID); spec.Volumes[0].Restore {
		t.Fatal("made from its copy again once its sandbox was ready")
	}
	if list := s.volumeCopies("m-b"); len(list) != 1 || list[0].Generation != 2 || list[0].CopySeq != 1 {
		t.Fatalf("its copies from its new machine: %+v", list)
	}
	_, p2 := mb.volPut(id, 2, "2-0", []byte("pack two"))
	if code, _ := mb.volCommit(id, proto.VPSCopy{Generation: 2, Seq: 2, Base: 1, Packs: []proto.VPSPackRef{{Pack: p2.PackID, Blocks: []int64{1}}}}); code != 200 {
		t.Fatalf("the new machine's copy, on the old one's: %d", code)
	}

	// Its machine lost the control plane a while, stopped it and started
	// it again: it is starting again.
	report("m-b", a.ID, 2, proto.LabPreparing)
	if v := sandbox(a.ID); v.State != "starting" || v.Restarts != 2 {
		t.Fatalf("started again in place: %+v", v)
	}
	report("m-b", a.ID, 2, proto.LabReady)
	if c := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/sandboxes/"+a.ID, nil, nil); c != 204 {
		t.Fatalf("end: %d", c)
	}

	// One that doesn't ask fails when its machine goes offline.
	var b sandboxView
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{}, &b); c != 201 || b.OnMachineLoss != "fail" {
		t.Fatalf("a plain sandbox: %d %+v", c, b)
	}
	s.placeLabs()
	m, _ := where(b.ID)
	report(m, b.ID, 1, proto.LabReady)
	report(m, b.ID, 1, proto.LabPreparing) // and isn't started again in place
	if v := sandbox(b.ID); v.State != "running" {
		t.Fatalf("a plain sandbox after a stray report: %+v", v)
	}
	offlineFor(m, 3*time.Minute)
	s.reapLabs()
	if v := sandbox(b.ID); v.State != "failed" || v.Restarts != 0 {
		t.Fatalf("a plain sandbox whose machine went offline: %+v", v)
	}

	// A fresh sandbox moves a volume off a machine that is gone, too: m-b
	// now, with m-a back.
	offlineFor("m-b", 6*time.Minute)
	s.db.Exec(`UPDATE machines SET status = 'online', last_seen = ? WHERE id = 'm-a'`, nowMS())
	var c sandboxView
	if code := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"volumes": withData["volumes"]}, &c); code != 201 {
		t.Fatalf("a sandbox with the volume of a machine that is gone: %d", code)
	}
	s.placeLabs()
	if m, _ := where(c.ID); m != "m-a" {
		t.Fatalf("placed on %q", m)
	}
	var gen int64
	var restore bool
	s.db.QueryRow(`SELECT generation, restore FROM sandbox_volumes WHERE id = ?`, id).Scan(&gen, &restore)
	if gen != 3 || !restore || !slices.Contains(s.volumesGone("m-b"), id) || slices.Contains(s.volumesGone("m-a"), id) {
		t.Fatalf("moved back: generation %d, restore %v, gone from m-b %v, m-a %v", gen, restore, s.volumesGone("m-b"), s.volumesGone("m-a"))
	}

	// Deleted, its copies go.
	s.db.Exec(`UPDATE lab_sessions SET state = 'ended' WHERE id = ?`, c.ID)
	if code := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/volumes/data", nil, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	s.copiesOnce()
	var unused int
	s.db.QueryRow(`SELECT COUNT(*) FROM vps_packs WHERE vps_id = ? AND unused_at = 0`, id).Scan(&unused)
	if unused != 0 {
		t.Fatalf("a deleted volume keeps %d packs", unused)
	}
}

// The machine stops a sandbox that restarts before the control plane starts
// it elsewhere, with room to spare for a sync it holds.
func TestRestartFenceComesFirst(t *testing.T) {
	if proto.SandboxRestartFence+10*time.Second+15*time.Second > labOfflineGrace {
		t.Fatalf("a machine stops restarting sandboxes after %s; the control plane starts them elsewhere after %s", proto.SandboxRestartFence, labOfflineGrace)
	}
	if sandboxVolumeMoveAfter <= labOfflineGrace {
		t.Fatal("a volume moves before its sandbox starts again")
	}
}
