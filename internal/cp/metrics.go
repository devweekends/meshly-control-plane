package cp

import (
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Metrics ingest: the readings agents send with each sync, one every ~5 s for
// the whole device, for all of the platform's containers on it together, and
// for each instance; plus platform-wide numbers the control plane works out
// every minute. Production keeps them in VictoriaMetrics (metrics_vm.go). With
// no VictoriaMetrics configured, the SQLite store below keeps machine and
// instance readings for a day, so development needs nothing extra.

type metricsBackend interface {
	add(machine string, ss []proto.Sample)
	machineSeries(machine, instance string, window time.Duration) ([]point, error)
	instancesSeries(ids []string, window time.Duration) ([]point, error)
	trafficSeries(ids []string, window time.Duration) ([]trafficPoint, error) // traffic.go
	// addPlatform and trend are for platform-wide numbers (VictoriaMetrics only).
	addPlatform(ps []platformSample)
	trend(query, byLabel string, window time.Duration) (map[string][]tsPoint, error)
	Close()
}

// platformSample is one platform-wide number, e.g. capacity units by status.
type platformSample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// tsPoint is one step of a trend line.
type tsPoint struct {
	At int64   `json:"t"`
	V  float64 `json:"v"`
}

const metricsKeep = 24 * time.Hour

func (m *metricsStore) addPlatform([]platformSample) {}

func (m *metricsStore) trend(string, string, time.Duration) (map[string][]tsPoint, error) {
	return map[string][]tsPoint{}, nil
}

type metricsStore struct {
	db   *sql.DB
	in   chan metricsBatch
	done chan struct{}
}

type metricsBatch struct {
	machine string
	samples []proto.Sample
}

func openMetrics(path string) (*metricsStore, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2) // one writer, one reader: WAL lets graphs read while readings land
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS samples(
  machine_id TEXT NOT NULL, instance TEXT NOT NULL, at INTEGER NOT NULL,
  cpu_pct REAL NOT NULL, cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL, mem_total_mb INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(machine_id, instance, at)) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS samples_instance ON samples(instance, at);`); err != nil {
		db.Close()
		return nil, fmt.Errorf("metrics schema: %w", err)
	}
	// Request numbers (traffic.go), added later: a store from before gets them
	// here, and SQLite says "duplicate column" once they are there.
	for _, col := range []string{"req INTEGER NOT NULL DEFAULT 0", "err5 INTEGER NOT NULL DEFAULT 0",
		"err4 INTEGER NOT NULL DEFAULT 0", "ms_sum REAL NOT NULL DEFAULT 0", "timed INTEGER NOT NULL DEFAULT 0"} {
		if _, err := db.Exec(`ALTER TABLE samples ADD COLUMN ` + col); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			db.Close()
			return nil, fmt.Errorf("metrics schema: %w", err)
		}
	}
	m := &metricsStore{db: db, in: make(chan metricsBatch, 512), done: make(chan struct{})}
	go m.writeLoop()
	return m, nil
}

// add queues readings for writing. Under heavy load readings are dropped
// rather than slowing the sync that carried them.
func (m *metricsStore) add(machine string, ss []proto.Sample) {
	if len(ss) == 0 {
		return
	}
	select {
	case m.in <- metricsBatch{machine, ss}:
	default:
	}
}

func (m *metricsStore) writeLoop() {
	defer close(m.done)
	prune := time.NewTicker(10 * time.Minute)
	defer prune.Stop()
	for {
		select {
		case b, ok := <-m.in:
			if !ok {
				return
			}
			if err := m.write(b); err != nil {
				log.Printf("metrics: %v", err)
			}
		case <-prune.C:
			m.db.Exec(`DELETE FROM samples WHERE at < ?`, nowMS()-metricsKeep.Milliseconds())
		}
	}
}

// write stores a batch. A reading sent twice (a sync cut short and repeated)
// has the same key and is ignored the second time.
func (m *metricsStore) write(b metricsBatch) error {
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.Prepare(`INSERT OR IGNORE INTO samples(machine_id, instance, at, cpu_pct, cpu_milli, mem_mb, mem_total_mb,
  req, err5, err4, ms_sum, timed) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer st.Close()
	for _, s := range b.samples {
		var t proto.Traffic
		if s.Traffic != nil {
			t = *s.Traffic
		}
		if _, err := st.Exec(b.machine, s.Instance, s.At, s.CPUPct, s.CPUMilli, s.MemMB, s.MemTotalMB,
			t.Requests, t.Errors, t.ClientErrors, t.MsSum, t.Timed); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (m *metricsStore) Close() {
	close(m.in)
	<-m.done
	m.db.Close()
}

// point is one step of a graph: the average over the step.
type point struct {
	At       int64   `json:"t"`
	CPUPct   float64 `json:"cpu_pct"`
	CPUMilli int     `json:"cpu_milli"`
	MemMB    int     `json:"mem_mb"`
	MemTotal int     `json:"mem_total_mb,omitempty"`
}

// graphStep picks a step so a graph over the window has about 120 points.
func graphStep(window time.Duration) int64 {
	return max(5000, window.Milliseconds()/120)
}

// machineSeries is one machine's readings for instance key "" (the device) or
// "*" (all of Meshly's containers), averaged into steps.
func (m *metricsStore) machineSeries(machine, instance string, window time.Duration) ([]point, error) {
	step := graphStep(window)
	rows, err := m.db.Query(`SELECT (at / ?) * ?, AVG(cpu_pct), AVG(cpu_milli), AVG(mem_mb), MAX(mem_total_mb)
FROM samples WHERE machine_id = ? AND instance = ? AND at >= ? GROUP BY 1 ORDER BY 1`,
		step, step, machine, instance, nowMS()-window.Milliseconds())
	if err != nil {
		return nil, err
	}
	return scanPoints(rows)
}

// instancesSeries adds up the readings of several instances (an app's copies,
// wherever they ran), averaged into steps.
func (m *metricsStore) instancesSeries(ids []string, window time.Duration) ([]point, error) {
	if len(ids) == 0 {
		return []point{}, nil
	}
	step := graphStep(window)
	args := []any{step, step}
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, nowMS()-window.Milliseconds())
	rows, err := m.db.Query(`SELECT t, SUM(c), SUM(cm), SUM(mm), 0 FROM (
  SELECT (at / ?) * ? AS t, instance, AVG(cpu_pct) AS c, AVG(cpu_milli) AS cm, AVG(mem_mb) AS mm
  FROM samples WHERE instance IN (?`+strings.Repeat(",?", len(ids)-1)+`) AND at >= ? GROUP BY t, instance)
GROUP BY t ORDER BY t`, args...)
	if err != nil {
		return nil, err
	}
	return scanPoints(rows)
}

func scanPoints(rows *sql.Rows) ([]point, error) {
	defer rows.Close()
	out := []point{}
	for rows.Next() {
		var p point
		var cpuMilli, mem float64
		if err := rows.Scan(&p.At, &p.CPUPct, &cpuMilli, &mem, &p.MemTotal); err != nil {
			return nil, err
		}
		p.CPUMilli, p.MemMB = int(cpuMilli+0.5), int(mem+0.5)
		out = append(out, p)
	}
	return out, rows.Err()
}
