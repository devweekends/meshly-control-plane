package cp

// Sandbox volumes (decision 0066): disks a person keeps, that outlive their
// sandboxes. A sandbox made with volumes: [{"name": "data", "path": "/data"}]
// has the volume data at /data; what it writes there is still there for the
// next sandbox made with it.
//
//   - A volume is made with a name and a size (1 to 20 GB), and holds
//     nothing until a sandbox has it: it is then a file on the machine that
//     sandbox runs on (machine_id), and stays there. A later sandbox with it
//     goes only to that machine; while the machine is offline, none starts.
//     Its copies off the machine let it move once the machine is gone
//     (decision 0067, sandboxsurvival.go).
//   - One sandbox at a time has a volume (session_id, while that sandbox
//     lives: starting, running or paused): another made with it meanwhile is
//     refused (409). A sandbox has at most proto.LabVolumeSlotsMax volumes,
//     all kept on one machine.
//   - formatted: a sandbox had the volume ready. Until then its machine
//     makes it afresh at each start (LabVolume.New): nothing can have been
//     written to it before its first sandbox was ready.
//   - Deleted, a volume's row stays a while (deleted_at): its machine is told
//     to remove its file (proto.DesiredState.VolumesGone) for a week, and a
//     sandbox using it is never ended for it (a volume in use can't be
//     deleted).
//   - On a community machine its owner pays for its size, as for a VPS's
//     disk (storagebill.go), from when a sandbox first has it.

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	sandboxMaxVolumes      = 10 // volumes a person keeps
	sandboxVolumeMaxGB     = 20 // the most one volume holds
	sandboxVolumesMaxGB    = 50 // the most a person's volumes hold together
	sandboxVolumeDefaultGB = 5
	// sandboxVolumeGoneKeep: a deleted volume's machine is told to remove
	// its file for this long; its row goes after sandboxVolumeRowKeep.
	sandboxVolumeGoneKeep = 7 * 24 * time.Hour
	sandboxVolumeRowKeep  = 30 * 24 * time.Hour
	sandboxVolumeIDPrefix = proto.VolumeIDPrefix
)

// sandboxVolumeNameRe is a volume's name: as a template's.
var sandboxVolumeNameRe = sandboxTemplateNameRe

// sandboxVolumePathRe is where a sandbox has a volume: an absolute path of
// plain names.
var sandboxVolumePathRe = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)

// sandboxSystemDirs are the guest's own folders: no volume goes in or over one.
var sandboxSystemDirs = []string{"proc", "sys", "dev", "run", "boot", "etc", "usr", "bin", "sbin", "lib", "lib32", "lib64", "libx32", "tmp"}

// sandboxVolumeView is a volume as the API shows it.
type sandboxVolumeView struct {
	Name   string `json:"name"`
	SizeGB int    `json:"size_gb"`
	// State: new (no sandbox has had it yet: it holds nothing), ready (it
	// holds what sandboxes wrote to it), or in_use (Sandbox has it now).
	State   string `json:"state"`
	Sandbox string `json:"sandbox,omitempty"`
	// Unavailable: why no sandbox can have it now (its machine is offline,
	// say); "": one can.
	Unavailable string `json:"unavailable,omitempty"`
	CreatedAt   string `json:"created_at"`
	LastUsedAt  string `json:"last_used_at,omitempty"`
	// CopiedAt: when its newest copy off its machine was made (decision
	// 0067): if the machine dies, it moves to another as it was then.
	CopiedAt string `json:"copied_at,omitempty"`
}

// sandboxVolumeRef is one of a sandbox's volumes: in a create, by name, and
// as the sandbox's view shows it.
type sandboxVolumeRef struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// sessionVolume is one of a sandbox's volumes as lab_sessions.volumes keeps it.
type sessionVolume struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
	Slot int    `json:"slot"`
}

// sandboxVolumeReq makes a volume.
type sandboxVolumeReq struct {
	Name   string `json:"name"`
	SizeGB int    `json:"size_gb"`
}

func newSandboxVolumeID() string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 20)
	rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return sandboxVolumeIDPrefix + string(b)
}

