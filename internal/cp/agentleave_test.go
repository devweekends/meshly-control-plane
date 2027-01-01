package cp

import (
	"net/http"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// A machine whose owner runs meshly leave --everything takes itself out of
// the pool with its own token, once; after that its token works no more
// (decision 0077).
func TestAgentLeave(t *testing.T) {
	s, base := newTestServer(t)
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "leaving")
	if _, code := m.sync(proto.SyncRequest{}); code != 200 {
		t.Fatalf("sync: %d", code)
	}
	leave := func(token string) int {
		req, _ := http.NewRequest("POST", base+"/agent/v1/leave", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := leave("not-a-token"); code != 401 {
		t.Fatalf("leave with a wrong token: %d, want 401", code)
	}
	if code := leave(m.token); code != 200 {
		t.Fatalf("leave: %d, want 200", code)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM machines WHERE id = ?`, m.id).Scan(&status); err != nil || status != "removed" {
		t.Fatalf("after leave the machine is %q (%v), want removed", status, err)
	}
	if code := leave(m.token); code != 401 {
		t.Fatalf("a second leave: %d, want 401 (gone already)", code)
	}
	if _, code := m.sync(proto.SyncRequest{}); code != 401 {
		t.Fatalf("a sync after leave: %d, want 401", code)
	}
}
