package cp

import (
	"database/sql"
	"embed"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"fyp/internal/proto"
)

// The web app: one page for everyone, served at the control plane's address.
// Consumers deploy apps and run code, providers see their laptops and what
// they earned, admins see the whole pool. The desktop app uses the same API
// with its session token.

//go:embed ui
var webFiles embed.FS

// appSizes are the sizes a consumer picks from: millicores and MB.
var appSizes = map[string][2]int{"small": {250, 256}, "medium": {500, 512}, "large": {1000, 1024}}

// appNameRe is an app's name, and so the first part of its address.
var appNameRe = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,28}[a-z0-9])?$`)

// reservedNames are addresses Meshly uses itself, or that would confuse visitors.
var reservedNames = map[string]bool{"tunnel": true, "www": true, "api": true, "admin": true, "meshly": true,
	"cp": true, "piko": true, "mail": true, "app": true, "apps": true, "status": true}

// creditsPerCPUHour: what one core used for one hour earns its provider and costs its consumer.
const creditsPerCPUHour = 1.0

func (s *Server) webRoutes(mux *http.ServeMux) {
	ui, _ := fs.Sub(webFiles, "ui")
	mux.Handle("GET /", http.FileServer(http.FS(ui)))
	mux.HandleFunc("GET /download/Meshly.zip", s.handleDownload)
	mux.HandleFunc("POST /api/signup", jsonWrites(s.handleSignup))
	mux.HandleFunc("POST /api/login", jsonWrites(s.handleLogin))
	mux.HandleFunc("POST /api/logout", jsonWrites(s.handleLogout))
	mux.HandleFunc("GET /api/me", s.signedIn(s.handleMe))
	// Consumers
	mux.HandleFunc("GET /api/pool", s.signedIn(s.handlePool))
	mux.HandleFunc("GET /api/apps", s.signedIn(s.handleListApps))
	mux.HandleFunc("POST /api/apps", s.signedIn(s.handleCreateApp))
	mux.HandleFunc("POST /api/jobs", s.signedIn(s.handleCreateJob))
	mux.HandleFunc("GET /api/apps/{name}", s.signedIn(s.handleGetApp))
	mux.HandleFunc("DELETE /api/apps/{name}", s.signedIn(s.handleDeleteApp))
	mux.HandleFunc("GET /api/apps/{name}/metrics", s.signedIn(s.handleAppMetrics))
	// Providers
	mux.HandleFunc("POST /api/provider/key", s.signedIn(s.handleProviderKey))
	mux.HandleFunc("GET /api/provider/machines", s.signedIn(s.handleProviderMachines))
	mux.HandleFunc("GET /api/machines/{id}/metrics", s.signedIn(s.handleMachineMetrics))
	// Admins
	mux.HandleFunc("GET /api/admin/machines", s.adminOnly(s.handleAdminMachines))
	mux.HandleFunc("DELETE /api/admin/machines/{id}", s.adminOnly(s.handleAdminRemoveMachine))
	mux.HandleFunc("GET /api/admin/apps", s.adminOnly(s.handleAdminApps))
}

// --- consumers

type poolView struct {
	Laptops      int               `json:"laptops"` // online now
	FreeCPUMilli int               `json:"free_cpu_milli"`
	FreeMemMB    int               `json:"free_mem_mb"`
	Fits         map[string]int    `json:"fits"` // how many of each size could start now
	Sizes        map[string][2]int `json:"sizes"`
}

func (s *Server) handlePool(w http.ResponseWriter, r *http.Request, u account) {
	ms, err := s.machines(` AND m.status = 'online'`)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	v := poolView{Laptops: len(ms), Fits: map[string]int{}, Sizes: appSizes}
	for _, m := range ms {
		v.FreeCPUMilli += m.FreeCPUMilli
		v.FreeMemMB += m.FreeMemMB
		for name, sz := range appSizes {
			v.Fits[name] += min(m.FreeCPUMilli/sz[0], m.FreeMemMB/sz[1])
		}
	}
	writeJSON(w, 200, v)
}

type appView struct {
	Name     string               `json:"name"`
	Kind     string               `json:"kind"`
	Image    string               `json:"image"`
	Port     int                  `json:"port,omitempty"`
	Cmd      []string             `json:"cmd,omitempty"`
	Size     string               `json:"size,omitempty"`
	CPUMilli int                  `json:"cpu_milli"`
	MemMB    int                  `json:"mem_mb"`
	URL      string               `json:"url,omitempty"`
	Status   string               `json:"status"` // running, starting, waiting, retrying, failed, done
	Detail   string               `json:"detail,omitempty"`
	Laptop   string               `json:"laptop,omitempty"` // where it runs (or last ran)
	Owner    string               `json:"owner,omitempty"`  // admins: whose it is
	Created  int64                `json:"created"`
	ExitCode *int                 `json:"exit_code,omitempty"`
	Logs     string               `json:"logs,omitempty"`     // details only
	Attempts []proto.InstanceView `json:"attempts,omitempty"` // details only
	Credits  float64              `json:"credits"`            // spent on it so far
}

type workloadRec struct {
	id, name, kind, image, cmd, size, state, owner string
	port, cpu, mem                                  int
	created                                         int64
}

const workloadCols = `w.id, w.name, w.kind, w.image, w.cmd, w.size, w.state, COALESCE(x.email, ''), w.port, w.cpu_milli, w.mem_mb, w.created_at`

func scanWorkload(sc interface{ Scan(...any) error }) (workloadRec, error) {
	var w workloadRec
	err := sc.Scan(&w.id, &w.name, &w.kind, &w.image, &w.cmd, &w.size, &w.state, &w.owner, &w.port, &w.cpu, &w.mem, &w.created)
	return w, err
}

// appStatus works out what a consumer should see about a workload: its state
// in plain words, where it runs, and why it waits or failed.
func (s *Server) appStatus(rec workloadRec, details bool) appView {
	v := appView{Name: rec.name, Kind: rec.kind, Image: rec.image, Port: rec.port, Cmd: decodeCmd(rec.cmd),
		Size: rec.size, CPUMilli: rec.cpu, MemMB: rec.mem, Created: rec.created, Owner: rec.owner}
	if rec.kind == proto.KindService {
		v.URL = s.appURL(rec.name)
	}
	var istate, ierr, iout, laptop string
	var code sql.NullInt64
	err := s.db.QueryRow(`SELECT i.state, i.error, i.output, i.exit_code, COALESCE(m.name, '') FROM instances i
