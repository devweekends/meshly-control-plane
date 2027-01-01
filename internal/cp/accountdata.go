package cp

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

// A person's data (decision 0080): a copy of it, and deleting the account.

// dataParts is what the download holds: what Meshly keeps about a person and
// what they made. Secrets, keys and tokens are left out, and only named.
var dataParts = []struct{ name, query string }{
	{"account", `SELECT u.id, u.email, u.name, u.role, o.name AS organization, u.org_role, u.created_at FROM users u LEFT JOIN orgs o ON o.id = u.org_id WHERE u.id = ?`},
	{"sign_in_methods", `SELECT provider, label, created_at FROM sign_ins WHERE user_id = ?`},
	{"github_connection", `SELECT login, created_at FROM github_connections WHERE user_id = ?`},
	{"devices", `SELECT client, ip, user_agent, created_at, seen_at FROM sessions WHERE user_id = ? ORDER BY seen_at DESC`},
	{"security_log", `SELECT at, kind, method, client, ip, user_agent, detail FROM security_events WHERE user_id = ? ORDER BY at DESC`},
	{"apps", `SELECT name, image, source, env, port, cpu_milli, mem_mb, mode, replicas, state, created_at FROM workloads WHERE created_by = ? AND job_id = '' AND state <> 'removed' ORDER BY created_at`},
	{"jobs", `SELECT name, image, cmd, env, schedule, timezone, enabled, created_at FROM jobs WHERE created_by = ? AND state = 'active' ORDER BY created_at`},
	{"custom_domains", `SELECT host, status, created_at FROM domains WHERE created_by = ? ORDER BY created_at`},
	{"vps", `SELECT name, image, cpu_milli, mem_mb, disk_mb, state, created_at FROM vps WHERE created_by = ? AND state <> 'deleted' ORDER BY created_at`},
	{"ssh_keys", `SELECT name, public_key, created_at FROM ssh_keys WHERE user_id = ?`},
	{"machines", `SELECT name, os, public_ip, cpu_milli, mem_mb, status, created_at FROM machines WHERE owner_id = ? AND status <> 'removed' ORDER BY created_at`},
	{"sandboxes", `SELECT id, lab_slug AS template, state, metadata, created_at, ended_at FROM lab_sessions WHERE owner_id = ? AND kind = 'sandbox' ORDER BY created_at DESC`},
	{"sandbox_templates", `SELECT name, version, description, dockerfile, files, created_at FROM sandbox_templates WHERE owner_id = ? ORDER BY name, version`},
	{"sandbox_volumes", `SELECT name, size_mb, created_at FROM sandbox_volumes WHERE owner_id = ? AND deleted_at = 0`},
	{"sandbox_secrets", `SELECT name, hosts, created_at FROM sandbox_secrets WHERE owner_id = ?`},
	{"sandbox_keys", `SELECT prefix, name, created_at, last_used_at, revoked_at FROM sandbox_keys WHERE user_id = ?`},
	{"payments", `SELECT method, state, credits, amount_minor, currency, reference, their_ref, receipt_no, created_at, paid_at FROM payments WHERE user_id = ? ORDER BY created_at`},
	{"credits", `SELECT at, delta_mc / 1000.0 AS credits, reason, kind FROM credit_ledger WHERE user_id = ? ORDER BY id`},
	{"requests", `SELECT email, need, state, created_at FROM use_case_requests WHERE user_id = ?`},
}

