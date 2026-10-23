// Package cp is the control plane. It records machines and workloads, decides
// what runs where, and answers agents' long-polled syncs. It never carries
// workload traffic: visitors and members reach instances through Piko.
//
// Files map to the modules in the design doc:
//
//	api.go       Agent API and User API (HTTP)
//	registry.go  machine registry, heartbeat log
//	capacity.go  capacity tracker (Meshly: live spare capacity; Atrium: units)
//	units.go     unit manager (Atrium only)
//	desired.go   desired-state store and the notifier that wakes held syncs
//	assigner.go  assigner (the MVP scheduler)
//	liveness.go  liveness monitor
//	routes.go    route table and Piko tokens
//	store.go     database
//
// The organization portal (Atrium only) adds:
//
//	accounts.go  people: sign-up, log-in, sessions
//	orgs.go      organizations, their server keys, members and email invites
//	portal.go    the portal's web page, its app API and the server installer
package cp

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"fyp/internal/proto"
)

type Config struct {
	Mode         string // proto.ModeMeshly or proto.ModeAtrium
	Addr         string
	DBPath       string
	AdminToken   string // everything, including enrollment keys and units
	MemberToken  string // run workloads and see the pool; empty = no member access
	PikoSecret   string
	Hold         time.Duration // longest a sync request is held open
	OfflineAfter time.Duration // no sync for this long: machine offline
	LostAfter    time.Duration // silent this long: its instances are lost
	TokenTTL     time.Duration // Piko token lifetime, renewed on every sync

	// Portal (Atrium)
	PublicURL       string // how people and servers reach this control plane: invite links, installer
	PikoUpstreamURL string // how servers reach Piko's upstream port
	AppURL          string // a service's public address; "{name}" becomes its endpoint name
	SMTPAddr        string // host:port for invitation emails; empty = the portal shows invite links instead
	SMTPUser        string
	SMTPPass        string
	SMTPFrom        string
	AgentBin        string // agent binary servers download from /download/agent
	PikoBin         string // piko binary servers download from /download/piko
}

type Server struct {
	cfg    Config
	db     *sql.DB
	waits  *notifier
	assign chan struct{}
}

func New(cfg Config) (*Server, error) {
	if cfg.PublicURL == "" {
		cfg.PublicURL = "http://localhost:8080"
	}
	if cfg.PikoUpstreamURL == "" {
		cfg.PikoUpstreamURL = "http://localhost:8001"
	}
	if cfg.AppURL == "" {
		cfg.AppURL = "http://{name}.localhost:8000/"
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	cfg.PikoUpstreamURL = strings.TrimRight(cfg.PikoUpstreamURL, "/")
	db, err := openStore(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	return &Server{cfg: cfg, db: db, waits: newNotifier(), assign: make(chan struct{}, 1)}, nil
}

func (s *Server) Run() error {
	// An IPv4 address (e.g. 0.0.0.0:8080) gets an IPv4-only socket. Go otherwise
	// opens a dual-stack one, and WSL then sometimes forwards only [::1] to Windows.
	network := "tcp"
	if host, _, err := net.SplitHostPort(s.cfg.Addr); err == nil {
		if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
			network = "tcp4"
		}
	}
	ln, err := net.Listen(network, s.cfg.Addr)
	if err != nil {
		return err
	}
	go s.assignLoop()
	go s.livenessLoop()
	log.Printf("control plane (%s mode) listening on %s (%s)", s.cfg.Mode, s.cfg.Addr, network)
	if !s.meshly() {
		log.Printf("portal: %s/", s.cfg.PublicURL)
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	return srv.Serve(ln)
}

// Handler serves the Agent API, the User API and, in Atrium, the portal.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	// Agent API
	mux.HandleFunc("POST /agent/v1/enroll", s.handleEnroll)
	mux.HandleFunc("POST /agent/v1/sync", s.handleSync)
	// User API: members run workloads and see the pool; only admins make keys and units.
	mux.HandleFunc("GET /v1/info", s.member(s.handleInfo))
	mux.HandleFunc("POST /v1/keys", s.admin(s.handleCreateKey))
	mux.HandleFunc("GET /v1/machines", s.member(s.handleMachines))
	mux.HandleFunc("GET /v1/routes", s.member(s.handleRoutes))
	mux.HandleFunc("POST /v1/workloads", s.member(s.handleCreateWorkload))
	mux.HandleFunc("GET /v1/workloads", s.member(s.handleListWorkloads))
	mux.HandleFunc("GET /v1/workloads/{name}", s.member(s.handleGetWorkload))
	mux.HandleFunc("DELETE /v1/workloads/{name}", s.member(s.handleDeleteWorkload))
	mux.HandleFunc("POST /v1/units", s.admin(s.atriumOnly(s.handleCreateUnits)))
	mux.HandleFunc("GET /v1/units", s.admin(s.atriumOnly(s.handleListUnits)))
	mux.HandleFunc("POST /v1/units/{id}/assign", s.admin(s.atriumOnly(s.handleAssignUnit)))
	mux.HandleFunc("POST /v1/units/{id}/revoke", s.admin(s.atriumOnly(s.handleRevokeUnit)))
	if !s.meshly() {
		s.portalRoutes(mux)
	}
	return mux
}

// --- helpers

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func bearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

func (s *Server) admin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != s.cfg.AdminToken {
			fail(w, http.StatusUnauthorized, "admin token required")
			return
		}
		h(w, r)
	}
}

