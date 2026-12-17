package cp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Connecting GitHub (decision 0014): people who connect see their repositories
// and can deploy private ones. Public repositories don't need any of this: the
// server's own token reads those (github.go).
//
//	Connect ──► GitHub asks them ──► callback with a code ──► their token, sealed
//
// What someone may read is always GitHub's answer to their own token, asked at
// the moment it matters. We keep no list of who may read what, and never trust
// the installation id in a redirect, which anyone can forge.
//
// Reading a private repository takes a different token: minted with the App's
// private key, for that one repository, read-only, for an hour. The builder
// gets less still: a link to one commit's archive that works for five minutes.

const (
	githubAPI         = "https://api.github.com"
	githubWeb         = "https://github.com"
	githubCallTime    = 15 * time.Second
	githubListTime    = 25 * time.Second
	githubStateTime   = 10 * time.Minute
	githubTokenMargin = 5 * time.Minute // a token this close to its end counts as ended
	githubRenewEvery  = time.Hour
	githubRenewBefore = 30 * 24 * time.Hour // how long before a refresh token ends it is replaced
	githubMaxBody     = 8 << 20             // the most we read of one answer
	githubMaxAccounts = 20                  // accounts listed for one person
	githubMaxPages    = 5                   // pages of 100 repositories read from each
	githubListRate    = 1                   // lists a second each person may ask for, over time
	githubListBurst   = 10
	sourceLinkFresh   = 4 * time.Minute // GitHub's archive links last five
	sourceLinkKept    = 30 * time.Minute
	maxWebhookBody    = 2 << 20 // what nginx lets through on the live server
)

var (
	errNotConnected = errors.New("connect GitHub first")
	errNotInstalled = errors.New("the GitHub App can't read this repository any more: give it access on GitHub")
	errRepoDenied   = errors.New("this is a private repository: connect GitHub with an account that can read it")
)

// dbRunner is the database, or a transaction in it.
type dbRunner interface {
	QueryRow(string, ...any) *sql.Row
	Exec(string, ...any) (sql.Result, error)
}

type repoToken struct {
	value   string
	install int64
	expires time.Time
}

type sourceLink struct {
	url string
	at  time.Time
}

type githubApp struct {
	clientID, clientSecret, webhookSecret string
	key                                   *rsa.PrivateKey
	stateKey                              []byte
	api, web                              string
	http                                  *http.Client

	mu     sync.Mutex
	slug   string
	tokens map[string]repoToken  // by owner/repo, in lowercase
	links  map[string]sourceLink // by build and machine
}

func parseGitHubKey(encoded string) (*rsa.PrivateKey, error) {
	bad := errors.New("GITHUB_APP_KEY must be the App's private key (.pem) in base64 (base64 -w0 key.pem)")
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, bad
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, bad
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, bad
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, bad
	}
	return rk, nil
}

