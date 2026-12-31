package cp

import (
	"net"
	"testing"

	"github.com/andydunstall/yamux"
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
	if id, ok := s.labMachineWithRoom(1024, "", "amd64", "", false, false); !ok || id != "m-big" {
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
	if id, ok := s.labMachineWithRoom(1024, "", "amd64", "", false, false); !ok || id != "m-small" {
		t.Fatalf("m-small's tunnel is up: %q %v", id, ok)
	}
	// Too big for the connected one: the other still takes it.
	if id, ok := s.labMachineWithRoom(4096, "", "amd64", "", false, false); !ok || id != "m-big" {
		t.Fatalf("only m-big has room: %q %v", id, ok)
	}
	if _, ok := s.labMachineWithRoom(16384, "", "amd64", "", false, false); ok {
		t.Fatal("nobody has 16 GB")
	}
}
