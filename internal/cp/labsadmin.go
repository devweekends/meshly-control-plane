package cp

// The admin's Labs page (meshly-frontend, src/pages/admin-labs.tsx): which lab sessions
// run and on which machines, how many learners use them, whether each part
// can reach the next (the learning platform the API, the control plane the
// lab machines, learners' browsers the terminals), and the labs log
// (labslog.go). The platform admin sees every cloud, or one with ?org=, as on
// the other admin pages; ?level=problems keeps only the log's warnings and
// errors.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	labStuckAfter = 15 * time.Minute // a session starting this long is worth a look
	labQuietAfter = 15 * time.Minute // no API call for this long: the platform is quiet
)

type labsPage struct {
	Now      int64            `json:"now"`
	Checks   []labCheck       `json:"checks"`
	Counts   labCounts        `json:"counts"`
	Machines []labMachineInfo `json:"machines"`
	Keys     []labKeyInfo     `json:"keys"`
	Sessions []labSessionInfo `json:"sessions"`
	Events   []labEventInfo   `json:"events"`
}

// labCounts: live sessions by state now (labs and sandboxes), learners (each
// platform's own learner ids), the last day's starts and failures, and the
// machines that share with labs.
type labCounts struct {
	Starting     int   `json:"starting"`
	Ready        int   `json:"ready"`
	Stopped      int   `json:"stopped"`
	Sandboxes    int   `json:"sandboxes"` // of the live sessions
	Terminals    int64 `json:"terminals_open"`
	LearnersNow  int   `json:"learners_now"`
	LearnersDay  int   `json:"learners_day"`
	LearnersWeek int   `json:"learners_week"`
	LearnersAll  int   `json:"learners_all"`
	StartedDay   int   `json:"started_day"`
	FailedDay    int   `json:"failed_day"`
	Machines     int   `json:"machines"` // sharing with labs
	Online       int   `json:"machines_online"`
	Connected    int   `json:"machines_connected"` // online, with the agent's tunnel up
	Sharers      int   `json:"sharers"`            // people whose machines share
	MemFreeMB    int   `json:"mem_free_mb"`        // room for new sessions, online machines
	// Downloading: online machines that share but take no session yet: they
	// are still downloading the labs (labprefetch.go).
	Downloading int `json:"machines_downloading"`
}

type labMachineInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Owner       string `json:"owner"`
	OwnerEmail  string `json:"owner_email,omitempty"`
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	VM          string `json:"vm,omitempty"` // proto.LabsVMPVM: its /dev/kvm is PVM's; "" the CPU's own
	Status      string `json:"status"`
	Connected   bool   `json:"connected"`
	LastSeen    int64  `json:"last_seen"`
	OnlineSince int64  `json:"online_since"`
	Sharing     bool   `json:"sharing"` // its owner shares it with labs
	Able        bool   `json:"able"`    // its agent can run lab sessions
	Error       string `json:"error,omitempty"`
	MemMB       int    `json:"mem_mb"`
	UsedMB      int    `json:"used_mb"`
	Sessions    int    `json:"sessions"`
	Sandboxes   bool   `json:"sandboxes"`
	// Downloads: how far it is with the labs' downloads (labprefetch.go);
	// nil when its agent doesn't download them ahead.
	Downloads *labsFetch `json:"downloads,omitempty"`
}

type labKeyInfo struct {
	Prefix   string `json:"prefix"`
	Name     string `json:"name"`
	Org      string `json:"org"` // the organization's name; "" is the community cloud
	Created  int64  `json:"created_at"`
	LastUsed int64  `json:"last_used_at"`
}

type labSessionInfo struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Lab        string `json:"lab"`
	Learner    string `json:"learner"`
	Owner      string `json:"owner,omitempty"` // a sandbox's person
	State      string `json:"state"`
	Step       string `json:"step,omitempty"`
	Percent    int    `json:"percent,omitempty"`
	Detail     string `json:"detail,omitempty"` // the step in words, from the agent
	Error      string `json:"error,omitempty"`
	MachineID  string `json:"machine_id"`
	Machine    string `json:"machine"`
	MemMB      int    `json:"mem_mb"`
	Created    int64  `json:"created_at"`
	LastActive int64  `json:"last_active_at"`
	Expires    int64  `json:"expires_at"`
	Ended      int64  `json:"ended_at"`
}

