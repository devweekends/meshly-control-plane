package cp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// machine calls of the copy endpoints, with a machine's token.
func (a *agentClient) copyCall(method, path string, body []byte) (int, []byte) {
	a.t.Helper()
	req, _ := http.NewRequest(method, a.base+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (a *agentClient) putPack(vps string, gen int64, name string, body []byte) (int, proto.VPSCopyAnswer) {
	code, b := a.copyCall("PUT", fmt.Sprintf(proto.VPSPackPath, vps, name)+"?generation="+strconv.FormatInt(gen, 10), body)
	var ans proto.VPSCopyAnswer
	json.Unmarshal(b, &ans)
	return code, ans
}

func (a *agentClient) commitCopy(vps string, c proto.VPSCopy) (int, proto.VPSCopyAnswer) {
	b, _ := json.Marshal(c)
	code, out := a.copyCall("POST", fmt.Sprintf(proto.VPSCopiesPath, vps), b)
	var ans proto.VPSCopyAnswer
	json.Unmarshal(out, &ans)
	return code, ans
}

func packFiles(t *testing.T, dir string) int {
	n := 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(p) == ".pack" {
			n++
		}
		return nil
	})
	return n
}

// Copies are taken in order from the machine that keeps the VPS, and from no
// other; a restore gets every block's newest pack; a VPS whose machine stays
// offline restarts on another machine from its newest copy, the old machine
// fenced off and its old disk removed later; old copies are merged and their
// packs cleaned up; a deleted VPS's copies go.
func TestVPSCopies(t *testing.T) {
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
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "disk_gb": 20}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	s.assignOnce()
	v, _ := vpsOf(t, carol, "box")
	a, b := m1, m2 // a keeps it, b doesn't
	if v.Machine == "laptop-2" {
		a, b = m2, m1
	}
	var id string
	s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)
	d, _ := a.sync(proto.SyncRequest{})
	sp, _ := vpsSpecOf(d, "box")
	if sp.CopyKey == "" || sp.CopyEvery != 60 || sp.DiskMB != 20480 || sp.CopySeq != 0 || !v.Copies.On {
		t.Fatalf("spec: %+v, view %+v", sp, v.Copies)
	}
	a.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 1, State: proto.VPSRunning}}})

	// The first copy: the whole disk.
	code, p1 := a.putPack(id, 1, "1-0", []byte("pack one"))
	if code != 200 || p1.PackID == 0 {
		t.Fatalf("put pack: %d %+v", code, p1)
	}
	if code, ans := a.commitCopy(id, proto.VPSCopy{Generation: 1, Seq: 1, Base: 0, Full: true,
		Packs: []proto.VPSPackRef{{Pack: p1.PackID, Blocks: []int64{0, 1, 2}}}}); code != 200 || ans.CopySeq != 1 {
		t.Fatalf("first copy: %d %+v", code, ans)
	}
	if v, _ = vpsOf(t, carol, "box"); v.Copies.Seq != 1 || v.Copies.CopiedAt == 0 || v.Copies.Bytes != 8 {
		t.Fatalf("after the first copy: %+v", v.Copies)
	}
	// Not from another machine, not on an old base, nothing that doesn't add up.
	if code, ans := b.putPack(id, 1, "1-1", []byte("x")); code != 409 || ans.Error != "fenced" {
		t.Fatalf("another machine's pack: %d %+v", code, ans)
	}
	if code, ans := a.commitCopy(id, proto.VPSCopy{Generation: 1, Seq: 1, Base: 0}); code != 409 || ans.Error != "base" || ans.CopySeq != 1 {
		t.Fatalf("a copy on an old base: %d %+v", code, ans)
	}
	_, p2 := a.putPack(id, 1, "2-0", []byte("pack two"))
	for _, bad := range []proto.VPSCopy{
		{Generation: 1, Seq: 2, Base: 1, Packs: []proto.VPSPackRef{{Pack: p2.PackID, Blocks: []int64{1 << 40}}}},
		{Generation: 1, Seq: 2, Base: 1, Packs: []proto.VPSPackRef{{Pack: 99999, Blocks: []int64{3}}}},
		{Generation: 1, Seq: 2, Base: 1, Packs: []proto.VPSPackRef{{Pack: p2.PackID, Blocks: []int64{4, 3}}}},
	} {
		if code, _ := a.commitCopy(id, bad); code != 400 {
			t.Fatalf("a bad copy was taken: %d %+v", code, bad)
		}
	}
	if code, _ := a.commitCopy(id, proto.VPSCopy{Generation: 1, Seq: 1, Base: 1, Unchanged: true}); code != 200 {
		t.Fatalf("an unchanged copy: %d", code)
	}
	if code, _ := a.commitCopy(id, proto.VPSCopy{Generation: 1, Seq: 2, Base: 1,
		Packs: []proto.VPSPackRef{{Pack: p2.PackID, Blocks: []int64{1, 5}}}, Zeros: []int64{2}}); code != 200 {
		t.Fatalf("second copy: %d", code)
	}
	// What a restore gets: every block's newest pack; block 2 is zeros now.
	code, raw := a.copyCall("GET", fmt.Sprintf(proto.VPSCopyPath, id)+"?generation=1", nil)
	var mp proto.VPSCopyMap
	json.Unmarshal(raw, &mp)
	want := proto.VPSCopyMap{Seq: 2, DiskMB: 20480, BlockSize: 64 << 10, Packs: []proto.VPSPackRef{
		{Pack: p1.PackID, Blocks: []int64{0}, Pos: []int32{0}}, {Pack: p2.PackID, Blocks: []int64{1, 5}, Pos: []int32{0, 1}}}}
	if g, w := fmt.Sprint(mp), fmt.Sprint(want); code != 200 || g != w {
		t.Fatalf("copy map: %d\n%s\nwant %s", code, g, w)
	}
	if code, body := a.copyCall("GET", fmt.Sprintf(proto.VPSPackPath, id, strconv.FormatInt(p1.PackID, 10))+"?generation=1", nil); code != 200 || string(body) != "pack one" {
		t.Fatalf("get pack: %d %q", code, body)
	}

	// Its machine goes quiet for longer than move_after_min (5): it moves to the
	// other machine, from copy 2; the old machine keeps its disk for a week.
	s.db.Exec(`UPDATE machines SET status = 'offline', last_seen = ? WHERE id = ?`, nowMS()-6*time.Minute.Milliseconds(), a.id)
	b.sync(proto.SyncRequest{})
	s.assignOnce()
	if v, _ = vpsOf(t, carol, "box"); v.Machine != b.machineName(s) {
		t.Fatalf("not moved: %+v", v)
	}
	var leftovers int
	s.db.QueryRow(`SELECT COUNT(*) FROM vps_leftovers WHERE vps_id = ? AND machine_id = ?`, id, a.id).Scan(&leftovers)
	if leftovers != 1 {
		t.Fatal("the old disk isn't recorded as a leftover")
	}
	d, _ = b.sync(proto.SyncRequest{})
	if sp, _ = vpsSpecOf(d, "box"); sp.Generation != 2 || sp.CopySeq != 2 || sp.CopyKey == "" {
		t.Fatalf("the new machine's spec: %+v", sp)
	}
	if code, ans := a.commitCopy(id, proto.VPSCopy{Generation: 1, Seq: 3, Base: 2}); code != 409 || ans.Error != "fenced" {
		t.Fatalf("the old machine's copy: %d %+v", code, ans)
	}
	if code, _ := b.copyCall("GET", fmt.Sprintf(proto.VPSCopyPath, id)+"?generation=2", nil); code != 200 {
		t.Fatalf("the new machine's restore: %d", code)
	}
	// The old machine comes back: it doesn't keep the VPS, and keeps its old
	// disk while that may be the newest there is (decision 0023: the new
	// machine has saved nothing yet), even past its time.
	if d, _ = a.sync(proto.SyncRequest{}); len(d.VPS) != 0 || len(d.VPSRemove) != 0 {
		t.Fatalf("the old machine, back: %+v %v", d.VPS, d.VPSRemove)
	}
	s.db.Exec(`UPDATE vps_leftovers SET remove_after = 1 WHERE vps_id = ?`, id)
	if d, _ = a.sync(proto.SyncRequest{}); len(d.VPSRemove) != 0 {
		t.Fatalf("the newest disk was removed: %v", d.VPSRemove)
	}

	// 20 copies rewrite one block: merged into a checkpoint, the 19 packs no
	// copy needs any more are deleted once their grace is over.
	b.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, Generation: 2, State: proto.VPSRunning}}})
	for i := int64(3); i <= 22; i++ {
		_, p := b.putPack(id, 2, fmt.Sprintf("%d-0", i), []byte("rewrite"))
		if code, _ := b.commitCopy(id, proto.VPSCopy{Generation: 2, Seq: i, Base: i - 1,
			Packs: []proto.VPSPackRef{{Pack: p.PackID, Blocks: []int64{7}}}}); code != 200 {
			t.Fatalf("copy %d: %d", i, code)
		}
	}
	// The new machine has saved: the old disk's time is up, and it goes.
	if d, _ = a.sync(proto.SyncRequest{}); len(d.VPSRemove) != 1 || d.VPSRemove[0] != id {
		t.Fatalf("its old disk's time is up: %v", d.VPSRemove)
	}
	a.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, State: proto.VPSRemoved}}})
	if d, _ = a.sync(proto.SyncRequest{}); len(d.VPSRemove) != 0 {
		t.Fatalf("removed, still listed: %v", d.VPSRemove)
	}
	before := packFiles(t, dir)
	s.copiesOnce()
	var fulls, deltas int
	s.db.QueryRow(`SELECT COUNT(*) FILTER (WHERE full_map), COUNT(*) FILTER (WHERE NOT full_map) FROM vps_photos WHERE vps_id = ?`, id).Scan(&fulls, &deltas)
	if fulls != 1 || deltas != 0 {
		t.Fatalf("after the checkpoint: %d full, %d deltas", fulls, deltas)
	}
	code, raw = b.copyCall("GET", fmt.Sprintf(proto.VPSCopyPath, id)+"?generation=2", nil)
	json.Unmarshal(raw, &mp)
	if code != 200 || mp.Seq != 22 || len(mp.Packs) != 3 {
		t.Fatalf("the map after the checkpoint: %d %+v", code, mp)
	}
	s.db.Exec(`UPDATE vps_packs SET unused_at = 2 WHERE unused_at > 0`)
	s.copiesOnce()
	if after := packFiles(t, dir); after != before-19 {
		t.Fatalf("pack files: %d before, %d after", before, after)
	}

	// Deleted: its copies go.
	carol.do("DELETE", "/api/v1/vps/box", nil, nil)
	b.sync(proto.SyncRequest{})
	b.sync(proto.SyncRequest{VPS: []proto.VPSReport{{ID: id, State: proto.VPSRemoved}}})
	s.copiesOnce()
	if n := packFiles(t, dir); n != 0 {
		t.Fatalf("%d pack files left after the VPS was deleted", n)
	}
}

