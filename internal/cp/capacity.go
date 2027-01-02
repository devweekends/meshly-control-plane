package cp

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

// Capacity: the CPU and memory providers share.
//
// A provider first promises capacity (how much CPU and memory a machine will
// share). The promise gets a one-time join key; the machine that joins with it
// (desktop app or CLI) fulfils the promise. Each promise then moves through
//
//	promised     no machine has joined yet
//	provisioned  joined, but not taking work: first sync pending, paused, or unhealthy
//	usable       online, no app running on it
//	used         online, running apps (credits are being earned)
//	offline      the machine went quiet, left or was removed
//
// People see CPU and memory. Internally a unit (a quarter of a core and
// 256 MB) is what billing counts: an app pays for the units its size covers,
// whichever of CPU and memory needs more (see createWorkload).

const (
	unitCPU = 250 // millicores
	unitMem = 256 // MB
)

// appSizes are the sizes a consumer picks from, in units: half a core and
// 512 MB, 1 core and 1 GB, 2 cores and 2 GB, as the landing page says. "custom"
// takes any CPU and memory within the bounds below.
var appSizes = map[string]int{"small": 2, "medium": 4, "large": 8}

const (
	customMinCPU, customMaxCPU = 100, 16_000 // millicores
	customMinMem, customMaxMem = 128, 65_536 // MB
)

// renameSizes gives every app, job and VPS the name of the size it has. They
// keep the CPU, memory and price they were created with when appSizes changes:
// what matches no size any more is "custom". Without this, a job saved again
// under its old name would get that name's new size and price.
func renameSizes(db *sql.DB) error {
	match, names := "", ""
	for name, u := range appSizes {
		match += fmt.Sprintf(" WHEN cpu_milli = %d AND mem_mb = %d THEN '%s'", u*unitCPU, u*unitMem, name)
		names += fmt.Sprintf(", '%s'", name)
	}
	is := "CASE" + match + " ELSE 'custom' END"
	for _, table := range []string{"workloads", "jobs", "vps"} {
		if _, err := db.Exec(`UPDATE ` + table + ` SET size = ` + is + ` WHERE size IN (` + names[2:] + `) AND size <> ` + is); err != nil {
			return fmt.Errorf("the sizes in %s: %w", table, err)
		}
	}
	return nil
}

func unitsOf(cpu, mem int) int { return max(0, min(cpu/unitCPU, mem/unitMem)) }

// Capacity statuses.
const (
	capPromised    = "promised"
	capProvisioned = "provisioned"
	capUsable      = "usable"
	capUsed        = "used"
	capOffline     = "offline"
)

type capacityView struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Status       string  `json:"status"`
	Detail       string  `json:"detail,omitempty"`
	Provider     string  `json:"provider"` // email; in an organization, whose key the server joined with
	ProviderName string  `json:"provider_name"`
	OrgID        string  `json:"org_id,omitempty"`
	OrgName      string  `json:"org_name,omitempty"`
	PromisedCPU  int     `json:"promised_cpu_milli"`
	PromisedMem  int     `json:"promised_mem_mb"`
	Created      int64   `json:"created"`
	MachineID    string  `json:"machine_id,omitempty"`
	MachineName  string  `json:"machine_name,omitempty"`
	Role         string  `json:"role,omitempty"` // "builder": builds apps' images, runs no apps; "labs": runs lab sessions only
	Labs         int     `json:"labs,omitempty"` // lab sessions switched on here (role "labs")
	OS           string  `json:"os,omitempty"`
	OfferCPU     int     `json:"offer_cpu_milli"`
	OfferMem     int     `json:"offer_mem_mb"`
	HWCPU        int     `json:"hw_cpu_milli,omitempty"`
	HWMem        int     `json:"hw_mem_mb,omitempty"`
	AllocMem     int     `json:"alloc_mem_mb"` // shared: the machine's offer, or the promise before it joins
	FreeCPU      int     `json:"free_cpu_milli"`
	FreeMem      int     `json:"free_mem_mb"` // of AllocMem, what an app can still get; 0 unless taking work
	Apps         int     `json:"apps"`
	LastSeen     int64   `json:"last_seen,omitempty"`
	PoolMS       int64   `json:"pool_ms"`
	BusyPct      float64 `json:"busy_pct"` // the whole machine's CPU, owner included
	RuntimeError string  `json:"runtime_error,omitempty"`
	Earned       float64 `json:"earned"` // credits its leases earned
	// Sandboxes: its guest agent can run agent sandboxes (decision 0046);
	// SandboxTrusted: the admin trusts it with them; SandboxCount: how many
	// run there now (they count in Labs too).
	Sandboxes      bool `json:"sandboxes,omitempty"`
	SandboxTrusted bool `json:"sandbox_trusted,omitempty"`
	SandboxCount   int  `json:"sandbox_count,omitempty"`
	// AgentVersion: the release its agent runs, "" before v0.1.0. UpdateTo:
	// the release on this server's downloads, when the agent is older
	// (versions.go), so its owner knows to download the app again.
	AgentVersion string `json:"agent_version,omitempty"`
	UpdateTo     string `json:"update_to,omitempty"`
}

