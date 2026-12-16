package cp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// VictoriaMetrics: readings are written in Prometheus text format to
// /api/v1/import/prometheus and graphs read with /api/v1/query_range. Kept for
// as long as VictoriaMetrics' -retentionPeriod (30 days on the server).
//
// Series (labels in braces):
//
//	cc_cpu_pct{machine,instance}       share of the device's CPU, 0 to 100
//	cc_cpu_milli{machine,instance}     CPU in use, 1000 = one core
//	cc_mem_mb{machine,instance}        memory in use
//	cc_mem_total_mb{machine,instance}  the device's memory (instance="device")
//	cc_http_…{machine,instance}        visitors' requests to a copy (traffic.go)
//
// where instance is "device" (the whole machine), "apps" (all the platform's
// containers on it) or an instance id. And, every minute, from the control plane:
//
//	cc_capacity_mem_mb{org,status} memory shared, by capacity status
//	cc_mem_free_mb{org}            of it, what apps can still get
//	cc_machines{org,status}        machines by status
//	cc_deployments{org,state}      apps by state
//	cc_failover_seconds{app}       how long the last failover took
//	cc_credits_billed{org}         credits billed in the last minute

type vmStore struct {
	url  string
	in   chan []byte
	done chan struct{}
	http *http.Client
}

func newVMStore(u string) *vmStore {
	v := &vmStore{url: strings.TrimSuffix(u, "/"), in: make(chan []byte, 512), done: make(chan struct{}),
		http: &http.Client{Timeout: 10 * time.Second}}
	go v.writeLoop()
	return v
}

func vmInstance(i string) string {
	switch i {
	case "":
		return "device"
	case "*":
		return "apps"
	}
	return i
}

func (v *vmStore) add(machine string, ss []proto.Sample) {
	if len(ss) == 0 {
		return
	}
	var b bytes.Buffer
	for _, s := range ss {
		labels := fmt.Sprintf(`{machine=%q,instance=%q}`, machine, vmInstance(s.Instance))
		fmt.Fprintf(&b, "cc_cpu_pct%s %g %d\n", labels, s.CPUPct, s.At)
		fmt.Fprintf(&b, "cc_cpu_milli%s %d %d\n", labels, s.CPUMilli, s.At)
		fmt.Fprintf(&b, "cc_mem_mb%s %d %d\n", labels, s.MemMB, s.At)
		if s.MemTotalMB > 0 {
			fmt.Fprintf(&b, "cc_mem_total_mb%s %d %d\n", labels, s.MemTotalMB, s.At)
		}
		writeTraffic(&b, machine, s)
	}
	v.queue(b.Bytes())
}

func (v *vmStore) addPlatform(ps []platformSample) {
	if len(ps) == 0 {
		return
	}
	var b bytes.Buffer
	now := nowMS()
	for _, p := range ps {
		keys := make([]string, 0, len(p.Labels))
		for k := range p.Labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = fmt.Sprintf("%s=%q", k, p.Labels[k])
		}
		fmt.Fprintf(&b, "%s{%s} %g %d\n", p.Name, strings.Join(parts, ","), p.Value, now)
	}
	v.queue(b.Bytes())
}

// queue hands a batch to the writer. Under heavy load readings are dropped
// rather than slowing the sync that carried them.
func (v *vmStore) queue(b []byte) {
	select {
	case v.in <- b:
	default:
	}
}

func (v *vmStore) writeLoop() {
	defer close(v.done)
	for b := range v.in {
		resp, err := v.http.Post(v.url+"/api/v1/import/prometheus", "text/plain", bytes.NewReader(b))
		if err != nil {
			log.Printf("metrics: %v", err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			log.Printf("metrics: VictoriaMetrics answered %s", resp.Status)
		}
	}
}

func (v *vmStore) Close() {
	close(v.in)
	<-v.done
}

// queryRange runs a PromQL/MetricsQL query over the window and returns each
// series' points keyed by the value of byLabel ("" when the series has none).
func (v *vmStore) queryRange(q, byLabel string, window time.Duration) (map[string][]tsPoint, error) {
	now := time.Now()
	step := graphStep(window) / 1000
	// latency_offset: VictoriaMetrics hides the last 30 s by default (data still
	// arriving); our graphs are live, and readings land within a sync.
	params := url.Values{"query": {q}, "start": {strconv.FormatInt(now.Add(-window).Unix(), 10)},
		"end": {strconv.FormatInt(now.Unix(), 10)}, "step": {strconv.FormatInt(step, 10)},
		"latency_offset": {"1s"}, "nocache": {"1"}}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", v.url+"/api/v1/query_range?"+params.Encode(), nil)
	resp, err := v.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("victoriametrics: %s", body.Error)
	}
	out := map[string][]tsPoint{}
	for _, r := range body.Data.Result {
		key := r.Metric[byLabel]
		for _, pair := range r.Values {
			ts, _ := pair[0].(float64)
			s, _ := pair[1].(string)
			f, _ := strconv.ParseFloat(s, 64)
			out[key] = append(out[key], tsPoint{At: int64(ts * 1000), V: f})
		}
	}
	return out, nil
}