LEFT JOIN machines m ON m.id = i.machine_id WHERE i.workload_id = ? ORDER BY i.created_at DESC LIMIT 1`, rec.id).
		Scan(&istate, &ierr, &iout, &code, &laptop)
	placed := err == nil
	if code.Valid {
		c := int(code.Int64)
		v.ExitCode = &c
	}
	v.Laptop = laptop
	switch {
	case rec.state == "failed":
		v.Status, v.Detail = "failed", ierr
		if v.Detail == "" {
			v.Detail = lastLine(iout)
		}
	case rec.state == "done":
		v.Status = "done"
	case placed && istate == proto.StateRunning:
		v.Status = "running"
	case placed && (istate == proto.StateAssigned || istate == proto.StateStarting):
		v.Status, v.Detail = "starting", "downloading the image and starting it"
	case placed && istate == proto.StateFailed:
		v.Status, v.Detail = "retrying", "failed on "+laptop+": "+ierr+"; trying another laptop"
	default:
		v.Status, v.Detail, v.Laptop = "waiting", s.waitingReason(rec.cpu, rec.mem), ""
	}
	if details {
		v.Logs = iout
		if wv, err := s.workloadView(rec.name); err == nil {
			v.Attempts = wv.Instances
			for i := range v.Attempts {
				v.Attempts[i].Output = ""
			}
		}
	}
	var milliMS float64
	s.db.QueryRow(`SELECT COALESCE(SUM((CASE WHEN i.ended_at > 0 THEN i.ended_at ELSE ? END - i.started_at) * ?), 0)