// checkVolumePath says what is wrong with where a sandbox would have a
// volume, if anything.
func checkVolumePath(p string) string {
	if len(p) > 200 || !sandboxVolumePathRe.MatchString(p) || path.Clean(p) != p {
		return fmt.Sprintf("a volume's path is an absolute path of letters, digits, . _ and -, such as /data, not %q", p)
	}
	first := strings.SplitN(p[1:], "/", 2)[0]
	if slices.Contains(sandboxSystemDirs, first) || p == "/var" {
		return fmt.Sprintf("%s is the sandbox's own: put a volume elsewhere, such as /data or /home/user/work", p)
	}
	return ""
}

// checkVolumeRefs checks a create's volumes: at most the slots a sandbox
// has, each named once, in places apart (none inside another).
func checkVolumeRefs(refs []sandboxVolumeRef) string {
	if len(refs) > proto.LabVolumeSlotsMax {
		return fmt.Sprintf("a sandbox has at most %d volumes", proto.LabVolumeSlotsMax)
	}
	for i, r := range refs {
		if !sandboxVolumeNameRe.MatchString(r.Name) {
			return "a volume's name is 1 to 40 small letters, digits and -, starting with a letter"
		}
		if msg := checkVolumePath(r.Path); msg != "" {
			return msg
		}
		for _, o := range refs[:i] {
			switch {
			case o.Name == r.Name:
				return "the volume " + r.Name + " is given twice"
			case o.Path == r.Path || strings.HasPrefix(r.Path, o.Path+"/") || strings.HasPrefix(o.Path, r.Path+"/"):
				return "two volumes can't share a place: " + o.Path + " and " + r.Path
			}
		}
	}
	return ""
}

// sandboxVolumeRow is a volume as the table keeps it, with what is known of
// its machine and the sandbox that last had it.
type sandboxVolumeRow struct {
	id, name, machine, session string
	sizeMB                     int
	formatted                  bool
	created, used              int64
	// live: session lives (it has the volume now); machineOK: its machine
	// may run a sandbox with it now; why: why not, when not.
	live      bool
	machineOK bool
	why       string
	// Decision 0067: its newest copy (copySeq 0: none yet) and when it was
	// made; move: its machine can't give it to a sandbox, and it moves to
	// another (moveSandboxVolume), made there from its newest copy (or
	// afresh, when it holds nothing yet). machineOK is then true.
	copySeq, copiedAt int64
	move              bool
}

const sandboxVolumeCols = `v.id, v.name, v.machine_id, v.session_id, v.size_mb, v.formatted, v.created_at, v.used_at,
  COALESCE((SELECT l.state IN ('starting','ready','stopped') FROM lab_sessions l WHERE l.id = v.session_id), false),
  COALESCE(m.status, ''), COALESCE(m.role = 'labs' AND m.labs AND m.sandboxes AND m.sandbox_trusted, false), COALESCE(m.sandbox_volumes, false),
  v.copy_seq, v.copied_at, COALESCE(m.last_seen, 0), COALESCE((SELECT l.ended_at FROM lab_sessions l WHERE l.id = v.session_id), 0)`

// scanSandboxVolume reads a volume's row (sandboxVolumeCols); copies: the
// platform keeps volumes' copies (volumeCopiesOn), so one whose machine is
// gone can move (decision 0067).
func scanSandboxVolume(row interface{ Scan(...any) error }, copies bool) (sandboxVolumeRow, error) {
	var v sandboxVolumeRow
	var status string
	var sandboxes, volumes bool
	var lastSeen, ended int64
	err := row.Scan(&v.id, &v.name, &v.machine, &v.session, &v.sizeMB, &v.formatted, &v.created, &v.used, &v.live, &status, &sandboxes, &volumes,
		&v.copySeq, &v.copiedAt, &lastSeen, &ended)
	if err != nil {
		return v, err
	}
	// It may move when it holds nothing yet, or has a copy to be made from.
	movable := !v.formatted || (copies && v.copySeq > 0)
	now := nowMS()
	gone := status == "" || (status != "online" && lastSeen < now-sandboxVolumeMoveAfter.Milliseconds())
	switch {
	case v.machine == "":
		v.machineOK = true
	case status == "online" && sandboxes && volumes:
		v.machineOK = true
	case movable && gone:
		// Its machine is gone (offline a while, or removed): another makes it.
		v.move, v.machineOK = true, true
	case movable && status == "online" && !v.live && (!v.formatted || v.copiedAt > ended):
		// Its machine is there but can't give it to sandboxes now, and its
		// newest copy holds what the last sandbox with it wrote: it was made
		// after that sandbox ended.
		v.move, v.machineOK = true, true
	case status == "":
		v.why = "the machine that kept it was removed, and the volume with it"
	case status != "online" && movable:
		v.why = fmt.Sprintf("the machine that keeps it is offline: sandboxes with it start once it is back, or on another machine from %s on (as its newest copy left it)",
			time.UnixMilli(lastSeen+sandboxVolumeMoveAfter.Milliseconds()).UTC().Format(time.RFC3339))
	case status != "online":
		v.why = "the machine that keeps it is offline: sandboxes with it start once it is back"
	case !sandboxes:
		v.why = "the machine that keeps it no longer runs sandboxes"
	default:
		v.why = "the machine that keeps it can't give sandboxes volumes now (its agent changed)"
	}
	return v, nil
}

