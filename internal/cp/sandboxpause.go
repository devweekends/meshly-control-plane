package cp

// Pausing a sandbox (decision 0061, contracts/sandbox-api.yaml): its caller
// pauses it, and its machine saves it, its memory and its disk, in a folder
// of its own, and switches it off; a resume switches it on again from them,
// on the same machine, and it carries on where it was: the programs it ran,
// the files it wrote. Its time starts again as it resumes.
//
// A paused sandbox is a lab session in state 'stopped' with power off, as a
// stopped lab session is; 'stopping' stays true until its machine says it is
// saved (the API shows "pausing", then "paused"). What differs from a lab's
// stop:
//
//   - Nobody pays for its CPUs and memory while it is paused (its lease
//     ends), but its payer pays for the memory it saved, at the snapshot
//     rate, once an hour with what else they keep (storagebill.go).
//   - It is kept sandboxPausedKeep, then it ends (paused_too_long); its
//     agent keeps its folder through restarts, so it survives the agent
//     stopping or its owner pausing sharing for a while, but not its owner
//     no longer sharing the machine with labs.
//   - It can only resume where its memory and disk are: on its machine. If
//     that machine is offline or full, a resume answers 503 and the caller
//     tries again later.
//   - With on_timeout "pause", its time running out pauses it instead of
//     ending it (reapLabs).
//   - Its machine's agent must be able to pause sandboxes
//     (machines.sandbox_pause): an older one answers 409.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	// sandboxPausedKeep: a sandbox paused this long ends.
	sandboxPausedKeep = 7 * 24 * time.Hour
	// sandboxMaxPaused: paused sandboxes per person.
	sandboxMaxPaused = 20
	// sandboxPauseConfirm: a resume waits this long at most for the machine to
	// say it saved the sandbox; after it, the resume goes ahead (the machine
	// lost the pause: it boots the sandbox from its disk).
	sandboxPauseConfirm = 5 * time.Minute
	// pausedTooLongNote is a sandbox's note when it ended paused.
	pausedTooLongNote = "it was paused for 7 days"
)

// sandboxPauseFail is why a sandbox can't pause or resume now: an HTTP
// status, a code from the contract and words for people.
type sandboxPauseFail struct {
	status     int
	code, msg  string
	retryAfter string
}

// pauseSandbox pauses a running sandbox: its machine saves it and switches
// it off at its next sync, and its billing for CPUs and memory stops.
func (s *Server) pauseSandbox(b sandboxRow, why string) *sandboxPauseFail {
	switch b.state {
	case "stopped":
		return nil // pausing or paused already
	case "starting":
		return &sandboxPauseFail{status: http.StatusConflict, code: "not_ready", msg: "the sandbox is still starting: pause it once it is running"}
	case "ready":
	default:
		return &sandboxPauseFail{status: http.StatusGone, code: "gone", msg: "the sandbox has " + map[bool]string{true: "failed", false: "ended"}[b.state == "failed"]}
	}
	var can bool
	s.db.QueryRow(`SELECT sandbox_pause FROM machines WHERE id = ?`, b.machine).Scan(&can)
	if !can {
		return &sandboxPauseFail{status: http.StatusConflict, code: "not_supported",
			msg: "this sandbox's machine can't pause sandboxes yet: its agent needs an update"}
	}
	var paused int
	s.db.QueryRow(`SELECT COUNT(*) FROM lab_sessions WHERE kind = 'sandbox' AND owner_id = ? AND state = 'stopped'`, b.owner).Scan(&paused)
	if paused >= sandboxMaxPaused {
		return &sandboxPauseFail{status: http.StatusTooManyRequests, code: "rate_limited",
			msg: fmt.Sprintf("you have %d paused sandboxes, the most you may keep: end one first", paused)}
	}
	now := nowMS()
	if err := s.labChange(b.labRow, `state = 'stopped', power = 'off', stopping = true, paused_at = ?, paused_mb = 0, last_active_at = ?, expires_at = ?`,
		now, now, now+sandboxPausedKeep.Milliseconds()); err != nil {
		return &sandboxPauseFail{status: 500, code: "internal", msg: err.Error()}
	}
	labSessionEvent(s.db, b.id, "session", "info", why)
	return nil
}

