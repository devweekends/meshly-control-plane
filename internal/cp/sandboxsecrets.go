package cp

// Sandboxes' API keys (decision 0063): a person keeps keys here, each with
// the websites it is for, and a sandbox started with some of them can call
// those websites with the keys without ever holding one.
//
//   - A key is stored encrypted under SECRETS_KEY (the apps' vault,
//     secrets.go) and never shown again: the API answers with its name and
//     hosts only. A new value counts for running sandboxes too, within a
//     few seconds (their machines' next sync).
//   - A sandbox started with secrets: ["OPENAI_API_KEY"] sees, in that
//     variable, a placeholder made for it alone (placeholderFor). Its
//     machine gets the key's value with the placeholder (desiredLabs), and
//     its filter puts the value in place of the placeholder in the HTTPS
//     calls the sandbox makes to the key's hosts (agent/sandboxkeys.go).
//   - Its hosts are on the sandbox's internet list while it has the key,
//     whatever its own list says. A sandbox with keys goes only to a machine
//     whose filter can add them (machines.sandbox_secrets).
//   - A key deleted while a sandbox uses it is no longer added: the
//     placeholder goes out as it is.

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	sandboxMaxSecrets      = 50 // keys a person keeps
	sandboxMaxSandboxKeys  = 20 // keys one sandbox has
	sandboxMaxSecretHosts  = 10 // websites one key is for
	sandboxPlaceholderMark = "meshly-secret-"
)

// sandboxReservedEnv are variables a sandbox's guest agent sets itself: no
// key may take their names.
var sandboxReservedEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "TERM", "SHELL",
	"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "DENO_CERT"}

// sandboxSecretView is what anyone sees of a key afterwards: never its value.
type sandboxSecretView struct {
	Name      string   `json:"name"`
	Hosts     []string `json:"hosts"`
	CreatedAt string   `json:"created_at"`
	UpdatedAt string   `json:"updated_at"`
}

// sandboxSecretReq adds a key or changes one: a new key needs both.
type sandboxSecretReq struct {
	Value *string  `json:"value"`
	Hosts []string `json:"hosts"`
}

// placeholderFor is what sandbox id's programs see in place of its key
// name: the same each time it is asked for, another in every sandbox.
func (v *vault) placeholderFor(id, name string) string {
	m := hmac.New(sha256.New, v.mac)
	m.Write([]byte("sandbox key placeholder|" + id + "|" + name))
	return sandboxPlaceholderMark + hex.EncodeToString(m.Sum(nil))[:32]
}

// checkSecretName says what is wrong with a key's name, if anything.
func checkSecretName(name string) string {
	switch {
	case !envKeyRe.MatchString(name):
		return "a key's name is a variable's: letters, digits and _, not starting with a digit, at most 64 (OPENAI_API_KEY)"
	case slices.Contains(sandboxReservedEnv, strings.ToUpper(name)):
		return name + " is set by the sandbox itself: give the key another name"
	}
	return ""
}

// cleanSecretHosts checks a key's websites, as an internet list's names
// (proto.CleanInternetAllow), never * or the platform's own.
func (s *Server) cleanSecretHosts(hosts []string) ([]string, string) {
	if len(hosts) == 0 {
		return nil, "a key needs the websites it is for: hosts, such as [\"api.openai.com\"]"
	}
	if len(hosts) > sandboxMaxSecretHosts {
		return nil, fmt.Sprintf("a key is for at most %d websites", sandboxMaxSecretHosts)
	}
	clean, err := proto.CleanInternetAllow(hosts)
	if err != nil {
		return nil, "hosts: " + err.Error()
	}
	for _, h := range clean {
		if h == "*" {
			return nil, "a key is for named websites, not * (any website could read it)"
		}
		if s.ownHost(strings.TrimPrefix(h, "*.")) {
			return nil, h + " is this platform's own address, not an API"
		}
	}
	return clean, ""
}

