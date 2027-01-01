package cp

// The Labs API (contracts/labs-api.yaml). A learning platform's server starts
// lab sessions for its learners with its organization's service key, runs
// checks in them, and hands its learners single-use terminal addresses. Each
// session's machine is a microVM on a machine with the labs role, which keeps
// it as the agent's lab manager does (internal/agent/labs.go). This file keeps
// the sessions, places them, and carries checks and terminals through the
// agent's tunnel to the guest agent in the machine (pkg/labguest).
//
//	placeLabs    a starting session gets a lab machine with room, of a CPU type its images run on
//	desiredLabs  a machine's sessions, in its sync answer
//	applyLabs    what the agent says: preparing, ready, stopped, failed
//	reapLabs     expiry, idle stop, sessions on machines that went offline
//
// Not yet: sessions with more than one machine (a private network each), and
// baking images ahead of time (a lab's first session makes its template).

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/labguest"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/tunnel"

	"github.com/gorilla/websocket"
)

const (
	labTicketTTL    = 60 * time.Second
	labExecBudget   = 25 * time.Second // an exec call answers within this, under Heroku's 30 s
	labMaxLive      = 500              // live sessions per organization
	labPlaceWait    = 2 * time.Minute  // a session nobody had room for fails after this
	labStoppedKeep  = 24 * time.Hour   // a stopped session ends after this
	labIdemKeep     = 24 * time.Hour
	labOfflineGrace = 2 * time.Minute  // a session's machine offline this long: the session failed
	labStopConfirm  = 60 * time.Second // a start waits this long at most for the machine to confirm a stop
	labImagesRead   = 10 * time.Second // a create reads what all its lab's images are built for within this
	labMissKeep     = 10 * time.Minute // an image whose builds couldn't be read isn't read again for this long
)

var (
	labSlugRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,79}$`)
	labNameRe    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	labPackageRe = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]{0,99}$`)
	labUserRe    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	labCaps      = map[string]bool{"SYS_CHROOT": true, "NET_BIND_SERVICE": true, "AUDIT_WRITE": true, "NET_ADMIN": true}
)

// --- errors, in the contract's shape: {"error", "code", "field"}

func labFail(w http.ResponseWriter, status int, code, msg string) {
	labFailField(w, status, code, msg, "")
}

func labFailField(w http.ResponseWriter, status int, code, msg, field string) {
	body := map[string]string{"error": msg, "code": code}
	if field != "" {
		body["field"] = field
	}
	switch status {
	case http.StatusTooManyRequests:
		w.Header().Set("Retry-After", "60")
	case http.StatusServiceUnavailable:
		w.Header().Set("Retry-After", "30")
	}
	writeJSON(w, status, body)
}

// --- service keys (the platform admin makes them: POST /v1/lab-keys)

type labKey struct {
	hash, org, origins string
	payer              string // who pays for its sessions on community machines; "" nobody
}

// labAuth checks the request's service key.
func (s *Server) labAuth(w http.ResponseWriter, r *http.Request) (labKey, bool) {
	k := bearer(r)
	var key labKey
	var org sql.NullString
	if strings.HasPrefix(k, "cck_") {
		err := s.db.QueryRow(`SELECT key_hash, org_id, origins, payer_id FROM lab_keys WHERE key_hash = ? AND revoked_at = 0`, hashToken(k)).
			Scan(&key.hash, &org, &key.origins, &key.payer)
		if err == nil {
			key.org = org.String
			s.labKeyUsed(key.hash)
			if rec, ok := w.(*labReply); ok {
				rec.authed, rec.org = true, key.org // labsAPI logs a refusal in the key's organization
			}
			return key, true
		}
	}
	labFail(w, http.StatusUnauthorized, "unauthorized", "a valid service key is needed (Authorization: Bearer cck_...)")
	return key, false
}

