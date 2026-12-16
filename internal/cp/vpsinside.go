package cp

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Inside a VPS (decision 0037): rescue mode, the setup script, and the
// metadata file. This is the owner's side, and what the control plane tells
// a VPS about itself; its machine does the rest (internal/agent/vpsinside.go).

// maxSetup is the longest setup script: a longer one belongs in a file the
// script downloads.
const maxSetup = 16 << 10

// vpsMetadata is what a VPS can read about itself, as
// /run/meshly/metadata.json. Its machine writes the file again whenever this
// changes, so it holds nothing that changes by itself, such as a clock.
type vpsMetadata struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Image    string `json:"image"`
	Size     string `json:"size"`
	CPUMilli int    `json:"cpu_milli"`
	MemMB    int    `json:"mem_mb"`
	DiskMB   int    `json:"disk_mb"`
	// Generation goes up by one each time the VPS starts on a machine anew
	// (a move): its programs started afresh there.
	Generation  int64            `json:"generation"`
	Links       []metaLink       `json:"links"`
	Maintenance *metaMaintenance `json:"maintenance"`
	// Network is its place on Meshly's private network (decision 0044); nil
	// without one.
	Network *metaNetwork `json:"network,omitempty"`
}

// metaLink is a shared port and its link (decision 0036).
type metaLink struct {
	Port int    `json:"port"`
	URL  string `json:"url"`
}

// metaMaintenance is what is about to happen to the VPS that its programs
// may want to prepare for: a planned move, when it stops and starts again on
// another machine.
type metaMaintenance struct {
	Kind string `json:"kind"` // planned_move
	At   string `json:"at"`   // when it was asked (UTC, RFC 3339): it stops then
}

// machineLinks are the links of the shared ports of the VPSs on a machine,
// by VPS: nil while links are off.
func (s *Server) machineLinks(machineID string) map[string][]metaLink {
	if s.links == nil {
		return nil
	}
	rows, err := s.db.Query(`SELECT v.id, v.name, p.port FROM vps_ports p JOIN vps v ON v.id = p.vps_id
WHERE v.machine_id = ? ORDER BY v.id, p.port`, machineID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := map[string][]metaLink{}
	for rows.Next() {
		var id, name string
		var port int
		if rows.Scan(&id, &name, &port) == nil {
			out[id] = append(out[id], metaLink{Port: port, URL: s.links.url(name, port)})
		}
	}
	return out
}

// tellMachine bumps the desired state of VPS v's machine, so it hears of a
// change (its metadata, say) at once.
func (s *Server) tellMachine(v vpsRow) {
	if v.machineID == "" {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	if bumpVersion(tx, v.machineID) == nil && tx.Commit() == nil {
		s.waits.wake(v.machineID)
	}
}

// handleVPSRescue: {"on": true} starts a VPS in rescue mode, switching it on
// if it is off; {"on": false} starts it as usual again. Its machine makes its
// container again either way, so it restarts.
func (s *Server) handleVPSRescue(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		On bool `json:"on"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	switch {
	case v.state == vpsDeleting || v.state == vpsLost:
		fail(w, 409, "this VPS is "+v.state)
		return
	case req.On == v.rescue && req.On:
		fail(w, 409, "it is in rescue mode already")
		return
	case req.On == v.rescue:
		fail(w, 409, "it isn't in rescue mode")
		return
	case req.On && v.machineID != "" && v.machineStatus == "online" && !v.can(proto.VPSCanRescue):
		fail(w, 409, fmt.Sprintf("its machine, %s, runs an older Meshly that can't start a VPS in rescue mode: it can once that machine updates", v.machineName))
		return
	}
	q, what := `UPDATE vps SET rescue = FALSE, updated_at = ? WHERE id = ?`, "back to its usual start, asked by "+u.Email+": it restarts"
	if req.On {
		// As a start does (handleVPSPower): one that failed is tried again now,
		// one with no machine waits for one.
		q = `UPDATE vps SET rescue = TRUE, power = 'on', restart_seq = restart_seq + CASE WHEN state = 'failed' THEN 1 ELSE 0 END,
  error = CASE WHEN state = 'failed' THEN '' ELSE error END,
  state = CASE WHEN machine_id = '' AND state = 'stopped' THEN 'waiting' ELSE state END, updated_at = ? WHERE id = ?`
		what = "rescue mode, asked by " + u.Email + ": it restarts with none of its own programs (no systemd, cron, setup script or startup command)"
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	now := nowMS()
	tx.Exec(q, now, v.id)
	vpsEvent(tx, v.id, what, now)
	if v.machineID != "" {
		if err := bumpVersion(tx, v.machineID); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if v.machineID != "" {
		s.waits.wake(v.machineID)
	}
	s.kickAssigner()
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// checkSetup says what is wrong with a setup script, if anything.
func checkSetup(script string) error {
	switch {
	case len(script) > maxSetup:
		return fmt.Errorf("a setup script is at most %d KB: put a longer one in a file it downloads", maxSetup>>10)
	case strings.ContainsRune(script, 0):
		return fmt.Errorf("a setup script can't hold a NUL character")
	}
	return nil
}

// setSetup changes VPS v's setup script, and tells its machine at once: a
// running VPS runs a new script now, one that is off at its next start. It
// answers the request itself when it fails.
func (s *Server) setSetup(w http.ResponseWriter, v vpsRow, script string, u account) bool {
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return false
	}
	defer tx.Rollback()
	now := nowMS()
	state := proto.SetupWaiting // until its machine says otherwise
	what := "setup script set by " + u.Email + ": it runs once, now if the VPS runs, otherwise when it next starts"
	if script == "" {
		state, what = "", "setup script removed by "+u.Email
	}
	tx.Exec(`UPDATE vps SET setup = ?, setup_state = ?, setup_exit = 0, updated_at = ? WHERE id = ?`, script, state, now, v.id)
	vpsEvent(tx, v.id, what, now)
	if v.machineID != "" {
		if err := bumpVersion(tx, v.machineID); err != nil {
			fail(w, 500, err.Error())
			return false
		}
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return false
	}
	if v.machineID != "" {
		s.waits.wake(v.machineID)
	}
	return true
}
