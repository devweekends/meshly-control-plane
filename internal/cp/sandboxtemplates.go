package cp

// Sandbox templates from a Dockerfile (decision 0065): a person keeps a
// template by name, made from a Dockerfile and a few files, and starts
// sandboxes from it as from a built-in one ("template": "my-app").
//
//   - Each PUT makes a new version and builds it: a build session
//     (lab_sessions kind 'build', LabSpec.TemplateOnly) on a machine trusted
//     with sandboxes, which makes the template as a sandbox's first start
//     there would and says ready with the build's output. Nobody pays for it.
//   - A version's state follows its build session: building while it starts,
//     ready once built (built_at), failed when the session failed or ended
//     before (its error).
//   - Sandboxes get the newest ready version, or the one they name
//     ("my-app:3"). They go first to machines that built it (machines), which
//     have its image and snapshot; another machine builds it on their first
//     start there, as it does a custom image.
//   - start runs in the background and ready is tried until it passes before
//     the template's snapshot is taken, so its sandboxes start with the
//     program running (templateSetup).

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/labguest"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	sandboxMaxTemplates         = 20       // templates one person keeps
	sandboxTemplateVersionsKept = 10       // versions kept of each, besides the one in use
	sandboxMaxDockerfile        = 64 << 10 // bytes
	sandboxMaxTemplateFiles     = 100
	sandboxMaxTemplateFilesSize = 1 << 20 // bytes, all of them
	sandboxMaxTemplateCmd       = 4 << 10 // start's and ready's bytes
	sandboxTemplateReadySecs    = 120     // how long ready is tried
	sandboxBuildsPerDay         = 30      // builds one person starts in a day
	sandboxTemplateMachinesKept = 8       // machines remembered for a version
)

// sandboxTemplateBuildMax is how long a template's build may take, and a
// sandbox from a template wait for its machine to build it: the agent's own
// limit for a Dockerfile's build (30 minutes), then booting, setup and the
// snapshot.
const sandboxTemplateBuildMax = 40 * time.Minute

var sandboxTemplateNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

// sandboxTemplateReq makes a template's new version.
type sandboxTemplateReq struct {
	Dockerfile  string            `json:"dockerfile"`
	Files       map[string]string `json:"files"`
	Description string            `json:"description"`
	MemoryMB    int               `json:"memory_mb"`
	CPUs        float64           `json:"cpus"`
	Start       string            `json:"start"`
	Ready       string            `json:"ready"`
}

// sandboxTemplateVersion is one build of a template.
type sandboxTemplateVersion struct {
	Version   int          `json:"version"`
	State     string       `json:"state"` // building, ready or failed
	Error     string       `json:"error,omitempty"`
	Progress  *labProgress `json:"progress,omitempty"`
	CreatedAt string       `json:"created_at"`
	BuiltAt   string       `json:"built_at,omitempty"`
}

// sandboxTemplateView is a person's template, as the API shows it.
type sandboxTemplateView struct {
	Name        string  `json:"name"`
	Kind        string  `json:"kind"` // "yours" (the built-in ones are "built-in")
	Description string  `json:"description"`
	Image       string  `json:"image"` // its last stage's base
	MemoryMB    int     `json:"memory_mb"`
	CPUs        float64 `json:"cpus"`
	// State is ready when a version is (Version), else the newest's.
	State   string                 `json:"state"`
	Version int                    `json:"version"` // the version sandboxes get: the newest ready one (0: none)
	Latest  sandboxTemplateVersion `json:"latest"`  // the newest, which may be building or failed
	// Only for one template (GET /templates/{name}).
	Dockerfile string                   `json:"dockerfile,omitempty"`
	Files      map[string]string        `json:"files,omitempty"`
	Start      string                   `json:"start,omitempty"`
	Ready      string                   `json:"ready,omitempty"`
	Log        string                   `json:"log,omitempty"` // the newest version's build output
	Versions   []sandboxTemplateVersion `json:"versions,omitempty"`
	CreatedAt  string                   `json:"created_at"`
	UpdatedAt  string                   `json:"updated_at"`
}

