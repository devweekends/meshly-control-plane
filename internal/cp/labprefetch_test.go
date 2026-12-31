package cp

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func addLabMachine(t *testing.T, s *Server, id, arch string, mem int, set string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, os, arch)
VALUES (?, ?, 'x-'||?, 4000, ?, 'online', ?, ?, ?, 'labs', TRUE, 'linux', ?)`, id, id, id, mem, nowMS(), nowMS(), nowMS(), arch); err != nil {
		t.Fatal(err)
	}
	if set != "" {
		if _, err := s.db.Exec(`UPDATE machines SET `+set+` WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
}

func addLabSession(t *testing.T, s *Server, id, slug, kind, arches string, at int64, machines ...proto.LabMachineSpec) {
	t.Helper()
	spec, _ := json.Marshal(machines)
	if _, err := s.db.Exec(`INSERT INTO lab_sessions(id, learner, lab_slug, spec, mem_mb, state, idle_seconds, created_at, expires_at, last_active_at, kind, arches)
VALUES (?, 'learner', ?, ?, 512, 'ended', 600, ?, ?, ?, ?, ?)`, id, slug, string(spec), at, at, at, kind, arches); err != nil {
		t.Fatal(err)
	}
}

// The labs run lately are downloaded ahead: each machine's downloads once,
// though several labs share them, the most used labs first, for the CPU
// types their images run on; sandboxes, labs run long ago and a machine's own
// images are left out.
func TestLabPrefetchList(t *testing.T) {
	s, _ := newTestServer(t)
	now := nowMS()
	ssh := proto.LabMachineSpec{Name: "web", Image: "ubuntu:24.04", Packages: []string{"openssh-server"}, Setup: "a", MemMB: 256}
	k8s := proto.LabMachineSpec{Name: "main", Image: "ubuntu:24.04", Packages: []string{"curl"}, Build: "curl -o /k https://dl.k8s.io/v1.31.0/k", MemMB: 1024}
	vm := proto.LabMachineSpec{Name: "main", Image: "edorax-labvm", VM: true, MemMB: 2048}
	// Two sessions of the Kubernetes lab, one of each other lab.
	addLabSession(t, s, "l1", "k8s-pods", "lab", "amd64,arm64", now-3000, k8s)
	addLabSession(t, s, "l2", "k8s-pods", "lab", "amd64,arm64", now-2000, k8s)
	// Two machines with the same downloads as each other (setup differs).
	ssh2 := ssh
	ssh2.Name, ssh2.Setup = "web2", "b"
	addLabSession(t, s, "l3", "ssh-two", "lab", "amd64,arm64", now-1000, ssh, ssh2)
	addLabSession(t, s, "l4", "docker", "lab", "amd64", now-1000, vm)
	addLabSession(t, s, "l5", "old", "lab", "amd64,arm64", now-(labPrefetchWindow+time.Hour).Milliseconds(),
		proto.LabMachineSpec{Name: "m", Image: "debian:12"})
	addLabSession(t, s, "l6", "", "sandbox", "amd64,arm64", now, proto.LabMachineSpec{Name: "sandbox", Image: "python:3.12"})
	addLabSession(t, s, "l7", "local", "lab", "amd64,arm64", now, proto.LabMachineSpec{Name: "m", Image: "file:///srv/img.ext4"})

	addLabMachine(t, s, "m-amd", "amd64", 8192, "")
	addLabMachine(t, s, "m-arm", "arm64", 8192, "")
	addLabMachine(t, s, "m-apps", "amd64", 8192, "role = ''")

	keys := func(list []proto.LabMachineSpec) []string {
		var out []string
		for _, m := range list {
			if m.Setup != "" || m.Name != "prefetch" {
				t.Fatalf("a download carries only what decides it: %+v", m)
			}
			out = append(out, m.Image)
		}
		return out
	}
	got := keys(s.desiredLabPrefetch("m-amd"))
	if len(got) != 3 || got[0] != "ubuntu:24.04" || got[1] != "edorax-labvm" && got[2] != "edorax-labvm" {
		t.Fatalf("amd64: %v", got)
	}
	if first := s.desiredLabPrefetch("m-amd")[0]; first.Build == "" {
		t.Fatalf("the most used lab comes first: %+v", first)
	}
	if got := keys(s.desiredLabPrefetch("m-arm")); len(got) != 2 {
		t.Fatalf("arm64 gets no amd64-only lab: %v", got)
	}
	if got := s.desiredLabPrefetch("m-apps"); got != nil {
		t.Fatalf("a machine that runs apps downloads no labs: %v", got)
	}
	// A session's downloads are those its machines name.
	if got, want := labDownloads([]proto.LabMachineSpec{ssh, ssh2}), proto.LabDownloadKey(proto.LabDownloadSpec(ssh)); got != want {
		t.Fatalf("labDownloads %q, want %q", got, want)
	}
}

