package cp

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/internal/detect"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	hubSecretRepo = "alice/secret"
	hubCommit     = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	hubLink       = "https://codeload.test/alice/secret/legacy.tar.gz/" + hubCommit + "?token=short-lived"
)

// fakeHub is GitHub: people, what each can reach, and the App's tokens.
type fakeHub struct {
	t   *testing.T
	key *rsa.PrivateKey
	srv *httptest.Server

	mu         sync.Mutex
	challenges map[string]string   // code → PKCE challenge
	codes      map[string]string   // code → login
	tokens     map[string]string   // access token → login
	refreshes  map[string]string   // refresh token → login
	reach      map[string][]string // login → repositories they can read
	installed  map[string]int64    // repository → installation
	mints      []map[string]any
	links      int
	refreshed  int
	revoked    int
	accounts   int // installations people have; 0 means they have to install it
	expiring   bool
	serial     int
	// emails are each login's email addresses (signing in with GitHub); a login
	// missing here gets 403, as when the App lacks the "Email addresses" permission.
	emails map[string][]map[string]any
}

func newFakeHub(t *testing.T) *fakeHub {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeHub{t: t, key: key, challenges: map[string]string{}, codes: map[string]string{}, tokens: map[string]string{}, refreshes: map[string]string{},
		reach: map[string][]string{"alice": {hubSecretRepo, "alice/open"}}, installed: map[string]int64{hubSecretRepo: 77}, accounts: 1, expiring: true}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/oauth/access_token", h.exchange)
	mux.HandleFunc("GET /user", h.user)
	mux.HandleFunc("GET /user/emails", func(w http.ResponseWriter, r *http.Request) {
		login := h.login(r)
		h.mu.Lock()
		list, ok := h.emails[login]
		h.mu.Unlock()
		if login == "" || !ok {
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(list)
	})
	mux.HandleFunc("GET /user/installations", h.installations)
	mux.HandleFunc("GET /user/installations/{id}/repositories", h.repositories)
	mux.HandleFunc("GET /app", h.appInfo)
	mux.HandleFunc("GET /repos/{o}/{r}", h.repo)
	mux.HandleFunc("GET /repos/{o}/{r}/installation", h.installation)
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", h.mint)
	mux.HandleFunc("GET /repos/{o}/{r}/commits/{ref}", h.commit)
	mux.HandleFunc("GET /repos/{o}/{r}/git/trees/{sha}", h.tree)
	mux.HandleFunc("GET /repos/{o}/{r}/contents/{path...}", h.contents)
	mux.HandleFunc("GET /repos/{o}/{r}/tarball/{sha}", h.tarball)
	mux.HandleFunc("DELETE /applications/{id}/token", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.revoked++
		h.mu.Unlock()
		w.WriteHeader(204)
	})
	h.srv = httptest.NewServer(mux)
	t.Cleanup(h.srv.Close)
	return h
}

const hubClientID, hubClientSecret, hubWebhookSecret = "Iv1.client", "client-secret", "webhook-secret"

// app is the control plane's side, pointed at this fake.
func (h *fakeHub) attach(s *Server) {
	s.app = &githubApp{clientID: hubClientID, clientSecret: hubClientSecret, webhookSecret: hubWebhookSecret, key: h.key, stateKey: []byte("state key"),
		api: h.srv.URL, web: h.srv.URL, tokens: map[string]repoToken{}, links: map[string]sourceLink{},
		http: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (h *fakeHub) bearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

func (h *fakeHub) login(r *http.Request) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tokens[h.bearer(r)]
}

func (h *fakeHub) give(w http.ResponseWriter, login string) {
	h.serial++
	token := fmt.Sprintf("ghu_%s_%d", login, h.serial)
	h.tokens[token] = login
	out := map[string]any{"access_token": token}
	if h.expiring {
		refresh := fmt.Sprintf("ghr_%s_%d", login, h.serial)
		h.refreshes[refresh] = login
		out["expires_in"], out["refresh_token"], out["refresh_token_expires_in"] = 28800, refresh, 15897600
	}
	json.NewEncoder(w).Encode(out)
}

func (h *fakeHub) exchange(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Form.Get("client_id") != hubClientID || r.Form.Get("client_secret") != hubClientSecret {
		json.NewEncoder(w).Encode(map[string]string{"error": "incorrect_client_credentials"})
		return
	}
	if r.Form.Get("grant_type") == "refresh_token" {
		login, ok := h.refreshes[r.Form.Get("refresh_token")]
		if !ok {
			json.NewEncoder(w).Encode(map[string]string{"error": "bad_refresh_token"})
			return
		}
		delete(h.refreshes, r.Form.Get("refresh_token")) // it works once
		h.refreshed++
		h.give(w, login)
		return
	}
	code := r.Form.Get("code")
	sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
	login, ok := h.codes[code]
	if !ok || h.challenges[code] != base64.RawURLEncoding.EncodeToString(sum[:]) {
		json.NewEncoder(w).Encode(map[string]string{"error": "bad_verification_code"})
		return
	}
	delete(h.codes, code)
	h.give(w, login)
}

func (h *fakeHub) user(w http.ResponseWriter, r *http.Request) {
	login := h.login(r)
	if login == "" {
		w.WriteHeader(401)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"id": len(login) * 1000, "login": login})
}