// templateRow is a sandbox_templates row with its build's state.
type templateRow struct {
	id, owner, org, name, description, dockerfile, files, image, start, ready, buildID, log, machines string
	version, mem, cpu                                                                                 int
	created, built                                                                                    int64
	buildState, buildError, buildProgress                                                             string
}

const templateCols = `t.id, t.owner_id, t.org_id, t.name, t.version, t.description, t.dockerfile, t.files, t.image, t.mem_mb, t.cpu_milli,
  t.start_cmd, t.ready_cmd, t.build_id, t.log, t.machines, t.created_at, t.built_at,
  COALESCE(l.state, ''), COALESCE(l.error, ''), COALESCE(l.progress, '')`

const templateFrom = ` FROM sandbox_templates t LEFT JOIN lab_sessions l ON l.id = t.build_id`

func scanTemplate(r interface{ Scan(...any) error }) (templateRow, error) {
	var t templateRow
	err := r.Scan(&t.id, &t.owner, &t.org, &t.name, &t.version, &t.description, &t.dockerfile, &t.files, &t.image, &t.mem, &t.cpu,
		&t.start, &t.ready, &t.buildID, &t.log, &t.machines, &t.created, &t.built, &t.buildState, &t.buildError, &t.buildProgress)
	return t, err
}

// state is the version's: ready once built; building while its build
// session starts; failed when it failed, or ended or was gone before.
func (t templateRow) state() (state, msg string) {
	switch {
	case t.built > 0:
		return "ready", ""
	case t.buildState == "starting":
		return "building", ""
	case t.buildError != "":
		return "failed", t.buildError
	}
	return "failed", "its build was stopped before it finished"
}

func (t templateRow) versionView() sandboxTemplateVersion {
	v := sandboxTemplateVersion{Version: t.version, CreatedAt: rfc3339(t.created)}
	v.State, v.Error = t.state()
	if t.built > 0 {
		v.BuiltAt = rfc3339(t.built)
	}
	if v.State == "building" && t.buildProgress != "" {
		var p labProgress
		if json.Unmarshal([]byte(t.buildProgress), &p) == nil {
			v.Progress = &p
		}
	}
	return v
}

func (t templateRow) filesMap() map[string]string {
	var m map[string]string
	json.Unmarshal([]byte(t.files), &m)
	return m
}

// spec is the machine a sandbox of mem MB and cpus starts from this version.
func (t templateRow) spec(mem int, cpus float64) proto.LabMachineSpec {
	m := sandboxMachine(t.image, nil, "", templateSetup(t.start, t.ready), mem, cpus)
	m.Dockerfile, m.Files = t.dockerfile, t.filesMap()
	return m
}

// asTemplate is the version as a sandbox's create uses it (validate).
func (t templateRow) asTemplate() sandboxTemplate {
	return sandboxTemplate{Name: t.name + ":" + strconv.Itoa(t.version), Description: t.description, Image: t.image,
		MemoryMB: t.mem, CPUs: float64(t.cpu) / 1000, Setup: templateSetup(t.start, t.ready),
		id: t.id, dockerfile: t.dockerfile, files: t.filesMap(), machines: t.machines}
}

// --- what a Dockerfile may be

