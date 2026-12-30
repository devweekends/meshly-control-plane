package cp

// The labs log: one line for each thing that happened to a lab session or a
// lab machine, for the admin's Labs page (labsadmin.go). Sessions log their
// start, placement, readiness, failure and end (labs.go); lab machines log
// coming online, going offline and their owner's choice to share
// (liveness.go, labs.go); terminals log opening, closing and refusals; the
// Labs API logs what it refused or failed (labsAPI). Lines are kept for
// labEventsKeep.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	labEventsKeep  = 14 * 24 * time.Hour // the labs log keeps two weeks
	labEventsShown = 200                 // the Labs page shows the newest lines
	labLogRepeat   = time.Minute         // the same refusal is written at most this often
	labKeyUseEvery = time.Minute         // a key's last use is written at most this often
)

// labEvent writes one line of the labs log. A line written in a transaction
// is kept only if the change it tells of is.
func labEvent(q labRunner, org, session, machine, topic, level, what string) {
	if _, err := q.Exec(`INSERT INTO lab_events(at, org_id, session_id, machine_id, topic, level, what) VALUES (?,?,?,?,?,?,?)`,
		nowMS(), nullStr(org), session, machine, topic, level, what); err != nil {
		log.Printf("labs: log: %v", err)
	}
}

// labSessionEvent writes a line about a session, with its organization and
// its machine as they are now.
func labSessionEvent(q labRunner, session, topic, level, what string) {
	if _, err := q.Exec(`INSERT INTO lab_events(at, org_id, session_id, machine_id, topic, level, what)
SELECT ?, org_id, id, machine_id, ?, ?, ? FROM lab_sessions WHERE id = ?`, nowMS(), topic, level, what, session); err != nil {
		log.Printf("labs: log: %v", err)
	}
}

// labMachineStatus writes a lab machine's move to online, offline, unhealthy
// or removed (setStatus, liveness.go).
func labMachineStatus(q labRunner, org, machine, status string) {
	level, what := "warn", "Went offline"
	switch status {
	case "online":
		level, what = "info", "Came online"
	case "unhealthy":
		what = "Unhealthy: its agent reports an error, so its sessions can't run"
	case "removed":
		level, what = "info", "Removed from the platform"
	}
	labEvent(q, org, "", machine, "machine", level, what)
}

// labLogOnce says whether a repeated line (one key per kind of line) may be
// written now: at most once per labLogRepeat, so a platform that sends the
// same bad request in a loop fills one line a minute, not the log.
func (s *Server) labLogOnce(key string) bool {
	now := nowMS()
	if last, ok := s.labLogSeen.Load(key); ok && now-last.(int64) < labLogRepeat.Milliseconds() {
		return false
	}
	s.labLogSeen.Store(key, now)
	return true
}

// labKeyUsed records that a lab key called the API, to the minute: the Labs
// page shows when the learning platform last reached the platform.
func (s *Server) labKeyUsed(hash string) {
	now := nowMS()
	if last, ok := s.labKeyUse.Load(hash); ok && now-last.(int64) < labKeyUseEvery.Milliseconds() {
		return
	}
	s.labKeyUse.Store(hash, now)
	s.db.Exec(`UPDATE lab_keys SET last_used_at = ? WHERE key_hash = ?`, now, hash)
}

// labsAPI logs the Labs API's refusals and failures (status 400 and up): a
// revoked key, a request the contract refuses, no lab machine with room, a
// machine a check couldn't reach. The terminal's WebSocket logs its own
// (handleLabTerminalSocket), since this wrapper can't hand its connection on.
func (s *Server) labsAPI(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := &labReply{ResponseWriter: w}
		h(rec, r)
		if rec.status < 400 {
			return
		}
		var e struct{ Error, Code, Field string }
		json.Unmarshal(rec.body.Bytes(), &e)
		// The code is the contract's short word (labFail), so a caller can't
		// grow the set of lines that repeat.
		if !s.labLogOnce(strings.Join([]string{"api", rec.org, r.Pattern, strconv.Itoa(rec.status), labClip(e.Code, 40)}, " ")) {
			return
		}
		level := "warn"
		if rec.status >= 500 {
			level = "error"
		}
		what := fmt.Sprintf("%s answered %d", r.Pattern, rec.status)
		if e.Error != "" {
			what += ": " + e.Error
		}
		if e.Field != "" {
			what += " (" + e.Field + ")"
		}
		// The session in the address, only for a valid key: anyone can type one.
		session := ""
		if rec.authed && strings.Contains(r.Pattern, "/sessions/{id}") {
			session = labClip(r.PathValue("id"), 64)
		}
		labEvent(s.db, rec.org, session, "", "api", level, labClip(what, 400))
	}
}

// labClip keeps the start of text that may come from a caller.
func labClip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}

// labReply passes an answer through and keeps its status, and the start of
// its body when it is a refusal. labAuth notes in it that the key was valid,
// and the key's organization.
type labReply struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	authed bool
	org    string
}

func (r *labReply) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *labReply) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.status >= 400 && r.body.Len() < 2048 {
		r.body.Write(b[:min(len(b), 2048-r.body.Len())])
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection's own writer.
func (r *labReply) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// labDuration is a short, plain length of time for the log: 42 s, 3 min, 2 h 5 min.
func labDuration(ms int64) string {
	d := time.Duration(max(ms, 0)) * time.Millisecond
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d%time.Hour < time.Minute:
		return fmt.Sprintf("%d h", int(d.Hours()))
	default:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
}
