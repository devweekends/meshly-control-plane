package cp

// Agent sandboxes (decision 0046, contracts/sandbox-api.yaml): throw-away
// microVMs for an AI agent's small jobs. A person makes a sandbox key on the
// dashboard's Sandboxes page; their code calls the Sandbox API with it to
// start a sandbox from a template, run commands in it (their output streams
// back as it comes), send files in and fetch files out, and end it.
//
// A sandbox is a lab session of kind 'sandbox' (labs.go) with one machine, so
// it is placed, kept, reaped and billed as lab sessions are; it differs in
// what follows:
//
//   - It runs only on a lab machine the platform's admin trusts with
//     sandboxes (machines.sandbox_trusted) and whose guest agent answers the
//     sandbox ops (machines.sandboxes): people's code and files never land
//     on a stranger's laptop, whose owner is root.
//   - It has no network unless its caller gives it websites to reach
//     (internet.allow, decision 0049): then its machine's filter lets it
//     reach just those, on the web's ports, and nothing on the machine's own
//     network. Only a machine whose owner allows it (meshly labs internet on)
//     runs sandboxes with internet. Packages come with its template; a custom
//     template's packages and build script install once, when the agent makes
//     the template, with the internet.
//   - Its time (timeout_seconds) starts when it is ready, and it never stops
//     idle: it ends when its time is up, or when its caller ends it. Its
//     caller may pause it instead (sandboxpause.go, decision 0061): its
//     machine saves its memory and disk and switches it off, and a resume
//     carries on where it was, on the same machine; with on_timeout "pause",
//     its time running out pauses it too.
//   - Runs, files and lists go through the agent's tunnel straight to the
//     guest agent (labguest's run, write, read and list); before a sandbox
//     is ready, its agent sets its clock and gives it fresh randomness
//     (labguest's init).
//   - The person whose key made it pays for it on community machines, as for
//     an app (a unit a minute per 256 MB or quarter core, whichever is more;
//     decision 0052), from the moment it is ready; on their organization's
//     own trusted servers, nobody pays.

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/devweekends/meshly-control-plane/pkg/labguest"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	sandboxKeyPrefix      = "sbk_"
	sandboxIDPrefix       = "sbx_"
	sandboxMaxKeys        = 20  // live keys per person
	sandboxMaxLive        = 20  // sandboxes starting or running per person
	sandboxDefaultSecs    = 300 // a sandbox's time once ready, unless it says
	sandboxMinSecs        = 10
	sandboxMaxSecs        = 86400
	sandboxStartAllowance = 20 * time.Minute // a sandbox still starting after this failed
	sandboxRunDefaultSecs = 60
	sandboxMaxUpload      = 100 << 20
	sandboxMaxOutput      = 1 << 20 // an exec's JSON answer keeps the last MiB of each stream
	sandboxMaxStdin       = 10 << 20
	sandboxKeepalive      = 10 * time.Second // what an exec sends while nothing else comes, so proxies don't cut it
	sandboxListKeep       = 24 * time.Hour   // how long the list still shows an ended sandbox
	sandboxDefaultMem     = 512
)

var (
	sandboxMemSizes = []int{512, 1024, 2048, 4096}
	sandboxEnvRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	sandboxMetaRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// sandboxTemplate is a built-in template: an image, with packages and a
// build script that install when a machine makes it, and a setup that runs
// before its snapshot is taken. A sandbox gets its memory and CPUs unless it
// asks for others, and never less memory than its least.
type sandboxTemplate struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind,omitempty"` // built-in (in the list of all, GET /templates)
	Description string   `json:"description"`
	Image       string   `json:"image"`
	Packages    []string `json:"packages,omitempty"`
	MemoryMB    int      `json:"memory_mb"`
	MinMemoryMB int      `json:"min_memory_mb,omitempty"`
	CPUs        float64  `json:"cpus"`
	Build       string   `json:"-"`
	Setup       string   `json:"-"`
	// One of a person's, from a Dockerfile (sandboxtemplates.go, decision
	// 0065): its version's id, Dockerfile and files, and the machines that
	// built it.
	id, dockerfile, machines string
	files                    map[string]string
}

// sandboxSetup runs in every template before its snapshot is taken.
const sandboxSetup = "mkdir -p " + labguest.WorkDir + "\n"

// sandboxPlaywright is the browser template's Playwright, pinned: the
// template is made the same on every machine, and its key changes only
// when this does.
const sandboxPlaywright = "1.66.1"

// sandboxBrowserBuild installs Playwright for Python and its Chromium, with
// the system libraries and fonts Chromium needs, in /ms-playwright (where
// root's Playwright finds it too), and a chromium command for quick
// screenshots and PDFs. Commands run as root in a sandbox, and the sandbox
// is its own VM: Chromium's own sandbox is off (--no-sandbox; Playwright
// turns it off as root by itself).
//
// The chromium command is Playwright's headless shell, the build Playwright
// itself runs without a window. Full Chromium, run by itself, asks Google's
// services for updates and the time again and again, which a sandbox's
// filter only turns away, filling the names it shows as turned away; and its
// first screenshot in a sandbox took 14 to 31 s, the shell's 3 to 6
// (measured 2026-12-25).
const sandboxBrowserBuild = `set -e
pip3 install --no-cache-dir --break-system-packages --root-user-action=ignore playwright==` + sandboxPlaywright + `
PLAYWRIGHT_BROWSERS_PATH=/ms-playwright python3 -m playwright install --with-deps chromium
rm -rf /var/lib/apt/lists/* /root/.cache/pip
chmod -R a+rX /ms-playwright
mkdir -p /root/.cache && ln -sfn /ms-playwright /root/.cache/ms-playwright
cat > /usr/local/bin/chromium <<'EOF'
#!/bin/sh
# Chromium for screenshots, PDFs and a page's HTML (--screenshot,
# --print-to-pdf, --dump-dom): Playwright's headless shell, the build
# Playwright runs without a window. It makes no calls of its own (full
# Chromium asks Google's services for updates and the time, which a
# sandbox's filter only turns away) and starts sooner. The sandbox is its
# own VM: Chromium's own sandbox is off.
for c in /ms-playwright/chromium_headless_shell-*/chrome-*/chrome-headless-shell; do
  [ -x "$c" ] && exec "$c" --no-sandbox "$@"
done
echo "chromium: not found in /ms-playwright" >&2
exit 127
EOF
chmod 755 /usr/local/bin/chromium
`

// sandboxBrowserSetup opens a page once before the snapshot, so Chromium's
// files are in the snapshot's page cache and the first launch is quick.
const sandboxBrowserSetup = `cat > /tmp/warm.py <<'EOF'
from playwright.sync_api import sync_playwright
with sync_playwright() as p:
    b = p.chromium.launch()
    page = b.new_page()
    page.set_content("<h1>ready</h1>")
    page.screenshot(path="/tmp/warm.png")
    b.close()
EOF
timeout 120 python3 /tmp/warm.py >/dev/null 2>&1 || true
rm -f /tmp/warm.py /tmp/warm.png
`

var sandboxTemplates = []sandboxTemplate{
	{
		Name:        "base",
		Description: "Ubuntu 24.04 with bash, Python 3, git, curl, jq, sqlite3 and the usual command-line tools",
		Image:       "docker.io/library/ubuntu:24.04",
		Packages:    []string{"ca-certificates", "curl", "git", "jq", "less", "nano", "procps", "python3", "python3-pip", "python3-venv", "sqlite3", "tree", "unzip", "wget", "zip", "file"},
		MemoryMB:    sandboxDefaultMem, CPUs: 1,
	},
	{
		Name:        "python",
		Description: "Python 3.12 with numpy, pandas, matplotlib, seaborn, scipy, scikit-learn, requests, pillow, openpyxl, beautifulsoup4 and sympy",
		Image:       "docker.io/library/python:3.12-slim",
		Packages:    []string{"ca-certificates", "git", "curl", "jq", "procps", "fonts-dejavu-core"},
		MemoryMB:    sandboxDefaultMem, CPUs: 1,
		Build: "pip install --no-cache-dir numpy pandas matplotlib seaborn scipy scikit-learn requests pillow openpyxl beautifulsoup4 lxml sympy tabulate\n",
		// Imported once, so the snapshot holds their files in its page cache
		// and matplotlib's font cache is made.
		Setup: "MPLBACKEND=Agg python -c 'import numpy, pandas, matplotlib.pyplot, seaborn, scipy, sklearn' >/dev/null 2>&1 || true\n",
	},
	{
		Name:        "node",
		Description: "Node.js 22 with npm, TypeScript and tsx",
		Image:       "docker.io/library/node:22-slim",
		Packages:    []string{"ca-certificates", "git", "curl", "jq", "procps", "python3"},
		MemoryMB:    sandboxDefaultMem, CPUs: 1,
		Build: "npm install -g typescript tsx && npm cache clean --force\n",
	},
	{
		Name:        "browser",
		Description: "Chromium with Playwright for Python " + sandboxPlaywright + " on Ubuntu 24.04: screenshots, PDFs and tests of web pages; with the internet, real websites",
		Image:       "docker.io/library/ubuntu:24.04",
		// libatomic1: Playwright's own Node.js, which installs Chromium and
		// drives it, needs it, and Ubuntu's image lacks it (seen 2026-12-25).
		Packages: []string{"ca-certificates", "curl", "git", "jq", "less", "nano", "procps", "python3", "python3-pip", "python3-venv", "tree", "unzip", "wget", "file", "libatomic1"},
		MemoryMB: 2048, MinMemoryMB: 1024, CPUs: 2,
		Build: sandboxBrowserBuild,
		Setup: sandboxBrowserSetup,
	},
}