// parseDockerfile checks a template's Dockerfile and says its last stage's
// base image (for the CPU types it runs on), or the field at fault and why.
// Its lines are read as Docker reads them: continued with a trailing \,
// comments and blank lines skipped. Each FROM names an image pinned by tag
// or digest (not latest), or an earlier stage; build arguments in a FROM
// aren't taken (there are none to give). The last stage needs a system:
// not FROM scratch.
func parseDockerfile(df string, files map[string]string) (base, msg string) {
	var lines []string
	cur := ""
	for _, raw := range strings.Split(strings.ReplaceAll(df, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(raw)
		if cur == "" && (t == "" || strings.HasPrefix(t, "#")) {
			continue
		}
		if strings.HasSuffix(t, "\\") {
			cur += strings.TrimSuffix(t, "\\") + " "
			continue
		}
		lines = append(lines, cur+t)
		cur = ""
	}
	if strings.TrimSpace(cur) != "" {
		lines = append(lines, cur)
	}
	stages := map[string]string{} // a stage's name: its base image
	froms := 0
	for _, line := range lines {
		word, rest, _ := strings.Cut(line, " ")
		args := strings.Fields(rest)
		switch strings.ToUpper(word) {
		case "FROM":
			froms++
			for len(args) > 0 && strings.HasPrefix(args[0], "--") { // --platform=...
				args = args[1:]
			}
			if len(args) == 0 {
				return "", "a FROM names no image"
			}
			image := args[0]
			if strings.Contains(image, "$") {
				return "", "FROM " + image + ": build arguments in FROM aren't taken: name the image"
			}
			resolved, earlier := stages[strings.ToLower(image)]
			switch {
			case earlier:
			case strings.EqualFold(image, "scratch"):
				resolved = "scratch"
			default:
				last := image[strings.LastIndex(image, "/")+1:]
				if !strings.ContainsAny(last, ":@") || strings.HasSuffix(image, ":latest") || len(image) > 512 {
					return "", "FROM " + image + ": pin the image by tag or digest, not latest (python:3.12-slim)"
				}
				resolved = image
			}
			if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
				stages[strings.ToLower(args[2])] = resolved
			}
			base = resolved
		case "COPY", "ADD":
			if froms == 0 {
				return "", word + " before any FROM"
			}
			if len(files) == 0 && !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--from") }) {
				srcs := args
				for len(srcs) > 0 && strings.HasPrefix(srcs[0], "--") {
					srcs = srcs[1:]
				}
				if len(srcs) >= 2 && !strings.HasPrefix(srcs[0], "http://") && !strings.HasPrefix(srcs[0], "https://") && !strings.HasPrefix(srcs[0], "[") {
					return "", strings.ToUpper(word) + " " + srcs[0] + ": the build has the Dockerfile and its files only: give " + srcs[0] + " in files"
				}
			}
		}
	}
	switch {
	case froms == 0:
		return "", "a Dockerfile starts FROM an image (FROM python:3.12-slim)"
	case base == "scratch":
		return "", "its last stage is FROM scratch: a sandbox needs a system with bash in it"
	}
	return base, ""
}

// checkTemplateFiles says what is wrong with a template's files, if anything:
// paths with /, inside the build, not its Dockerfile; text; few and small.
func checkTemplateFiles(files map[string]string) string {
	if len(files) > sandboxMaxTemplateFiles {
		return fmt.Sprintf("at most %d files", sandboxMaxTemplateFiles)
	}
	size := 0
	for name, content := range files {
		clean := strings.TrimPrefix(cleanSlashPath(name), "./")
		if name == "" || len(name) > 255 || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) ||
			clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || clean == "Dockerfile" {
			return "files: " + strconv.Quote(name) + " is not a path inside the build (app/main.py)"
		}
		if strings.ContainsRune(content, 0) {
			return "files: " + name + " is not text: give text files only"
		}
		size += len(content)
	}
	if size > sandboxMaxTemplateFilesSize {
		return fmt.Sprintf("files: at most %d KB in all", sandboxMaxTemplateFilesSize>>10)
	}
	return ""
}

// cleanSlashPath is path.Clean, for a path with slashes.
func cleanSlashPath(p string) string {
	var out []string
	for _, part := range strings.Split(p, "/") {
		switch part {
		case "", ".":
		case "..":
			if len(out) > 0 && out[len(out)-1] != ".." {
				out = out[:len(out)-1]
			} else {
				out = append(out, "..")
			}
		default:
			out = append(out, part)
		}
	}
	if len(out) == 0 {
		return "."
	}
	return strings.Join(out, "/")
}

