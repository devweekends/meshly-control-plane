package cp

import (
	"encoding/json"
	"net"
	"testing"

	"github.com/andydunstall/yamux"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/tunnel"
)

// A lab session goes to a machine whose agent's tunnel is up, even with less
// room, since a learner's terminal can't reach one whose tunnel is down; with
// no tunnel up anywhere, the roomiest still takes it.
func TestLabPlacementPrefersConnected(t *testing.T) {
	s, _ := newTestServer(t)
	for _, m := range []struct {
		id  string
		mem int
	}{{"m-big", 8192}, {"m-small", 2048}} {
		if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, os, arch)
VALUES (?, ?, 'x-'||?, 4000, ?, 'online', ?, ?, ?, 'labs', TRUE, 'linux', 'amd64')`, m.id, m.id, m.id, m.mem, nowMS(), nowMS(), nowMS()); err != nil {
			t.Fatal(err)
		}
	}
	if id, ok := s.labMachineWithRoom(1024, "", "amd64", labNeeds{}); !ok || id != "m-big" {
		t.Fatalf("no tunnel up anywhere: %q %v", id, ok)
	}

	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	sess, err := yamux.Client(a, tunnel.Yamux())
	if err != nil {
		t.Fatal(err)
	}
	go yamux.Server(b, tunnel.Yamux())
	s.agentTunnels().set("m-small", sess)
	if id, ok := s.labMachineWithRoom(1024, "", "amd64", labNeeds{}); !ok || id != "m-small" {
		t.Fatalf("m-small's tunnel is up: %q %v", id, ok)
	}
	// Too big for the connected one: the other still takes it.
	if id, ok := s.labMachineWithRoom(4096, "", "amd64", labNeeds{}); !ok || id != "m-big" {
		t.Fatalf("only m-big has room: %q %v", id, ok)
	}
	if _, ok := s.labMachineWithRoom(16384, "", "amd64", labNeeds{}); ok {
		t.Fatal("nobody has 16 GB")
	}
}

// A lab that starts a Kubernetes control plane goes to a machine that isn't a
// Mac first, even one without its downloads: on a Mac its setup takes minutes
// or fails (labRunsCluster). Other labs still go first to the machine that
// holds their downloads, a Mac or not, and a Mac still takes a Kubernetes lab
// when no other machine has room.
func TestLabPlacementKubernetesOffMac(t *testing.T) {
	k8s := proto.LabMachineSpec{Name: "k8s1", Image: "ubuntu:24.04", Packages: []string{"curl"},
		Build: "curl -fsSLo /usr/local/bin/kwokctl https://example.test/v0.7.0/kwokctl", Setup: "kwokctl create cluster --name lab", MemMB: 1536}
	plain := proto.LabMachineSpec{Name: "web", Image: "ubuntu:24.04", Packages: []string{"openssh-server"}, Setup: "useradd deploy", MemMB: 512}
	for _, c := range []struct {
		build, setup, boot string
		want               bool
	}{
		{"", "", "kwokctl start cluster --name lab", true},
		{"curl -sfL https://get.k3s.io | sh -", "", "", true},
		{"", "kind create cluster --name dev", "", true},
		{"", "kubeadm init --pod-network-cidr=10.244.0.0/16", "", true},
		{"", "minikube start --driver=none", "", true},
		{"apt-get install -y kubectl", "kubectl apply -f /root/app.yaml", "", false},
		{"", "echo 'kind: Deployment' > /root/app.yaml", "", false},
	} {
		m := proto.LabMachineSpec{Name: "m", Image: "ubuntu:24.04", Build: c.build, Setup: c.setup, Boot: c.boot}
		if got := labRunsCluster([]proto.LabMachineSpec{plain, m}); got != c.want {
			t.Errorf("labRunsCluster(build %q, setup %q, boot %q) = %v, want %v", c.build, c.setup, c.boot, got, c.want)
		}
	}
	if !labRunsCluster([]proto.LabMachineSpec{plain, k8s}) || labRunsCluster([]proto.LabMachineSpec{plain}) {
		t.Fatal("labRunsCluster: the kwokctl lab starts a cluster, the plain one doesn't")
	}

	s, _ := newTestServer(t)
	k, p := labDownloads([]proto.LabMachineSpec{k8s}), labDownloads([]proto.LabMachineSpec{plain})
	addLabMachine(t, s, "m-mac", "arm64", 16384, "os = 'mac', labs_prefetch = true, labs_ready = true, labs_have = '"+k+","+p+"'")
	addLabMachine(t, s, "m-linux", "arm64", 4096, "labs_prefetch = true, labs_ready = true")
	if id, ok := s.labMachineWithRoom(512, "", "arm64", labNeeds{downloads: p}); !ok || id != "m-mac" {
		t.Fatalf("a lab without a cluster goes to the machine holding its downloads: %q %v", id, ok)
	}
	if id, ok := s.labMachineWithRoom(1536, "", "arm64", labNeeds{downloads: k, cluster: true}); !ok || id != "m-linux" {
		t.Fatalf("a Kubernetes lab goes to the machine that isn't a Mac: %q %v", id, ok)
	}
	if id, ok := s.labMachineWithRoom(8192, "", "arm64", labNeeds{downloads: k, cluster: true}); !ok || id != "m-mac" {
		t.Fatalf("only the Mac has room for it: %q %v", id, ok)
	}

	// placeLabs reads it from the session's machines.
	now := nowMS()
	for _, l := range []struct {
		id        string
		m         proto.LabMachineSpec
		downloads string
	}{{"lab-k8s", k8s, k}, {"lab-plain", plain, p}} {
		spec, _ := json.Marshal([]proto.LabMachineSpec{l.m})
		if _, err := s.db.Exec(`INSERT INTO lab_sessions(id, learner, lab_slug, spec, mem_mb, state, idle_seconds, created_at, expires_at, last_active_at, kind, arches, downloads)
VALUES (?, 'learner', ?, ?, ?, 'starting', 600, ?, ?, ?, 'lab', 'arm64', ?)`, l.id, l.id, string(spec), l.m.MemMB, now, now+3600000, now, l.downloads); err != nil {
			t.Fatal(err)
		}
	}
	s.placeLabs()
	for id, want := range map[string]string{"lab-k8s": "m-linux", "lab-plain": "m-mac"} {
		var got string
		s.db.QueryRow(`SELECT machine_id FROM lab_sessions WHERE id = ?`, id).Scan(&got)
		if got != want {
			t.Errorf("placeLabs put %s on %q, want %q", id, got, want)
		}
	}
}