func (h *fakeHub) installations(w http.ResponseWriter, r *http.Request) {
	login := h.login(r)
	if login == "" {
		w.WriteHeader(401)
		return
	}
	list := []map[string]any{}
	h.mu.Lock()
	n := h.accounts
	h.mu.Unlock()
	if n > 0 && len(h.reach[login]) > 0 {
		list = append(list, map[string]any{"id": 77, "html_url": "https://github.test/settings/installations/77", "account": map[string]any{"login": login}})
	}
	json.NewEncoder(w).Encode(map[string]any{"installations": list})
}

func (h *fakeHub) repositories(w http.ResponseWriter, r *http.Request) {
	login := h.login(r)
	repos := []map[string]any{}
	for _, name := range h.reach[login] {
		repos = append(repos, map[string]any{"full_name": name, "private": name == hubSecretRepo, "default_branch": "main",
			"pushed_at": "2026-11-01T10:00:00Z", "html_url": "https://github.com/" + name})
	}
	json.NewEncoder(w).Encode(map[string]any{"total_count": len(repos), "repositories": repos})
}

func (h *fakeHub) isApp(r *http.Request) bool {
	parts := strings.Split(h.bearer(r), ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&h.key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		return false
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Iss      string `json:"iss"`
		Iat, Exp int64
	}
	json.Unmarshal(raw, &claims)
	now := time.Now().Unix()
	return claims.Iss == hubClientID && claims.Iat <= now && claims.Exp > now && claims.Exp <= now+600
}

func (h *fakeHub) appInfo(w http.ResponseWriter, r *http.Request) {
	if !h.isApp(r) {
		w.WriteHeader(401)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"slug": "community-cloud"})
}

func (h *fakeHub) repo(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("o") + "/" + r.PathValue("r")
	login := h.login(r)
	if login == "" {
		w.WriteHeader(401)
		return
	}
	for _, x := range h.reach[login] {
		if x == name {
			json.NewEncoder(w).Encode(map[string]any{"private": name == hubSecretRepo, "default_branch": "main"})
			return
		}
	}
	w.WriteHeader(404)
}

func (h *fakeHub) installation(w http.ResponseWriter, r *http.Request) {
	if !h.isApp(r) {
		w.WriteHeader(401)
		return
	}
	h.mu.Lock()
	id, ok := h.installed[r.PathValue("o")+"/"+r.PathValue("r")]
	h.mu.Unlock()
	if !ok {
		w.WriteHeader(404)
		return
	}
	json.NewEncoder(w).Encode(map[string]int64{"id": id})
}

func (h *fakeHub) mint(w http.ResponseWriter, r *http.Request) {
	if !h.isApp(r) {
		w.WriteHeader(401)
		return
	}
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.mints = append(h.mints, body)
	w.WriteHeader(201)
	json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("ghs_%d", len(h.mints)), "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
}

func (h *fakeHub) installationToken(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(h.bearer(r), "ghs_") {
		w.WriteHeader(404)
		return false
	}
	return true
}

func (h *fakeHub) commit(w http.ResponseWriter, r *http.Request) {
	if h.installationToken(w, r) {
		fmt.Fprint(w, hubCommit)
	}
}

func (h *fakeHub) tree(w http.ResponseWriter, r *http.Request) {
	if h.installationToken(w, r) {
		json.NewEncoder(w).Encode(map[string]any{"tree": []map[string]any{{"path": "package.json", "mode": "100644", "type": "blob", "size": 40}}})
	}
}