// templateSetup is what runs in a template's machine before its snapshot:
// start in the background, in the sandbox's folder, with its output in
// /var/log/meshly-start.log; then ready, tried each second until it passes
// (sandboxTemplateReadySecs), or the build fails with start's last lines.
func templateSetup(start, ready string) string {
	var b strings.Builder
	if start != "" {
		fmt.Fprintf(&b, "cd %s && nohup setsid bash -c %s >/var/log/meshly-start.log 2>&1 </dev/null &\n", labguest.WorkDir, shQuote(start))
	}
	if ready != "" {
		fmt.Fprintf(&b, `n=0
until (cd %[1]s && bash -c %[2]s) >/dev/null 2>&1; do
  n=$((n+1))
  if [ "$n" -ge %[3]d ]; then
    echo "its ready check did not pass in %[3]d seconds: "%[2]s >&2
    if [ -f /var/log/meshly-start.log ]; then tail -n 20 /var/log/meshly-start.log >&2; fi
    exit 1
  fi
  sleep 1
done
`, labguest.WorkDir, shQuote(ready), sandboxTemplateReadySecs)
	}
	return b.String()
}

// shQuote quotes s for bash, as one word.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// --- keeping and building

// checkTemplateReq checks a new version and says the machine it makes, or
// what is wrong.
func checkTemplateReq(name string, req *sandboxTemplateReq) (proto.LabMachineSpec, *previewFail) {
	bad := func(msg string) (proto.LabMachineSpec, *previewFail) {
		return proto.LabMachineSpec{}, &previewFail{400, "invalid_request", msg}
	}
	_, builtIn := sandboxTemplateNamed(name)
	switch {
	case !sandboxTemplateNameRe.MatchString(name):
		return bad("a template's name is 1 to 40 small letters, digits and -, starting with a letter (my-app)")
	case builtIn || name == "custom":
		return bad(name + " is a built-in template's name: give yours another")
	case strings.TrimSpace(req.Dockerfile) == "":
		return bad(`give the template's dockerfile ("FROM python:3.12-slim\nRUN pip install flask")`)
	case len(req.Dockerfile) > sandboxMaxDockerfile:
		return bad(fmt.Sprintf("the dockerfile is at most %d KB", sandboxMaxDockerfile>>10))
	case len(req.Start) > sandboxMaxTemplateCmd || len(req.Ready) > sandboxMaxTemplateCmd:
		return bad(fmt.Sprintf("start and ready are at most %d KB each", sandboxMaxTemplateCmd>>10))
	case strings.ContainsRune(req.Start+req.Ready+req.Dockerfile, 0):
		return bad("the dockerfile, start and ready are text")
	case len(req.Description) > 200:
		return bad("the description is at most 200 characters")
	}
	if msg := checkTemplateFiles(req.Files); msg != "" {
		return bad(msg)
	}
	base, msg := parseDockerfile(req.Dockerfile, req.Files)
	if msg != "" {
		return bad("dockerfile: " + msg)
	}
	if req.MemoryMB == 0 {
		req.MemoryMB = sandboxDefaultMem
	}
	if !slices.Contains(sandboxMemSizes, req.MemoryMB) {
		return bad("memory_mb is 512, 1024, 2048 or 4096")
	}
	if req.CPUs == 0 {
		req.CPUs = 1
	}
	if req.CPUs != 1 && req.CPUs != 2 {
		return bad("cpus is 1 or 2")
	}
	t := templateRow{image: base, start: req.Start, ready: req.Ready, dockerfile: req.Dockerfile}
	if len(req.Files) > 0 {
		b, _ := json.Marshal(req.Files)
		t.files = string(b)
	}
	return t.spec(req.MemoryMB, req.CPUs), nil
}

func newTemplateID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "tpl_" + hex.EncodeToString(b)
}

