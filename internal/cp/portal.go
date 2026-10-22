package cp

import (
	"embed"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"

	"fyp/internal/proto"
)

// Portal (Atrium only): the web front end for organizations. People sign up,
// create an organization, connect its servers with the organization's key,
// invite members by email, and deploy a container image to get a public
// address back. Everything here is scoped to one organization; the platform
// admin keeps the fyp CLI and the User API for the whole system.

//go:embed ui
var portalFiles embed.FS

//go:embed agent-install.sh
var installScript string

func (s *Server) portalRoutes(mux *http.ServeMux) {
	ui, _ := fs.Sub(portalFiles, "ui")
	mux.Handle("GET /", http.FileServer(http.FS(ui)))
	// For servers: the installer and the two programs it downloads.
	mux.HandleFunc("GET /install.sh", s.handleInstallScript)
	mux.HandleFunc("GET /download/agent", s.download(s.cfg.AgentBin, "agent"))
	mux.HandleFunc("GET /download/piko", s.download(s.cfg.PikoBin, "piko"))
	// Accounts
	mux.HandleFunc("POST /portal/api/signup", jsonWrites(s.handleSignup))
	mux.HandleFunc("POST /portal/api/login", jsonWrites(s.handleLogin))
	mux.HandleFunc("POST /portal/api/logout", jsonWrites(s.handleLogout))
	mux.HandleFunc("GET /portal/api/me", s.signedIn(s.handleMe))
	// Organizations: any member reads and deploys; admins manage the key, members and invitations.
	mux.HandleFunc("POST /portal/api/orgs", s.signedIn(s.handleCreateOrg))
	mux.HandleFunc("GET /portal/api/orgs/{org}", s.orgMember(s.handleGetOrg, false))
	mux.HandleFunc("POST /portal/api/orgs/{org}/key", s.orgMember(s.handleRotateKey, true))
	mux.HandleFunc("GET /portal/api/orgs/{org}/servers", s.orgMember(s.handleOrgServers, false))
	mux.HandleFunc("GET /portal/api/orgs/{org}/members", s.orgMember(s.handleMembers, false))
	mux.HandleFunc("DELETE /portal/api/orgs/{org}/members/{user}", s.orgMember(s.handleRemoveMember, true))
	mux.HandleFunc("GET /portal/api/orgs/{org}/invites", s.orgMember(s.handleListInvites, true))
	mux.HandleFunc("POST /portal/api/orgs/{org}/invites", s.orgMember(s.handleCreateInvite, true))
	mux.HandleFunc("DELETE /portal/api/orgs/{org}/invites/{id}", s.orgMember(s.handleRevokeInvite, true))
	mux.HandleFunc("GET /portal/api/orgs/{org}/apps", s.orgMember(s.handleListApps, false))
	mux.HandleFunc("POST /portal/api/orgs/{org}/apps", s.orgMember(s.handleCreateApp, false))
	mux.HandleFunc("DELETE /portal/api/orgs/{org}/apps/{app}", s.orgMember(s.handleDeleteApp, false))
	// Invitations: the link's page reads who invited whom before log-in.
	mux.HandleFunc("GET /portal/api/invites/{token}", s.handleInviteInfo)
	mux.HandleFunc("POST /portal/api/invites/{token}/accept", s.signedIn(s.handleAcceptInvite))
}

var appNameRe = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,18}[a-z0-9])?$`)

// endpoint is an app's Piko endpoint: the app's name and its organization's
// slug, so two organizations can both have an app called "api".
func endpoint(app, slug string) string { return app + "-" + slug }

type appView struct {
	Name      string `json:"name"`
	Image     string `json:"image"`
	Port      int    `json:"port"`
	URL       string `json:"url"`
	Status    string `json:"status"` // running, starting, waiting, failed
	Detail    string `json:"detail,omitempty"`
	Server    string `json:"server,omitempty"`
	CreatedBy string `json:"created_by"`
	Created   int64  `json:"created"`
}

func (s *Server) handleListApps(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	rows, err := s.db.Query(`SELECT w.id, w.name, w.app, w.image, w.port, w.state, w.created_at, COALESCE(x.name, '')
FROM workloads w LEFT JOIN users x ON x.id = w.created_by
WHERE w.org_id = ? AND w.state != 'removed' ORDER BY w.created_at DESC`, o.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	type found struct {
		id, endpoint, state string
		v                   appView
	}
	var list []found
	for rows.Next() {
		var f found
		rows.Scan(&f.id, &f.endpoint, &f.v.Name, &f.v.Image, &f.v.Port, &f.state, &f.v.Created, &f.v.CreatedBy)
		list = append(list, f)
	}
	rows.Close()
	waiting := s.waitingReason(o)
	out := []appView{}
	for _, f := range list {
		v := f.v
		v.URL = s.appURL(f.endpoint)
		var istate, ierr, iout, machine string
		err := s.db.QueryRow(`SELECT i.state, i.error, i.output, m.name FROM instances i JOIN machines m ON m.id = i.machine_id