func (h *fakeHub) contents(w http.ResponseWriter, r *http.Request) {
	if !h.installationToken(w, r) {
		return
	}
	if r.URL.Query().Get("ref") != hubCommit || r.Header.Get("Accept") != "application/vnd.github.raw+json" {
		w.WriteHeader(400)
		return
	}
	fmt.Fprint(w, `{"name":"secret","scripts":{"start":"node index.js"},"dependencies":{"express":"^4"}}`)
}

func (h *fakeHub) tarball(w http.ResponseWriter, r *http.Request) {
	if !h.installationToken(w, r) {
		return
	}
	h.mu.Lock()
	h.links++
	h.mu.Unlock()
	w.Header().Set("Location", hubLink)
	w.WriteHeader(302)
}

func (h *fakeHub) minted() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.mints)
}

// hop asks for path without following where it sends you.
func hop(t *testing.T, cl *client, path string) (int, string) {
	t.Helper()
	c := *cl.c
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Get(cl.base + path)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

// connect takes someone through GitHub as login, and returns where they end up.
func (h *fakeHub) connect(t *testing.T, cl *client, login string) string {
	t.Helper()
	code, to := hop(t, cl, "/api/v1/github/connect")
	if code != 302 || !strings.HasPrefix(to, h.srv.URL+"/login/oauth/authorize?") {
		t.Fatalf("connect: %d to %s", code, to)
	}
	u, _ := url.Parse(to)
	q := u.Query()
	if q.Get("client_id") != hubClientID || q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != "https://cc.test/api/v1/github/callback" || q.Get("state") == "" {
		t.Fatalf("the authorize link: %s", to)
	}
	h.mu.Lock()
	h.serial++
	grant := fmt.Sprintf("code-%d", h.serial)
	h.codes[grant], h.challenges[grant] = login, q.Get("code_challenge")
	h.mu.Unlock()
	code, to = hop(t, cl, "/api/v1/github/callback?code="+grant+"&state="+url.QueryEscape(q.Get("state")))
	if code != 302 {
		t.Fatalf("callback: %d", code)
	}
	return to
}

func hubView(t *testing.T, cl *client) githubView {
	t.Helper()
	var v githubView
	if code := cl.do("GET", "/api/v1/github/repositories", nil, &v); code != 200 {
		t.Fatalf("repositories: %d", code)
	}
	return v
}

const secretRepoURL = "https://github.com/alice/secret"

// hubSetup: sourceSetup, with GitHub connected to a fake and public reads refused.
func hubSetup(t *testing.T) (*Server, string, *client, *fakeHub, *agentClient, *agentClient) {
	t.Helper()
	s, base, alice, _, b1, m1 := sourceSetup(t)
	hub := newFakeHub(t)
	hub.attach(s)
	refuse := errors.New("GitHub has no such repository or branch, or the repository is private")
	s.commitOf = func(context.Context, string, string, string) (string, error) { return "", refuse }
	s.defaultBranchOf = func(context.Context, string, string) (string, error) { return "", refuse }
	s.repoOf = func(context.Context, string, string, string) (detect.Repo, error) { return nil, refuse }
	return s, base, alice, hub, b1, m1
}

func person(t *testing.T, base, email string) *client {
	t.Helper()
	cl := newWeb(t, base)
	signup(t, cl, email, roleConsumer, "")
	return cl
}

func TestGitHubConnectAndList(t *testing.T) {
	s, _, alice, hub, _, _ := hubSetup(t)
	if v := hubView(t, alice); !v.Enabled || v.Connected {
		t.Fatalf("before connecting: %+v", v)
	}
	if to := hub.connect(t, alice, "alice"); to != importPage+"?github=connected" {
		t.Fatalf("after connecting, sent to %s", to)
	}
	v := hubView(t, alice)
	if !v.Connected || v.Login != "alice" || len(v.Accounts) != 1 || len(v.Repositories) != 2 || v.InstallURL != hub.srv.URL+"/apps/community-cloud/installations/new" {
		t.Fatalf("connected: %+v", v)
	}
	private := 0
	for _, r := range v.Repositories {
		if r.Private {
			private++
		}
	}
	if private != 1 {
		t.Fatalf("private repositories listed: %d", private)
	}
	var token, refresh string
	s.db.QueryRow(`SELECT token, refresh FROM github_connections`).Scan(&token, &refresh)
	if !strings.HasPrefix(token, sealedPrefix) || !strings.HasPrefix(refresh, sealedPrefix) || strings.Contains(token, "ghu_") || strings.Contains(refresh, "ghr_") {
		t.Fatal("the tokens are not sealed")
	}
}

// Someone with nothing installed goes straight on to choosing repositories.
func TestGitHubConnectGoesOnToInstall(t *testing.T) {
	_, _, alice, hub, _, _ := hubSetup(t)
	hub.accounts = 0
	if to := hub.connect(t, alice, "alice"); to != hub.srv.URL+"/apps/community-cloud/installations/new" {
		t.Fatalf("sent to %s", to)
	}
}

func TestGitHubCallbackRefusals(t *testing.T) {
	s, base, alice, _, _, _ := hubSetup(t)
	bob := person(t, base, "bob@example.com")
	_, to := hop(t, alice, "/api/v1/github/connect")
	u, _ := url.Parse(to)
	alicesState := u.Query().Get("state")

	// Bob opens a link made for Alice's connection.
	if _, to := hop(t, bob, "/api/v1/github/callback?code=x&state="+url.QueryEscape(alicesState)); to != importPage+"?github=expired" {
		t.Fatalf("someone else's state: %s", to)
	}
	if _, to := hop(t, alice, "/api/v1/github/callback?code=x&state="+url.QueryEscape(alicesState+"0")); to != importPage+"?github=expired" {
		t.Fatalf("a changed state: %s", to)
	}
	// Cancelled on GitHub.
	if _, to := hop(t, alice, "/api/v1/github/callback?error=access_denied&state="+url.QueryEscape(alicesState)); to != importPage+"?github=denied" {
		t.Fatalf("cancelled: %s", to)
	}
	// The end of an install has no state of ours: the code is dropped, and it
	// starts again through the checked flow. A forged installation id changes nothing.
	if _, to := hop(t, alice, "/api/v1/github/callback?code=attackers-code&installation_id=1&setup_action=install"); to != "/api/v1/github/connect" {
		t.Fatalf("no state: %s", to)
	}
	if n := countRows(s, "github_connections"); n != 0 {
		t.Fatalf("%d connections saved by refused requests", n)
	}
	// Not signed in.
	stranger := newWeb(t, base)
	if _, to := hop(t, stranger, "/api/v1/github/connect"); to != "/login" {
		t.Fatalf("not signed in: %s", to)
	}
}

func countRows(s *Server, table string) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n)
	return n
}