type labEventInfo struct {
	ID        int64  `json:"id"`
	At        int64  `json:"at"`
	Topic     string `json:"topic"`
	Level     string `json:"level"`
	What      string `json:"what"`
	SessionID string `json:"session_id,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Lab       string `json:"lab,omitempty"`
	Learner   string `json:"learner,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	Machine   string `json:"machine,omitempty"`
}

// labCheck is one line of the page's health: ok, warn, bad, or idle when
// there is nothing to judge (no machine online, no call lately).
type labCheck struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

func (s *Server) handleAdminLabs(w http.ResponseWriter, r *http.Request, u account) {
	sc := s.scopeOf(r, u)
	now := nowMS()
	hour, day, week := now-time.Hour.Milliseconds(), now-24*time.Hour.Milliseconds(), now-7*24*time.Hour.Milliseconds()
	p := labsPage{Now: now, Machines: []labMachineInfo{}, Keys: []labKeyInfo{}, Sessions: []labSessionInfo{}, Events: []labEventInfo{}}
	cond, args := sc.cond("org_id")
	with := func(first ...any) []any { return append(first, args...) }

	// Sessions and learners.
	rows, err := s.db.Query(`SELECT state, kind, COUNT(*) FROM lab_sessions
WHERE state IN ('starting','ready','stopped') AND `+cond+` GROUP BY state, kind`, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	for rows.Next() {
		var state, kind string
		var n int
		rows.Scan(&state, &kind, &n)
		switch state {
		case "starting":
			p.Counts.Starting += n
		case "ready":
			p.Counts.Ready += n
		case "stopped":
			p.Counts.Stopped += n
		}
		if kind == "sandbox" {
			p.Counts.Sandboxes += n
		}
	}
	rows.Close()
	s.db.QueryRow(`SELECT
  COUNT(DISTINCT COALESCE(org_id, '') || ' ' || learner) FILTER (WHERE state IN ('starting','ready','stopped')),
  COUNT(DISTINCT COALESCE(org_id, '') || ' ' || learner) FILTER (WHERE created_at > ?),
  COUNT(DISTINCT COALESCE(org_id, '') || ' ' || learner) FILTER (WHERE created_at > ?),
  COUNT(DISTINCT COALESCE(org_id, '') || ' ' || learner)
FROM lab_sessions WHERE kind = 'lab' AND `+cond, with(day, week)...).
		Scan(&p.Counts.LearnersNow, &p.Counts.LearnersDay, &p.Counts.LearnersWeek, &p.Counts.LearnersAll)
	// A session that failed because its machine went offline has no end time:
	// its last activity stands in.
	s.db.QueryRow(`SELECT COUNT(*) FILTER (WHERE created_at > ?),
  COUNT(*) FILTER (WHERE state = 'failed' AND GREATEST(ended_at, last_active_at, created_at) > ?)
FROM lab_sessions WHERE `+cond, with(day, day)...).Scan(&p.Counts.StartedDay, &p.Counts.FailedDay)
	p.Counts.Terminals = s.labTerms.Load()

	// Machines that share with labs, or whose agent could.
	mcond, margs := sc.cond("m.org_id")
	rows, err = s.db.Query(`SELECT m.id, m.name, COALESCE(NULLIF(u.name, ''), u.email, o.name, ''), COALESCE(u.email, ''), m.os,
  COALESCE(NULLIF(m.arch, ''), 'amd64'), m.status, m.last_seen, m.online_since, m.role = ?, m.labs,
  CASE WHEN m.runtime_error <> '' THEN m.runtime_error ELSE m.labs_error END, m.mem_mb, m.sandboxes AND m.sandbox_trusted,
  COALESCE((SELECT SUM(l.mem_mb) FROM lab_sessions l WHERE l.machine_id = m.id AND l.state IN ('starting','ready') AND l.power = 'on'), 0),
  (SELECT COUNT(*) FROM lab_sessions l WHERE l.machine_id = m.id AND l.state IN ('starting','ready','stopped')),
  m.labs_prefetch, m.labs_ready, m.labs_fetch, m.labs_vm
FROM machines m LEFT JOIN users u ON u.id = m.owner_id LEFT JOIN orgs o ON o.id = m.org_id
WHERE (m.role = ? OR m.labs) AND m.status <> 'removed' AND `+mcond+`
ORDER BY m.role = ? DESC, m.status = 'online' DESC, m.name`, append([]any{proto.RoleLabs, proto.RoleLabs, proto.RoleLabs}, margs...)...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	sharers := map[string]bool{}
	broken := 0
	for rows.Next() {
		var m labMachineInfo
		var prefetch, ready bool
		var fetch string
		rows.Scan(&m.ID, &m.Name, &m.Owner, &m.OwnerEmail, &m.OS, &m.Arch, &m.Status, &m.LastSeen, &m.OnlineSince, &m.Sharing,
			&m.Able, &m.Error, &m.MemMB, &m.Sandboxes, &m.UsedMB, &m.Sessions, &prefetch, &ready, &fetch, &m.VM)
		m.Connected = s.agentTunnels().Connected(m.ID)
		if prefetch {
			f := labsFetch{}
			json.Unmarshal([]byte(fetch), &f)
			f.Ready = ready
			m.Downloads = &f
		}
		p.Machines = append(p.Machines, m)
		if !m.Sharing {
			continue
		}
		p.Counts.Machines++
		if m.OwnerEmail != "" {
			sharers[m.OwnerEmail] = true
		}
		if m.Status != "online" {
			continue
		}
		p.Counts.Online++
		if m.Connected {
			p.Counts.Connected++
		}
		if !m.Able || m.Error != "" {
			broken++
			continue
		}
		if m.Downloads != nil && !m.Downloads.Ready {
			p.Counts.Downloading++ // no session comes to it yet
			continue
		}
		p.Counts.MemFreeMB += max(0, m.MemMB-m.UsedMB)
	}
	rows.Close()
	p.Counts.Sharers = len(sharers)

	// The learning platforms' keys, and when each last called.
	kcond, kargs := sc.cond("k.org_id")
	rows, err = s.db.Query(`SELECT k.prefix, k.name, COALESCE(o.name, ''), k.created_at, k.last_used_at
FROM lab_keys k LEFT JOIN orgs o ON o.id = k.org_id WHERE k.revoked_at = 0 AND `+kcond+`
ORDER BY k.last_used_at DESC, k.created_at DESC`, kargs...)
	if err == nil {
		for rows.Next() {
			var k labKeyInfo
			rows.Scan(&k.Prefix, &k.Name, &k.Org, &k.Created, &k.LastUsed)
			p.Keys = append(p.Keys, k)
		}
		rows.Close()
	}

	// The live sessions first, then the newest.
	lcond, largs := sc.cond("l.org_id")
	rows, err = s.db.Query(`SELECT l.id, l.kind, l.lab_slug, l.learner, COALESCE(ou.email, ''), l.state, l.progress, l.error,
  l.machine_id, COALESCE(m.name, ''), l.mem_mb, l.created_at, l.last_active_at, l.expires_at, l.ended_at
FROM lab_sessions l LEFT JOIN machines m ON m.id = l.machine_id LEFT JOIN users ou ON ou.id = l.owner_id AND l.kind = 'sandbox'
WHERE `+lcond+` ORDER BY l.state IN ('starting','ready','stopped') DESC, l.created_at DESC LIMIT 60`, largs...)
	if err == nil {
		for rows.Next() {
			var l labSessionInfo
			var progress string
			rows.Scan(&l.ID, &l.Kind, &l.Lab, &l.Learner, &l.Owner, &l.State, &progress, &l.Error,
				&l.MachineID, &l.Machine, &l.MemMB, &l.Created, &l.LastActive, &l.Expires, &l.Ended)
			if l.State == "starting" && progress != "" {
				var pr labProgress
				if json.Unmarshal([]byte(progress), &pr) == nil {
					l.Step, l.Percent, l.Detail = pr.Step, pr.Percent, pr.Detail
				}
			}
			p.Sessions = append(p.Sessions, l)
		}
		rows.Close()
	}

	// The labs log, newest first.
	ecnd, eargs := sc.cond("e.org_id")
	if r.URL.Query().Get("level") == "problems" {
		ecnd += " AND e.level <> 'info'"
	}
	rows, err = s.db.Query(`SELECT e.id, e.at, e.topic, e.level, e.what, e.session_id, COALESCE(l.kind, ''), COALESCE(l.lab_slug, ''),
  COALESCE(l.learner, ''), e.machine_id, COALESCE(m.name, '')
FROM lab_events e LEFT JOIN lab_sessions l ON l.id = e.session_id AND l.org_id IS NOT DISTINCT FROM e.org_id
  LEFT JOIN machines m ON m.id = e.machine_id
WHERE `+ecnd+` ORDER BY e.at DESC, e.id DESC LIMIT ?`, append(eargs, labEventsShown)...)
	if err == nil {
		for rows.Next() {
			var e labEventInfo
			rows.Scan(&e.ID, &e.At, &e.Topic, &e.Level, &e.What, &e.SessionID, &e.Kind, &e.Lab, &e.Learner, &e.MachineID, &e.Machine)
			p.Events = append(p.Events, e)
		}
		rows.Close()
	}

	// What the checks need besides the counts.
	in := labCheckInput{now: now, counts: p.Counts, broken: broken, keys: len(p.Keys)}
	for _, k := range p.Keys {
		in.lastCall = max(in.lastCall, k.LastUsed)
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM lab_sessions WHERE state = 'starting' AND power = 'on' AND last_active_at < ? AND `+cond,
		with(now-labStuckAfter.Milliseconds())...).Scan(&in.stuck)
	in.apiProblems, in.apiLatest = s.labProblems(sc, "api", hour)
	in.failedHour, in.failedLatest = s.labProblems(sc, "session", hour)
	in.termProblems, in.termLatest = s.labProblems(sc, "terminal", hour)
	p.Checks = labChecks(in)
	writeJSON(w, 200, p)
}

// labProblems counts the warnings and errors of one topic of the labs log
// since a time, and gives the newest.
func (s *Server) labProblems(sc scope, topic string, since int64) (int, string) {
	cond, args := sc.cond("org_id")
	rows, err := s.db.Query(`SELECT what FROM lab_events WHERE topic = ? AND level <> 'info' AND at > ? AND `+cond+`
ORDER BY at DESC, id DESC LIMIT 1000`, append([]any{topic, since}, args...)...)
	if err != nil {
		return 0, ""
	}
	defer rows.Close()
	n, latest := 0, ""
	for rows.Next() {
		if n == 0 {
			rows.Scan(&latest)
		}
		n++
	}
	return n, latest
}

type labCheckInput struct {
	now          int64
	counts       labCounts
	broken       int   // online machines that share but can't run labs
	keys         int   // service keys in use
	lastCall     int64 // the newest call of any of them
	stuck        int   // sessions starting for more than labStuckAfter
	apiProblems  int   // the last hour's refusals
	apiLatest    string
	failedHour   int
	failedLatest string
	termProblems int
	termLatest   string
}

// labChecks judges the parts a lab needs, from the learning platform's call
// to the learner's terminal.
func labChecks(in labCheckInput) []labCheck {
	c := in.counts
	ago := func(ms int64) string { return labDuration(in.now-ms) + " ago" }
	plural := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	gb := func(mb int) string { return fmt.Sprintf("%.1f GB", float64(mb)/1024) }

	machines := labCheck{ID: "machines", Title: "Lab machines"}
	switch {
	case c.Machines == 0:
		machines.Status, machines.Detail = "bad", "No machine shares with labs yet, so no session can start"
	case c.Online == 0:
		machines.Status, machines.Detail = "bad", fmt.Sprintf("None of the %s is online, so no session can start", plural(c.Machines, "machine", "machines"))
	case in.broken > 0:
		machines.Status, machines.Detail = "warn", fmt.Sprintf("%d of %d online, and %s can't run labs: see its error below", c.Online, c.Machines, plural(in.broken, "machine", "machines"))
	case c.Downloading > 0 && c.Downloading == c.Online:
		machines.Status, machines.Detail = "warn", fmt.Sprintf("%d of %d online, all still downloading the labs: sessions start once one has them", c.Online, c.Machines)
	case c.MemFreeMB < 512:
		machines.Status, machines.Detail = "warn", fmt.Sprintf("%d of %d online, but only %d MB free for new sessions", c.Online, c.Machines, c.MemFreeMB)
	default:
		machines.Status, machines.Detail = "ok", fmt.Sprintf("%d of %d online, %s free for new sessions", c.Online, c.Machines, gb(c.MemFreeMB))
		if c.Downloading > 0 {
			machines.Detail += fmt.Sprintf(", and %s the labs", plural(c.Downloading, "is still downloading", "are still downloading"))
		}
	}

	conns := labCheck{ID: "connections", Title: "Machine connections"}
	switch {
	case c.Online == 0:
		conns.Status, conns.Detail = "idle", "No machine online to check"
	case c.Connected == 0 && c.Online == 1:
		conns.Status, conns.Detail = "bad", "The online machine's tunnel is down: terminals and checks can't reach it"
	case c.Connected == 0:
		conns.Status, conns.Detail = "bad", fmt.Sprintf("None of the %d online machines has its tunnel up: terminals and checks can't reach them", c.Online)
	case c.Connected < c.Online:
		conns.Status, conns.Detail = "warn", fmt.Sprintf("%d of %d online machines have their tunnel up", c.Connected, c.Online)
	default:
		conns.Status, conns.Detail = "ok", fmt.Sprintf("All %s connected", plural(c.Online, "online machine is", "online machines are"))
	}

	api := labCheck{ID: "api", Title: "Labs API"}
	switch {
	case in.keys == 0:
		api.Status, api.Detail = "idle", "No service key yet"
	case in.apiProblems > 0:
		api.Status, api.Detail = "warn", fmt.Sprintf("%s in the last hour. Latest: %s", plural(in.apiProblems, "refusal", "refusals"), in.apiLatest)
	case in.lastCall == 0:
		api.Status, api.Detail = "idle", "No call yet"
	case in.now-in.lastCall < labQuietAfter.Milliseconds():
		api.Status, api.Detail = "ok", "Last call "+ago(in.lastCall)
	default:
		api.Status, api.Detail = "idle", "Quiet: last call "+ago(in.lastCall)
	}

	sessions := labCheck{ID: "sessions", Title: "Sessions"}
	switch {
	case c.StartedDay >= 4 && c.FailedDay*2 >= c.StartedDay:
		sessions.Status, sessions.Detail = "bad", fmt.Sprintf("%d of %d sessions failed in the last 24 hours", c.FailedDay, c.StartedDay)
	case in.stuck > 0:
		sessions.Status, sessions.Detail = "warn", fmt.Sprintf("%s starting for over %d minutes", plural(in.stuck, "session has been", "sessions have been"), int(labStuckAfter.Minutes()))
	case in.failedHour > 0:
		sessions.Status, sessions.Detail = "warn", fmt.Sprintf("%s in the last hour. Latest: %s", plural(in.failedHour, "failure", "failures"), in.failedLatest)
	case c.StartedDay == 0:
		sessions.Status, sessions.Detail = "idle", "No session in the last 24 hours"
	default:
		sessions.Status, sessions.Detail = "ok", fmt.Sprintf("%d started in the last 24 hours, %d failed", c.StartedDay, c.FailedDay)
	}

	terms := labCheck{ID: "terminals", Title: "Terminals"}
	switch {
	case in.termProblems > 0:
		terms.Status, terms.Detail = "warn", fmt.Sprintf("%s in the last hour. Latest: %s", plural(in.termProblems, "problem", "problems"), in.termLatest)
	case c.Terminals > 0:
		terms.Status, terms.Detail = "ok", plural(int(c.Terminals), "terminal", "terminals")+" open now"
	default:
		terms.Status, terms.Detail = "idle", "None open now"
	}
	return []labCheck{machines, conns, api, sessions, terms}
}
