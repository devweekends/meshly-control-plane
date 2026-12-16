package cp

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func TestLogTail(t *testing.T) {
	lines := []proto.LogLine{{At: 10, Text: "a"}, {At: 20, Text: "b"}, {At: 30, Text: "c"}}
	fresh, newest := freshLines(lines, 20)
	if len(fresh) != 1 || fresh[0].Text != "c" || newest != 30 {
		t.Fatalf("fresh lines after 20: %+v, newest %d", fresh, newest)
	}
	if fresh, newest = freshLines(lines, 30); len(fresh) != 0 || newest != 30 {
		t.Fatalf("nothing is fresh after 30: %+v, %d", fresh, newest)
	}
	if got := appendTail("x\ny", lines[:2]); got != "x\ny\na\nb" {
		t.Fatalf("tail: %q", got)
	}
	var many []proto.LogLine
	for i := range 300 {
		many = append(many, proto.LogLine{At: int64(i + 1), Text: strings.Repeat("z", 99)})
	}
	got := appendTail("", many)
	if n := strings.Count(got, "\n") + 1; n > tailLines || len(got) > tailBytes || strings.HasPrefix(got, "\n") {
		t.Fatalf("tail kept %d lines, %d bytes", n, len(got))
	}
}

// testVLURL is VictoriaLogs for tests: TEST_VL_URL, or the local test container
// (podman run -p 127.0.0.1:9428:9428 victoriametrics/victoria-logs). "" = none.
func testVLURL() string {
	url := os.Getenv("TEST_VL_URL")
	if url == "" {
		url = "http://127.0.0.1:9428"
	}
	if resp, err := http.Get(url + "/health"); err != nil || resp.StatusCode != 200 {
		return ""
	}
	return url
}

// A copy's new lines reach the live view once each, however often an agent
// sends them, and the history in VictoriaLogs only to whoever may see the app.
func TestLogLines(t *testing.T) {
	vl := testVLURL()
	s, base := newTestServerWith(t, func(c *Config) { c.VLURL = vl })
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "m")
	m.sync(proto.SyncRequest{})
	for _, name := range []string{"web", "other"} {
		if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": name, "image": "docker.io/library/nginx", "port": 80}, nil); code != 200 {
			t.Fatalf("deploy %s: %d", name, code)
		}
	}
	s.assignOnce()
	s.assignOnce()
	d, _ := m.sync(proto.SyncRequest{})
	web, ok1 := findSpec(d, "web")
	other, ok2 := findSpec(d, "other")
	if !ok1 || !ok2 {
		t.Fatalf("not placed: %+v", d.Instances)
	}
	base0 := time.Now().Add(-time.Minute).UnixNano()
	line := func(i int, text string) proto.LogLine {
		return proto.LogLine{At: base0 + int64(i)*int64(time.Millisecond), Text: text}
	}
	report := func(lines ...proto.LogLine) {
		r := running(web.ID, other.ID)
		r.Instances[0].Lines = lines
		r.Instances[1].Lines = []proto.LogLine{line(1, "line 1 of other")}
		if _, code := m.sync(r); code != 200 {
			t.Fatalf("sync: %d", code)
		}
	}
	report(line(1, "line 1"), line(2, "line 2"), line(3, "GET /a.b 200"))
	report(line(2, "line 2"), line(3, "GET /a.b 200"), line(4, "line 4")) // the answer was lost: sent again, plus one

	var blocks []struct{ Instance, Logs string }
	alice.do("GET", "/api/v1/deployments/web/logs", nil, &blocks)
	if len(blocks) != 1 || blocks[0].Logs != "line 1\nline 2\nGET /a.b 200\nline 4" {
		t.Fatalf("live view: %+v", blocks)
	}
	bob := newWeb(t, base)
	signup(t, bob, "bob@example.com", roleConsumer, "")
	if code := bob.do("GET", "/api/v1/deployments/web/logs/history", nil, nil); code != 404 {
		t.Fatalf("someone else read the history: %d", code)
	}
	if vl == "" {
		if code := alice.do("GET", "/api/v1/deployments/web/logs/history", nil, nil); code != 501 {
			t.Fatalf("history without VictoriaLogs: %d", code)
		}
		t.Skip("no VictoriaLogs for tests: the history part is skipped")
	}

	type history struct {
		Lines []logLineView `json:"lines"`
	}
	search := func(q string) []string {
		var h history
		if code := alice.do("GET", "/api/v1/deployments/web/logs/history?minutes=10&q="+q, nil, &h); code != 200 {
			t.Fatalf("history %q: %d", q, code)
		}
		var texts []string
		for _, l := range h.Lines {
			if l.Instance != web.ID || l.Machine != "m" {
				t.Fatalf("line from elsewhere: %+v", l)
			}
			texts = append(texts, l.Text)
		}
		return texts
	}
	waitFor(t, "lines in VictoriaLogs", 15*time.Second, func() bool {
		http.Get(vl + "/internal/force_flush")
		return len(search("")) == 4
	})
	if got := strings.Join(search(""), "|"); got != "line 1|line 2|GET /a.b 200|line 4" {
		t.Fatalf("history, oldest first, each line once: %s", got)
	}
	if got := search("LINE%204"); len(got) != 1 || got[0] != "line 4" {
		t.Fatalf("search in any case: %v", got)
	}
	if got := search("a.b"); len(got) != 1 || len(search("a%2Ab")) != 0 || len(search("x%7C.*")) != 0 {
		t.Fatalf("what is typed is matched as text, not as a pattern: %v", got)
	}
}

// While someone follows an app's logs, its machine's syncs are answered within
// a second instead of being held: each answer brings the next sync with the
// new lines. Agents used to end the held sync early every 2 s to send them,
// never got an answer from a 10 s hold, and closed their tunnels after a
// minute without one: the app went down for as long as anyone watched.
func TestFollowingLogsShortensTheHold(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.Hold = 3 * time.Second })
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "m1")
	m.sync(proto.SyncRequest{})
	deploy(t, alice, map[string]any{"name": "shop", "image": "docker.io/alice/shop", "port": 8080})
	s.assignOnce()
	sp, ok := specOf(m)
	if !ok {
		t.Fatal("shop was not placed")
	}
	held := func() time.Duration {
		t0 := time.Now()
		m.sync(running(sp.ID))
		return time.Since(t0)
	}
	held() // the copy's first report may change what the machine is told
	if d := held(); d < 2*time.Second {
		t.Fatalf("with nobody following the logs, a sync was answered after %s, not held", d)
	}
	alice.do("GET", "/api/v1/deployments/shop/logs?follow=1", nil, nil)
	held() // following started: the machine is told at once
	if d := held(); d > 2*time.Second {
		t.Fatalf("while someone follows the logs, a sync was held %s", d)
	}
}
