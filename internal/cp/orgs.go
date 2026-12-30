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
// Anyone can create an organization at sign-up and becomes its admin (the
// super admin). Its people come in through two invite links, each of which
// the admin can replace at any time:
//
//	maintainer link  whoever signs up through it is a server maintainer: they
//	                 bring their own servers (a university lab's, say)
//	invite link      whoever signs up through it is a member, a consumer who
//	                 deploys on the organization's servers
//
// The admin and every maintainer have their own server key. A Linux server
// joins the organization's pool with it through the CLI (meshly join --key)
// and belongs to that person: any number of servers, until they replace the
// key. A maintainer sees their own servers; the admin sees every server, every
// person (with each one's key), every app and all usage. The dashboard calls
// maintainers "members" and members "consumers". Everyone deploys, onto the whole pool.
// Nobody pays credits inside an organization (its servers are its own);
// leases still record who used what (handleUsage).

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
	if _, err := s.db.Exec(`INSERT INTO orgs(id, name, invite_code, maintainer_code, created_at) VALUES(?,?,?,?,?)`,
		id, name, newInviteCode(), newInviteCode(), nowMS()); err != nil {
		if isUnique(err) {
			return "", orgError("an organization with that name exists: ask its admin for an invite link")
		}
		return "", err
	}
	return id, nil
}

// orgDetail is what an organization's admin hands out: the links that bring
// in server maintainers and members.
type orgDetail struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	MaintainerURL string `json:"maintainer_url"` // signs up a server maintainer
	InviteURL     string `json:"invite_url"`     // signs up a member (a consumer)
	Members       int    `json:"members"`        // everyone, the admin included
	Servers       int    `json:"servers"`
}

func (s *Server) orgDetail(id string) (orgDetail, error) {
	var d orgDetail
	var maintainer, invite string
	err := s.db.QueryRow(`SELECT o.id, o.name, o.maintainer_code, o.invite_code,
  (SELECT COUNT(*) FROM users u WHERE u.org_id = o.id),
  (SELECT COUNT(*) FROM machines m WHERE m.org_id = o.id AND m.status != 'removed')
FROM orgs o WHERE o.id = ?`, id).Scan(&d.ID, &d.Name, &maintainer, &invite, &d.Members, &d.Servers)
	d.MaintainerURL = s.dashboardURL() + "/signup?invite=" + maintainer
	d.InviteURL = s.dashboardURL() + "/signup?invite=" + invite
	return d, err
}

// invite is who an invite code brings in: which organization, in which role.
type invite struct {
	OrgID   string `json:"-"`
	OrgName string `json:"org_name"`
	OrgRole string `json:"org_role"` // maintainer or member
}

func (s *Server) inviteOf(code string) (invite, error) {
	var v invite
	if code = strings.TrimSpace(code); code == "" {
		return v, errNotFound
	}
	err := s.db.QueryRow(`SELECT id, name, CASE WHEN maintainer_code = ? THEN ? ELSE ? END FROM orgs
WHERE invite_code = ? OR maintainer_code = ?`, code, orgMaintainer, orgMember, code, code).Scan(&v.OrgID, &v.OrgName, &v.OrgRole)
	return v, err
}

// serverKeyView is what a person who brings servers needs: their own key and
// the commands that use it.
type serverKeyView struct {
	OrgName     string `json:"org_name"`
	ServerKey   string `json:"server_key"`
	Download    string `json:"download"`     // installs the CLI on a server
	JoinCommand string `json:"join_command"` // joins the server with the key
}

// serverKeyOf is u's server key, made the first time they need one, or anew
// when fresh (servers that joined with the old one stay).
func (s *Server) serverKeyOf(u account, fresh bool) (serverKeyView, error) {
	var key string
	if err := s.db.QueryRow(`SELECT COALESCE(server_key, '') FROM users WHERE id = ?`, u.ID).Scan(&key); err != nil {
		return serverKeyView{}, err
	}
	if key == "" || fresh {
		key = newServerKey()
		if _, err := s.db.Exec(`UPDATE users SET server_key = ? WHERE id = ?`, key, u.ID); err != nil {
			return serverKeyView{}, err
		}
	}
	return serverKeyView{OrgName: u.OrgName, ServerKey: key,
		Download:    "sudo curl -fsSL " + s.publicURL() + "/download/meshly-linux-$(uname -m) -o /usr/local/bin/meshly && sudo chmod +x /usr/local/bin/meshly",
		JoinCommand: "sudo meshly join --server " + s.publicURL() + " --key " + key}, nil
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

// serversOnly runs h for someone who brings servers into their organization:
// its admin or a server maintainer.
func (s *Server) serversOnly(h func(http.ResponseWriter, *http.Request, account)) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, u account) {
		if !u.bringsServers() {
			fail(w, 403, "only an organization's admin and its members add servers; consumers deploy")
			return
		}
		h(w, r, u)
	})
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

// handleServerKey shows the person's own server key and the commands that use it.
func (s *Server) handleServerKey(w http.ResponseWriter, r *http.Request, u account) {
	k, err := s.serverKeyOf(u, false)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, k)
}

// handleNewServerKey replaces the person's server key: their servers that
// joined stay, the old key stops working.
func (s *Server) handleNewServerKey(w http.ResponseWriter, r *http.Request, u account) {
	k, err := s.serverKeyOf(u, true)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("orgs: %s replaced their server key in %s", u.Email, u.OrgID)
	writeJSON(w, 200, k)
}

