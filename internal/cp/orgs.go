package cp

import (
	"log"
	"net/http"
	"strings"
)

// Organizations. Everything a person, machine, capacity promise, app or lease
// belongs to carries an org_id: empty (NULL) for the community cloud, set for
// an organization's own cloud. The two clouds share every table and every
// endpoint; only the filter differs.
//
// Anyone can create an organization at sign-up and becomes its admin. The
// organization has two secrets, each of which its admin can replace at any time:
//
//	server key   a Linux server joins the organization's pool with it through
//	             the CLI (ccloud join --key); any number of servers, no account
//	invite code  in the invite link: whoever signs up through it is a member
//
// Admins see the organization's servers, members, apps and usage; members
// deploy. Nobody pays credits inside an organization (its servers are its
// own); leases still record who used what (handleUsage).

// scope is which cloud a request looks at: one organization, the community
// cloud (Org empty), or everything (All, the platform admin's default).
type scope struct {
	All bool
	Org string
}

// scopeOf is the cloud a request looks at. The platform admin picks one with
// ?org= ("all", "community" or an organization's id); everyone else always
// sees their own: the community cloud, or their organization.
func (s *Server) scopeOf(r *http.Request, u account) scope {
	if !u.IsAdmin {
		return scope{Org: u.OrgID}
	}
	switch v := r.URL.Query().Get("org"); v {
	case "", "all":
		return scope{All: true}
	case "community":
		return scope{}
	default:
		return scope{Org: v}
	}
}

// cond is the SQL condition (and its arguments) that keeps rows of this scope.
func (sc scope) cond(col string) (string, []any) {
	switch {
	case sc.All:
		return "TRUE", nil
	case sc.Org == "":
		return col + " IS NULL", nil
	default:
		return col + " = ?", []any{sc.Org}
	}
}

// target is the organization new things (apps, capacity) go to: the scope's,
// or the person's own when they look at everything.
func (sc scope) target(u account) string {
	if sc.All {
		return u.OrgID
	}
	return sc.Org
}

type orgView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Members  int    `json:"members"`
	Machines int    `json:"machines"`
}

// handleListOrgs lists organizations for the platform admin's cloud switcher.
func (s *Server) handleListOrgs(w http.ResponseWriter, r *http.Request, u account) {
	rows, err := s.db.Query(`SELECT o.id, o.name,
  (SELECT COUNT(*) FROM users u WHERE u.org_id = o.id),
  (SELECT COUNT(*) FROM machines m WHERE m.org_id = o.id AND m.status != 'removed')
FROM orgs o ORDER BY o.name`)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []orgView{}
	for rows.Next() {
		var o orgView
		rows.Scan(&o.ID, &o.Name, &o.Members, &o.Machines)
		out = append(out, o)
	}
	writeJSON(w, 200, out)
}

type orgError string

func (e orgError) Error() string { return string(e) }

func newServerKey() string  { return "sk_" + newSecret()[:32] }
func newInviteCode() string { return newSecret()[:20] }

func (s *Server) createOrg(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !plainText(name, 60) {
		return "", orgError("enter the organization's name (up to 60 characters)")
	}
	id := newID("o")
	if _, err := s.db.Exec(`INSERT INTO orgs(id, name, server_key, invite_code, created_at) VALUES(?,?,?,?,?)`,
		id, name, newServerKey(), newInviteCode(), nowMS()); err != nil {
		if isUnique(err) {
			return "", orgError("an organization with that name exists: ask its admin for an invite link")
		}
		return "", err
	}
	return id, nil
}

// orgDetail is what an organization's admin hands out: the command that joins
// a server, and the link that brings in a member.
type orgDetail struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ServerKey   string `json:"server_key"`
	Download    string `json:"download"`     // installs the CLI on a server
	JoinCommand string `json:"join_command"` // joins the server with the key
	InviteURL   string `json:"invite_url"`
	Members     int    `json:"members"`
	Servers     int    `json:"servers"`
}

func (s *Server) orgDetail(id string) (orgDetail, error) {
	var d orgDetail
	var invite string
	err := s.db.QueryRow(`SELECT o.id, o.name, o.server_key, o.invite_code,
  (SELECT COUNT(*) FROM users u WHERE u.org_id = o.id),
  (SELECT COUNT(*) FROM machines m WHERE m.org_id = o.id AND m.status != 'removed')
FROM orgs o WHERE o.id = ?`, id).Scan(&d.ID, &d.Name, &d.ServerKey, &invite, &d.Members, &d.Servers)
	d.Download = "curl -fsSL " + s.publicURL() + "/download/ccloud-linux-amd64 -o /usr/local/bin/ccloud && chmod +x /usr/local/bin/ccloud"
	d.JoinCommand = "sudo ccloud join --server " + s.publicURL() + " --key " + d.ServerKey
	d.InviteURL = s.publicURL() + "/signup?invite=" + invite
	return d, err
}

// managedOrg is the organization u runs in this request: their own, or for
// the platform admin the one picked with ?org=.
func (s *Server) managedOrg(r *http.Request, u account) (string, bool) {
	org := u.OrgID
	if sc := s.scopeOf(r, u); u.IsAdmin && !sc.All && sc.Org != "" {
		org = sc.Org
	}
	return org, org != "" && u.manages(org)
}