func (s *Server) member(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t := bearer(r)
		if t != s.cfg.AdminToken && (s.cfg.MemberToken == "" || t != s.cfg.MemberToken) {
			fail(w, http.StatusUnauthorized, "member or admin token required")
			return
		}
		h(w, r)
	}
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]string{"mode": s.cfg.Mode})
}

// --- sync: status in, full desired state out, held up to cfg.Hold.

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	machineID, err := s.machineByToken(r)
	if err != nil {
		fail(w, http.StatusUnauthorized, "unknown machine token")
		return
	}
	var req proto.SyncRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad sync body")
		return
	}
	// Take the wait channel before reading the version, so a change landing in
	// between still wakes this request.
	woken := s.waits.wait(machineID)
	if err := s.applySync(machineID, &req); err != nil {
		fail(w, 500, err.Error())
		return
	}
	var version int64
	s.db.QueryRow(`SELECT version FROM machines WHERE id = ?`, machineID).Scan(&version)
	if version == req.HaveVersion && !req.Leaving {
		select {
		case <-woken:
		case <-time.After(s.cfg.Hold):
		case <-r.Context().Done():
			return
		}
	}
	resp, err := s.desired(machineID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// applySync records the check-in and the agent's view of its instances. A report
// about an instance that is no longer active (lost, stopped, an older attempt)
// is ignored, so a late result can never count twice.
func (s *Server) applySync(machineID string, req *proto.SyncRequest) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowMS()
	wasOffline, err := recordCheckIn(tx, machineID, req, now)
	if err != nil {
		return err
	}
	if wasOffline {
		log.Printf("registry: %s is back online", machineID)
	}
	changed := false
	for _, rep := range req.Instances {
		var state, wid, kind, wname string
		err := tx.QueryRow(`SELECT i.state, i.workload_id, w.kind, w.name FROM instances i JOIN workloads w ON w.id = i.workload_id
WHERE i.id = ? AND i.machine_id = ?`, rep.ID, machineID).Scan(&state, &wid, &kind, &wname)
		if err != nil || !(state == proto.StateAssigned || state == proto.StateStarting || state == proto.StateRunning) {
			continue
		}
		switch rep.State {
		case proto.StateStarting, proto.StateRunning:
			if rep.State != state {
				tx.Exec(`UPDATE instances SET state = ?, updated_at = ? WHERE id = ?`, rep.State, now, rep.ID)
				if kind == proto.KindJob && rep.State == proto.StateRunning {
					tx.Exec(`UPDATE workloads SET state = 'running' WHERE id = ? AND state = 'queued'`, wid)
				}
			}
		case proto.StateExited:
			tx.Exec(`UPDATE instances SET state = 'exited', exit_code = ?, output = ?, updated_at = ? WHERE id = ?`,
				rep.ExitCode, rep.Output, now, rep.ID)
			result := "done"
			if rep.ExitCode == nil || *rep.ExitCode != 0 {
				result = "failed"
			}
			tx.Exec(`UPDATE workloads SET state = ? WHERE id = ?`, result, wid)
			log.Printf("job %s %s (exit code %v) on %s", wname, result, codeOf(rep.ExitCode), machineID)
			changed = true
		case proto.StateFailed:
			tx.Exec(`UPDATE instances SET state = 'failed', error = ?, output = ?, updated_at = ? WHERE id = ?`, rep.Error, rep.Output, now, rep.ID)
			tx.Exec(`UPDATE workloads SET state = 'failed' WHERE id = ?`, wid)
			log.Printf("%s failed on %s: %s", wname, machineID, rep.Error)
			changed = true
		case proto.StateEvicted:
			// The owner needed the memory: same as a lost instance, but immediate.
			tx.Exec(`UPDATE instances SET state = 'evicted', error = ?, updated_at = ? WHERE id = ?`, rep.Error, now, rep.ID)
			if kind == proto.KindJob {
				tx.Exec(`UPDATE workloads SET state = 'queued' WHERE id = ? AND state IN ('queued','running')`, wid)
			}
			log.Printf("%s evicted from %s: %s", wname, machineID, rep.Error)
			changed = true
		}
	}
	if req.Leaving {
		if err := markLost(tx, machineID, "lost", now); err != nil {
			return err
		}
		tx.Exec(`UPDATE machines SET status = 'offline' WHERE id = ?`, machineID)
		log.Printf("registry: %s is leaving: offline now, its work moves at once", machineID)
		changed = true
	}
	if changed {
		if err := bumpVersion(tx, machineID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if changed {
		s.kickAssigner()
	}
	return nil
}

func codeOf(p *int) any {
	if p == nil {
		return "none"
	}
	return *p
}

// --- workloads

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// imageRe accepts image references such as docker.io/library/nginx:1.27 or
// ghcr.io/acme/api@sha256:…. It must start with a letter or digit: the image is
// passed to `podman run` right after its options, where "-x" would be an option.
var imageRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]{0,254}$`)

// workloadOrigin says who asked for a workload through the portal (empty for the CLI).
type workloadOrigin struct{ orgID, app, createdBy string }

func (s *Server) handleCreateWorkload(w http.ResponseWriter, r *http.Request) {
	var req proto.WorkloadRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad body")
		return
	}
	v, code, err := s.createWorkload(req, workloadOrigin{})
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	writeJSON(w, 200, v)
}

// createWorkload validates and saves a workload, then wakes the assigner. On
// failure it returns the HTTP status that fits the error.
func (s *Server) createWorkload(req proto.WorkloadRequest, o workloadOrigin) (proto.WorkloadView, int, error) {
	switch {
	case !nameRe.MatchString(req.Name):
		return proto.WorkloadView{}, 400, errors.New("name must be lowercase letters, digits and dashes (it becomes the Piko endpoint)")
	case req.Image == "":
		return proto.WorkloadView{}, 400, errors.New("image is required")
	case !imageRe.MatchString(req.Image):
		return proto.WorkloadView{}, 400, errors.New("that is not an image name, e.g. docker.io/library/nginx:1.27")
	case req.Kind != proto.KindService && req.Kind != proto.KindJob:
		return proto.WorkloadView{}, 400, errors.New("kind must be service or job")
	case req.Kind == proto.KindService && (req.Port <= 0 || req.Port > 65535):
		return proto.WorkloadView{}, 400, errors.New("a service needs the container port to expose (1 to 65535)")
	}
	if req.CPUMilli <= 0 {
		req.CPUMilli = 500
	}
	if req.MemMB <= 0 {
		req.MemMB = 256
	}
	if req.Replicas <= 0 || req.Kind == proto.KindJob {
		req.Replicas = 1
	}
	if req.Retries < 0 {
		req.Retries = 0
	}
	if req.Owner == "" {
		req.Owner = "admin"
	}
	state := "active"
	if req.Kind == proto.KindJob {
		state = "queued"
	}
	_, err := s.db.Exec(`INSERT INTO workloads(id,name,kind,image,port,cmd,cpu_milli,mem_mb,replicas,retries,owner,state,created_at,org_id,app,created_by)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, newID("w"), req.Name, req.Kind, req.Image, req.Port, encodeCmd(req.Cmd),
		req.CPUMilli, req.MemMB, req.Replicas, req.Retries, req.Owner, state, nowMS(), o.orgID, o.app, o.createdBy)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return proto.WorkloadView{}, 409, errors.New("a workload with that name already exists")
		}
		return proto.WorkloadView{}, 500, err
	}
	log.Printf("workload %s created: %s %s, owner %s", req.Name, req.Kind, req.Image, req.Owner)
	s.kickAssigner()
	v, err := s.workloadView(req.Name)
	if err != nil {
		return v, 500, err
	}
	return v, 200, nil
}

