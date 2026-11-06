package cp

import (
	"testing"
	"time"

	"fyp/internal/proto"
)

// Builders run no apps: placement skips them, a machine that becomes one hands
// its copies on, and only the platform admin decides which machines they are.
func TestBuilderRole(t *testing.T) {
	s, base := newTestServer(t)
	root := newWeb(t, base)
	signup(t, root, "root@example.com", roleConsumer, "") // the first account: platform admin
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var ms []*agentClient
	for _, name := range []string{"m1", "m2"} {
		k, _ := s.createKey("", "", "", 1, time.Hour)
		m := enroll(t, base, k.Key, name)
		m.sync(proto.SyncRequest{})
		ms = append(ms, m)
	}
	m1, m2 := ms[0], ms[1]
	setRole := func(cl *client, m *agentClient, role string) int {
		return cl.do("PUT", "/api/v1/admin/machines/"+m.id+"/role", map[string]string{"role": role}, nil)
	}
	if code := setRole(alice, m1, machineBuilder); code != 403 {
		t.Fatalf("a consumer made a builder: %d", code)
	}
	if code := setRole(root, m1, "chef"); code != 400 {
		t.Fatalf("an unknown role: %d", code)
	}
	if code := setRole(root, m1, machineBuilder); code != 200 {
		t.Fatalf("make m1 a builder: %d", code)
	}
	var pool poolView
	alice.do("GET", "/api/v1/pool", nil, &pool)
	if pool.Machines != 1 {
		t.Fatalf("the pool counts the builder: %d machines", pool.Machines)
	}

	deploy(t, alice, map[string]any{"name": "shop", "image": "docker.io/alice/shop", "port": 8080})
	s.assignOnce()
	if _, ok := specOf(m1); ok {
		t.Fatal("an app was placed on the builder")
	}
	sp, ok := specOf(m2)
	if !ok {
		t.Fatal("shop was not placed on m2")
	}
	m2.sync(running(sp.ID))

	// m2 becomes a builder too: its copy goes, and with no machine left for
	// apps, shop waits.
	if code := setRole(root, m2, machineBuilder); code != 200 {
		t.Fatalf("make m2 a builder: %d", code)
	}
	s.assignOnce()
	if _, ok := specOf(m2); ok {
		t.Fatal("a builder kept an app's copy")
	}
	var state string
	s.db.QueryRow(`SELECT state FROM instances WHERE id = ?`, sp.ID).Scan(&state)
	if state != proto.StateEvicted {
		t.Fatalf("the copy on the new builder is %q, want evicted", state)
	}
	var live int
	s.db.QueryRow(`SELECT COUNT(*) FROM instances WHERE workload_id = (SELECT id FROM workloads WHERE name = 'shop') AND state IN `+active).Scan(&live)
	if live != 0 {
		t.Fatalf("shop has %d copies with only builders online", live)
	}

	// m1 runs apps again, and shop comes back on it.
	if code := setRole(root, m1, ""); code != 200 {
		t.Fatalf("make m1 an ordinary machine: %d", code)
	}
	s.assignOnce()
	if _, ok := specOf(m1); !ok {
		t.Fatal("shop did not come back on m1")
	}
}