func (a *agentClient) machineName(s *Server) string {
	var n string
	s.db.QueryRow(`SELECT name FROM machines WHERE id = ?`, a.id).Scan(&n)
	return n
}

// O-15 in the VPS move test of 2026-12-28: at start, the control plane says
// once when VPSs have copies whose keys don't open with its SECRETS_KEY
// (each would fail, rather than start blank, wherever it must be made again
// from them), and nothing when all open.
func TestCopyKeysCheckedAtStart(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.Copies.URL = t.TempDir() })
	signup(t, newWeb(t, base), "admin@example.com", roleConsumer, "")
	carol := newDesktop(t, base)
	signup(t, carol, "carol@example.com", roleConsumer, "")
	if code := carol.do("POST", "/api/v1/vps", map[string]any{"name": "box", "disk_gb": 10}, nil); code != 200 {
		t.Fatalf("create: %d", code)
	}
	var id string
	s.db.QueryRow(`SELECT id FROM vps WHERE name = 'box'`).Scan(&id)
	s.db.Exec(`UPDATE vps SET copy_seq = 3 WHERE id = ?`, id)
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	s.checkCopyKeys()
	if strings.Contains(out.String(), "can't be made again") {
		t.Fatalf("its key opens, yet: %s", out.String())
	}
	other, _ := newVault(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	s.db.Exec(`UPDATE vps SET copy_key = ? WHERE id = ?`, other.seal("vps-copy:"+id, "a key"), id)
	s.checkCopyKeys()
	if got := out.String(); !strings.Contains(got, "1 of the 1 VPSs with copies can't be made again") || !strings.Contains(got, id) ||
		!strings.Contains(got, "SECRETS_KEY") {
		t.Fatalf("a key sealed with another SECRETS_KEY: %q", got)
	}
}