// runtimeProblem says what is wrong with a machine whose container runtime
// fails. Agents already start their report with the same words (reconciler.go),
// which this used to add a second time; trailing colons from podman's own
// messages go too.
func runtimeProblem(report string) string {
	if d := runtimeDetail(report); d != "" {
		return runtimeLead + ": " + d
	}
	return runtimeLead
}

const runtimeLead = "the container runtime is not working"

// runtimeDetail is the report without those words: what podman said.
func runtimeDetail(report string) string {
	report = strings.TrimPrefix(strings.TrimSpace(report), runtimeLead+":")
	return strings.TrimSpace(strings.TrimRight(strings.TrimSpace(report), ":"))
}

// capacityStatus works out a promise's status from its machine.
func capacityStatus(machineID string, m *machineRow) (string, string) {
	switch {
	case machineID == "":
		return capPromised, "waiting for a machine to join with the key"
	case m == nil:
		return capOffline, "its machine was removed"
	case m.Status == "offline":
		return capOffline, "no sync from the machine"
	case m.Status == "unhealthy":
		return capProvisioned, runtimeProblem(m.RuntimeError)
	case m.syncedAt == 0:
		return capProvisioned, "joined; waiting for its first sync"
	case m.usedUnits > 0:
		return capUsed, ""
	}
	return capUsable, ""
}

