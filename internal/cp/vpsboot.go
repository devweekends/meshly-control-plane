package cp

import (
	"net/http"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// How a VPS boots (decision 0035). Its machine starts it with systemd as its
// first program where it can, so what its owner enables comes back by itself
// after a reboot or a move; elsewhere with Meshly's own small init. Either
// way its machine keeps the owner's startup command running in it. This is
// the owner's side: setting that command, and turning systemd on for a disk
// made before VPSs had it.

// maxStartup is the longest startup command: a longer one belongs in a script.
const maxStartup = 4096

// setStartup changes the command VPS v's machine keeps running in it, and
// tells its machine at once. It answers the request itself when it fails.
func (s *Server) setStartup(w http.ResponseWriter, v vpsRow, cmd string, u account) bool {
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return false
	}
	defer tx.Rollback()
	now := nowMS()
	tx.Exec(`UPDATE vps SET startup = ?, updated_at = ? WHERE id = ?`, cmd, now, v.id)
	what := "startup command set by " + u.Email
	if cmd == "" {
		what = "startup command removed by " + u.Email
	}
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

// handleVPSMetrics: a VPS's CPU and memory over a window (?minutes=), as its
// machines measured them: it keeps its id wherever it runs, so a move doesn't
// break the line.
func (s *Server) handleVPSMetrics(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	pts, err := s.metrics.instancesSeries([]string{v.id}, window(r))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"usage": pts, "cpu_milli": v.cpu, "mem_mb": v.mem})
}

// handleVPSSystemd: its owner turns systemd on for a VPS that boots without
// it. Its machine stops it, installs systemd into its disk from its system's
// own packages, and starts it again with systemd first. If that fails, it runs
// as before and its page says why.
func (s *Server) handleVPSSystemd(w http.ResponseWriter, r *http.Request, u account) {
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	switch {
	case v.boot == proto.BootSystemd:
		fail(w, 409, "it starts with systemd already")
		return
	case v.moveToName != "":
		fail(w, 409, "it is moving to another machine: try again once it has")
		return
	case v.machineID == "" || v.machineStatus != "online" || (v.state != vpsRunning && v.state != vpsStopped):
		fail(w, 409, "its machine must be online, and it running or stopped, to install systemd")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	now := nowMS()
	tx.Exec(`UPDATE vps SET systemd_seq = systemd_seq + 1, updated_at = ? WHERE id = ?`, now, v.id)
	vpsEvent(tx, v.id, "turning systemd on, asked by "+u.Email+": it stops, installs systemd and starts again", now)
	if err := bumpVersion(tx, v.machineID); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.waits.wake(v.machineID)
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}