// handleNewInvite replaces the members' invite link: people who joined stay.
func (s *Server) handleNewInvite(w http.ResponseWriter, r *http.Request, u account, org string) {
	s.db.Exec(`UPDATE orgs SET invite_code = ? WHERE id = ?`, newInviteCode(), org)
	log.Printf("orgs: %s replaced the invite link of %s", u.Email, org)
	s.handleOrg(w, r, u, org)
}

// handleNewMaintainerInvite replaces the server maintainers' invite link.
func (s *Server) handleNewMaintainerInvite(w http.ResponseWriter, r *http.Request, u account, org string) {
	s.db.Exec(`UPDATE orgs SET maintainer_code = ? WHERE id = ?`, newInviteCode(), org)
	log.Printf("orgs: %s replaced the maintainer link of %s", u.Email, org)
	s.handleOrg(w, r, u, org)
}

// handleInvite tells the sign-up page which organization an invite link is
// for, and in which role. Public: the link is all the person has.
func (s *Server) handleInvite(w http.ResponseWriter, r *http.Request) {
	v, err := s.inviteOf(r.PathValue("code"))
	if err != nil {
		fail(w, 404, "this invite link is not valid any more: ask your organization's admin for a new one")
		return
	}
	writeJSON(w, 200, v)
}

type memberView struct {
	account
	Created     int64  `json:"created"`
	Apps        int    `json:"apps"`                   // running or waiting
	Servers     int    `json:"servers"`                // joined with their key
	ServerKey   string `json:"server_key,omitempty"`   // the admin's and maintainers' own key
	JoinCommand string `json:"join_command,omitempty"` // joins a server with it
}

// handleOrgMembers lists everyone in the organization for its admin, with the
// own server key of each person who brings servers, so the admin can hand it
// to whoever runs that person's servers.
func (s *Server) handleOrgMembers(w http.ResponseWriter, r *http.Request, u account, org string) {
	rows, err := s.db.Query(`SELECT `+accountCols+`, u.created_at,
  (SELECT COUNT(*) FROM workloads w WHERE w.created_by = u.id AND w.state IN ('active', 'queued')),
  (SELECT COUNT(*) FROM machines m WHERE m.owner_id = u.id AND m.org_id = u.org_id AND m.status != 'removed')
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
		if v.account, err = scanAccount(rows, &v.Created, &v.Apps, &v.Servers); err == nil {
			out = append(out, v)
		}
	}
	rows.Close()
	for i := range out {
		if out[i].bringsServers() {
			if k, err := s.serverKeyOf(out[i].account, false); err == nil {
				out[i].ServerKey, out[i].JoinCommand = k.ServerKey, k.JoinCommand
			}
		}
	}
	writeJSON(w, 200, out)
}

// handleNewMemberServerKey replaces the server key of someone who brings
// servers, for the admin (say, when it leaked): their servers that joined stay.
func (s *Server) handleNewMemberServerKey(w http.ResponseWriter, r *http.Request, u account, org string) {
	m, _, err := s.orgPerson(org, r.PathValue("id"))
	if err != nil || !m.bringsServers() {
		fail(w, 404, "no such member: only the admin and members who bring servers have a key")
		return
	}
	k, err := s.serverKeyOf(m, true)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("orgs: %s replaced the server key of %s in %s", u.Email, m.Email, org)
	writeJSON(w, 200, k)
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

// handleSetMember changes a person's role: admin, maintainer or member. A
// member brings no servers, so their key stops working; servers that joined
// with it stay until the admin removes them.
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
	case req.OrgRole != orgAdmin && req.OrgRole != orgMaintainer && req.OrgRole != orgMember:
		fail(w, 400, "org_role must be admin, maintainer or member")
		return
	case onlyAdmin && req.OrgRole != orgAdmin:
		fail(w, 409, "an organization needs an admin: make someone else admin first")
		return
	}
	s.db.Exec(`UPDATE users SET org_role = ? WHERE id = ?`, req.OrgRole, m.ID)
	if req.OrgRole == orgMember {
		s.db.Exec(`UPDATE users SET server_key = NULL WHERE id = ?`, m.ID)
	}
	log.Printf("orgs: %s made %s %s of %s", u.Email, m.Email, req.OrgRole, org)
	m, _ = s.accountByID(m.ID)
	writeJSON(w, 200, m)
}

// handleRemoveMember takes a person out of the organization: their apps stop,
// their servers leave the pool (what ran on them moves to the others) and
// their account is deleted (their usage stays in the leases).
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
	servers := s.ids(`SELECT id FROM machines WHERE owner_id = ? AND org_id = ? AND status != 'removed'`, m.ID, org)
	for _, id := range servers {
		s.removeMachine(id)
	}
	s.db.Exec(`UPDATE capacity SET withdrawn_at = ? WHERE owner_id = ? AND org_id = ? AND withdrawn_at = 0`, nowMS(), m.ID, org)
	s.db.Exec(`DELETE FROM users WHERE id = ?`, m.ID)
	log.Printf("orgs: %s removed %s from %s (%d apps stopped, %d servers removed)", u.Email, m.Email, org, len(apps), len(servers))
	writeJSON(w, 200, map[string]any{"removed": m.ID, "apps_stopped": len(apps), "servers_removed": len(servers)})
}
