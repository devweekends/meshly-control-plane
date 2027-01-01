package cp

import (
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Signing in a terminal in the browser (decision 0034), as Claude Code and
// GitHub's CLI do it: `meshly login` and `meshly join` ask for a short code,
// open the browser on /activate (or print the address, for a server with no
// screen), and wait. The person signs in there as usual (password, Google,
// GitHub), sees what is asking and presses Allow. The terminal then gets what
// it asked for, once: a session for `meshly login`, a machine's join key for
// `meshly join`. Nothing secret is copied by hand, and accounts with no
// password can sign in a terminal too.
//
// The device code is the terminal's secret (only its hash is kept); the user
// code is what a person reads and types, so it is short, has no letters that
// look alike, and lives for deviceTTL. A request nobody answers is forgotten.

const (
	deviceTTL      = 10 * time.Minute
	devicePollMS   = 5000 // how often the terminal may ask, in ms
	devicePerIP    = 20   // requests waiting from one address at once
	devicePurposes = "login join"
)

// userCodeLetters: no vowels (no words), no 0/O or 1/I look-alikes.
const userCodeLetters = "BCDFGHJKLMNPQRSTVWXZ23456789"

func newUserCode() string {
	b := make([]byte, 8)
	rand.Read(b)
	out := make([]byte, 0, 9)
	for i, x := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, userCodeLetters[int(x)%len(userCodeLetters)])
	}
	return string(out)
}

// normalCode accepts a code as people type it: any case, with or without the dash.
func normalCode(c string) string {
	c = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(c))
	if len(c) != 8 {
		return ""
	}
	return c[:4] + "-" + c[4:]
}

// deviceRequest is what is asking, as the approval page shows it.
type deviceRequest struct {
	Code     string `json:"code"`
	Purpose  string `json:"purpose"` // login or join
	Name     string `json:"name,omitempty"`
	CPUMilli int    `json:"cpu_milli,omitempty"`
	MemMB    int    `json:"mem_mb,omitempty"`
	OS       string `json:"os,omitempty"`
	IP       string `json:"ip"`
	Created  int64  `json:"created"`
	Expires  int64  `json:"expires"`
}

// handleDeviceStart: the terminal asks for a code. No account yet.
func (s *Server) handleDeviceStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Purpose  string `json:"purpose"`
		Name     string `json:"name"`
		CPUMilli int    `json:"cpu_milli"`
		MemMB    int    `json:"mem_mb"`
		OS       string `json:"os"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Name, req.OS = strings.TrimSpace(req.Name), strings.TrimSpace(req.OS)
	switch {
	case req.Purpose != "login" && req.Purpose != "join":
		fail(w, 400, "purpose: login or join")
		return
	case req.Purpose == "join" && !plainText(req.Name, 60):
		fail(w, 400, "name the machine (up to 60 characters)")
		return
	case !plainText(req.OS, 60) && req.OS != "":
		fail(w, 400, "os: up to 60 characters")
		return
	}
	now, ip := nowMS(), s.clientIP(r)
	s.db.Exec(`DELETE FROM device_logins WHERE expires_at < ?`, now)
	var waiting int
	s.db.QueryRow(`SELECT COUNT(*) FROM device_logins WHERE ip = ?`, ip).Scan(&waiting)
	if waiting >= devicePerIP {
		fail(w, 429, "too many sign-ins waiting from this address: finish or wait for one")
		return
	}
	device, code := newSecret()+newSecret(), newUserCode()
	if _, err := s.db.Exec(`INSERT INTO device_logins(device_hash, user_code, purpose, name, cpu_milli, mem_mb, os, ip, created_at, expires_at)