func (v sandboxVolumeRow) view() sandboxVolumeView {
	out := sandboxVolumeView{Name: v.name, SizeGB: v.sizeMB >> 10, State: "new", CreatedAt: rfc3339(v.created), Unavailable: v.why}
	if v.formatted {
		out.State = "ready"
	}
	if v.live {
		out.State, out.Sandbox = "in_use", v.session
	}
	if v.used > 0 {
		out.LastUsedAt = rfc3339(v.used)
	}
	if v.copiedAt > 0 {
		out.CopiedAt = rfc3339(v.copiedAt)
	}
	return out
}

const sandboxVolumeFrom = ` FROM sandbox_volumes v LEFT JOIN machines m ON m.id = v.machine_id WHERE v.deleted_at = 0`

// sandboxVolumes is a person's volumes, by name.
func (s *Server) sandboxVolumes(owner string) ([]sandboxVolumeView, error) {
	rows, err := s.db.Query(`SELECT `+sandboxVolumeCols+sandboxVolumeFrom+` AND v.owner_id = ? ORDER BY v.name`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []sandboxVolumeView{}
	for rows.Next() {
		v, err := scanSandboxVolume(rows, s.volumeCopiesOn())
		if err != nil {
			return nil, err
		}
		out = append(out, v.view())
	}
	return out, rows.Err()
}

// sandboxVolume is one of a person's volumes.
func (s *Server) sandboxVolume(owner, name string) (sandboxVolumeRow, bool) {
	v, err := scanSandboxVolume(s.db.QueryRow(`SELECT `+sandboxVolumeCols+sandboxVolumeFrom+` AND v.owner_id = ? AND v.name = ?`, owner, name), s.volumeCopiesOn())
	return v, err == nil
}

// createSandboxVolume makes owner's volume, empty until a sandbox has it.
func (s *Server) createSandboxVolume(owner string, req sandboxVolumeReq) (sandboxVolumeView, *previewFail) {
	if !sandboxVolumeNameRe.MatchString(req.Name) {
		return sandboxVolumeView{}, &previewFail{400, "invalid_request", "a volume's name is 1 to 40 small letters, digits and -, starting with a letter"}
	}
	if req.SizeGB == 0 {
		req.SizeGB = sandboxVolumeDefaultGB
	}
	if req.SizeGB < 1 || req.SizeGB > sandboxVolumeMaxGB {
		return sandboxVolumeView{}, &previewFail{400, "invalid_request", fmt.Sprintf("size_gb is 1 to %d", sandboxVolumeMaxGB)}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return sandboxVolumeView{}, &previewFail{500, "internal", err.Error()}
	}
	defer tx.Rollback()
	// One at a time per person, so the limits hold.
	tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?))`, "sandbox-volumes:"+owner)
	var n, gb int
	tx.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size_mb), 0) / 1024 FROM sandbox_volumes WHERE owner_id = ? AND deleted_at = 0`, owner).Scan(&n, &gb)
	var taken bool
	tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sandbox_volumes WHERE owner_id = ? AND name = ? AND deleted_at = 0)`, owner, req.Name).Scan(&taken)
	switch {
	case taken:
		return sandboxVolumeView{}, &previewFail{http.StatusConflict, "conflict", "you keep a volume named " + req.Name + " already"}
	case n >= sandboxMaxVolumes:
		return sandboxVolumeView{}, &previewFail{http.StatusConflict, "conflict", fmt.Sprintf("you keep %d volumes, the most you may: delete one first", n)}
	case gb+req.SizeGB > sandboxVolumesMaxGB:
		return sandboxVolumeView{}, &previewFail{http.StatusConflict, "conflict", fmt.Sprintf("your volumes may hold %d GB together, and yours hold %d GB", sandboxVolumesMaxGB, gb)}
	}
	now := nowMS()
	// Its copies' key (decision 0067), made now: one made before SECRETS_KEY
	// gets its key later (keyVolumeCopies).
	id := newSandboxVolumeID()
	if _, err := tx.Exec(`INSERT INTO sandbox_volumes(id, owner_id, name, size_mb, copy_key, created_at) VALUES (?,?,?,?,?,?)`,
		id, owner, req.Name, req.SizeGB<<10, s.newCopyKey(id), now); err != nil {
		return sandboxVolumeView{}, &previewFail{500, "internal", err.Error()}
	}
	if err := tx.Commit(); err != nil {
		return sandboxVolumeView{}, &previewFail{500, "internal", err.Error()}
	}
	return sandboxVolumeView{Name: req.Name, SizeGB: req.SizeGB, State: "new", CreatedAt: rfc3339(now)}, nil
}

// deleteSandboxVolume deletes owner's volume, unless a sandbox has it now;
// its machine is told to remove its file.
func (s *Server) deleteSandboxVolume(owner, name string) *previewFail {
	tx, err := s.db.Begin()
	if err != nil {
		return &previewFail{500, "internal", err.Error()}
	}
	defer tx.Rollback()
	var id, machine, session string
	if err := tx.QueryRow(`SELECT id, machine_id, session_id FROM sandbox_volumes WHERE owner_id = ? AND name = ? AND deleted_at = 0 FOR UPDATE`, owner, name).
		Scan(&id, &machine, &session); err != nil {
		return &previewFail{404, "not_found", "you keep no volume named " + name}
	}
	if sessionLives(tx, session) {
		return &previewFail{http.StatusConflict, "conflict", "the volume " + name + " is in use by the sandbox " + session + ": end it first"}
	}
	if _, err := tx.Exec(`UPDATE sandbox_volumes SET deleted_at = ? WHERE id = ?`, nowMS(), id); err != nil {
		return &previewFail{500, "internal", err.Error()}
	}
	if machine != "" {
		if err := bumpVersion(tx, machine); err != nil {
			return &previewFail{500, "internal", err.Error()}
		}
	}
	if err := tx.Commit(); err != nil {
		return &previewFail{500, "internal", err.Error()}
	}
	if machine != "" {
		s.waits.wake(machine)
	}
	return nil
}

// sessionLives says whether the sandbox id is starting, running or paused.
func sessionLives(q interface {
	QueryRow(string, ...any) *sql.Row
}, id string) bool {
	if id == "" {
		return false
	}
	var live bool
	q.QueryRow(`SELECT state IN ('starting','ready','stopped') FROM lab_sessions WHERE id = ?`, id).Scan(&live)
	return live
}

// volumePick is a create's volume, found: its row, where the sandbox has it,
// and its spare disk there.
type volumePick struct {
	sandboxVolumeRow
	path string
	slot int
}

// pickSandboxVolumes finds a create's volumes among owner's, and the machine
// that keeps them (”: none yet, or they move, so any machine may make them).
func (s *Server) pickSandboxVolumes(owner string, refs []sandboxVolumeRef) (picks []volumePick, machine string, f *previewFail) {
	for i, ref := range refs {
		v, ok := s.sandboxVolume(owner, ref.Name)
		switch {
		case !ok:
			return nil, "", &previewFail{400, "invalid_request", "you keep no volume named " + ref.Name + ": make it first (POST /sandbox/v1/volumes)"}
		case v.live:
			return nil, "", &previewFail{http.StatusConflict, "conflict", "the volume " + ref.Name + " is in use by the sandbox " + v.session + ": a volume is in one sandbox at a time"}
		case !v.machineOK:
			status := http.StatusServiceUnavailable
			if strings.Contains(v.why, "removed") {
				status = http.StatusGone
			}
			return nil, "", &previewFail{status, map[bool]string{true: "gone", false: "no_capacity"}[status == http.StatusGone], "the volume " + ref.Name + ": " + v.why}
		}
		if v.machine != "" && !v.move {
			if machine != "" && machine != v.machine {
				return nil, "", &previewFail{http.StatusConflict, "conflict", "the volumes " + picks[0].name + " and " + ref.Name +
					" are kept on different machines, and a sandbox's volumes must be on one"}
			}
			machine = v.machine
		}
		picks = append(picks, volumePick{v, ref.Path, i + 1})
	}
	return picks, machine, nil
}

// takeSandboxVolumes gives a new sandbox its volumes, inside its create's
// transaction: each still the person's, on the machine it was, and no
// other sandbox's now (rows locked: a create at the same time waits, and
// then finds them taken); one that moves leaves its machine now (decision
// 0067). Its lab_sessions.volumes is what it returns.
func takeSandboxVolumes(tx *sql.Tx, session string, picks []volumePick, now int64) (string, *previewFail) {
	if len(picks) == 0 {
		return "", nil
	}
	var refs []sessionVolume
	for _, p := range picks {
		var machine, holder string
		var deleted int64
		if err := tx.QueryRow(`SELECT machine_id, session_id, deleted_at FROM sandbox_volumes WHERE id = ? FOR UPDATE`, p.id).Scan(&machine, &holder, &deleted); err != nil || deleted > 0 {
			return "", &previewFail{http.StatusConflict, "conflict", "the volume " + p.name + " was deleted meanwhile"}
		}
		if sessionLives(tx, holder) {
			return "", &previewFail{http.StatusConflict, "conflict", "the volume " + p.name + " is in use by the sandbox " + holder + ": a volume is in one sandbox at a time"}
		}
		if machine != p.machine {
			return "", &previewFail{http.StatusConflict, "conflict", "the volume " + p.name + " moved meanwhile: try again"}
		}
		if p.move {
			if err := moveSandboxVolume(tx, p.id, p.machine, now); err != nil {
				return "", &previewFail{500, "internal", err.Error()}
			}
		}
		if _, err := tx.Exec(`UPDATE sandbox_volumes SET session_id = ?, used_at = ? WHERE id = ?`, session, now, p.id); err != nil {
			return "", &previewFail{500, "internal", err.Error()}
		}
		refs = append(refs, sessionVolume{ID: p.id, Name: p.name, Path: p.path, Slot: p.slot})
	}
	b, _ := json.Marshal(refs)
	return string(b), nil
}

// volumeRefs are a sandbox's volumes as lab_sessions.volumes keeps them.
func (l labRow) volumeRefs() []sessionVolume {
	var refs []sessionVolume
	if l.volumes != "" {
		json.Unmarshal([]byte(l.volumes), &refs)
	}
	return refs
}

// specVolumes are a sandbox's volumes as its machine gets them.
func (s *Server) specVolumes(l labRow) []proto.LabVolume {
	refs := l.volumeRefs()
	if len(refs) == 0 {
		return nil
	}
	var out []proto.LabVolume
	for _, r := range refs {
		var size int
		var formatted, restore bool
		var gen, seq int64
		var key string
		if s.db.QueryRow(`SELECT size_mb, formatted, generation, copy_seq, copy_key, restore FROM sandbox_volumes WHERE id = ?`, r.ID).
			Scan(&size, &formatted, &gen, &seq, &key, &restore) != nil {
			continue
		}
		// Its placement, and its copies' key: what its machine needs to make
		// it from its newest copy, after a move (decision 0067).
		lv := proto.LabVolume{ID: r.ID, Slot: r.Slot, Path: r.Path, SizeMB: size, New: !formatted, Generation: gen, CopySeq: seq, Restore: restore && formatted}
		if lv.Restore {
			lv.CopyKey = s.copyKeyOf(r.ID, key)
		}
		out = append(out, lv)
	}
	return out
}

// placeSandboxVolumes keeps a sandbox's volumes on the machine it was just
// placed on (placeLabs' transaction); false if one is kept elsewhere.
func placeSandboxVolumes(tx *sql.Tx, session, machine string) bool {
	var elsewhere int
	tx.QueryRow(`SELECT COUNT(*) FROM sandbox_volumes WHERE session_id = ? AND machine_id <> '' AND machine_id <> ?`, session, machine).Scan(&elsewhere)
	if elsewhere > 0 {
		return false
	}
	_, err := tx.Exec(`UPDATE sandbox_volumes SET machine_id = ? WHERE session_id = ? AND machine_id = ''`, machine, session)
	return err == nil
}

// formatSandboxVolumes marks a sandbox's volumes as holding what it writes,
// once it is ready (applyLabs' transaction): its machine never makes them
// afresh again, nor again from their copies (decision 0067).
func formatSandboxVolumes(tx *sql.Tx, session string) {
	tx.Exec(`UPDATE sandbox_volumes SET formatted = true, restore = false WHERE session_id = ? AND (NOT formatted OR restore)`, session)
}

// volumesGone are the volumes whose files machineID keeps and is to remove:
// deleted lately, or moved off it lately to another machine (decision 0067).
func (s *Server) volumesGone(machineID string) []string {
	since := nowMS() - sandboxVolumeGoneKeep.Milliseconds()
	rows, err := s.db.Query(`SELECT id FROM sandbox_volumes WHERE machine_id = ? AND deleted_at > ?
