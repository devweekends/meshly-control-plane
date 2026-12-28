package cp

// The labs alert (decision 0058): tells the team, in Slack and by email to
// every platform admin, when learners' labs can't start because no community
// lab machine is online, or none has room for a larger lab. It waits
// labsAlertAfter before telling, so an agent restarting or a short Wi-Fi drop
// stays quiet; it reminds every labsAlertRepeat while the problem lasts, and
// says when labs are back. What it last saw and told is kept in the database
// (alerts), so a restart of the control plane neither forgets an alert nor
// sends it twice.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	labsAlertName   = "labs"
	labsAlertAfter  = 5 * time.Minute // a problem must last this long before anyone is told
	labsAlertRepeat = time.Hour       // and is told again this often while it lasts
	labsAlertEvery  = time.Minute     // how often the check runs
	// labsRoomMB is the room a larger lab needs (the kubernetes labs take
	// 1536 MB): with less free on every online machine, those can't start.
	labsRoomMB = 1536
)

// Alert states.
const (
	alertOK   = "ok"
	alertLow  = "low"  // lab machines online, none with labsRoomMB free
	alertDown = "down" // no community lab machine online
)

// labsHealth is what the check saw: the community's lab machines that are
// online and have checked in, and the most room free on one of them.
type labsHealth struct {
	online, shared int // online ones, and all that share with labs
	roomMB         int
	lastName       string // when none is online: the one seen last, and when
	lastSeen       int64
}

func (h labsHealth) state() string {
	switch {
	case h.online == 0:
		return alertDown
	case h.roomMB < labsRoomMB:
		return alertLow
	}
	return alertOK
}

// labsAlertOn: there is somewhere to tell (Slack, or email), and labs are in
// use here (a lab service key), so a server without labs never alerts.
func (s *Server) labsAlertOn() bool {
	if s.alertSend == nil && s.cfg.LabsAlertSlack == "" && s.mailer == nil {
		return false
	}
	var keys int
	s.db.QueryRow(`SELECT COUNT(*) FROM lab_keys WHERE revoked_at = 0`).Scan(&keys)
	return keys > 0
}

func (s *Server) labsAlertLoop() {
	s.loop(labsAlertEvery, nil, func() { s.checkLabsAlert(time.Now()) })
}

// readLabsHealth counts the community's lab machines as placeLabs would
// choose them (labMachineWithRoom): online, checked in, labs on, no org.
func (s *Server) readLabsHealth() (labsHealth, error) {
	var h labsHealth
	err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(free), 0) FROM (
  SELECT m.mem_mb - COALESCE((SELECT SUM(l.mem_mb) FROM lab_sessions l
    WHERE l.machine_id = m.id AND l.state IN ('starting','ready') AND l.power = 'on'), 0) AS free
  FROM machines m
  WHERE m.role = ? AND m.labs AND m.status = 'online' AND m.synced_at > 0 AND m.org_id IS NULL) x`,
		proto.RoleLabs).Scan(&h.online, &h.roomMB)
	if err != nil {
		return h, err
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM machines WHERE role = ? AND org_id IS NULL AND status != 'removed'`,
		proto.RoleLabs).Scan(&h.shared)
	if h.online == 0 {
		s.db.QueryRow(`SELECT name, last_seen FROM machines WHERE role = ? AND org_id IS NULL AND status != 'removed'
ORDER BY last_seen DESC LIMIT 1`, proto.RoleLabs).Scan(&h.lastName, &h.lastSeen)
	}
	return h, nil
}