// resumeSandbox switches a paused sandbox on again, on its machine, with
// secs of time once it is ready (0: what it had). On a community machine
// its payer's credits must cover that time, as for a create.
func (s *Server) resumeSandbox(w http.ResponseWriter, b sandboxRow, secs int, why string) *sandboxPauseFail {
	switch b.state {
	case "starting", "ready":
		return nil // resuming or running already
	case "stopped":
	default:
		return &sandboxPauseFail{status: http.StatusGone, code: "gone", msg: "the sandbox has " + map[bool]string{true: "failed", false: "ended"}[b.state == "failed"]}
	}
	if secs == 0 {
		secs = b.timeout
	}
	if secs < sandboxMinSecs || secs > sandboxMaxSecs {
		return &sandboxPauseFail{status: 400, code: "invalid_request", msg: fmt.Sprintf("timeout_seconds is %d to %d", sandboxMinSecs, sandboxMaxSecs)}
	}
	now := nowMS()
	if b.stopping && now-b.pausedAt < sandboxPauseConfirm.Milliseconds() {
		return &sandboxPauseFail{status: http.StatusConflict, code: "pausing", retryAfter: "2",
			msg: "the sandbox is still pausing: its machine is saving it. Resume it again in a moment"}
	}
	var live int
	s.db.QueryRow(`SELECT COUNT(*) FROM lab_sessions WHERE kind = 'sandbox' AND owner_id = ? AND state IN ('starting','ready')`, b.owner).Scan(&live)
	if live >= sandboxMaxLive {
		return &sandboxPauseFail{status: http.StatusTooManyRequests, code: "rate_limited",
			msg: fmt.Sprintf("you have %d sandboxes starting or running, the most you may have: end or pause one first", live)}
	}
	var mem, cpu int
	s.db.QueryRow(`SELECT mem_mb, cpu_milli FROM lab_sessions WHERE id = ?`, b.id).Scan(&mem, &cpu)
	var online, room, pays bool
	s.db.QueryRow(`SELECT m.status = 'online' AND m.role = ? AND m.labs AND m.sandboxes AND m.sandbox_trusted,
  m.mem_mb - COALESCE((SELECT SUM(l.mem_mb) FROM lab_sessions l WHERE l.machine_id = m.id AND l.state IN ('starting','ready') AND l.power = 'on'), 0) >= ?,
  m.org_id IS NULL
FROM machines m WHERE m.id = ?`, proto.RoleLabs, mem, b.machine).Scan(&online, &room, &pays)
	switch {
	case !online:
		return &sandboxPauseFail{status: http.StatusServiceUnavailable, code: "unavailable", retryAfter: "60",
			msg: "the sandbox's machine is offline right now, and a paused sandbox can only resume there, where its memory and disk are: try again later"}
	case !room:
		return &sandboxPauseFail{status: http.StatusServiceUnavailable, code: "no_capacity", retryAfter: "60",
			msg: "the sandbox's machine has no room for it right now, and a paused sandbox can only resume there: try again in a minute"}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return &sandboxPauseFail{status: 500, code: "internal", msg: err.Error()}
	}
	defer tx.Rollback()
	// Its time holds credits again, on a community machine (decision 0052);
	// sandboxHold answers 402 itself.
	if pays && !s.sandboxHold(w, tx, b.owner, b.id, mem, cpu, secs, now) {
		return &sandboxPauseFail{} // answered
	}
	res, err := tx.Exec(`UPDATE lab_sessions SET state = 'starting', power = 'on', stopping = false, error = '',
  progress = '{"step":"resume","percent":0}', timeout_seconds = ?, last_active_at = ?, expires_at = ?
WHERE id = ? AND state = 'stopped'`, secs, now, now+sandboxStartAllowance.Milliseconds(), b.id)
	if err != nil {
		return &sandboxPauseFail{status: 500, code: "internal", msg: err.Error()}
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // it changed meanwhile: whatever it is now is the answer
	}
	if err := bumpVersion(tx, b.machine); err != nil {
		return &sandboxPauseFail{status: 500, code: "internal", msg: err.Error()}
	}
	if err := tx.Commit(); err != nil {
		return &sandboxPauseFail{status: 500, code: "internal", msg: err.Error()}
	}
	s.waits.wake(b.machine)
	labSessionEvent(s.db, b.id, "session", "info", why)
	return nil
}