func sandboxTemplateNamed(name string) (sandboxTemplate, bool) {
	for _, t := range sandboxTemplates {
		if t.Name == name {
			return t, true
		}
	}
	return sandboxTemplate{}, false
}

// sandboxMachine is the machine a sandbox runs: the same name for all, so
// every sandbox of one template, memory and CPUs restores one snapshot. It
// has a network card from its template on (NIC), so that any sandbox can be
// given the internet (decision 0049); unconnected, it reaches nothing. And
// spare disks, so that any sandbox can be given volumes (decision 0066).
func sandboxMachine(image string, packages []string, build, setup string, mem int, cpus float64) proto.LabMachineSpec {
	return proto.LabMachineSpec{Name: "sandbox", Main: true, Image: image, Packages: packages, Build: build,
		Setup: sandboxSetup + setup, MemMB: mem, CPUs: cpus, NIC: true, VolumeSlots: proto.LabVolumeSlotsMax}
}

// sandboxWarm is what a trusted machine makes ahead of time: the built-in
// templates at their own sizes.
func sandboxWarm() []proto.LabMachineSpec {
	out := make([]proto.LabMachineSpec, 0, len(sandboxTemplates))
	for _, t := range sandboxTemplates {
		out = append(out, sandboxMachine(t.Image, t.Packages, t.Build, t.Setup, t.MemoryMB, t.CPUs))
	}
	return out
}

// desiredSandboxTemplates: the templates a machine makes ahead, if it runs sandboxes.
func (s *Server) desiredSandboxTemplates(machineID string) []proto.LabMachineSpec {
	var ok bool
	s.db.QueryRow(`SELECT role = ? AND labs AND sandboxes AND sandbox_trusted FROM machines WHERE id = ?`, proto.RoleLabs, machineID).Scan(&ok)
	if !ok {
		return nil
	}
	return sandboxWarm()
}

// --- keys

type sandboxCaller struct {
	keyHash, prefix, user, org string
}

// sandboxAuth checks the request's sandbox key.
func (s *Server) sandboxAuth(w http.ResponseWriter, r *http.Request) (sandboxCaller, bool) {
	k := bearer(r)
	var c sandboxCaller
	if strings.HasPrefix(k, sandboxKeyPrefix) && len(k) < 200 {
		var used int64
		err := s.db.QueryRow(`SELECT k.key_hash, k.prefix, k.user_id, COALESCE(u.org_id, ''), k.last_used_at FROM sandbox_keys k
JOIN users u ON u.id = k.user_id WHERE k.key_hash = ? AND k.revoked_at = 0 AND u.suspended_at = 0`, hashToken(k)).Scan(&c.keyHash, &c.prefix, &c.user, &c.org, &used)
		if err == nil {
			if now := nowMS(); now-used > time.Minute.Milliseconds() {
				s.db.Exec(`UPDATE sandbox_keys SET last_used_at = ? WHERE key_hash = ?`, now, c.keyHash)
			}
			return c, true
		}
	}
	labFail(w, http.StatusUnauthorized, "unauthorized", "a valid sandbox key is needed (Authorization: Bearer sbk_...): make one on the dashboard's Sandboxes page")
	return c, false
}

type sandboxKeyView struct {
	Prefix   string `json:"prefix"`
	Name     string `json:"name"`
	Created  int64  `json:"created"`
	LastUsed int64  `json:"last_used,omitempty"`
	Key      string `json:"key,omitempty"` // only when it is made: it is never shown again
}

func (s *Server) handleListSandboxKeys(w http.ResponseWriter, r *http.Request, u account) {
	rows, err := s.db.Query(`SELECT prefix, name, created_at, last_used_at FROM sandbox_keys WHERE user_id = ? AND revoked_at = 0 ORDER BY created_at`, u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []sandboxKeyView{}
	for rows.Next() {
		var k sandboxKeyView
		rows.Scan(&k.Prefix, &k.Name, &k.Created, &k.LastUsed)
		out = append(out, k)
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleCreateSandboxKey(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Name = strings.TrimSpace(req.Name); req.Name == "" || len(req.Name) > 80 {
		fail(w, 400, "give the key a name of up to 80 characters, such as the app that will use it")
		return
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM sandbox_keys WHERE user_id = ? AND revoked_at = 0`, u.ID).Scan(&n)
	if n >= sandboxMaxKeys {
		fail(w, 409, fmt.Sprintf("you have %d sandbox keys, the most you may have: delete one you no longer use first", n))
		return
	}
	key := sandboxKeyPrefix + newSecret()
	k := sandboxKeyView{Prefix: key[:16], Name: req.Name, Created: nowMS(), Key: key}
	if _, err := s.db.Exec(`INSERT INTO sandbox_keys(key_hash, prefix, user_id, name, created_at) VALUES (?,?,?,?,?)`,
		hashToken(key), k.Prefix, u.ID, k.Name, k.Created); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 201, k)
}

// handleRevokeSandboxKey stops a key working at once. The sandboxes it
// started go on until they end: the dashboard can end them.
func (s *Server) handleRevokeSandboxKey(w http.ResponseWriter, r *http.Request, u account) {
	res, err := s.db.Exec(`UPDATE sandbox_keys SET revoked_at = ? WHERE prefix = ? AND user_id = ? AND revoked_at = 0`, nowMS(), r.PathValue("prefix"), u.ID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 404, "no such key")
		return
	}
	w.WriteHeader(204)
}

// --- sandboxes

type sandboxView struct {
	ID             string            `json:"id"`
	Template       string            `json:"template"` // a built-in template's name, one of the person's as name:version (decision 0065), or custom
	Image          string            `json:"image"`
	State          string            `json:"state"` // starting, running, pausing, paused, ended or failed
	Progress       *labProgress      `json:"progress,omitempty"`
	EndReason      string            `json:"end_reason,omitempty"` // ended: deleted, timeout, no_credits or paused_too_long
	MemoryMB       int               `json:"memory_mb"`
	CPUs           float64           `json:"cpus"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	OnTimeout      string            `json:"on_timeout"` // end, or pause (decision 0061)
	CreatedAt      string            `json:"created_at"`
	ExpiresAt      string            `json:"expires_at,omitempty"` // running: when its time runs out; paused: when it ends unless resumed
	PausedAt       string            `json:"paused_at,omitempty"`  // pausing or paused: since when
	PausedMB       int               `json:"paused_mb,omitempty"`  // paused: the memory it saved, which is billed as a snapshot
	EndedAt        string            `json:"ended_at,omitempty"`
	Error          string            `json:"error,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	Internet       *sandboxNetView   `json:"internet,omitempty"` // none: it has no network
	Previews       []sandboxPreview  `json:"previews,omitempty"` // its shared ports' links (decision 0062)
	Secrets        []string          `json:"secrets,omitempty"`  // its API keys' names (decision 0063)
	Key            string            `json:"key,omitempty"`      // the dashboard's list: the prefix of the key that made it
	Credits        float64           `json:"credits,omitempty"`  // the dashboard's list: what it has cost so far

	// OutgoingAddress: its internet leaves from this fixed address, its
	// gateway's (decision 0064); none: from its machine's.
	OutgoingAddress string `json:"outgoing_address,omitempty"`
	// Volumes: the person's volumes it has, and where (decision 0066).
	Volumes []sandboxVolumeRef `json:"volumes,omitempty"`
	// OnMachineLoss: what losing its machine does to it, fail or restart
	// (start again on another machine); Restarts: how often it did
	// (decision 0067).
	OnMachineLoss string `json:"on_machine_loss"`
	Restarts      int    `json:"restarts,omitempty"`
}

// sandboxNetView is a sandbox's internet (decision 0049): the websites it may
// reach, and the last names its machine's filter turned away, newest last.
type sandboxNetView struct {
	Allow   []string `json:"allow"`
	Blocked []string `json:"blocked,omitempty"`
}

type sandboxRow struct {
	labRow
	owner, keyPrefix, metadata string
	timeout                    int
	ended                      int64
	netBlocked                 string
	stopping                   bool   // paused, and its machine hasn't said it saved it yet: pausing
	onTimeout                  string // end, or pause (decision 0061)
	pausedMB                   int
	outgoing                   string // its gateway's address, with egress (decision 0064)
}

const sandboxCols = labCols + `, owner_id, key_prefix, metadata, timeout_seconds, ended_at, net_blocked, stopping, on_timeout, paused_mb,
  COALESCE((SELECT g.egress_ip FROM vps_networks n JOIN gateways g ON g.id = n.gateway_id
    WHERE lab_sessions.egress_token <> '' AND n.owner = ` + labNetOwner + `), '')`

func scanSandbox(row interface{ Scan(...any) error }) (sandboxRow, error) {
	var b sandboxRow
	l := &b.labRow
	err := row.Scan(&l.id, &l.org, &l.learner, &l.slug, &l.version, &l.spec, &l.state, &l.power, &l.progress, &l.errMsg,
		&l.machine, &l.generation, &l.created, &l.expires, &l.active, &l.idle, &l.kind, &l.internet, &l.pausedAt, &l.secrets, &l.egress, &l.volumes,
		&l.onLoss, &l.restarts, &b.owner, &b.keyPrefix, &b.metadata, &b.timeout, &b.ended, &b.netBlocked, &b.stopping, &b.onTimeout, &b.pausedMB, &b.outgoing)
	return b, err
}

func (b sandboxRow) view() sandboxView {
	v := sandboxView{ID: b.id, Template: b.slug, TimeoutSeconds: b.timeout, OnTimeout: b.onTimeout, CreatedAt: rfc3339(b.created), Error: b.errMsg,
		OnMachineLoss: orElse(b.onLoss, "fail"), Restarts: b.restarts}
	if ms := b.machines(); len(ms) == 1 {
		v.Image, v.MemoryMB, v.CPUs = ms[0].Image, ms[0].MemMB, ms[0].CPUs
	}
	switch b.state {
	case "starting":
		v.State = "starting"
		p := labProgress{Step: "queued"}
		json.Unmarshal([]byte(b.progress), &p)
		v.Progress = &p
	case "ready":
		v.State, v.ExpiresAt = "running", rfc3339(b.expires)
	case "stopped": // paused (sandboxpause.go)
		v.State, v.ExpiresAt, v.PausedAt = "paused", rfc3339(b.expires), rfc3339(b.pausedAt)
		if b.stopping {
			v.State = "pausing"
		} else {
			v.PausedMB = b.pausedMB
		}
	case "ended", "expired":
		v.State, v.EndReason = "ended", "deleted"
		switch {
		case b.state == "expired" && b.errMsg == pausedTooLongNote:
			v.EndReason = "paused_too_long"
		case b.state == "expired":
			v.EndReason = "timeout"
		case b.errMsg == noCreditsNote: // the stop at zero (billing.go)
			v.EndReason = "no_credits"
		}
	default:
		v.State = "failed"
		// A lab's words, for a custom image that can't run sandboxes.
		if strings.Contains(v.Error, `"bash": executable file not found`) {
			v.Error += ": a sandbox's image needs bash, and apt-get or dnf for its packages"
		}
	}
	if b.ended > 0 {
		v.EndedAt = rfc3339(b.ended)
	}
	if b.metadata != "" && b.metadata != "{}" {
		json.Unmarshal([]byte(b.metadata), &v.Metadata)
	}
	v.Secrets = b.secretNames()
	for _, r := range b.volumeRefs() {
		v.Volumes = append(v.Volumes, sandboxVolumeRef{Name: r.Name, Path: r.Path})
	}
	if b.egress != "" {
		v.OutgoingAddress = orElse(b.outgoing, "its gateway's")
	}
	if allow := b.internetAllow(); allow != nil {
		v.Internet = &sandboxNetView{Allow: allow}
		if b.netBlocked != "" {
			json.Unmarshal([]byte(b.netBlocked), &v.Internet.Blocked)
		}
	}
	return v
}

// sandboxViewOf is b's view with its previews' links (decision 0062).
func (s *Server) sandboxViewOf(b sandboxRow) sandboxView {
	v := b.view()
	v.Previews = s.previewsOf(b.id)[b.id]
	return v
}

func newSandboxID() string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 20)
	rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return sandboxIDPrefix + string(b)
}

// sandboxOf loads one of the caller's sandboxes, answering 404 itself.
func (s *Server) sandboxOf(w http.ResponseWriter, owner, id string) (sandboxRow, bool) {
	b, err := scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ? AND kind = 'sandbox' AND owner_id = ?`, id, owner))
	if err != nil {
		labFail(w, http.StatusNotFound, "not_found", "no such sandbox")
		return b, false
	}
	return b, true
}

// keySandbox is the sandbox a request with a sandbox key names in its path,
// if the key's owner has it; otherwise it has answered itself.
func (s *Server) keySandbox(w http.ResponseWriter, r *http.Request) (sandboxRow, bool) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return sandboxRow{}, false
	}
	return s.sandboxOf(w, c.user, r.PathValue("id"))
}