func (v *vmStore) trend(query, byLabel string, window time.Duration) (map[string][]tsPoint, error) {
	return v.queryRange(query, byLabel, window)
}

// series runs one query per measure and merges them into graph points.
func (v *vmStore) series(selector, agg string, window time.Duration) ([]point, error) {
	step := graphStep(window) / 1000
	get := func(metric string) (map[int64]float64, error) {
		q := fmt.Sprintf("%s(avg_over_time(%s%s[%ds]))", agg, metric, selector, step)
		res, err := v.queryRange(q, "", window)
		if err != nil {
			return nil, err
		}
		m := map[int64]float64{}
		for _, p := range res[""] {
			m[p.At] = p.V
		}
		return m, nil
	}
	cpuPct, err := get("cc_cpu_pct")
	if err != nil {
		return nil, err
	}
	cpuMilli, _ := get("cc_cpu_milli")
	mem, _ := get("cc_mem_mb")
	total, _ := get("cc_mem_total_mb")
	out := []point{}
	for at, c := range cpuPct {
		out = append(out, point{At: at, CPUPct: c, CPUMilli: int(cpuMilli[at] + 0.5), MemMB: int(mem[at] + 0.5), MemTotal: int(total[at] + 0.5)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out, nil
}

func (v *vmStore) machineSeries(machine, instance string, window time.Duration) ([]point, error) {
	return v.series(fmt.Sprintf(`{machine=%q,instance=%q}`, machine, vmInstance(instance)), "max", window)
}

func (v *vmStore) instancesSeries(ids []string, window time.Duration) ([]point, error) {
	if len(ids) == 0 {
		return []point{}, nil
	}
	return v.series(fmt.Sprintf(`{instance=~%q}`, strings.Join(ids, "|")), "sum", window)
}

// platformMetricsLoop writes the platform-wide numbers every minute.
func (s *Server) platformMetricsLoop() {
	s.loop(time.Minute, nil, func() { s.metrics.addPlatform(s.platformSamples()) })
}

func orgLabel(org string) string {
	if org == "" {
		return "community"
	}
	return org
}

func (s *Server) platformSamples() []platformSample {
	var out []platformSample
	caps, _ := s.capacities(scope{All: true}, "")
	mem := map[[2]string]int{}
	free := map[string]int{}
	for _, c := range caps {
		mem[[2]string{orgLabel(c.OrgID), c.Status}] += c.AllocMem
		free[orgLabel(c.OrgID)] += c.FreeMem
	}
	for k, n := range mem {
		out = append(out, platformSample{"cc_capacity_mem_mb", map[string]string{"org": k[0], "status": k[1]}, float64(n)})
	}
	for org, n := range free {
		out = append(out, platformSample{"cc_mem_free_mb", map[string]string{"org": org}, float64(n)})
	}
	count := func(name, labelName, q string) {
		rows, err := s.db.Query(q)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var org, v string
			var n int
			rows.Scan(&org, &v, &n)
			out = append(out, platformSample{name, map[string]string{"org": orgLabel(org), labelName: v}, float64(n)})
		}
	}
	count("cc_machines", "status", `SELECT COALESCE(org_id, ''), status, COUNT(*) FROM machines WHERE status != 'removed' GROUP BY 1, 2`)
	count("cc_deployments", "state", `SELECT COALESCE(org_id, ''), state, COUNT(*) FROM workloads WHERE state != 'removed' GROUP BY 1, 2`)
	since := nowMS() - time.Minute.Milliseconds()
	rows, err := s.db.Query(`SELECT w.name, f.serving_at - f.down_at FROM failovers f JOIN workloads w ON w.id = f.workload_id
WHERE f.serving_at > ?`, since)
	if err == nil {
		for rows.Next() {
			var app string
			var ms int64
			rows.Scan(&app, &ms)
			out = append(out, platformSample{"cc_failover_seconds", map[string]string{"app": app}, float64(ms) / 1000})
		}
		rows.Close()
	}
	rows, err = s.db.Query(`SELECT COALESCE(l.org_id, ''), COALESCE(SUM(-x.delta_mc), 0) FROM credit_ledger x JOIN leases l ON l.id = x.lease_id
WHERE x.at > ? AND x.delta_mc < 0 GROUP BY 1`, since)
	if err == nil {
		for rows.Next() {
			var org string
			var mc int64
			rows.Scan(&org, &mc)
			out = append(out, platformSample{"cc_credits_billed", map[string]string{"org": orgLabel(org)}, float64(mc) / 1000})
		}
		rows.Close()
	}
	return out
}