// putSandboxTemplate makes name's next version for owner (of org) and starts
// its build.
func (s *Server) putSandboxTemplate(ctx context.Context, owner, org, prefix, name string, req sandboxTemplateReq) (sandboxTemplateView, *previewFail) {
	machine, f := checkTemplateReq(name, &req)
	if f != nil {
		return sandboxTemplateView{}, f
	}
	if s.dockerfileMachines(org) == 0 {
		return sandboxTemplateView{}, &previewFail{http.StatusServiceUnavailable, "no_capacity",
			"no machine can build templates from a Dockerfile yet (it runs sandboxes and its agent is up to date)"}
	}
	arches, field, msg := s.labArches(ctx, []proto.LabMachineSpec{machine})
	if field != "" {
		return sandboxTemplateView{}, &previewFail{400, "invalid_request", "dockerfile: " + msg}
	}
	now := nowMS()
	tx, err := s.db.Begin()
	if err != nil {
		return sandboxTemplateView{}, &previewFail{500, "internal", err.Error()}
	}
	defer tx.Rollback()
	// One at a time for each person, so two PUTs make versions in turn.
	tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?))`, "sandbox-templates:"+owner)
	var names, builds int
	var exists bool
	tx.QueryRow(`SELECT COUNT(DISTINCT name), COALESCE(BOOL_OR(name = ?), false) FROM sandbox_templates WHERE owner_id = ?`, name, owner).Scan(&names, &exists)
	if !exists && names >= sandboxMaxTemplates {
		return sandboxTemplateView{}, &previewFail{http.StatusConflict, "conflict", fmt.Sprintf("you keep %d templates, the most you may: delete one first", names)}
	}
	tx.QueryRow(`SELECT COUNT(*) FROM sandbox_templates WHERE owner_id = ? AND created_at > ?`, owner, now-24*time.Hour.Milliseconds()).Scan(&builds)
	if builds >= sandboxBuildsPerDay {
		return sandboxTemplateView{}, &previewFail{http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("you started %d template builds in the last day, the most you may: try again later", builds)}
	}
	var busy int
	if tx.QueryRow(`SELECT t.version FROM sandbox_templates t JOIN lab_sessions l ON l.id = t.build_id
WHERE t.owner_id = ? AND t.name = ? AND t.built_at = 0 AND l.state = 'starting'`, owner, name).Scan(&busy) == nil {
		return sandboxTemplateView{}, &previewFail{http.StatusConflict, "conflict", fmt.Sprintf("version %d of the template %s is building: wait for it, or delete the template", busy, name)}
	}
	var version int
	tx.QueryRow(`SELECT COALESCE(MAX(version), 0) + 1 FROM sandbox_templates WHERE owner_id = ? AND name = ?`, owner, name).Scan(&version)
	id, build := newTemplateID(), "bld_"+newSandboxID()[len("sbx_"):]
	spec, _ := json.Marshal([]proto.LabMachineSpec{machine})
	if _, err := tx.Exec(`INSERT INTO lab_sessions(id, org_id, learner, lab_slug, payer_id, owner_id, key_prefix, spec, mem_mb, cpu_milli, arches, state, progress,
  idle_seconds, timeout_seconds, on_timeout, metadata, internet, secrets, kind, template_id, created_at, expires_at, last_active_at)
VALUES (?,?,?,?,'',?,?,?,?,?,?,'starting','{"step":"queued","percent":0}',?,?,'end','{}','','','build',?,?,?,?)`,
		build, nullStr(org), build, name+":"+strconv.Itoa(version), owner, prefix, string(spec), machine.MemMB, int(machine.CPUs*1000), arches,
		int(sandboxTemplateBuildMax.Seconds()), int(sandboxTemplateBuildMax.Seconds()), id, now, now+sandboxTemplateBuildMax.Milliseconds(), now); err != nil {
		return sandboxTemplateView{}, &previewFail{500, "internal", err.Error()}
	}
	files := "{}"
	if len(req.Files) > 0 {
		b, _ := json.Marshal(req.Files)
		files = string(b)
	}
	if _, err := tx.Exec(`INSERT INTO sandbox_templates(id, owner_id, org_id, name, version, description, dockerfile, files, image, mem_mb, cpu_milli,
  start_cmd, ready_cmd, build_id, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, owner, org, name, version, req.Description, req.Dockerfile, files, machine.Image, req.MemoryMB, int(req.CPUs*1000),
		req.Start, req.Ready, build, now); err != nil {
		return sandboxTemplateView{}, &previewFail{500, "internal", err.Error()}
	}
	// Older versions go, but the newest ready one, which sandboxes use.
	tx.Exec(`DELETE FROM sandbox_templates WHERE owner_id = ? AND name = ? AND version <= ?
  AND version <> COALESCE((SELECT MAX(version) FROM sandbox_templates WHERE owner_id = ? AND name = ? AND built_at > 0), 0)`,
		owner, name, version-sandboxTemplateVersionsKept, owner, name)
	if err := tx.Commit(); err != nil {
		return sandboxTemplateView{}, &previewFail{500, "internal", err.Error()}
	}
	labSessionEvent(s.db, build, "session", "info", fmt.Sprintf("Building version %d of the template %s: waiting for a machine that builds templates", version, name))
	s.kickAssigner()
	v, _ := s.sandboxTemplate(owner, name, false)
	return v, nil
}

