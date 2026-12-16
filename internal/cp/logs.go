package cp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Log lines: every sync brings the lines each copy wrote since the last one
// that got an answer. The control plane keeps:
//
//   - each copy's latest lines (tailLines) in Postgres, instances.output: the
//     dashboard's live view, and why a copy that ended failed;
//   - every line in VictoriaLogs (-vl-url), when it is set: the history the
//     dashboard searches, for as long as VictoriaLogs' -retentionPeriod (7 days
//     on the server).
//
// A line in VictoriaLogs has the fields:
//
//	_time, _msg     when the copy wrote it, and the line
//	app             the deployment's id (a deleted app's name can be taken again; its id never is)
//	instance        the copy
//	org             the organization's id, or "community"
//	name, machine, machine_name   the app's name, the machine's id and name
//
// org, app and instance are its stream fields. Only the control plane reads
// VictoriaLogs, after checking the person may see the app.

// tailLines and tailBytes bound each copy's latest lines in Postgres.
const (
	tailLines = 200
	tailBytes = 16 << 10
)

// freshLines drops the lines the control plane already has (at or before at, in
// Unix ns) and returns the others with the newest time among them.
func freshLines(lines []proto.LogLine, at int64) ([]proto.LogLine, int64) {
	var out []proto.LogLine
	newest := at
	for _, l := range lines {
		if l.At > at {
			out = append(out, l)
			newest = max(newest, l.At)
		}
	}
	return out, newest
}

// appendTail adds lines to a copy's latest lines and keeps the last tailLines
// of them, within tailBytes.
func appendTail(tail string, lines []proto.LogLine) string {
	all := []string{}
	if tail != "" {
		all = strings.Split(tail, "\n")
	}
	for _, l := range lines {
		all = append(all, l.Text)
	}
	if len(all) > tailLines {
		all = all[len(all)-tailLines:]
	}
	out := strings.Join(all, "\n")
	if len(out) > tailBytes {
		out = out[len(out)-tailBytes:]
		if i := strings.IndexByte(out, '\n'); i >= 0 {
			out = out[i+1:] // whole lines only
		}
	}
	return out
}

type logLabels struct{ org, app, name, instance, machine, machineName string }

// logRecord is one line as VictoriaLogs' /insert/jsonline takes it.
type logRecord struct {
	Time        string `json:"_time"`
	Msg         string `json:"_msg"`
	Org         string `json:"org"`
	App         string `json:"app"`
	Name        string `json:"name"`
	Instance    string `json:"instance"`
	Machine     string `json:"machine"`
	MachineName string `json:"machine_name"`
}

func logRecords(lines []proto.LogLine, l logLabels) []logRecord {
	out := make([]logRecord, 0, len(lines))
	for _, line := range lines {
		msg := line.Text
		if strings.TrimSpace(msg) == "" {
			msg = " " // VictoriaLogs stores an empty line as a "missing _msg field" notice
		}
		out = append(out, logRecord{Time: time.Unix(0, line.At).UTC().Format(time.RFC3339Nano), Msg: msg,
			Org: orgLabel(l.org), App: l.app, Name: l.name, Instance: l.instance, Machine: l.machine, MachineName: l.machineName})
	}
	return out
}

type logStore struct {
	url  string
	in   chan []byte
	done chan struct{}
	http *http.Client
}

func newLogStore(u string) *logStore {
	l := &logStore{url: strings.TrimSuffix(u, "/"), in: make(chan []byte, 512), done: make(chan struct{}),
		http: &http.Client{Timeout: 10 * time.Second}}
	go l.writeLoop()
	return l
}

// add hands lines to the writer. Under heavy load they are dropped rather than
// slowing the sync that carried them (the copy's latest lines are still in Postgres).
func (l *logStore) add(rs []logRecord) {
	if len(rs) == 0 {
		return
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, r := range rs {
		enc.Encode(r)
	}
	select {
	case l.in <- b.Bytes():
	default:
	}
}

func (l *logStore) writeLoop() {
	defer close(l.done)
	for b := range l.in {
		resp, err := l.http.Post(l.url+"/insert/jsonline?_stream_fields=org,app,instance", "application/stream+json", bytes.NewReader(b))
		if err != nil {
			log.Printf("logs: %v", err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			log.Printf("logs: VictoriaLogs answered %s", resp.Status)
		}
	}
}

func (l *logStore) Close() {
	close(l.in)
	<-l.done
}

// logLineView is one line of an app's history, as the dashboard shows it.
type logLineView struct {
	At       int64  `json:"at"` // ms
	Instance string `json:"instance"`
	Machine  string `json:"machine"`
	Text     string `json:"text"`
	ns       int64  // the exact time, for the order
}

// search returns an app's newest lines in the window, at most limit of them,
// oldest first. text, when set, keeps the lines that contain it, in any case;
// instance, when set, only that copy's lines.
func (l *logStore) search(app, instance, text string, window time.Duration, limit int) ([]logLineView, error) {
	// Everything the person typed goes inside quoted, escaped values: it can
	// only narrow this app's lines, never widen them.
	q := "{app=" + strconv.Quote(app)
	if instance != "" {
		q += ",instance=" + strconv.Quote(instance)
	}
	q += "}"
	if text != "" {
		q += " ~" + strconv.Quote("(?i)"+regexp.QuoteMeta(text))
	}
	q += " | fields _time, _msg, instance, machine_name"
	now := time.Now()
	form := url.Values{"query": {q}, "limit": {strconv.Itoa(limit)},
		"start": {now.Add(-window).UTC().Format(time.RFC3339)}, "end": {now.UTC().Format(time.RFC3339)}}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, l.url+"/select/logsql/query", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := l.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var b bytes.Buffer
		b.ReadFrom(resp.Body)
		return nil, fmt.Errorf("victorialogs: %s: %s", resp.Status, strings.TrimSpace(b.String()))
	}
	out := []logLineView{}
	sc := bufio.NewScanner(resp.Body) // one JSON object a line
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r struct {
			Time     string `json:"_time"`
			Msg      string `json:"_msg"`
			Instance string `json:"instance"`
			Machine  string `json:"machine_name"`
		}
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		t, _ := time.Parse(time.RFC3339Nano, r.Time)
		out = append(out, logLineView{At: t.UnixMilli(), Instance: r.Instance, Machine: r.Machine, Text: r.Msg, ns: t.UnixNano()})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ns < out[j].ns })
	return out, sc.Err()
}
