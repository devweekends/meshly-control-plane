package cp

import (
	"log"
	"net/http"
	"strings"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Suspending an account (decision 0079), for a platform admin dealing with
// abuse. It signs the person out everywhere and refuses every way in, pauses
// their apps, powers off their VPSs and stops their job runs, sandboxes and
// the lab sessions they pay for, in an organization too. It deletes nothing
// but what a running sandbox hadn't saved, and restoring the account starts
// the apps and VPSs again.
//
// The machines they share stay in the pool, since other people's apps run on
// them: an admin removes those on the Capacity page if need be.

const (
	// heldSuspended marks what a suspension stopped (workloads.held, vps.held),
	// as heldCredits marks what the stop at zero did.
	heldSuspended = "suspended"
	suspendedNote = "its owner's account is suspended"
)

// suspendedMsg is what a suspended person reads when they sign in.
func (s *Server) suspendedMsg(u account) string {
	msg := "this account is suspended"
	if u.SuspendedWhy != "" {
		msg += " (" + u.SuspendedWhy + ")"
	}
	if s.cfg.MailReplyTo != "" {
		return msg + ": write to " + s.cfg.MailReplyTo + " if you think that's wrong"
	}
	return msg + ": ask the platform's admin if you think that's wrong"
}

func (s *Server) isSuspended(userID string) bool {
	var yes bool
	s.db.QueryRow(`SELECT suspended_at > 0 FROM users WHERE id = ?`, userID).Scan(&yes)
	return yes
}

// handleSuspend: POST /api/v1/admin/users/{id}/suspend {reason}.
func (s *Server) handleSuspend(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Reason string `json:"reason"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	reason := strings.TrimSpace(req.Reason)
	target, err := s.accountByID(r.PathValue("id"))
	switch {
	case err != nil:
		fail(w, 404, "no such person")
		return
	case !plainText(reason, 200):
		fail(w, 400, "say why, in at most 200 characters: the person sees it when they try to sign in")
		return
	case target.ID == u.ID:
		fail(w, 409, "you can't suspend yourself")
		return
	case target.IsAdmin:
		fail(w, 409, "a platform admin can't be suspended: remove their admin rights first")
		return
	case target.Suspended > 0:
		fail(w, 409, "this account is suspended already")
		return
	}
	now := nowMS()
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	tx.Exec(`UPDATE users SET suspended_at = ?, suspended_why = ? WHERE id = ?`, now, reason, target.ID)
	for _, t := range []string{"sessions", "desktop_codes", "device_logins", "vps_tickets"} {
		tx.Exec(`DELETE FROM `+t+` WHERE user_id = ?`, target.ID)
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.logSecurity(r, secEvent{UserID: target.ID, Kind: evSuspended, Detail: reason + by(u, target.ID)})
	log.Printf("accounts: %s suspended by %s", target.Email, u.Email)
	if err := s.holdSuspended(target.ID, now); err != nil { // the billing loop goes on with it each minute
		log.Printf("accounts: stopping what %s runs: %v", target.Email, err)
	}
	target, _ = s.accountByID(target.ID)
	writeJSON(w, 200, target)
}

// handleRestore: DELETE /api/v1/admin/users/{id}/suspend.
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request, u account) {
	target, err := s.accountByID(r.PathValue("id"))
	switch {
	case err != nil:
		fail(w, 404, "no such person")
		return
	case target.Suspended == 0:
		fail(w, 409, "this account isn't suspended")
		return
	}
	now := nowMS()
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	tx.Exec(`UPDATE users SET suspended_at = 0, suspended_why = '' WHERE id = ?`, target.ID)
	wake, apps, vpss, err := s.startHeld(tx, target.ID, heldSuspended, "started again: its owner's account is restored", now)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.wakeAll(wake)
	s.kickAssigner()
	s.kickBilling() // without credits, the stop at zero takes over
	s.logSecurity(r, secEvent{UserID: target.ID, Kind: evRestored, Detail: strings.TrimPrefix(by(u, target.ID), ", ")})
	log.Printf("accounts: %s restored by %s: %d app(s) and %d VPS(s) start again", target.Email, u.Email, apps, vpss)
	target, _ = s.accountByID(target.ID)
	writeJSON(w, 200, target)
}

// holdAllSuspended stops what suspended people run that came back meanwhile,
// such as an app whose build was under way.
func (s *Server) holdAllSuspended(now int64) {
	for _, id := range s.ids(`SELECT id FROM users WHERE suspended_at > 0`) {
		if err := s.holdSuspended(id, now); err != nil {
			log.Printf("accounts: stopping what %s runs: %v", id, err)
		}
	}
}

func (s *Server) holdSuspended(userID string, now int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var wake []string
	apps := s.idsTx(tx, `SELECT id FROM workloads WHERE created_by = ? AND kind = ? AND state = 'active'`, userID, proto.KindService)
	for _, id := range apps {
		wake = append(wake, stopCopies(tx, id, now)...)
		tx.Exec(`UPDATE workloads SET state = 'paused', held = ? WHERE id = ?`, heldSuspended, id)
	}
	vpss := s.idsTx(tx, `UPDATE vps SET power = 'off', held = ?, updated_at = ?
WHERE created_by = ? AND power = 'on' AND state NOT IN (?, ?) RETURNING id`, heldSuspended, now, userID, vpsDeleting, vpsLost)
	for _, id := range vpss {
		vpsEvent(tx, id, "powered off: "+suspendedNote, now)
		var machine string
		if tx.QueryRow(`SELECT machine_id FROM vps WHERE id = ?`, id).Scan(&machine) == nil && machine != "" {
			bumpVersion(tx, machine)
			wake = append(wake, machine)
		}
	}
	for _, id := range s.idsTx(tx, `SELECT id FROM workloads WHERE created_by = ? AND kind = ? AND state IN `+runActive, userID, proto.KindJob) {
		ms, err := endRun(tx, id, runCancelled, "stopped: "+suspendedNote, now)
		if err != nil {
			return err
		}
		wake = append(wake, ms...)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.wakeAll(wake)
	if len(vpss) > 0 {
		s.kickAssigner()
	}
	// Running sandboxes, template builds and lab sessions end; paused
	// sandboxes stay as they are, and nothing can resume them.
	return s.endLabsOf(userID, `('starting','ready')`, suspendedNote)
}

// endLabsOf ends the sandboxes and template builds a person owns, and the lab
// sessions they pay for, that are in one of states.
func (s *Server) endLabsOf(userID, states, note string) error {
	rows, err := s.db.Query(`SELECT `+labCols+` FROM lab_sessions WHERE (owner_id = ? OR payer_id = ?) AND state IN `+states, userID, userID)
	if err != nil {
		return err
	}
	var live []labRow
	for rows.Next() {
		l, err := scanLab(rows)
		if err != nil {
			rows.Close()
			return err
		}
		live = append(live, l)
	}
	rows.Close()
	for _, l := range live {
		if err := s.labChange(l, `state = 'ended', ended_at = ?, error = ?`, nowMS(), note); err != nil {
			return err
		}
	}
	return nil
}