func (s *Server) handleCreateLabKey(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Org     string   `json:"org_id"`
		Name    string   `json:"name"`
		Origins []string `json:"origins"`
		// Payer is the email of the account its sessions on community
		// machines are billed to; without one, the providers who run them
		// still earn and nobody pays.
		Payer string `json:"payer"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	payer := ""
	if req.Payer = strings.TrimSpace(req.Payer); req.Payer != "" {
		if s.db.QueryRow(`SELECT id FROM users WHERE lower(email) = lower(?)`, req.Payer).Scan(&payer) != nil {
			fail(w, 404, "no account with the email "+req.Payer)
			return
		}
	}
	if req.Name = strings.TrimSpace(req.Name); req.Name == "" || len(req.Name) > 80 {
		fail(w, 400, "a name of up to 80 characters is needed")
		return
	}
	for _, o := range req.Origins {
		if u, err := url.Parse(o); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Path != "" {
			fail(w, 400, "each origin is a scheme and a host, like https://edorax.com: "+o)
			return
		}
	}
	if req.Org != "" {
		var one int
		if s.db.QueryRow(`SELECT 1 FROM orgs WHERE id = ?`, req.Org).Scan(&one) != nil {
			fail(w, 404, "no organization "+req.Org)
			return
		}
	}
	key := "cck_" + newSecret()
	prefix := key[:12]
	if _, err := s.db.Exec(`INSERT INTO lab_keys(key_hash, prefix, org_id, name, origins, payer_id, created_at) VALUES (?,?,?,?,?,?,?)`,
		hashToken(key), prefix, nullStr(req.Org), req.Name, strings.Join(req.Origins, " "), payer, nowMS()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"key": key, "prefix": prefix, "name": req.Name, "org_id": req.Org, "origins": req.Origins, "payer": req.Payer})
}

func (s *Server) handleListLabKeys(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`SELECT k.prefix, COALESCE(k.org_id, ''), k.name, k.origins, COALESCE(u.email, ''), k.created_at, k.revoked_at
FROM lab_keys k LEFT JOIN users u ON u.id = k.payer_id ORDER BY k.created_at`)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var prefix, org, name, origins, payer string
		var created, revoked int64
		rows.Scan(&prefix, &org, &name, &origins, &payer, &created, &revoked)
		out = append(out, map[string]any{"prefix": prefix, "org_id": org, "name": name, "origins": strings.Fields(origins),
			"payer": payer, "created_at": created, "revoked": revoked > 0})
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleRevokeLabKey(w http.ResponseWriter, r *http.Request) {
	res, err := s.db.Exec(`UPDATE lab_keys SET revoked_at = ? WHERE prefix = ? AND revoked_at = 0`, nowMS(), r.PathValue("prefix"))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 404, "no such live key")
		return
	}
	w.WriteHeader(204)
}

// --- the API's shapes

type labRef struct {
	Slug    string `json:"slug"`
	Version string `json:"version,omitempty"`
}

type labMachineReq struct {
	Name         string   `json:"name"`
	Main         bool     `json:"main"`
	Image        string   `json:"image"`
	Packages     []string `json:"packages"`
	Build        string   `json:"build"`
	Setup        string   `json:"setup"`
	Boot         string   `json:"boot"`
	Shutdown     string   `json:"shutdown"`
	MemMB        *int     `json:"memory_mb"`
	CPUs         *float64 `json:"cpus"`
	Pids         *int     `json:"pids"`
	Capabilities []string `json:"capabilities"`
	Sudo         bool     `json:"sudo"`
	VM           bool     `json:"vm"`
}

type labSessionReq struct {
	Lab       labRef          `json:"lab"`
	Learner   string          `json:"learner"`
	Machines  []labMachineReq `json:"machines"`
	Network   string          `json:"network"`
	TimeLimit *int            `json:"time_limit_seconds"`
	Idle      *int            `json:"idle_seconds"`
	Exclusive bool            `json:"exclusive"`
}

type labProgress struct {
	Step    string `json:"step"`
	Percent int    `json:"percent"`
	Detail  string `json:"detail,omitempty"`
}

type labMachineView struct {
	Name  string `json:"name"`
	Main  bool   `json:"main"`
	State string `json:"state"`
}

type labSessionView struct {
	ID           string           `json:"id"`
	Lab          labRef           `json:"lab"`
	Learner      string           `json:"learner"`
	State        string           `json:"state"`
	Progress     *labProgress     `json:"progress,omitempty"`
	Machines     []labMachineView `json:"machines"`
	CreatedAt    string           `json:"created_at"`
	ExpiresAt    string           `json:"expires_at"`
	LastActiveAt string           `json:"last_active_at"`
	Error        string           `json:"error,omitempty"`
}

func rfc3339(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339) }

// validate checks a request against the contract and turns its machines into
// what agents get. Labs with more than one machine wait for networking.
func (req *labSessionReq) validate() ([]proto.LabMachineSpec, string, string) {
	if !labSlugRe.MatchString(req.Lab.Slug) {
		return nil, "lab.slug", "the lab's slug: lowercase letters, digits and dashes, at most 80"
	}
	if len(req.Lab.Version) > 128 {
		return nil, "lab.version", "the lab's version is at most 128 characters"
	}
	if req.Learner == "" || len(req.Learner) > 128 {
		return nil, "learner", "the learner's id is 1 to 128 characters"
	}
	switch {
	case len(req.Machines) == 0:
		return nil, "machines", "a lab has at least one machine"
	case len(req.Machines) > 5:
		return nil, "machines", "a lab has at most 5 machines"
	}
	if req.Network != "" && req.Network != "none" && req.Network != "private" {
		return nil, "network", `network is "none" or "private"`
	}
	if req.TimeLimit != nil && (*req.TimeLimit < 300 || *req.TimeLimit > 14400) {
		return nil, "time_limit_seconds", "the time limit is 300 to 14400 seconds"
	}
	if req.Idle != nil && (*req.Idle < 60 || *req.Idle > 3600) {
		return nil, "idle_seconds", "the idle limit is 60 to 3600 seconds"
	}
	var out []proto.LabMachineSpec
	mains := 0
	seen := map[string]bool{}
	for i, m := range req.Machines {
		at := fmt.Sprintf("machines[%d].", i)
		if !labNameRe.MatchString(m.Name) {
			return nil, at + "name", "a machine's name is a lowercase hostname"
		}
		if seen[m.Name] {
			return nil, at + "name", "two machines share the name " + m.Name
		}
		seen[m.Name] = true
		if m.Main {
			mains++
		}
		last := m.Image[strings.LastIndex(m.Image, "/")+1:]
		if m.Image == "" || len(m.Image) > 512 || strings.HasSuffix(m.Image, ":latest") || !strings.ContainsAny(last, ":@") {
			return nil, at + "image", "the image must be pinned by tag or digest, not latest"
		}
		if len(m.Packages) > 100 {
			return nil, at + "packages", "at most 100 packages"
		}
		for _, p := range m.Packages {
			if !labPackageRe.MatchString(p) {
				return nil, at + "packages", "not a package name: " + p
			}
		}
		for name, script := range map[string]string{"build": m.Build, "setup": m.Setup, "boot": m.Boot, "shutdown": m.Shutdown} {
			if len(script) > 65536 {
				return nil, at + name, "a script is at most 64 KiB"
			}
		}
		mem, highest := 256, 2048
		if m.VM {
			highest = 4096
		}
		if m.MemMB != nil {
			mem = *m.MemMB
		}
		if mem < 128 || mem > highest {
			return nil, at + "memory_mb", fmt.Sprintf("memory is 128 to %d MB", highest)
		}
		cpus := 1.0
		if m.CPUs != nil {
			cpus = *m.CPUs
		}
		if cpus < 0.5 || cpus > 2 || cpus*2 != float64(int(cpus*2)) {
			return nil, at + "cpus", "CPUs are 0.5 to 2, in halves"
		}
		if m.Pids != nil && (*m.Pids < 32 || *m.Pids > 1024) {
			return nil, at + "pids", "processes are 32 to 1024"
		}
		for _, c := range m.Capabilities {
			if !labCaps[c] {
				return nil, at + "capabilities", "not an allowed capability: " + c
			}
		}
		out = append(out, proto.LabMachineSpec{Name: m.Name, Main: m.Main, Image: m.Image, Packages: m.Packages, Build: m.Build,
			Setup: m.Setup, Boot: m.Boot, Shutdown: m.Shutdown, MemMB: mem, CPUs: cpus, VM: m.VM})
	}
	if mains != 1 {
		return nil, "machines", "exactly one machine has main true"
	}
	return out, "", ""
}

// --- sessions

type labRow struct {
	id, org, learner, slug, version, spec, state, power, progress, errMsg, machine string
	generation                                                                     int64
	created, expires, active                                                       int64
	idle                                                                           int
	kind                                                                           string // lab, or sandbox (sandboxes.go)
	internet                                                                       string // a sandbox's websites, JSON ('': none)
	pausedAt                                                                       int64  // a sandbox: when it last paused (0: never; sandboxpause.go)
	secrets                                                                        string // a sandbox's keys' names, JSON ('': none; sandboxsecrets.go)
	egress                                                                         string // a sandbox's token for its gateway ('': none; sandboxegress.go)
	volumes                                                                        string // a sandbox's volumes, JSON ('': none; sandboxvolumes.go)
	// A sandbox (decision 0067, sandboxsurvival.go): fail or restart when
	// its machine goes offline, and how often it started again elsewhere.
	onLoss   string
	restarts int
}

const labCols = `id, COALESCE(org_id, ''), learner, lab_slug, lab_version, spec, state, power, progress, error, machine_id,
  generation, created_at, expires_at, last_active_at, idle_seconds, kind, internet, paused_at, secrets, egress_token, volumes,
  on_machine_loss, restarts`

func scanLab(row interface{ Scan(...any) error }) (labRow, error) {
	var l labRow
	err := row.Scan(&l.id, &l.org, &l.learner, &l.slug, &l.version, &l.spec, &l.state, &l.power, &l.progress, &l.errMsg,
		&l.machine, &l.generation, &l.created, &l.expires, &l.active, &l.idle, &l.kind, &l.internet, &l.pausedAt, &l.secrets, &l.egress, &l.volumes,
		&l.onLoss, &l.restarts)
	return l, err
}

// internetAllow is a sandbox's websites (decision 0049); nil: no internet.
func (l labRow) internetAllow() []string {
	var allow []string
	if l.internet != "" {
		json.Unmarshal([]byte(l.internet), &allow)
	}
	if len(allow) == 0 {
		return nil
	}
	return allow
}

func (l labRow) machines() []proto.LabMachineSpec {
	var ms []proto.LabMachineSpec
	json.Unmarshal([]byte(l.spec), &ms)
	return ms
}

func (l labRow) view() labSessionView {
	v := labSessionView{ID: l.id, Lab: labRef{Slug: l.slug, Version: l.version}, Learner: l.learner, State: l.state,
		CreatedAt: rfc3339(l.created), ExpiresAt: rfc3339(l.expires), LastActiveAt: rfc3339(l.active), Error: l.errMsg}
	if l.state == "starting" {
		p := labProgress{Step: "queued"}
		json.Unmarshal([]byte(l.progress), &p)
		v.Progress = &p
	} else if l.state == "ready" {
		v.Progress = &labProgress{Step: "ready", Percent: 100}
	}
	state := map[string]string{"starting": "creating", "ready": "running", "stopped": "stopped"}[l.state]
	if state == "" {
		state = "failed"
		if l.state == "ended" || l.state == "expired" {
			state = "stopped"
		}
	}
	for _, m := range l.machines() {
		v.Machines = append(v.Machines, labMachineView{Name: m.Name, Main: m.Main, State: state})
	}
	return v
}

// session loads a session of the key's organization, answering 404 itself.
func (s *Server) labSession(w http.ResponseWriter, r *http.Request, key labKey) (labRow, bool) {
	l, err := scanLab(s.db.QueryRow(`SELECT `+labCols+` FROM lab_sessions WHERE id = ? AND COALESCE(org_id, '') = ? AND kind = 'lab'`, r.PathValue("id"), key.org))
	if err != nil {
		labFail(w, http.StatusNotFound, "not_found", "no such lab session")
		return l, false
	}
	return l, true
}

func labLive(state string) bool { return state == "starting" || state == "ready" || state == "stopped" }

// labRunning answers 410 or 409 itself unless the session is ready.
func labRunning(w http.ResponseWriter, l labRow) bool {
	switch {
	case !labLive(l.state):
		labFail(w, http.StatusGone, "gone", "the lab session is "+l.state)
	case l.state != "ready":
		labFail(w, http.StatusConflict, "not_ready", "the lab session is "+l.state)
	default:
		return true
	}
	return false
}

func newLabID() string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 24)
	rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return "lab_" + string(b)
}

func (s *Server) handleLabCreate(w http.ResponseWriter, r *http.Request) {
	key, ok := s.labAuth(w, r)
	if !ok {
		return
	}
	idem := r.Header.Get("Idempotency-Key")
	if len(idem) < 8 || len(idem) > 128 {
		labFailField(w, 400, "invalid_request", "an Idempotency-Key header of 8 to 128 characters is needed", "Idempotency-Key")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		labFail(w, 400, "invalid_request", "the body is too large")
		return
	}
	bodyHash := hashToken(string(body))
	var seenHash, seenID string
	var seenStatus int
	err = s.db.QueryRow(`SELECT body_hash, session_id, status FROM lab_idempotency WHERE key_hash = ? AND idem = ?`, key.hash, idem).
		Scan(&seenHash, &seenID, &seenStatus)
	if err == nil {
		if seenHash != bodyHash {
			labFail(w, http.StatusConflict, "conflict", "this Idempotency-Key was used with a different body")
			return
		}
		if l, err := scanLab(s.db.QueryRow(`SELECT `+labCols+` FROM lab_sessions WHERE id = ?`, seenID)); err == nil {
			writeJSON(w, seenStatus, l.view())
			return
		}
	}
	var req labSessionReq
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		labFail(w, 400, "invalid_request", "the body is not a session request: "+err.Error())
		return
	}
	machines, field, msg := req.validate()
	if field != "" {
		labFailField(w, 400, "invalid_request", msg, field)
		return
	}
	now := nowMS()
	remember := func(id string, status int) {
		s.db.Exec(`INSERT INTO lab_idempotency(key_hash, idem, body_hash, session_id, status, created_at) VALUES (?,?,?,?,?,?)
ON CONFLICT DO NOTHING`, key.hash, idem, bodyHash, id, status, now)
	}
	// The learner's live session of this lab answers instead of a new one.
	if l, err := scanLab(s.db.QueryRow(`SELECT `+labCols+` FROM lab_sessions
WHERE COALESCE(org_id, '') = ? AND learner = ? AND lab_slug = ? AND state IN ('starting','ready','stopped') AND kind = 'lab'`, key.org, req.Learner, req.Lab.Slug)); err == nil {
		remember(l.id, 200)
		writeJSON(w, 200, l.view())
		return
	}
	// The CPU types whose lab machines can run every machine of the lab,
	// before anything else changes: an image nothing here can run is refused.
	arches, field, msg := s.labArches(r.Context(), machines)
	if field != "" {
		labFailField(w, 400, "invalid_request", msg, field)
		return
	}
	// One lab at a time for this learner, when asked: their sessions of other
	// labs end first, so the room their machines held goes to this one.
	if req.Exclusive {
		if err := s.endLearnerLabs(key.org, req.Learner, req.Lab.Slug); err != nil {
			labFail(w, 500, "internal", err.Error())
			return
		}
	}
	var live int
	s.db.QueryRow(`SELECT COUNT(*) FROM lab_sessions WHERE COALESCE(org_id, '') = ? AND state IN ('starting','ready','stopped') AND kind = 'lab'`, key.org).Scan(&live)
	if live >= labMaxLive {
		labFail(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("this organization has %d live lab sessions, the most it may have", live))
		return
	}
	mem := 0
	for _, m := range machines {
		mem += m.MemMB
	}
	downloads := labDownloads(machines)
	where, ok := s.labMachineWithRoom(mem, key.org, arches, labNeeds{downloads: downloads, cluster: labRunsCluster(machines)})
	if !ok {
		labFail(w, http.StatusServiceUnavailable, "no_capacity", "no lab machine that may run this lab's images ("+labCPUs(arches)+") has room for it right now")
		return
	}
	if key.payer != "" && s.isSuspended(key.payer) {
		labFail(w, http.StatusForbidden, "suspended", "the account that pays for this key's lab sessions is suspended")
		return
	}
	if key.payer != "" { // on a community machine the key's payer pays: none left, no session (billing.go)
		var machineOrg string
		s.db.QueryRow(`SELECT COALESCE(org_id, '') FROM machines WHERE id = ?`, where).Scan(&machineOrg)
		if machineOrg == "" && s.outOfCredits(key.payer) {
			labFail(w, http.StatusPaymentRequired, "no_credits", "the account that pays for this key's lab sessions on community machines has no credits left")
			return
		}
	}
	limit, idle := 3600, 1200
	if req.TimeLimit != nil {
		limit = *req.TimeLimit
	}
	if req.Idle != nil {
		idle = *req.Idle
	}
	spec, _ := json.Marshal(machines)
	id := newLabID()
	_, err = s.db.Exec(`INSERT INTO lab_sessions(id, org_id, learner, lab_slug, lab_version, payer_id, spec, mem_mb, arches, downloads, state, progress,
  idle_seconds, created_at, expires_at, last_active_at) VALUES (?,?,?,?,?,?,?,?,?,?,'starting','{"step":"queued","percent":0}',?,?,?,?)`,
		id, nullStr(key.org), req.Learner, req.Lab.Slug, req.Lab.Version, key.payer, string(spec), mem, arches, downloads, idle, now, now+int64(limit)*1000, now)
	if err != nil {
		// Two creates raced for the same learner and lab: answer the winner.
		if l, err2 := scanLab(s.db.QueryRow(`SELECT `+labCols+` FROM lab_sessions
WHERE COALESCE(org_id, '') = ? AND learner = ? AND lab_slug = ? AND state IN ('starting','ready','stopped') AND kind = 'lab'`, key.org, req.Learner, req.Lab.Slug)); err2 == nil {
			remember(l.id, 200)
			writeJSON(w, 200, l.view())
			return
		}
		labFail(w, 500, "internal", err.Error())
		return
	}
	remember(id, 201)
	labSessionEvent(s.db, id, "session", "info", "Started: waiting for a lab machine with room")
	s.kickAssigner()
	l, _ := scanLab(s.db.QueryRow(`SELECT `+labCols+` FROM lab_sessions WHERE id = ?`, id))
	writeJSON(w, 201, l.view())
}

func (s *Server) handleLabGet(w http.ResponseWriter, r *http.Request) {
	key, ok := s.labAuth(w, r)
	if !ok {
		return
	}
	if l, ok := s.labSession(w, r, key); ok {
		writeJSON(w, 200, l.view())
	}
}

// labChange updates a session and tells its machine, in one transaction.
func (s *Server) labChange(l labRow, set string, args ...any) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE lab_sessions SET `+set+` WHERE id = ?`, append(args, l.id)...); err != nil {
		return err
	}
	if l.machine != "" {
		if err := syncLabLeases(tx, nowMS(), l.machine); err != nil { // billing stops at once on a stop or an end
			return err
		}
		if err := bumpVersion(tx, l.machine); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if l.machine != "" {
		s.waits.wake(l.machine)
	}
	return nil
}