// answerPause answers a pause or a resume: the sandbox as it is now, or why not.
func (s *Server) answerPause(w http.ResponseWriter, b sandboxRow, f *sandboxPauseFail, dashboard bool) {
	if f != nil {
		if f.status == 0 {
			return // answered already (sandboxHold's 402)
		}
		if f.retryAfter != "" {
			w.Header().Set("Retry-After", f.retryAfter)
		}
		if dashboard {
			fail(w, f.status, f.msg)
		} else {
			labFail(w, f.status, f.code, f.msg)
		}
		return
	}
	b, _ = scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ?`, b.id))
	writeJSON(w, 200, s.sandboxViewOf(b))
}

// handleSandboxPause: POST /sandbox/v1/sandboxes/{id}/pause.
func (s *Server) handleSandboxPause(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	b, ok := s.sandboxOf(w, c.user, r.PathValue("id"))
	if !ok {
		return
	}
	s.answerPause(w, b, s.pauseSandbox(b, "Paused through the API"), false)
}

// resumeBody reads a resume's optional body: {"timeout_seconds": N}.
func resumeBody(r *http.Request) (int, error) {
	var req struct {
		TimeoutSeconds int `json:"timeout_seconds"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(string(body)) == "" {
		return 0, nil
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return 0, err
	}
	return req.TimeoutSeconds, nil
}

// handleSandboxResume: POST /sandbox/v1/sandboxes/{id}/resume, with an
// optional {"timeout_seconds": N}.
func (s *Server) handleSandboxResume(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	b, ok := s.sandboxOf(w, c.user, r.PathValue("id"))
	if !ok {
		return
	}
	secs, err := resumeBody(r)
	if err != nil {
		labFail(w, 400, "invalid_request", `the body is empty, or {"timeout_seconds": N}`)
		return
	}
	s.answerPause(w, b, s.resumeSandbox(w, b, secs, "Resumed through the API"), false)
}

// mySandbox loads one of a signed-in person's sandboxes for the dashboard.
func (s *Server) mySandbox(w http.ResponseWriter, r *http.Request, u account) (sandboxRow, bool) {
	b, err := scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ? AND kind = 'sandbox' AND owner_id = ?`, r.PathValue("id"), u.ID))
	if err != nil {
		fail(w, 404, "no such sandbox")
		return b, false
	}
	return b, true
}

// handlePauseMySandbox and handleResumeMySandbox: the dashboard's Pause and
// Resume buttons, for the person whose key made the sandbox.
func (s *Server) handlePauseMySandbox(w http.ResponseWriter, r *http.Request, u account) {
	if b, ok := s.mySandbox(w, r, u); ok {
		s.answerPause(w, b, s.pauseSandbox(b, "Paused on the dashboard by "+u.Email), true)
	}
}

func (s *Server) handleResumeMySandbox(w http.ResponseWriter, r *http.Request, u account) {
	if b, ok := s.mySandbox(w, r, u); ok {
		s.answerPause(w, b, s.resumeSandbox(w, b, 0, "Resumed on the dashboard by "+u.Email), true)
	}
}
