package cp

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/devweekends/meshly-control-plane/internal/detect"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Changing a running app's variables and secrets.
//
// A container keeps the values it started with, so a change is rolled out the
// way a new build is (rollout.go): new copies start with the new values, and
// the old ones stop once the new ones serve. Every change has a number
// (workloads.config_rev) and every copy records the one it started with, so a
// copy is old if its build or its number differs. rollout_config keeps what
// the app had until the change is done: if a new copy fails, it goes back.
//
// A value that is built into the app needs a new build first. It is a build of
// the commit the app already runs, so no new code goes out with the change,
// and the change waits on the build (builds.config): until the build succeeds,
// nothing about the app has changed.

// sealedSecret is a stored secret. Its value stays sealed.
type sealedSecret struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Host    string `json:"host,omitempty"`
	URLEnv  string `json:"url_env,omitempty"`
	URLPath string `json:"url_path,omitempty"`
	Value   string `json:"value"`
}

// appConfig is an app's variables and secrets at one change.
type appConfig struct {
	Env     map[string]string `json:"env"`
	Secrets []sealedSecret    `json:"secrets,omitempty"`
	Rev     int64             `json:"rev"`
	// Port: the port an image app listens on in its container. It changes with
	// the variables, so a new port goes on one copy at a time and goes back if
	// the new copies fail (decision 0032). 0 in a config saved before it: kept.
	Port int `json:"port,omitempty"`
}

func readConfig(tx *sql.Tx, workloadID string) (appConfig, error) {
	var cfg appConfig
	var env string
	if err := tx.QueryRow(`SELECT env, config_rev, port FROM workloads WHERE id = ?`, workloadID).Scan(&env, &cfg.Rev, &cfg.Port); err != nil {
		return cfg, err
	}
	cfg.Env = decodeEnv(env)
	if cfg.Env == nil {
		cfg.Env = map[string]string{}
	}
	rows, err := tx.Query(`SELECT id, name, host, url_env, url_path, value FROM secrets WHERE workload_id = ? ORDER BY name`, workloadID)
	if err != nil {
		return cfg, err
	}
	defer rows.Close()
	for rows.Next() {
		var x sealedSecret
		if err := rows.Scan(&x.ID, &x.Name, &x.Host, &x.URLEnv, &x.URLPath, &x.Value); err != nil {
			return cfg, err
		}
		cfg.Secrets = append(cfg.Secrets, x)
	}
	return cfg, rows.Err()
}

// writeConfig makes cfg the app's, inside tx. A secret that stays keeps its
// id, so the stand-in tokens of copies already running keep working.
func writeConfig(tx *sql.Tx, workloadID string, cfg appConfig) error {
	if _, err := tx.Exec(`UPDATE workloads SET env = ?, config_rev = ? WHERE id = ?`, encodeEnv(cfg.Env), cfg.Rev, workloadID); err != nil {
		return err
	}
	if cfg.Port > 0 {
		if _, err := tx.Exec(`UPDATE workloads SET port = ? WHERE id = ?`, cfg.Port, workloadID); err != nil {
			return err
		}
	}
	keep := map[string]bool{}
	for _, x := range cfg.Secrets {
		keep[x.ID] = true
	}
	rows, err := tx.Query(`SELECT id FROM secrets WHERE workload_id = ?`, workloadID)
	if err != nil {
		return err
	}
	var gone []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		if !keep[id] {
			gone = append(gone, id)
		}
	}
	rows.Close()
	for _, id := range gone {
		if _, err := tx.Exec(`DELETE FROM secrets WHERE id = ?`, id); err != nil {
			return err
		}
	}
	for _, x := range cfg.Secrets {
		if _, err := tx.Exec(`INSERT INTO secrets(id, workload_id, name, host, url_env, url_path, value, created_at) VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT (id) DO UPDATE SET host = EXCLUDED.host, url_env = EXCLUDED.url_env, url_path = EXCLUDED.url_path, value = EXCLUDED.value`,
			x.ID, workloadID, x.Name, x.Host, x.URLEnv, x.URLPath, x.Value, nowMS()); err != nil {
			return err
		}
	}
	return nil
}