// capacities lists promises with their machines, in the scope; mine limits
// them to one provider's, builders left out (they share nothing: Admin >
// Builders lists them).
func (s *Server) capacities(sc scope, ownerID string) ([]capacityView, error) {
	cond, args := sc.cond("c.org_id")
	if ownerID != "" {
		cond += ` AND c.owner_id = ? AND c.role = ''`
		args = append(args, ownerID)
	}
	rows, err := s.db.Query(`SELECT c.id, c.name, COALESCE(u.email, ''), COALESCE(u.name, ''), COALESCE(c.org_id, ''), COALESCE(o.name, ''),
  c.cpu_milli, c.mem_mb, c.created_at, COALESCE(c.machine_id, ''), c.role
FROM capacity c LEFT JOIN users u ON u.id = c.owner_id LEFT JOIN orgs o ON o.id = c.org_id
WHERE c.withdrawn_at = 0 AND `+cond+` ORDER BY c.created_at`, args...)
	if err != nil {
		return nil, err
	}
	var out []capacityView
	for rows.Next() {
		var v capacityView
		rows.Scan(&v.ID, &v.Name, &v.Provider, &v.ProviderName, &v.OrgID, &v.OrgName, &v.PromisedCPU, &v.PromisedMem, &v.Created, &v.MachineID, &v.Role)
		out = append(out, v)
	}
	rows.Close()
	ms, err := s.machines("")
	if err != nil {
		return nil, err
	}
	byID := map[string]*machineRow{}
	for i := range ms {
		byID[ms[i].ID] = &ms[i]
	}
	now := nowMS()
	for i := range out {
		v := &out[i]
		m := byID[v.MachineID]
		v.Status, v.Detail = capacityStatus(v.MachineID, m)
		v.AllocMem = v.PromisedMem
		if m == nil {
			continue
		}
		v.MachineName, v.OS, v.Role = m.Name, m.os, m.Role
		s.db.QueryRow(`SELECT sandboxes, sandbox_trusted, (SELECT COUNT(*) FROM lab_sessions l
  WHERE l.machine_id = m.id AND l.kind = 'sandbox' AND l.state IN ('starting','ready')) FROM machines m WHERE m.id = ?`, m.ID).
			Scan(&v.Sandboxes, &v.SandboxTrusted, &v.SandboxCount)
		v.OfferCPU, v.OfferMem, v.HWCPU, v.HWMem = m.CPUMilli, m.MemMB, m.hwCPU, m.hwMem
		v.AllocMem, v.Apps = m.MemMB, m.Running
		if (v.Status == capUsable || v.Status == capUsed) && v.Role != machineBuilder {
			v.FreeCPU, v.FreeMem = m.FreeCPUMilli, m.FreeMemMB
		}
		if v.Role == "labs" { // its owner shares it with labs (labs.go): its room is what lab sessions leave
			var labMem int
			s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(mem_mb), 0) FROM lab_sessions
WHERE machine_id = ? AND state IN ('starting','ready') AND power = 'on'`, m.ID).Scan(&v.Labs, &labMem)
			if v.Labs > 0 && v.Status == capUsable {
				v.Status = capUsed
			}
			if v.Status == capUsable || v.Status == capUsed {
				v.FreeCPU, v.FreeMem = m.CPUMilli, max(0, m.MemMB-labMem)
			}
		}
		v.LastSeen, v.PoolMS, v.RuntimeError = m.LastSeen, m.poolTime(now), runtimeDetail(m.RuntimeError)
		v.AgentVersion, v.UpdateTo = m.agentVersion, s.updateTo(m.agentVersion)
		v.BusyPct = m.Host.CPUBusyPct
		if m.Host.Device != nil {
			v.BusyPct = m.Host.Device.CPUBusyPct
		}
		var mc int64
		s.db.QueryRow(`SELECT COALESCE(SUM(x.delta_mc), 0) FROM credit_ledger x JOIN leases l ON l.id = x.lease_id
WHERE l.machine_id = ? AND x.delta_mc > 0`, m.ID).Scan(&mc)
		v.Earned = float64(mc) / 1000
	}
	if out == nil {
		out = []capacityView{}
	}
	return out, nil
}

// handleListCapacity: a provider's own promises (a server maintainer: their
// servers); admins see the whole scope (an organization's admin: every server
// of it), or with ?mine=1 their own.
func (s *Server) handleListCapacity(w http.ResponseWriter, r *http.Request, u account) {
	owner := u.ID
	if (u.IsAdmin || u.runsOrg()) && r.URL.Query().Get("mine") == "" {
		owner = ""
	}
	out, err := s.capacities(s.scopeOf(r, u), owner)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// joinInfo is what a provider needs to bring a machine in.
type joinInfo struct {
	Key       string `json:"key"`
	ExpiresAt int64  `json:"expires_at"`
	Server    string `json:"server"`
	TunnelURL string `json:"tunnel_url"`
	CLI       string `json:"cli"` // the command for a Linux server
}

func (s *Server) newJoinKey(c capacityView, ownerID string) (joinInfo, error) {
	k, err := s.createKey(ownerID, c.OrgID, c.ID, 1, time.Hour)
	if err != nil {
		return joinInfo{}, err
	}
	join := "sudo meshly join "
	if c.Role == machineBuilder {
		join += "--builder " // Docker and Railpack instead of Podman
	}
	return joinInfo{Key: k.Key, ExpiresAt: k.ExpiresAt, Server: s.publicURL(), TunnelURL: s.cfg.TunnelURL,
		CLI: join + "--server " + s.publicURL() + " --key " + k.Key}, nil
}

// handleJoinConfig tells an agent being installed where to connect (public:
// it holds no secrets). The CLI asks for it during `meshly join`.
func (s *Server) handleJoinConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]string{"server": s.publicURL(), "tunnel_url": s.cfg.TunnelURL})
}

// dashboardURL is where people open the dashboard: PUBLIC_URL, unless it is
// served from another host (DASHBOARD_URL, such as Vercel, which passes /api/
// on to here). Links people follow use it; machines and commands use publicURL.
func (s *Server) dashboardURL() string {
	if s.cfg.DashboardURL != "" {
		return strings.TrimSuffix(s.cfg.DashboardURL, "/")
	}
	return s.publicURL()
}

// publicURL is the control plane's own address for commands shown to people.
func (s *Server) publicURL() string {
	if s.cfg.PublicURL != "" {
		return strings.TrimSuffix(s.cfg.PublicURL, "/")
	}
	return "http://localhost" + s.cfg.Addr
}

// handlePromiseCapacity: a provider promises capacity and gets the key that
// lets one machine join as it. The promise starts as "promised". Community
// cloud only: an organization's servers join with their people's server keys.
func (s *Server) handlePromiseCapacity(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Name     string `json:"name"`
		CPUMilli int    `json:"cpu_milli"`
		MemMB    int    `json:"mem_mb"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	c, j, code, err := s.promiseCapacity(u, s.scopeOf(r, u).target(u), req.Name, req.CPUMilli, req.MemMB)
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"capacity": c, "join": j})
}