// newGitHubApp reads the App's settings. With none, connecting GitHub is off.
func newGitHubApp(cfg Config, v *vault) (*githubApp, error) {
	values := []string{cfg.GitHubClientID, cfg.GitHubClientSecret, cfg.GitHubAppKey, cfg.GitHubWebhookSecret}
	set := 0
	for _, x := range values {
		if x != "" {
			set++
		}
	}
	switch {
	case set == 0:
		return nil, nil
	case set < len(values):
		return nil, errors.New("GITHUB_CLIENT_ID, GITHUB_CLIENT_SECRET, GITHUB_APP_KEY and GITHUB_WEBHOOK_SECRET go together")
	case v == nil:
		return nil, errors.New("it needs SECRETS_KEY, to keep people's GitHub tokens sealed")
	}
	key, err := parseGitHubKey(cfg.GitHubAppKey)
	if err != nil {
		return nil, err
	}
	stateKey := sha256.Sum256([]byte("community-cloud github state\x00" + cfg.GitHubClientSecret))
	return &githubApp{clientID: cfg.GitHubClientID, clientSecret: cfg.GitHubClientSecret, webhookSecret: cfg.GitHubWebhookSecret, key: key,
		stateKey: stateKey[:], api: githubAPI, web: githubWeb, tokens: map[string]repoToken{}, links: map[string]sourceLink{},
		http: &http.Client{Timeout: githubCallTime, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// call sends one request to GitHub's API and reads a good answer into out.
func (a *githubApp) call(ctx context.Context, method, url, bearer string, in, out any) (int, http.Header, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("could not reach GitHub: %v", err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.NewDecoder(io.LimitReader(resp.Body, githubMaxBody)).Decode(out); err != nil {
			return resp.StatusCode, resp.Header, errors.New("GitHub sent something we could not read")
		}
	}
	return resp.StatusCode, resp.Header, nil
}

// jwt is how the App proves it is itself, for ten minutes at most.
func (a *githubApp) jwt() (string, error) {
	enc := base64.RawURLEncoding
	now := time.Now().Unix()
	claims, err := json.Marshal(map[string]any{"iat": now - 60, "exp": now + 540, "iss": a.clientID})
	if err != nil {
		return "", err
	}
	unsigned := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + enc.EncodeToString(sig), nil
}

// gone says GitHub refused because the App lost this repository, as opposed to
// being busy: an uninstalled App, a suspended one, a repository taken off its list.
func gone(code int, h http.Header) bool {
	return (code == 403 && h.Get("X-RateLimit-Remaining") != "0") || code == 404 || code == 422
}

// repoToken is an hour's read-only access to one repository.
func (a *githubApp) repoToken(ctx context.Context, owner, repo string) (string, error) {
	key := strings.ToLower(owner + "/" + repo)
	a.mu.Lock()
	t, ok := a.tokens[key]
	a.mu.Unlock()
	if ok && time.Until(t.expires) > githubTokenMargin {
		return t.value, nil
	}
	app, err := a.jwt()
	if err != nil {
		return "", err
	}
	var inst struct {
		ID int64 `json:"id"`
	}
	code, h, err := a.call(ctx, http.MethodGet, a.api+"/repos/"+owner+"/"+repo+"/installation", app, nil, &inst)
	switch {
	case err != nil:
		return "", err
	case gone(code, h):
		return "", errNotInstalled
	case code != 200:
		return "", fmt.Errorf("GitHub answered %d", code)
	}
	var minted struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	code, h, err = a.call(ctx, http.MethodPost, fmt.Sprintf("%s/app/installations/%d/access_tokens", a.api, inst.ID), app,
		map[string]any{"repositories": []string{repo}, "permissions": map[string]string{"contents": "read", "metadata": "read"}}, &minted)
	switch {
	case err != nil:
		return "", err
	case gone(code, h):
		return "", errNotInstalled
	case code != 201:
		return "", fmt.Errorf("GitHub answered %d", code)
	}
	a.mu.Lock()
	for k, old := range a.tokens { // the ones that ended
		if time.Now().After(old.expires) {
			delete(a.tokens, k)
		}
	}
	a.tokens[key] = repoToken{value: minted.Token, install: inst.ID, expires: minted.ExpiresAt}
	a.mu.Unlock()
	return minted.Token, nil
}

// repoClient reads one private repository.
func (a *githubApp) repoClient(ctx context.Context, owner, repo string) (*githubClient, error) {
	token, err := a.repoToken(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	g := newGitHub(token)
	g.api, g.viaAPI = a.api, true
	return g, nil
}

// forget drops what is held for an installation that changed on GitHub.
func (a *githubApp) forget(installation int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, t := range a.tokens {
		if t.install == installation {
			delete(a.tokens, k)
		}
	}
}

// sourceLink is where a builder downloads a private commit: a link that needs
// no token. A link already given is kept if GitHub can't make a new one now.
func (a *githubApp) sourceLink(ctx context.Context, key, owner, repo, commit string) (string, error) {
	a.mu.Lock()
	had, ok := a.links[key]
	a.mu.Unlock()
	if ok && time.Since(had.at) < sourceLinkFresh {
		return had.url, nil
	}
	link, err := a.newSourceLink(ctx, owner, repo, commit)
	if err != nil {
		if ok {
			return had.url, nil
		}
		return "", err
	}
	a.mu.Lock()
	for k, old := range a.links {
		if time.Since(old.at) > sourceLinkKept {
			delete(a.links, k)
		}
	}
	a.links[key] = sourceLink{url: link, at: time.Now()}
	a.mu.Unlock()
	return link, nil
}

func (a *githubApp) newSourceLink(ctx context.Context, owner, repo, commit string) (string, error) {
	token, err := a.repoToken(ctx, owner, repo)
	if err != nil {
		return "", err
	}
	code, h, err := a.call(ctx, http.MethodGet, a.api+"/repos/"+owner+"/"+repo+"/tarball/"+commit, token, nil, nil)
	switch {
	case err != nil:
		return "", err
	case code == http.StatusFound && h.Get("Location") != "":
		return h.Get("Location"), nil
	case gone(code, h):
		return "", errNotInstalled
	}
	return "", fmt.Errorf("GitHub answered %d", code)
}

// installURL is where someone installs the App, or changes which repositories it reads.
func (a *githubApp) installURL(ctx context.Context) string {
	a.mu.Lock()
	slug := a.slug
	a.mu.Unlock()
	if slug == "" {
		var app struct {
			Slug string `json:"slug"`
		}
		if token, err := a.jwt(); err == nil {
			if code, _, err := a.call(ctx, http.MethodGet, a.api+"/app", token, nil, &app); err == nil && code == 200 {
				slug = app.Slug
				a.mu.Lock()
				a.slug = slug
				a.mu.Unlock()
			}
		}
	}
	if slug == "" {
		return a.web + "/settings/installations"
	}
	return a.web + "/apps/" + slug + "/installations/new"
}

// State ties GitHub's answer to the person who asked: without it, someone could
// send you a link that connects their GitHub to your account. It is signed
// rather than stored, and the PKCE secret is made from it.

func (a *githubApp) mac(s string) []byte {
	m := hmac.New(sha256.New, a.stateKey)
	m.Write([]byte(s))
	return m.Sum(nil)
}

func (a *githubApp) newState(userID string) string {
	nonce := make([]byte, 16)
	rand.Read(nonce)
	payload := userID + "." + strconv.FormatInt(time.Now().Add(githubStateTime).Unix(), 10) + "." + hex.EncodeToString(nonce)
	return payload + "." + hex.EncodeToString(a.mac(payload))
}

func (a *githubApp) checkState(state, userID string) bool {
	parts := strings.Split(state, ".")
	if len(parts) != 4 || parts[0] != userID {
		return false
	}
	sig, err := hex.DecodeString(parts[3])
	if err != nil || !hmac.Equal(sig, a.mac(strings.Join(parts[:3], "."))) {
		return false
	}
	until, err := strconv.ParseInt(parts[1], 10, 64)
	return err == nil && time.Now().Unix() < until
}

func (a *githubApp) verifier(state string) string {
	return base64.RawURLEncoding.EncodeToString(a.mac("pkce\x00" + state))
}

func (a *githubApp) authorizeURL(state, callback string) string {
	challenge := sha256.Sum256([]byte(a.verifier(state)))
	return a.web + "/login/oauth/authorize?" + url.Values{"client_id": {a.clientID}, "redirect_uri": {callback}, "state": {state}, "scope": {"offline_access"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"}}.Encode()
}

type oauthToken struct {
	AccessToken      string `json:"access_token"`
	ExpiresIn        int64  `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	RefreshExpiresIn int64  `json:"refresh_token_expires_in"`
	Error            string `json:"error"`
}

// errBadGrant: GitHub turned down a code or refresh token, as opposed to being unreachable.
var errBadGrant = errors.New("GitHub turned down the request")

func (a *githubApp) exchange(ctx context.Context, form url.Values) (*oauthToken, error) {
	form.Set("client_id", a.clientID)
	form.Set("client_secret", a.clientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.web+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, errors.New("could not reach GitHub")
	}
	defer resp.Body.Close()
	var t oauthToken
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&t); err != nil {
		return nil, errors.New("GitHub sent something we could not read")
	}
	if t.AccessToken == "" {
		if t.Error == "" && resp.StatusCode/100 != 2 {
			return nil, fmt.Errorf("GitHub answered %d", resp.StatusCode)
		}
		return nil, errBadGrant
	}
	return &t, nil
}

// A connection is one person's GitHub tokens, sealed.

type githubConnection struct {
	login                   string
	token, refresh          string
	expires, refreshExpires int64
}

// stale: its token has ended, or is about to.
func (c githubConnection) stale() bool {
	return c.expires != 0 && nowMS() > c.expires-githubTokenMargin.Milliseconds()
}

func loadConnection(q dbRunner, userID, lock string) (githubConnection, error) {
	var c githubConnection
	err := q.QueryRow(`SELECT login, token, refresh, token_expires, refresh_expires FROM github_connections WHERE user_id = ?`+lock, userID).
		Scan(&c.login, &c.token, &c.refresh, &c.expires, &c.refreshExpires)
	if errors.Is(err, sql.ErrNoRows) {
		return c, errNotConnected
	}
	return c, err
}

func tokenID(userID string) string   { return "github-token/" + userID }
func refreshID(userID string) string { return "github-refresh/" + userID }

// sealTokens is what to store for a token GitHub just gave.
func (s *Server) sealTokens(userID string, t *oauthToken) (token, refresh string, expires, refreshExpires int64) {
	now := nowMS()
	token = s.vault.seal(tokenID(userID), t.AccessToken)
	if t.ExpiresIn > 0 {
		expires = now + t.ExpiresIn*1000
	}
	if t.RefreshToken != "" {
		refresh = s.vault.seal(refreshID(userID), t.RefreshToken)
		refreshExpires = now + t.RefreshExpiresIn*1000
	}
	return
}

func (s *Server) dropConnection(q dbRunner, userID string) {
	q.Exec(`DELETE FROM github_connections WHERE user_id = ?`, userID)
}

// refreshEnding: left alone, this connection would soon need its owner to come back.
func (c githubConnection) refreshEnding() bool {
	return c.refresh != "" && nowMS() > c.refreshExpires-githubRenewBefore.Milliseconds()
}

// userToken is a person's GitHub token, renewed first if it has ended.
func (s *Server) userToken(ctx context.Context, userID string) (string, error) {
	c, err := loadConnection(s.db, userID, "")
	if err != nil {
		return "", err
	}
	if !c.stale() {
		return s.vault.open(tokenID(userID), c.token)
	}
	return s.renewToken(ctx, userID, githubConnection.stale)
}

// renewToken replaces a connection's tokens if needed says so, checked again
// with the row locked: a refresh token works once, so two requests must not
// both spend it.
func (s *Server) renewToken(ctx context.Context, userID string, needed func(githubConnection) bool) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	c, err := loadConnection(tx, userID, " FOR UPDATE")
	if err != nil {
		return "", err
	}
	if !needed(c) {
		return s.vault.open(tokenID(userID), c.token)
	}
	if c.refresh == "" || nowMS() > c.refreshExpires {
		s.dropConnection(tx, userID)
		tx.Commit()
		return "", errNotConnected
	}
	refresh, err := s.vault.open(refreshID(userID), c.refresh)
	if err != nil {
		return "", err
	}
	t, err := s.app.exchange(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	if errors.Is(err, errBadGrant) {
		s.dropConnection(tx, userID)
		tx.Commit()
		return "", errNotConnected
	}
	if err != nil {
		return "", err
	}
	token, newRefresh, expires, refreshExpires := s.sealTokens(userID, t)
	if _, err := tx.Exec(`UPDATE github_connections SET token = ?, refresh = ?, token_expires = ?, refresh_expires = ? WHERE user_id = ?`,
		token, newRefresh, expires, refreshExpires, userID); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return t.AccessToken, nil
}

// renewLoop keeps connections alive however long their owners stay away: a
// refresh token lasts six months, and spending one brings a new one. So someone
// connects once, and has to again only if they take back the permission on GitHub.
func (s *Server) renewLoop() { s.loop(githubRenewEvery, nil, s.renewEnding) }

func (s *Server) renewEnding() {
	if s.app == nil {
		return
	}
	now := nowMS()
	for _, id := range s.ids(`SELECT user_id FROM github_connections WHERE refresh <> '' AND refresh_expires > ? AND refresh_expires < ?`, now, now+githubRenewBefore.Milliseconds()) {
		ctx, cancel := context.WithTimeout(context.Background(), githubCallTime)
		if _, err := s.renewToken(ctx, id, githubConnection.refreshEnding); err != nil && !errors.Is(err, errNotConnected) {
			log.Printf("github: renewing %s's connection: %v", id, err) // tried again next time
		}
		cancel()
	}
}

type repoInfo struct {
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
}

// privateRepo asks GitHub, with a person's own token, whether a repository is
// private and theirs to read. nil: it isn't, or they aren't connected.
func (s *Server) privateRepo(ctx context.Context, userID, owner, repo string) (*repoInfo, error) {
	if s.app == nil {
		return nil, nil
	}
	token, err := s.userToken(ctx, userID)
	if errors.Is(err, errNotConnected) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var info repoInfo
	code, _, err := s.app.call(ctx, http.MethodGet, s.app.api+"/repos/"+owner+"/"+repo, token, nil, &info)
	switch {
	case err != nil:
		return nil, err
	case code == 401: // they took back their permission on GitHub
		s.dropConnection(s.db, userID)
		return nil, nil
	case code != 200 || !info.Private:
		return nil, nil
	}
	return &info, nil
}

// checkSource settles, for someone deploying src, whether it is private. The
// request can't say so itself: a source marked private is read with the App,
// which reaches every repository it is installed on.
func (s *Server) checkSource(ctx context.Context, src *buildSource, u account) (int, error) {
	src.Private = false
	owner, repo, err := src.check()
	if err != nil {
		return 400, err
	}
	info, err := s.privateRepo(ctx, u.ID, owner, repo)
	if err != nil {
		return http.StatusBadGateway, err
	}
	src.Private = info != nil
	return 200, nil
}

// newestCommit is sourceCommit for someone asking: a private repository must
// be one they can still read.
func (s *Server) newestCommit(ctx context.Context, src *buildSource, u account) (string, error) {
	if src.Private {
		owner, repo, err := src.check()
		if err != nil {
			return "", err
		}
		info, err := s.privateRepo(ctx, u.ID, owner, repo)
		if err != nil {
			return "", err
		}
		if info == nil {
			return "", errRepoDenied
		}
	}
	return s.sourceCommit(ctx, src)
}

// sourceErrorCode is the status to answer when a repository's newest commit can't be found.
func sourceErrorCode(err error) int {
	if errors.Is(err, errRepoDenied) {
		return http.StatusForbidden
	}
	return http.StatusBadGateway
}

// The pages GitHub sends people to and from.

const importPage = "/deploy/import"

func (s *Server) githubCallback() string {
	return s.dashboardURL() + "/api/v1/github/callback"
}

func backToImport(w http.ResponseWriter, r *http.Request, note string) {
	http.Redirect(w, r, importPage+"?github="+note, http.StatusFound)
}

func (s *Server) handleGitHubConnect(w http.ResponseWriter, r *http.Request) {
	u, ok := s.currentUser(r)
	switch {
	case !ok:
		http.Redirect(w, r, "/login", http.StatusFound)
	case s.app == nil:
		backToImport(w, r, "off")
	default:
		http.Redirect(w, r, s.app.authorizeURL(s.app.newState(u.ID), s.githubCallback()), http.StatusFound)
	}
}

func (s *Server) handleGitHubCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if strings.HasPrefix(q.Get("state"), signinState) { // signing in with GitHub (signin.go)
		s.githubSigninCallback(w, r)
		return
	}
	u, ok := s.currentUser(r)
	switch {
	case !ok:
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	case s.app == nil:
		backToImport(w, r, "off")
		return
	case q.Get("error") != "":
		backToImport(w, r, "denied")
		return
	case q.Get("state") == "":
		// The step GitHub adds at the end of an install carries no state of ours,
		// so its code could be anyone's. It is dropped, and they go through the
		// checked flow, which GitHub answers without asking them again.
		http.Redirect(w, r, "/api/v1/github/connect", http.StatusFound)
		return
	case q.Get("code") == "" || !s.app.checkState(q.Get("state"), u.ID):
		backToImport(w, r, "expired")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), githubListTime)
	defer cancel()
	t, err := s.app.exchange(ctx, url.Values{"code": {q.Get("code")}, "code_verifier": {s.app.verifier(q.Get("state"))}, "redirect_uri": {s.githubCallback()}})
	if err != nil {
		log.Printf("github: connecting %s: %v", u.Email, err)
		backToImport(w, r, "failed")
		return
	}
	var who struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	if code, _, err := s.app.call(ctx, http.MethodGet, s.app.api+"/user", t.AccessToken, nil, &who); err != nil || code != 200 {
		backToImport(w, r, "failed")
		return
	}
	token, refresh, expires, refreshExpires := s.sealTokens(u.ID, t)
	if _, err := s.db.Exec(`INSERT INTO github_connections(user_id, github_id, login, token, refresh, token_expires, refresh_expires, created_at) VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT (user_id) DO UPDATE SET github_id = EXCLUDED.github_id, login = EXCLUDED.login, token = EXCLUDED.token, refresh = EXCLUDED.refresh,
  token_expires = EXCLUDED.token_expires, refresh_expires = EXCLUDED.refresh_expires`,
		u.ID, who.ID, who.Login, token, refresh, expires, refreshExpires, nowMS()); err != nil {
		log.Printf("github: saving %s's connection: %v", u.Email, err)
		backToImport(w, r, "failed")
		return
	}
	log.Printf("web: %s connected GitHub as %s", u.Email, who.Login)
	if accounts, code, err := s.app.accounts(ctx, t.AccessToken); err == nil && code == 200 && len(accounts) == 0 {
		http.Redirect(w, r, s.app.installURL(ctx), http.StatusFound) // connected, and now to pick repositories
		return
	}
	backToImport(w, r, "connected")
}

type githubAccount struct {
	ID      int64  `json:"id"`
	HTMLURL string `json:"html_url"`
	Account struct {
		Login string `json:"login"`
	} `json:"account"`
}

// accounts are the App's installations a person can reach, by GitHub's word.
func (a *githubApp) accounts(ctx context.Context, token string) ([]githubAccount, int, error) {
	var out struct {
		Installations []githubAccount `json:"installations"`
	}
	code, _, err := a.call(ctx, http.MethodGet, a.api+"/user/installations?per_page=100", token, nil, &out)
	return out.Installations, code, err
}

type githubRepoView struct {
	FullName string `json:"full_name"`
	Private  bool   `json:"private"`
	Branch   string `json:"default_branch"`
	Pushed   int64  `json:"pushed,omitempty"`
	URL      string `json:"url"`
	Account  int64  `json:"account"`
}

type githubAccountView struct {
	ID       int64  `json:"id"`
	Login    string `json:"login"`
	Settings string `json:"settings_url,omitempty"`
}

// githubView is what the import page shows about someone's GitHub.
type githubView struct {
	Enabled      bool                `json:"enabled"`
	Connected    bool                `json:"connected"`
	Login        string              `json:"login,omitempty"`
	InstallURL   string              `json:"install_url,omitempty"`
	Accounts     []githubAccountView `json:"accounts"`
	Repositories []githubRepoView    `json:"repositories"`
	Truncated    bool                `json:"truncated,omitempty"` // some repositories weren't listed
}

func (s *Server) handleGitHubRepositories(w http.ResponseWriter, r *http.Request, u account) {
	view := githubView{Accounts: []githubAccountView{}, Repositories: []githubRepoView{}, Enabled: s.app != nil}
	if s.app == nil {
		writeJSON(w, 200, view)
		return
	}
	if !s.githubLimit.allow(u.ID) {
		fail(w, 429, "that was a lot of requests: wait a moment and try again")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), githubListTime)
	defer cancel()
	token, err := s.userToken(ctx, u.ID)
	if errors.Is(err, errNotConnected) {
		writeJSON(w, 200, view)
		return
	}
	if err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	accounts, code, err := s.app.accounts(ctx, token)
	switch {
	case err != nil:
		fail(w, http.StatusBadGateway, err.Error())
		return
	case code == 401: // they took back their permission on GitHub
		s.dropConnection(s.db, u.ID)
		writeJSON(w, 200, view)
		return
	case code != 200:
		fail(w, http.StatusBadGateway, fmt.Sprintf("GitHub answered %d", code))
		return
	}
	if c, err := loadConnection(s.db, u.ID, ""); err == nil {
		view.Login = c.login
	}
	view.Connected, view.InstallURL = true, s.app.installURL(ctx)
	if len(accounts) > githubMaxAccounts {
		accounts, view.Truncated = accounts[:githubMaxAccounts], true
	}
	for _, acc := range accounts {
		view.Accounts = append(view.Accounts, githubAccountView{ID: acc.ID, Login: acc.Account.Login, Settings: acc.HTMLURL})
		repos, cut, err := s.app.reposOf(ctx, token, acc.ID)
		if err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		view.Repositories = append(view.Repositories, repos...)
		view.Truncated = view.Truncated || cut
	}
	sort.SliceStable(view.Repositories, func(i, j int) bool { return view.Repositories[i].Pushed > view.Repositories[j].Pushed })
	writeJSON(w, 200, view)
}

// reposOf lists the repositories of an installation this person can reach:
// an organization's member sees theirs, not all of the organization's.
func (a *githubApp) reposOf(ctx context.Context, token string, account int64) ([]githubRepoView, bool, error) {
	var out []githubRepoView
	for page := 1; page <= githubMaxPages; page++ {
		var res struct {
			Total        int `json:"total_count"`
			Repositories []struct {
				FullName      string `json:"full_name"`
				Private       bool   `json:"private"`
				DefaultBranch string `json:"default_branch"`
				PushedAt      string `json:"pushed_at"`
				HTMLURL       string `json:"html_url"`
			} `json:"repositories"`
		}
		code, _, err := a.call(ctx, http.MethodGet, fmt.Sprintf("%s/user/installations/%d/repositories?per_page=100&page=%d", a.api, account, page), token, nil, &res)
		if err != nil {
			return nil, false, err
		}
		if code != 200 {
			return nil, false, fmt.Errorf("GitHub answered %d", code)
		}
		for _, x := range res.Repositories {
			v := githubRepoView{FullName: x.FullName, Private: x.Private, Branch: x.DefaultBranch, URL: x.HTMLURL, Account: account}
			if t, err := time.Parse(time.RFC3339, x.PushedAt); err == nil {
				v.Pushed = t.UnixMilli()
			}
			out = append(out, v)
		}
		if len(out) >= res.Total || len(res.Repositories) == 0 {
			return out, false, nil
		}
	}
	return out, true, nil
}

// handleGitHubDisconnect forgets someone's GitHub. The App stays installed on
// GitHub, where only they can remove it.
func (s *Server) handleGitHubDisconnect(w http.ResponseWriter, r *http.Request, u account) {
	if s.app != nil {
		if token, err := s.userToken(r.Context(), u.ID); err == nil {
			s.app.revoke(r.Context(), token)
		}
	}
	s.dropConnection(s.db, u.ID)
	log.Printf("web: %s disconnected GitHub", u.Email)
	writeJSON(w, 200, map[string]any{"connected": false})
}

// revoke cancels a person's token on GitHub. If that fails it ends by itself.
func (a *githubApp) revoke(ctx context.Context, token string) {
	raw, _ := json.Marshal(map[string]string{"access_token": token})
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, a.api+"/applications/"+a.clientID+"/token", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.SetBasicAuth(a.clientID, a.clientSecret)
	req.Header.Set("Accept", "application/vnd.github+json")
	if resp, err := a.http.Do(req); err == nil {
		resp.Body.Close()
	}
}

// signed checks a webhook's signature, made with the secret only GitHub and we hold.
func (a *githubApp) signed(body []byte, header string) bool {
	m := hmac.New(sha256.New, []byte(a.webhookSecret))
	m.Write(body)
	return hmac.Equal([]byte("sha256="+hex.EncodeToString(m.Sum(nil))), []byte(header))
}

// handleGitHubWebhook hears what changed on GitHub. Pushes are accepted and
// not acted on yet (deploy on push is step 5 of the plan).
func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	if s.app == nil {
		fail(w, 404, "GitHub is not connected here")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "too large")
		return
	}
	if !s.app.signed(body, r.Header.Get("X-Hub-Signature-256")) {
		fail(w, 401, "bad signature")
		return
	}
	var ev struct {
		Action       string `json:"action"`
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
		Sender struct {
			ID int64 `json:"id"`
		} `json:"sender"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		fail(w, 400, "bad body")
		return
	}
	switch r.Header.Get("X-GitHub-Event") {
	case "installation", "installation_repositories":
		s.app.forget(ev.Installation.ID)
	case "github_app_authorization": // someone took back their permission
		s.db.Exec(`DELETE FROM github_connections WHERE github_id = ?`, ev.Sender.ID)
	}
	w.WriteHeader(http.StatusAccepted)
}