UNION SELECT v.id FROM sandbox_volume_moves g JOIN sandbox_volumes v ON v.id = g.volume_id
  WHERE g.from_machine = ? AND g.at > ? AND v.machine_id <> ? ORDER BY 1`,
		machineID, since, machineID, since, machineID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// forgetSandboxVolumes removes the rows of volumes deleted long ago.
func (s *Server) forgetSandboxVolumes() {
	s.db.Exec(`DELETE FROM sandbox_volumes WHERE deleted_at > 0 AND deleted_at < ?`, nowMS()-sandboxVolumeRowKeep.Milliseconds())
	s.db.Exec(`DELETE FROM sandbox_volume_moves WHERE at < ?`, nowMS()-sandboxVolumeRowKeep.Milliseconds())
}

// volumeMachines counts the online machines that may run org's sandboxes
// and give them volumes.
func (s *Server) volumeMachines(org string) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM machines WHERE role = ? AND labs AND sandboxes AND sandbox_trusted AND sandbox_volumes AND status = 'online'
  AND (org_id IS NULL OR org_id = ?)`, proto.RoleLabs, org).Scan(&n)
	return n
}

// --- the Sandbox API

// handleSandboxVolumeList: GET /sandbox/v1/volumes.
func (s *Server) handleSandboxVolumeList(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	list, err := s.sandboxVolumes(c.user)
	if err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"volumes": list})
}

