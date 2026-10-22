package cp

import (
	"database/sql"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"regexp"
	"strings"
	"time"
)

// Organizations: the portal's tenants. An organization has members (admins and
// members), one key that all its servers join with, and invitations sent by
// email. Its slug owns its units and workloads, so the Atrium assigner places
// an organization's apps only on that organization's servers.

const (
	inviteTTL  = 7 * 24 * time.Hour
	orgKeyUses = 1_000_000 // one key for all of an organization's servers
)

// appSizes are the unit sizes an organization picks from: every app gets one unit.
var appSizes = map[string][2]int{"small": {250, 256}, "medium": {500, 512}, "large": {1000, 1024}}

// slugRe is an organization's short name. It ends every app's endpoint
// ("api-acme"), so with a 20-character app name it stays under Piko's 40.
var slugRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,14}[a-z0-9]$`)

type orgRow struct {
	ID, Slug, Name, Role string
	UnitCPU, UnitMem     int
}

type orgView struct {
	Slug           string `json:"slug"`
	Name           string `json:"name"`
	Role           string `json:"role"`
	AppCPU         int    `json:"app_cpu_milli"`
	AppMem         int    `json:"app_mem_mb"`
	Key            string `json:"key,omitempty"` // admins only, like the commands below
	InstallCommand string `json:"install_command,omitempty"`
	AgentCommand   string `json:"agent_command,omitempty"`
	AgentDownload  string `json:"agent_download,omitempty"`
	PikoDownload   string `json:"piko_download,omitempty"`
}

// orgMember runs h for a member of the organization named in the path, and with
// adminOnly only for its admins. Anyone else gets 404 and learns nothing about it.
func (s *Server) orgMember(h func(http.ResponseWriter, *http.Request, account, orgRow), adminOnly bool) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, u account) {
		var o orgRow
		err := s.db.QueryRow(`SELECT o.id, o.slug, o.name, o.unit_cpu, o.unit_mem, m.role FROM orgs o
JOIN members m ON m.org_id = o.id WHERE o.slug = ? AND m.user_id = ?`, r.PathValue("org"), u.ID).
			Scan(&o.ID, &o.Slug, &o.Name, &o.UnitCPU, &o.UnitMem, &o.Role)
		if err != nil {
			fail(w, 404, "no such organization")
			return
		}
		if adminOnly && o.Role != "admin" {
			fail(w, 403, "only an admin of this organization can do that")
			return
		}
		h(w, r, u, o)
	})
}

func (s *Server) handleCreateOrg(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Name string `json:"name"`
		Slug string `json:"slug"`
		Size string `json:"size"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Name, req.Slug = strings.TrimSpace(req.Name), strings.TrimSpace(req.Slug)
	if req.Size == "" {
		req.Size = "medium"
	}
	size, sizeOK := appSizes[req.Size]
	switch {
	case !plainText(req.Name, 60):
		fail(w, 400, "enter the organization's name (up to 60 characters)")
		return
	case !slugRe.MatchString(req.Slug):
		fail(w, 400, "the short name must be 3 to 16 lowercase letters, digits or dashes, starting with a letter")
		return
	case !sizeOK:
		fail(w, 400, "the app size must be small, medium or large")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	o := orgRow{ID: newID("org"), Slug: req.Slug, Name: req.Name, Role: "admin", UnitCPU: size[0], UnitMem: size[1]}
	now := nowMS()
	if _, err := tx.Exec(`INSERT INTO orgs(id, slug, name, unit_cpu, unit_mem, created_at) VALUES(?,?,?,?,?,?)`,
		o.ID, o.Slug, o.Name, o.UnitCPU, o.UnitMem, now); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			fail(w, 409, "that short name is taken: choose another")
			return
		}
		fail(w, 500, err.Error())
		return
	}
	if _, err := tx.Exec(`INSERT INTO members(org_id, user_id, role, created_at) VALUES(?,?,'admin',?)`, o.ID, u.ID, now); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := newOrgKey(tx, o.ID); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("portal: %s created organization %s", u.Email, o.Slug)
	writeJSON(w, 200, s.orgView(o))
}

// newOrgKey gives the organization a fresh key: an enrollment key that never
// runs out, and that links every server joining with it to the organization.
func newOrgKey(tx *sql.Tx, orgID string) error {
	_, err := tx.Exec(`INSERT INTO keys(key, uses_left, expires_at, org_id) VALUES(?,?,?,?)`,
		"ok_"+newSecret(), orgKeyUses, time.Now().AddDate(100, 0, 0).UnixMilli(), orgID)
	return err
}