// A machine whose agent downloads ahead takes lab sessions once it has tried
// each download, and the one holding a session's downloads goes first; an
// agent too old to download ahead takes them as before, after those.
func TestLabPrefetchPlacement(t *testing.T) {
	s, _ := newTestServer(t)
	k := proto.LabDownloadKey(proto.LabDownloadSpec(proto.LabMachineSpec{Image: "ubuntu:24.04", Packages: []string{"curl"}}))
	addLabMachine(t, s, "m-busy", "amd64", 16384, "labs_prefetch = true, labs_ready = false")
	addLabMachine(t, s, "m-old", "amd64", 8192, "")
	addLabMachine(t, s, "m-ready", "amd64", 4096, "labs_prefetch = true, labs_ready = true, labs_have = 'aaaaaaaaaaaaaaaa,"+k+"'")
	if id, ok := s.labMachineWithRoom(1024, "", "amd64", labNeeds{downloads: k}); !ok || id != "m-ready" {
		t.Fatalf("the machine holding the downloads: %q %v", id, ok)
	}
	if id, ok := s.labMachineWithRoom(1024, "", "amd64", labNeeds{downloads: "bbbbbbbbbbbbbbbb"}); !ok || id != "m-old" {
		t.Fatalf("nobody holds it: the roomiest that takes sessions: %q %v", id, ok)
	}
	if id, ok := s.labMachineWithRoom(12288, "", "amd64", labNeeds{downloads: k}); ok {
		t.Fatalf("only the machine still downloading has room: %q", id)
	}
	// Sandboxes don't wait on the labs' downloads.
	s.db.Exec(`UPDATE machines SET sandboxes = true, sandbox_trusted = true WHERE id = 'm-busy'`)
	if id, ok := s.labMachineWithRoom(12288, "", "amd64", labNeeds{sandbox: true}); !ok || id != "m-busy" {
		t.Fatalf("sandbox: %q %v", id, ok)
	}
}

// A machine's report is kept for placement and the Labs page; the log says
// when it gets there; a report from no agent clears it.
func TestRecordLabsPrefetch(t *testing.T) {
	s, _ := newTestServer(t)
	addLabMachine(t, s, "m1", "amd64", 8192, "")
	record := func(r *proto.LabsPrefetchReport) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := recordLabsPrefetch(tx, "m1", r); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (pre, ready bool, have, fetch string) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT labs_prefetch, labs_ready, labs_have, labs_fetch FROM machines WHERE id = 'm1'`).Scan(&pre, &ready, &have, &fetch); err != nil {
			t.Fatal(err)
		}
		return
	}
	events := func() (n int) {
		s.db.QueryRow(`SELECT COUNT(*) FROM lab_events WHERE machine_id = 'm1' AND what LIKE 'Downloaded the labs%'`).Scan(&n)
		return
	}
	record(&proto.LabsPrefetchReport{Total: 3, Have: []string{"bbbbbbbbbbbbbbbb", "not-a-key"}, Doing: "ubuntu:24.04 with 2 packages"})
	if pre, ready, have, _ := state(); !pre || ready || have != "bbbbbbbbbbbbbbbb" || events() != 0 {
		t.Fatalf("downloading: %v %v %q, %d events", pre, ready, have, events())
	}
	ready := &proto.LabsPrefetchReport{Ready: true, Total: 3, Have: []string{"cccccccccccccccc", "bbbbbbbbbbbbbbbb"},
		Failed: []proto.LabPrefetchFailure{{Key: "dddddddddddddddd", Image: "rockylinux:9.3", Error: "no network"}}}
	record(ready)
	record(ready)
	_, ok, have, fetch := state()
	var f labsFetch
	json.Unmarshal([]byte(fetch), &f)
	if !ok || have != "bbbbbbbbbbbbbbbb,cccccccccccccccc" || f.Have != 2 || f.Total != 3 || len(f.Failed) != 1 || events() != 1 {
		t.Fatalf("ready: %v %q %+v, %d events", ok, have, f, events())
	}
	record(nil)
	if pre, ready, have, _ := state(); pre || ready || have != "" {
		t.Fatalf("an agent that doesn't download ahead: %v %v %q", pre, ready, have)
	}
}
