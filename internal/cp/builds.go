package cp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Builds: an app's source code turned into the image its machines run.
//
//	deploy from GitHub ──► build queued ──► a builder downloads the commit,
//	builds (Dockerfile, or Railpack), pushes to our registry ──► redeploy(app,
//	digest): the copies move to the new build one at a time (rollout.go)
//
// Builders are machines the platform admin trusts as much as the platform
// itself: what they build runs on every machine an app moves to, so a cheating
// builder could plant code in other people's apps. They run no apps, so no
// app can tamper with a build either. A build's only credential is its
// registry token, which works for its own app and only while it runs.

const (
	machineBuilder = "builder"
	buildTooLong   = 25 * time.Minute // building longer than this (the agent gives up at 15): failed
	sourcePort     = 8080             // apps built from source listen on $PORT, 8080 unless set
)

// buildSource is where an app's code comes from: a GitHub repository.
type buildSource struct {
	Repo     string `json:"repo"`             // https://github.com/<owner>/<repo>
	Branch   string `json:"branch,omitempty"` // empty: the repository's default branch
	Folder   string `json:"folder,omitempty"` // the app's folder, for repositories holding several
	BuildCmd string `json:"build_cmd,omitempty"`
	StartCmd string `json:"start_cmd,omitempty"`
	Private  bool   `json:"private,omitempty"` // read with the GitHub App; set by checkSource, never by a request
}

var (
	githubRepoRe = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]{1,100})/([A-Za-z0-9_.-]{1,100}?)(?:\.git)?/?$`)
	branchRe     = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
	folderRe     = regexp.MustCompile(`^[A-Za-z0-9._/ -]{1,200}$`)
	commitRe     = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// check tidies src and says what is wrong with it; it returns the repository's owner and name.
func (src *buildSource) check() (owner, repo string, err error) {
	src.Repo = strings.TrimSpace(src.Repo)
	src.Branch, src.Folder = strings.TrimSpace(src.Branch), strings.Trim(strings.TrimSpace(src.Folder), "/")
	src.BuildCmd, src.StartCmd = strings.TrimSpace(src.BuildCmd), strings.TrimSpace(src.StartCmd)
	m := githubRepoRe.FindStringSubmatch(src.Repo)
	switch {
	case m == nil || m[1] == "." || m[1] == ".." || m[2] == "." || m[2] == "..":
		return "", "", errors.New("the repository must be on GitHub, e.g. https://github.com/owner/app")
	case src.Branch != "" && (!branchRe.MatchString(src.Branch) || strings.Contains(src.Branch, "..")):
		return "", "", errors.New("that is not a branch name")
	case src.Folder != "" && (!folderRe.MatchString(src.Folder) || strings.Contains(src.Folder, "..")):
		return "", "", errors.New("the folder must be a path inside the repository, e.g. apps/web")
	case len(src.BuildCmd) > 500 || len(src.StartCmd) > 500 || strings.ContainsAny(src.BuildCmd+src.StartCmd, "\r\n"):
		return "", "", errors.New("build and start commands are one line each, at most 500 characters")
	}
	src.Repo = "https://github.com/" + m[1] + "/" + m[2]
	return m[1], m[2], nil
}

func encodeSource(src *buildSource) string {
	if src == nil {
		return ""
	}
	b, _ := json.Marshal(src)
	return string(b)
}

func decodeSource(s string) *buildSource {
	if s == "" {
		return nil
	}
	var src buildSource
	if json.Unmarshal([]byte(s), &src) != nil {
		return nil
	}
	return &src
}

// sourceCommit is the commit src's branch points to now.
func (s *Server) sourceCommit(ctx context.Context, src *buildSource) (string, error) {
	owner, repo, err := src.check()
	if err != nil {
		return "", err
	}
	ref := src.Branch
	if ref == "" {
		ref = "HEAD"
	}
	if src.Private {
		if s.app == nil {
			return "", errNotInstalled
		}
		g, err := s.app.repoClient(ctx, owner, repo)
		if err != nil {
			return "", err
		}
		return g.commit(ctx, owner, repo, ref)
	}
	return s.commitOf(ctx, owner, repo, ref)
}

// registryImage is where an app's builds go: its repository in our registry.
func (s *Server) registryImage(workloadID string) string {
	return s.cfg.RegistryHost + "/" + registryRepo(workloadID)
}

// buildsOn says whether this control plane builds from source.
func (s *Server) buildsOn() bool { return s.registry != nil && s.cfg.RegistryHost != "" }

// newBuildKey is the key build tokens are made with: from the Piko secret, so
// a copy of the database alone does not give them away.
func newBuildKey(secret string) []byte {
	if secret == "" {
		k := make([]byte, 32)
		rand.Read(k)
		return k
	}
	h := sha256.Sum256([]byte("community-cloud build tokens\x00" + secret))
	return h[:]
}

// buildToken is a build's registry password. Only its hash is stored, and it
// works only while the build runs (imagegate.go).
func (s *Server) buildToken(id, salt string) string {
	m := hmac.New(sha256.New, s.buildKey)
	m.Write([]byte(id + "/" + salt))
	return hex.EncodeToString(m.Sum(nil))
}

// sourceEnv is what an app built from source runs with: the port the platform
// routes to and the common frameworks' production mode (without RAILS_ENV,
// Railpack's Rails images start in development), unless its owner set them.
func sourceEnv(env map[string]string, port int) map[string]string {
	out := map[string]string{"PORT": strconv.Itoa(port), "NODE_ENV": "production", "RAILS_ENV": "production",
		"RACK_ENV": "production", "APP_ENV": "production"}
	maps.Copy(out, env)
	return out
}

// queueBuild adds a build of workloadID's source at commit, inside tx.
func queueBuild(tx *sql.Tx, workloadID string, src *buildSource, commit, createdBy string) (string, error) {
	id := newID("b")
	_, err := tx.Exec(`INSERT INTO builds(id, workload_id, repo, branch, commit_sha, folder, build_cmd, start_cmd, status, created_by, created_at)