// sandboxSecretsList is a person's keys, by name.
func (s *Server) sandboxSecretsList(owner string) ([]sandboxSecretView, error) {
	rows, err := s.db.Query(`SELECT name, hosts, created_at, updated_at FROM sandbox_secrets WHERE owner_id = ? ORDER BY name`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []sandboxSecretView{}
	for rows.Next() {
		var v sandboxSecretView
		var hosts string
		var created, updated int64
		if err := rows.Scan(&v.Name, &hosts, &created, &updated); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(hosts), &v.Hosts)
		v.CreatedAt, v.UpdatedAt = rfc3339(created), rfc3339(updated)
		out = append(out, v)
	}
	return out, rows.Err()
}

// putSandboxSecret adds owner's key name, or changes its value or its
// websites; created says which.
func (s *Server) putSandboxSecret(owner, name string, req sandboxSecretReq) (v sandboxSecretView, created bool, f *previewFail) {
	if s.vault == nil {
		return v, false, &previewFail{http.StatusConflict, "not_supported", "this control plane keeps no keys: its operator sets SECRETS_KEY first"}
	}
	if msg := checkSecretName(name); msg != "" {
		return v, false, &previewFail{400, "invalid_request", msg}
	}
	if req.Value != nil {
		switch val := *req.Value; {
		case val == "" || len(val) > maxSecretBytes:
			return v, false, &previewFail{400, "invalid_request", fmt.Sprintf("a key's value is 1 byte to %d KB", maxSecretBytes>>10)}
		case strings.ContainsAny(val, "\r\n\x00"):
			return v, false, &previewFail{400, "invalid_request", "a key's value is one line"}
		}
	}
	var hosts []string
	if req.Hosts != nil {
		var msg string
		if hosts, msg = s.cleanSecretHosts(req.Hosts); msg != "" {
			return v, false, &previewFail{400, "invalid_request", msg}
		}
	}
	now := nowMS()
	tx, err := s.db.Begin()
	if err != nil {
		return v, false, &previewFail{500, "internal", err.Error()}
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRow(`SELECT id FROM sandbox_secrets WHERE owner_id = ? AND name = ? FOR UPDATE`, owner, name).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if req.Value == nil || hosts == nil {
			return v, false, &previewFail{400, "invalid_request", `a new key needs its value and its websites: {"value": "...", "hosts": ["api.openai.com"]}`}
		}
		var n int
		tx.QueryRow(`SELECT COUNT(*) FROM sandbox_secrets WHERE owner_id = ?`, owner).Scan(&n)
		if n >= sandboxMaxSecrets {
			return v, false, &previewFail{http.StatusConflict, "conflict", fmt.Sprintf("you keep %d keys, the most you may: delete one first", n)}
		}
		id = newID("ss")
		hb, _ := json.Marshal(hosts)
		if _, err := tx.Exec(`INSERT INTO sandbox_secrets(id, owner_id, name, value, hosts, created_at, updated_at) VALUES (?,?,?,?,?,?,?)`,
			id, owner, name, s.vault.seal(id, *req.Value), string(hb), now, now); err != nil {
			return v, false, &previewFail{500, "internal", err.Error()}
		}
		created = true
	case err != nil:
		return v, false, &previewFail{500, "internal", err.Error()}
	default:
		if req.Value == nil && hosts == nil {
			return v, false, &previewFail{400, "invalid_request", "give the key's new value, its websites (hosts), or both"}
		}
		if req.Value != nil {
			tx.Exec(`UPDATE sandbox_secrets SET value = ?, updated_at = ? WHERE id = ?`, s.vault.seal(id, *req.Value), now, id)
		}
		if hosts != nil {
			hb, _ := json.Marshal(hosts)
			tx.Exec(`UPDATE sandbox_secrets SET hosts = ?, updated_at = ? WHERE id = ?`, string(hb), now, id)
		}
	}
	machines, err := keyUsers(tx, owner, name)
	if err != nil {
		return v, false, &previewFail{500, "internal", err.Error()}
	}
	if err := tx.Commit(); err != nil {
		return v, false, &previewFail{500, "internal", err.Error()}
	}
	for _, m := range machines {
		s.waits.wake(m)
	}
	var hs string
	var c, u int64
	s.db.QueryRow(`SELECT hosts, created_at, updated_at FROM sandbox_secrets WHERE id = ?`, id).Scan(&hs, &c, &u)
	v = sandboxSecretView{Name: name, CreatedAt: rfc3339(c), UpdatedAt: rfc3339(u)}
	json.Unmarshal([]byte(hs), &v.Hosts)
	return v, created, nil
}