// orgAdminOnly runs h for whoever runs the request's organization.
func (s *Server) orgAdminOnly(h func(http.ResponseWriter, *http.Request, account, string)) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, u account) {
		org, ok := s.managedOrg(r, u)
		if !ok {
			fail(w, 403, "only an organization's admin can do that")
			return
		}
		h(w, r, u, org)
	})
}

func (s *Server) handleOrg(w http.ResponseWriter, r *http.Request, u account, org string) {
	d, err := s.orgDetail(org)
	if err != nil {
		fail(w, 404, "no such organization")
		return
	}
	writeJSON(w, 200, d)
}

// handleNewServerKey replaces the server key: servers that joined stay, the
// old key stops working.
func (s *Server) handleNewServerKey(w http.ResponseWriter, r *http.Request, u account, org string) {
	s.db.Exec(`UPDATE orgs SET server_key = ? WHERE id = ?`, newServerKey(), org)
	log.Printf("orgs: %s replaced the server key of %s", u.Email, org)
	s.handleOrg(w, r, u, org)
}

// handleNewInvite replaces the invite link: people who joined stay.
func (s *Server) handleNewInvite(w http.ResponseWriter, r *http.Request, u account, org string) {
	s.db.Exec(`UPDATE orgs SET invite_code = ? WHERE id = ?`, newInviteCode(), org)
	log.Printf("orgs: %s replaced the invite link of %s", u.Email, org)
	s.handleOrg(w, r, u, org)
}

// handleInvite tells the sign-up page which organization an invite link is
// for. Public: the link is all the person has.
func (s *Server) handleInvite(w http.ResponseWriter, r *http.Request) {
	var name string
	if err := s.db.QueryRow(`SELECT name FROM orgs WHERE invite_code = ?`, r.PathValue("code")).Scan(&name); err != nil {
		fail(w, 404, "this invite link is not valid any more: ask your organization's admin for a new one")
		return
	}
	writeJSON(w, 200, map[string]string{"org_name": name})
}

type memberView struct {
	account
	Created int64 `json:"created"`
	Apps    int   `json:"apps"` // running or waiting
}

func (s *Server) handleOrgMembers(w http.ResponseWriter, r *http.Request, u account, org string) {
	rows, err := s.db.Query(`SELECT `+accountCols+`, u.created_at,
  (SELECT COUNT(*) FROM workloads w WHERE w.created_by = u.id AND w.state IN ('active', 'queued'))
FROM users u LEFT JOIN orgs o ON o.id = u.org_id WHERE u.org_id = ? ORDER BY u.created_at`, org)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []memberView{}
	for rows.Next() {
		var v memberView
		var err error
		if v.account, err = scanAccount(rows, &v.Created, &v.Apps); err == nil {
			out = append(out, v)
		}
	}
	writeJSON(w, 200, out)
}

// orgPerson loads a person of the organization, and whether they are its only admin.
func (s *Server) orgPerson(org, id string) (account, bool, error) {
	m, err := s.accountByID(id)
	if err != nil || m.OrgID != org {
		return m, false, errNotFound
	}
	var others int
	s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE org_id = ? AND org_role = ? AND id != ?`, org, orgAdmin, id).Scan(&others)
	return m, m.OrgRole == orgAdmin && others == 0, nil
}

// handleSetMember makes a member an admin, or an admin a member.
func (s *Server) handleSetMember(w http.ResponseWriter, r *http.Request, u account, org string) {
	var req struct {
		OrgRole string `json:"org_role"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	m, onlyAdmin, err := s.orgPerson(org, r.PathValue("id"))
	switch {
	case err != nil:
		fail(w, 404, "no such member")
		return
	case req.OrgRole != orgAdmin && req.OrgRole != orgMember:
		fail(w, 400, "org_role must be admin or member")
		return
	case onlyAdmin && req.OrgRole != orgAdmin:
		fail(w, 409, "an organization needs an admin: make someone else admin first")
		return
	}
	s.db.Exec(`UPDATE users SET org_role = ? WHERE id = ?`, req.OrgRole, m.ID)
	log.Printf("orgs: %s made %s %s of %s", u.Email, m.Email, req.OrgRole, org)
	m, _ = s.accountByID(m.ID)
	writeJSON(w, 200, m)
}

// handleRemoveMember takes a person out of the organization: their apps stop
// and their account is deleted (their usage stays in the leases).
func (s *Server) handleRemoveMember(w http.ResponseWriter, r *http.Request, u account, org string) {
	m, onlyAdmin, err := s.orgPerson(org, r.PathValue("id"))
	switch {
	case err != nil:
		fail(w, 404, "no such member")
		return
	case onlyAdmin:
		fail(w, 409, "an organization needs an admin: make someone else admin first")
		return
	}
	rows, err := s.db.Query(`SELECT name FROM workloads WHERE created_by = ? AND state != 'removed'`, m.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	var apps []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		apps = append(apps, n)
	}
	rows.Close()
	for _, n := range apps {
		s.stopWorkload(n, "removed")
	}
	s.db.Exec(`DELETE FROM users WHERE id = ?`, m.ID)
	log.Printf("orgs: %s removed %s from %s (%d apps stopped)", u.Email, m.Email, org, len(apps))
	writeJSON(w, 200, map[string]any{"removed": m.ID, "apps_stopped": len(apps)})
}