VALUES(?,?,?,?,?,?,?,?,'queued',?,?)`, id, workloadID, src.Repo, src.Branch, commit, src.Folder, src.BuildCmd, src.StartCmd, createdBy, nowMS())
	return id, err
}

// assignBuilds hands queued builds to idle builders, oldest first, one build
// per builder at a time. It runs with the scheduler.
func (s *Server) assignBuilds() {
	for {
		tx, err := s.db.Begin()
		if err != nil {
			return
		}
		var id, wname, machine string
		if tx.QueryRow(`SELECT b.id, w.name FROM builds b JOIN workloads w ON w.id = b.workload_id
WHERE b.status = 'queued' ORDER BY b.created_at LIMIT 1 FOR UPDATE OF b SKIP LOCKED`).Scan(&id, &wname) != nil ||
			// x86 builders only: every build must run on x86 machines, and an
			// x86 builder adds an ARM build where it can (arch.go).
			tx.QueryRow(`SELECT id FROM machines m WHERE role = 'builder' AND status = 'online' AND m.arch IN ('', 'amd64')
AND NOT EXISTS (SELECT 1 FROM builds b JOIN workloads w ON w.id = b.workload_id WHERE b.machine_id = m.id AND b.status = 'building')
ORDER BY last_seen DESC LIMIT 1`).Scan(&machine) != nil {
			tx.Rollback()
			return // nothing queued, or every builder busy (or none online)
		}
		salt, now := newSecret(), nowMS()
		_, err = tx.Exec(`UPDATE builds SET status = 'building', machine_id = ?, salt = ?, token_hash = ?, started_at = ? WHERE id = ?`,
			machine, salt, hashToken(s.buildToken(id, salt)), now, id)
		if err != nil || bumpVersion(tx, machine) != nil || tx.Commit() != nil {
			tx.Rollback()
			return
		}
		s.waits.wake(machine)
		log.Printf("builds: %s (%s) -> builder %s", id, wname, machine)
	}
}

// desiredBuilds is what a builder should build now, with each build's token.
// An app's plain variables go to its build too (NEXT_PUBLIC_… and the like are
// read while building); its secrets never do, since a build keeps them in the image.
func (s *Server) desiredBuilds(machineID string) ([]proto.BuildSpec, error) {
	rows, err := s.db.Query(`SELECT b.id, b.workload_id, b.repo, b.commit_sha, b.folder, b.build_cmd, b.start_cmd, b.salt, w.env, b.config, w.source