// configChange says what differs between an app's config and the next one.
type configChange struct {
	plain  []string // plain variables added, changed or removed
	copies bool     // running copies have the old values: they must be replaced
	keys   bool     // only API keys held here changed: the next call uses them
}

func (c configChange) any() bool { return c.copies || c.keys }

// nextConfig works out the config a change asks for. secrets is the whole
// list: one left out is removed, and one sent with no value keeps its own.
func (s *Server) nextConfig(old appConfig, env map[string]string, secrets []secretInput, orgID string) (appConfig, configChange, error) {
	var change configChange
	next := appConfig{Env: env, Rev: old.Rev}
	if next.Env == nil {
		next.Env = map[string]string{}
	}
	if err := validEnv(next.Env); err != nil {
		return next, change, err
	}
	for k, v := range next.Env {
		if was, ok := old.Env[k]; !ok || was != v {
			change.plain = append(change.plain, k)
		}
	}
	for k := range old.Env {
		if _, ok := next.Env[k]; !ok {
			change.plain = append(change.plain, k)
		}
	}
	have := map[string]sealedSecret{}
	for _, x := range old.Secrets {
		have[x.Name] = x
	}
	checking := make([]secretInput, len(secrets))
	for i, x := range secrets {
		x.Name = strings.TrimSpace(x.Name)
		if _, ok := have[x.Name]; ok && x.Value == "" {
			x.Value = "kept" // only to pass the checks: the sealed value stays
			secrets[i].Name = x.Name
		}
		checking[i] = x
	}
	checked, err := s.checkSecrets(checking, next.Env)
	if err != nil {
		return next, change, err
	}
	seen := map[string]bool{}
	for i, x := range checked {
		was, exists := have[x.Name]
		seen[x.Name] = true
		kept := exists && secrets[i].Value == ""
		// A secret can't be read back, so a key kept as it is must not be
		// pointed somewhere else: that would hand it to whoever runs that host.
		if kept && x.Host != was.Host {
			return next, change, fmt.Errorf("%s: enter the key again to change where it is sent", x.Name)
		}
		out := sealedSecret{ID: newID("s"), Name: x.Name, Host: x.Host, URLEnv: x.URLEnv, URLPath: x.URLPath}
		switch {
		case kept:
			out.ID, out.Value = was.ID, was.Value
		case exists:
			out.ID, out.Value = was.ID, s.vault.seal(was.ID, x.Value)
		default:
			out.Value = s.vault.seal(out.ID, x.Value)
		}
		next.Secrets = append(next.Secrets, out)
		switch {
		case !exists || x.Host != was.Host || x.URLEnv != was.URLEnv || x.URLPath != was.URLPath:
			change.copies = true
		case kept:
		case orgID == "" && x.Host != "": // a community app has only a stand-in for this one
			change.keys = true
		default:
			change.copies = true
		}
	}
	for name := range have {
		if !seen[name] {
			change.copies = true
		}
	}
	if len(change.plain) > 0 {
		change.copies = true
	}
	return next, change, nil
}