// sandboxTemplateRows is owner's versions of name (all names: ""), newest first.
func (s *Server) sandboxTemplateRows(owner, name string) ([]templateRow, error) {
	q := `SELECT ` + templateCols + templateFrom + ` WHERE t.owner_id = ?`
	args := []any{owner}
	if name != "" {
		q, args = q+` AND t.name = ?`, append(args, name)
	}
	rows, err := s.db.Query(q+` ORDER BY t.name, t.version DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []templateRow
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// templateView is a template from its versions, newest first; full gives
// its Dockerfile, files, commands, build output and versions too.
func templateView(versions []templateRow, full bool) sandboxTemplateView {
	newest := versions[0]
	v := sandboxTemplateView{Name: newest.name, Kind: "yours", Description: newest.description, Image: newest.image,
		MemoryMB: newest.mem, CPUs: float64(newest.cpu) / 1000, Latest: newest.versionView(),
		CreatedAt: rfc3339(versions[len(versions)-1].created), UpdatedAt: rfc3339(newest.created)}
	v.State = v.Latest.State
	for _, t := range versions {
		if t.built > 0 {
			v.State, v.Version = "ready", t.version
			break
		}
	}
	if full {
		v.Dockerfile, v.Files, v.Start, v.Ready, v.Log = newest.dockerfile, newest.filesMap(), newest.start, newest.ready, newest.log
		for _, t := range versions {
			v.Versions = append(v.Versions, t.versionView())
		}
	}
	return v
}

// sandboxTemplates is owner's templates, by name.
func (s *Server) sandboxTemplates(owner string) ([]sandboxTemplateView, error) {
	rows, err := s.sandboxTemplateRows(owner, "")
	if err != nil {
		return nil, err
	}
	out := []sandboxTemplateView{}
	for i := 0; i < len(rows); {
		j := i
		for j < len(rows) && rows[j].name == rows[i].name {
			j++
		}
		out = append(out, templateView(rows[i:j], false))
		i = j
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

// sandboxTemplate is one of owner's templates (false: none of that name).
func (s *Server) sandboxTemplate(owner, name string, full bool) (sandboxTemplateView, bool) {
	rows, err := s.sandboxTemplateRows(owner, name)
	if err != nil || len(rows) == 0 {
		return sandboxTemplateView{}, false
	}
	return templateView(rows, full), true
}

// deleteSandboxTemplate removes all of name's versions, and stops its build.
// Sandboxes started from it keep running.
func (s *Server) deleteSandboxTemplate(owner, name string) bool {
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	rows, err := tx.Query(`DELETE FROM sandbox_templates WHERE owner_id = ? AND name = ? RETURNING build_id`, owner, name)
	if err != nil {
		return false
	}
	var builds []string
	for rows.Next() {
		var b string
		rows.Scan(&b)
		builds = append(builds, b)
	}
	rows.Close()
	if len(builds) == 0 {
		return false
	}
	var machines []string
	for _, b := range builds {
		var m string
		if tx.QueryRow(`UPDATE lab_sessions SET state = 'ended', ended_at = ?, error = 'its template was deleted'
WHERE id = ? AND kind = 'build' AND state = 'starting' RETURNING machine_id`, nowMS(), b).Scan(&m) == nil && m != "" {
			machines = append(machines, m)
		}
	}
	for _, m := range machines {
		bumpVersion(tx, m)
	}
	if tx.Commit() != nil {
		return false
	}
	for _, m := range machines {
		s.waits.wake(m)
	}
	return true
}

// ownTemplate is the version of one of owner's templates a sandbox starts
// from: "name" for the newest ready one, "name:3" for that one. It fails with
// the status and code to answer.
func (s *Server) ownTemplate(owner, ref string) (templateRow, *previewFail) {
	name, ver, pinned := strings.Cut(ref, ":")
	rows, err := s.sandboxTemplateRows(owner, name)
	if err != nil {
		return templateRow{}, &previewFail{500, "internal", err.Error()}
	}
	if len(rows) == 0 {
		names := []string{}
		for _, t := range sandboxTemplates {
			names = append(names, t.Name)
		}
		return templateRow{}, &previewFail{400, "invalid_request", "no template " + strconv.Quote(ref) + ": the built-in ones are " +
			strings.Join(names, ", ") + "; make your own with PUT /sandbox/v1/templates/" + name + ", or give an image for a custom one"}
	}
	if pinned {
		n, err := strconv.Atoi(ver)
		for _, t := range rows {
			if err == nil && t.version == n {
				if st, msg := t.state(); st != "ready" {
					return templateRow{}, &previewFail{http.StatusConflict, "not_ready", fmt.Sprintf("version %d of the template %s is %s%s", n, name, st, colonMsg(msg))}
				}
				return t, nil
			}
		}
		return templateRow{}, &previewFail{400, "invalid_request", fmt.Sprintf("the template %s has no version %s", name, ver)}
	}
	for _, t := range rows {
		if t.built > 0 {
			return t, nil
		}
	}
	st, msg := rows[0].state()
	if st == "building" {
		return templateRow{}, &previewFail{http.StatusConflict, "not_ready", fmt.Sprintf("the template %s has no build yet: version %d is building", name, rows[0].version)}
	}
	return templateRow{}, &previewFail{http.StatusConflict, "not_ready", fmt.Sprintf("the template %s has no build: version %d failed: %s", name, rows[0].version, msg)}
}

func colonMsg(msg string) string {
	if msg == "" {
		return ""
	}
	return ": " + msg
}

// dockerfileMachines is how many machines may build org's templates now.
func (s *Server) dockerfileMachines(org string) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM machines WHERE role = ? AND labs AND sandboxes AND sandbox_trusted AND sandbox_dockerfile AND status = 'online'
  AND (org_id IS NULL OR org_id = ?)`, proto.RoleLabs, org).Scan(&n)
	return n
}