// deleteSandboxSecret deletes owner's key name; false: there was none.
func (s *Server) deleteSandboxSecret(owner, name string) bool {
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM sandbox_secrets WHERE owner_id = ? AND name = ?`, owner, name)
	if err != nil {
		return false
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false
	}
	machines, err := keyUsers(tx, owner, name)
	if err != nil || tx.Commit() != nil {
		return false
	}
	for _, m := range machines {
		s.waits.wake(m)
	}
	return true
}

// keyUsers moves on the desired state of the machines whose sandboxes have
// owner's key name, inside tx, so they hear of its change at once, and
// returns them, to wake once tx is committed.
func keyUsers(tx *sql.Tx, owner, name string) ([]string, error) {
	rows, err := tx.Query(`SELECT machine_id, secrets FROM lab_sessions WHERE kind = 'sandbox' AND owner_id = ? AND machine_id != ''
  AND secrets != '' AND state IN ('starting','ready','stopped')`, owner)
	if err != nil {
		return nil, err
	}
	var machines []string
	for rows.Next() {
		var m, secrets string
		rows.Scan(&m, &secrets)
		if slices.Contains((labRow{secrets: secrets}).secretNames(), name) && !slices.Contains(machines, m) {
			machines = append(machines, m)
		}
	}
	rows.Close()
	for _, m := range machines {
		if err := bumpVersion(tx, m); err != nil {
			return nil, err
		}
	}
	return machines, nil
}

// checkSandboxSecrets checks a create's key names against owner's keys.
func (s *Server) checkSandboxSecrets(owner string, names []string) *previewFail {
	if len(names) == 0 {
		return nil
	}
	if s.vault == nil {
		return &previewFail{http.StatusConflict, "not_supported", "this control plane keeps no keys: its operator sets SECRETS_KEY first"}
	}
	have := map[string]bool{}
	rows, err := s.db.Query(`SELECT name FROM sandbox_secrets WHERE owner_id = ?`, owner)
	if err != nil {
		return &previewFail{500, "internal", err.Error()}
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		rows.Scan(&n)
		have[n] = true
	}
	for _, n := range names {
		if !have[n] {
			return &previewFail{400, "invalid_request", "you keep no key named " + n + ": add it first (PUT /secrets/" + n + ")"}
		}
	}
	return nil
}

// secretsJSON is a sandbox's key names as lab_sessions.secrets keeps them.
func secretsJSON(names []string) string {
	if len(names) == 0 {
		return ""
	}
	b, _ := json.Marshal(names)
	return string(b)
}

// secretNames is a sandbox's key names.
func (l labRow) secretNames() []string {
	var names []string
	if l.secrets != "" {
		json.Unmarshal([]byte(l.secrets), &names)
	}
	return names
}

// specSecrets is a sandbox's keys as its machine gets them: each one's
// value, placeholder and websites. A key since deleted, or one that doesn't
// open, is left out.
func (s *Server) specSecrets(sessionID string, names []string) []proto.LabSecret {
	if len(names) == 0 || s.vault == nil {
		return nil
	}
	var owner string
	if s.db.QueryRow(`SELECT owner_id FROM lab_sessions WHERE id = ?`, sessionID).Scan(&owner) != nil {
		return nil
	}
	rows, err := s.db.Query(`SELECT id, name, value, hosts FROM sandbox_secrets WHERE owner_id = ? AND name = ANY(string_to_array(?, ','))`,
		owner, strings.Join(names, ","))
	if err != nil {
		log.Printf("sandboxes: %s's keys: %v", sessionID, err)
		return nil
	}
	defer rows.Close()
	var out []proto.LabSecret
	for rows.Next() {
		var id, name, sealed, hosts string
		if rows.Scan(&id, &name, &sealed, &hosts) != nil {
			continue
		}
		val, err := s.vault.open(id, sealed)
		if err != nil {
			log.Printf("sandboxes: %s's key %s: %v", sessionID, name, err)
			continue
		}
		k := proto.LabSecret{Name: name, Placeholder: s.vault.placeholderFor(sessionID, name), Value: val}
		json.Unmarshal([]byte(hosts), &k.Hosts)
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b proto.LabSecret) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// withSecretHosts is a sandbox's internet list with its keys' websites added.
func withSecretHosts(allow []string, keys []proto.LabSecret) []string {
	out := slices.Clone(allow)
	for _, k := range keys {
		for _, h := range k.Hosts {
			if !slices.Contains(out, h) && !proto.InternetAllows(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// secretMachines counts the online machines that may run org's sandboxes
// and add their keys.
func (s *Server) secretMachines(org string) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM machines WHERE role = ? AND labs AND sandboxes AND sandbox_trusted AND sandbox_secrets AND status = 'online'
  AND (org_id IS NULL OR org_id = ?)`, proto.RoleLabs, org).Scan(&n)
	return n
}