FROM builds b JOIN workloads w ON w.id = b.workload_id WHERE b.machine_id = ? AND b.status = 'building' ORDER BY b.started_at`, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.BuildSpec
	private := map[string]privateBuild{}
	for rows.Next() {
		var sp proto.BuildSpec
		var wid, repo, salt, env, config, source string
		if err := rows.Scan(&sp.ID, &wid, &repo, &sp.Commit, &sp.Folder, &sp.BuildCmd, &sp.StartCmd, &salt, &env, &config, &source); err != nil {
			return nil, err
		}
		m := githubRepoRe.FindStringSubmatch(repo)
		if m == nil {
			continue
		}
		sp.Source = "https://codeload.github.com/" + m[1] + "/" + m[2] + "/tar.gz/" + sp.Commit
		if src := decodeSource(source); src != nil && src.Private {
			private[sp.ID] = privateBuild{workload: wid, owner: m[1], repo: m[2]}
		}
		sp.Image = s.registryImage(wid) + ":" + sp.ID
		sp.Token = s.buildToken(sp.ID, salt)
		e := decodeEnv(env)
		if config != "" { // a build for a change of variables is built with the new ones
			var cfg appConfig
			if err := json.Unmarshal([]byte(config), &cfg); err != nil {
				return nil, err
			}
			e = cfg.Env
		}
		if len(e) > 0 {
			sp.Env = e
		}
		out = append(out, sp)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return s.linkPrivateSources(out, private, machineID), nil
}

// privateBuild is a build whose source only the GitHub App can reach.
type privateBuild struct{ workload, owner, repo string }

// linkPrivateSources gives each private build a short-lived link to its commit,
// so a builder never holds a token. A build GitHub won't give a link for has
// failed if the App lost the repository. Otherwise it waits for the next sync:
// leaving it out is safe, because it can't have started without a link.
func (s *Server) linkPrivateSources(specs []proto.BuildSpec, private map[string]privateBuild, machineID string) []proto.BuildSpec {
	if len(private) == 0 {
		return specs
	}
	out := make([]proto.BuildSpec, 0, len(specs))
	for _, sp := range specs {
		b, ok := private[sp.ID]
		if !ok {
			out = append(out, sp)
			continue
		}
		var link string
		err := errNotInstalled
		if s.app != nil {
			ctx, cancel := context.WithTimeout(context.Background(), githubCallTime)
			link, err = s.app.sourceLink(ctx, sp.ID+"/"+machineID, b.owner, b.repo, sp.Commit)
			cancel()
		}
		switch {
		case err == nil:
			sp.Source = link
			out = append(out, sp)
		case errors.Is(err, errNotInstalled):
			s.failBuild(sp.ID, b.workload, err.Error())
		default:
			log.Printf("builds: %s waits for GitHub: %v", sp.ID, err)
		}
	}
	return out
}

func (s *Server) failBuild(id, workloadID, why string) {
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	endBuild(tx, id, workloadID, why, nowMS())
	if tx.Commit() == nil {
		log.Printf("builds: %s failed: %s", id, why)
	}
}

// builtImage is a build that finished well: its app moves to digest.
type builtImage struct{ workload, build, digest string }

// applyBuildReports records what a builder says about its builds, inside the
// sync's transaction: new log lines (the latest in Postgres, all of them for
// VictoriaLogs), and the end of a build. Builds that finished well are returned
// to be rolled out once the transaction commits.
func (s *Server) applyBuildReports(tx *sql.Tx, machineID, machineName string, reps []proto.BuildReport) ([]builtImage, []string, []logRecord) {
	var built []builtImage
	var failed []string
	var history []logRecord
	now := nowMS()
	for _, rep := range reps {
		var wid, wname, org, status, output string
		var logAt int64
		if tx.QueryRow(`SELECT b.workload_id, w.name, COALESCE(w.org_id, ''), b.status, b.output, b.log_at