// handleSetConfig changes a running app's variables and secrets.
func (s *Server) handleSetConfig(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	var req struct {
		Env     map[string]string `json:"env"`
		Secrets []secretInput     `json:"secrets"`
		Rebuild bool              `json:"rebuild"` // an app from source: build it again even if no value looks built in
		Port    int               `json:"port"`    // an image app's new port; 0 keeps it
	}
	if !readJSONUpTo(w, r, &req, maxLargeBody) {
		return
	}
	switch {
	case rec.kind != proto.KindService:
		fail(w, 400, "only services have variables that can be changed")
		return
	case rec.state == "expired":
		fail(w, 409, "its organization's lease ended: deploy it again")
		return
	case s.refusePaused(w, rec.state):
		return
	}
	src := decodeSource(rec.source)
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	var digest string
	var rolling int64
	if err := tx.QueryRow(`SELECT digest, rollout_at FROM workloads WHERE id = ? FOR UPDATE`, rec.id).Scan(&digest, &rolling); err != nil {
		fail(w, 500, err.Error())
		return
	}
	var building int
	tx.QueryRow(`SELECT COUNT(*) FROM builds WHERE workload_id = ? AND status IN ('queued', 'building')`, rec.id).Scan(&building)
	if rolling != 0 || building > 0 {
		fail(w, 409, "a change to this app is still being applied: wait for it to finish")
		return
	}
	old, err := readConfig(tx, rec.id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	next, change, err := old, configChange{}, error(nil)
	// Only a port (the app's page offers the one its app listens on): the
	// variables and secrets stay as they are.
	if req.Env != nil || req.Secrets != nil || req.Port == 0 {
		next, change, err = s.nextConfig(old, req.Env, req.Secrets, rec.orgID)
	}
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	// An app from source gets its traffic on the port in PORT (createWorkload),
	// and its running copies listen on the old one.
	if src != nil && old.Env["PORT"] != next.Env["PORT"] {
		fail(w, 400, "PORT can't be changed on a running app yet: put it back as it was, or deploy the app again")
		return
	}
	next.Port = old.Port
	if req.Port != 0 && req.Port != old.Port {
		switch {
		case src != nil:
			fail(w, 400, "an app from source listens on the port in PORT: its port can't be set here")
			return
		case req.Port < 1 || req.Port > 65535:
			fail(w, 400, "port: 1 to 65535")
			return
		}
		next.Port = req.Port // its copies are replaced, like for new variables
		change.copies = true
	}
	if !change.any() {
		writeJSON(w, 200, map[string]any{"changed": false, "rolling": false})
		return
	}
	reply := map[string]any{"changed": true, "rolling": false}
	switch {
	case !change.copies:
		if err := writeConfig(tx, rec.id, next); err != nil {
			fail(w, 500, err.Error())
			return
		}
	case src != nil && (digest == "" || req.Rebuild || builtIn(change.plain)):
		next.Rev = old.Rev + 1
		id, err := queueConfigBuild(tx, rec.id, src, digest, u.ID, next)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		reply["build"] = id
	default:
		next.Rev = old.Rev + 1
		_, rollingNow, err := s.redeployTx(tx, rec.id, digest, &next)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		reply["rolling"] = rollingNow
	}
	if err := tx.Commit(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.kickAssigner()
	if next.Port != old.Port {
		log.Printf("web: %s moved %s from port %d to %d", u.Email, rec.name, old.Port, next.Port)
	}
	log.Printf("web: %s changed the variables of %s", u.Email, rec.name)
	writeJSON(w, 200, reply)
}

func builtIn(names []string) bool {
	for _, n := range names {
		if detect.BuildTimeName(n) {
			return true
		}
	}
	return false
}

// queueConfigBuild queues a build of the commit the app runs now, carrying the
// change that is made once it succeeds.
func queueConfigBuild(tx *sql.Tx, workloadID string, src *buildSource, digest, by string, next appConfig) (string, error) {
	var commit string
	if digest == "" || tx.QueryRow(`SELECT commit_sha FROM builds WHERE workload_id = ? AND digest = ? AND status = 'done' ORDER BY created_at DESC LIMIT 1`,
		workloadID, digest).Scan(&commit) != nil {
		tx.QueryRow(`SELECT commit_sha FROM builds WHERE workload_id = ? ORDER BY created_at DESC LIMIT 1`, workloadID).Scan(&commit)
	}
	if commit == "" {
		return "", errors.New("this app has no commit to build")
	}
	id, err := queueBuild(tx, workloadID, src, commit, by)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE builds SET config = ? WHERE id = ?`, string(raw), id); err != nil {
		return "", err
	}
	// An app whose last build failed and has nothing to run waits for this one.
	_, err = tx.Exec(`UPDATE workloads SET state = 'building', rollout_error = '' WHERE id = ? AND state = 'failed' AND digest = ''`, workloadID)
	return id, err
}