// A token that ended is renewed once, and a refresh token works only once.
func TestGitHubTokenRenews(t *testing.T) {
	s, _, alice, hub, _, _ := hubSetup(t)
	hub.connect(t, alice, "alice")
	s.db.Exec(`UPDATE github_connections SET token_expires = 1`)
	for range 3 {
		if v := hubView(t, alice); !v.Connected {
			t.Fatal("not connected after renewing")
		}
	}
	if hub.refreshed != 1 {
		t.Fatalf("renewed %d times", hub.refreshed)
	}
	// GitHub stops accepting the refresh token: they have to connect again.
	s.db.Exec(`UPDATE github_connections SET token_expires = 1`)
	hub.mu.Lock()
	hub.refreshes = map[string]string{}
	hub.mu.Unlock()
	if v := hubView(t, alice); v.Connected {
		t.Fatal("still connected after the refresh token stopped working")
	}
	if n := countRows(s, "github_connections"); n != 0 {
		t.Fatalf("%d connections kept", n)
	}
}

// Connecting once is enough: a connection nobody has used is renewed before
// it would lapse, and one with plenty of time left is left alone.
func TestGitHubConnectionStaysAlive(t *testing.T) {
	s, _, alice, hub, _, _ := hubSetup(t)
	hub.connect(t, alice, "alice")
	s.renewEnding()
	if hub.refreshed != 0 {
		t.Fatalf("renewed %d times with six months left", hub.refreshed)
	}
	s.db.Exec(`UPDATE github_connections SET refresh_expires = ?`, nowMS()+(24*time.Hour).Milliseconds())
	s.renewEnding()
	s.renewEnding()
	if hub.refreshed != 1 {
		t.Fatalf("renewed %d times", hub.refreshed)
	}
	var left int64
	s.db.QueryRow(`SELECT refresh_expires FROM github_connections`).Scan(&left)
	if left < nowMS()+(100*24*time.Hour).Milliseconds() {
		t.Fatalf("the refresh token ends in %d ms", left-nowMS())
	}
	if v := hubView(t, alice); !v.Connected {
		t.Fatal("not connected after renewing")
	}
}

