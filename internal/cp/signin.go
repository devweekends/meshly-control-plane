package cp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Signing in with Google or GitHub (decision 0028).
//
//	button ─► /api/v1/auth/{provider}/start ─► the provider asks them ─► callback
//	  ├ a Meshly account signs in with it already      ─► signed in
//	  ├ an account has this email, proved before       ─► joined to it, signed in
//	  ├ an account has this email and only a password  ─► its password once, then joined (/login?link=…)
//	  └ no account has it                              ─► sign-up asks which cloud (/signup?with=…)
//
// An account made with a password never proved its email: anyone can sign up
// with someone else's address. So a provider vouching for an email joins that
// account only once its password is given too. Joining it straight away would
// let whoever typed the address first into the real owner's account later
// (pre-hijacking). An account whose email a provider has vouched for
// (users.email_verified) takes the next provider that vouches for it.
//
// Two short-lived cookies carry a sign-in, signed by us and for this host
// alone. The flow cookie (the provider, the nonce in the state and, when
// linking, whose account) lets only the browser that started a sign-in finish
// it. The pending cookie (whom the provider vouched for) waits while sign-up or
// the password step finishes. Neither holds a token.
//
// Signing in with GitHub goes through the GitHub App (githubapp.go) and its
// callback, and keeps the person's GitHub token as their GitHub connection,
// as Connect GitHub does, so their repositories are listed at once.

const (
	providerGoogle = "google"
	providerGitHub = "github"
	signinTime     = 10 * time.Minute
	// signinState starts a sign-in's state. Connect GitHub's state starts with
	// a user id (u-…), so the GitHub App's callback can tell them apart.
	signinState                        = "in."
	flowCookie, secureFlowCookie       = "meshly_signin", "__Host-meshly_signin"
	pendingCookie, securePendingCookie = "meshly_pending", "__Host-meshly_pending"
	googleAuthURL                      = "https://accounts.google.com/o/oauth2/v2/auth"
	googleTokenURL                     = "https://oauth2.googleapis.com/token"
)

