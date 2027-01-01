package cp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Jobs: a container that runs to completion (a backup, a report, a batch),
// started by hand or on a cron schedule. They suit laptops: a run whose
// machine goes away simply runs again on another one.
//
// A job is the definition (image, command, size, schedule and rules). Each
// run is an ordinary workload of kind 'job' with job_id set, so the scheduler
// places it, liveness re-queues it when its machine is lost, and the meter
// bills it, exactly as for the one-off jobs the admin CLI starts. This file
// adds what a schedule needs on top:
//
//	cronLoop      every cronEvery: start the runs that are due, end the ones
//	              that ran past their time limit
//	overlap       what a due run does while an earlier one is still going:
//	              skip it, allow both, or replace the old one
//	retries       a run that exits with an error, or whose machine is lost,
//	              runs again, up to its job's retries (api.go, liveness.go)
//	billing       per run-minute: a run's lease is billed in whole minutes,
//	              rounded up when it ends (leases.go)
//
// If the control plane was down when runs were due, the next tick starts one
// run, not one per missed time: a backup that missed three slots needs one
// backup now, not three at once.

const (
	overlapSkip    = "skip"
	overlapAllow   = "allow"
	overlapReplace = "replace"

	cronEvery        = 5 * time.Second
	jobMaxRetries    = 5
	jobMaxMinutesCap = 24 * 60 // a run may last at most a day
	runHistory       = 50      // runs shown on a job's page
)

// Run states, kept in workloads.state. queued and running are the scheduler's
// own; the others are final.
const (
	runQueued    = "queued"
	runRunning   = "running"
	runDone      = "done"
	runFailed    = "failed"
	runTimedOut  = "timed_out"
	runSkipped   = "skipped"
	runCancelled = "cancelled"
)

const runActive = `('queued','running')`

type jobRow struct {
	id, name, image, cmd, env, size, schedule, tz, overlap, owner, ownerEmail, createdBy, orgID, orgName string
	cpu, mem, units, retries, maxMinutes                                                                 int
	enabled                                                                                              bool
	nextRun, lastRun, created                                                                            int64
}

const jobCols = `j.id, j.name, j.image, j.cmd, j.env, j.size, j.schedule, j.timezone, j.overlap, j.owner, COALESCE(x.email, ''),
  j.created_by, COALESCE(j.org_id, ''), COALESCE(o.name, ''), j.cpu_milli, j.mem_mb, j.units, j.retries, j.max_minutes, j.enabled,
  j.next_run_at, j.last_run_at, j.created_at`

const jobFrom = ` FROM jobs j LEFT JOIN users x ON x.id = j.created_by LEFT JOIN orgs o ON o.id = j.org_id`

func scanJob(sc interface{ Scan(...any) error }) (jobRow, error) {
	var j jobRow
	err := sc.Scan(&j.id, &j.name, &j.image, &j.cmd, &j.env, &j.size, &j.schedule, &j.tz, &j.overlap, &j.owner, &j.ownerEmail,
		&j.createdBy, &j.orgID, &j.orgName, &j.cpu, &j.mem, &j.units, &j.retries, &j.maxMinutes, &j.enabled,
		&j.nextRun, &j.lastRun, &j.created)
	return j, err
}

// --- the loop

func (s *Server) cronLoop() { s.loop(cronEvery, nil, func() { s.cronOnce(time.Now()) }) }

// cronOnce starts every run that is due by now, then ends runs past their limit.
func (s *Server) cronOnce(now time.Time) {
	for _, id := range s.ids(`SELECT id FROM jobs WHERE state = 'active' AND enabled AND next_run_at > 0 AND next_run_at <= ?`, now.UnixMilli()) {
		if err := s.runDue(id, now); err != nil {
			log.Printf("cron: job %s: %v", id, err)
		}
	}
	s.endLongRuns(now.UnixMilli())
}