FROM builds b JOIN workloads w ON w.id = b.workload_id WHERE b.id = ? AND b.machine_id = ? FOR UPDATE OF b`, rep.ID, machineID).
			Scan(&wid, &wname, &org, &status, &output, &logAt) != nil || status != proto.BuildBuilding {
			continue
		}
		if lines, newest := freshLines(rep.Lines, logAt); len(lines) > 0 {
			output = appendTail(output, lines)
			tx.Exec(`UPDATE builds SET output = ?, log_at = ? WHERE id = ?`, output, newest, rep.ID)
			history = append(history, logRecords(lines, logLabels{org: org, app: wid, name: wname,
				instance: rep.ID, machine: machineID, machineName: machineName})...)
		}
		switch rep.State {
		case proto.BuildDone:
			if !digestRe.MatchString(rep.Digest) {
				rep.State, rep.Error = proto.BuildFailed, "the builder reported no image digest"
				break
			}
			tx.Exec(`UPDATE builds SET status = 'done', digest = ?, size_mb = ?, token_hash = '', finished_at = ? WHERE id = ?`,
				rep.Digest, max(0, rep.SizeMB), now, rep.ID)
			built = append(built, builtImage{workload: wid, build: rep.ID, digest: rep.Digest})
			log.Printf("builds: %s (%s) built %s, %d MB", rep.ID, wname, shortDigest(rep.Digest), rep.SizeMB)
		}
		if rep.State == proto.BuildFailed {
			endBuild(tx, rep.ID, wid, firstLine(rep.Error, 500), now)
			failed = append(failed, wid)
			log.Printf("builds: %s (%s) failed: %s", rep.ID, wname, rep.Error)
		}
	}
	return built, failed, history
}

// endBuild records a build that failed. An app whose first build failed has
// nothing to run, so it fails too; one that runs an older build keeps it.
func endBuild(tx *sql.Tx, id, workloadID, why string, now int64) {
	tx.Exec(`UPDATE workloads SET rollout_error = ?, rollout_error_at = ? WHERE id = ? AND EXISTS (SELECT 1 FROM builds WHERE id = ? AND config <> '')`,
		"its variables did not change because the build failed: "+why, now, workloadID, id)
	tx.Exec(`UPDATE builds SET status = 'failed', error = ?, token_hash = '', config = '', finished_at = ? WHERE id = ?`, why, now, id)
	tx.Exec(`UPDATE workloads SET state = 'failed' WHERE id = ? AND state = 'building'`, workloadID)
}

// rollOutBuilds moves each app to the image its build made.
func (s *Server) rollOutBuilds(built []builtImage) {
	for _, b := range built {
		if err := s.rollOutBuild(b); err != nil {
			log.Printf("builds: rolling out %s: %v", b.build, err)
		}
	}
}

// rollOutBuild moves an app to a finished build, and to the variables and
// secrets it was built for, if it was built for a change.
func (s *Server) rollOutBuild(b builtImage) error {
	s.noteBuiltPlatforms(b) // before the scheduler places the new build
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	if err := tx.QueryRow(`SELECT config FROM builds WHERE id = ? FOR UPDATE`, b.build).Scan(&raw); err != nil {
		return err
	}
	var cfg *appConfig
	if raw != "" {
		cfg = &appConfig{}
		if err := json.Unmarshal([]byte(raw), cfg); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE builds SET config = '' WHERE id = ?`, b.build); err != nil {
			return err
		}
	}
	if _, _, err := s.redeployTx(tx, b.workload, b.digest, cfg); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.kickAssigner()
	return nil
}