FROM instances i WHERE i.workload_id = ? AND i.started_at > 0`, nowMS(), rec.cpu, rec.id).Scan(&milliMS)
	v.Credits = milliMS / 1000 / 3_600_000 * creditsPerCPUHour
	return v
}

// lastLine is the last line a program printed, usually its error.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

// waitingReason says why a workload has no copy placed yet.
func (s *Server) waitingReason(cpu, mem int) string {
	ms, err := s.machines(` AND m.status = 'online'`)
	switch {
	case err != nil:
		return "being placed on a laptop"
	case len(ms) == 0:
		return "no laptop is online right now: it starts as soon as one joins"
	}
	for _, m := range ms {
		if m.CPUMilli >= cpu && m.MemMB >= mem {
			return "no laptop has room for this size right now: it starts when one frees up"
		}
	}
	return "no laptop online shares this much: pick a smaller size, or wait for a bigger laptop"
}

// handleMe tells the page who is logged in, and their credits: earned by
// sharing laptops, spent by running apps.
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, u account) {
	var earned, spent float64
	now := nowMS()
	s.db.QueryRow(`SELECT COALESCE(SUM((CASE WHEN i.ended_at > 0 THEN i.ended_at ELSE ? END - i.started_at) * w.cpu_milli), 0)
FROM instances i JOIN workloads w ON w.id = i.workload_id JOIN machines m ON m.id = i.machine_id
WHERE m.owner_id = ? AND i.started_at > 0`, now, u.ID).Scan(&earned)
	s.db.QueryRow(`SELECT COALESCE(SUM((CASE WHEN i.ended_at > 0 THEN i.ended_at ELSE ? END - i.started_at) * w.cpu_milli), 0)
FROM instances i JOIN workloads w ON w.id = i.workload_id WHERE w.created_by = ? AND i.started_at > 0`, now, u.ID).Scan(&spent)
	toCredits := func(milliMS float64) float64 { return milliMS / 1000 / 3_600_000 * creditsPerCPUHour }
	writeJSON(w, 200, map[string]any{"user": u, "earned": toCredits(earned), "spent": toCredits(spent),
		"app_url": s.cfg.AppURL, "download": s.downloadPath() != ""})
}

// downloadPath is the provider app's zip, if this control plane hands it out.
func (s *Server) downloadPath() string {
	if s.cfg.DownloadDir == "" {
		return ""
	}
	p := filepath.Join(s.cfg.DownloadDir, "Meshly.zip")
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		return ""
	}
	return p
}

// handleDownload hands out the provider app: Meshly.exe and its agent, with
// this control plane's address built in and no secrets inside.
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	p := s.downloadPath()
	if p == "" {
		fail(w, 404, "the desktop app is not available here yet")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="Meshly.zip"`)
	http.ServeFile(w, r, p)
}

// ownWorkload loads a workload its consumer (or an admin) may see.
func (s *Server) ownWorkload(name string, u account) (workloadRec, error) {
	rec, err := scanWorkload(s.db.QueryRow(`SELECT `+workloadCols+` FROM workloads w LEFT JOIN users x ON x.id = w.created_by
WHERE w.name = ? AND w.state != 'removed'`, name))
	if err != nil {
		return rec, errors.New("no such app")
	}
	var createdBy string
	s.db.QueryRow(`SELECT created_by FROM workloads WHERE id = ?`, rec.id).Scan(&createdBy)
	if createdBy != u.ID && !u.IsAdmin {
		return rec, errors.New("no such app")
	}
	return rec, nil
}