func (s *Server) workloadView(name string) (proto.WorkloadView, error) {
	var v proto.WorkloadView
	var cmd string
	err := s.db.QueryRow(`SELECT id,name,kind,image,port,cmd,cpu_milli,mem_mb,replicas,retries,owner,state FROM workloads WHERE name = ?`, name).
		Scan(&v.ID, &v.Name, &v.Kind, &v.Image, &v.Port, &cmd, &v.CPUMilli, &v.MemMB, &v.Replicas, &v.Retries, &v.Owner, &v.State)
	if err != nil {
		return v, err
	}
	v.Cmd = decodeCmd(cmd)
	if v.Kind == proto.KindService {
		v.URL = s.appURL(v.Name)
	}
	rows, err := s.db.Query(`SELECT i.id, m.name, i.unit_id, i.attempt, i.state, i.exit_code, i.output, i.error, i.updated_at
FROM instances i JOIN machines m ON m.id = i.machine_id WHERE i.workload_id = ? ORDER BY i.created_at`, v.ID)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	v.Instances = []proto.InstanceView{}
	for rows.Next() {
		var i proto.InstanceView
		var code sql.NullInt64
		rows.Scan(&i.ID, &i.Machine, &i.Unit, &i.Attempt, &i.State, &code, &i.Output, &i.Error, &i.Updated)
		if code.Valid {
			c := int(code.Int64)
			i.ExitCode = &c
		}
		v.Instances = append(v.Instances, i)
	}
	return v, nil
}