// endLearnerLabs ends a learner's live sessions of labs other than keep (an
// exclusive create).
func (s *Server) endLearnerLabs(org, learner, keep string) error {
	rows, err := s.db.Query(`SELECT `+labCols+` FROM lab_sessions
WHERE COALESCE(org_id, '') = ? AND learner = ? AND lab_slug <> ? AND state IN ('starting','ready','stopped') AND kind = 'lab'`, org, learner, keep)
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
		if err := s.labChange(l, `state = 'ended', ended_at = ?`, nowMS()); err != nil {
			return err
		}
		labSessionEvent(s.db, l.id, "session", "info", "Ended: the learner started another lab")
	}
	return nil
}

func (s *Server) handleLabDelete(w http.ResponseWriter, r *http.Request) {
	key, ok := s.labAuth(w, r)
	if !ok {
		return
	}
	l, ok := s.labSession(w, r, key)
	if !ok {
		return
	}
	if labLive(l.state) {
		if err := s.labChange(l, `state = 'ended', ended_at = ?`, nowMS()); err != nil {
			labFail(w, 500, "internal", err.Error())
			return
		}
		labSessionEvent(s.db, l.id, "session", "info", "Ended through the API")
	}
	w.WriteHeader(204)
}

func (s *Server) handleLabPower(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ok := s.labAuth(w, r)
		if !ok {
			return
		}
		l, ok := s.labSession(w, r, key)
		if !ok {
			return
		}
		if !labLive(l.state) {
			labFail(w, http.StatusGone, "gone", "the lab session is "+l.state)
			return
		}
		now := nowMS()
		var err error
		did := "" // the line for the labs log, if the action changed anything
		switch action {
		case "stop":
			if l.state != "stopped" {
				err = s.labChange(l, `state = 'stopped', power = 'off', stopping = true, last_active_at = ?`, now)
				did = "Stopped through the API"
			}
		case "start":
			if l.state != "stopped" {
				break
			}
			// A start waits until the machine has said its machines stopped
			// (shutdown scripts, writing the disks): before that, the machine
			// might not yet have seen the stop, and its last word would still
			// be "ready". After labStopConfirm it goes ahead anyway.
			var stopping bool
			var since int64
			s.db.QueryRow(`SELECT stopping, last_active_at FROM lab_sessions WHERE id = ?`, l.id).Scan(&stopping, &since)
			if stopping && now-since < labStopConfirm.Milliseconds() {
				w.Header().Set("Retry-After", "2")
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "not_ready",
					"error": "the lab's machines are still stopping: start it again in a moment"})
				return
			}
			err = s.labChange(l, `state = 'starting', power = 'on', stopping = false, progress = '{"step":"boot","percent":0}', last_active_at = ?`, now)
			did = "Started again through the API"
		case "reset":
			err = s.labChange(l, `state = 'starting', power = 'on', stopping = false, generation = generation + 1, error = '',
  progress = '{"step":"queued","percent":0}', last_active_at = ?`, now)
			did = "Reset through the API: fresh machines"
		}
		if err != nil {
			labFail(w, 500, "internal", err.Error())
			return
		}
		if did != "" {
			labSessionEvent(s.db, l.id, "session", "info", did)
		}
		l, _ = scanLab(s.db.QueryRow(`SELECT `+labCols+` FROM lab_sessions WHERE id = ?`, l.id))
		writeJSON(w, 200, l.view())
	}
}

func (s *Server) labTouch(id string) {
	s.db.Exec(`UPDATE lab_sessions SET last_active_at = ? WHERE id = ?`, nowMS(), id)
}

// mainMachine is the machine runs and terminals default to.
func (l labRow) mainMachine(name string) (string, bool) {
	for _, m := range l.machines() {
		if (name == "" && m.Main) || (name != "" && m.Name == name) {
			return m.Name, true
		}
	}
	return "", false
}