VALUES (?,?,?,?,?,?,?,?,?,?)`, hashToken(device), code, req.Purpose, req.Name, req.CPUMilli, req.MemMB, req.OS, ip, now, now+deviceTTL.Milliseconds()); err != nil {
		fail(w, 500, err.Error())
		return
	}
	page := s.dashboardURL() + "/activate"
	writeJSON(w, 200, map[string]any{"device_code": device, "user_code": code, "verification_uri": page,
		"verification_uri_complete": page + "?code=" + url.QueryEscape(code),
		"interval":                  devicePollMS / 1000, "expires_in": int(deviceTTL.Seconds())})
}

// handleDevicePoll: the terminal asks whether it was allowed. What it asked
// for is handed over once; the request is then gone.
func (s *Server) handleDevicePoll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	var state, result string
	var expires int64
	err := s.db.QueryRow(`SELECT state, result, expires_at FROM device_logins WHERE device_hash = ?`, hashToken(req.DeviceCode)).Scan(&state, &result, &expires)
	switch {
	case err != nil || expires < nowMS():
		writeJSON(w, 200, map[string]string{"status": "expired"})
		return
	case state == "pending" || state == "denied":
		writeJSON(w, 200, map[string]string{"status": state})
		return
	}
	// Taken once: a second poll with the same code finds nothing.
	res, err := s.db.Exec(`DELETE FROM device_logins WHERE device_hash = ? AND state = 'allowed'`, hashToken(req.DeviceCode))
	if n, _ := res.RowsAffected(); err != nil || n != 1 {
		writeJSON(w, 200, map[string]string{"status": "expired"})
		return
	}
	var out map[string]any
	json.Unmarshal([]byte(result), &out)
	out["status"] = "allowed"
	writeJSON(w, 200, out)
}

// deviceOf finds a waiting request by the code a person typed.
func (s *Server) deviceOf(code string) (deviceRequest, string, bool) {
	var d deviceRequest
	var state string
	d.Code = normalCode(code)
	err := s.db.QueryRow(`SELECT purpose, name, cpu_milli, mem_mb, os, ip, created_at, expires_at, state FROM device_logins WHERE user_code = ?`, d.Code).
		Scan(&d.Purpose, &d.Name, &d.CPUMilli, &d.MemMB, &d.OS, &d.IP, &d.Created, &d.Expires, &state)
	if err != nil || d.Expires < nowMS() {
		return d, "", false
	}
	return d, state, true
}

// handleDeviceShow: the approval page shows what is asking.
func (s *Server) handleDeviceShow(w http.ResponseWriter, r *http.Request, u account) {
	d, state, ok := s.deviceOf(r.PathValue("code"))
	if !ok || state != "pending" {
		fail(w, 404, "no sign-in is waiting for this code: it may have expired (10 minutes) or been answered. Run the command again for a new one.")
		return
	}
	writeJSON(w, 200, d)
}

// handleDeviceAnswer: Allow or Deny, by the person signed in.
func (s *Server) handleDeviceAnswer(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Allow bool `json:"allow"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	d, state, ok := s.deviceOf(r.PathValue("code"))
	if !ok || state != "pending" {
		fail(w, 404, "no sign-in is waiting for this code: it may have expired or been answered")
		return
	}
	if !req.Allow {
		s.db.Exec(`UPDATE device_logins SET state = 'denied' WHERE user_code = ? AND state = 'pending'`, d.Code)
		log.Printf("device: %s denied %s from %s", u.Email, d.Purpose, d.IP)
		writeJSON(w, 200, map[string]string{"status": "denied"})
		return
	}
	result := map[string]any{"server": s.publicURL(), "email": u.Email}
	switch d.Purpose {
	case "login":
		result["token"] = s.newSessionFrom(u.ID, "cli", d.IP, "")
		// The CLI's own address and terminal, not the browser that allowed it.
		allowedFrom := s.trustedIP(r)
		if allowedFrom == "" {
			allowedFrom = "an unknown address"
		}
		s.logSecurity(nil, secEvent{UserID: u.ID, Kind: evSignin, Method: "cli", Client: "cli", IP: d.IP,
			Detail: "allowed in a browser from " + allowedFrom})
		result["org_name"] = u.OrgName
	case "join":
		key, code, err := s.joinKeyFor(u, d)
		if err != nil {
			fail(w, code, err.Error())
			return
		}
		result["key"] = key
	}
	b, _ := json.Marshal(result)
	res, err := s.db.Exec(`UPDATE device_logins SET state = 'allowed', result = ?, user_id = ? WHERE user_code = ? AND state = 'pending'`, string(b), u.ID, d.Code)
	if n, _ := res.RowsAffected(); err != nil || n != 1 {
		fail(w, 409, "this sign-in was answered meanwhile")
		return
	}
	log.Printf("device: %s allowed %s %q from %s", u.Email, d.Purpose, d.Name, d.IP)
	writeJSON(w, 200, map[string]string{"status": "allowed"})
}

// joinKeyFor is what a machine joins with, for the person who allowed it: in
// the community a new promise and its one-time key; in an organization their
// own server key, which only its admin and the members who bring servers have.
func (s *Server) joinKeyFor(u account, d deviceRequest) (string, int, error) {
	if u.OrgID != "" {
		if u.OrgRole != orgAdmin && u.OrgRole != orgMaintainer {
			return "", 403, errorString("in an organization, only its admin and the members who bring servers can add one")
		}
		v, err := s.serverKeyOf(u, false)
		if err != nil {
			return "", 500, err
		}
		return v.ServerKey, 200, nil
	}
	_, j, code, err := s.promiseCapacity(u, "", d.Name, d.CPUMilli, d.MemMB)
	if err != nil {
		return "", code, err
	}
	return j.Key, 200, nil
}

type errorString string

func (e errorString) Error() string { return string(e) }

//go:embed install.sh
var installScript string

// handleInstallScript serves the one-line installer with this control plane's
// address in it: curl -fsSL <server>/install.sh | sudo sh.
func (s *Server) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	//  out: a copy checked out with Windows line endings must still run in sh.
	io.WriteString(w, strings.ReplaceAll(strings.ReplaceAll(installScript, "", ""), "__SERVER__", s.publicURL()))
}
