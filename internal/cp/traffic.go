package cp

import (
	"bytes"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Request numbers (decision 0031): the agents count what visitors ask each
// copy (agent/traffic.go) and send it with the copy's readings. Kept as:
//
//	cc_http_requests{machine,instance}       requests in the reading's 5 s
//	cc_http_errors{machine,instance}         of them, 5xx answers and refused connections
//	cc_http_client_errors{machine,instance}  of them, 4xx answers
//	cc_http_ms_sum{machine,instance}         the answers' times, added up
//	cc_http_timed{machine,instance}          answers timed
//	cc_http_ms_bucket{machine,instance,le}   answers within le ms (le="+Inf": all timed)
//
// A reading with no requests has no traffic, so nothing is written for it.

// trafficPoint is one step of an app's request graphs.
type trafficPoint struct {
	At           int64    `json:"t"`
	Requests     float64  `json:"requests"`         // a minute
	Errors       float64  `json:"errors"`           // a minute: 5xx answers and refused connections
	ClientErrors float64  `json:"client_errors"`    // a minute: 4xx answers
	MsAvg        *float64 `json:"ms_avg,omitempty"` // the average answer's time, when there were answers
	MsP95        *float64 `json:"ms_p95,omitempty"` // 95 in 100 answers took at most this (VictoriaMetrics only)
}

// writeTraffic adds a reading's traffic, in Prometheus text format.
func writeTraffic(b *bytes.Buffer, machine string, s proto.Sample) {
	t := s.Traffic
	if t == nil {
		return
	}
	labels := fmt.Sprintf(`machine=%q,instance=%q`, machine, vmInstance(s.Instance))
	fmt.Fprintf(b, "cc_http_requests{%s} %d %d\n", labels, t.Requests, s.At)
	fmt.Fprintf(b, "cc_http_errors{%s} %d %d\n", labels, t.Errors, s.At)
	fmt.Fprintf(b, "cc_http_client_errors{%s} %d %d\n", labels, t.ClientErrors, s.At)
	fmt.Fprintf(b, "cc_http_ms_sum{%s} %g %d\n", labels, t.MsSum, s.At)
	fmt.Fprintf(b, "cc_http_timed{%s} %d %d\n", labels, t.Timed, s.At)
	for i, le := range proto.TrafficBucketsMs {
		if i < len(t.Buckets) {
			fmt.Fprintf(b, "cc_http_ms_bucket{%s,le=%q} %d %d\n", labels, strconv.FormatFloat(le, 'g', -1, 64), t.Buckets[i], s.At)
		}
	}
	fmt.Fprintf(b, "cc_http_ms_bucket{%s,le=\"+Inf\"} %d %d\n", labels, t.Timed, s.At)
}

// trafficSeries: an app's copies' requests in steps over the window, a point
// for every step (no requests is a zero on the graph, not a gap a line is
// drawn across).
func (v *vmStore) trafficSeries(ids []string, window time.Duration) ([]trafficPoint, error) {
	if len(ids) == 0 {
		return []trafficPoint{}, nil
	}
	step := graphStep(window) / 1000
	sel := fmt.Sprintf(`{instance=~%q}`, strings.Join(ids, "|"))
	sumOf := func(metric string) string {
		return fmt.Sprintf("sum(sum_over_time(%s%s[%ds]))", metric, sel, step)
	}
	get := func(q string) (map[int64]float64, error) {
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
	perMinute := 60 / float64(step)
	reqs, err := get(sumOf("cc_http_requests") + " or vector(0)")
	if err != nil {
		return nil, err
	}
	errs, _ := get(sumOf("cc_http_errors"))
	client, _ := get(sumOf("cc_http_client_errors"))
	avg, _ := get(sumOf("cc_http_ms_sum") + " / " + sumOf("cc_http_timed"))
	p95, _ := get(fmt.Sprintf("histogram_quantile(0.95, sum(sum_over_time(cc_http_ms_bucket%s[%ds])) by (le))", sel, step))
	// VictoriaMetrics fills the newest point of a range from the one before it,
	// since it may be incomplete: right for an average, but it counted that
	// step's requests twice. The step still under way is left out.
	until := nowMS() - step*1000
	out := make([]trafficPoint, 0, len(reqs))
	for at, n := range reqs {
		if at > until {
			continue
		}
		p := trafficPoint{At: at, Requests: n * perMinute, Errors: errs[at] * perMinute, ClientErrors: client[at] * perMinute}
		if a, ok := avg[at]; ok && !math.IsNaN(a) && !math.IsInf(a, 0) {
			p.MsAvg = &a
		}
		if q, ok := p95[at]; ok && !math.IsNaN(q) && !math.IsInf(q, 0) {
			p.MsP95 = &q
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out, nil
}

// trafficSeries from the SQLite store, a point for every step: no 95th
// percentile there.
func (m *metricsStore) trafficSeries(ids []string, window time.Duration) ([]trafficPoint, error) {
	if len(ids) == 0 {
		return []trafficPoint{}, nil
	}
	step := graphStep(window)
	args := []any{step, step}
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, nowMS()-window.Milliseconds())
	rows, err := m.db.Query(`SELECT (at / ?) * ? AS t, SUM(req), SUM(err5), SUM(err4), SUM(ms_sum), SUM(timed)
FROM samples WHERE instance IN (?`+strings.Repeat(",?", len(ids)-1)+`) AND at >= ? AND req > 0 GROUP BY t ORDER BY t`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	perMinute := 60_000 / float64(step)
	byStep := map[int64]trafficPoint{}
	for rows.Next() {
		var p trafficPoint
		var req, e5, e4, timed int64
		var msSum float64
		if err := rows.Scan(&p.At, &req, &e5, &e4, &msSum, &timed); err != nil {
			return nil, err
		}
		p.Requests, p.Errors, p.ClientErrors = float64(req)*perMinute, float64(e5)*perMinute, float64(e4)*perMinute
		if timed > 0 {
			a := msSum / float64(timed)
			p.MsAvg = &a
		}
		byStep[p.At] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	now := nowMS()
	out := []trafficPoint{}
	for t := (now - window.Milliseconds()) / step * step; t <= now; t += step {
		p, ok := byStep[t]
		if !ok {
			p = trafficPoint{At: t}
		}
		out = append(out, p)
	}
	return out, nil
}