// handleMyData: GET /api/v1/me/data, a JSON file. It is written as it is
// read: a year of credits is a lot of rows.
func (s *Server) handleMyData(w http.ResponseWriter, r *http.Request, u account) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="meshly-data.json"`)
	at, _ := json.Marshal(time.Now().UTC().Format(time.RFC3339))
	fmt.Fprintf(w, "{\n\"made_at\": %s", at)
	for _, p := range dataParts {
		fmt.Fprintf(w, ",\n%q: [", p.name)
		if err := s.writeRows(w, p.query, u.ID); err != nil {
			// The file ends here, so it doesn't pass for a whole one.
			log.Printf("accounts: the data of %s: %s: %v", maskEmail(u.Email), p.name, err)
			return
		}
		fmt.Fprint(w, "]")
	}
	fmt.Fprint(w, "\n}\n")
}

// writeRows writes a query's rows as JSON objects by their columns' names,
// with times (at, …_at) as dates.
func (s *Server) writeRows(w http.ResponseWriter, query, id string) error {
	rows, err := s.db.Query(query, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	for n := 0; rows.Next(); n++ {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		row := map[string]any{}
		for i, c := range cols {
			v := vals[i]
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			if ms, ok := v.(int64); ok && (c == "at" || strings.HasSuffix(c, "_at")) {
				if v = nil; ms > 0 {
					v = time.UnixMilli(ms).UTC().Format(time.RFC3339)
				}
			}
			row[c] = v
		}
		b, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if n > 0 {
			w.Write([]byte(","))
		}
		w.Write(append([]byte("\n  "), b...))
	}
	return rows.Err()
}

// whyNotDelete says what someone must do before their account can go, or "".
func (s *Server) whyNotDelete(u account) string {
	yes := func(q string, args ...any) (b bool) {
		s.db.QueryRow(`SELECT EXISTS (`+q+`)`, args...).Scan(&b)
		return b
	}
	switch {
	case u.IsAdmin && !yes(`SELECT 1 FROM users WHERE is_admin AND id <> ?`, u.ID):
		return "you are this platform's only admin: make someone else admin first"
	case u.runsOrg() && !yes(`SELECT 1 FROM users WHERE org_id = ? AND org_role = ? AND id <> ?`, u.OrgID, orgAdmin, u.ID) &&
		yes(`SELECT 1 FROM users WHERE org_id = ? AND id <> ?`, u.OrgID, u.ID):
		return "you are your organization's only admin: make someone else admin first"
	case yes(`SELECT 1 FROM payments WHERE user_id = ? AND state = 'waiting' AND claimed_at > 0`, u.ID):
		return "a payment you sent is still being checked: wait until it is confirmed, or cancel it on the Credits page"
	case yes(`SELECT 1 FROM lab_keys WHERE payer_id = ? AND revoked_at = 0`, u.ID):
		return "a learning platform's labs are paid from this account: ask the platform's admin to move them first"
	}
	return ""
}

// handleDeleteMe: DELETE /api/v1/me {email, password}. The email is typed out
// to confirm it, and the password proves who asks, if the account has one.
func (s *Server) handleDeleteMe(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if normEmail(req.Email) != u.Email {
		fail(w, 400, "type your account's email address to confirm")
		return
	}
	var hash string
	s.db.QueryRow(`SELECT pass_hash FROM users WHERE id = ?`, u.ID).Scan(&hash)
	if hash != "" && !s.provedPassword(w, r, u, hash, req.Password, "deleting the account") {
		return
	}
	if why := s.whyNotDelete(u); why != "" {
		fail(w, 409, why)
		return
	}
	if err := s.deleteAccount(r, u); err != nil {
		log.Printf("accounts: deleting %s: %v", u.ID, err)
		fail(w, 500, "not everything could be deleted, so your account is still there: try again in a minute")
		return
	}
	http.SetCookie(w, cookie(r, "", -1))
	writeJSON(w, 200, map[string]bool{"deleted": true})
}

// deleteAccount stops and removes everything a person runs or shares, then
// their account with what names them. Each step can be done again, so one
// that fails leaves an account whose owner can try again.
//
// What stays names nobody: credit and lease rows, which other people's
// earnings add up with, and payments, which the law wants kept, all under the
// account's random id; and a keyed hash of the email, so that an address gets
// the welcome credits once.
func (s *Server) deleteAccount(r *http.Request, u account) error {
	const who = "its owner, who deleted their account"
	for _, name := range s.ids(`SELECT name FROM workloads WHERE created_by = ? AND job_id = '' AND state <> 'removed'`, u.ID) {
		if _, err := s.stopWorkload(name, "removed"); err != nil {
			return fmt.Errorf("app %s: %w", name, err)
		}
	}
	for _, id := range s.ids(`SELECT id FROM jobs WHERE created_by = ? AND state = 'active'`, u.ID) {
		if err := s.removeJob(id); err != nil {
			return fmt.Errorf("job %s: %w", id, err)
		}
	}
	for _, id := range s.ids(`SELECT id FROM vps WHERE created_by = ? AND state NOT IN ('deleted', 'deleting')`, u.ID) {
		v, err := scanVPS(s.db.QueryRow(`SELECT `+vpsCols+vpsFrom+` WHERE v.id = ?`, id))
		if err == nil {
			err = s.deleteVPS(v, who)
		}
		if err != nil {
			return fmt.Errorf("VPS %s: %w", id, err)
		}
	}
	if err := s.endLabsOf(u.ID, `('starting','ready','stopped')`, "its owner deleted their account"); err != nil {
		return err
	}
	for _, name := range s.ids(`SELECT DISTINCT name FROM sandbox_templates WHERE owner_id = ?`, u.ID) {
		s.deleteSandboxTemplate(u.ID, name)
	}
	for _, name := range s.ids(`SELECT name FROM sandbox_volumes WHERE owner_id = ? AND deleted_at = 0`, u.ID) {
		if f := s.deleteSandboxVolume(u.ID, name); f != nil {
			return fmt.Errorf("volume %s: %s", name, f.msg)
		}
	}
	for _, id := range s.ids(`SELECT id FROM machines WHERE owner_id = ? AND status <> 'removed'`, u.ID) {
		if _, err := s.removeMachine(id); err != nil {
			return fmt.Errorf("machine %s: %w", id, err)
		}
	}
	if s.app != nil {
		if token, err := s.userToken(r.Context(), u.ID); err == nil {
			s.app.revoke(r.Context(), token)
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowMS()
	for _, q := range []string{
		`UPDATE workloads SET owner = '', env = '{}', cmd = '', source = '' WHERE created_by = ?`,
		`UPDATE instances SET output = '', error = '' WHERE workload_id IN (SELECT id FROM workloads WHERE created_by = ?)`,
		`DELETE FROM builds WHERE created_by = ?`,
		`UPDATE jobs SET owner = '', env = '{}', cmd = '' WHERE created_by = ?`,
		`DELETE FROM vps_events WHERE vps_id IN (SELECT id FROM vps WHERE created_by = ?)`,
		`UPDATE machines SET name = 'removed', public_ip = '' WHERE owner_id = ?`,
		`UPDATE capacity SET name = 'removed', withdrawn_at = GREATEST(withdrawn_at, 1) WHERE owner_id = ?`,
		`UPDATE lab_sessions SET metadata = '{}' WHERE owner_id = ?`,
		`DELETE FROM sandbox_secrets WHERE owner_id = ?`,
		`DELETE FROM keys WHERE owner_id = ?`,
		`DELETE FROM desktop_codes WHERE user_id = ?`,
		`DELETE FROM device_logins WHERE user_id = ?`,
		`DELETE FROM billing_status WHERE user_id = ?`,
		`DELETE FROM security_events WHERE user_id = ?`,
		`DELETE FROM use_case_requests WHERE user_id = ?`,
		`UPDATE payments SET state = 'cancelled' WHERE user_id = ? AND state = 'waiting'`,
	} {
		if _, err := tx.Exec(q, u.ID); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	if err := s.forgetEmail(tx, u, now); err != nil {
		return err
	}
	// The rest (sessions, sign-ins, keys, links) goes with the row.
	if _, err := tx.Exec(`DELETE FROM users WHERE id = ?`, u.ID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.logSecurity(nil, secEvent{UserID: u.ID, Kind: evDeleted})
	log.Printf("accounts: %s deleted by its owner", u.ID)
	s.kickAssigner()
	s.sendMail(s.deletedMail(u))
	return nil
}

// forgetEmail drops the rows that go by the address, and the name of an
// organization whose last person leaves.
func (s *Server) forgetEmail(tx *sql.Tx, u account, now int64) error {
	key := s.emailKey(u.Email)
	if _, err := tx.Exec(`DELETE FROM security_events WHERE email_key = ?`, key); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM use_case_requests WHERE email = ?`, u.Email); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO deleted_accounts(email_key, at) VALUES(?,?) ON CONFLICT (email_key) DO UPDATE SET at = EXCLUDED.at`, key, now); err != nil {
		return err
	}
	if u.OrgID == "" {
		return nil
	}
	_, err := tx.Exec(`UPDATE orgs SET name = 'deleted ' || id, invite_code = ?, maintainer_code = ?
WHERE id = ? AND NOT EXISTS (SELECT 1 FROM users WHERE org_id = orgs.id AND id <> ?)`, newInviteCode(), newInviteCode(), u.OrgID, u.ID)
	return err
}

func (s *Server) deletedMail(u account) mail {
	p := mailParts{Heading: "Your account was deleted", Site: s.site(), Lines: []string{greeting(u.Name),
		"Your Meshly account, " + u.Email + ", was deleted as you asked, with everything it ran. This can't be undone.",
		"If you'd like to come back, you can sign up again with the same address."},
		Small: []string{"If this wasn't you, reply to this email."}}
	html, text := p.render()
	return mail{ID: newID("ad"), To: u.Email, Subject: "Your Meshly account was deleted", Text: text, HTML: html, Kind: "deleted"}
}