// --- the Sandbox API

// handleSandboxSecretList: GET /sandbox/v1/secrets.
func (s *Server) handleSandboxSecretList(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	list, err := s.sandboxSecretsList(c.user)
	if err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"secrets": list})
}

// handleSandboxSecretPut: PUT /sandbox/v1/secrets/{name}.
func (s *Server) handleSandboxSecretPut(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	var req sandboxSecretReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		labFail(w, 400, "invalid_request", `the body is {"value": "...", "hosts": ["api.openai.com"]}`)
		return
	}
	v, created, f := s.putSandboxSecret(c.user, r.PathValue("name"), req)
	if f != nil {
		labFail(w, f.status, f.code, f.msg)
		return
	}
	status := 200
	if created {
		status = 201
	}
	writeJSON(w, status, v)
}

// handleSandboxSecretDelete: DELETE /sandbox/v1/secrets/{name}.
func (s *Server) handleSandboxSecretDelete(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	if !s.deleteSandboxSecret(c.user, r.PathValue("name")) {
		labFail(w, 404, "not_found", "you keep no key named "+r.PathValue("name"))
		return
	}
	writeJSON(w, 200, map[string]string{"deleted": r.PathValue("name")})
}

// --- the dashboard

// handleListMySandboxSecrets: GET /api/v1/sandbox-secrets.
func (s *Server) handleListMySandboxSecrets(w http.ResponseWriter, r *http.Request, u account) {
	list, err := s.sandboxSecretsList(u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"secrets": list})
}

// handlePutMySandboxSecret: PUT /api/v1/sandbox-secrets/{name}.
func (s *Server) handlePutMySandboxSecret(w http.ResponseWriter, r *http.Request, u account) {
	var req sandboxSecretReq
	if !readJSON(w, r, &req) {
		return
	}
	v, _, f := s.putSandboxSecret(u.ID, r.PathValue("name"), req)
	if f != nil {
		fail(w, f.status, f.msg)
		return
	}
	log.Printf("web: %s set the sandbox key %s", u.Email, v.Name)
	writeJSON(w, 200, v)
}

// handleDeleteMySandboxSecret: DELETE /api/v1/sandbox-secrets/{name}.
func (s *Server) handleDeleteMySandboxSecret(w http.ResponseWriter, r *http.Request, u account) {
	if !s.deleteSandboxSecret(u.ID, r.PathValue("name")) {
		fail(w, 404, "you keep no key named "+r.PathValue("name"))
		return
	}
	writeJSON(w, 200, map[string]string{"deleted": r.PathValue("name")})
}