WHERE i.workload_id = ? ORDER BY i.created_at DESC LIMIT 1`, f.id).Scan(&istate, &ierr, &iout, &machine)
		placed := err == nil
		switch {
		case f.state == "failed":
			v.Status, v.Detail = "failed", ierr
			if v.Detail == "" {
				v.Detail = lastLine(iout)
			}
		case placed && istate == proto.StateRunning:
			v.Status, v.Server = "running", machine
		case placed && (istate == proto.StateAssigned || istate == proto.StateStarting):
			v.Status, v.Server, v.Detail = "starting", machine, "downloading the image and starting it"
		default:
			v.Status, v.Detail = "waiting", waiting
		}
		out = append(out, v)
	}
	writeJSON(w, 200, out)
}

// lastLine is the last line a program printed, usually its error.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

// waitingReason says why an organization's app has no copy placed yet.
func (s *Server) waitingReason(o orgRow) string {
	var servers, online, free int
	s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(status = 'online'), 0) FROM machines WHERE org_id = ?`, o.ID).Scan(&servers, &online)
	switch {
	case servers == 0:
		return "no server yet: an admin connects one on the Servers page"
	case online == 0:
		return "none of the organization's servers is online"
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM units u JOIN machines m ON m.id = u.machine_id
WHERE u.owner = ? AND m.status = 'online'
  AND NOT EXISTS (SELECT 1 FROM instances i WHERE i.unit_id = u.id AND i.state IN `+active+`)`, o.Slug).Scan(&free)
	if free == 0 {
		return "every app slot on the organization's servers is in use: delete an app or connect another server"
	}
	return "being placed on a server"
}

// handleCreateApp deploys an image as a service in one of the organization's
// free units; the address comes back at once and works as soon as it runs.
func (s *Server) handleCreateApp(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	var req struct {
		Name  string `json:"name"`
		Image string `json:"image"`
		Port  int    `json:"port"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Name, req.Image = strings.TrimSpace(req.Name), strings.TrimSpace(req.Image)
	if !appNameRe.MatchString(req.Name) {
		fail(w, 400, "the app name must be 1 to 20 lowercase letters, digits or dashes, starting with a letter")
		return
	}
	ep := endpoint(req.Name, o.Slug)
	_, code, err := s.createWorkload(proto.WorkloadRequest{Name: ep, Kind: proto.KindService, Image: req.Image,
		Port: req.Port, CPUMilli: o.UnitCPU, MemMB: o.UnitMem, Replicas: 1, Owner: o.Slug},
		workloadOrigin{orgID: o.ID, app: req.Name, createdBy: u.ID})
	if code == 409 {
		err = errors.New("this organization already has an app called " + req.Name)
	}
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	log.Printf("portal: %s deployed %s (%s) in %s", u.Email, req.Name, req.Image, o.Slug)
	writeJSON(w, 200, appView{Name: req.Name, Image: req.Image, Port: req.Port, URL: s.appURL(ep),
		Status: "waiting", Detail: s.waitingReason(o), CreatedBy: u.Name, Created: nowMS()})
}

func (s *Server) handleDeleteApp(w http.ResponseWriter, r *http.Request, u account, o orgRow) {
	app := r.PathValue("app")
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM workloads WHERE name = ? AND org_id = ? AND state != 'removed'`,
		endpoint(app, o.Slug), o.ID).Scan(&n)
	if n == 0 {
		fail(w, 404, "no such app")
		return
	}
	if code, err := s.removeWorkload(endpoint(app, o.Slug)); err != nil {
		fail(w, code, err.Error())
		return
	}
	log.Printf("portal: %s deleted %s in %s", u.Email, app, o.Slug)
	writeJSON(w, 200, map[string]string{"removed": app})
}

// handleInstallScript serves the server installer with this control plane's
// addresses filled in; the organization's key is the script's first argument.
func (s *Server) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	io.WriteString(w, strings.NewReplacer("{{CP}}", s.cfg.PublicURL, "{{PIKO}}", s.cfg.PikoUpstreamURL).Replace(installScript))
}

// download serves a program a server needs: the agent, or piko for its tunnels.
func (s *Server) download(path, name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f, err := os.Open(path)
		if err != nil {
			fail(w, 404, name+" is not available from this control plane")
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || st.IsDir() {
			fail(w, 404, name+" is not available from this control plane")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		http.ServeContent(w, r, name, st.ModTime(), f)
	}
}
