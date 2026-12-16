package cp

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// A loop runs a round at each tick or wake-up, finishes the round it is in when
// the stop comes, and starts no round after it.
func TestLoopStops(t *testing.T) {
	s := &Server{stopping: make(chan struct{})}
	wake := make(chan struct{}, 1)
	var rounds atomic.Int64
	inRound, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	go func() {
		s.loop(time.Hour, wake, func() {
			if rounds.Add(1) == 1 {
				close(inRound)
				<-release // the first round is still running when the stop comes
			}
		})
		close(done)
	}()
	wake <- struct{}{}
	<-inRound
	close(s.stopping)
	select {
	case <-done:
		t.Fatal("the loop returned while a round was running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the loop did not stop after its round")
	}
	wake <- struct{}{} // nobody runs this one any more
	if n := rounds.Load(); n != 1 {
		t.Fatalf("rounds: %d, want 1", n)
	}
}

// Stopping answers a held agent sync at once, lets it finish, waits for the
// loops, refuses new connections, and returns nil.
func TestGracefulStop(t *testing.T) {
	s, _ := newTestServerWith(t, func(c *Config) { c.Hold = time.Minute; c.Drain = 5 * time.Second })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	served := make(chan error, 1)
	go func() { served <- s.serve(ctx, ln) }()
	base := "http://" + ln.Addr().String()

	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "m1")
	first, code := m.sync(proto.SyncRequest{}) // a new machine's first sync is answered at once
	if code != 200 {
		t.Fatalf("first sync: %d", code)
	}

	// The next sync has nothing new to hear, so it is held for up to a minute.
	held := make(chan int, 1)
	go func() {
		body, _ := json.Marshal(proto.SyncRequest{HaveVersion: first.Version,
			Host: proto.HostReport{MemTotalMB: 8000, MemAvailMB: 6000, FreeCPUMilli: 4000, FreeMemMB: 4000, HWCPUMilli: 8000, HWMemMB: 16000}})
		req, _ := http.NewRequest("POST", base+"/agent/v1/sync", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+m.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			held <- -1
			return
		}
		resp.Body.Close()
		held <- resp.StatusCode
	}()
	select {
	case c := <-held:
		t.Fatalf("the second sync was not held: %d", c)
	case <-time.After(300 * time.Millisecond):
	}

	began := time.Now()
	stop()
	select {
	case c := <-held:
		if c != 200 {
			t.Fatalf("the held sync, answered on the stop: %d, want 200", c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the held sync was not answered when the control plane stopped")
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return")
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Fatalf("stopping took %s, with nothing left in flight", took)
	}
	loopsDone := make(chan struct{})
	go func() { s.loops.Wait(); close(loopsDone) }()
	select {
	case <-loopsDone:
	case <-time.After(time.Second):
		t.Fatal("the background loops are still running")
	}
	if c, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second); err == nil {
		c.Close()
		t.Fatal("still taking connections after the stop")
	}
}