// handleSandboxVolumeCreate: POST /sandbox/v1/volumes.
func (s *Server) handleSandboxVolumeCreate(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	var req sandboxVolumeReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		labFail(w, 400, "invalid_request", `the body is {"name": "data", "size_gb": 5}`)
		return
	}
	v, f := s.createSandboxVolume(c.user, req)
	if f != nil {
		labFail(w, f.status, f.code, f.msg)
		return
	}
	writeJSON(w, 201, v)
}

// handleSandboxVolumeGet: GET /sandbox/v1/volumes/{name}.
func (s *Server) handleSandboxVolumeGet(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	v, ok := s.sandboxVolume(c.user, r.PathValue("name"))
	if !ok {
		labFail(w, 404, "not_found", "you keep no volume named "+r.PathValue("name"))
		return
	}
	writeJSON(w, 200, v.view())
}

// handleSandboxVolumeDelete: DELETE /sandbox/v1/volumes/{name}.
func (s *Server) handleSandboxVolumeDelete(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	if f := s.deleteSandboxVolume(c.user, r.PathValue("name")); f != nil {
		labFail(w, f.status, f.code, f.msg)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- the dashboard

// handleListMySandboxVolumes: GET /api/v1/sandbox-volumes.
func (s *Server) handleListMySandboxVolumes(w http.ResponseWriter, r *http.Request, u account) {
	list, err := s.sandboxVolumes(u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"volumes": list})
}

// handleCreateMySandboxVolume: POST /api/v1/sandbox-volumes.
func (s *Server) handleCreateMySandboxVolume(w http.ResponseWriter, r *http.Request, u account) {
	var req sandboxVolumeReq
	if !readJSON(w, r, &req) {
		return
	}
	v, f := s.createSandboxVolume(u.ID, req)
	if f != nil {
		fail(w, f.status, f.msg)
		return
	}
	writeJSON(w, 201, v)
}

// handleDeleteMySandboxVolume: DELETE /api/v1/sandbox-volumes/{name}.
func (s *Server) handleDeleteMySandboxVolume(w http.ResponseWriter, r *http.Request, u account) {
	if f := s.deleteSandboxVolume(u.ID, r.PathValue("name")); f != nil {
		fail(w, f.status, f.msg)
		return
	}
	writeJSON(w, 200, map[string]string{"deleted": r.PathValue("name")})
}