var (
	errNoEmail    = errors.New("the provider shared no email address")
	errUnverified = errors.New("the provider has not verified this email address")
	inviteCodeRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// identity is whom a provider vouched for.
type identity struct {
	provider, subject string // subject: the provider's own id for them, which never changes
	label             string // what we show: their email at Google, their login at GitHub
	name              string
	emails            []string // verified by the provider, the main one first
	github            *githubSignin
}

// githubSignin is what a GitHub sign-in brings besides who they are: their
// token, kept as their GitHub connection.
type githubSignin struct {
	id    int64
	login string
	token *oauthToken
}

// --- Google

type googleSignIn struct {
	clientID, clientSecret string
	authURL, tokenURL      string
	http                   *http.Client
}

// newGoogleSignIn reads the OAuth client's settings. With none, signing in
// with Google is off and its button hidden.
func newGoogleSignIn(cfg Config) (*googleSignIn, error) {
	switch {
	case cfg.GoogleClientID == "" && cfg.GoogleClientSecret == "":
		return nil, nil
	case cfg.GoogleClientID == "" || cfg.GoogleClientSecret == "":
		return nil, errors.New("GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET go together")
	}
	return &googleSignIn{clientID: cfg.GoogleClientID, clientSecret: cfg.GoogleClientSecret, authURL: googleAuthURL, tokenURL: googleTokenURL,
		http: &http.Client{Timeout: githubCallTime}}, nil
}

func (g *googleSignIn) authorizeURL(state, nonce, verifier, callback string) string {
	challenge := sha256.Sum256([]byte(verifier))
	return g.authURL + "?" + url.Values{"client_id": {g.clientID}, "redirect_uri": {callback}, "response_type": {"code"},
		"scope": {"openid email profile"}, "state": {state}, "nonce": {nonce}, "prompt": {"select_account"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"}}.Encode()
}

// identity trades the code for Google's ID token and reads who it names. The
// token comes straight from Google over HTTPS, in answer to our client secret,
// so its signature need not be checked (OpenID Connect Core 3.1.3.7); what it
// says is still checked: for us, from Google, not ended, and this sign-in's.
func (g *googleSignIn) identity(ctx context.Context, code, verifier, nonce, callback string) (identity, error) {
	form := url.Values{"code": {code}, "client_id": {g.clientID}, "client_secret": {g.clientSecret}, "redirect_uri": {callback},
		"grant_type": {"authorization_code"}, "code_verifier": {verifier}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return identity{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := g.http.Do(req)
	if err != nil {
		return identity{}, errors.New("could not reach Google")
	}
	defer resp.Body.Close()
	var t struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&t); err != nil || resp.StatusCode != 200 || t.IDToken == "" {
		return identity{}, fmt.Errorf("Google answered %d %s", resp.StatusCode, t.Error)
	}
	parts := strings.Split(t.IDToken, ".")
	if len(parts) != 3 {
		return identity{}, errors.New("Google sent an ID token we could not read")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return identity{}, errors.New("Google sent an ID token we could not read")
	}
	var c struct {
		Iss           string          `json:"iss"`
		Aud           json.RawMessage `json:"aud"`
		Sub           string          `json:"sub"`
		Email         string          `json:"email"`
		EmailVerified any             `json:"email_verified"`
		Name          string          `json:"name"`
		Exp           int64           `json:"exp"`
		Nonce         string          `json:"nonce"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return identity{}, errors.New("Google sent an ID token we could not read")
	}
	switch {
	case c.Iss != "https://accounts.google.com" && c.Iss != "accounts.google.com":
		return identity{}, fmt.Errorf("ID token from %q", c.Iss)
	case !audienceHas(c.Aud, g.clientID):
		return identity{}, errors.New("ID token made for another client")
	case time.Now().Unix() >= c.Exp:
		return identity{}, errors.New("ID token ended")
	case subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(nonce)) != 1:
		return identity{}, errors.New("ID token from another sign-in")
	case c.Sub == "":
		return identity{}, errors.New("ID token names nobody")
	case c.EmailVerified != true && c.EmailVerified != "true":
		return identity{}, errUnverified
	}
	email := normEmail(c.Email)
	if !validEmail(email) {
		return identity{}, errNoEmail
	}
	return identity{provider: providerGoogle, subject: c.Sub, label: email, name: displayName(c.Name, email), emails: []string{email}}, nil
}

// audienceHas reads an ID token's aud, one string or a list.
func audienceHas(aud json.RawMessage, clientID string) bool {
	var one string
	if json.Unmarshal(aud, &one) == nil {
		return one == clientID
	}
	var many []string
	if json.Unmarshal(aud, &many) == nil {
		for _, a := range many {
			if a == clientID {
				return true
			}
		}
	}
	return false
}

// --- GitHub

// identity trades a sign-in's code for the person's token, and asks GitHub who
// they are and which email addresses it has checked. Their email addresses
// need the App's "Email addresses" permission; without it only a public
// profile email, which GitHub also checked, can be used.
func (a *githubApp) identity(ctx context.Context, code, verifier, callback string) (identity, error) {
	t, err := a.exchange(ctx, url.Values{"code": {code}, "code_verifier": {verifier}, "redirect_uri": {callback}})
	if err != nil {
		return identity{}, err
	}
	var who struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if code, _, err := a.call(ctx, http.MethodGet, a.api+"/user", t.AccessToken, nil, &who); err != nil || code != 200 || who.ID == 0 {
		return identity{}, fmt.Errorf("GitHub's /user answered %d (%v)", code, err)
	}
	var list []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	var emails []string
	if code, _, err := a.call(ctx, http.MethodGet, a.api+"/user/emails?per_page=100", t.AccessToken, nil, &list); err == nil && code == 200 {
		for _, e := range list {
			addr := normEmail(e.Email)
			if !e.Verified || !validEmail(addr) || strings.HasSuffix(addr, "@users.noreply.github.com") {
				continue
			}
			if e.Primary {
				emails = append([]string{addr}, emails...)
			} else {
				emails = append(emails, addr)
			}
		}
	}
	if addr := normEmail(who.Email); len(emails) == 0 && validEmail(addr) {
		emails = []string{addr}
	}
	if len(emails) == 0 {
		return identity{}, errNoEmail
	}
	name := who.Name
	if strings.TrimSpace(name) == "" {
		name = who.Login
	}
	return identity{provider: providerGitHub, subject: strconv.FormatInt(who.ID, 10), label: who.Login, name: displayName(name, emails[0]),
		emails: emails, github: &githubSignin{id: who.ID, login: who.Login, token: t}}, nil
}

// --- the flow

// displayName is a provider's name for someone, fit for an account, or their
// email's first part.
func displayName(name, email string) string {
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > 60 {
		name = string([]rune(name)[:60])
	}
	if plainText(name, 60) {
		return name
	}
	local, _, _ := strings.Cut(email, "@")
	if utf8.RuneCountInString(local) > 60 {
		local = string([]rune(local)[:60])
	}
	return local
}

func newSigninKey(secret string) []byte {
	if secret == "" {
		k := make([]byte, 32)
		rand.Read(k)
		return k
	}
	h := sha256.Sum256([]byte("community-cloud sign-in\x00" + secret))
	return h[:]
}

func (s *Server) signinMAC(kind, value string) []byte {
	m := hmac.New(sha256.New, s.signinKey)
	m.Write([]byte(kind + "\x00" + value))
	return m.Sum(nil)
}

// signinVerifier is a sign-in's PKCE secret for Google, made from its nonce.
func (s *Server) signinVerifier(nonce string) string {
	return base64.RawURLEncoding.EncodeToString(s.signinMAC("pkce", nonce))
}

// signinFlow is the flow cookie: a sign-in under way in this browser.
type signinFlow struct {
	Provider string `json:"p"`
	Nonce    string `json:"n"`
	UserID   string `json:"u,omitempty"` // linking it to this signed-in account
	Invite   string `json:"i,omitempty"` // an organization's invite, for sign-up
	Until    int64  `json:"x"`
}

// pendingSignin is the pending cookie: whom a provider vouched for, waiting
// for sign-up or for an account's password.
type pendingSignin struct {
	Provider string `json:"p"`
	Subject  string `json:"s"`
	Email    string `json:"e"`
	Name     string `json:"n"`
	Label    string `json:"l"`
	Until    int64  `json:"x"`
}

func (p pendingSignin) identity() identity {
	return identity{provider: p.Provider, subject: p.Subject, label: p.Label, name: p.Name, emails: []string{p.Email}}
}

func cookieName(r *http.Request, plain, secure string) string {
	if overHTTPS(r) {
		return secure
	}
	return plain
}

// setSigned keeps v in a cookie for a sign-in's length, signed for kind, so a
// changed one, or one of another kind, is refused.
func (s *Server) setSigned(w http.ResponseWriter, r *http.Request, plain, secure, kind string, v any) {
	raw, _ := json.Marshal(v)
	body := base64.RawURLEncoding.EncodeToString(raw)
	http.SetCookie(w, &http.Cookie{Name: cookieName(r, plain, secure), Value: body + "." + base64.RawURLEncoding.EncodeToString(s.signinMAC(kind, body)),
		Path: "/", MaxAge: int(signinTime.Seconds()), HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: overHTTPS(r)})
}

func (s *Server) readSigned(r *http.Request, plain, secure, kind string, v any) bool {
	c, err := r.Cookie(cookieName(r, plain, secure))
	if err != nil {
		return false
	}
	body, sig, ok := strings.Cut(c.Value, ".")
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if !ok || err != nil || !hmac.Equal(got, s.signinMAC(kind, body)) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	return err == nil && json.Unmarshal(raw, v) == nil
}

func dropCookie(w http.ResponseWriter, r *http.Request, plain, secure string) {
	http.SetCookie(w, &http.Cookie{Name: cookieName(r, plain, secure), Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: overHTTPS(r)})
}

func (s *Server) providerOn(p string) bool {
	switch p {
	case providerGoogle:
		return s.google != nil
	case providerGitHub:
		return s.app != nil
	}
	return false
}

func (s *Server) googleCallback() string { return s.dashboardURL() + "/api/v1/auth/google/callback" }

// signinBack ends a sign-in that did not work, on the page it started from,
// with a note the page explains.
func signinBack(w http.ResponseWriter, r *http.Request, f signinFlow, note string) {
	to := "/login?signin=" + note
	if f.UserID != "" {
		to = "/account?signin=" + note
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// handleProviders says which buttons the sign-in pages show.
func (s *Server) handleProviders(w http.ResponseWriter, r *http.Request) {
	// reset: this server sends email, so a forgotten password can be reset.
	writeJSON(w, 200, map[string]bool{providerGoogle: s.google != nil, providerGitHub: s.app != nil, "reset": s.mailer != nil})
}

// handleSigninStart sends someone to a provider. ?link=1 adds it to the
// signed-in account (Account > Sign-in methods); ?invite= keeps an
// organization's invite for the sign-up that may follow.
func (s *Server) handleSigninStart(w http.ResponseWriter, r *http.Request) {
	p, q := r.PathValue("provider"), r.URL.Query()
	f := signinFlow{Provider: p, Nonce: newSecret(), Until: time.Now().Add(signinTime).Unix()}
	if q.Get("link") != "" {
		u, ok := s.currentUser(r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		f.UserID = u.ID
	} else if inviteCodeRe.MatchString(q.Get("invite")) {
		f.Invite = q.Get("invite")
	}
	if !s.providerOn(p) {
		signinBack(w, r, f, "off")
		return
	}
	s.setSigned(w, r, flowCookie, secureFlowCookie, "flow", f)
	state := signinState + f.Nonce
	if p == providerGoogle {
		http.Redirect(w, r, s.google.authorizeURL(state, f.Nonce, s.signinVerifier(f.Nonce), s.googleCallback()), http.StatusFound)
		return
	}
	http.Redirect(w, r, s.app.authorizeURL(state, s.githubCallback()), http.StatusFound)
}

func (s *Server) handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	s.finishFlow(w, r, providerGoogle, func(ctx context.Context, f signinFlow, code string) (identity, error) {
		return s.google.identity(ctx, code, s.signinVerifier(f.Nonce), f.Nonce, s.googleCallback())
	})
}

// githubSigninCallback is the GitHub App's callback when it carries a sign-in's state.
func (s *Server) githubSigninCallback(w http.ResponseWriter, r *http.Request) {
	s.finishFlow(w, r, providerGitHub, func(ctx context.Context, f signinFlow, code string) (identity, error) {
		return s.app.identity(ctx, code, s.app.verifier(signinState+f.Nonce), s.githubCallback())
	})
}

// finishFlow checks that this browser started this sign-in, asks the provider
// whom it vouches for, and goes on with finishSignin.
func (s *Server) finishFlow(w http.ResponseWriter, r *http.Request, provider string, fetch func(context.Context, signinFlow, string) (identity, error)) {
	q := r.URL.Query()
	var f signinFlow
	mine := s.readSigned(r, flowCookie, secureFlowCookie, "flow", &f) && f.Provider == provider && time.Now().Unix() < f.Until &&
		subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(signinState+f.Nonce)) == 1
	dropCookie(w, r, flowCookie, secureFlowCookie) // a sign-in finishes once
	switch {
	case q.Get("error") != "":
		signinBack(w, r, f, "denied")
		return
	case !s.providerOn(provider):
		signinBack(w, r, f, "off")
		return
	case !mine || q.Get("code") == "":
		signinBack(w, r, f, "expired")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), githubListTime)
	defer cancel()
	id, err := fetch(ctx, f, q.Get("code"))
	switch {
	case errors.Is(err, errNoEmail):
		signinBack(w, r, f, "email")
	case errors.Is(err, errUnverified):
		signinBack(w, r, f, "unverified")
	case err != nil:
		log.Printf("sign-in with %s: %v", provider, err)
		signinBack(w, r, f, "failed")
	case f.UserID != "":
		s.linkToSignedIn(w, r, f, id)
	default:
		s.finishSignin(w, r, f, id)
	}
}

// signinOwner is the account that signs in with a provider's account, or "".
func (s *Server) signinOwner(provider, subject string) string {
	var id string
	s.db.QueryRow(`SELECT user_id FROM sign_ins WHERE provider = ? AND subject = ?`, provider, subject).Scan(&id)
	return id
}

// finishSignin signs someone in, joins the provider to the account with their
// email, or leaves the rest to the password step or sign-up.
func (s *Server) finishSignin(w http.ResponseWriter, r *http.Request, f signinFlow, id identity) {
	if owner := s.signinOwner(id.provider, id.subject); owner != "" {
		s.signInAs(w, r, owner, id)
		return
	}
	for _, email := range id.emails {
		var userID string
		var verified bool
		if s.db.QueryRow(`SELECT id, email_verified FROM users WHERE email = ?`, email).Scan(&userID, &verified) != nil {
			continue
		}
		if !verified {
			// Only a password made this account, so its email was never
			// proved: its owner gives that password once (handleLogin).
			s.setPending(w, r, id, email)
			http.Redirect(w, r, "/login?link="+id.provider, http.StatusFound)
			return
		}
		if !s.addSignin(userID, id) {
			signinBack(w, r, f, "another")
			return
		}
		s.logSecurity(r, secEvent{UserID: userID, Kind: evMethodAdded, Method: id.provider, Detail: id.label + " (same email)"})
		s.signInAs(w, r, userID, id)
		return
	}
	s.setPending(w, r, id, id.emails[0])
	to := "/signup?with=" + id.provider
	if f.Invite != "" {
		to += "&invite=" + url.QueryEscape(f.Invite)
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// linkToSignedIn adds a provider's account to the signed-in account, from
// Account > Sign-in methods.
func (s *Server) linkToSignedIn(w http.ResponseWriter, r *http.Request, f signinFlow, id identity) {
	u, ok := s.currentUser(r)
	owner := s.signinOwner(id.provider, id.subject)
	switch {
	case !ok || u.ID != f.UserID:
		signinBack(w, r, f, "expired")
	case owner != "" && owner != u.ID:
		signinBack(w, r, f, "taken")
	case owner == "" && !s.addSignin(u.ID, id):
		signinBack(w, r, f, "another")
	default:
		s.keepGitHub(u.ID, id)
		log.Printf("accounts: %s can sign in with %s (%s)", u.Email, id.provider, id.label)
		s.logSecurity(r, secEvent{UserID: u.ID, Kind: evMethodAdded, Method: id.provider, Detail: id.label})
		signinBack(w, r, f, "linked")
	}
}

// addSignin joins a provider's account to a Meshly account, and marks the
// account's email proved if the provider vouched for it. False: the account
// signs in with another account of that provider already, or someone else
// took this one meanwhile.
func (s *Server) addSignin(userID string, id identity) bool {
	if _, err := s.db.Exec(`INSERT INTO sign_ins(provider, subject, user_id, label, created_at) VALUES(?,?,?,?,?)`,
		id.provider, id.subject, userID, id.label, nowMS()); err != nil {
		if !isUnique(err) {
			log.Printf("accounts: joining %s to %s: %v", id.provider, userID, err)
		}
		return false
	}
	for _, email := range id.emails {
		res, err := s.db.Exec(`UPDATE users SET email_verified = TRUE WHERE id = ? AND email = ?`, userID, email)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 1 { // the account's own email: no link needed
			if _, err := s.grantWelcome(s.db, userID); err != nil {
				log.Printf("accounts: welcome credits for %s: %v", userID, err)
			}
		}
	}
	return true
}

// signInAs starts a web session and sends them home.
func (s *Server) signInAs(w http.ResponseWriter, r *http.Request, userID string, id identity) {
	u, err := s.accountByID(userID)
	if err != nil {
		signinBack(w, r, signinFlow{}, "failed")
		return
	}
	if u.Suspended > 0 {
		s.logSecurity(r, secEvent{UserID: u.ID, Kind: evSigninFailed, Method: id.provider, Detail: "suspended"})
		signinBack(w, r, signinFlow{}, "suspended")
		return
	}
	s.db.Exec(`UPDATE sign_ins SET label = ? WHERE provider = ? AND subject = ?`, id.label, id.provider, id.subject) // a renamed GitHub login
	s.keepGitHub(u.ID, id)
	http.SetCookie(w, cookie(r, s.newSession(r, u.ID, "web"), int(sessionTTL.Seconds())))
	s.logSecurity(r, secEvent{UserID: u.ID, Kind: evSignin, Method: id.provider})
	expireOldCookie(w, r)
	dropCookie(w, r, pendingCookie, securePendingCookie)
	log.Printf("accounts: %s signed in with %s", u.Email, id.provider)
	http.Redirect(w, r, "/", http.StatusFound)
}

// keepGitHub keeps a GitHub sign-in's token as the person's GitHub connection,
// unless they are connected as another GitHub account.
func (s *Server) keepGitHub(userID string, id identity) {
	if id.github == nil || s.vault == nil {
		return
	}
	token, refresh, expires, refreshExpires := s.sealTokens(userID, id.github.token)
	if _, err := s.db.Exec(`INSERT INTO github_connections(user_id, github_id, login, token, refresh, token_expires, refresh_expires, created_at) VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT (user_id) DO UPDATE SET login = EXCLUDED.login, token = EXCLUDED.token, refresh = EXCLUDED.refresh,
  token_expires = EXCLUDED.token_expires, refresh_expires = EXCLUDED.refresh_expires
WHERE github_connections.github_id = EXCLUDED.github_id`,
		userID, id.github.id, id.github.login, token, refresh, expires, refreshExpires, nowMS()); err != nil {
		log.Printf("github: keeping %s's connection: %v", userID, err)
	}
}

// --- the pending sign-in

func (s *Server) setPending(w http.ResponseWriter, r *http.Request, id identity, email string) {
	s.setSigned(w, r, pendingCookie, securePendingCookie, "pending", pendingSignin{Provider: id.provider, Subject: id.subject,
		Email: email, Name: id.name, Label: id.label, Until: time.Now().Add(signinTime).Unix()})
}

func (s *Server) pendingOf(r *http.Request) (pendingSignin, bool) {
	var p pendingSignin
	ok := s.readSigned(r, pendingCookie, securePendingCookie, "pending", &p) && p.Subject != "" && validEmail(p.Email) &&
		time.Now().Unix() < p.Until && s.providerOn(p.Provider)
	return p, ok
}

// handlePending tells sign-up and the password step whom a provider vouched for.
func (s *Server) handlePending(w http.ResponseWriter, r *http.Request) {
	p, ok := s.pendingOf(r)
	if !ok {
		fail(w, 404, "no sign-in is waiting: start again")
		return
	}
	writeJSON(w, 200, map[string]string{"provider": p.Provider, "email": p.Email, "name": p.Name, "label": p.Label})
}

func (s *Server) handleCancelPending(w http.ResponseWriter, r *http.Request) {
	dropCookie(w, r, pendingCookie, securePendingCookie)
	writeJSON(w, 200, map[string]bool{"cancelled": true})
}

// --- Account > Sign-in methods

type providerView struct {
	Provider string `json:"provider"`
	Enabled  bool   `json:"enabled"` // this server offers it
	Linked   bool   `json:"linked"`
	Label    string `json:"label,omitempty"`
}

type signinsView struct {
	Password  bool           `json:"password"`
	Providers []providerView `json:"providers"`
	// NewEmail is the address the account changes to once it is confirmed.
	NewEmail string `json:"new_email,omitempty"`
}

func (s *Server) signinsOf(userID string) signinsView {
	var hash string
	s.db.QueryRow(`SELECT pass_hash FROM users WHERE id = ?`, userID).Scan(&hash)
	v := signinsView{Password: hash != ""}
	s.db.QueryRow(`SELECT email FROM email_links WHERE user_id = ? AND kind = ? AND used_at = 0 AND expires_at > ?
ORDER BY created_at DESC LIMIT 1`, userID, emailChange, nowMS()).Scan(&v.NewEmail)
	labels := map[string]string{}
	if rows, err := s.db.Query(`SELECT provider, label FROM sign_ins WHERE user_id = ?`, userID); err == nil {
		for rows.Next() {
			var p, l string
			if rows.Scan(&p, &l) == nil {
				labels[p] = l
			}
		}
		rows.Close()
	}
	for _, p := range []string{providerGoogle, providerGitHub} {
		l, linked := labels[p]
		v.Providers = append(v.Providers, providerView{Provider: p, Enabled: s.providerOn(p), Linked: linked, Label: l})
	}
	return v
}

func (s *Server) handleMySignins(w http.ResponseWriter, r *http.Request, u account) {
	writeJSON(w, 200, s.signinsOf(u.ID))
}

// handleUnlink stops a provider signing in to this account, unless it is the
// only way in. Their GitHub connection for imports stays (the import page removes it).
func (s *Server) handleUnlink(w http.ResponseWriter, r *http.Request, u account) {
	p := r.PathValue("provider")
	v := s.signinsOf(u.ID)
	others := 0
	for _, x := range v.Providers {
		if x.Linked && x.Provider != p {
			others++
		}
	}
	if !v.Password && others == 0 {
		fail(w, 409, "this is your only way to sign in: set a password or connect another account first")
		return
	}
	res, err := s.db.Exec(`DELETE FROM sign_ins WHERE user_id = ? AND provider = ?`, u.ID, p)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, 404, "that sign-in is not connected")
		return
	}
	log.Printf("accounts: %s no longer signs in with %s", u.Email, p)
	s.logSecurity(r, secEvent{UserID: u.ID, Kind: evMethodRemoved, Method: p})
	writeJSON(w, 200, s.signinsOf(u.ID))
}

// handleSetPassword sets a first password (an account made with Google or
// GitHub needs one for the desktop app and the CLI) or changes it. Changing it
// ends the account's other sessions and any reset under way, and either way an
// email tells the owner (decision 0043). Wrong current passwords count against
// the same limits as signing in.
func (s *Server) handleSetPassword(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Current  string `json:"current"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	var old, name string
	if err := s.db.QueryRow(`SELECT pass_hash, name FROM users WHERE id = ?`, u.ID).Scan(&old, &name); err != nil {
		fail(w, 500, err.Error())
		return
	}
	now := time.Now()
	if old != "" && !s.provedPassword(w, r, u, old, req.Current, "changing it") {
		return
	}
	if p := s.newPasswordProblem(r.Context(), req.Password, old); p != "" {
		fail(w, 400, p)
		return
	}
	hash, err := hashPassword(req.Password)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if _, err := s.db.Exec(`UPDATE users SET pass_hash = ? WHERE id = ?`, hash, u.ID); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if old != "" {
		s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, u.ID, hashToken(sessionToken(r)))
	}
	s.db.Exec(`UPDATE password_resets SET used_at = ? WHERE user_id = ? AND used_at = 0`, now.UnixMilli(), u.ID)
	s.endEmailChange(s.db, u.ID)
	s.sendMail(s.changedMail(u.Email, name, old == "", false, r, now))
	log.Printf("accounts: %s set a password", u.Email)
	kind := evPasswordChanged
	if old == "" {
		kind = evPasswordSet
	}
	s.logSecurity(r, secEvent{UserID: u.ID, Kind: kind, Method: methodPassword})
	writeJSON(w, 200, s.signinsOf(u.ID))
}
