package cp

import (
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Decision 0032: what a copy's app really listens on reaches its page, and a
// port is changed like the variables, one copy at a time and back on failure.

func TestListeningPortsReachTheAppsPage(t *testing.T) {
	_, alice, _, m, sp := configSetup(t, nil)
	r := running(sp.ID)
	r.Instances[0].Listening = []proto.ListenPort{{Port: 5672}, {Port: 15672}, {Port: 25672, Loopback: true}}
	m.sync(r)
	dep := getDeployment(t, alice, "shop")
	var got *[]proto.ListenPort
	for _, c := range dep.Copies {
		if c.ID == sp.ID {
			got = c.Listening
		}
	}
	if got == nil || len(*got) != 3 || (*got)[1].Port != 15672 || !(*got)[2].Loopback {
		t.Fatalf("listening on the app's page: %+v", got)
	}
	// An agent that says nothing (an older one) leaves what is known.
	m.sync(running(sp.ID))
	for _, c := range getDeployment(t, alice, "shop").Copies {
		if c.ID == sp.ID && (c.Listening == nil || len(*c.Listening) != 3) {
			t.Fatalf("a report without ports forgot them: %+v", c.Listening)
		}
	}
}

func TestPortChangeReplacesCopiesAndKeepsTheRest(t *testing.T) {
	s, alice, ms, oldM, old := configSetup(t, map[string]any{"secrets": []map[string]string{{"name": "DB_PASSWORD", "value": "pw"}}})
	// Only a port: the variables and the secret stay.
	if r := setConfig(t, alice, "shop", map[string]any{"port": 15672}, 200); !r.Changed || !r.Rolling {
		t.Fatalf("%+v", r)
	}
	s.assignOnce()
	newM := other(oldM, ms)
	nw, ok := specOf(newM)
	if !ok || nw.ID == old.ID || nw.Port != 15672 || nw.Env["GREETING"] != "hello" || nw.Env["DB_PASSWORD"] != "pw" {
		t.Fatalf("the new copy: %+v", nw)
	}
	if _, ok := specOf(oldM); !ok {
		t.Fatal("the old copy stopped before the new one served")
	}
	// The new copy fails: the app goes back to its old port.
	newM.sync(proto.SyncRequest{Instances: []proto.InstanceReport{{ID: nw.ID, State: proto.StateFailed, Error: "unhealthy: port 15672 refuses connections"}}})
	s.assignOnce()
	if dep := getDeployment(t, alice, "shop"); dep.Port != 8080 || dep.Rollout != nil {
		t.Fatalf("after the failure the port should be 8080 again: %+v", dep)
	}
	// Refused: a port out of range.
	setConfig(t, alice, "shop", map[string]any{"port": 70000}, 400)
}