// builtInfoReader reads images in our own registry at registryURL, which
// listens on this server and checks nobody (imagegate.go stands in front of it
// for everyone else). nil without a registry.
func builtInfoReader(registryURL string) func(ctx context.Context, workloadID, digest string) (imageInfo, error) {
	if registryURL == "" {
		return nil
	}
	rc := newRegistryClient(true) // our own registry, on 127.0.0.1 over plain HTTP
	base := strings.TrimRight(registryURL, "/") + "/v2/"
	return func(ctx context.Context, workloadID, digest string) (imageInfo, error) {
		return rc.imageInfoAt(ctx, base+registryRepo(workloadID), digest)
	}
}

// noteBuiltPlatforms keeps what a finished build's image holds builds for, for
// the scheduler (arch.go). Every build has an x86 build; a builder that can
// also build for ARM pushes an index of both, and the app may then run on
// Macs and ARM servers too. An image that can't be read stays on x86 machines,
// as every build did before.
func (s *Server) noteBuiltPlatforms(b builtImage) {
	if s.builtInfoOf == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), imageInfoTimeout)
	defer cancel()
	info, err := s.builtInfoOf(ctx, b.workload, b.digest)
	if err != nil {
		log.Printf("builds: %s: could not read what its image holds (%v): it runs on x86 machines only", b.build, err)
		return
	}
	s.notePlatforms(s.registryImage(b.workload), b.digest, info.Platforms)
	log.Printf("builds: %s holds builds for %s", b.build, strings.Join(info.Platforms, ", "))
}

// requeueBuilds gives a lost builder's builds to another, inside tx.
func requeueBuilds(tx *sql.Tx, machineID string) error {
	_, err := tx.Exec(`UPDATE builds SET status = 'queued', machine_id = '', token_hash = '', started_at = 0
WHERE machine_id = ? AND status = 'building'`, machineID)
	return err
}

// expireBuilds fails builds that have run far too long (a builder that kept
// syncing but never finished). It runs with the health checks.
func (s *Server) expireBuilds(now int64) {
	for _, id := range s.ids(`SELECT id FROM builds WHERE status = 'building' AND started_at < ?`, now-buildTooLong.Milliseconds()) {
		tx, err := s.db.Begin()
		if err != nil {
			return
		}
		var wid string
		tx.QueryRow(`SELECT workload_id FROM builds WHERE id = ?`, id).Scan(&wid)
		endBuild(tx, id, wid, fmt.Sprintf("the build took longer than %s", buildTooLong), now)
		if tx.Commit() == nil {
			log.Printf("builds: %s took too long", id)
		}
	}
}

// buildView is one build, as an app's owner sees it.
type buildView struct {
	ID      string `json:"id"`
	Commit  string `json:"commit"`
	Branch  string `json:"branch,omitempty"`
	Status  string `json:"status"` // queued, building, done, failed
	Error   string `json:"error,omitempty"`
	Digest  string `json:"digest,omitempty"`
	SizeMB  int    `json:"size_mb,omitempty"`
	Current bool   `json:"current,omitempty"` // the build the app runs
	// ConfigChange: it was queued for a change of variables, made when it succeeds.
	ConfigChange bool   `json:"config_change,omitempty"`
	Created      int64  `json:"created"`
	Started      int64  `json:"started,omitempty"`
	Finished     int64  `json:"finished,omitempty"`
	Logs         string `json:"logs,omitempty"` // details only: its latest lines
}