// sandboxRunning answers 410 or 409 itself unless the sandbox is running.
func sandboxRunning(w http.ResponseWriter, b sandboxRow) bool {
	switch {
	case b.state == "starting":
		labFail(w, http.StatusConflict, "not_ready", "the sandbox is still starting")
	case b.state == "stopped":
		labFail(w, http.StatusConflict, "paused", "the sandbox is paused: resume it first (POST /sandbox/v1/sandboxes/"+b.id+"/resume)")
	case b.state != "ready":
		labFail(w, http.StatusGone, "gone", "the sandbox has "+map[bool]string{true: "failed", false: "ended"}[b.state == "failed"])
	default:
		return true
	}
	return false
}

type sandboxCreateReq struct {
	Template       string            `json:"template"`
	Image          string            `json:"image"`
	Packages       []string          `json:"packages"`
	Build          string            `json:"build"`
	MemoryMB       int               `json:"memory_mb"`
	CPUs           float64           `json:"cpus"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	OnTimeout      string            `json:"on_timeout"` // end (the default), or pause (decision 0061)
	Metadata       map[string]string `json:"metadata"`
	Internet       *sandboxInternet  `json:"internet"`
	Secrets        []string          `json:"secrets"` // the person's API keys it gets (decision 0063)
	// FixedAddress: its internet leaves from its gateway's fixed address
	// (decision 0064).
	FixedAddress bool `json:"fixed_address"`
	// Volumes: the person's volumes it has, each by name, mounted at its
	// path (decision 0066).
	Volumes []sandboxVolumeRef `json:"volumes"`
	// OnMachineLoss: fail (the default) or restart, to start again on
	// another machine when its machine goes offline (decision 0067).
	OnMachineLoss string `json:"on_machine_loss"`
}

// sandboxInternet is what a sandbox may reach on the internet (decision
// 0049): websites by name (proto.CleanInternetAllow). An empty list is none.
// Left out when a sandbox is made, it is every website (decision 0081).
// true and false stand for {"allow": ["*"]} and {"allow": []}.
type sandboxInternet struct {
	Allow []string `json:"allow"`
}

func (n *sandboxInternet) UnmarshalJSON(b []byte) error {
	switch strings.TrimSpace(string(b)) {
	case "true":
		n.Allow = []string{"*"}
		return nil
	case "false":
		n.Allow = []string{}
		return nil
	}
	type plain sandboxInternet
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode((*plain)(n))
}

// sandboxPlan is a checked create: the sandbox's machine, its template's
// name, its time, what its time running out does, and the websites it may
// reach (nil: none).
type sandboxPlan struct {
	machine   proto.LabMachineSpec
	template  string
	secs      int
	onTimeout string
	allow     []string
	secrets   []string // its API keys' names (decision 0063)
	fixed     bool     // a fixed outgoing address (decision 0064)
	// netDefault: it didn't say what it may reach, so it has every website
	// (decision 0081), if a gateway can carry it.
	netDefault bool
	// One of the person's templates (decision 0065): its version's id, and
	// the machines that have it (comma-separated), tried first.
	templateID, prefer string
	volumes            []sandboxVolumeRef // its volumes (decision 0066)
	restart            bool               // it starts again elsewhere when its machine dies (decision 0067)
}

// validate checks a create and turns it into the sandbox's plan, or names
// the field that is wrong.
func (req *sandboxCreateReq) validate(own *sandboxTemplate) (p sandboxPlan, field, msg string) {
	var t sandboxTemplate
	if req.Image == "" {
		if len(req.Packages) > 0 || req.Build != "" {
			return p, "image", "packages and build make a custom template: give its image too"
		}
		name := req.Template
		if name == "" {
			name = "base"
		}
		var ok bool
		if own != nil {
			t = *own // one of the person's (ownTemplate)
		} else if t, ok = sandboxTemplateNamed(name); !ok {
			names := []string{}
			for _, t := range sandboxTemplates {
				names = append(names, t.Name)
			}
			return p, "template", "no template " + strconv.Quote(name) + ": the templates are " + strings.Join(names, ", ") + ", or give an image for a custom one"
		}
	} else if req.Template != "" && req.Template != "custom" {
		return p, "template", "give a template or an image, not both"
	}
	mem := req.MemoryMB
	if mem == 0 {
		mem = max(t.MemoryMB, sandboxDefaultMem)
	}
	if !slices.Contains(sandboxMemSizes, mem) {
		return p, "memory_mb", "memory_mb is 512, 1024, 2048 or 4096"
	}
	if mem < t.MinMemoryMB {
		return p, "memory_mb", fmt.Sprintf("the %s template needs memory_mb %d or more", t.Name, t.MinMemoryMB)
	}
	cpus := req.CPUs
	if cpus == 0 {
		cpus = max(t.CPUs, 1)
	}
	if cpus != 1 && cpus != 2 {
		return p, "cpus", "cpus is 1 or 2"
	}
	secs := req.TimeoutSeconds
	if secs == 0 {
		secs = sandboxDefaultSecs
	}
	if secs < sandboxMinSecs || secs > sandboxMaxSecs {
		return p, "timeout_seconds", fmt.Sprintf("timeout_seconds is %d to %d", sandboxMinSecs, sandboxMaxSecs)
	}
	switch req.OnTimeout {
	case "", "end":
		p.onTimeout = "end"
	case "pause":
		p.onTimeout = "pause"
	default:
		return p, "on_timeout", `on_timeout is "end" (the sandbox ends when its time runs out) or "pause" (it pauses, and a resume carries on)`
	}
	switch req.OnMachineLoss {
	case "", "fail":
	case "restart":
		p.restart = true
	default:
		return p, "on_machine_loss", `on_machine_loss is "fail" (the sandbox fails when its machine goes offline) or "restart" (it starts again on another machine, with its volumes as their newest copies left them)`
	}
	if len(req.Metadata) > 16 {
		return p, "metadata", "at most 16 metadata labels"
	}
	for k, v := range req.Metadata {
		if !sandboxMetaRe.MatchString(k) || len(v) > 512 {
			return p, "metadata", "a label's name is 1 to 64 letters, digits, _ . or -, and its value at most 512 characters"
		}
	}
	// Every website unless it says (decision 0081): a sandbox is a small
	// cloud machine, and its internet leaves only from its gateway.
	p.allow, p.netDefault = []string{"*"}, true
	if req.Internet != nil {
		allow, err := proto.CleanInternetAllow(req.Internet.Allow)
		if err != nil {
			return p, "internet", "internet.allow: " + err.Error()
		}
		p.allow, p.netDefault = allow, false
	}
	p.fixed = req.FixedAddress
	if msg := checkVolumeRefs(req.Volumes); msg != "" {
		return p, "volumes", msg
	}
	p.volumes = req.Volumes
	if len(req.Secrets) > sandboxMaxSandboxKeys {
		return p, "secrets", fmt.Sprintf("a sandbox has at most %d keys", sandboxMaxSandboxKeys)
	}
	for _, name := range req.Secrets {
		if msg := checkSecretName(name); msg != "" {
			return p, "secrets", msg
		}
		if !slices.Contains(p.secrets, name) {
			p.secrets = append(p.secrets, name)
		}
	}
	if req.Image == "" {
		p.machine, p.template, p.secs = sandboxMachine(t.Image, t.Packages, t.Build, t.Setup, mem, cpus), t.Name, secs
		p.machine.Dockerfile, p.machine.Files, p.templateID, p.prefer = t.dockerfile, t.files, t.id, t.machines
		return p, "", ""
	}
	last := req.Image[strings.LastIndex(req.Image, "/")+1:]
	if len(req.Image) > 512 || strings.HasSuffix(req.Image, ":latest") || !strings.ContainsAny(last, ":@") || strings.ContainsAny(req.Image, " \t\n") {
		return p, "image", "the image must be pinned by tag or digest, not latest (python:3.12-slim)"
	}
	if len(req.Packages) > 100 {
		return p, "packages", "at most 100 packages"
	}
	for _, pkg := range req.Packages {
		if !labPackageRe.MatchString(pkg) {
			return p, "packages", "not a package name: " + pkg
		}
	}
	if len(req.Build) > 65536 {
		return p, "build", "the build script is at most 64 KiB"
	}
	p.machine, p.template, p.secs = sandboxMachine(req.Image, req.Packages, req.Build, "", mem, cpus), "custom", secs
	return p, "", ""
}

// internetJSON is a sandbox's websites as lab_sessions.internet keeps them.
func internetJSON(allow []string) string {
	if len(allow) == 0 {
		return ""
	}
	b, _ := json.Marshal(allow)
	return string(b)
}

func (s *Server) handleSandboxCreate(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		labFail(w, 400, "invalid_request", "the body is too large")
		return
	}
	// An Idempotency-Key, when given, makes a retry answer the same sandbox.
	idem := r.Header.Get("Idempotency-Key")
	if idem != "" && (len(idem) < 8 || len(idem) > 128) {
		labFailField(w, 400, "invalid_request", "an Idempotency-Key is 8 to 128 characters", "Idempotency-Key")
		return
	}
	bodyHash := hashToken(string(body))
	if idem != "" {
		var seenHash, seenID string
		var seenStatus int
		if s.db.QueryRow(`SELECT body_hash, session_id, status FROM lab_idempotency WHERE key_hash = ? AND idem = ?`, c.keyHash, idem).
			Scan(&seenHash, &seenID, &seenStatus) == nil {
			if seenHash != bodyHash {
				labFail(w, http.StatusConflict, "conflict", "this Idempotency-Key was used with a different body")
				return
			}
			if b, err := scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ?`, seenID)); err == nil {
				writeJSON(w, seenStatus, b.view())
				return
			}
		}
	}
	var req sandboxCreateReq
	if len(strings.TrimSpace(string(body))) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(body)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			labFail(w, 400, "invalid_request", "the body is not a sandbox request: "+err.Error())
			return
		}
	}
	// One of the person's templates (decision 0065), by name or name:version.
	var own *sandboxTemplate
	if _, builtIn := sandboxTemplateNamed(req.Template); req.Image == "" && req.Template != "" && !builtIn && req.Template != "custom" {
		t, f := s.ownTemplate(c.user, req.Template)
		if f != nil {
			labFailField(w, f.status, f.code, f.msg, "template")
			return
		}
		tt := t.asTemplate()
		own = &tt
	}
	plan, field, msg := req.validate(own)
	if field != "" {
		labFailField(w, 400, "invalid_request", msg, field)
		return
	}
	machine, template, secs := plan.machine, plan.template, plan.secs
	if f := s.checkSandboxSecrets(c.user, plan.secrets); f != nil {
		labFailField(w, f.status, f.code, f.msg, "secrets")
		return
	}
	vols, keeper, f := s.pickSandboxVolumes(c.user, plan.volumes) // decision 0066
	if f != nil {
		labFailField(w, f.status, f.code, f.msg, "volumes")
		return
	}
	var live int
	s.db.QueryRow(`SELECT COUNT(*) FROM lab_sessions WHERE kind = 'sandbox' AND owner_id = ? AND state IN ('starting','ready')`, c.user).Scan(&live)
	if live >= sandboxMaxLive {
		labFail(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("you have %d sandboxes starting or running, the most you may have: end one first", live))
		return
	}
	arches, field, msg := s.labArches(r.Context(), []proto.LabMachineSpec{machine})
	if field != "" {
		labFailField(w, 400, "invalid_request", msg, "image")
		return
	}
	keys := len(plan.secrets) > 0
	internet, pause := plan.allow != nil || keys, plan.onTimeout == "pause"
	// A sandbox's internet leaves only from its owner's gateway (decisions
	// 0064 and 0081), never from its machine's connection. One that didn't
	// ask for the internet starts without it while no gateway, or no machine
	// that sends to one, can carry it; one that asked is refused.
	egress := internet || plan.fixed
	noNet := ""
	if egress && plan.netDefault && !keys && !plan.fixed {
		if gw, _ := s.readyGateway(c.org, c.user); gw == "" {
			noNet = "no internet: no Meshly gateway takes sandboxes' connections yet"
		} else if s.egressMachines(c.org) == 0 {
			noNet = "no internet: no machine that runs sandboxes can send it through Meshly's gateway yet (their agents need an update)"
		}
		if noNet != "" {
			plan.allow, internet, egress = nil, false, false
		}
	}
	if egress {
		if gw, _ := s.readyGateway(c.org, c.user); gw == "" {
			field := "internet"
			if plan.fixed {
				field = "fixed_address"
			}
			labFailField(w, http.StatusConflict, "not_supported", errEgressNotYet.Error(), field)
			return
		}
	}
	dockerfile := machine.Dockerfile != ""
	// One that starts again elsewhere, or with a volume that moves and is
	// made from its copies, needs a machine that can (decision 0067).
	copies := plan.restart || slices.ContainsFunc(vols, func(p volumePick) bool { return p.move && p.formatted })
	where, ok := s.labMachineWithRoom(machine.MemMB, c.org, arches, labNeeds{sandbox: true, internet: internet, pause: pause, secrets: keys, egress: egress,
		dockerfile: dockerfile, prefer: plan.prefer, volumes: len(vols) > 0, machine: keeper, copies: copies})
	if !ok {
		msg := "no machine that runs sandboxes (" + labCPUs(arches) + ") has room for one right now: try again in a minute"
		switch {
		case copies && s.copyMachines(c.org) == 0 && plan.restart:
			msg = `no machine can start sandboxes again elsewhere yet (it gives sandboxes volumes, and its agent is up to date): start this sandbox with on_machine_loss "fail"`
		case copies && s.copyMachines(c.org) == 0:
			msg = "a volume of this sandbox's moves to another machine, made from its copies, and no machine can do that yet (its agent needs an update): try again later"
		case keeper != "":
			msg = "the machine that keeps the volume " + vols[0].name + " can't take this sandbox right now (no room, or it can't give it what it asks for): try again in a minute, or start it without that volume"
		case s.sandboxMachines(c.org, false, false) == 0:
			msg = "no machine runs sandboxes yet: the platform's admin trusts lab machines with them (Admin, Machines)"
		case len(vols) > 0 && s.volumeMachines(c.org) == 0:
			msg = "no machine can give sandboxes volumes yet (it runs sandboxes, and its agent is up to date): start this sandbox without volumes"
		case dockerfile && s.dockerfileMachines(c.org) == 0:
			msg = "no machine can make templates from a Dockerfile yet (it runs sandboxes, and its agent is up to date): start this sandbox from a built-in template"
		case keys && s.secretMachines(c.org) == 0:
			msg = "no machine can add sandboxes' API keys yet (it gives sandboxes the internet, and its agent is up to date): start this sandbox without secrets"
		case egress && s.egressMachines(c.org) == 0:
			msg = `sandboxes reach the internet only through Meshly's gateway, and no machine that runs sandboxes can send it there yet (its agent needs an update): start this sandbox with "internet": false`
		case pause && s.sandboxMachines(c.org, internet, true) == 0:
			msg = `no machine that runs sandboxes can pause them yet (their agents need an update): start this sandbox with on_timeout "end"`
		case keys:
			msg = "no machine that adds sandboxes' API keys (" + labCPUs(arches) + ") has room for one right now: try again in a minute"
		case egress:
			msg = "no machine that sends sandboxes' internet through a gateway (" + labCPUs(arches) + ") has room for one right now: try again in a minute"
		case internet:
			msg = "no machine that gives sandboxes the internet (" + labCPUs(arches) + ") has room for one right now: try again in a minute"
		}
		labFail(w, http.StatusServiceUnavailable, "no_capacity", msg)
		return
	}
	meta := "{}"
	if len(req.Metadata) > 0 {
		b, _ := json.Marshal(req.Metadata)
		meta = string(b)
	}
	spec, _ := json.Marshal([]proto.LabMachineSpec{machine})
	id := newSandboxID()
	now := nowMS()
	tx, err := s.db.Begin()
	if err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	defer tx.Rollback()
	// On a community machine the caller pays, and a sandbox holds credits for
	// its whole time limit (decision 0052).
	var machineOrg string
	tx.QueryRow(`SELECT COALESCE(org_id, '') FROM machines WHERE id = ?`, where).Scan(&machineOrg)
	if machineOrg == "" && !s.sandboxHold(w, tx, c.user, "", machine.MemMB, int(machine.CPUs*1000), secs, now) {
		return
	}
	// A machine that lacks a person's template builds it on the sandbox's
	// first start there: that may take as long as the template's build.
	allowance := sandboxStartAllowance
	if dockerfile {
		allowance = max(allowance, sandboxTemplateBuildMax)
	}
	volsJSON, f := takeSandboxVolumes(tx, id, vols, now) // one sandbox at a time has a volume
	if f != nil {
		labFailField(w, f.status, f.code, f.msg, "volumes")
		return
	}
	onLoss := "fail"
	if plan.restart {
		onLoss = "restart"
	}
	if _, err := tx.Exec(`INSERT INTO lab_sessions(id, org_id, learner, lab_slug, payer_id, owner_id, key_prefix, spec, mem_mb, cpu_milli, arches, state, progress,
  idle_seconds, timeout_seconds, on_timeout, metadata, internet, secrets, kind, template_id, volumes, on_machine_loss, created_at, expires_at, last_active_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,'starting','{"step":"queued","percent":0}',?,?,?,?,?,?,'sandbox',?,?,?,?,?,?)`,
		id, nullStr(c.org), id, template, c.user, c.user, c.prefix, string(spec), machine.MemMB, int(machine.CPUs*1000), arches,
		secs, secs, plan.onTimeout, meta, internetJSON(plan.allow), secretsJSON(plan.secrets), plan.templateID, volsJSON, onLoss, now, now+allowance.Milliseconds(), now); err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	var gateway string
	if egress {
		if gateway, err = giveEgress(tx, id, c.org, c.user, now); err != nil {
			if errors.Is(err, errNoGateway) {
				labFailField(w, http.StatusConflict, "not_supported", errEgressNotYet.Error(), "fixed_address")
			} else {
				labFail(w, 500, "internal", err.Error())
			}
			return
		}
	}
	if err := tx.Commit(); err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	if gateway != "" {
		s.waits.wake(gatewayWait(gateway)) // it knows the sandbox before its filter asks
	}
	if idem != "" {
		s.db.Exec(`INSERT INTO lab_idempotency(key_hash, idem, body_hash, session_id, status, created_at) VALUES (?,?,?,?,?,?)
ON CONFLICT DO NOTHING`, c.keyHash, idem, bodyHash, id, 201, now)
	}
	labSessionEvent(s.db, id, "session", "info", "Started: waiting for a machine that runs sandboxes")
	if noNet != "" {
		labSessionEvent(s.db, id, "session", "warn", "Started with "+noNet+`: it gets the internet with POST /internet once one can carry it`)
	}
	s.kickAssigner()
	b, _ := scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ?`, id))
	writeJSON(w, 201, b.view())
}

// sandboxCost is what a sandbox of mem MB and cpu millicores costs on a
// community machine for secs seconds, in millicredits: a unit per 256 MB or
// quarter core, whichever is more, as its lease will bill it.
func sandboxCost(mem, cpu, secs int) int64 {
	units := max(1, (mem+unitMem-1)/unitMem, (cpu+unitCPU-1)/unitCPU)
	return int64(units) * rateMC("lab") * int64(secs) / 3600
}

// sandboxHold checks, in tx, that user's credits cover a sandbox of mem MB and
// cpu millicores for its whole time limit (secs) on top of what their other
// sandboxes on community machines could still cost (decision 0052): so one
// credit can't start twenty sandboxes that run an hour each. Their balance
// row is locked first, so creates at the same moment go one at a time: of K
// at once that the balance covers M of, exactly M start. skip is a sandbox
// not to count among the others (one whose time is changing). It answers 402
// and reports false when the credits fall short.
func (s *Server) sandboxHold(w http.ResponseWriter, tx *sql.Tx, user, skip string, mem, cpu, secs int, now int64) bool {
	var balance int64
	if err := tx.QueryRow(`SELECT balance_mc FROM credit_balances WHERE user_id = ? FOR UPDATE`, user).Scan(&balance); err != nil && err != sql.ErrNoRows {
		labFail(w, 500, "internal", err.Error())
		return false
	}
	rows, err := tx.Query(`SELECT mem_mb, cpu_milli, state, timeout_seconds, expires_at FROM lab_sessions