// promiseCapacity records what a community provider promises and gives the
// one-time key its machine joins with: from the dashboard, or when they allow
// a machine's `meshly join` in the browser (device.go). It answers the HTTP
// status to fail with.
func (s *Server) promiseCapacity(u account, org, name string, cpu, mem int) (capacityView, joinInfo, int, error) {
	if org != "" {
		return capacityView{}, joinInfo{}, 403, errors.New("an organization's servers join with a server key: its admin and members find theirs under Servers")
	}
	name = strings.TrimSpace(name)
	switch {
	case !plainText(name, 60):
		return capacityView{}, joinInfo{}, 400, errors.New("name the machine (up to 60 characters)")
	case cpu < unitCPU || mem < unitMem:
		return capacityView{}, joinInfo{}, 400, errors.New("share at least one unit: 250 mCPU and 256 MB")
	case cpu > 256_000 || mem > 4_194_304:
		return capacityView{}, joinInfo{}, 400, errors.New("that is more than any one machine has")
	}
	c := capacityView{ID: newID("c"), Name: name, OrgID: org, PromisedCPU: cpu, PromisedMem: mem}
	if _, err := s.db.Exec(`INSERT INTO capacity(id, name, owner_id, org_id, cpu_milli, mem_mb, created_at) VALUES(?,?,?,?,?,?,?)`,
		c.ID, c.Name, u.ID, nullStr(org), c.PromisedCPU, c.PromisedMem, nowMS()); err != nil {
		return capacityView{}, joinInfo{}, 500, err
	}
	j, err := s.newJoinKey(c, u.ID)
	if err != nil {
		return capacityView{}, joinInfo{}, 500, err
	}
	log.Printf("capacity: %s promised %s (%d mCPU, %d MB) in %q", u.Email, c.Name, c.PromisedCPU, c.PromisedMem, org)
	out, _ := s.capacities(scope{All: true}, u.ID)
	for _, v := range out {
		if v.ID == c.ID {
			c = v
		}
	}
	return c, j, 200, nil
}