func (s *Server) buildsOf(rec workloadRec, limit int, where string, args ...any) []buildView {
	rows, err := s.db.Query(`SELECT id, commit_sha, branch, status, error, digest, size_mb, created_at, started_at, finished_at, output, config <> ''
FROM builds WHERE workload_id = ?`+where+` ORDER BY created_at DESC LIMIT ?`, append(append([]any{rec.id}, args...), limit)...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []buildView{}
	for rows.Next() {
		var b buildView
		rows.Scan(&b.ID, &b.Commit, &b.Branch, &b.Status, &b.Error, &b.Digest, &b.SizeMB, &b.Created, &b.Started, &b.Finished, &b.Logs, &b.ConfigChange)
		b.Current = b.Digest != "" && b.Digest == rec.digest
		out = append(out, b)
	}
	return out
}

// handleBuilds lists an app's builds, newest first.
func (s *Server) handleBuilds(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	bs := s.buildsOf(rec, 30, "")
	for i := range bs {
		bs[i].Logs = ""
	}
	writeJSON(w, 200, bs)
}

// handleBuild is one build, with its latest log lines.
func (s *Server) handleBuild(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	bs := s.buildsOf(rec, 1, ` AND id = ?`, r.PathValue("build"))
	if len(bs) == 0 {
		fail(w, 404, "no such build")
		return
	}
	writeJSON(w, 200, bs[0])
}

// handleDeployBuild moves an app back (or on) to one of its earlier builds:
// the same rollout as a new build, copies replaced one at a time.
func (s *Server) handleDeployBuild(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	bs := s.buildsOf(rec, 1, ` AND id = ?`, r.PathValue("build"))
	switch {
	case len(bs) == 0:
		fail(w, 404, "no such build")
		return
	case bs[0].Status != proto.BuildDone:
		fail(w, 409, "only a build that finished can be deployed")
		return
	case rec.state == "expired":
		fail(w, 409, "its organization's lease ended: deploy it again")
		return
	case s.refusePaused(w, rec.state):
		return
	case rec.orgID == "" && s.refuseNoCredits(w, rec.createdBy, "it can't be deployed"):
		return
	}
	changed, rolling, err := s.redeploy(rec.id, bs[0].Digest)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if changed {
		log.Printf("web: %s moved %s to build %s", u.Email, rec.name, bs[0].ID)
	}
	writeJSON(w, 200, map[string]any{"updated": changed, "rolling": rolling, "digest": bs[0].Digest})
}

// rebuild queues a build of an app's source at its branch's newest commit. A
// build already waiting or running is returned instead of a second one.
func (s *Server) rebuild(ctx context.Context, rec workloadRec, u account) (string, int, error) {
	src := decodeSource(rec.source)
	if src == nil {
		return "", 400, errors.New("this app runs an image, not source code")
	}
	var id string
	if s.db.QueryRow(`SELECT id FROM builds WHERE workload_id = ? AND status IN ('queued','building') LIMIT 1`, rec.id).Scan(&id) == nil {
		return id, 200, nil
	}
	commit, err := s.newestCommit(ctx, src, u)
	if err != nil {
		return "", sourceErrorCode(err), err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", 500, err
	}
	defer tx.Rollback()
	if id, err = queueBuild(tx, rec.id, src, commit, u.ID); err != nil {
		return "", 500, err
	}
	// An app whose last build failed and has nothing to run waits for this one.
	tx.Exec(`UPDATE workloads SET state = 'building' WHERE id = ? AND state = 'failed' AND digest = ''`, rec.id)
	if err := tx.Commit(); err != nil {
		return "", 500, err
	}
	s.kickAssigner()
	return id, 200, nil
}

// handleSetMachineRole makes a machine a builder, or an ordinary machine again.
// The copies a new builder ran move elsewhere at once.
func (s *Server) handleSetMachineRole(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Role string `json:"role"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Role != "" && req.Role != machineBuilder {
		fail(w, 400, `role is "builder" or "" (runs apps)`)
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	id := r.PathValue("id")
	var org, role string
	if err := tx.QueryRow(`SELECT COALESCE(org_id, ''), role FROM machines WHERE id = ? AND status != 'removed' FOR UPDATE`, id).
		Scan(&org, &role); err != nil {
		fail(w, 404, "no such machine")
		return
	}
	if org != "" {
		fail(w, 400, "builders are community machines for now: an organization's servers cannot be one yet")
		return
	}
	if role != req.Role {
		now := nowMS()
		tx.Exec(`UPDATE machines SET role = ? WHERE id = ?`, req.Role, id)
		tx.Exec(`UPDATE capacity SET role = ? WHERE machine_id = ?`, req.Role, id) // kept when it joins again
		var err error
		if req.Role == machineBuilder {
			err = markLost(tx, id, proto.StateEvicted, now)
		} else {
			err = requeueBuilds(tx, id)
		}
		if err != nil || bumpVersion(tx, id) != nil || tx.Commit() != nil {
			fail(w, 500, "could not change the machine")
			return
		}
		s.waits.wake(id)
		s.kickAssigner()
		log.Printf("web: admin %s set machine %s's role to %q", u.Email, id, req.Role)
	}
	writeJSON(w, 200, map[string]string{"id": id, "role": req.Role})
}

// Builders (Admin > Builders): the platform admin adds one like a promise of
// capacity, with a one-time join key, but the machine that joins with it is a
// builder from its first sync, so no app ever lands on it. Builders are
// community machines, owned by the admin who added them.

// builderView is a builder, with the build it runs and the ones it ran.
type builderView struct {
	capacityView
	Building *builderJob `json:"building,omitempty"`
	Built    int         `json:"built"`
	Failed   int         `json:"failed"`
	LastEnd  int64       `json:"last_build,omitempty"` // when its latest build ended
}

type builderJob struct {
	ID      string `json:"id"`
	App     string `json:"app"`
	Repo    string `json:"repo"`
	Started int64  `json:"started"`
}

func (s *Server) handleListBuilders(w http.ResponseWriter, r *http.Request, u account) {
	caps, err := s.capacities(scope{All: true}, "")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	out := []builderView{}
	for _, c := range caps {
		if c.Role != machineBuilder {
			continue
		}
		b := builderView{capacityView: c}
		if c.MachineID != "" {
			var j builderJob
			if s.db.QueryRow(`SELECT b.id, w.name, b.repo, b.started_at FROM builds b JOIN workloads w ON w.id = b.workload_id
WHERE b.machine_id = ? AND b.status = 'building' LIMIT 1`, c.MachineID).Scan(&j.ID, &j.App, &j.Repo, &j.Started) == nil {
				b.Building = &j
			}
			s.db.QueryRow(`SELECT COALESCE(SUM(CASE WHEN status = 'done' THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0), COALESCE(MAX(finished_at), 0)
FROM builds WHERE machine_id = ?`, c.MachineID).Scan(&b.Built, &b.Failed, &b.LastEnd)
		}
		out = append(out, b)
	}
	writeJSON(w, 200, out)
}

// handleAddBuilder: a new builder, waiting for its machine to join with the key.
func (s *Server) handleAddBuilder(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if !plainText(req.Name, 60) {
		fail(w, 400, "name the builder (up to 60 characters)")
		return
	}
	c := capacityView{ID: newID("c"), Name: req.Name, Role: machineBuilder}
	if _, err := s.db.Exec(`INSERT INTO capacity(id, name, owner_id, cpu_milli, mem_mb, created_at, role) VALUES(?,?,?,0,0,?,?)`,
		c.ID, c.Name, u.ID, nowMS(), machineBuilder); err != nil {
		fail(w, 500, err.Error())
		return
	}
	j, err := s.newJoinKey(c, u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	log.Printf("builders: admin %s added %s", u.Email, c.Name)
	caps, _ := s.capacities(scope{All: true}, "")
	for _, v := range caps {
		if v.ID == c.ID {
			c = v
		}
	}
	writeJSON(w, 200, map[string]any{"builder": builderView{capacityView: c}, "join": j})
}

func firstLine(s string, n int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") + "…"
	}
	return s
}