// Only someone GitHub says can read a private repository gets to see inside,
// even once what's inside has been read and kept.
func TestPrivateRepositoryInspect(t *testing.T) {
	_, base, alice, hub, _, _ := hubSetup(t)
	hub.connect(t, alice, "alice")
	var found inspectView
	if code := alice.do("GET", "/api/v1/repositories/inspect?repo="+secretRepoURL, nil, &found); code != 200 {
		t.Fatalf("Alice: %d", code)
	}
	if !found.Private || len(found.Apps) != 1 || found.Commit != hubCommit {
		t.Fatalf("what Alice sees: %+v", found)
	}
	if hub.minted() != 1 {
		t.Fatalf("%d tokens made", hub.minted())
	}
	m := hub.mints[0]
	if fmt.Sprint(m["repositories"]) != "[secret]" || fmt.Sprint(m["permissions"]) != "map[contents:read metadata:read]" {
		t.Fatalf("the token asked for: %v", m)
	}

	bob := person(t, base, "bob@example.com") // not connected
	if code := bob.do("GET", "/api/v1/repositories/inspect?repo="+secretRepoURL, nil, nil); code != 400 {
		t.Fatalf("someone not connected: %d", code)
	}
	carol := person(t, base, "carol@example.com") // connected, but can't read it
	hub.reach["carol"] = []string{"carol/own"}
	hub.connect(t, carol, "carol")
	if code := carol.do("GET", "/api/v1/repositories/inspect?repo="+secretRepoURL, nil, nil); code != 400 {
		t.Fatalf("someone GitHub keeps out: %d", code)
	}
}

// deployPrivate: Alice deploys her private repository, and its build is assigned.
func deployPrivate(t *testing.T, s *Server, alice *client, hub *fakeHub) {
	t.Helper()
	hub.connect(t, alice, "alice")
	dep := deploy(t, alice, map[string]any{"name": "shop", "source": map[string]any{"repo": secretRepoURL}})
	if dep.Source == nil || !dep.Source.Private {
		t.Fatalf("the source: %+v", dep.Source)
	}
}

// A builder gets a short-lived link and no token, and asking again doesn't make another.
func TestPrivateRepositoryBuild(t *testing.T) {
	s, _, alice, hub, b1, _ := hubSetup(t)
	deployPrivate(t, s, alice, hub)
	b := nextBuild(t, s, b1)
	if b.Source != hubLink || b.Commit != hubCommit {
		t.Fatalf("the builder got %s at %s", b.Source, b.Commit)
	}
	d, _ := b1.sync(proto.SyncRequest{})
	if len(d.Builds) != 1 || d.Builds[0].Source != hubLink || hub.links != 1 {
		t.Fatalf("asked again: %d builds, %d links", len(d.Builds), hub.links)
	}
}

// A request can't mark a repository private to have the App read it.
func TestPrivateCanNotBeClaimed(t *testing.T) {
	_, base, _, hub, _, _ := hubSetup(t)
	bob := person(t, base, "bob@example.com")
	code := bob.do("POST", "/api/v1/deployments", map[string]any{"name": "steal", "source": map[string]any{"repo": secretRepoURL, "private": true}}, nil)
	if code == 200 || hub.minted() != 0 {
		t.Fatalf("a claimed private repository: %d, %d tokens made", code, hub.minted())
	}
}

// Building new code from a private repository needs someone who can still read it.
func TestPrivateRedeployNeedsAccess(t *testing.T) {
	s, _, alice, hub, b1, m1 := hubSetup(t)
	deployPrivate(t, s, alice, hub)
	b := nextBuild(t, s, b1)
	report(b1, proto.BuildReport{ID: b.ID, State: proto.BuildDone, Digest: build("a")})
	s.assignOnce()
	sp, _ := specOf(m1)
	m1.sync(running(sp.ID))

	var r map[string]any
	if code := alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, &r); code != 200 || r["build"] == nil {
		t.Fatalf("redeploy: %d %v", code, r)
	}
	report(b1, proto.BuildReport{ID: nextBuild(t, s, b1).ID, State: proto.BuildDone, Digest: build("a")})

	if code := alice.do("DELETE", "/api/v1/github", map[string]any{}, nil); code != 200 || hub.revoked != 1 {
		t.Fatalf("disconnect: %d, %d revoked", code, hub.revoked)
	}
	if code := alice.do("POST", "/api/v1/deployments/shop/redeploy", nil, nil); code != 403 {
		t.Fatalf("redeploy after disconnecting: %d", code)
	}
}