func (s *Server) listApps(where string, args ...any) ([]appView, error) {
	rows, err := s.db.Query(`SELECT `+workloadCols+` FROM workloads w LEFT JOIN users x ON x.id = w.created_by
WHERE w.state != 'removed'`+where+` ORDER BY w.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	var recs []workloadRec
	for rows.Next() {
		if rec, err := scanWorkload(rows); err == nil {
			recs = append(recs, rec)
		}
	}
	rows.Close()
	out := []appView{}
	for _, rec := range recs {
		out = append(out, s.appStatus(rec, false))
	}
	return out, nil
}

func (s *Server) handleListApps(w http.ResponseWriter, r *http.Request, u account) {
	apps, err := s.listApps(` AND w.created_by = ?`, u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	for i := range apps {
		apps[i].Owner = ""
	}
	writeJSON(w, 200, apps)
}

func sizeOf(name string) (string, [2]int, bool) {
	if name == "" {
		name = "small"
	}
	sz, ok := appSizes[name]
	return name, sz, ok
}

// handleCreateApp deploys an image as a service; its address comes back at
// once and works as soon as it runs on a laptop.
func (s *Server) handleCreateApp(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Name  string `json:"name"`
		Image string `json:"image"`
		Port  int    `json:"port"`
		Size  string `json:"size"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Name, req.Image = strings.ToLower(strings.TrimSpace(req.Name)), strings.TrimSpace(req.Image)
	size, sz, ok := sizeOf(req.Size)
	switch {
	case !appNameRe.MatchString(req.Name):
		fail(w, 400, "the name must be 1 to 30 lowercase letters, digits or dashes, starting with a letter")
		return
	case reservedNames[req.Name]:
		fail(w, 409, "that name is taken: pick another")
		return
	case !ok:
		fail(w, 400, "size must be small, medium or large")
		return
	}
	_, code, err := s.createWorkload(proto.WorkloadRequest{Name: req.Name, Kind: proto.KindService, Image: req.Image,
		Port: req.Port, CPUMilli: sz[0], MemMB: sz[1], Replicas: 1, Owner: u.Email}, u.ID, size)
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	log.Printf("web: %s deployed %s (%s, %s)", u.Email, req.Name, req.Image, size)
	rec, _ := s.ownWorkload(req.Name, u)
	writeJSON(w, 200, s.appStatus(rec, false))
}

// handleCreateJob runs a command to completion in one of a few ready-made
// environments (or any image), on whichever laptop has room.
func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Image   string `json:"image"`
		Command string `json:"command"`
		Size    string `json:"size"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Command = strings.TrimSpace(req.Command)
	size, sz, ok := sizeOf(req.Size)
	switch {
	case req.Command == "":
		fail(w, 400, "enter a command to run")
		return
	case len(req.Command) > 8000:
		fail(w, 400, "the command is too long")
		return
	case !ok:
		fail(w, 400, "size must be small, medium or large")
		return
	}
	name := "job-" + newSecret()[:6]
	_, code, err := s.createWorkload(proto.WorkloadRequest{Name: name, Kind: proto.KindJob, Image: strings.TrimSpace(req.Image),
		Cmd: []string{"sh", "-c", req.Command}, CPUMilli: sz[0], MemMB: sz[1], Retries: 2, Owner: u.Email}, u.ID, size)
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	log.Printf("web: %s started %s (%s)", u.Email, name, req.Image)
	rec, _ := s.ownWorkload(name, u)
	writeJSON(w, 200, s.appStatus(rec, false))
}

func (s *Server) handleGetApp(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownWorkload(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, s.appStatus(rec, true))
}

func (s *Server) handleDeleteApp(w http.ResponseWriter, r *http.Request, u account) {
	name := r.PathValue("name")
	if _, err := s.ownWorkload(name, u); err != nil {
		fail(w, 404, err.Error())
		return
	}
	if code, err := s.removeWorkload(name); err != nil {
		fail(w, code, err.Error())
		return
	}
	log.Printf("web: %s removed %s", u.Email, name)
	writeJSON(w, 200, map[string]string{"removed": name})
}

// window reads ?minutes= for graphs: 5 minutes to 24 hours, 30 by default.
func window(r *http.Request) time.Duration {
	m, err := strconv.Atoi(r.URL.Query().Get("minutes"))
	if err != nil || m <= 0 {
		m = 30
	}
	return time.Duration(min(max(m, 5), 24*60)) * time.Minute
}

func (s *Server) handleAppMetrics(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownWorkload(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	ids := s.ids(`SELECT id FROM instances WHERE workload_id = ? AND started_at > 0`, rec.id)
	pts, err := s.metrics.instancesSeries(ids, window(r))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"usage": pts, "cpu_milli": rec.cpu, "mem_mb": rec.mem})
}

// --- providers

// handleProviderKey gives a signed-in provider a one-time key: the laptop that
// joins with it is theirs. The desktop app asks for one when it sets up a laptop.
func (s *Server) handleProviderKey(w http.ResponseWriter, r *http.Request, u account) {
	k, err := s.createKey(u.ID, 1, 1)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("web: %s asked for a key to share a laptop", u.Email)
	writeJSON(w, 200, k)
}

type providerMachine struct {
	proto.MachineView
	PoolMS     int64   `json:"pool_ms"`  // time in the pool, able to take work
	UsageMS    int64   `json:"usage_ms"` // time apps ran here, added up
	CPUHours   float64 `json:"cpu_hours"`
	Credits    float64 `json:"credits"`
	AppsServed int     `json:"apps_served"`
}

func (s *Server) providerView(m machineRow, now int64) providerMachine {
	v := providerMachine{MachineView: m.MachineView, PoolMS: m.poolTime(now)}
	var usage, milliMS float64
	s.db.QueryRow(`SELECT COALESCE(SUM(e - i.started_at), 0), COALESCE(SUM((e - i.started_at) * w.cpu_milli), 0), COUNT(DISTINCT i.workload_id)
FROM (SELECT *, CASE WHEN ended_at > 0 THEN ended_at ELSE ? END AS e FROM instances) i
JOIN workloads w ON w.id = i.workload_id WHERE i.machine_id = ? AND i.started_at > 0`, now, m.ID).Scan(&usage, &milliMS, &v.AppsServed)
	v.UsageMS = int64(usage)
	v.CPUHours = milliMS / 1000 / 3_600_000
	v.Credits = v.CPUHours * creditsPerCPUHour
	return v
}

func (s *Server) handleProviderMachines(w http.ResponseWriter, r *http.Request, u account) {
	ms, err := s.machines(` AND m.owner_id = ?`, u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	now := nowMS()
	out := []providerMachine{}
	for _, m := range ms {
		out = append(out, s.providerView(m, now))
	}
	writeJSON(w, 200, out)
}

// handleMachineMetrics graphs a laptop: the whole device, and Meshly's part of
// it. Its provider and admins may look.
func (s *Server) handleMachineMetrics(w http.ResponseWriter, r *http.Request, u account) {
	ms, err := s.machines(` AND m.id = ?`, r.PathValue("id"))
	if err != nil || len(ms) == 0 || (ms[0].ownerID != u.ID && !u.IsAdmin) {
		fail(w, 404, "no such laptop")
		return
	}
	device, err1 := s.metrics.machineSeries(ms[0].ID, "", window(r))
	meshly, err2 := s.metrics.machineSeries(ms[0].ID, "*", window(r))
	if err := errors.Join(err1, err2); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"device": device, "meshly": meshly})
}

// --- admins

func (s *Server) handleAdminMachines(w http.ResponseWriter, r *http.Request, u account) {
	ms, err := s.machines("")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	now := nowMS()
	out := []providerMachine{}
	for _, m := range ms {
		out = append(out, s.providerView(m, now))
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleAdminRemoveMachine(w http.ResponseWriter, r *http.Request, u account) {
	id, err := s.removeMachine(r.PathValue("id"))
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	log.Printf("web: admin %s removed laptop %s", u.Email, id)
	writeJSON(w, 200, map[string]string{"removed": id})
}

func (s *Server) handleAdminApps(w http.ResponseWriter, r *http.Request, u account) {
	apps, err := s.listApps("")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, apps)
}