func (s *Server) handleLabExec(w http.ResponseWriter, r *http.Request) {
	key, ok := s.labAuth(w, r)
	if !ok {
		return
	}
	l, ok := s.labSession(w, r, key)
	if !ok || !labRunning(w, l) {
		return
	}
	var req struct {
		Runs []struct {
			Machine string `json:"machine"`
			Script  string `json:"script"`
			Timeout int    `json:"timeout_seconds"`
			User    string `json:"user"`
		} `json:"runs"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if len(req.Runs) == 0 || len(req.Runs) > 64 {
		labFailField(w, 400, "invalid_request", "1 to 64 runs", "runs")
		return
	}
	for i, run := range req.Runs {
		at := fmt.Sprintf("runs[%d].", i)
		switch {
		case len(run.Script) > 65536:
			labFailField(w, 400, "invalid_request", "a script is at most 64 KiB", at+"script")
			return
		case run.Timeout < 0 || run.Timeout > 60:
			labFailField(w, 400, "invalid_request", "the time limit is 1 to 60 seconds", at+"timeout_seconds")
			return
		case run.User != "" && !labUserRe.MatchString(run.User):
			labFailField(w, 400, "invalid_request", "not a user name", at+"user")
			return
		}
		if _, ok := l.mainMachine(run.Machine); !ok {
			labFailField(w, 400, "invalid_request", "the session has no machine "+strconv.Quote(run.Machine), at+"machine")
			return
		}
	}
	s.labTouch(l.id)
	deadline := time.Now().Add(labExecBudget)
	results := make([]labExecResult, 0, len(req.Runs))
	waiting := false
	for i, run := range req.Runs {
		limit := run.Timeout
		if limit == 0 {
			limit = labExecDefaultSecs
		}
		secs, ok := labRunTime(i == 0, limit, time.Until(deadline))
		if waiting || !ok {
			// The runs after one that waits wait too, to keep their order.
			waiting = true
			results = append(results, labExecResult{ExecResult: labguest.ExecResult{ExitCode: -1, Output: labNotRunOutput}, NotRun: true})
			continue
		}
		name, _ := l.mainMachine(run.Machine)
		st, err := s.labStream(l.machine, proto.TunnelOpen{Op: proto.TunnelLab, Lab: l.id, Machine: name, Who: "labs api"})
		if err != nil {
			labFail(w, http.StatusConflict, "not_ready", "the lab machine can't be reached right now: "+err.Error())
			return
		}
		res, err := labguest.Exec(st, labguest.Request{Script: run.Script, User: run.User, Timeout: secs})
		st.Close()
		if err != nil {
			res = labguest.ExecResult{ExitCode: -1, Error: err.Error()}
		}
		res.Error = "" // the API's result has no such field; an error is exit -1
		results = append(results, labExecResult{ExecResult: res})
	}
	writeJSON(w, 200, map[string]any{"results": results})
}

// labExecDefaultSecs is a run's time limit when the call gives none, as long
// as a check may take in Edorax's runtimes.
const labExecDefaultSecs = 12

// labNotRunOutput is the output of a run an exec call had no time to start.
const labNotRunOutput = "not run: this call had too little of its 25 seconds left for this run's time limit; send it again in a new call"

// labExecResult is one run's result in the Labs API: the guest's, or NotRun
// when the call had no time left to start it, for the caller to send again.
type labExecResult struct {
	labguest.ExecResult
	NotRun bool `json:"not_run,omitempty"`
}

// labRunTime is how many seconds a run with this time limit may take when its
// exec call has left to go, and whether it starts at all. The call's first
// run always starts, with at most what the call has. A later run starts only
// with its whole limit left: before, two slow checks of 12 s left the third
// check of a call less than a second, so it failed without having run, every
// time it was asked again.
func labRunTime(first bool, limit int, left time.Duration) (int, bool) {
	secs := int(left / time.Second)
	switch {
	case secs < 1:
		return 0, false
	case first:
		return min(limit, secs), true
	case limit > secs:
		return 0, false
	}
	return limit, true
}

func (s *Server) handleLabTerminal(w http.ResponseWriter, r *http.Request) {
	key, ok := s.labAuth(w, r)
	if !ok {
		return
	}
	l, ok := s.labSession(w, r, key)
	if !ok || !labRunning(w, l) {
		return
	}
	var req struct {
		Machine string `json:"machine"`
		Cols    int    `json:"cols"`
		Rows    int    `json:"rows"`
	}
	if r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	name, ok := l.mainMachine(req.Machine)
	if !ok {
		labFailField(w, 400, "invalid_request", "the session has no machine "+strconv.Quote(req.Machine), "machine")
		return
	}
	size := tunnel.Size{Cols: req.Cols, Rows: req.Rows}.Clamp()
	if req.Cols == 0 || req.Rows == 0 {
		size = tunnel.Size{Cols: 80, Rows: 24}
	}
	ticket := newSecret()
	expires := time.Now().Add(labTicketTTL)
	if _, err := s.db.Exec(`INSERT INTO lab_tickets(ticket_hash, session_id, machine, term_cols, term_rows, origins, expires_at)
VALUES (?,?,?,?,?,?,?)`, hashToken(ticket), l.id, name, size.Cols, size.Rows, key.origins, expires.UnixMilli()); err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	base := s.publicURL()
	base = "ws" + strings.TrimPrefix(base, "http") // https -> wss, http -> ws
	writeJSON(w, 200, map[string]string{"url": base + "/labs/v1/terminal?ticket=" + ticket, "expires_at": expires.UTC().Format(time.RFC3339)})
}

// labStream opens a stream to a lab session's machine. A session can be
// ready before its machine's tunnel is up (a restore takes well under a
// second), so it waits a few seconds for the tunnel before giving up.
func (s *Server) labStream(machine string, open proto.TunnelOpen) (net.Conn, error) {
	deadline := time.Now().Add(5 * time.Second)
	for s.agentTunnels().get(machine) == nil && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	return s.openStream(machine, open)
}

func (s *Server) handleLabImages(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.labAuth(w, r); ok {
		labFail(w, http.StatusNotImplemented, "not_implemented", "baking images ahead is not supported yet: a lab's first session makes its template")
	}
}

// handleLabTerminalSocket is the learner's terminal: a WebSocket, authorized
// by its single-use ticket, carried to the guest agent's pty through the
// agent's tunnel. The frames are the dashboard terminal's.
func (s *Server) handleLabTerminalSocket(w http.ResponseWriter, r *http.Request) {
	hash := hashToken(r.URL.Query().Get("ticket"))
	now := nowMS()
	var sessionID, machine, origins string
	var cols, rows int
	err := s.db.QueryRow(`UPDATE lab_tickets SET used_at = ? WHERE ticket_hash = ? AND used_at = 0 AND expires_at > ?
RETURNING session_id, machine, term_cols, term_rows, origins`, now, hash, now).Scan(&sessionID, &machine, &cols, &rows, &origins)
	if err != nil {
		if s.labLogOnce("terminal ticket") {
			labEvent(s.db, "", "", "", "terminal", "warn", "A terminal address was refused: used already, expired, or never made")
		}
		labFail(w, http.StatusForbidden, "forbidden", "this terminal address was used already, has expired, or never existed")
		return
	}
	if allowed := strings.Fields(origins); len(allowed) > 0 {
		o := strings.TrimSuffix(r.Header.Get("Origin"), "/")
		ok := false
		for _, a := range allowed {
			ok = ok || strings.EqualFold(o, a)
		}
		if !ok {
			// Name the origin refused (not the ones allowed), so the platform
			// can tell which page to add to its key's origins.
			why := "a request with no Origin header may not open the lab's terminal: open it from a page the service key lists"
			if o != "" {
				if len(o) > 200 {
					o = o[:200]
				}
				why = fmt.Sprintf("this page (origin %q) may not open the lab's terminal: the service key does not list that origin", o)
			}
			labSessionEvent(s.db, sessionID, "terminal", "warn", "Terminal refused: "+why)
			labFail(w, http.StatusForbidden, "forbidden", why)
			return
		}
	}
	l, err := scanLab(s.db.QueryRow(`SELECT `+labCols+` FROM lab_sessions WHERE id = ?`, sessionID))
	if err != nil || l.state != "ready" {
		why := "the session is not running"
		if err == nil {
			why = "the session is " + l.state
		}
		labSessionEvent(s.db, sessionID, "terminal", "warn", "Terminal refused: "+why)
		labFail(w, http.StatusGone, "gone", "the lab session is not running")
		return
	}
	st, err := s.labStream(l.machine, proto.TunnelOpen{Op: proto.TunnelLab, Lab: l.id, Machine: machine, Who: "learner"})
	if err != nil {
		labSessionEvent(s.db, l.id, "terminal", "error", "Terminal could not reach the lab machine: "+err.Error())
		labFail(w, http.StatusBadGateway, "internal", err.Error())
		return
	}
	defer st.Close()
	if err := labguest.OpenPTY(st, labguest.Request{Cols: cols, Rows: rows}); err != nil {
		labSessionEvent(s.db, l.id, "terminal", "error", "Terminal could not open a shell in the lab machine: "+err.Error())
		labFail(w, http.StatusBadGateway, "internal", err.Error())
		return
	}
	ws, err := userUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	s.labTouch(l.id)
	opened := nowMS()
	s.labTerms.Add(1)
	defer s.labTerms.Add(-1)
	s.bridgeLabTerminal(ws, st, l.id, nil)
	labSessionEvent(s.db, l.id, "terminal", "info", "Terminal closed after "+labDuration(nowMS()-opened))
}

// bridgeLabTerminal carries terminal frames between a browser and a lab's
// pty, as handleVPSTerminal does for a VPS, and records typing as activity.
// When the pty's stream ends without the shell's exit, lost (if not nil) may
// say why, and the browser gets that as the exit's reason.
func (s *Server) bridgeLabTerminal(ws *websocket.Conn, st io.ReadWriter, id string, lost func() string) {
	done := make(chan struct{})
	var once sync.Once
	end := func() { once.Do(func() { close(done) }) }
	var wmu sync.Mutex
	send := func(typ byte, payload []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		ws.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return ws.WriteMessage(websocket.BinaryMessage, append([]byte{typ}, payload...))
	}
	go func() {
		defer end()
		for {
			typ, payload, err := tunnel.ReadFrame(st)
			if err != nil {
				if lost != nil {
					if why := lost(); why != "" {
						b, _ := json.Marshal(map[string]any{"code": -1, "reason": why})
						send(proto.TermExit, b)
					}
				}
				return
			}
			if send(typ, payload) != nil || typ == proto.TermExit {
				return
			}
		}
	}()
	go func() {
		defer end()
		var touched time.Time
		for {
			t, msg, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if t != websocket.BinaryMessage || len(msg) == 0 || len(msg) > tunnel.MaxFrame {
				continue
			}
			if msg[0] != proto.TermData && msg[0] != proto.TermResize {
				continue
			}
			if tunnel.WriteFrame(st, msg[0], msg[1:]) != nil {
				return
			}
			if msg[0] == proto.TermData && time.Since(touched) > 30*time.Second {
				touched = time.Now()
				s.labTouch(id)
			}
		}
	}()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-done:
			return
		case <-s.stopping:
			b, _ := json.Marshal(map[string]any{"code": -1, "reason": "the platform is restarting: reconnect in a moment"})
			send(proto.TermExit, b)
			return
		case <-ping.C:
			wmu.Lock()
			err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second))
			wmu.Unlock()
			if err != nil {
				return
			}
		}
	}
}

// --- placement, desired state, reports, reaping

// labImageArches is the CPU types (labArchList's) lab machines can run m's
// image on, and the platforms its registry says it is built for, when that
// was read. Two kinds need no registry and run on both: a file:// image (an
// ext4 file the lab machine's owner put there, for development) and
// edorax-labvm on a vm machine, which the agent replaces with its own VM
// image (Ubuntu by default, built for both CPU types; internal/agent/labs.go,
// prepared). Any other is read at most once an hour by name (image_platforms,
// unless fresh), else at the digest its tag points to. An image whose builds
// can't be read may run on either CPU type, and isn't read again for
// labMissKeep (unless fresh): the lab
// machine checks the image's CPU before it makes the lab, and fails the
// session with a clear error when it has no build for its own. Keeping such
// an image on amd64 would refuse every lab while only Macs have room and the
// registry is slow.
func (s *Server) labImageArches(ctx context.Context, m proto.LabMachineSpec, fresh bool) ([]string, []string) {
	last := m.Image[strings.LastIndex(m.Image, "/")+1:]
	if strings.HasPrefix(m.Image, "file://") || (m.VM && strings.HasPrefix(last, "edorax-labvm")) {
		return labArchList, nil
	}
	var platforms []string
	if !fresh {
		platforms = recentPlatforms(s.db, m.Image, nowMS())
	}
	if platforms == nil {
		if at, ok := s.labMiss.Load(m.Image); ok && !fresh && nowMS()-at.(int64) < labMissKeep.Milliseconds() {
			return labArchList, nil
		}
		miss := func(what string, err error) ([]string, []string) {
			// Only the registry's own failure is kept: not running out of the
			// lab's time (another image's registry took it) or a request gone.
			if ctx.Err() == nil {
				s.labMiss.Store(m.Image, nowMS())
			}
			log.Printf("labs: could not %s %s (%v): it may run on any lab machine, which checks its CPU first", what, m.Image, err)
			return labArchList, nil
		}
		digest, err := s.digestOf(ctx, m.Image)
		if err != nil {
			return miss("pin to a digest", err)
		}
		if platforms = imagePlatforms(s.db, m.Image, digest); platforms == nil {
			info, err := s.imageInfoOf(ctx, m.Image, digest)
			if err != nil {
				return miss("read what is built for", err)
			}
			platforms = info.Platforms
		}
		// Kept, or kept again: the tag points to this build now, so the next
		// sessions of the lab ask the registry nothing for an hour.
		s.notePlatforms(m.Image, digest, platforms)
	}
	if len(platforms) == 0 {
		return labArchList, nil
	}
	return archesFor(platforms), platforms
}

// labArches is the CPU types, comma-separated, whose lab machines can run
// every machine of a lab: all of a session's machines run on one lab machine.
// When there are none, it says which field is at fault and why. Reading the
// images takes labImagesRead at most, for the whole lab. A lab is refused
// only from what its images' registries say now: what was kept may be from
// before a tag got the build it lacked.
func (s *Server) labArches(ctx context.Context, machines []proto.LabMachineSpec) (arches, field, msg string) {
	ctx, cancel := context.WithTimeout(ctx, labImagesRead)
	defer cancel()
	if arches, field, msg = s.labArchesOf(ctx, machines, false); field != "" {
		arches, field, msg = s.labArchesOf(ctx, machines, true)
	}
	return arches, field, msg
}

// labArchesOf is labArches from what was kept, or (fresh) from the registries.
func (s *Server) labArchesOf(ctx context.Context, machines []proto.LabMachineSpec, fresh bool) (arches, field, msg string) {
	common := labArchList
	var each []string
	for i, m := range machines {
		can, platforms := s.labImageArches(ctx, m, fresh)
		if len(can) == 0 {
			return "", fmt.Sprintf("machines[%d].image", i),
				"this image is built only for " + strings.Join(platforms, ", ") + ": lab machines need a linux/amd64 or linux/arm64 build"
		}
		var both []string
		for _, a := range common {
			if slices.Contains(can, a) {
				both = append(both, a)
			}
		}
		common = both
		each = append(each, m.Name+": "+strings.Join(can, " and "))
	}
	if len(common) == 0 {
		return "", "machines", "the machines' images share no CPU type (" + strings.Join(each, "; ") +
			"): a session's machines run on one lab machine, so their images all need a build for amd64, or all for arm64"
	}
	return strings.Join(common, ","), "", ""
}

// labCPUs names a session's CPU types (arches, comma-separated) in messages:
// the types its lab machine may have, not a claim about the images' builds
// (an image whose builds can't be read may run on either).
func labCPUs(arches string) string { return strings.ReplaceAll(arches, ",", " or ") }

// labNeeds is what a session needs of its machine beyond room: a sandbox's
// trust, and the internet, pausing, adding its API keys or sending its
// internet through a gateway when it asks for them.
type labNeeds struct {
	sandbox, internet, pause, secrets, egress bool
	// dockerfile: a sandbox from a person's template, or its build (decision
	// 0065), needs a machine that makes templates from a Dockerfile; prefer
	// are machines that have it already (comma-separated), tried first.
	dockerfile bool
	prefer     string
	// volumes: a sandbox with volumes (decision 0066) needs a machine that
	// gives them; machine, when set, is the one machine that keeps them.
	volumes bool
	machine string
	// copies: a sandbox that starts again elsewhere when its machine dies,
	// or one with a volume to make from its copies, needs a machine that
	// does both (decision 0067).
	copies bool
	// downloads: a lab session's downloads (comma-separated
	// proto.LabDownloadKey, labprefetch.go). Machines that hold them are
	// tried first: the session's first start there needs no network.
	downloads string
	// cluster: a lab session whose setup starts a Kubernetes control plane
	// (labRunsCluster) goes to a machine that isn't a Mac first, even one
	// without its downloads.
	cluster bool
}

// labClusterRE finds the start of a Kubernetes control plane in a lab
// machine's build, setup or boot: Edorax's Kubernetes labs run kwokctl; k3s,
// kind, kubeadm and minikube start one too.
var labClusterRE = regexp.MustCompile(`\bkwokctl\b|\bk3s\b|\bkind\s+create\s+cluster\b|\bkubeadm\s+init\b|\bminikube\s+start\b`)

// labRunsCluster: one of a lab's machines starts a Kubernetes control plane.
// On a Mac such a lab's setup takes minutes, or fails: its lab machine runs
// in a VM inside the Mac's VM (Apple's nested virtualization), where each
// page of guest memory touched for the first time costs about 75 to 300 us
// instead of under 1 us, and a control plane (etcd, the API server, the
// controller manager, the scheduler, kwok) touches hundreds of MB as it
// starts. Measured on 2027-01-01 on an M5 Mac: one Kubernetes lab's setup
// took 455 s and failed in its lab machine, and 7 s in a container with one
// CPU and the same memory on the same Mac. The same labs start in 40 to 130 s
// on an x86 server under PVM.
func labRunsCluster(machines []proto.LabMachineSpec) bool {
	for _, m := range machines {
		if labClusterRE.MatchString(m.Build) || labClusterRE.MatchString(m.Setup) || labClusterRE.MatchString(m.Boot) {
			return true
		}
	}
	return false
}

// labMachineWithRoom is an online lab machine with memory for mem MB more
// that may run org's sessions, of a CPU type in arches (comma-separated; an
// agent too old to say is amd64): one of the organization's own servers
// (first: nobody pays there), or a community machine whose owner shares it
// with labs (org "" gets community machines only). Another organization's
// never. Then the one with the most room, after the preferences below.
// An agent sandbox (sandboxes.go) goes only to a machine whose guest agent
// answers the sandbox ops and that the platform's admin trusts with them;
// one with the internet only to a machine that can give it and whose owner
// allows it (decision 0049); one that pauses when its time runs out only to
// a machine that can pause it (decision 0061); one with API keys only to a
// machine whose filter can add them (decision 0063); one with a fixed
// outgoing address only to a machine whose filter sends it through a
// gateway (decision 0064); one with volumes only to a machine that gives
// them, and the one that keeps them once they are kept (decision 0066); one
// that starts again elsewhere, or whose volume is made from its copies,
// only to a machine that can (decision 0067).
//
// A lab session goes only to a machine that has downloaded the labs, when its
// agent downloads them ahead (labprefetch.go), and first to one that holds
// downloads, the session's (comma-separated proto.LabDownloadKey): the
// session's first start there needs no network. Then first to one whose
// /dev/kvm is the CPU's own: under PVM's (proto.LabsVMPVM) lab machines
// start and run slower. Then first to a machine that isn't a Mac: a Mac's lab
// machines run in a VM inside its VM, and are slower.
//
// A session that starts a Kubernetes control plane (needs.cluster) goes to a
// machine that isn't a Mac before one that holds its downloads: on a Mac its
// setup takes minutes or fails (labRunsCluster), while a first start
// elsewhere only downloads. A Mac still takes it when no other machine has
// room.
func (s *Server) labMachineWithRoom(mem int, org, arches string, needs labNeeds) (string, bool) {
	only := " AND (NOT m.labs_prefetch OR m.labs_ready)"
	args := []any{proto.RoleLabs, org}
	if needs.sandbox {
		only = " AND m.sandboxes AND m.sandbox_trusted"
		if needs.internet {
			only += " AND m.sandbox_internet"
		}
		if needs.pause {
			only += " AND m.sandbox_pause"
		}
		if needs.secrets {
			only += " AND m.sandbox_internet AND m.sandbox_secrets"
		}
		if needs.egress {
			only += " AND m.sandbox_internet AND m.sandbox_egress"
		}
		if needs.dockerfile {
			only += " AND m.sandbox_dockerfile"
		}
		if needs.volumes {
			only += " AND m.sandbox_volumes"
		}
		if needs.copies {
			only += " AND m.sandbox_volumes AND m.sandbox_copies"
		}
		if needs.machine != "" {
			only += " AND m.id = ?"
			args = append(args, needs.machine)
		}
	}
	notMac := ""
	if needs.cluster {
		notMac = "m.os = 'mac', "
	}
	rows, err := s.db.Query(`SELECT m.id FROM machines m
WHERE m.role = ? AND m.labs AND m.status = 'online' AND m.synced_at > 0 AND (m.org_id IS NULL OR m.org_id = ?)`+only+`
  AND COALESCE(NULLIF(m.arch, ''), 'amd64') = ANY(string_to_array(?, ','))
  AND m.mem_mb - COALESCE((SELECT SUM(l.mem_mb) FROM lab_sessions l
    WHERE l.machine_id = m.id AND l.state IN ('starting','ready') AND l.power = 'on'), 0) >= ?
ORDER BY m.org_id IS NULL, NOT (m.id = ANY(string_to_array(?, ','))), `+notMac+`NOT (string_to_array(m.labs_have, ',') @> string_to_array(?, ',')), m.labs_vm = 'pvm', m.os = 'mac',
  m.mem_mb - COALESCE((SELECT SUM(l.mem_mb) FROM lab_sessions l
    WHERE l.machine_id = m.id AND l.state IN ('starting','ready') AND l.power = 'on'), 0) DESC
LIMIT 20`, append(args, arches, mem, needs.prefer, needs.downloads)...)
	if err != nil {
		return "", false
	}
	defer rows.Close()
	// A machine whose agent's tunnel is down runs the session, but the
	// learner's terminal and the lab's checks can't reach it (they go through
	// the tunnel). So the first machine with its tunnel up wins; one without
	// is taken only when none with room has it, as before (2026-12-28: an
	// online machine's tunnel was down for hours).
	var first string
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			continue
		}
		if s.agentTunnels().Connected(id) {
			return id, true
		}
		if first == "" {
			first = id
		}
	}
	return first, first != ""
}

// placeLabs gives each starting session without a machine a lab machine of a
// CPU type its images run on (labMachineWithRoom), and fails those nobody
// had room for in time.
func (s *Server) placeLabs() {
	rows, err := s.db.Query(`SELECT id, COALESCE(org_id, ''), mem_mb, arches, GREATEST(created_at, restarted_at), restarted_at > 0, kind, internet != '',
  on_timeout = 'pause', secrets != '', egress_token != '',
  template_id != '', COALESCE((SELECT t.machines FROM sandbox_templates t WHERE t.id = lab_sessions.template_id), ''), volumes != '',
  COALESCE((SELECT MIN(v.machine_id) FROM sandbox_volumes v WHERE v.session_id = lab_sessions.id AND v.machine_id <> ''), ''),
  on_machine_loss = 'restart' OR EXISTS(SELECT 1 FROM sandbox_volumes v WHERE v.session_id = lab_sessions.id AND v.restore AND v.formatted), downloads,
  CASE WHEN kind = 'lab' THEN spec ELSE '' END FROM lab_sessions
WHERE state = 'starting' AND machine_id = '' AND power = 'on' ORDER BY created_at`)
	if err != nil {
		log.Printf("labs: %v", err)
		return
	}
	type waiting struct {
		id, org, arches, kind, prefer, keeper, downloads   string // keeper: the machine that keeps its volumes
		mem                                                int
		created                                            int64 // or when it last started again (decision 0067)
		restarted                                          bool
		internet, pause, keys, egress, dockerfile, volumes bool
		copies                                             bool // it restarts, or a volume is made from its copies (decision 0067)
		cluster                                            bool // a lab that starts a Kubernetes control plane (labRunsCluster)
	}
	var ws []waiting
	for rows.Next() {
		var w waiting
		var spec string
		rows.Scan(&w.id, &w.org, &w.mem, &w.arches, &w.created, &w.restarted, &w.kind, &w.internet, &w.pause, &w.keys, &w.egress, &w.dockerfile, &w.prefer,
			&w.volumes, &w.keeper, &w.copies, &w.downloads, &spec)
		if spec != "" {
			var machines []proto.LabMachineSpec
			if json.Unmarshal([]byte(spec), &machines) == nil {
				w.cluster = labRunsCluster(machines)
			}
		}
		ws = append(ws, w)
	}
	rows.Close()
	for _, w := range ws {
		// Its volumes' machine can't run it, and they can move: they do,
		// and are made from their copies where it goes (decision 0067).
		if w.kind == "sandbox" && w.keeper != "" {
			if moved, restore := s.moveSessionVolumes(w.id); moved {
				w.keeper, w.copies = "", w.copies || restore
			}
		}
		// A template's build (decision 0065) goes where its sandboxes would.
		machine, ok := s.labMachineWithRoom(w.mem, w.org, w.arches, labNeeds{sandbox: w.kind == "sandbox" || w.kind == "build", internet: w.internet, pause: w.pause,
			secrets: w.keys, egress: w.egress, dockerfile: w.dockerfile, prefer: w.prefer, volumes: w.volumes, machine: w.keeper, copies: w.kind == "sandbox" && w.copies,
			downloads: w.downloads, cluster: w.cluster})
		if !ok {
			// One that started again waits for its volumes to move as well.
			wait := labPlaceWait
			if w.restarted && w.keeper != "" {
				wait += sandboxVolumeMoveAfter
			}
			if nowMS()-w.created > wait.Milliseconds() {
				why := "no lab machine that may run its images (" + labCPUs(w.arches) + ") had room for it"
				switch {
				case w.kind == "sandbox" && w.keeper != "":
					why = "the machine that keeps its volumes had no room for it (or went offline)"
				case w.kind == "sandbox" && w.copies:
					why = "no machine that can start sandboxes again elsewhere and make volumes from their copies (" + labCPUs(w.arches) + ") had room for it"
				case w.kind == "sandbox" && w.volumes:
					why = "no machine that gives sandboxes volumes (" + labCPUs(w.arches) + ") had room for it"
				case w.kind == "build":
					why = "no machine that builds templates from a Dockerfile (" + labCPUs(w.arches) + ") had room for it"
				case w.kind == "sandbox" && w.dockerfile:
					why = "no machine that makes templates from a Dockerfile (" + labCPUs(w.arches) + ") had room for it"
				case w.kind == "sandbox" && w.keys:
					why = "no machine that can add sandboxes' API keys (" + labCPUs(w.arches) + ") had room for it"
				case w.kind == "sandbox" && w.egress:
					why = "no machine that sends sandboxes' internet through a gateway (" + labCPUs(w.arches) + ") had room for it"
				case w.kind == "sandbox" && w.internet:
					why = "no machine that gives sandboxes the internet (" + labCPUs(w.arches) + ") had room for it"
				case w.kind == "sandbox":
					why = "no machine that runs sandboxes (" + labCPUs(w.arches) + ") had room for it"
				}
				if res, err := s.db.Exec(`UPDATE lab_sessions SET state = 'failed', error = ?, ended_at = ? WHERE id = ? AND machine_id = ''`, why, nowMS(), w.id); err == nil {
					if n, _ := res.RowsAffected(); n == 1 {
						labSessionEvent(s.db, w.id, "session", "error", "Failed: "+why)
					}
				}
			}
			continue
		}
		tx, err := s.db.Begin()
		if err != nil {
			continue
		}
		res, err := tx.Exec(`UPDATE lab_sessions SET machine_id = ?, progress = '{"step":"place","percent":2}' WHERE id = ? AND machine_id = ''`, machine, w.id)
		// Its volumes are kept where it runs (decision 0066).
		if n, _ := res.RowsAffected(); err == nil && n == 1 && (!w.volumes || placeSandboxVolumes(tx, w.id, machine)) && bumpVersion(tx, machine) == nil {
			labSessionEvent(tx, w.id, "session", "info", "Placed on a lab machine")
			if tx.Commit() == nil {
				s.waits.wake(machine)
				continue
			}
		}
		tx.Rollback()
	}
	s.reapLabs()
}

// reapLabs ends expired sessions, stops idle ones, ends sessions stopped for
// a day, and fails those whose machine went offline.
func (s *Server) reapLabs() {
	now := nowMS()
	var touched []string
	type line struct{ id, level, what string }
	var lines []line
	// collect runs an update that returns each session it changed and its
	// machine: the machines to tell, and a line of the labs log for each.
	collect := func(level, what, q string, args ...any) {
		rows, err := s.db.Query(q, args...)
		if err != nil {
			log.Printf("labs: %v", err)
			return
		}
		for rows.Next() {
			var id, m string
			rows.Scan(&id, &m)
			if m != "" {
				touched = append(touched, m)
			}
			lines = append(lines, line{id, level, what})
		}
		rows.Close()
	}
	// A sandbox that is still starting at its expiry never got its template
	// made in time (sandboxStartAllowance): it failed. A ready one ran out its
	// time: it expired, as a lab does.
	tooLong := fmt.Sprintf("it did not start within %d minutes: its template took too long to make", int(sandboxStartAllowance/time.Minute))
	collect("error", "Failed: "+tooLong, `UPDATE lab_sessions SET state = 'failed', ended_at = ?, error = ?
WHERE kind = 'sandbox' AND state = 'starting' AND expires_at < ? RETURNING id, machine_id`, now, tooLong, now)
	// A template's build that ran past sandboxTemplateBuildMax failed (decision 0065).
	buildTooLong := fmt.Sprintf("its build took longer than %d minutes", int(sandboxTemplateBuildMax/time.Minute))
	collect("error", "Failed: "+buildTooLong, `UPDATE lab_sessions SET state = 'failed', ended_at = ?, error = ?
WHERE kind = 'build' AND state = 'starting' AND expires_at < ? RETURNING id, machine_id`, now, buildTooLong, now)
	// A running sandbox that asked to pause when its time runs out pauses,
	// if its machine can pause it; a paused one kept past sandboxPausedKeep
	// ends (sandboxpause.go, decision 0061).
	collect("info", "Paused: its time limit ran out", `UPDATE lab_sessions l SET state = 'stopped', power = 'off', stopping = true,
  paused_at = ?, paused_mb = 0, last_active_at = ?, expires_at = ?
FROM machines m WHERE m.id = l.machine_id AND l.kind = 'sandbox' AND l.state = 'ready' AND l.on_timeout = 'pause'
  AND m.sandbox_pause AND l.expires_at < ? RETURNING l.id, l.machine_id`, now, now, now+sandboxPausedKeep.Milliseconds(), now)
	collect("info", "Ended: "+pausedTooLongNote, `UPDATE lab_sessions SET state = 'expired', ended_at = ?, error = ?
WHERE kind = 'sandbox' AND state = 'stopped' AND expires_at < ? RETURNING id, machine_id`, now, pausedTooLongNote, now)
	collect("info", "Ended: its time limit ran out", `UPDATE lab_sessions SET state = 'expired', ended_at = ?
WHERE state IN ('starting','ready','stopped') AND expires_at < ? RETURNING id, machine_id`, now, now)
	collect("info", "Stopped: the learner was idle", `UPDATE lab_sessions SET state = 'stopped', power = 'off', stopping = true
WHERE state = 'ready' AND kind = 'lab' AND last_active_at + idle_seconds * 1000 < ? RETURNING id, machine_id`, now)
	collect("info", "Ended: stopped for a day", `UPDATE lab_sessions SET state = 'ended', ended_at = ?
WHERE state = 'stopped' AND kind = 'lab' AND last_active_at < ? RETURNING id, machine_id`, now, now-labStoppedKeep.Milliseconds())
	// A sandbox that asks to start again elsewhere when its machine goes
	// offline does, a few times at most (decision 0067): its machine has
	// stopped it by now (proto.SandboxRestartFence). A paused one waits for
	// its machine, which keeps its memory.
	collect("warn", "Starting again on another machine: its machine went offline", `UPDATE lab_sessions l SET `+sandboxRestartSet+`
FROM machines m WHERE m.id = l.machine_id AND`+sandboxRestartWhich+` AND m.status <> 'online' AND m.last_seen < ? RETURNING l.id, m.id`,
		append(sandboxRestartArgs(now), sandboxMaxRestarts, now-labOfflineGrace.Milliseconds())...)
	collect("error", "Failed: its lab machine went offline", `UPDATE lab_sessions l SET state = 'failed', error = 'its lab machine went offline'
FROM machines m WHERE m.id = l.machine_id AND l.state IN ('starting','ready') AND m.status <> 'online'
  AND m.last_seen < ? RETURNING l.id, l.machine_id`, now-labOfflineGrace.Milliseconds())
	for _, ln := range lines {
		labSessionEvent(s.db, ln.id, "session", ln.level, ln.what)
	}
	if err := syncLabLeases(s.db, now, ""); err != nil {
		log.Printf("labs: leases: %v", err)
	}
	s.db.Exec(`DELETE FROM lab_tickets WHERE expires_at < ?`, now-time.Hour.Milliseconds())
	s.db.Exec(`DELETE FROM sandbox_tickets WHERE expires_at < ?`, now-time.Hour.Milliseconds()) // sandboxterminal.go
	// An ended sandbox's previews (sandboxpreview.go): its links stopped
	// working when it ended; their names go too.
	s.db.Exec(`DELETE FROM sandbox_previews WHERE NOT EXISTS (SELECT 1 FROM lab_sessions l
  WHERE l.id = sandbox_previews.session_id AND l.state IN ('starting','ready','stopped'))`)
	s.db.Exec(`DELETE FROM lab_idempotency WHERE created_at < ?`, now-labIdemKeep.Milliseconds())
	s.db.Exec(`DELETE FROM lab_events WHERE at < ?`, now-labEventsKeep.Milliseconds())
	seen := map[string]bool{}
	for _, m := range touched {
		if seen[m] {
			continue
		}
		seen[m] = true
		if tx, err := s.db.Begin(); err == nil {
			if bumpVersion(tx, m) == nil && tx.Commit() == nil {
				s.waits.wake(m)
				continue
			}
			tx.Rollback()
		}
	}
}

// --- sharing a machine with labs, and paying for it

// followLabsShare keeps a machine's role in step with its owner's choice to
// run lab sessions (the desktop app's Edorax labs, meshly labs on|off), which
// its agent reports on every sync. A machine that shares runs lab sessions and
// nothing else, so the apps it ran move elsewhere at once, as a new builder's
// do; one that stops sharing ends the lab sessions it kept, since their disks
// are on it. A builder stays a builder.
func followLabsShare(tx *sql.Tx, machineID string, share bool, now int64) (bool, error) {
	var role, org string
	if err := tx.QueryRow(`SELECT role, COALESCE(org_id, '') FROM machines WHERE id = ?`, machineID).Scan(&role, &org); err != nil {
		return false, err
	}
	want := role
	switch {
	case role == "" && share:
		want = proto.RoleLabs
	case role == proto.RoleLabs && !share:
		want = ""
	}
	if want == role {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE machines SET role = ? WHERE id = ?`, want, machineID); err != nil {
		return false, err
	}
	if want == proto.RoleLabs {
		log.Printf("labs: %s's owner shares it with labs: its apps move elsewhere", machineID)
		labEvent(tx, org, "", machineID, "machine", "info", "Its owner started sharing it with labs")
		return true, markLost(tx, machineID, proto.StateEvicted, now)
	}
	log.Printf("labs: %s's owner stopped sharing it with labs: its sessions end", machineID)
	labEvent(tx, org, "", machineID, "machine", "warn", "Its owner stopped sharing it with labs: its sessions end")
	return true, endMachineLabs(tx, machineID, "its machine's owner stopped sharing it with labs", now, false)
}