// When the App loses the repository, a build says so instead of hanging.
func TestPrivateBuildFailsWhenTheAppLosesIt(t *testing.T) {
	s, _, alice, hub, b1, _ := hubSetup(t)
	deployPrivate(t, s, alice, hub)
	hub.mu.Lock()
	hub.installed = map[string]int64{}
	hub.mu.Unlock()
	s.app.forget(77)
	s.assignOnce()
	if d, _ := b1.sync(proto.SyncRequest{}); len(d.Builds) != 0 {
		t.Fatalf("the builder was given %+v", d.Builds)
	}
	if dep := getDeployment(t, alice, "shop"); dep.Status != "failed" || !strings.Contains(dep.Detail, "can't read this repository") {
		t.Fatalf("after losing it: %s (%s)", dep.Status, dep.Detail)
	}
}

func hook(t *testing.T, base, event, body, secret string) int {
	t.Helper()
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	req, _ := http.NewRequest("POST", base+"/api/v1/github/webhook", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(m.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func TestGitHubWebhook(t *testing.T) {
	s, base, alice, hub, _, _ := hubSetup(t)
	if code := hook(t, base, "push", `{}`, "wrong secret"); code != 401 {
		t.Fatalf("a bad signature: %d", code)
	}
	if code := hook(t, base, "push", `{}`, hubWebhookSecret); code != 202 {
		t.Fatalf("a push: %d", code)
	}
	// An installation that changes loses the tokens held for it.
	hub.connect(t, alice, "alice")
	alice.do("GET", "/api/v1/repositories/inspect?repo="+secretRepoURL, nil, nil)
	if len(s.app.tokens) != 1 {
		t.Fatalf("%d tokens held", len(s.app.tokens))
	}
	hook(t, base, "installation", `{"action":"deleted","installation":{"id":77}}`, hubWebhookSecret)
	if len(s.app.tokens) != 0 {
		t.Fatalf("%d tokens held after an uninstall", len(s.app.tokens))
	}
	// Someone takes back their permission on GitHub.
	hook(t, base, "github_app_authorization", fmt.Sprintf(`{"action":"revoked","sender":{"id":%d}}`, len("alice")*1000), hubWebhookSecret)
	if n := countRows(s, "github_connections"); n != 0 {
		t.Fatalf("%d connections after the permission was taken back", n)
	}
}

func TestGitHubOff(t *testing.T) {
	_, base := newTestServer(t)
	cl := person(t, base, "a@example.com")
	if v := hubView(t, cl); v.Enabled {
		t.Fatalf("%+v", v)
	}
	if _, to := hop(t, cl, "/api/v1/github/connect"); to != importPage+"?github=off" {
		t.Fatalf("connect: %s", to)
	}
	if code := hook(t, base, "push", `{}`, "x"); code != 404 {
		t.Fatalf("webhook: %d", code)
	}
}

func TestGitHubAppSettings(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pkcs8, _ := x509.MarshalPKCS8PrivateKey(key)
	encode := func(kind string, der []byte) string {
		return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
	}
	v, _ := newVault("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	good := Config{GitHubClientID: "c", GitHubClientSecret: "s", GitHubWebhookSecret: "w", GitHubAppKey: encode("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(key))}
	if a, err := newGitHubApp(good, v); err != nil || a == nil {
		t.Fatalf("PKCS#1: %v", err)
	}
	pk8 := good
	pk8.GitHubAppKey = encode("PRIVATE KEY", pkcs8)
	if a, err := newGitHubApp(pk8, v); err != nil || a == nil {
		t.Fatalf("PKCS#8: %v", err)
	}
	if a, err := newGitHubApp(Config{}, v); err != nil || a != nil {
		t.Fatalf("none set: %v %v", a, err)
	}
	part := good
	part.GitHubWebhookSecret = ""
	bad := good
	bad.GitHubAppKey = "not a key"
	for name, c := range map[string]Config{"some set": part, "a bad key": bad} {
		if a, err := newGitHubApp(c, v); err == nil || a != nil {
			t.Fatalf("%s: %v %v", name, a, err)
		}
	}
	if a, err := newGitHubApp(good, nil); err == nil || a != nil {
		t.Fatalf("no vault: %v %v", a, err)
	}
}
