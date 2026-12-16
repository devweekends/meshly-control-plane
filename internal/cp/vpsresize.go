package cp

import (
	"fmt"
	"net/http"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Resizing a VPS (decision 0038): its owner gives it more or less CPU and
// memory. Its machine changes the limits of its container at once, without
// a restart (podman update), and billing follows from that minute. A bigger
// size needs room on its machine; where there is none, it moves first.

// handleVPSResize: {"size": "large"}, or {"size": "custom", "cpu_milli",
// "mem_mb"}.
func (s *Server) handleVPSResize(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Size     string `json:"size"`
		CPUMilli int    `json:"cpu_milli"`
		MemMB    int    `json:"mem_mb"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	cpu, mem, units, err := vpsSize(req.Size, req.CPUMilli, req.MemMB)
	switch {
	case err != nil:
		fail(w, 400, err.Error())
		return
	case v.state == vpsDeleting || v.state == vpsLost:
		fail(w, 409, "this VPS is "+v.state)
		return
	case v.moveToName != "":
		fail(w, 409, "it is moving to another machine: resize it once it has")
		return
	case cpu == v.cpu && mem == v.mem:
		fail(w, 409, "it has that size already")
		return
	}
	// More than it has needs room on its machine. A switched-on VPS holds its
	// own size there already (vpsHolds); one that is off holds nothing.
	if v.machineID != "" && (cpu > v.cpu || mem > v.mem) {
		needCPU, needMem := cpu, mem
		if v.power == proto.VPSOn && (v.state == vpsCreating || v.state == vpsRunning || v.state == vpsStopped) {
			needCPU, needMem = cpu-v.cpu, mem-v.mem
		}
		ms, err := s.machines(" AND m.id = ?", v.machineID)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		if len(ms) == 0 || ms[0].FreeCPUMilli < needCPU || ms[0].FreeMemMB < needMem {
			free := "nothing"
			if len(ms) > 0 {
				free = fmt.Sprintf("%s and %s", coresText(ms[0].FreeCPUMilli), memText(ms[0].FreeMemMB))
			}
			fail(w, 409, fmt.Sprintf("%s has room for %s more now, not this size. Move it to a machine with room first, or pick a smaller size.",
				v.machineName, free))
			return
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	now := nowMS()
	size := req.Size
	if size == "" {
		size = "custom"
	}
	tx.Exec(`UPDATE vps SET size = ?, cpu_milli = ?, mem_mb = ?, units = ?, updated_at = ? WHERE id = ?`, size, cpu, mem, units, now, v.id)
	// A running VPS is billed at its new size from now: its lease ends, and a
	// new one starts.
	var open int
	tx.QueryRow(`SELECT COUNT(*) FROM leases WHERE instance_id = ? AND end_at = 0`, v.id).Scan(&open)
	if open > 0 {
		tx.Exec(`UPDATE leases SET end_at = ? WHERE instance_id = ? AND end_at = 0`, now, v.id)
		openVPSLease(tx, v.id, now)
	}
	vpsEvent(tx, v.id, fmt.Sprintf("resized by %s from %s and %s to %s and %s: its machine changes it at once, without a restart",
		u.Email, coresText(v.cpu), memText(v.mem), coresText(cpu), memText(mem)), now)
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
	s.kickAssigner() // a waiting VPS may fit somewhere now
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// handleVPSGrowDisk gives a VPS a bigger disk (decision 0038): {"disk_gb":
// 20}. Disks never shrink. Its machine grows it while it runs, through the
// device it is mounted from, so its copies and write log hold the grow; one
// that is off grows when it next starts.
func (s *Server) handleVPSGrowDisk(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		DiskGB int `json:"disk_gb"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.ownVPS(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	mb := req.DiskGB * 1024
	switch {
	case !vpsDiskSizes[req.DiskGB]:
		fail(w, 400, "a disk is 10, 20 or 40 GB")
		return
	case v.state == vpsDeleting || v.state == vpsLost:
		fail(w, 409, "this VPS is "+v.state)
		return
	case v.moveToName != "":
		fail(w, 409, "it is moving to another machine: grow its disk once it has")
		return
	case mb == v.diskMB:
		fail(w, 409, "it has that disk already")
		return
	case mb < v.diskMB:
		fail(w, 409, "a disk can't shrink: it only grows")
		return
	case v.machineID != "" && v.machineStatus == "online" && !v.can(proto.VPSCanGrow):
		fail(w, 409, fmt.Sprintf("its machine, %s, runs an older Meshly that can't grow a disk: it can once that machine updates", v.machineName))
		return
	}
	// Its machine's store needs room for what the disk may come to hold.
	if v.machineID != "" {
		var room int
		s.db.QueryRow(`SELECT vps_room_mb FROM machines WHERE id = ?`, v.machineID).Scan(&room)
		if room < mb-v.diskMB {
			fail(w, 409, fmt.Sprintf("%s has %s free for VPS disks, not enough to grow this one by %s. Move it to a machine with room first.",
				v.machineName, memText(room), memText(mb-v.diskMB)))
			return
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	now := nowMS()
	tx.Exec(`UPDATE vps SET disk_mb = ?, updated_at = ? WHERE id = ?`, mb, now, v.id)
	vpsEvent(tx, v.id, fmt.Sprintf("disk grown by %s from %s to %s: its machine grows it while it runs (one that is off, when it next starts)",
		u.Email, memText(v.diskMB), memText(mb)), now)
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
	v, _ = s.ownVPS(v.name, u)
	writeJSON(w, 200, s.vpsView(v, true))
}

// coresText is CPU in words: "1.5 cores".
func coresText(milli int) string {
	if milli%1000 == 0 {
		if milli == 1000 {
			return "1 core"
		}
		return fmt.Sprintf("%d cores", milli/1000)
	}
	return fmt.Sprintf("%g cores", float64(milli)/1000)
}

// memText is memory in words: "512 MB", "2 GB".
func memText(mb int) string {
	if mb >= 1024 && mb%1024 == 0 {
		return fmt.Sprintf("%d GB", mb/1024)
	}
	if mb >= 1024 {
		return fmt.Sprintf("%.1f GB", float64(mb)/1024)
	}
	return fmt.Sprintf("%d MB", mb)
}