// endMachineLabs fails every live session a machine keeps (its owner stopped
// sharing it, paused, or the agent is stopping: sessions don't survive that),
// so the learner can start the lab again on another machine. With
// keepPaused, paused sandboxes stay (decision 0061): their memory and disk
// are saved in a folder the agent keeps, and they resume when it is back.
// Sandboxes that ask to start again elsewhere do (decision 0067).
func endMachineLabs(tx *sql.Tx, machineID, why string, now int64, keepPaused bool) error {
	restarted, err := restartLeavingSandboxes(tx, machineID, now)
	if err != nil {
		return err
	}
	for _, id := range restarted {
		labSessionEvent(tx, id, "session", "warn", "Starting again on another machine: "+why)
	}
	rows, err := tx.Query(`UPDATE lab_sessions SET state = 'failed', error = ?, ended_at = ?
WHERE machine_id = ? AND state IN ('starting','ready','stopped') AND NOT (? AND kind = 'sandbox' AND state = 'stopped') RETURNING id`,
		why, now, machineID, keepPaused)
	if err != nil {
		return err
	}
	var failed []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		failed = append(failed, id)
	}
	rows.Close()
	for _, id := range failed {
		labSessionEvent(tx, id, "session", "error", "Failed: "+why)
	}
	return syncLabLeases(tx, now, machineID)
}