// checkLabsAlert runs one round: reads the state, keeps it, and tells the
// team when a problem has lasted labsAlertAfter, again every
// labsAlertRepeat, and once when labs are back.
func (s *Server) checkLabsAlert(at time.Time) {
	if !s.labsAlertOn() {
		return
	}
	h, err := s.readLabsHealth()
	if err != nil {
		log.Printf("labs alert: %v", err)
		return
	}
	now, state := at.UnixMilli(), h.state()
	var was, told string
	var since, toldAt int64
	switch err := s.db.QueryRow(`SELECT state, since, told_state, told_at FROM alerts WHERE name = ?`, labsAlertName).
		Scan(&was, &since, &told, &toldAt); {
	case errors.Is(err, sql.ErrNoRows):
		was, since = state, now
		s.db.Exec(`INSERT INTO alerts(name, state, since) VALUES(?,?,?) ON CONFLICT (name) DO NOTHING`, labsAlertName, state, now)
	case err != nil:
		log.Printf("labs alert: %v", err)
		return
	}
	if state != was {
		since = now
		s.db.Exec(`UPDATE alerts SET state = ?, since = ? WHERE name = ?`, state, since, labsAlertName)
	}
	var subject, text string
	switch {
	case state == alertOK && told != "" && told != alertOK:
		subject, text = s.labsBackMessage(h, toldAt, now)
		told = alertOK
	case state == alertOK:
		return
	case now-since < labsAlertAfter.Milliseconds():
		return // not long enough yet
	case told != state:
		subject, text = s.labsProblemMessage(h, state, since, now, false)
		told = state
	case now-toldAt >= labsAlertRepeat.Milliseconds():
		subject, text = s.labsProblemMessage(h, state, since, now, true)
	default:
		return
	}
	s.db.Exec(`UPDATE alerts SET told_state = ?, told_at = ? WHERE name = ?`, told, now, labsAlertName)
	log.Printf("labs alert: %s", subject)
	s.tellTeam(fmt.Sprintf("labs-%s-%d", told, now), subject, text)
}

func (s *Server) labsProblemMessage(h labsHealth, state string, since, now int64, again bool) (string, string) {
	lasting := labDuration(now - since)
	var subject, what string
	switch state {
	case alertDown:
		subject = "Meshly labs are down: no lab machine online"
		what = "No community lab machine is online, so learners' labs on Edorax can't start."
		if h.lastName != "" {
			what += fmt.Sprintf(" The last one online was %s, %s ago.", h.lastName, labDuration(now-h.lastSeen))
		} else {
			what += " No machine shares with labs."
		}
	default:
		subject = "Meshly labs are low on room"
		what = fmt.Sprintf("%d lab %s online, but the most room free on one is %.1f GB, so labs that need %.1f GB can't start.",
			h.online, pluralWord(h.online, "machine is", "machines are"), float64(h.roomMB)/1024, float64(labsRoomMB)/1024)
	}
	if again {
		subject = "Still: " + subject
	}
	text := fmt.Sprintf("%s\n\nIt has lasted %s. Turn labs on on a machine that can run them (meshly labs on, or Share with labs in the app), or bring one back online.\n\n%s/admin/labs",
		what, lasting, s.publicURL())
	return subject, text
}

func (s *Server) labsBackMessage(h labsHealth, toldAt, now int64) (string, string) {
	text := fmt.Sprintf("%d lab %s online again, with %.1f GB free on the roomiest, so labs can start. The last alert was %s ago.\n\n%s/admin/labs",
		h.online, pluralWord(h.online, "machine is", "machines are"), float64(h.roomMB)/1024, labDuration(now-toldAt), s.publicURL())
	return "Meshly labs are back", text
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// tellTeam posts to the team's Slack channel and emails every platform
// admin, in the background. Tests put their own alertSend here.
func (s *Server) tellTeam(id, subject, text string) {
	if s.alertSend != nil {
		s.alertSend(subject, text)
		return
	}
	if hook := s.cfg.LabsAlertSlack; hook != "" {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := postSlack(ctx, hook, "*"+subject+"*\n"+text); err != nil {
				log.Printf("labs alert: Slack: %v", err)
			}
		}()
	}
	if s.mailer == nil {
		return
	}
	rows, err := s.db.Query(`SELECT email FROM users WHERE is_admin ORDER BY created_at`)
	if err != nil {
		log.Printf("labs alert: %v", err)
		return
	}
	var to []string
	for rows.Next() {
		var e string
		rows.Scan(&e)
		to = append(to, e)
	}
	rows.Close()
	body := "<p>" + strings.ReplaceAll(html.EscapeString(text), "\n\n", "</p><p>") + "</p>"
	for i, e := range to {
		s.sendMail(mail{ID: fmt.Sprintf("%s-%d", id, i), To: e, Subject: subject, Text: text, HTML: body, Kind: "alert"})
	}
}

// postSlack sends text to a Slack incoming webhook. The webhook's address is
// a secret: it is never logged, errors included.
func postSlack(ctx context.Context, hook, text string) error {
	b, _ := json.Marshal(map[string]string{"text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook, bytes.NewReader(b))
	if err != nil {
		return errors.New("the webhook's address doesn't work")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		var ue interface{ Unwrap() error }
		if errors.As(err, &ue) && ue.Unwrap() != nil {
			return ue.Unwrap() // without the address
		}
		return errors.New("couldn't reach Slack")
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("Slack answered %s", resp.Status)
	}
	return nil
}
