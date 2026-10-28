package cp

import (
	"net/http"
	"os"
	"testing"
	"time"

	"fyp/internal/proto"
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