type labRunner interface {
	Exec(string, ...any) (sql.Result, error)
	Query(string, ...any) (*sql.Rows, error)
}

// syncLabLeases bills lab sessions as app copies are billed (leases.go): a
// session holds a lease, role "lab", while it is ready and switched on, from
// the moment its agent reports it ready, so the minutes its template takes to
// make are free. The meter bills the lease per minute at the app rate for
// the memory the session holds (a unit per 256 MB), or, for a sandbox, for
// its memory or its CPUs, whichever is more (a unit per 256 MB or quarter
// core, as an app; decision 0052): the owner of the machine
// earns, and the key's payer pays, if it has one. On an organization's own
// server the lease carries the organization, and nobody pays, as for apps.
// It runs after every change of a session's state and on every meter round;
// machine "" covers every machine.
func syncLabLeases(q labRunner, now int64, machine string) error {
	cond, args := "", []any{now}
	if machine != "" {
		cond, args = " AND l.machine_id = ?", append(args, machine)
	}
	if _, err := q.Exec(`UPDATE leases l SET end_at = ? FROM lab_sessions s
WHERE s.id = l.instance_id AND l.role = 'lab' AND l.end_at = 0
  AND NOT (s.state = 'ready' AND s.power = 'on' AND s.machine_id = l.machine_id)`+cond, args...); err != nil {
		return err
	}
	cond, args = "", nil
	if machine != "" {
		cond, args = " AND s.machine_id = ?", []any{machine}
	}
	rows, err := q.Query(`SELECT s.id, s.machine_id, s.payer_id, m.owner_id, COALESCE(m.org_id, ''), s.mem_mb, s.cpu_milli
FROM lab_sessions s JOIN machines m ON m.id = s.machine_id
WHERE s.state = 'ready' AND s.power = 'on'`+cond+`
  AND NOT EXISTS (SELECT 1 FROM leases l WHERE l.instance_id = s.id AND l.end_at = 0)`, args...)
	if err != nil {
		return err
	}
	type open struct {
		id, machine, payer, owner, org string
		mem, cpu                       int
	}
	var opens []open
	for rows.Next() {
		var o open
		rows.Scan(&o.id, &o.machine, &o.payer, &o.owner, &o.org, &o.mem, &o.cpu)
		opens = append(opens, o)
	}
	rows.Close()
	for _, o := range opens {
		units := max(1, (o.mem+unitMem-1)/unitMem, (o.cpu+unitCPU-1)/unitCPU) // cpu is 0 for a lab's session
		// leases_lab_open: a second open lease for a session (two rounds at
		// once) is not made.
		if _, err := q.Exec(`INSERT INTO leases(id, instance_id, workload_id, machine_id, consumer_id, provider_id, org_id, units, role, start_at, billed_until)
VALUES (?,?,?,?,?,?,?,?,'lab',?,?) ON CONFLICT DO NOTHING`, newID("l"), o.id, o.id, o.machine, o.payer, o.owner, nullStr(o.org), units, now, now); err != nil {
			return err
		}
	}
	return nil
}