func (s *Server) orgView(o orgRow) orgView {
	v := orgView{Slug: o.Slug, Name: o.Name, Role: o.Role, AppCPU: o.UnitCPU, AppMem: o.UnitMem}
	if o.Role != "admin" {
		return v
	}
	s.db.QueryRow(`SELECT key FROM keys WHERE org_id = ? LIMIT 1`, o.ID).Scan(&v.Key)
	v.InstallCommand = fmt.Sprintf("curl -fsSL %s/install.sh | sudo bash -s -- %s SERVER_NAME", s.cfg.PublicURL, v.Key)
	v.AgentCommand = fmt.Sprintf(`agent -cp %s -piko-url %s -key %s -name SERVER_NAME -cpu 2000 -mem 2048 -local ""`,
		s.cfg.PublicURL, s.cfg.PikoUpstreamURL, v.Key)
	v.AgentDownload = s.cfg.PublicURL + "/download/agent"
	v.PikoDownload = s.cfg.PublicURL + "/download/piko"
	return v
}

func (s *Server) handleGetOrg(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	writeJSON(w, 200, s.orgView(o))
}

// handleRotateKey replaces the organization's key. Servers that already joined
// keep working, because from their first sync on they use their own machine token.
func (s *Server) handleRotateKey(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	tx.Exec(`DELETE FROM keys WHERE org_id = ?`, o.ID)
	if err := newOrgKey(tx, o.ID); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("portal: %s made a new key for %s", u.Email, o.Slug)
	writeJSON(w, 200, s.orgView(o))
}

type serverView struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	CPUMilli  int    `json:"cpu_milli"`
	MemMB     int    `json:"mem_mb"`
	Units     int    `json:"units"`
	UnitsUsed int    `json:"units_used"`
	LastSeen  int64  `json:"last_seen"`
}

func (s *Server) handleOrgServers(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	rows, err := s.db.Query(`SELECT m.name, m.status, m.cpu_milli, m.mem_mb, m.last_seen,
  (SELECT COUNT(*) FROM units x WHERE x.machine_id = m.id),
  (SELECT COUNT(*) FROM units y WHERE y.machine_id = m.id
     AND EXISTS (SELECT 1 FROM instances i WHERE i.unit_id = y.id AND i.state IN `+active+`))
FROM machines m WHERE m.org_id = ? ORDER BY m.created_at`, o.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []serverView{}
	for rows.Next() {
		var v serverView
		rows.Scan(&v.Name, &v.Status, &v.CPUMilli, &v.MemMB, &v.LastSeen, &v.Units, &v.UnitsUsed)
		out = append(out, v)
	}
	writeJSON(w, 200, out)
}

type memberView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	Role   string `json:"role"`
	Joined int64  `json:"joined"`
}

func (s *Server) handleMembers(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	rows, err := s.db.Query(`SELECT x.id, x.name, x.email, m.role, m.created_at FROM members m
JOIN users x ON x.id = m.user_id WHERE m.org_id = ? ORDER BY m.created_at`, o.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []memberView{}
	for rows.Next() {
		var v memberView
		rows.Scan(&v.ID, &v.Name, &v.Email, &v.Role, &v.Joined)
		out = append(out, v)
	}
	writeJSON(w, 200, out)
}

// handleRemoveMember takes someone out of the organization. Their apps keep
// running: apps belong to the organization, not to the person who deployed them.
func (s *Server) handleRemoveMember(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	target := r.PathValue("user")
	var role string
	if err := s.db.QueryRow(`SELECT role FROM members WHERE org_id = ? AND user_id = ?`, o.ID, target).Scan(&role); err != nil {
		fail(w, 404, "no such member")
		return
	}
	if role == "admin" {
		var admins int
		s.db.QueryRow(`SELECT COUNT(*) FROM members WHERE org_id = ? AND role = 'admin'`, o.ID).Scan(&admins)
		if admins <= 1 {
			fail(w, 409, "an organization needs at least one admin")
			return
		}
	}
	s.db.Exec(`DELETE FROM members WHERE org_id = ? AND user_id = ?`, o.ID, target)
	log.Printf("portal: %s removed %s from %s", u.Email, target, o.Slug)
	writeJSON(w, 200, map[string]string{"removed": target})
}

type inviteView struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	InvitedBy string `json:"invited_by"`
	ExpiresAt int64  `json:"expires_at"`
	Link      string `json:"link,omitempty"` // only in the answer to the invite itself
	Emailed   bool   `json:"emailed"`
	Note      string `json:"note,omitempty"`
}