WHERE kind = 'sandbox' AND payer_id = ? AND id != ? AND state IN ('starting','ready')
  AND (machine_id = '' OR machine_id IN (SELECT id FROM machines WHERE org_id IS NULL))`, user, skip)
	if err != nil {
		labFail(w, 500, "internal", err.Error())
		return false
	}
	var held int64
	others := 0
	for rows.Next() {
		var m, c, timeout int
		var state string
		var expires int64
		rows.Scan(&m, &c, &state, &timeout, &expires)
		left := timeout // a starting sandbox's time starts once it is ready
		if state == "ready" {
			left = int(max(0, expires-now) / 1000)
		}
		held += sandboxCost(m, c, left)
		others++
	}
	rows.Close()
	need := sandboxCost(mem, cpu, secs)
	if balance-held >= need {
		return true
	}
	msg := fmt.Sprintf("this sandbox could cost up to %s credits (%s at %s an hour), and your account has %s",
		costWords(need), roughly(time.Duration(secs)*time.Second), costWords(need*3600/int64(max(secs, 1))), leftWords(max(balance-held, 0)))
	if others > 0 {
		msg += fmt.Sprintf(" once the time left on your %d other sandbox(es) is set aside", others)
	}
	msg += ": add credits on the dashboard's Credits page, give it a shorter timeout_seconds, or end another sandbox"
	writeJSON(w, http.StatusPaymentRequired, map[string]any{"code": "no_credits", "error": msg,
		"balance": float64(balance) / 1000, "needed": float64(need) / 1000, "add_credits_url": s.dashboardURL() + "/credits"})
	return false
}

// sandboxMachines counts the online machines that may run org's sandboxes;
// with internet, those that also give them the internet; with pause, those
// that can also pause them.
func (s *Server) sandboxMachines(org string, internet, pause bool) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM machines WHERE role = ? AND labs AND sandboxes AND sandbox_trusted AND status = 'online'
  AND (org_id IS NULL OR org_id = ?) AND (sandbox_internet OR NOT ?) AND (sandbox_pause OR NOT ?)`, proto.RoleLabs, org, internet, pause).Scan(&n)
	return n
}