// applyTemplateBuild records a template build session's report, inside the
// sync's transaction (applyLabs): ready, the version is built on machineID
// and its session ends; failed, its output is kept (applyLabs fails the
// session). It says whether the report is done with.
func applyTemplateBuild(tx *sql.Tx, machineID string, rep proto.LabReport) bool {
	switch rep.State {
	case proto.LabReady:
		now := nowMS()
		var name string
		var version int
		var since int64
		if tx.QueryRow(`UPDATE sandbox_templates SET built_at = ?, log = ?, machines = ? WHERE build_id = ? AND built_at = 0 RETURNING name, version, created_at`,
			now, rep.Log, machineID, rep.ID).Scan(&name, &version, &since) == nil {
			labSessionEvent(tx, rep.ID, "session", "info", fmt.Sprintf("Built version %d of the template %s in %s", version, name, labDuration(now-since)))
		}
		tx.Exec(`UPDATE lab_sessions SET state = 'ended', progress = '', ended_at = ? WHERE id = ?`, now, rep.ID)
		bumpVersion(tx, machineID) // it no longer lists the build
		return true
	case proto.LabFailed:
		tx.Exec(`UPDATE sandbox_templates SET log = ? WHERE build_id = ?`, rep.Log, rep.ID)
	}
	return false
}