// runDue starts one scheduled run of a job and moves its next run forward.
// The job's row is locked and checked again, so a run is never started twice
// for one due time.
func (s *Server) runDue(id string, now time.Time) error {
	var image string
	if s.db.QueryRow(`SELECT image FROM jobs WHERE id = ?`, id).Scan(&image) != nil {
		return nil
	}
	digest := s.pin(image) // outside the transaction: a slow registry must not hold the row
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	j, err := scanJob(tx.QueryRow(`SELECT `+jobCols+jobFrom+`
WHERE j.id = ? AND j.state = 'active' AND j.enabled AND j.next_run_at > 0 AND j.next_run_at <= ? FOR UPDATE OF j`, id, now.UnixMilli()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil // another tick, or a change to the job, got here first
	} else if err != nil {
		return err
	}
	var next int64
	if t, err := nextRun(j.schedule, j.tz, now); err == nil {
		next = t.UnixMilli()
	} else {
		log.Printf("cron: %s: %v: no more runs", j.name, err)
	}
	if _, err := tx.Exec(`UPDATE jobs SET next_run_at = ?, last_run_at = ? WHERE id = ?`, next, now.UnixMilli(), j.id); err != nil {
		return err
	}
	run, wake, err := s.launch(tx, j, "schedule", j.nextRun, digest, now.UnixMilli())
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.wakeAll(wake)
	log.Printf("cron: %s due at %s: %s", j.name, time.UnixMilli(j.nextRun).UTC().Format(time.RFC3339), run.describe())
	return nil
}

// pin is the digest image's tag points to now, so every attempt of one run
// runs the same build; "" when its registry cannot be asked (machines then run the tag).
func (s *Server) pin(image string) string {
	ctx, cancel := context.WithTimeout(context.Background(), imageCheckTimeout)
	defer cancel()
	d, err := s.digestOf(ctx, image)
	if err != nil {
		return ""
	}
	return d
}

// launched is what launch did.
type launched struct {
	name  string // the new run; "" when it was skipped
	state string
	note  string
	ended []string // runs it replaced
}

func (l launched) describe() string {
	switch {
	case l.state == runSkipped:
		return "skipped (" + l.note + ")"
	case len(l.ended) > 0:
		return "started " + l.name + ", replacing " + strings.Join(l.ended, ", ")
	}
	return "started " + l.name
}

// launch starts a run of j under its overlap rule, in tx. trigger is
// "schedule" or "manual"; due is when a scheduled run was due. It returns the
// machines to wake once tx commits (those running runs it replaced).
func (s *Server) launch(tx *sql.Tx, j jobRow, trigger string, due int64, digest string, now int64) (launched, []string, error) {
	var going []struct{ id, name string }
	rows, err := tx.Query(`SELECT id, name FROM workloads WHERE job_id = ? AND state IN `+runActive+` ORDER BY created_at`, j.id)
	if err != nil {
		return launched{}, nil, err
	}
	for rows.Next() {
		var g struct{ id, name string }
		rows.Scan(&g.id, &g.name)
		going = append(going, g)
	}
	rows.Close()
	out := launched{state: runQueued}
	var wake []string
	name := newID(j.name)
	switch {
	case s.isSuspended(j.createdBy):
		out.state, out.note = runSkipped, suspendedNote
	case j.orgID == "" && s.outOfCredits(j.createdBy):
		out.state, out.note = runSkipped, noCreditsNote // the stop at zero (billing.go)
	case len(going) > 0 && j.overlap == overlapSkip:
		out.state, out.note = runSkipped, going[len(going)-1].name+" was still going"
	case len(going) > 0 && j.overlap == overlapReplace:
		for _, g := range going {
			ms, err := endRun(tx, g.id, runCancelled, "replaced by "+name, now)
			if err != nil {
				return launched{}, nil, err
			}
			wake = append(wake, ms...)
			out.ended = append(out.ended, g.name)
		}
	}
	_, err = tx.Exec(`INSERT INTO workloads(id, name, kind, image, port, cmd, env, cpu_milli, mem_mb, units, size, mode, replicas, retries,
  owner, created_by, org_id, state, created_at, digest, digest_at, job_id, run_trigger, run_due, run_max_ms, run_note)
VALUES(?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		newID("w"), name, proto.KindJob, j.image, j.cmd, j.env, j.cpu, j.mem, j.units, j.size, proto.ModeSpot, j.retries,
		j.owner, j.createdBy, nullStr(j.orgID), out.state, now, digest, now, j.id, trigger, due,
		int64(j.maxMinutes)*time.Minute.Milliseconds(), out.note)
	if err != nil {
		return launched{}, nil, err
	}
	if out.state != runSkipped {
		out.name = name
	}
	return out, wake, nil
}

// endRun stops a run that has not finished: its copies are stopped (their
// machines remove the containers) and it ends in state with note. It returns
// the machines to wake once tx commits. A run that already ended is left alone.
func endRun(tx *sql.Tx, id, state, note string, now int64) ([]string, error) {
	res, err := tx.Exec(`UPDATE workloads SET state = ?, run_note = ? WHERE id = ? AND state IN `+runActive, state, note, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	var machines []string
	rows, err := tx.Query(`SELECT DISTINCT machine_id FROM instances WHERE workload_id = ? AND state IN `+active, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var m string
		rows.Scan(&m)
		machines = append(machines, m)
	}
	rows.Close()
	if _, err := tx.Exec(`UPDATE instances SET state = 'stopped', error = ?, updated_at = ?, `+endInstance+`
WHERE workload_id = ? AND state IN `+active, note, now, now, id); err != nil {
		return nil, err
	}
	for _, m := range machines {
		if err := bumpVersion(tx, m); err != nil {
			return nil, err
		}
	}
	return machines, nil
}

// endLongRuns ends runs that have run longer than their job's limit, counted
// from when the run first started on a machine (a retry does not restart the
// clock). A run still waiting for a machine has not started, so it never times out.
func (s *Server) endLongRuns(now int64) {
	rows, err := s.db.Query(`SELECT w.id, w.name, w.run_max_ms FROM workloads w
WHERE w.job_id <> '' AND w.state IN `+runActive+` AND w.run_max_ms > 0
  AND (SELECT MIN(i.started_at) FROM instances i WHERE i.workload_id = w.id AND i.started_at > 0) <= ? - w.run_max_ms`, now)
	if err != nil {
		log.Printf("cron: %v", err)
		return
	}
	type long struct {
		id, name string
		max      int64
	}
	var ls []long
	for rows.Next() {
		var l long
		rows.Scan(&l.id, &l.name, &l.max)
		ls = append(ls, l)
	}
	rows.Close()
	for _, l := range ls {
		mins := l.max / time.Minute.Milliseconds()
		note := fmt.Sprintf("ran longer than its limit of %d minute%s", mins, map[bool]string{true: "", false: "s"}[mins == 1])
		tx, err := s.db.Begin()
		if err != nil {
			return
		}
		ms, err := endRun(tx, l.id, runTimedOut, note, now)
		if err == nil {
			err = tx.Commit()
		}
		tx.Rollback()
		if err != nil {
			log.Printf("cron: %s: %v", l.name, err)
			continue
		}
		s.wakeAll(ms)
		log.Printf("cron: %s stopped: %s", l.name, note)
	}
}

func (s *Server) wakeAll(machines []string) {
	for _, m := range machines {
		s.waits.wake(m)
	}
	s.kickAssigner() // a new run waits for the scheduler, and a machine was freed
}

// --- settings

// jobSettings are a job's settings as the API takes them.
type jobSettings struct {
	Image      string            `json:"image"`
	Cmd        []string          `json:"cmd"`
	Size       string            `json:"size"`
	CPUMilli   int               `json:"cpu_milli"` // custom size only
	MemMB      int               `json:"mem_mb"`    // custom size only
	Env        map[string]string `json:"env"`
	Schedule   string            `json:"schedule"` // a cron expression; "" runs only by hand
	Timezone   string            `json:"timezone"`
	Enabled    bool              `json:"enabled"`
	Retries    int               `json:"retries"`
	MaxMinutes int               `json:"max_minutes"`
	Overlap    string            `json:"overlap"`
}

// check validates and fills in defaults; it returns the size in CPU, memory and units.
func (js *jobSettings) check() (cpu, mem, units int, err error) {
	js.Image, js.Schedule, js.Timezone = strings.TrimSpace(js.Image), strings.Join(strings.Fields(js.Schedule), " "), strings.TrimSpace(js.Timezone)
	if js.Size == "" {
		js.Size = "small"
	}
	if js.Timezone == "" {
		js.Timezone = "UTC"
	}
	if js.Overlap == "" {
		js.Overlap = overlapSkip
	}
	if js.MaxMinutes == 0 {
		js.MaxMinutes = 60
	}
	cpu, mem = js.CPUMilli, js.MemMB
	if n, ok := appSizes[js.Size]; ok {
		cpu, mem = n*unitCPU, n*unitMem
	}
	args := 0
	for _, a := range js.Cmd {
		args += len(a)
		if strings.ContainsRune(a, 0) {
			return 0, 0, 0, errors.New("the command contains a NUL byte")
		}
	}
	switch {
	case js.Image == "":
		return 0, 0, 0, errors.New("image is required")
	case !imageRe.MatchString(js.Image):
		return 0, 0, 0, errors.New("that is not an image name, e.g. docker.io/library/alpine:3.20")
	case len(js.Cmd) > 64 || args > 8<<10:
		return 0, 0, 0, errors.New("the command is too long (at most 64 parts, 8 KB)")
	case appSizes[js.Size] == 0 && js.Size != "custom":
		return 0, 0, 0, errors.New("size must be small, medium, large or custom")
	case cpu < customMinCPU || cpu > customMaxCPU || mem < customMinMem || mem > customMaxMem:
		return 0, 0, 0, fmt.Errorf("a custom size is %g to %d cores and %d MB to %d GB",
			float64(customMinCPU)/1000, customMaxCPU/1000, customMinMem, customMaxMem/1024)
	case js.Retries < 0 || js.Retries > jobMaxRetries:
		return 0, 0, 0, fmt.Errorf("retries are 0 to %d", jobMaxRetries)
	case js.MaxMinutes < 1 || js.MaxMinutes > jobMaxMinutesCap:
		return 0, 0, 0, errors.New("the time limit is 1 minute to 24 hours")
	case js.Overlap != overlapSkip && js.Overlap != overlapAllow && js.Overlap != overlapReplace:
		return 0, 0, 0, errors.New("overlap must be skip, allow or replace")
	}
	if err := validEnv(js.Env); err != nil {
		return 0, 0, 0, err
	}
	if _, err := loadZone(js.Timezone); err != nil {
		return 0, 0, 0, err
	}
	if js.Schedule != "" {
		if _, err := nextRun(js.Schedule, js.Timezone, time.Now()); err != nil {
			return 0, 0, 0, err
		}
	}
	units = max(1, (cpu+unitCPU-1)/unitCPU, (mem+unitMem-1)/unitMem)
	return cpu, mem, units, nil
}

// nextRunOf is when a job with these settings next runs on its schedule; 0 for none.
func (js jobSettings) nextRunOf(now time.Time) int64 {
	if !js.Enabled || js.Schedule == "" {
		return 0
	}
	t, err := nextRun(js.Schedule, js.Timezone, now)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

func (j jobRow) settings() jobSettings {
	js := jobSettings{Image: j.image, Cmd: decodeCmd(j.cmd), Size: j.size, CPUMilli: j.cpu, MemMB: j.mem, Env: decodeEnv(j.env),
		Schedule: j.schedule, Timezone: j.tz, Enabled: j.enabled, Retries: j.retries, MaxMinutes: j.maxMinutes, Overlap: j.overlap}
	return js
}

// --- views

type jobView struct {
	Name       string            `json:"name"`
	Image      string            `json:"image"`
	Cmd        []string          `json:"cmd,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Size       string            `json:"size"`
	CPUMilli   int               `json:"cpu_milli"`
	MemMB      int               `json:"mem_mb"`
	Units      int               `json:"units"`
	Schedule   string            `json:"schedule"`
	Timezone   string            `json:"timezone"`
	Enabled    bool              `json:"enabled"`
	Retries    int               `json:"retries"`
	MaxMinutes int               `json:"max_minutes"`
	Overlap    string            `json:"overlap"`
	NextRun    int64             `json:"next_run,omitempty"`
	LastRun    int64             `json:"last_run,omitempty"` // when the schedule last fired
	Owner      string            `json:"owner,omitempty"`
	OrgID      string            `json:"org_id,omitempty"`
	OrgName    string            `json:"org_name,omitempty"`
	Created    int64             `json:"created"`
	Credits    float64           `json:"credits"` // every run so far
	Runs       int               `json:"runs"`
	Last       *runView          `json:"last,omitempty"`    // the newest run
	History    []runView         `json:"history,omitempty"` // one job: its newest runs
}

type runView struct {
	Name     string        `json:"name"`
	Trigger  string        `json:"trigger"` // schedule or manual
	State    string        `json:"state"`   // queued, retrying, running, done, failed, timed_out, skipped, cancelled
	Note     string        `json:"note,omitempty"`
	Due      int64         `json:"due,omitempty"`
	Created  int64         `json:"created"`
	Started  int64         `json:"started,omitempty"`
	Ended    int64         `json:"ended,omitempty"`
	Attempts int           `json:"attempts"`
	ExitCode *int          `json:"exit_code,omitempty"` // of the latest attempt
	Machine  string        `json:"machine,omitempty"`   // of the latest attempt
	Credits  float64       `json:"credits"`
	Tries    []attemptView `json:"tries,omitempty"` // one run: each attempt, with its output
}

type attemptView struct {
	Attempt  int    `json:"attempt"`
	Machine  string `json:"machine"`
	State    string `json:"state"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Error    string `json:"error,omitempty"`
	Output   string `json:"output,omitempty"`
	Started  int64  `json:"started,omitempty"`
	Ended    int64  `json:"ended,omitempty"`
}

func (s *Server) jobView(j jobRow, details bool) jobView {
	v := jobView{Name: j.name, Image: j.image, Cmd: decodeCmd(j.cmd), Size: j.size, CPUMilli: j.cpu, MemMB: j.mem, Units: j.units,
		Schedule: j.schedule, Timezone: j.tz, Enabled: j.enabled, Retries: j.retries, MaxMinutes: j.maxMinutes, Overlap: j.overlap,
		NextRun: j.nextRun, LastRun: j.lastRun, Owner: j.ownerEmail, OrgID: j.orgID, OrgName: j.orgName, Created: j.created}
	if e := decodeEnv(j.env); len(e) > 0 {
		v.Env = e
	}
	var mc int64
	s.db.QueryRow(`SELECT COUNT(*), COALESCE((SELECT SUM(-x.delta_mc) FROM credit_ledger x JOIN leases l ON l.id = x.lease_id
  JOIN workloads r ON r.id = l.workload_id WHERE r.job_id = ? AND x.delta_mc < 0), 0) FROM workloads WHERE job_id = ?`, j.id, j.id).Scan(&v.Runs, &mc)
	v.Credits = float64(mc) / 1000
	limit := 1
	if details {
		limit = runHistory
	}
	runs := s.runs(` AND w.job_id = ? ORDER BY w.created_at DESC LIMIT ?`, j.id, limit)
	if len(runs) > 0 {
		v.Last = &runs[0]
	}
	if details {
		v.History = runs
	}
	return v
}

// runs lists runs; where follows "WHERE w.job_id <> ”".
func (s *Server) runs(where string, args ...any) []runView {
	rows, err := s.db.Query(`SELECT w.id, w.name, w.run_trigger, w.state, w.run_note, w.run_due, w.created_at,
  COALESCE((SELECT MIN(i.started_at) FROM instances i WHERE i.workload_id = w.id AND i.started_at > 0), 0),
  COALESCE((SELECT MAX(GREATEST(i.ended_at, i.updated_at)) FROM instances i WHERE i.workload_id = w.id), 0),
  (SELECT COUNT(*) FROM instances i WHERE i.workload_id = w.id),
  (SELECT COUNT(*) FROM instances i WHERE i.workload_id = w.id AND i.state NOT IN `+active+`),
  (SELECT i.exit_code FROM instances i WHERE i.workload_id = w.id ORDER BY i.created_at DESC LIMIT 1),
  COALESCE((SELECT COALESCE(m.name, i.machine_id) FROM instances i LEFT JOIN machines m ON m.id = i.machine_id
    WHERE i.workload_id = w.id ORDER BY i.created_at DESC LIMIT 1), ''),
  COALESCE((SELECT SUM(-x.delta_mc) FROM credit_ledger x JOIN leases l ON l.id = x.lease_id
    WHERE l.workload_id = w.id AND x.delta_mc < 0), 0)
FROM workloads w WHERE w.job_id <> ''`+where, args...)
	out := []runView{}
	if err != nil {
		log.Printf("runs: %v", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var r runView
		var id string
		var code sql.NullInt64
		var mc int64
		var ended int
		rows.Scan(&id, &r.Name, &r.Trigger, &r.State, &r.Note, &r.Due, &r.Created, &r.Started, &r.Ended, &r.Attempts, &ended, &code, &r.Machine, &mc)
		if code.Valid {
			c := int(code.Int64)
			r.ExitCode = &c
		}
		r.Credits = float64(mc) / 1000
		switch {
		case r.State == runSkipped:
			r.Ended = r.Created
		case r.State == runQueued || r.State == runRunning:
			r.Ended = 0
			if r.State == runQueued && ended > 0 { // an attempt ended: this is a retry
				r.State = "retrying"
			}
		}
		out = append(out, r)
	}
	return out
}

// tries are a run's attempts, oldest first, with their output.
func (s *Server) tries(runID string) []attemptView {
	rows, err := s.db.Query(`SELECT i.attempt, COALESCE(m.name, i.machine_id), i.state, i.exit_code, i.error, i.output, i.started_at,
  CASE WHEN i.state IN `+active+` THEN 0 ELSE GREATEST(i.ended_at, i.updated_at) END
FROM instances i LEFT JOIN machines m ON m.id = i.machine_id WHERE i.workload_id = ? ORDER BY i.created_at`, runID)
	out := []attemptView{}
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var a attemptView
		var code sql.NullInt64
		rows.Scan(&a.Attempt, &a.Machine, &a.State, &code, &a.Error, &a.Output, &a.Started, &a.Ended)
		if code.Valid {
			c := int(code.Int64)
			a.ExitCode = &c
		}
		out = append(out, a)
	}
	return out
}

// --- API

// ownJob loads a job its owner, or an admin of its cloud, may see and change.
func (s *Server) ownJob(name string, u account) (jobRow, error) {
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobCols+jobFrom+` WHERE j.name = ? AND j.state = 'active'`, name))
	if err != nil || (j.createdBy != u.ID && !u.manages(j.orgID)) {
		return j, errors.New("no such job")
	}
	return j, nil
}

// handleListJobs: the person's own jobs; ?all=1 lets an admin see every job in the scope.
func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request, u account) {
	where, args := ` AND j.created_by = ?`, []any{u.ID}
	if (u.IsAdmin || u.runsOrg()) && r.URL.Query().Get("all") != "" {
		cond, a := s.scopeOf(r, u).cond("j.org_id")
		where, args = ` AND `+cond, a
	}
	rows, err := s.db.Query(`SELECT `+jobCols+jobFrom+` WHERE j.state = 'active'`+where+` ORDER BY j.created_at DESC`, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	var js []jobRow
	for rows.Next() {
		if j, err := scanJob(rows); err == nil {
			js = append(js, j)
		}
	}
	rows.Close()
	out := []jobView{}
	for _, j := range js {
		out = append(out, s.jobView(j, false))
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Name string `json:"name"`
		jobSettings
	}
	req.Enabled, req.Retries = true, 2 // what a job gets unless the request says otherwise
	if !readJSON(w, r, &req) {
		return
	}
	req.Name = strings.ToLower(strings.TrimSpace(req.Name))
	if !appNameRe.MatchString(req.Name) {
		fail(w, 400, "the name must be 1 to 30 lowercase letters, digits or dashes, starting with a letter")
		return
	}
	cpu, mem, units, err := req.check()
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	// An image with no build for our machines would fail on every run.
	if _, _, err := s.lookAtImage(r.Context(), "job "+req.Name, req.Image); err != nil {
		fail(w, 400, err.Error())
		return
	}
	org := s.scopeOf(r, u).target(u)
	now := time.Now()
	_, err = s.db.Exec(`INSERT INTO jobs(id, name, image, cmd, env, cpu_milli, mem_mb, units, size, schedule, timezone, enabled,
  retries, max_minutes, overlap, next_run_at, owner, created_by, org_id, created_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, newID("j"), req.Name, req.Image, encodeCmd(req.Cmd), encodeEnv(req.Env),
		cpu, mem, units, req.Size, req.Schedule, req.Timezone, req.Enabled, req.Retries, req.MaxMinutes, req.Overlap,
		req.nextRunOf(now), u.Email, u.ID, nullStr(org), now.UnixMilli())
	if err != nil {
		if isUnique(err) {
			fail(w, 409, "you or someone else already has a job with that name: pick another")
			return
		}
		fail(w, 500, err.Error())
		return
	}
	log.Printf("web: %s created job %s (%s, schedule %q %s) in %q", u.Email, req.Name, req.Image, req.Schedule, req.Timezone, org)
	j, _ := s.ownJob(req.Name, u)
	writeJSON(w, 200, s.jobView(j, false))
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request, u account) {
	j, err := s.ownJob(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, s.jobView(j, true))
}

// handleUpdateJob changes a job's settings: only the fields the request has.
// The on/off switch is {"enabled": false}. Runs already started keep the
// settings they started with; the next run is worked out again.
func (s *Server) handleUpdateJob(w http.ResponseWriter, r *http.Request, u account) {
	j, err := s.ownJob(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	// Fields left out keep their values. Decoding onto a map adds to it, so
	// variables that are sent replace the old ones rather than join them.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var sent map[string]json.RawMessage
	if err != nil || json.Unmarshal(body, &sent) != nil {
		fail(w, 400, "bad request body")
		return
	}
	js := j.settings()
	if _, ok := sent["env"]; ok {
		js.Env = nil
	}
	if err := json.Unmarshal(body, &js); err != nil {
		fail(w, 400, "bad request body")
		return
	}
	cpu, mem, units, err := js.check()
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if js.Image != j.image {
		if _, _, err := s.lookAtImage(r.Context(), "job "+j.name, js.Image); err != nil {
			fail(w, 400, err.Error())
			return
		}
	}
	_, err = s.db.Exec(`UPDATE jobs SET image = ?, cmd = ?, env = ?, cpu_milli = ?, mem_mb = ?, units = ?, size = ?, schedule = ?,
  timezone = ?, enabled = ?, retries = ?, max_minutes = ?, overlap = ?, next_run_at = ? WHERE id = ?`,
		js.Image, encodeCmd(js.Cmd), encodeEnv(js.Env), cpu, mem, units, js.Size, js.Schedule, js.Timezone, js.Enabled,
		js.Retries, js.MaxMinutes, js.Overlap, js.nextRunOf(time.Now()), j.id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("web: %s changed job %s (schedule %q %s, on: %v)", u.Email, j.name, js.Schedule, js.Timezone, js.Enabled)
	j, _ = s.ownJob(j.name, u)
	writeJSON(w, 200, s.jobView(j, true))
}

// handleDeleteJob removes a job: no more runs, and a run still going is
// stopped. Its runs stay recorded (they were billed); its name is freed.
func (s *Server) handleDeleteJob(w http.ResponseWriter, r *http.Request, u account) {
	j, err := s.ownJob(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if err := s.removeJob(j.id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("web: %s removed job %s", u.Email, j.name)
	writeJSON(w, 200, map[string]string{"removed": j.name})
}

// removeJob cancels a job's runs and removes it.
func (s *Server) removeJob(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowMS()
	var wake []string
	for _, run := range s.ids(`SELECT id FROM workloads WHERE job_id = ? AND state IN `+runActive, id) {
		ms, err := endRun(tx, run, runCancelled, "the job was removed", now)
		if err != nil {
			return err
		}
		wake = append(wake, ms...)
	}
	tx.Exec(`UPDATE jobs SET state = 'removed', name = name || '~' || ?, next_run_at = 0 WHERE id = ?`, strconv.FormatInt(now, 10), id)
	if err := tx.Commit(); err != nil {
		return err
	}
	s.wakeAll(wake)
	return nil
}

// handleRunJob starts a run now. The overlap rule applies as it does to a
// scheduled run, except that a skip is refused (409) rather than recorded:
// the person is there to read why.
func (s *Server) handleRunJob(w http.ResponseWriter, r *http.Request, u account) {
	j, err := s.ownJob(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if j.orgID == "" && s.refuseNoCredits(w, j.createdBy, "this job can't run") {
		return // in the community cloud its creator pays (billing.go)
	}
	digest := s.pin(j.image)
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	// Lock the job: a scheduled run starting now waits, and then sees this one.
	tx.Exec(`SELECT 1 FROM jobs WHERE id = ? FOR UPDATE`, j.id)
	var going string
	tx.QueryRow(`SELECT name FROM workloads WHERE job_id = ? AND state IN `+runActive+` ORDER BY created_at DESC LIMIT 1`, j.id).Scan(&going)
	if going != "" && j.overlap == overlapSkip {
		fail(w, 409, going+" is still going, and this job skips a run while another one runs: wait for it, or change the overlap rule")
		return
	}
	run, wake, err := s.launch(tx, j, "manual", 0, digest, nowMS())
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.wakeAll(wake)
	log.Printf("web: %s ran job %s: %s", u.Email, j.name, run.describe())
	rs := s.runs(` AND w.name = ?`, run.name)
	if len(rs) == 0 {
		fail(w, 500, "the run was not recorded")
		return
	}
	writeJSON(w, 200, rs[0])
}

// handleGetRun is one run with each attempt's output.
func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request, u account) {
	j, err := s.ownJob(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	var id string
	if s.db.QueryRow(`SELECT id FROM workloads WHERE job_id = ? AND name = ?`, j.id, r.PathValue("run")).Scan(&id) != nil {
		fail(w, 404, "no such run")
		return
	}
	rs := s.runs(` AND w.id = ?`, id)
	if len(rs) == 0 {
		fail(w, 404, "no such run")
		return
	}
	rs[0].Tries = s.tries(id)
	writeJSON(w, 200, rs[0])
}

// handleCancelRun stops a run that is waiting or running.
func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request, u account) {
	j, err := s.ownJob(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	var id string
	if s.db.QueryRow(`SELECT id FROM workloads WHERE job_id = ? AND name = ?`, j.id, r.PathValue("run")).Scan(&id) != nil {
		fail(w, 404, "no such run")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	ms, err := endRun(tx, id, runCancelled, "cancelled by "+u.Email, nowMS())
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.wakeAll(ms)
	rs := s.runs(` AND w.id = ?`, id)
	writeJSON(w, 200, rs[0])
}

// handleNextRuns previews a schedule for the form: its next five times, or why it is wrong.
func (s *Server) handleNextRuns(w http.ResponseWriter, r *http.Request, u account) {
	q := r.URL.Query()
	expr, tz := q.Get("schedule"), q.Get("timezone")
	if tz == "" {
		tz = "UTC"
	}
	out := []int64{}
	after := time.Now()
	for range 5 {
		t, err := nextRun(expr, tz, after)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		out = append(out, t.UnixMilli())
		after = t
	}
	writeJSON(w, 200, map[string]any{"next": out})
}

// retryRun says whether a run's attempt that exited with an error should run
// again: attempts are left, counting every attempt so far (machines lost ones too).
func retryRun(tx *sql.Tx, workloadID string, retries int) bool {
	var attempts int
	tx.QueryRow(`SELECT COUNT(*) FROM instances WHERE workload_id = ?`, workloadID).Scan(&attempts)
	return attempts < retries+1
}