func (s *Server) handleSandboxGet(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	if b, ok := s.sandboxOf(w, c.user, r.PathValue("id")); ok {
		writeJSON(w, 200, s.sandboxViewOf(b))
	}
}

// handleSandboxList: the caller's sandboxes that are starting, running or
// paused, or with ?all=1 also those that ended in the last day.
func (s *Server) handleSandboxList(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	out, err := s.sandboxesOf(c.user, r.URL.Query().Get("all") == "1", false)
	if err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"sandboxes": out})
}

func (s *Server) sandboxesOf(owner string, ended, dashboard bool) ([]sandboxView, error) {
	cond, args := ` AND state IN ('starting','ready','stopped')`, []any{owner}
	if ended {
		cond, args = ` AND (state IN ('starting','ready','stopped') OR created_at > ?)`, append(args, nowMS()-sandboxListKeep.Milliseconds())
	}
	rows, err := s.db.Query(`SELECT `+sandboxCols+` FROM lab_sessions WHERE kind = 'sandbox' AND owner_id = ?`+cond+` ORDER BY created_at DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []sandboxView{}
	var live []string // the ones whose previews show (decision 0062)
	for rows.Next() {
		b, err := scanSandbox(rows)
		if err != nil {
			return nil, err
		}
		v := b.view()
		if v.State != "ended" && v.State != "failed" {
			live = append(live, b.id)
		}
		if dashboard {
			v.Key = b.keyPrefix
			var mc int64
			s.db.QueryRow(`SELECT COALESCE(SUM(-x.delta_mc), 0) FROM credit_ledger x JOIN leases l ON l.id = x.lease_id
WHERE l.instance_id = ? AND x.user_id = ? AND x.delta_mc < 0`, b.id, owner).Scan(&mc)
			v.Credits = float64(mc) / 1000
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	previews := s.previewsOf(live...)
	for i := range out {
		out[i].Previews = previews[out[i].ID]
	}
	return out, nil
}

// endSandbox ends a sandbox now: its machine throws it away at its next
// sync (a paused one's saved memory and disk too), and its billing stops.
func (s *Server) endSandbox(b sandboxRow) error {
	if b.state != "starting" && b.state != "ready" && b.state != "stopped" {
		return nil
	}
	return s.labChange(b.labRow, `state = 'ended', ended_at = ?`, nowMS())
}

func (s *Server) handleSandboxDelete(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	b, ok := s.sandboxOf(w, c.user, r.PathValue("id"))
	if !ok {
		return
	}
	if err := s.endSandbox(b); err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	w.WriteHeader(204)
}

// handleSandboxTimeout gives a running sandbox timeout_seconds more from now
// (or, while it starts, once it is ready).
func (s *Server) handleSandboxTimeout(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.keySandbox(w, r); ok {
		s.sandboxTimeout(w, r, b)
	}
}

// handleMySandboxTimeout is the same for the dashboard: the person whose key
// made the sandbox, signed in.
func (s *Server) handleMySandboxTimeout(w http.ResponseWriter, r *http.Request, u account) {
	if b, ok := s.mySandbox(w, r, u); ok {
		s.sandboxTimeout(w, r, b)
	}
}

func (s *Server) sandboxTimeout(w http.ResponseWriter, r *http.Request, b sandboxRow) {
	var req struct {
		TimeoutSeconds int `json:"timeout_seconds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		labFail(w, 400, "invalid_request", "the body is {\"timeout_seconds\": N}")
		return
	}
	if req.TimeoutSeconds < sandboxMinSecs || req.TimeoutSeconds > sandboxMaxSecs {
		labFailField(w, 400, "invalid_request", fmt.Sprintf("timeout_seconds is %d to %d", sandboxMinSecs, sandboxMaxSecs), "timeout_seconds")
		return
	}
	if b.state != "starting" && b.state != "ready" {
		sandboxRunning(w, b)
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	defer tx.Rollback()
	// More time holds more credits, on a community machine (decision 0052).
	now := nowMS()
	var mem, cpu int
	var pays bool
	tx.QueryRow(`SELECT s.mem_mb, s.cpu_milli, CASE WHEN s.machine_id = '' THEN s.org_id IS NULL ELSE m.org_id IS NULL END
FROM lab_sessions s LEFT JOIN machines m ON m.id = s.machine_id WHERE s.id = ?`, b.id).Scan(&mem, &cpu, &pays)
	if pays && !s.sandboxHold(w, tx, b.owner, b.id, mem, cpu, req.TimeoutSeconds, now) {
		return
	}
	if b.state == "starting" {
		tx.Exec(`UPDATE lab_sessions SET timeout_seconds = ? WHERE id = ? AND state = 'starting'`, req.TimeoutSeconds, b.id)
	} else {
		tx.Exec(`UPDATE lab_sessions SET timeout_seconds = ?, expires_at = ? WHERE id = ? AND state = 'ready'`,
			req.TimeoutSeconds, now+int64(req.TimeoutSeconds)*1000, b.id)
	}
	if err := tx.Commit(); err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	b, _ = scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ?`, b.id))
	writeJSON(w, 200, s.sandboxViewOf(b))
}

// handleSandboxInternet changes the websites a sandbox may reach (decision
// 0049): {"allow": [...]}; an empty list takes its internet away. Its
// machine applies the change within seconds (one still starting gets it as
// it starts, a paused one as it resumes), and connections it has open stay. Its machine must give
// sandboxes the internet: one placed on a machine that doesn't is told to
// start a new sandbox instead.
func (s *Server) handleSandboxInternet(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.keySandbox(w, r); ok {
		s.sandboxInternet(w, r, b)
	}
}

// handleMySandboxInternet is the same for the dashboard: the person whose key
// made the sandbox, signed in.
func (s *Server) handleMySandboxInternet(w http.ResponseWriter, r *http.Request, u account) {
	if b, ok := s.mySandbox(w, r, u); ok {
		s.sandboxInternet(w, r, b)
	}
}

func (s *Server) sandboxInternet(w http.ResponseWriter, r *http.Request, b sandboxRow) {
	var req sandboxInternet
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		labFail(w, 400, "invalid_request", `the body is {"allow": ["example.com", "*.example.org"]} ({"allow": ["*"]} or true: every website); an empty list or false takes the internet away`)
		return
	}
	allow, err := proto.CleanInternetAllow(req.Allow)
	if err != nil {
		labFailField(w, 400, "invalid_request", "allow: "+err.Error(), "allow")
		return
	}
	if b.state != "starting" && b.state != "ready" && b.state != "stopped" {
		sandboxRunning(w, b)
		return
	}
	if allow != nil && b.machine != "" {
		var can bool
		s.db.QueryRow(`SELECT sandbox_internet FROM machines WHERE id = ?`, b.machine).Scan(&can)
		if !can {
			labFail(w, http.StatusConflict, "conflict", "this sandbox's machine doesn't give sandboxes the internet: start a new sandbox with internet, and it goes to one that does")
			return
		}
	}
	// A sandbox's internet leaves only from its gateway (decision 0081): one
	// made without the internet gets its token now.
	if allow != nil && b.egress == "" {
		if gw, _ := s.readyGateway(b.org, b.owner); gw == "" {
			labFailField(w, http.StatusConflict, "not_supported", errEgressNotYet.Error(), "allow")
			return
		}
		if !s.giveEgressNow(w, b) {
			return
		}
	}
	if err := s.labChange(b.labRow, `internet = ?, net_blocked = ''`, internetJSON(allow)); err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	b, _ = scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ?`, b.id))
	writeJSON(w, 200, s.sandboxViewOf(b))
}