// desiredLabs is the lab sessions a machine keeps.
func (s *Server) desiredLabs(machineID string) ([]proto.LabSpec, error) {
	rows, err := s.db.Query(`SELECT `+labCols+` FROM lab_sessions
WHERE machine_id = ? AND state IN ('starting','ready','stopped') ORDER BY created_at`, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.LabSpec
	for rows.Next() {
		l, err := scanLab(rows)
		if err != nil {
			return nil, err
		}
		power := proto.VPSOn
		if l.power == "off" {
			power = proto.VPSOff
		}
		spec := proto.LabSpec{ID: l.id, Generation: l.generation, Power: power, Machines: l.machines(), Sandbox: l.kind == "sandbox",
			Paused: l.kind == "sandbox" && l.pausedAt > 0, TemplateOnly: l.kind == "build", Restart: l.kind == "sandbox" && l.onLoss == "restart"}
		allow := l.internetAllow()
		if spec.Sandbox {
			// Its API keys (decision 0063), whose websites it may reach too.
			if spec.Secrets = s.specSecrets(l.id, l.secretNames()); len(spec.Secrets) > 0 {
				allow = withSecretHosts(allow, spec.Secrets)
			}
		}
		if spec.Sandbox && len(allow) > 0 {
			spec.Internet = &proto.LabInternet{Allow: allow}
		}
		if spec.Sandbox && l.egress != "" {
			spec.Egress = s.specEgress(l.id, l.egress) // decision 0064
		}
		if spec.Sandbox {
			spec.Volumes = s.specVolumes(l) // decision 0066
		}
		out = append(out, spec)
	}
	return out, rows.Err()
}

// applyLabs records what an agent says about its lab sessions, inside the
// sync's transaction. A report about an older generation (before a reset) or
// a session the API has finished with changes nothing.
func applyLabs(tx *sql.Tx, machineID string, reps []proto.LabReport) {
	for _, rep := range reps {
		var state, power, kind string
		var gen, since int64 // since: when it was asked for, started again or reset
		var stopping, restarts bool
		var pausedMB int
		if tx.QueryRow(`SELECT state, power, generation, kind, last_active_at, stopping, paused_mb, on_machine_loss = 'restart' FROM lab_sessions WHERE id = ? AND machine_id = ?`, rep.ID, machineID).
			Scan(&state, &power, &gen, &kind, &since, &stopping, &pausedMB, &restarts) != nil || gen != rep.Generation || !labLive(state) {
			continue
		}
		// What a sandbox's filter turned away lately (decision 0049), for the
		// API: written only when it changed. None is written too: the agent
		// forgets a name once the sandbox's list allows it.
		if kind == "sandbox" {
			blocked := ""
			if len(rep.Blocked) > 0 {
				b, _ := json.Marshal(rep.Blocked[max(0, len(rep.Blocked)-20):])
				blocked = string(b)
			}
			tx.Exec(`UPDATE lab_sessions SET net_blocked = ? WHERE id = ? AND net_blocked <> ?`, blocked, rep.ID, blocked)
		}
		// A template's build (decision 0065, sandboxtemplates.go): ready, it
		// ends; failed, it fails as any session does, below.
		if kind == "build" && applyTemplateBuild(tx, machineID, rep) {
			continue
		}
		switch rep.State {
		case proto.LabPreparing:
			p, _ := json.Marshal(labProgress{Step: rep.Step, Percent: rep.Percent, Detail: rep.Detail})
			switch {
			case state == "starting":
				tx.Exec(`UPDATE lab_sessions SET progress = ? WHERE id = ?`, string(p), rep.ID)
			case state == "ready" && kind == "sandbox" && restarts:
				// One that starts again elsewhere, stopped by its machine
				// while that lost the control plane (proto.SandboxRestartFence)
				// and started there again now it is back (decision 0067):
				// it is starting again, as after a move.
				now := nowMS()
				tx.Exec(`UPDATE lab_sessions l SET state = 'starting', progress = ?, restarts = l.restarts + 1, restarted_at = ?,
  expires_at = CAST(? AS BIGINT) + CASE WHEN l.template_id <> '' THEN CAST(? AS BIGINT) ELSE CAST(? AS BIGINT) END WHERE l.id = ?`,
					string(p), now, now, sandboxTemplateBuildMax.Milliseconds(), sandboxStartAllowance.Milliseconds(), rep.ID)
				labSessionEvent(tx, rep.ID, "session", "warn", "Starting again: its machine lost the control plane for a while, and stopped it")
			}
		case proto.LabReady:
			if state == "starting" && power == "on" {
				// A sandbox's time starts when it is ready: the minutes its
				// template took to make are not its own.
				now := nowMS()
				tx.Exec(`UPDATE lab_sessions SET state = 'ready', progress = '', last_active_at = ?, paused_mb = 0,
  expires_at = CASE WHEN kind = 'sandbox' THEN CAST(? AS BIGINT) + timeout_seconds * 1000 ELSE expires_at END WHERE id = ?`, now, now, rep.ID)
				if kind == "sandbox" {
					noteTemplateMachine(tx, machineID, rep.ID) // it has the sandbox's template now (decision 0065)
					formatSandboxVolumes(tx, rep.ID)           // its volumes hold what it writes (decision 0066)
				}
				switch rep.Woke { // a paused sandbox, resumed (decision 0061)
				case "memory":
					labSessionEvent(tx, rep.ID, "session", "info", "Resumed after "+labDuration(now-since)+": it carried on from its saved memory")
				case "disk":
					labSessionEvent(tx, rep.ID, "session", "warn", "Resumed after "+labDuration(now-since)+" from its disk: its saved memory could not be used, so the programs it ran had stopped; its files are kept")
				default:
					labSessionEvent(tx, rep.ID, "session", "info", "Ready after "+labDuration(now-since))
				}
			}
		case proto.LabStopped:
			if power == "off" && (state != "stopped" || stopping || pausedMB != rep.PausedMB) {
				tx.Exec(`UPDATE lab_sessions SET state = 'stopped', stopping = false, paused_mb = ? WHERE id = ?`, rep.PausedMB, rep.ID)
				if kind == "sandbox" && stopping {
					labSessionEvent(tx, rep.ID, "session", "info", fmt.Sprintf("Paused: its machine saved its memory (%d MB) and its disk", rep.PausedMB))
				}
			}
		case proto.LabFailed:
			tx.Exec(`UPDATE lab_sessions SET state = 'failed', error = ?, ended_at = ? WHERE id = ?`, rep.Error, nowMS(), rep.ID)
			labSessionEvent(tx, rep.ID, "session", "error", "Failed on its machine: "+rep.Error)
		}
	}
}