// ownCapacity loads a promise its provider, or an admin of its cloud, may change.
func (s *Server) ownCapacity(id string, u account) (capacityView, string, error) {
	var v capacityView
	var owner string
	var org, machine sql.NullString
	err := s.db.QueryRow(`SELECT id, name, owner_id, org_id, machine_id, role FROM capacity WHERE id = ? AND withdrawn_at = 0`, id).
		Scan(&v.ID, &v.Name, &owner, &org, &machine, &v.Role)
	if err != nil || (owner != u.ID && !u.manages(org.String)) {
		return v, "", errNotFound
	}
	v.OrgID, v.MachineID = org.String, machine.String
	return v, owner, nil
}

type notFound struct{}

func (notFound) Error() string { return "not found" }

var errNotFound = notFound{}

// handleCapacityKey gives a new join key, for a machine that has not joined yet
// or that joins again (the old one then leaves).
func (s *Server) handleCapacityKey(w http.ResponseWriter, r *http.Request, u account) {
	c, owner, err := s.ownCapacity(r.PathValue("id"), u)
	if err != nil {
		fail(w, 404, "no such capacity")
		return
	}
	j, err := s.newJoinKey(c, owner)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, j)
}

// handleWithdrawCapacity takes a promise back: its machine leaves the pool and
// what ran on it moves elsewhere.
func (s *Server) handleWithdrawCapacity(w http.ResponseWriter, r *http.Request, u account) {
	c, _, err := s.ownCapacity(r.PathValue("id"), u)
	if err != nil {
		fail(w, 404, "no such capacity")
		return
	}
	if c.MachineID != "" {
		s.removeMachine(c.MachineID)
	}
	s.db.Exec(`UPDATE capacity SET withdrawn_at = ? WHERE id = ?`, nowMS(), c.ID)
	log.Printf("capacity: %s withdrew %s", u.Email, c.Name)
	writeJSON(w, 200, map[string]string{"withdrawn": c.ID})
}

// poolView is the capacity a consumer can deploy to in their cloud right now.
type poolView struct {
	Machines int            `json:"machines"` // online and taking work
	MemTotal int            `json:"mem_total_mb"`
	MemFree  int            `json:"mem_free_mb"`
	Fits     map[string]int `json:"fits"` // how many of each size could start now
	Sizes    map[string]any `json:"sizes"`
	// Free is what each machine has free, without saying whose it is: the
	// deploy form checks a custom size against it before it is created.
	Free []freeView `json:"free"`
}

type freeView struct {
	CPUMilli int `json:"cpu_milli"`
	MemMB    int `json:"mem_mb"`
}

func sizesView() map[string]any {
	out := map[string]any{}
	for name, u := range appSizes {
		out[name] = map[string]int{"units": u, "cpu_milli": u * unitCPU, "mem_mb": u * unitMem}
	}
	return out
}

// customLimits are the bounds of a custom size, for the deploy form.
func customLimits() map[string]int {
	return map[string]int{"min_cpu_milli": customMinCPU, "max_cpu_milli": customMaxCPU,
		"min_mem_mb": customMinMem, "max_mem_mb": customMaxMem}
}

func (s *Server) handlePool(w http.ResponseWriter, r *http.Request, u account) {
	sc := s.scopeOf(r, u)
	cond, args := sc.cond("m.org_id")
	ms, err := s.machines(` AND m.status = 'online' AND m.synced_at > 0 AND m.role = '' AND `+cond, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	v := poolView{Machines: len(ms), Fits: map[string]int{}, Sizes: sizesView(), Free: []freeView{}}
	for _, m := range ms {
		v.MemTotal += m.MemMB
		v.MemFree += m.FreeMemMB
		v.Free = append(v.Free, freeView{CPUMilli: m.FreeCPUMilli, MemMB: m.FreeMemMB})
		for name, units := range appSizes {
			v.Fits[name] += min(m.FreeCPUMilli/(units*unitCPU), m.FreeMemMB/(units*unitMem))
		}
	}
	writeJSON(w, 200, v)
}