// handleCreateInvite invites an email address. The link carries a secret that
// only its hash is stored for; it is emailed when SMTP is set up, and always
// returned so the admin can also share it another way.
func (s *Server) handleCreateInvite(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	var req struct {
		Email string `json:"email"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	email := normEmail(req.Email)
	if !validEmail(email) {
		fail(w, 400, "enter a valid email address")
		return
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM members m JOIN users x ON x.id = m.user_id WHERE m.org_id = ? AND x.email = ?`,
		o.ID, email).Scan(&n)
	if n > 0 {
		fail(w, 409, email+" is already a member")
		return
	}
	token := newSecret()
	v := inviteView{ID: newID("inv"), Email: email, InvitedBy: u.Name, ExpiresAt: time.Now().Add(inviteTTL).UnixMilli(),
		Link: s.cfg.PublicURL + "/#/invite/" + token}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	tx.Exec(`DELETE FROM invites WHERE org_id = ? AND email = ?`, o.ID, email) // a new invitation replaces an older one
	if _, err := tx.Exec(`INSERT INTO invites(id, org_id, email, token_hash, invited_by, created_at, expires_at) VALUES(?,?,?,?,?,?,?)`,
		v.ID, o.ID, email, hashToken(token), u.ID, nowMS(), v.ExpiresAt); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if s.cfg.SMTPAddr != "" {
		if err := s.sendInvite(email, u.Name, o.Name, v.Link); err != nil {
			v.Note = "the email could not be sent (" + err.Error() + "), so share the link yourself"
			log.Printf("portal: invitation email to %s failed: %v", email, err)
		} else {
			v.Emailed = true
		}
	}
	log.Printf("portal: %s invited %s to %s", u.Email, email, o.Slug)
	writeJSON(w, 200, v)
}

func (s *Server) handleListInvites(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	rows, err := s.db.Query(`SELECT i.id, i.email, COALESCE(x.name, ''), i.expires_at FROM invites i
LEFT JOIN users x ON x.id = i.invited_by WHERE i.org_id = ? AND i.expires_at > ? ORDER BY i.created_at DESC`, o.ID, nowMS())
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []inviteView{}
	for rows.Next() {
		var v inviteView
		rows.Scan(&v.ID, &v.Email, &v.InvitedBy, &v.ExpiresAt)
		out = append(out, v)
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleRevokeInvite(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	res, err := s.db.Exec(`DELETE FROM invites WHERE id = ? AND org_id = ?`, r.PathValue("id"), o.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 404, "no such invitation")
		return
	}
	writeJSON(w, 200, map[string]string{"revoked": r.PathValue("id")})
}

// invite finds a valid invitation by the secret in its link.
func (s *Server) invite(token string) (id, orgID, orgName, email string, err error) {
	err = s.db.QueryRow(`SELECT i.id, i.org_id, o.name, i.email FROM invites i JOIN orgs o ON o.id = i.org_id
WHERE i.token_hash = ? AND i.expires_at > ?`, hashToken(token), nowMS()).Scan(&id, &orgID, &orgName, &email)
	return
}

// handleInviteInfo shows the invitation page who invited whom, before log-in.
func (s *Server) handleInviteInfo(w http.ResponseWriter, r *http.Request) {
	_, _, orgName, email, err := s.invite(r.PathValue("token"))
	if err != nil {
		fail(w, 404, "this invitation is no longer valid: ask for a new one")
		return
	}
	writeJSON(w, 200, map[string]string{"org_name": orgName, "email": email})
}

// handleAcceptInvite adds the logged-in person to the organization. The link
// proves they received the invitation; the account's email must also be the
// invited one, so a forwarded link does not work for someone else.
func (s *Server) handleAcceptInvite(w http.ResponseWriter, r *http.Request, u account) {
	id, orgID, _, email, err := s.invite(r.PathValue("token"))
	if err != nil {
		fail(w, 404, "this invitation is no longer valid: ask for a new one")
		return
	}
	if email != u.Email {
		fail(w, 403, "this invitation is for "+email+": log in with that email to accept it")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var slug string
	tx.QueryRow(`SELECT slug FROM orgs WHERE id = ?`, orgID).Scan(&slug)
	tx.Exec(`INSERT OR IGNORE INTO members(org_id, user_id, role, created_at) VALUES(?,?,'member',?)`, orgID, u.ID, nowMS())
	tx.Exec(`DELETE FROM invites WHERE id = ?`, id)
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("portal: %s joined %s", u.Email, slug)
	writeJSON(w, 200, map[string]string{"slug": slug})
}

// sendInvite emails an invitation through the configured SMTP server (port 587:
// Go's client switches to TLS when the server offers it, and never sends a
// password over a plain connection, except to localhost).
func (s *Server) sendInvite(to, inviter, orgName, link string) error {
	host, _, err := net.SplitHostPort(s.cfg.SMTPAddr)
	if err != nil {
		return err
	}
	var auth smtp.Auth
	if s.cfg.SMTPUser != "" {
		auth = smtp.PlainAuth("", s.cfg.SMTPUser, s.cfg.SMTPPass, host)
	}
	from := s.cfg.SMTPFrom
	if from == "" {
		from = s.cfg.SMTPUser
	}
	msg := "From: " + from + "\r\n" +
		"To: " + to + "\r\n" +
		"Subject: " + mime.QEncoding.Encode("utf-8", "Join "+orgName+" on Atrium") + "\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
		inviter + " invited you to the organization " + orgName + " on Atrium.\r\n\r\n" +
		"Open this link to join (it works for 7 days):\r\n" + link + "\r\n"
	return smtp.SendMail(s.cfg.SMTPAddr, auth, from, []string{to}, []byte(msg))
}