// noteTemplateMachine remembers that machineID has session id's template,
// once a sandbox from one of a person's templates is ready there.
func noteTemplateMachine(tx *sql.Tx, machineID, id string) {
	var tpl, machines string
	if tx.QueryRow(`SELECT t.id, t.machines FROM lab_sessions l JOIN sandbox_templates t ON t.id = l.template_id WHERE l.id = ?`, id).Scan(&tpl, &machines) != nil {
		return
	}
	list := strings.Split(machines, ",")
	if slices.Contains(list, machineID) {
		return
	}
	list = append([]string{machineID}, list...)
	list = slices.DeleteFunc(list, func(m string) bool { return m == "" })
	if len(list) > sandboxTemplateMachinesKept {
		list = list[:sandboxTemplateMachinesKept]
	}
	tx.Exec(`UPDATE sandbox_templates SET machines = ? WHERE id = ?`, strings.Join(list, ","), tpl)
}

// --- the Sandbox API

// handleSandboxTemplatePut: PUT /sandbox/v1/templates/{name}.
func (s *Server) handleSandboxTemplatePut(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	var req sandboxTemplateReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		labFail(w, 400, "invalid_request", `the body is {"dockerfile": "FROM python:3.12-slim\n...", "files": {"app.py": "..."}}: `+err.Error())
		return
	}
	v, f := s.putSandboxTemplate(r.Context(), c.user, c.org, c.prefix, r.PathValue("name"), req)
	if f != nil {
		labFail(w, f.status, f.code, f.msg)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

// handleSandboxTemplateGet: GET /sandbox/v1/templates/{name}.
func (s *Server) handleSandboxTemplateGet(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if t, ok := sandboxTemplateNamed(name); ok {
		writeJSON(w, 200, t)
		return
	}
	v, ok := s.sandboxTemplate(c.user, name, true)
	if !ok {
		labFail(w, 404, "not_found", "no template named "+name)
		return
	}
	writeJSON(w, 200, v)
}

// handleSandboxTemplateDelete: DELETE /sandbox/v1/templates/{name}.
func (s *Server) handleSandboxTemplateDelete(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	if !s.deleteSandboxTemplate(c.user, r.PathValue("name")) {
		labFail(w, 404, "not_found", "you keep no template named "+r.PathValue("name"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- the dashboard

// handleListMySandboxTemplates: GET /api/v1/sandbox-templates.
func (s *Server) handleListMySandboxTemplates(w http.ResponseWriter, r *http.Request, u account) {
	list, err := s.sandboxTemplates(u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"templates": list})
}

// handleGetMySandboxTemplate: GET /api/v1/sandbox-templates/{name}.
func (s *Server) handleGetMySandboxTemplate(w http.ResponseWriter, r *http.Request, u account) {
	v, ok := s.sandboxTemplate(u.ID, r.PathValue("name"), true)
	if !ok {
		fail(w, 404, "no template named "+r.PathValue("name"))
		return
	}
	writeJSON(w, 200, v)
}

// handlePutMySandboxTemplate: PUT /api/v1/sandbox-templates/{name}.
func (s *Server) handlePutMySandboxTemplate(w http.ResponseWriter, r *http.Request, u account) {
	var req sandboxTemplateReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
		fail(w, 400, "the body is not a template: "+err.Error())
		return
	}
	v, f := s.putSandboxTemplate(r.Context(), u.ID, u.OrgID, "", r.PathValue("name"), req)
	if f != nil {
		fail(w, f.status, f.msg)
		return
	}
	log.Printf("web: %s is building version %d of the sandbox template %s", u.Email, v.Latest.Version, v.Name)
	writeJSON(w, http.StatusAccepted, v)
}

// handleDeleteMySandboxTemplate: DELETE /api/v1/sandbox-templates/{name}.
func (s *Server) handleDeleteMySandboxTemplate(w http.ResponseWriter, r *http.Request, u account) {
	if !s.deleteSandboxTemplate(u.ID, r.PathValue("name")) {
		fail(w, 404, "you keep no template named "+r.PathValue("name"))
		return
	}
	writeJSON(w, 200, map[string]string{"deleted": r.PathValue("name")})
}