func (s *Server) handleListWorkloads(w http.ResponseWriter, r *http.Request) {
	out := []proto.WorkloadView{}
	for _, n := range s.ids(`SELECT name FROM workloads WHERE state != 'removed' ORDER BY created_at`) {
		if v, err := s.workloadView(n); err == nil {
			for i := range v.Instances {
				v.Instances[i].Output = "" // keep the list short; `result` shows output
			}
			out = append(out, v)
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleGetWorkload(w http.ResponseWriter, r *http.Request) {
	v, err := s.workloadView(r.PathValue("name"))
	if err != nil {
		fail(w, 404, "no such workload")
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleDeleteWorkload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if code, err := s.removeWorkload(name); err != nil {
		fail(w, code, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"removed": name})
}

// removeWorkload stops every instance of the workload and frees its name.
func (s *Server) removeWorkload(name string) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 500, err
	}
	defer tx.Rollback()
	var id string
	if err := tx.QueryRow(`SELECT id FROM workloads WHERE name = ?`, name).Scan(&id); err != nil {
		return 404, errors.New("no such workload")
	}
	var machines []string
	rows, _ := tx.Query(`SELECT DISTINCT machine_id FROM instances WHERE workload_id = ? AND state IN `+active, id)
	for rows.Next() {
		var m string
		rows.Scan(&m)
		machines = append(machines, m)
	}
	rows.Close()
	now := nowMS()
	tx.Exec(`UPDATE instances SET state = 'stopped', updated_at = ? WHERE workload_id = ? AND state IN `+active, now, id)
	// Free the name for reuse; the row stays for history.
	tx.Exec(`UPDATE workloads SET state = 'removed', name = name || '~' || ? WHERE id = ?`, now, id)
	for _, m := range machines {
		bumpVersion(tx, m)
	}
	if err := tx.Commit(); err != nil {
		return 500, err
	}
	for _, m := range machines {
		s.waits.wake(m)
	}
	log.Printf("workload %s removed", name)
	return 200, nil
}