// handleSandboxTemplates: GET /sandbox/v1/templates: the built-in ones, then
// the person's own (decision 0065).
func (s *Server) handleSandboxTemplates(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	all := []any{}
	for _, t := range sandboxTemplates {
		t.Kind = "built-in"
		all = append(all, t)
	}
	yours, err := s.sandboxTemplates(c.user)
	if err != nil {
		labFail(w, 500, "internal", err.Error())
		return
	}
	for _, t := range yours {
		all = append(all, t)
	}
	writeJSON(w, 200, map[string]any{"templates": all})
}

// sandboxStream opens a stream to a running sandbox's guest agent.
func (s *Server) sandboxStream(w http.ResponseWriter, b sandboxRow) (net.Conn, bool) {
	st, err := s.labStream(b.machine, proto.TunnelOpen{Op: proto.TunnelLab, Lab: b.id, Who: "sandbox api"})
	if err != nil {
		labFail(w, http.StatusServiceUnavailable, "unavailable", "the sandbox's machine can't be reached right now: "+err.Error())
		return nil, false
	}
	return st, true
}

// sandboxPath is where a path the caller gave is in the sandbox: a relative
// one is in /work.
func sandboxPath(p string) (string, bool) {
	if p == "" || len(p) > 4096 || strings.ContainsRune(p, 0) {
		return "", false
	}
	if !strings.HasPrefix(p, "/") {
		p = path.Join(labguest.WorkDir, p)
	}
	return path.Clean(p), true
}

// guestFail answers a sandbox op the guest agent refused, with its code.
func guestFail(w http.ResponseWriter, err error) {
	var re *labguest.ReplyError
	if errors.As(err, &re) {
		status := map[string]int{"not_found": 404, "is_dir": 400, "not_dir": 400, "invalid": 400, "too_large": 413}[re.Reply.Code]
		code := re.Reply.Code
		if status == 0 {
			status, code = 500, "failed"
		}
		if strings.HasPrefix(re.Reply.Error, "unknown op") {
			status, code = 501, "not_implemented"
		}
		labFail(w, status, code, re.Reply.Error)
		return
	}
	labFail(w, http.StatusBadGateway, "unavailable", "the sandbox stopped answering: "+err.Error())
}

// --- exec

