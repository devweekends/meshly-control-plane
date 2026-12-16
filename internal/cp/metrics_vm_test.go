package cp

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Readings written to VictoriaMetrics come back as graph points: TEST_VM_URL,
// or the local test container (podman run -p 127.0.0.1:8428:8428 victoriametrics/victoria-metrics).
func TestVictoriaMetrics(t *testing.T) {
	url := os.Getenv("TEST_VM_URL")
	if url == "" {
		url = "http://127.0.0.1:8428"
	}
	if resp, err := http.Get(url + "/health"); err != nil || resp.StatusCode != 200 {
		t.Skipf("no VictoriaMetrics for tests (%v)", err)
	}
	vm := newVMStore(url)
	defer vm.Close()
	machine, inst := newID("m-test"), newID("i-test")
	now := nowMS()
	vm.add(machine, []proto.Sample{
		{At: now - 10_000, Instance: "", CPUPct: 40, CPUMilli: 1600, MemMB: 3000, MemTotalMB: 8000},
		{At: now - 10_000, Instance: inst, CPUPct: 5, CPUMilli: 120, MemMB: 64},
	})
	waitFor(t, "readings in VictoriaMetrics", 15*time.Second, func() bool {
		http.Get(url + "/internal/force_flush")
		dev, err1 := vm.machineSeries(machine, "", 10*time.Minute)
		app, err2 := vm.instancesSeries([]string{inst}, 10*time.Minute)
		return err1 == nil && err2 == nil && len(dev) > 0 && dev[len(dev)-1].MemTotal == 8000 &&
			len(app) > 0 && app[len(app)-1].CPUMilli == 120
	})

	// Request numbers (decision 0031): ten requests in one reading, two of them
	// failed, 50 ms each on average; the slowest tenth over 100 ms.
	web := newID("i-test")
	vm.add(machine, []proto.Sample{{At: now - 10_000, Instance: web, CPUMilli: 100, MemMB: 64, Traffic: &proto.Traffic{
		Requests: 10, Errors: 2, ClientErrors: 1, MsSum: 500, Timed: 10, Buckets: []int{0, 2, 5, 9, 10, 10, 10, 10, 10, 10}}}})
	waitFor(t, "requests in VictoriaMetrics", 15*time.Second, func() bool {
		http.Get(url + "/internal/force_flush")
		tr, err := vm.trafficSeries([]string{web}, 10*time.Minute)
		if err != nil {
			return false
		}
		var busy []trafficPoint // the one step with the reading; the others are zeros
		for _, p := range tr {
			if p.Requests > 0 {
				busy = append(busy, p)
			}
		}
		if len(busy) != 1 || len(tr) < 100 {
			return false
		}
		p := busy[0]
		return p.Errors > 0 && p.MsAvg != nil && *p.MsAvg == 50 && p.MsP95 != nil && *p.MsP95 > 50 && *p.MsP95 <= 250
	})
}

// The SQLite store, for development, keeps request numbers too (no 95th percentile).
func TestSQLiteMetricsKeepRequests(t *testing.T) {
	m, err := openMetrics(t.TempDir() + "/metrics.db")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	now := nowMS()
	if err := m.write(metricsBatch{"m-1", []proto.Sample{
		{At: now - 10_000, Instance: "i-1", CPUMilli: 100, MemMB: 64, Traffic: &proto.Traffic{Requests: 6, Errors: 1, MsSum: 120, Timed: 6}},
		{At: now - 5_000, Instance: "i-1", CPUMilli: 100, MemMB: 64},
	}}); err != nil {
		t.Fatal(err)
	}
	tr, err := m.trafficSeries([]string{"i-1"}, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// Every step has a point: the quiet ones are zeros, not gaps.
	var busy []trafficPoint
	for _, p := range tr {
		if p.Requests > 0 {
			busy = append(busy, p)
		}
	}
	if len(tr) < 100 || len(busy) != 1 || busy[0].MsAvg == nil || *busy[0].MsAvg != 20 || busy[0].Errors <= 0 || busy[0].MsP95 != nil {
		t.Fatalf("traffic: %d points, busy %+v", len(tr), busy)
	}
}

func waitFor(t *testing.T, what string, limit time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}