type sandboxExecReq struct {
	Command        string            `json:"command"`
	Args           []string          `json:"args"`
	Cwd            string            `json:"cwd"`
	Env            map[string]string `json:"env"`
	Stdin          *string           `json:"stdin"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	User           string            `json:"user"`
}

type sandboxExecResult struct {
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	StdoutTruncated bool   `json:"stdout_truncated,omitempty"`
	StderrTruncated bool   `json:"stderr_truncated,omitempty"`
	TimedOut        bool   `json:"timed_out"`
	DurationMS      int64  `json:"duration_ms"`
	Error           string `json:"error,omitempty"` // the run's connection was lost: exit_code is -1
}

func (req *sandboxExecReq) validate() (labguest.Request, string, string) {
	g := labguest.Request{Env: req.Env, User: req.User}
	switch {
	case req.Command != "" && len(req.Args) > 0:
		return g, "command", "give a command or args, not both"
	case req.Command != "":
		if len(req.Command) > 256<<10 {
			return g, "command", "a command is at most 256 KiB"
		}
		g.Script = req.Command
	case len(req.Args) > 0:
		total := 0
		for _, a := range req.Args {
			total += len(a)
		}
		if len(req.Args) > 4096 || total > 256<<10 {
			return g, "args", "args are at most 4096, together at most 256 KiB"
		}
		g.Args = req.Args
	default:
		return g, "command", "give a command (run with bash -c) or args"
	}
	if req.Cwd != "" {
		dir, ok := sandboxPath(req.Cwd)
		if !ok {
			return g, "cwd", "not a folder path"
		}
		g.Dir = dir
	}
	if len(req.Env) > 200 {
		return g, "env", "at most 200 variables"
	}
	for k, v := range req.Env {
		if !sandboxEnvRe.MatchString(k) || len(v) > 32<<10 || strings.ContainsRune(v, 0) {
			return g, "env", "not a variable (a name of letters, digits and _; a value up to 32 KiB): " + k
		}
	}
	if req.Stdin != nil && len(*req.Stdin) > sandboxMaxStdin {
		return g, "stdin", "stdin is at most 10 MiB"
	}
	if req.User != "" && !labUserRe.MatchString(req.User) {
		return g, "user", "not a user name"
	}
	g.Timeout = req.TimeoutSeconds
	if g.Timeout == 0 {
		g.Timeout = sandboxRunDefaultSecs
	}
	if g.Timeout < 1 || g.Timeout > sandboxMaxSecs {
		return g, "timeout_seconds", fmt.Sprintf("timeout_seconds is 1 to %d", sandboxMaxSecs)
	}
	return g, "", ""
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	buf       []byte
	max       int
	truncated bool
}

func (t *tailBuffer) Write(p []byte) {
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf, t.truncated = t.buf[over:], true
	}
}

// String is the text kept, from a character's start: a cut can't split one.
func (t *tailBuffer) String() string {
	b := t.buf
	for i := 0; t.truncated && i < 3 && len(b) > 0 && !utf8.RuneStart(b[0]); i++ {
		b = b[1:]
	}
	return string(b)
}

// utf8Carry holds back the end of a stream's chunk that is the start of a
// character the next chunk finishes, so streamed text never shows a split
// character as two broken ones.
type utf8Carry struct{ rest []byte }

func (c *utf8Carry) take(p []byte) string {
	b := append(c.rest, p...)
	c.rest = nil
	// Look at most 3 bytes back for a character's first byte that isn't whole yet.
	for i := 1; i <= 3 && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if !utf8.FullRune(b[len(b)-i:]) {
				c.rest = append([]byte(nil), b[len(b)-i:]...)
				b = b[:len(b)-i]
			}
			break
		}
	}
	return string(b)
}

func (c *utf8Carry) flush() string {
	s := string(c.rest)
	c.rest = nil
	return s
}

// handleSandboxExec runs a command in a running sandbox. By default it
// answers once the command has ended, with its exit code and the last MiB of
// each output; while it runs, the answer's first bytes are spaces, one every
// 10 seconds (JSON allows them), so that proxies keep the connection. With
// ?stream=1 or Accept: application/x-ndjson, it answers at once with a line
// of JSON per event: stdout and stderr as they are written, keepalive, and at
// the end exit (or error).
func (s *Server) handleSandboxExec(w http.ResponseWriter, r *http.Request) {
	c, ok := s.sandboxAuth(w, r)
	if !ok {
		return
	}
	b, ok := s.sandboxOf(w, c.user, r.PathValue("id"))
	if !ok || !sandboxRunning(w, b) {
		return
	}
	var req sandboxExecReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, sandboxMaxStdin+(1<<20)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		labFail(w, 400, "invalid_request", "the body is not an exec request: "+err.Error())
		return
	}
	g, field, msg := req.validate()
	if field != "" {
		labFailField(w, 400, "invalid_request", msg, field)
		return
	}
	// A run can't outlive its sandbox.
	left := time.Until(time.UnixMilli(b.expires))
	if left < time.Second {
		labFail(w, http.StatusGone, "gone", "the sandbox's time is up")
		return
	}
	g.Timeout = min(g.Timeout, int(left/time.Second))
	stream := r.URL.Query().Get("stream") == "1" || r.URL.Query().Get("stream") == "true" ||
		strings.Contains(r.Header.Get("Accept"), "application/x-ndjson")
	st, ok := s.sandboxStream(w, b)
	if !ok {
		return
	}
	defer st.Close()
	s.labTouch(b.id)
	// The caller hanging up ends the run: the guest kills it when the stream closes.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-r.Context().Done():
			st.Close()
		case <-stop:
		}
	}()
	var stdin io.Reader
	if req.Stdin != nil {
		stdin = strings.NewReader(*req.Stdin)
	}
	flusher, _ := w.(http.Flusher)
	var mu sync.Mutex // one writer of the answer at a time
	started := false
	lastWrite := time.Now()
	begin := func(contentType string) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no") // nginx passes each line on at once
		w.WriteHeader(200)
		started = true
	}
	line := func(v any) {
		b, _ := json.Marshal(v)
		w.Write(append(b, '\n'))
		lastWrite = time.Now()
		if flusher != nil {
			flusher.Flush()
		}
	}
	var stdout, stderr tailBuffer
	stdout.max, stderr.max = sandboxMaxOutput, sandboxMaxOutput
	var outCarry, errCarry utf8Carry
	out := func(typ byte, p []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if !stream {
			if typ == labguest.FrameStderr {
				stderr.Write(p)
			} else {
				stdout.Write(p)
			}
			return nil
		}
		if !started {
			begin("application/x-ndjson")
		}
		name, carry := "stdout", &outCarry
		if typ == labguest.FrameStderr {
			name, carry = "stderr", &errCarry
		}
		if text := carry.take(p); text != "" {
			line(map[string]string{"type": name, "data": text})
		}
		return nil
	}
	type ended struct {
		res labguest.RunResult
		err error
	}
	done := make(chan ended, 1)
	// The run starts here. A command that can't start is refused at once,
	// long before the first keepalive, so its error gets its own status.
	go func() {
		res, err := labguest.Run(st, g, stdin, out)
		done <- ended{res, err}
	}()
	tick := time.NewTicker(sandboxKeepalive / 2)
	defer tick.Stop()
	for {
		select {
		case e := <-done:
			mu.Lock()
			defer mu.Unlock()
			var re *labguest.ReplyError
			if e.err != nil && errors.As(e.err, &re) && !started {
				guestFail(w, e.err)
				return
			}
			if stream {
				if !started {
					begin("application/x-ndjson")
				}
				if t := outCarry.flush(); t != "" {
					line(map[string]string{"type": "stdout", "data": t})
				}
				if t := errCarry.flush(); t != "" {
					line(map[string]string{"type": "stderr", "data": t})
				}
				if e.err != nil {
					line(map[string]any{"type": "error", "error": "the run's connection was lost: " + e.err.Error()})
					return
				}
				line(map[string]any{"type": "exit", "exit_code": e.res.ExitCode, "timed_out": e.res.TimedOut, "duration_ms": e.res.DurationMS})
				return
			}
			res := sandboxExecResult{ExitCode: e.res.ExitCode, Stdout: stdout.String(), Stderr: stderr.String(),
				StdoutTruncated: stdout.truncated, StderrTruncated: stderr.truncated, TimedOut: e.res.TimedOut, DurationMS: e.res.DurationMS}
			if e.err != nil {
				res.ExitCode, res.Error = -1, "the run's connection was lost: "+e.err.Error()
			}
			if !started {
				begin("application/json")
			}
			json.NewEncoder(w).Encode(res)
			return
		case <-tick.C:
			mu.Lock()
			if time.Since(lastWrite) >= sandboxKeepalive {
				if stream {
					if !started {
						begin("application/x-ndjson")
					}
					line(map[string]string{"type": "keepalive"})
				} else {
					if !started {
						begin("application/json")
					}
					w.Write([]byte(" "))
					lastWrite = time.Now()
					if flusher != nil {
						flusher.Flush()
					}
				}
			}
			mu.Unlock()
		}
	}
}

// --- files

func (s *Server) handleSandboxPutFile(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.keySandbox(w, r); ok {
		s.sandboxPutFile(w, r, b)
	}
}

func (s *Server) sandboxPutFile(w http.ResponseWriter, r *http.Request, b sandboxRow) {
	if !sandboxRunning(w, b) {
		return
	}
	p, ok := sandboxPath(r.URL.Query().Get("path"))
	if !ok {
		labFailField(w, 400, "invalid_request", "give the file's path: ?path=/work/data.csv", "path")
		return
	}
	var mode uint64
	if m := r.URL.Query().Get("mode"); m != "" {
		var err error
		if mode, err = strconv.ParseUint(m, 8, 32); err != nil || mode > 0o7777 {
			labFailField(w, 400, "invalid_request", "mode is octal, like 644 or 755", "mode")
			return
		}
	}
	switch {
	case r.ContentLength < 0:
		labFail(w, http.StatusLengthRequired, "invalid_request", "send the file with a Content-Length")
		return
	case r.ContentLength > sandboxMaxUpload:
		labFail(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("a file is at most %d MiB", sandboxMaxUpload>>20))
		return
	}
	st, ok := s.sandboxStream(w, b)
	if !ok {
		return
	}
	defer st.Close()
	s.labTouch(b.id)
	rep, err := labguest.WriteFile(st, p, uint32(mode), "", r.ContentLength, r.Body)
	if err != nil {
		guestFail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"path": p, "size": rep.Size})
}

func (s *Server) handleSandboxGetFile(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.keySandbox(w, r); ok {
		s.sandboxGetFile(w, r, b)
	}
}

// handleMySandboxGetFile is the same for the dashboard: the person whose key
// made the sandbox, signed in.
func (s *Server) handleMySandboxGetFile(w http.ResponseWriter, r *http.Request, u account) {
	if b, ok := s.mySandbox(w, r, u); ok {
		s.sandboxGetFile(w, r, b)
	}
}

func (s *Server) sandboxGetFile(w http.ResponseWriter, r *http.Request, b sandboxRow) {
	if !sandboxRunning(w, b) {
		return
	}
	p, ok := sandboxPath(r.URL.Query().Get("path"))
	if !ok {
		labFailField(w, 400, "invalid_request", "give the file's path: ?path=/work/chart.png", "path")
		return
	}
	st, ok := s.sandboxStream(w, b)
	if !ok {
		return
	}
	defer st.Close()
	s.labTouch(b.id)
	rep, err := labguest.ReadFile(st, p)
	if err != nil {
		guestFail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(rep.Size, 10))
	w.Header().Set("X-File-Mode", fmt.Sprintf("%o", rep.Mode))
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(path.Base(p), `"`, "")+`"`)
	w.WriteHeader(200)
	if n, err := io.CopyN(w, st, rep.Size); err != nil {
		log.Printf("sandboxes: %s: sent %d of %d bytes of %s: %v", b.id, n, rep.Size, p, err)
	}
}

func (s *Server) handleSandboxListFiles(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.keySandbox(w, r); ok {
		s.sandboxListFiles(w, r, b)
	}
}

// handleMySandboxListFiles is the same for the dashboard: the person whose key
// made the sandbox, signed in.
func (s *Server) handleMySandboxListFiles(w http.ResponseWriter, r *http.Request, u account) {
	if b, ok := s.mySandbox(w, r, u); ok {
		s.sandboxListFiles(w, r, b)
	}
}

func (s *Server) sandboxListFiles(w http.ResponseWriter, r *http.Request, b sandboxRow) {
	if !sandboxRunning(w, b) {
		return
	}
	q := r.URL.Query().Get("path")
	if q == "" {
		q = labguest.WorkDir
	}
	p, ok := sandboxPath(q)
	if !ok {
		labFailField(w, 400, "invalid_request", "not a folder path", "path")
		return
	}
	st, ok := s.sandboxStream(w, b)
	if !ok {
		return
	}
	defer st.Close()
	s.labTouch(b.id)
	rep, err := labguest.List(st, p)
	if err != nil {
		guestFail(w, err)
		return
	}
	type entry struct {
		Name       string `json:"name"`
		Path       string `json:"path"`
		Type       string `json:"type"`
		Size       int64  `json:"size"`
		Mode       string `json:"mode"`
		ModifiedAt string `json:"modified_at"`
	}
	out := make([]entry, 0, len(rep.Entries))
	for _, e := range rep.Entries {
		out = append(out, entry{Name: e.Name, Path: path.Join(p, e.Name), Type: e.Type, Size: e.Size,
			Mode: fmt.Sprintf("%o", e.Mode), ModifiedAt: rfc3339(e.ModifiedMS)})
	}
	writeJSON(w, 200, map[string]any{"path": p, "entries": out, "truncated": rep.Truncated})
}

// --- the dashboard

// handleSandboxInfo: what the Sandboxes page shows: where the API is, the
// templates and limits, and how many machines may run the person's sandboxes.
func (s *Server) handleSandboxInfo(w http.ResponseWriter, r *http.Request, u account) {
	gateway, address := s.readyGateway(u.OrgID, u.ID)
	writeJSON(w, 200, map[string]any{
		"api_url":                 s.publicURL() + "/sandbox/v1",
		"templates":               sandboxTemplates,
		"memory_mb":               sandboxMemSizes,
		"cpus":                    []int{1, 2},
		"default_timeout_seconds": sandboxDefaultSecs,
		"max_timeout_seconds":     sandboxMaxSecs,
		"max_live":                sandboxMaxLive,
		"machines":                s.sandboxMachines(u.OrgID, false, false),
		"internet_machines":       s.sandboxMachines(u.OrgID, true, false), // decision 0049
		"pause_machines":          s.sandboxMachines(u.OrgID, false, true), // decision 0061
		"previews":                s.links != nil,                          // decision 0062
		"preview_machines":        s.previewMachines(u.OrgID),
		"max_previews":            sandboxMaxPreviews,
		"secrets":                 s.vault != nil, // decision 0063
		"secret_machines":         s.secretMachines(u.OrgID),
		"max_secrets":             sandboxMaxSecrets,
		"max_sandbox_secrets":     sandboxMaxSandboxKeys,
		"paused_keep_days":        int(sandboxPausedKeep / (24 * time.Hour)),
		"max_paused":              sandboxMaxPaused,
		"max_internet_allow":      proto.InternetMaxAllow,
		"fixed_address":           gateway != "", // decision 0064
		"outgoing_address":        address,
		"egress_machines":         s.egressMachines(u.OrgID),
		"egress_always":           true,                          // decision 0081: every sandbox's internet leaves from a gateway
		"internet_default":        true,                          // a sandbox made without saying has every website
		"dockerfile_machines":     s.dockerfileMachines(u.OrgID), // decision 0065
		"max_templates":           sandboxMaxTemplates,
		"volume_machines":         s.volumeMachines(u.OrgID), // decision 0066
		"max_volumes":             sandboxMaxVolumes,
		"max_volume_gb":           sandboxVolumeMaxGB,
		"max_volumes_gb":          sandboxVolumesMaxGB,
		"max_sandbox_volumes":     proto.LabVolumeSlotsMax,
		"volume_copies":           s.volumeCopiesOn(), // decision 0067
		"copy_machines":           s.copyMachines(u.OrgID),
		"max_restarts":            sandboxMaxRestarts,
	})
}

func (s *Server) handleListMySandboxes(w http.ResponseWriter, r *http.Request, u account) {
	out, err := s.sandboxesOf(u.ID, true, true)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleEndMySandbox(w http.ResponseWriter, r *http.Request, u account) {
	b, err := scanSandbox(s.db.QueryRow(`SELECT `+sandboxCols+` FROM lab_sessions WHERE id = ? AND kind = 'sandbox' AND owner_id = ?`, r.PathValue("id"), u.ID))
	if err != nil {
		fail(w, 404, "no such sandbox")
		return
	}
	if err := s.endSandbox(b); err != nil {
		fail(w, 500, err.Error())
		return
	}
	w.WriteHeader(204)
}

// handleSetSandboxTrust: the platform's admin trusts a machine with people's
// sandboxes, or stops: then the sandboxes there end at once, since their
// files are on it.
func (s *Server) handleSetSandboxTrust(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Trusted bool `json:"trusted"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE machines SET sandbox_trusted = ? WHERE id = ? AND status != 'removed'`, req.Trusted, id)
	if n, _ := res.RowsAffected(); err != nil || n == 0 {
		fail(w, 404, "no such machine")
		return
	}
	now := nowMS()
	if !req.Trusted {
		if _, err := tx.Exec(`UPDATE lab_sessions SET state = 'failed', error = 'its machine is no longer trusted with sandboxes', ended_at = ?
WHERE machine_id = ? AND kind = 'sandbox' AND state IN ('starting','ready','stopped')`, now, id); err != nil {
			fail(w, 500, err.Error())
			return
		}
		if err := syncLabLeases(tx, now, id); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	if bumpVersion(tx, id) != nil || tx.Commit() != nil {
		fail(w, 500, "could not change the machine")
		return
	}
	s.waits.wake(id)
	log.Printf("sandboxes: %s set %s trusted=%v", u.Email, id, req.Trusted)
	w.WriteHeader(204)
}

// sandboxMachineView is one lab machine on the admin's list: whether its
// guest agent can run sandboxes, and whether the admin trusts it with them.
type sandboxMachineView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	Arch      string `json:"arch"`
	OrgName   string `json:"org_name,omitempty"`
	Owner     string `json:"owner,omitempty"` // its provider's email
	MemMB     int    `json:"mem_mb"`
	CanRun    bool   `json:"can_run"` // its guest agent has the sandbox calls
	Trusted   bool   `json:"trusted"`
	Internet  bool   `json:"internet"` // it gives sandboxes the internet, through Meshly's gateway (decisions 0049, 0081)
	Live      int    `json:"live"`     // sandboxes on it now
	LabsError string `json:"labs_error,omitempty"`
}

// handleListSandboxMachines: every lab machine, however it joined (a capacity
// promise or an admin's key), for the admin to trust with sandboxes.
func (s *Server) handleListSandboxMachines(w http.ResponseWriter, r *http.Request, u account) {
	rows, err := s.db.Query(`SELECT m.id, m.name, m.status, m.arch, COALESCE(o.name, ''), COALESCE(p.email, ''), m.mem_mb,
  m.sandboxes, m.sandbox_trusted, m.sandbox_internet, m.labs_error,
  (SELECT COUNT(*) FROM lab_sessions l WHERE l.machine_id = m.id AND l.kind = 'sandbox' AND l.state IN ('starting','ready'))
FROM machines m LEFT JOIN orgs o ON o.id = m.org_id LEFT JOIN users p ON p.id = m.owner_id
WHERE m.role = ? AND m.labs AND m.status != 'removed' ORDER BY m.name, m.id`, proto.RoleLabs)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []sandboxMachineView{}
	for rows.Next() {
		var v sandboxMachineView
		if err := rows.Scan(&v.ID, &v.Name, &v.Status, &v.Arch, &v.OrgName, &v.Owner, &v.MemMB, &v.CanRun, &v.Trusted, &v.Internet, &v.LabsError, &v.Live); err != nil {
			fail(w, 500, err.Error())
			return
		}
		out = append(out, v)
	}
	writeJSON(w, 200, out)
}
