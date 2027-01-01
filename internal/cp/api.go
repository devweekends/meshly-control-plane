// Package cp is the control plane: one API and one database for the community
// cloud and every organization's cloud. It records machines and apps, decides
// what runs where, answers agents' long-polled syncs, and bills usage. It never
// carries app traffic: visitors reach apps through Piko.
//
// Files map to the modules in the design (LLD):
//
//	api.go        config, startup, the Agent API (enroll, sync) and the admin-token API
//	db.go         PostgreSQL connection
//	store.go      schema and small helpers
//	accounts.go   router auth: sign-up, log-in, sessions, roles
//	orgs.go       organizations and the org filter every query uses
//	capacity.go   capacity promises, units and their statuses
//	registry.go   machines: join, check-in, removal
//	scheduler.go  placement strategies (Community, Org, Standby), standby promotion
//	desired.go    desired state, versions and the notifier that wakes held syncs
//	images.go     image digests: what a tag points to, asked of its registry
//	rollout.go    redeploy: an app's copies replaced by a new build, one at a time
//	liveness.go   health: offline, lost, Piko tunnel status, lease ends
//	leases.go     leases and the per-minute credit meter
//	jobs.go       jobs: runs started by hand or on a cron schedule (cron.go)
//	metrics*.go   metrics ingest: VictoriaMetrics, or SQLite when none is set
//	logs.go       log lines: each copy's latest in Postgres, the history in VictoriaLogs
//	routes.go     public URLs and Piko tokens
//	domains*.go   custom domains: claims, DNS checks, certificates, the HTTPS proxy to Piko
//	web.go        the dashboard's API (/api/v1) and the dashboard itself
package cp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/devweekends/meshly-control-plane/internal/detect"
	"github.com/devweekends/meshly-control-plane/internal/objstore"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

type Config struct {
	Addr          string
	DatabaseURL   string // PostgreSQL, e.g. postgres://cc:pw@127.0.0.1:5432/cc
	MetricsPath   string // SQLite file for metrics when VMURL is empty
	VMURL         string // VictoriaMetrics, e.g. http://127.0.0.1:8428
	VLURL         string // VictoriaLogs for the log history, e.g. http://127.0.0.1:9428; empty = each copy's latest lines only
	RegistryURL   string // the image registry builds push to, on this server only, e.g. http://127.0.0.1:5000; empty = no builds
	RegistryHost  string // the registry's public name in image references, e.g. registry.meshlycloud.com; empty = no builds
	PikoAdmin     string // Piko's admin address for tunnel status, e.g. http://127.0.0.1:8002
	PublicURL     string // this control plane's public address, used in commands shown to people
	DashboardURL  string // where people open the dashboard if it is served elsewhere (Vercel): links they follow; empty = PublicURL
	TunnelURL     string // Piko's public upstream address, where agents open app tunnels
	AdminToken    string // the admin CLI's token: everything
	MemberToken   string // optional CLI token: run workloads and see the pool
	PikoSecret    string
	Hold          time.Duration // longest a sync request is held open
	OfflineAfter  time.Duration // no sync for this long: machine offline
	LostAfter     time.Duration // silent this long: its instances are lost
	FastDownAfter time.Duration // silent this long and its Piko tunnels gone: down now
	TokenTTL      time.Duration // Piko token lifetime, renewed on every sync
	MeterEvery    time.Duration // how often leases are billed
	AppURL        string        // a service's public address; "{name}" becomes its name
	DownloadDir   string        // holds Meshly.zip and the Linux agent/CLI; empty = none
	SecretsKey    string        // 32 bytes in base64 that encrypt apps' secrets; empty = no secrets
	EgressRate    float64       // API calls a second each copy of a community app may make through /egress
	GitHubToken   string        // optional; raises what the control plane may ask GitHub (github.go)
	// The GitHub App (githubapp.go): all four, or none and connecting GitHub is off.
	GitHubClientID, GitHubClientSecret, GitHubWebhookSecret string
	GitHubAppKey                                            string // its private key (.pem) in base64
	// Signing in with Google (signin.go): both, or neither and the button is
	// hidden. Signing in with GitHub uses the GitHub App above.
	GoogleClientID, GoogleClientSecret string
	// Email (mail.go, decision 0043): Resend's API key and the sender, such
	// as "Meshly <no-reply@meshlycloud.com>", whose domain Resend has verified.
	// No key: no email, and no password resets. MailLog writes emails to the
	// log instead, for development only.
	ResendKey, MailFrom, MailReplyTo string
	MailLog                          bool
	// LabsAlertSlack is a Slack incoming webhook for the labs alert
	// (labsalert.go, decision 0058); with email on, platform admins are
	// emailed too. A secret: never logged.
	LabsAlertSlack string
	// PrivateRegistries lets image checks reach registries on loopback and
	// private addresses, over plain HTTP too: for a local registry in development.
	PrivateRegistries bool
	// Custom domains (domains.go, domains_serve.go). DomainsTarget is the name
	// people point a CNAME at, such as custom.meshlycloud.com; empty turns
	// custom domains off.
	DomainsTarget     string
	DomainsHTTPS      string        // the HTTPS listener for custom domains, e.g. :443; empty = none
	DomainsHTTP       string        // a plain HTTP listener, e.g. :80: ACME challenges, and redirects to HTTPS
	PikoProxy         string        // Piko's proxy address, where custom-domain requests go; needed with DomainsHTTPS
	ACMEDirectory     string        // where certificates come from; empty = Let's Encrypt
	ACMEEmail         string        // optional contact for the ACME account
	DomainsResolver   string        // a DNS server (host:port) for the checks; empty = the system's
	DomainsCheckEvery time.Duration // how often claims that are due are checked; 0 = a minute
	// VPSLinkURL is the shape of a shared VPS port's link (links.go, decision
	// 0036), with {port} and {name} in its host, e.g.
	// https://{port}-{name}.meshlycloud.com/; empty = no links.
	VPSLinkURL string
	// ClientIPHeader names the header the proxy in front of this control
	// plane sets to a visitor's address (nginx: X-Real-IP $remote_addr, its
	// real_ip taken from Cloudflare's), replacing any a visitor sent. Only
	// then can a VPS link be limited to some addresses (decision 0042);
	// empty: off.
	ClientIPHeader string
	// SignupsPerHour is how many accounts one network (an IPv4 address, an
	// IPv6 /64) may make in an hour; 0: any number. It needs a visitor
	// address to go by (ClientIPHeader, behind a proxy).
	SignupsPerHour int
	// The web app's analytics and bot check (site.go); all empty, as a
	// self-hosted control plane starts: none. GoogleAnalytics is a Google
	// Analytics 4 measurement ID (G-…); PostHogKey a PostHog project key, its
	// events sent to PostHogHost (empty: https://us.i.posthog.com).
	// TurnstileSiteKey and TurnstileSecret are a Cloudflare Turnstile widget's
	// keys: with both, sign-up, a forgotten password and the use case form
	// need a token from the widget.
	GoogleAnalytics  string
	PostHogKey       string
	PostHogHost      string
	TurnstileSiteKey string
	TurnstileSecret  string
	// VPSEgress says whose VPSs send all their internet traffic through a
	// gateway, leaving from its address instead of the provider's home
	// (decision 0044): optin (or empty), those whose owners turn it on;
	// community, every VPS in the community cloud as well; all, every VPS.
	// It applies once a gateway is set up.
	VPSEgress string
	// VPSPublicIPs is how many public addresses of their own one person's
	// VPSs may hold at once (decision 0044); 0, the default since decision
	// 0071, gives out no more: VPSs are reached through shared doors instead
	// (links, the SSH door, forwarded ports). Addresses already given stay.
	VPSPublicIPs int
	// SSHDoor is where the SSH door listens (decision 0071), e.g. :2222;
	// empty: no door. SSHDoorHost is what people type to reach it, e.g.
	// ssh.meshlycloud.com:2222 (empty: PublicURL's host and SSHDoor's port).
	SSHDoor, SSHDoorHost string
	// VPSForwards lets people open a VPS's ports at ports of its gateway's
	// shared address (decision 0071). Off by default: it
	// needs the gateway's firewall to let 20000-32767 in and a gateway
	// binary that knows forwards, which an operator sets up first.
	VPSForwards bool
	// Drain is how long requests in flight may take to finish when the control
	// plane stops (shutdown.go); 0 = 10 seconds.
	Drain time.Duration
	// Copies is where VPS copies are kept (vpscopies.go): a folder or an S3
	// bucket; no URL = no copies. CopyEvery is how often a machine sends what
	// changed; 0 = a minute.
	Copies objstore.Config
	// Billing is how people pay and what happens at zero (billing.go, decision 0052).
	Billing   BillingConfig
	CopyEvery time.Duration
}

type Server struct {
	cfg     Config
	db      *sql.DB
	metrics metricsBackend
	logs    *logStore // nil without VictoriaLogs
	// registry forwards the /v2/ requests imagegate.go allows; nil without RegistryURL.
	registry http.Handler
	waits    *notifier
	assign   chan struct{}
	// billingKick runs the stop at zero now (billing.go): after a purchase or a gift.
	billingKick chan struct{}
	// packs are what people can buy; providers, the card and wallet checkouts set
	// up (payments.go): polar, with its token.
	packs     []pack
	providers map[string]paymentProvider
	vault     *vault // nil without SECRETS_KEY
	// egressTransport calls the APIs behind /egress (public addresses only).
	egressTransport http.RoundTripper
	egressLimit     *egressLimiter
	// digestOf asks an image's registry which digest its tag points to now
	// (images.go); tests put a fake registry here.
	digestOf func(ctx context.Context, image string) (string, error)
	// imageInfoOf reads what an image at a digest is built for and the ports
	// it declares, kept by digest (imageinspect.go); tests put a fake here.
	imageInfoOf func(ctx context.Context, image, digest string) (imageInfo, error)
	// builtInfoOf reads a finished build's image from our own registry
	// (RegistryURL): what it holds builds for (builds.go); nil without one.
	builtInfoOf func(ctx context.Context, workloadID, digest string) (imageInfo, error)
	// labMiss is when (ms) each lab image's builds last couldn't be read: a
	// create doesn't wait on its registry again for labMissKeep (labs.go).
	labMiss sync.Map
	// The labs log (labslog.go): when each repeated line and each lab key's
	// use were last written; labTerms, the lab terminals open now.
	labLogSeen sync.Map
	labKeyUse  sync.Map
	labTerms   atomic.Int64
	// labPrefetch is the labs' downloads lab machines get ahead, read at
	// most once a minute (labprefetch.go).
	labPrefetch labPrefetchCache

	imageLimit *egressLimiter // the deploy form's image look-ups, per person
	// commitOf asks GitHub which commit a branch points to (builds.go); tests
	// put a fake here.
	commitOf func(ctx context.Context, owner, repo, ref string) (string, error)
	buildKey []byte // makes builds' registry tokens
	github   *githubClient
	inspect  *inspector
	app      *githubApp    // connecting GitHub (githubapp.go); nil: off
	google   *googleSignIn // signing in with Google (signin.go); nil: off
	// signinKey signs the short-lived cookies of a sign-in with Google or GitHub.
	signinKey []byte
	// mailer sends email (mail.go); nil: none. mailSlots bounds sends in flight.
	mailer    mailer
	mailSlots chan struct{}
	// alertSend, when set, takes the team's alerts instead of Slack and
	// email (labsalert.go): for tests.
	alertSend func(subject, text string)
	// latest is the release of this server's downloads (versions.go).
	latest latestRelease
	// resetKey keys reset codes and the email keys of limits (passwordreset.go).
	resetKey []byte
	// breached says whether a password is known from data breaches
	// (throttle.go); tests put a fake here.
	breached func(ctx context.Context, pw string) bool
	// site is what GET /api/v1/site answers; botCheck redeems a Turnstile
	// token, nil when the platform doesn't check for bots (site.go).
	siteInfo siteInfo
	botCheck func(ctx context.Context, token, ip string) error
	// githubLimit keeps one person from asking for their repositories non-stop.
	githubLimit *egressLimiter
	// defaultBranchOf and repoOf read a repository before it is built
	// (inspect.go); tests put fakes here.
	defaultBranchOf func(ctx context.Context, owner, repo string) (string, error)
	repoOf          func(ctx context.Context, owner, repo, commit string) (detect.Repo, error)
	// lookupTXT and lookupIP answer the custom-domain checks (domains.go);
	// tests put a fake DNS here.
	lookupTXT func(ctx context.Context, name string) ([]string, error)
	lookupIP  func(ctx context.Context, host string) ([]net.IP, error)
	dom       *customDomains // serving custom domains (domains_serve.go)
	// links is the shape of VPS links and linkProxy carries their visits
	// (links.go); nil: no links.
	links     *linkPattern
	linkProxy *httputil.ReverseProxy
	// stopping is closed when the control plane starts to stop (shutdown.go):
	// loops start no new round, and held agent syncs are answered at once.
	stopping chan struct{}
	stopOnce sync.Once
	loops    sync.WaitGroup // the background loops, which shutdown waits for

	// securityPruned: when the security log last deleted its expired rows (ms).
	securityPruned atomic.Int64

	// tunnels are the agents' own tunnels, for VPS sessions (tunnel.go).
	tunnels     *agentTunnels
	tunnelsOnce sync.Once
	// copies keeps VPS copies' packs (vpscopies.go); nil: no copies.
	copies objstore.Store
}

func New(cfg Config) (*Server, error) {
	vault, err := newVault(cfg.SecretsKey)
	if err != nil {
		return nil, err
	}
	if cfg.AppURL == "" {
		cfg.AppURL = "http://{name}.localhost:8000/"
	}
	if cfg.FastDownAfter <= 0 {
		cfg.FastDownAfter = 15 * time.Second
	}
	if cfg.MeterEvery <= 0 {
		cfg.MeterEvery = time.Minute
	}
	if cfg.TokenTTL <= 0 {
		cfg.TokenTTL = 10 * time.Minute
	}
	if cfg.Drain <= 0 {
		cfg.Drain = defaultDrain
	}
	if err := checkDomainsConfig(&cfg); err != nil {
		return nil, err
	}
	packs, err := parsePacks(cfg.Billing.Packs)
	if err != nil {
		return nil, fmt.Errorf("BILLING_PACKS: %w", err)
	}
	providers := map[string]paymentProvider{}
	if cfg.Billing.Polar.Token != "" {
		if providers["polar"], err = newPolar(cfg.Billing.Polar, packs); err != nil {
			return nil, err
		}
		if api := cfg.Billing.Polar.API; api != "" && strings.TrimSuffix(api, "/") != PolarAPI {
			log.Printf("payments: Polar is %s: TEST payments give real credits here", api)
		}
	}
	if cfg.CopyEvery <= 0 {
		cfg.CopyEvery = time.Minute
	}
	copies, err := objstore.Open(cfg.Copies)
	if err != nil {
		return nil, fmt.Errorf("VPS copies: %w", err)
	}
	switch {
	case copies != nil && vault == nil:
		log.Print("VPS copies are off: they are sealed with keys that need SECRETS_KEY")
		copies = nil
	case copies != nil:
		log.Printf("VPS copies are kept in %s, sent every %s", copies, cfg.CopyEvery)
	default:
		log.Print("no VPS copies (-vps-copies): a VPS can't outlive its machine")
	}
	db, err := openStore(cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	var ms metricsBackend
	if cfg.VMURL != "" {
		ms = newVMStore(cfg.VMURL)
	} else {
		if cfg.MetricsPath == "" {
			cfg.MetricsPath = "metrics.db"
		}
		if ms, err = openMetrics(cfg.MetricsPath); err != nil {
			db.Close()
			return nil, err
		}
	}
	var logs *logStore
	if cfg.VLURL != "" {
		logs = newLogStore(cfg.VLURL)
	}
	var registry http.Handler
	if cfg.RegistryURL != "" {
		u, err := url.Parse(cfg.RegistryURL)
		if err != nil || u.Host == "" {
			db.Close()
			return nil, fmt.Errorf("registry URL %q: want e.g. http://127.0.0.1:5000", cfg.RegistryURL)
		}
		registry = newRegistryProxy(u)
	}
	if cfg.GitHubToken == "" {
		log.Print("no GitHub token (-github-token): 60 API requests an hour, shared by every deploy and import")
	}
	gh := newGitHub(cfg.GitHubToken)
	app, err := newGitHubApp(cfg, vault)
	if err != nil {
		log.Printf("connecting GitHub is off: %v", err) // nothing else needs it
	}
	google, err := newGoogleSignIn(cfg)
	if err != nil {
		log.Printf("signing in with Google is off: %v", err)
	}
	resolver := newResolver(cfg.DomainsResolver)
	rc := newRegistryClient(cfg.PrivateRegistries)
	s := &Server{cfg: cfg, db: db, metrics: ms, logs: logs, registry: registry, waits: newNotifier(), assign: make(chan struct{}, 1), billingKick: make(chan struct{}, 1), packs: packs, providers: providers, stopping: make(chan struct{}), vault: vault,
		egressTransport: newEgressTransport(), egressLimit: newEgressLimiter(cfg.EgressRate),
		digestOf: rc.imageDigest, imageInfoOf: newImageInfoCache(rc.imageInfo).get, builtInfoOf: builtInfoReader(cfg.RegistryURL),
		imageLimit: &egressLimiter{rate: imageLookRate, burst: imageLookBurst, buckets: map[string]*bucket{}},
		commitOf:   gh.commit, buildKey: newBuildKey(cfg.PikoSecret),
		github: gh, inspect: newInspector(), defaultBranchOf: gh.defaultBranch, repoOf: gh.open, app: app,
		google: google, signinKey: newSigninKey(cfg.PikoSecret),
		mailer: newMailer(cfg), mailSlots: make(chan struct{}, mailSlots), resetKey: newResetKey(cfg.PikoSecret),
		breached:    pwnedCheck(&http.Client{Timeout: 5 * time.Second}),
		githubLimit: &egressLimiter{rate: githubListRate, burst: githubListBurst, buckets: map[string]*bucket{}},
		lookupTXT:   resolver.LookupTXT,
		lookupIP:    func(ctx context.Context, host string) ([]net.IP, error) { return resolver.LookupIP(ctx, "ip", host) },
		copies:      copies}
	s.siteInfo = siteSettings(cfg)
	if s.siteInfo.Turnstile != "" && strings.TrimSpace(cfg.TurnstileSecret) != "" {
		s.botCheck = turnstileCheck(&http.Client{Timeout: 10 * time.Second}, strings.TrimSpace(cfg.TurnstileSecret), turnstileVerifyURL)
	}
	s.setupDomains()
	if err := s.setupLinks(); err != nil {
		return nil, err
	}
	s.checkCopyKeys() // O-15 (vpscopies.go)
	return s, nil
}

func (s *Server) Close() {
	s.metrics.Close()
	if s.logs != nil {
		s.logs.Close()
	}
	s.db.Close()
}

// listenOn opens a TCP listener. An IPv4 address (e.g. 0.0.0.0:8080) gets an
// IPv4-only socket. Go otherwise opens a dual-stack one, and WSL then sometimes
// forwards only [::1] to Windows.
func listenOn(addr string) (net.Listener, string, error) {
	network := "tcp"
	if host, _, err := net.SplitHostPort(addr); err == nil {
		if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
			network = "tcp4"
		}
	}
	ln, err := net.Listen(network, addr)
	return ln, network, err
}

// Handler serves the Agent API, the admin-token API for the CLI, and the dashboard.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	// Agent API
	mux.HandleFunc("POST /agent/v1/enroll", s.handleEnroll)
	mux.HandleFunc("POST /agent/v1/sync", s.handleSync)
	mux.HandleFunc("POST /agent/v1/leave", s.handleAgentLeave)         // meshly leave --everything (decision 0077)
	mux.HandleFunc("POST "+proto.GatewaySyncPath, s.handleGatewaySync) // gateways (gateways.go, decision 0044)
	mux.HandleFunc("GET "+proto.TunnelPath, s.handleAgentTunnel)
	// VPS copies (vpscopies.go): packs up, copies kept, and what a restore downloads.
	mux.HandleFunc("PUT /agent/v1/vps/{id}/packs/{pack}", s.handleVPSPutPack)
	mux.HandleFunc("GET /agent/v1/vps/{id}/packs/{pack}", s.handleVPSGetPack)
	mux.HandleFunc("POST /agent/v1/vps/{id}/copies", s.handleVPSCommitCopy)
	mux.HandleFunc("GET /agent/v1/vps/{id}/copy", s.handleVPSCopyMap)
	// The same for sandbox volumes' copies (sandboxsurvival.go, decision 0067).
	mux.HandleFunc("PUT /agent/v1/volumes/{id}/packs/{pack}", s.handleVPSPutPack)
	mux.HandleFunc("GET /agent/v1/volumes/{id}/packs/{pack}", s.handleVPSGetPack)
	mux.HandleFunc("POST /agent/v1/volumes/{id}/copies", s.handleVPSCommitCopy)
	mux.HandleFunc("GET /agent/v1/volumes/{id}/copy", s.handleVPSCopyMap)
	mux.HandleFunc("POST /agent/v1/vps/{id}/log", s.handleVPSLog)
	mux.HandleFunc("GET /agent/v1/vps/{id}/log/{batch}", s.handleVPSLogBatch)
	// Admin-token API for the fyp CLI (the member token may run workloads).
	mux.HandleFunc("GET /v1/info", s.member(s.handleInfo))
	mux.HandleFunc("POST /v1/keys", s.admin(s.handleCreateKey))
	mux.HandleFunc("GET /v1/machines", s.member(s.handleMachines))
	mux.HandleFunc("DELETE /v1/machines/{id}", s.admin(s.handleRemoveMachine))
	// The Labs API (labs.go, contracts/labs-api.yaml): a learning platform's
	// server, with a service key the platform admin makes here.
	mux.HandleFunc("POST /v1/lab-keys", s.admin(s.handleCreateLabKey))
	mux.HandleFunc("GET /v1/lab-keys", s.admin(s.handleListLabKeys))
	mux.HandleFunc("DELETE /v1/lab-keys/{prefix}", s.admin(s.handleRevokeLabKey))
	// labsAPI logs their refusals for the admin's Labs page (labslog.go).
	mux.HandleFunc("POST /labs/v1/sessions", s.labsAPI(s.handleLabCreate))
	mux.HandleFunc("GET /labs/v1/sessions/{id}", s.labsAPI(s.handleLabGet))
	mux.HandleFunc("DELETE /labs/v1/sessions/{id}", s.labsAPI(s.handleLabDelete))
	mux.HandleFunc("POST /labs/v1/sessions/{id}/exec", s.labsAPI(s.handleLabExec))
	mux.HandleFunc("POST /labs/v1/sessions/{id}/terminals", s.labsAPI(s.handleLabTerminal))
	mux.HandleFunc("POST /labs/v1/sessions/{id}/stop", s.labsAPI(s.handleLabPower("stop")))
	mux.HandleFunc("POST /labs/v1/sessions/{id}/start", s.labsAPI(s.handleLabPower("start")))
	mux.HandleFunc("POST /labs/v1/sessions/{id}/reset", s.labsAPI(s.handleLabPower("reset")))
	mux.HandleFunc("POST /labs/v1/images", s.labsAPI(s.handleLabImages))
	mux.HandleFunc("GET /labs/v1/images/{id}", s.labsAPI(s.handleLabImages))
	mux.HandleFunc("GET /labs/v1/terminal", s.handleLabTerminalSocket)
	// The Sandbox API (sandboxes.go, contracts/sandbox-api.yaml, decision
	// 0046): agent sandboxes, with a sandbox key a person makes on the dashboard.
	mux.HandleFunc("GET /sandbox/v1/templates", s.handleSandboxTemplates)
	mux.HandleFunc("GET /sandbox/v1/templates/{name}", s.handleSandboxTemplateGet) // sandboxtemplates.go, decision 0065
	mux.HandleFunc("PUT /sandbox/v1/templates/{name}", s.handleSandboxTemplatePut) // a new version, built
	mux.HandleFunc("DELETE /sandbox/v1/templates/{name}", s.handleSandboxTemplateDelete)
	mux.HandleFunc("POST /sandbox/v1/sandboxes", s.handleSandboxCreate)
	mux.HandleFunc("GET /sandbox/v1/sandboxes", s.handleSandboxList)
	mux.HandleFunc("GET /sandbox/v1/sandboxes/{id}", s.handleSandboxGet)
	mux.HandleFunc("DELETE /sandbox/v1/sandboxes/{id}", s.handleSandboxDelete)
	mux.HandleFunc("POST /sandbox/v1/sandboxes/{id}/timeout", s.handleSandboxTimeout)
	mux.HandleFunc("POST /sandbox/v1/sandboxes/{id}/internet", s.handleSandboxInternet) // decision 0049
	mux.HandleFunc("POST /sandbox/v1/sandboxes/{id}/pause", s.handleSandboxPause)       // decision 0061
	mux.HandleFunc("POST /sandbox/v1/sandboxes/{id}/resume", s.handleSandboxResume)     // decision 0061
	// Preview links (decision 0062, sandboxpreview.go).
	mux.HandleFunc("POST /sandbox/v1/sandboxes/{id}/previews", s.handleSandboxPreviewShare)
	mux.HandleFunc("GET /sandbox/v1/sandboxes/{id}/previews", s.handleSandboxPreviewList)
	mux.HandleFunc("DELETE /sandbox/v1/sandboxes/{id}/previews/{port}", s.handleSandboxPreviewClose)
	mux.HandleFunc("POST /sandbox/v1/sandboxes/{id}/exec", s.handleSandboxExec)
	mux.HandleFunc("PUT /sandbox/v1/sandboxes/{id}/files", s.handleSandboxPutFile)
	mux.HandleFunc("GET /sandbox/v1/sandboxes/{id}/files", s.handleSandboxGetFile)
	mux.HandleFunc("GET /sandbox/v1/sandboxes/{id}/files/list", s.handleSandboxListFiles)
	mux.HandleFunc("POST /sandbox/v1/sandboxes/{id}/terminals", s.handleSandboxTerminal) // decision 0053
	mux.HandleFunc("GET /sandbox/v1/terminal", s.handleSandboxTerminalSocket)
	// API keys (decision 0063, sandboxsecrets.go).
	mux.HandleFunc("GET /sandbox/v1/secrets", s.handleSandboxSecretList)
	mux.HandleFunc("PUT /sandbox/v1/secrets/{name}", s.handleSandboxSecretPut)
	mux.HandleFunc("DELETE /sandbox/v1/secrets/{name}", s.handleSandboxSecretDelete)
	// Volumes (decision 0066, sandboxvolumes.go).
	mux.HandleFunc("GET /sandbox/v1/volumes", s.handleSandboxVolumeList)
	mux.HandleFunc("POST /sandbox/v1/volumes", s.handleSandboxVolumeCreate)
	mux.HandleFunc("GET /sandbox/v1/volumes/{name}", s.handleSandboxVolumeGet)
	mux.HandleFunc("DELETE /sandbox/v1/volumes/{name}", s.handleSandboxVolumeDelete)
	mux.HandleFunc("GET /v1/routes", s.member(s.handleRoutes))
	mux.HandleFunc("POST /v1/workloads", s.member(s.handleCreateWorkload))
	mux.HandleFunc("GET /v1/workloads", s.member(s.handleListWorkloads))
	mux.HandleFunc("GET /v1/workloads/{name}", s.member(s.handleGetWorkload))
	mux.HandleFunc("DELETE /v1/workloads/{name}", s.member(s.handleDeleteWorkload))
	mux.HandleFunc("POST /v1/users/admin", s.admin(s.handleMakeAdmin))
	s.webRoutes(mux)
	if s.links != nil {
		return s.linkRouter(mux) // VPS links and sandbox previews by their host (links.go)
	}
	return mux
}

// --- helpers

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func bearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

func (s *Server) admin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.AdminToken == "" || bearer(r) != s.cfg.AdminToken {
			fail(w, http.StatusUnauthorized, "admin token required")
			return
		}
		h(w, r)
	}
}

func (s *Server) member(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t := bearer(r)
		if t == "" || (t != s.cfg.AdminToken && t != s.cfg.MemberToken) {
			fail(w, http.StatusUnauthorized, "member or admin token required")
			return
		}
		h(w, r)
	}
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]string{"mode": proto.ModeMeshly})
}

// handleAgentLeave takes a machine out of the pool when its owner runs
// meshly leave --everything on it (decision 0077): the same as an admin
// removing it, asked by the machine itself with its own token. Its apps and
// VPSs go elsewhere as after any removal, and it is listed nowhere after.
// Its token stops working, so a second ask answers 401, which the CLI reads
// as gone already.
func (s *Server) handleAgentLeave(w http.ResponseWriter, r *http.Request) {
	machineID, err := s.machineByToken(r)
	if err != nil {
		fail(w, http.StatusUnauthorized, "unknown machine token")
		return
	}
	id, err := s.removeMachine(machineID)
	if err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	log.Printf("api: machine %s left for good (meshly leave --everything)", id)
	writeJSON(w, http.StatusOK, map[string]string{"removed": id})
}

// --- sync: status in, full desired state out, held up to cfg.Hold.

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	machineID, err := s.machineByToken(r)
	if err != nil {
		fail(w, http.StatusUnauthorized, "unknown machine token")
		return
	}
	var req proto.SyncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad sync body")
		return
	}
	// Take the wait channel before reading the version, so a change landing in
	// between still wakes this request.
	woken := s.waits.wait(machineID)
	if err := s.applySync(machineID, &req, s.clientIP(r)); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.metrics.add(machineID, req.Samples)
	var version int64
	s.db.QueryRow(`SELECT version FROM machines WHERE id = ?`, machineID).Scan(&version)
	if version == req.HaveVersion && !req.Leaving {
		select {
		case <-woken:
		case <-time.After(s.holdFor(machineID)):
		case <-s.stopping: // answer now: the agent reaches the next control plane sooner
		case <-r.Context().Done():
			return
		}
	}
	resp, err := s.desired(machineID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// followHold is how long a sync is held while someone follows the logs of an
// app the machine runs: each answer brings the next sync, with the new lines,
// a second later. An agent that ended its held sync early to send them (as
// agents before this did, every 2 s) never got an answer from a 10 s hold,
// went 60 s without a sync and closed its tunnels (fencing): the app was down
// for as long as anyone watched its logs.
const followHold = time.Second

// holdFor is how long machineID's sync may be held.
func (s *Server) holdFor(machineID string) time.Duration {
	var following bool
	s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM instances i JOIN workloads w ON w.id = i.workload_id
WHERE i.machine_id = ? AND i.state IN `+active+` AND w.logs_until > ?)`, machineID, nowMS()).Scan(&following)
	if following {
		return min(s.cfg.Hold, followHold)
	}
	return s.cfg.Hold
}

// A workload that failed on failMachines different machines, or in failAttempts
// attempts, is broken itself, not the machines it ran on.
const (
	failMachines = 2
	failAttempts = 3
)

// applySync records the check-in and the agent's view of its instances. A report
// about an instance that is no longer active (lost, stopped, an older attempt)
// is ignored, so a late result can never count twice.
func (s *Server) applySync(machineID string, req *proto.SyncRequest, ip string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowMS()
	prev, moved, err := recordCheckIn(tx, machineID, req, ip, now)
	if err != nil {
		return err
	}
	switch {
	case moved:
		log.Printf("registry: %s is unhealthy (%s): its work moves elsewhere", machineID, req.RuntimeError)
	case prev == "offline" || prev == "unhealthy":
		log.Printf("registry: %s is back online", machineID)
	}
	changed := moved
	// Whether the owner shares the machine with labs decides its role (labs.go).
	if c, err := followLabsShare(tx, machineID, req.Host.LabsShare, now); err != nil {
		return err
	} else if c {
		changed = true
	}
	var history []logRecord // stored in VictoriaLogs once this commits
	machineName := ""
	for _, rep := range req.Instances {
		var state, wid, kind, wname, role, org, tail, jobID string
		var logAt int64
		var retries int
		err := tx.QueryRow(`SELECT i.state, i.workload_id, w.kind, w.name, i.role, COALESCE(w.org_id, ''), i.output, i.log_at, w.job_id, w.retries
FROM instances i JOIN workloads w ON w.id = i.workload_id
WHERE i.id = ? AND i.machine_id = ?`, rep.ID, machineID).Scan(&state, &wid, &kind, &wname, &role, &org, &tail, &logAt, &jobID, &retries)
		if err != nil || !(state == proto.StateAssigned || state == proto.StateStarting || state == proto.StateRunning) {
			continue
		}
		// New log lines (a repeat after a kicked request is dropped by time).
		// The machine's row is locked by the check-in above, so two syncs of one
		// machine never both take the same lines.
		if lines, newest := freshLines(rep.Lines, logAt); len(lines) > 0 {
			tail = appendTail(tail, lines)
			tx.Exec(`UPDATE instances SET output = ?, log_at = ? WHERE id = ?`, tail, newest, rep.ID)
			if s.logs != nil {
				if machineName == "" {
					tx.QueryRow(`SELECT name FROM machines WHERE id = ?`, machineID).Scan(&machineName)
				}
				history = append(history, logRecords(lines, logLabels{org: org, app: wid, name: wname,
					instance: rep.ID, machine: machineID, machineName: machineName})...)
			}
		}
		if rep.Output != "" {
			// A copy that ended: its runtime's last lines. From agents before log
			// lines, also a running service's recent lines every 30 s.
			tail = rep.Output
		}
		switch rep.State {
		case proto.StateStarting, proto.StateRunning:
			if rep.State != state {
				tx.Exec(`UPDATE instances SET state = ?, updated_at = ?,
  started_at = CASE WHEN ? = 'running' AND started_at = 0 THEN ? ELSE started_at END WHERE id = ?`, rep.State, now, rep.State, now, rep.ID)
				if kind == proto.KindJob && rep.State == proto.StateRunning {
					tx.Exec(`UPDATE workloads SET state = 'running' WHERE id = ? AND state = 'queued'`, wid)
				}
			}
			if rep.State == proto.StateRunning {
				if err := openLease(tx, rep.ID, now); err != nil {
					return err
				}
			}
			tx.Exec(`UPDATE instances SET tunnel = ? WHERE id = ?`, rep.Tunnel, rep.ID)
			if rep.Health != "" { // agents before health checks send none: keep ''
				tx.Exec(`UPDATE instances SET health = ?, health_error = ?, restarts = ? WHERE id = ?`, rep.Health, rep.HealthError, rep.Restarts, rep.ID)
			}
			if rep.Listening != nil { // what its app listens on (decision 0032); written only when it changed
				if b, err := json.Marshal(rep.Listening); err == nil {
					tx.Exec(`UPDATE instances SET listening = ? WHERE id = ? AND listening != ?`, string(b), rep.ID, string(b))
				}
			}
			if rep.Tunnel && role == proto.RolePrimary {
				// A copy that took over is now reachable: the failover is complete.
				tx.Exec(`UPDATE failovers SET serving_at = ? WHERE to_instance = ? AND serving_at = 0`, now, rep.ID)
				// So is one whose new copy ended before it served: the app serves
				// again through this copy, since it started (decision 0031). Not
				// "now": one left open for days would read as days of downtime.
				var started int64
				tx.QueryRow(`SELECT started_at FROM instances WHERE id = ?`, rep.ID).Scan(&started)
				if started == 0 {
					started = now
				}
				tx.Exec(`UPDATE failovers SET serving_at = GREATEST(down_at, ?) WHERE workload_id = ? AND serving_at = 0
  AND to_instance IN (SELECT id FROM instances WHERE workload_id = ? AND state NOT IN `+active+`)`, started, wid, wid)
			}
			if rep.Output != "" {
				tx.Exec(`UPDATE instances SET output = ? WHERE id = ?`, tail, rep.ID)
			}
		case proto.StateExited:
			tx.Exec(`UPDATE instances SET state = 'exited', tunnel = FALSE, exit_code = ?, output = ?, updated_at = ?, `+endInstance+` WHERE id = ?`,
				rep.ExitCode, tail, now, now, rep.ID)
			result := "done"
			if rep.ExitCode == nil || *rep.ExitCode != 0 {
				result = "failed"
				// A job's run that failed runs again while it has retries left
				// (jobs.go). A one-off job from the CLI does not: its retries are
				// for lost machines only, as before.
				if jobID != "" && retryRun(tx, wid, retries) {
					result = "queued"
				}
			}
			tx.Exec(`UPDATE workloads SET state = ? WHERE id = ?`, result, wid)
			log.Printf("job %s %s (exit code %v) on %s", wname, result, codeOf(rep.ExitCode), machineID)
			changed = true
		case proto.StateFailed:
			tx.Exec(`UPDATE instances SET state = 'failed', tunnel = FALSE, error = ?, output = ?, updated_at = ?, `+endInstance+` WHERE id = ?`,
				rep.Error, tail, now, now, rep.ID)
			if rep.Health != "" {
				tx.Exec(`UPDATE instances SET health = ?, health_error = ?, restarts = ? WHERE id = ?`, rep.Health, rep.HealthError, rep.Restarts, rep.ID)
			}
			// One failure may be the machine's fault: try another machine. Failing on
			// several machines, or again and again, means the build itself is broken.
			// Only failures of the build the workload runs now count, since it became
			// its target: an older build's, or a redeploy's that was rolled back, say
			// nothing about it. (Attempt numbers count every copy ever placed, so a
			// long-lived service would give up on its first failure.)
			var machines, attempts int
			tx.QueryRow(`SELECT COUNT(DISTINCT i.machine_id), COUNT(*) FROM instances i JOIN workloads w ON w.id = i.workload_id
WHERE i.workload_id = ? AND i.state = 'failed' AND i.digest = w.digest AND i.created_at >= w.digest_at`, wid).
				Scan(&machines, &attempts)
			switch {
			case machines >= failMachines || attempts >= failAttempts:
				tx.Exec(`UPDATE workloads SET state = 'failed' WHERE id = ?`, wid)
				log.Printf("%s failed on %s: %s (failed on %d machine(s), %d attempt(s): giving up)", wname, machineID, rep.Error, machines, attempts)
			case kind == proto.KindJob:
				tx.Exec(`UPDATE workloads SET state = 'queued' WHERE id = ? AND state IN ('queued','running')`, wid)
				log.Printf("%s failed on %s: %s (will try another machine)", wname, machineID, rep.Error)
			default:
				log.Printf("%s failed on %s: %s (will try another machine)", wname, machineID, rep.Error)
			}
			changed = true
		case proto.StateEvicted:
			// The owner needed the memory: same as a lost instance, but immediate.
			tx.Exec(`UPDATE instances SET state = 'evicted', tunnel = FALSE, error = ?, updated_at = ?, `+endInstance+` WHERE id = ?`, rep.Error, now, now, rep.ID)
			if kind == proto.KindJob {
				tx.Exec(`UPDATE workloads SET state = 'queued' WHERE id = ? AND state IN ('queued','running')`, wid)
			}
			log.Printf("%s evicted from %s: %s", wname, machineID, rep.Error)
			changed = true
		}
	}
	var gateways []string // gateways whose peers changed (gateways.go)
	if len(req.VPS) > 0 {
		var vpsChanged bool
		vpsChanged, gateways = applyVPS(tx, machineID, req.VPS, now)
		changed = changed || vpsChanged
	}
	if len(req.Labs) > 0 {
		applyLabs(tx, machineID, req.Labs)
		if err := syncLabLeases(tx, now, machineID); err != nil { // a session ready, stopped or failed: billing follows
			return err
		}
	}
	if drainedReported(req.VPS) {
		defer s.kickAssigner() // a planned move can finish (vpsmove.go)
	}
	if len(req.VPSPrefetch) > 0 && applyPrefetch(tx, machineID, req.VPSPrefetch) {
		defer s.kickAssigner() // a planned move can stop its VPS now (decision 0054)
	}
	if req.Leaving {
		if err := markLost(tx, machineID, "lost", now); err != nil {
			return err
		}
		// Its lab sessions stop with it (the agent stops their machines when
		// paused, and they don't survive a restart): learners start again
		// elsewhere at once rather than after labOfflineGrace.
		// Paused sandboxes stay (decision 0061): the agent keeps their saved
		// memory and disk, and they resume once it is back.
		if err := endMachineLabs(tx, machineID, "its lab machine left (paused or stopped by its owner)", now, true); err != nil {
			return err
		}
		if err := setStatus(tx, machineID, "offline", now); err != nil {
			return err
		}
		log.Printf("registry: %s is leaving: offline now, its work moves at once", machineID)
		changed = true
	}
	var built []builtImage
	if len(req.Builds) > 0 {
		if machineName == "" {
			tx.QueryRow(`SELECT name FROM machines WHERE id = ?`, machineID).Scan(&machineName)
		}
		var failed []string
		var lines []logRecord
		built, failed, lines = s.applyBuildReports(tx, machineID, machineName, req.Builds)
		history = append(history, lines...)
		changed = changed || len(built) > 0 || len(failed) > 0 // the builder is free for the next build
	}
	if changed {
		if err := bumpVersion(tx, machineID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, g := range gateways {
		s.waits.wake(gatewayWait(g))
	}
	if s.logs != nil {
		s.logs.add(history)
	}
	s.rollOutBuilds(built)
	if changed {
		s.kickAssigner()
	}
	return nil
}

func codeOf(p *int) any {
	if p == nil {
		return "none"
	}
	return *p
}

// --- workloads

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// imageRe accepts image references such as docker.io/library/nginx:1.27 or
// ghcr.io/acme/api@sha256:…. It must start with a letter or digit: the image is
// passed to `podman run` right after its options, where "-x" would be an option.
var imageRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]{0,254}$`)

// envKeyRe is an environment variable's name.
var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// workloadSpec is a workload to create, with what the dashboard adds to the
// CLI's request: who asked, their organization, the size in units and, for an
// organization's app, when its lease ends.
type workloadSpec struct {
	proto.WorkloadRequest
	CreatedBy, Size, OrgID string
	Units                  int
	LeaseUntil             int64
	Secrets                []secretInput // stored sealed, never in env (secrets.go)
	Source                 *buildSource  // instead of an image: built from this repository (builds.go)
	Project                string        // imported together with others: their shared label
}

func validEnv(env map[string]string) error {
	if len(env) > 64 {
		return errors.New("at most 64 environment variables")
	}
	size := 0
	for k, v := range env {
		if !envKeyRe.MatchString(k) {
			return errors.New("environment variable names are letters, digits and _, not starting with a digit: " + k)
		}
		if strings.ContainsRune(v, '\n') || strings.ContainsRune(v, 0) {
			return errors.New("environment variable values must be one line: " + k)
		}
		size += len(k) + len(v)
	}
	if size > 32<<10 {
		return errors.New("environment variables add up to more than 32 KB")
	}
	return nil
}

func (s *Server) handleCreateWorkload(w http.ResponseWriter, r *http.Request) {
	var req proto.WorkloadRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "bad body")
		return
	}
	v, code, err := s.createWorkload(workloadSpec{WorkloadRequest: req})
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	writeJSON(w, 200, v)
}

// createWorkload validates and saves a workload, then wakes the scheduler. On
// failure it returns the HTTP status that fits the error.
func (s *Server) createWorkload(spec workloadSpec) (proto.WorkloadView, int, error) {
	views, code, err := s.createWorkloads([]workloadSpec{spec})
	if err != nil {
		return proto.WorkloadView{}, code, err
	}
	return views[0], 200, nil
}

// createWorkloads saves several workloads together: every one of them, or, if
// any has a problem, none. Apps from one branch are built from the same commit.
func (s *Server) createWorkloads(specs []workloadSpec) ([]proto.WorkloadView, int, error) {
	which := func(i int, err error) error {
		if len(specs) > 1 {
			return fmt.Errorf("%s: %w", specs[i].Name, err)
		}
		return err
	}
	commits := map[string]string{}
	ready := make([]preparedWorkload, len(specs))
	for i, spec := range specs {
		p, code, err := s.prepareWorkload(spec, commits)
		if err != nil {
			return nil, code, which(i, err)
		}
		ready[i] = p
	}
	// The apps and their secrets are saved together: the scheduler never sees one without the other.
	tx, err := s.db.Begin()
	if err != nil {
		return nil, 500, err
	}
	defer tx.Rollback()
	for i := range ready {
		if code, err := s.saveWorkload(tx, &ready[i]); err != nil {
			return nil, code, which(i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, 500, err
	}
	s.kickAssigner()
	views := make([]proto.WorkloadView, len(ready))
	for i, p := range ready {
		log.Printf("workload %s created: %s %s (%s), owner %s, org %q", p.req.Name, p.req.Kind, p.req.Image, p.req.Mode, p.req.Owner, p.spec.OrgID)
		if views[i], err = s.workloadView(p.req.Name); err != nil {
			return nil, 500, err
		}
		views[i].Warnings = p.warnings
	}
	return views, 200, nil
}

// preparedWorkload is a workload that passed its checks, ready to save.
type preparedWorkload struct {
	id, state, digest, commit string
	spec                      workloadSpec
	req                       proto.WorkloadRequest
	src                       *buildSource
	secrets                   []secretInput
	health                    string   // its encoded health check; '' for a job
	warnings                  []string // what the owner should check, such as its port
}

// prepareWorkload checks a workload and asks what must be asked outside the
// transaction, which a slow registry would hold open. commits remembers each
// branch's commit for this batch.
func (s *Server) prepareWorkload(spec workloadSpec, commits map[string]string) (preparedWorkload, int, error) {
	req, src := spec.WorkloadRequest, spec.Source
	var none preparedWorkload
	if src != nil {
		switch {
		case !s.buildsOn():
			return none, 400, errors.New("this cloud does not build apps from source (no image registry)")
		case req.Kind != proto.KindService:
			return none, 400, errors.New("only services are built from source")
		}
		if _, _, err := src.check(); err != nil {
			return none, 400, err
		}
		// The app listens on $PORT, and an owner's PORT wins over ours (sourceEnv),
		// so traffic goes there too. Routed to the form's port instead, the app
		// listened on one port and was sent to another.
		if p, ok := req.Env["PORT"]; ok {
			n, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil || n <= 0 || n > 65535 {
				return none, 400, errors.New("PORT must be a port number (1 to 65535)")
			}
			req.Port = n
		}
		if req.Port == 0 {
			req.Port = sourcePort
		}
	}
	switch {
	case !nameRe.MatchString(req.Name):
		return none, 400, errors.New("name must be lowercase letters, digits and dashes (it becomes the app's address)")
	case s.links != nil && linkLikeName.MatchString(req.Name):
		return none, 400, errors.New("a name like 8000-box is kept for VPS links: start it with a letter")
	case src == nil && req.Image == "":
		return none, 400, errors.New("image is required")
	case src == nil && !imageRe.MatchString(req.Image):
		return none, 400, errors.New("that is not an image name, e.g. docker.io/library/nginx:1.27")
	case req.Kind != proto.KindService && req.Kind != proto.KindJob:
		return none, 400, errors.New("kind must be service or job")
	case req.Kind == proto.KindService && (req.Port <= 0 || req.Port > 65535):
		return none, 400, errors.New("a service needs the container port to expose (1 to 65535)")
	}
	if err := validEnv(req.Env); err != nil {
		return none, 400, err
	}
	health := ""
	if req.Kind == proto.KindService {
		hc, err := checkHealth(req.Health)
		if err != nil {
			return none, 400, err
		}
		health = encodeHealth(hc)
	}
	secrets, err := s.checkSecrets(spec.Secrets, req.Env)
	if err != nil {
		return none, 400, err
	}
	if req.CPUMilli <= 0 {
		req.CPUMilli = unitCPU
	}
	if req.MemMB <= 0 {
		req.MemMB = unitMem
	}
	if spec.Units <= 0 {
		spec.Units = max(1, (req.CPUMilli+unitCPU-1)/unitCPU, (req.MemMB+unitMem-1)/unitMem)
	}
	switch req.Mode {
	case "", proto.ModeSpot:
		req.Mode, req.Replicas = proto.ModeSpot, 1
	case proto.ModeStandby:
		req.Replicas = 1
	case proto.ModeActive:
		req.Replicas = min(max(req.Replicas, 2), 5)
	default:
		return none, 400, errors.New("mode must be spot, standby or active")
	}
	if req.Kind == proto.KindJob {
		req.Mode, req.Replicas = proto.ModeSpot, 1
	}
	if req.Retries < 0 {
		req.Retries = 0
	}
	if req.Owner == "" {
		req.Owner = "admin"
	}
	state := "active"
	if req.Kind == proto.KindJob {
		state = "queued"
	}
	// Pin the build the tag points to now, so every copy (and every retry of a
	// job) runs the same one. A registry the control plane cannot ask (private,
	// or down) is no reason to refuse: machines then run the tag as before.
	// What the image says about itself is read too (imageinspect.go): one with
	// no build for our machines is refused, and a port it doesn't listen on is
	// allowed with a warning, since its owner may know better.
	// An app built from source has no image yet: it is pinned to the commit its
	// branch points to now, and its first build gives it one.
	var digest, commit string
	var warnings []string
	if src == nil {
		var info *imageInfo
		if digest, info, err = s.lookAtImage(context.Background(), "workload "+req.Name, req.Image); err != nil {
			return none, 400, err
		}
		if req.Kind == proto.KindService {
			if w := portWarning(info, req.Port); w != "" {
				warnings = append(warnings, w)
			}
		}
	} else {
		key := src.Repo + "\x00" + src.Branch
		if commit = commits[key]; commit == "" {
			if commit, err = s.sourceCommit(context.Background(), src); err != nil {
				return none, 400, err
			}
			commits[key] = commit
		}
	}
	id := newID("w")
	if src != nil {
		req.Image, state = s.registryImage(id), "building"
	}
	return preparedWorkload{id: id, state: state, digest: digest, commit: commit, spec: spec, req: req, src: src, secrets: secrets, health: health, warnings: warnings}, 200, nil
}

// saveWorkload writes a prepared workload in tx.
func (s *Server) saveWorkload(tx *sql.Tx, p *preparedWorkload) (int, error) {
	req, spec := p.req, p.spec
	now := nowMS()
	_, err := tx.Exec(`INSERT INTO workloads(id,name,kind,image,port,cmd,env,cpu_milli,mem_mb,units,size,mode,replicas,retries,
  owner,created_by,org_id,lease_until,state,created_at,digest,digest_at,source,project,health)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, p.id, req.Name, req.Kind, req.Image, req.Port, encodeCmd(req.Cmd), encodeEnv(req.Env),
		req.CPUMilli, req.MemMB, spec.Units, spec.Size, req.Mode, req.Replicas, req.Retries,
		req.Owner, spec.CreatedBy, nullStr(spec.OrgID), spec.LeaseUntil, p.state, now, p.digest, now, encodeSource(p.src), spec.Project, p.health)
	if err != nil {
		if isUnique(err) {
			return 409, errors.New("that name is taken: pick another")
		}
		return 500, err
	}
	for _, x := range p.secrets {
		sid := newID("s")
		if _, err := tx.Exec(`INSERT INTO secrets(id, workload_id, name, host, url_env, url_path, value, created_at) VALUES(?,?,?,?,?,?,?,?)`,
			sid, p.id, x.Name, x.Host, x.URLEnv, x.URLPath, s.vault.seal(sid, x.Value), nowMS()); err != nil {
			return 500, err
		}
	}
	if p.src != nil {
		if _, err := queueBuild(tx, p.id, p.src, p.commit, spec.CreatedBy); err != nil {
			return 500, err
		}
	}
	return 200, nil
}

func (s *Server) workloadView(name string) (proto.WorkloadView, error) {
	var v proto.WorkloadView
	var cmd, env string
	var health string
	err := s.db.QueryRow(`SELECT id,name,kind,image,port,cmd,env,cpu_milli,mem_mb,mode,replicas,retries,owner,state,health FROM workloads WHERE name = ?`, name).
		Scan(&v.ID, &v.Name, &v.Kind, &v.Image, &v.Port, &cmd, &env, &v.CPUMilli, &v.MemMB, &v.Mode, &v.Replicas, &v.Retries, &v.Owner, &v.State, &health)
	if err != nil {
		return v, err
	}
	if v.Kind == proto.KindService {
		hc := decodeHealth(health)
		v.Health = &hc
	}
	v.Cmd = decodeCmd(cmd)
	if e := decodeEnv(env); len(e) > 0 {
		v.Env = e
	}
	if v.Kind == proto.KindService {
		v.URL = s.appURL(v.Name)
	}
	rows, err := s.db.Query(`SELECT i.id, COALESCE(m.name, i.machine_id), i.attempt, i.state, i.exit_code, i.output, i.error, i.updated_at, i.health, i.restarts
FROM instances i LEFT JOIN machines m ON m.id = i.machine_id WHERE i.workload_id = ? ORDER BY i.created_at`, v.ID)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	v.Instances = []proto.InstanceView{}
	for rows.Next() {
		var i proto.InstanceView
		var code sql.NullInt64
		rows.Scan(&i.ID, &i.Machine, &i.Attempt, &i.State, &code, &i.Output, &i.Error, &i.Updated, &i.Health, &i.Restarts)
		if code.Valid {
			c := int(code.Int64)
			i.ExitCode = &c
		}
		v.Instances = append(v.Instances, i)
	}
	return v, nil
}

func (s *Server) handleListWorkloads(w http.ResponseWriter, r *http.Request) {
	out := []proto.WorkloadView{}
	for _, n := range s.ids(`SELECT name FROM workloads WHERE state != 'removed' ORDER BY created_at`) {
		if v, err := s.workloadView(n); err == nil {
			for i := range v.Instances {
				v.Instances[i].Output = "" // keep the list short; `result` shows output
			}
			out = append(out, v)
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleGetWorkload(w http.ResponseWriter, r *http.Request) {
	v, err := s.workloadView(r.PathValue("name"))
	if err != nil {
		fail(w, 404, "no such workload")
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) handleDeleteWorkload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if code, err := s.stopWorkload(name, "removed"); err != nil {
		fail(w, code, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"removed": name})
}

// stopCopies stops every copy of a workload that holds capacity, in tx, and
// bumps the version of each machine they ran on; it returns those machines,
// to wake once tx commits.
func stopCopies(tx *sql.Tx, workloadID string, now int64) []string {
	machines := []string{}
	rows, _ := tx.Query(`SELECT DISTINCT machine_id FROM instances WHERE workload_id = ? AND state IN `+active, workloadID)
	for rows.Next() {
		var m string
		rows.Scan(&m)
		machines = append(machines, m)
	}
	rows.Close()
	tx.Exec(`UPDATE instances SET state = 'stopped', tunnel = FALSE, updated_at = ?, `+endInstance+` WHERE workload_id = ? AND state IN `+active, now, now, workloadID)
	for _, m := range machines {
		bumpVersion(tx, m)
	}
	return machines
}

// stopWorkload stops every instance of the workload. "removed" also frees its
// name (the row stays for history); "expired" (an organization's lease ran
// out) keeps the app listed until its consumer removes it.
func (s *Server) stopWorkload(name, final string) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 500, err
	}
	defer tx.Rollback()
	var id string
	if err := tx.QueryRow(`SELECT id FROM workloads WHERE name = ?`, name).Scan(&id); err != nil {
		return 404, errors.New("no such workload")
	}
	now := nowMS()
	machines := stopCopies(tx, id, now)
	var hosts []string // its custom domains, which go with it
	if final == "removed" {
		tx.Exec(`UPDATE workloads SET state = 'removed', name = name || '~' || ? WHERE id = ?`, strconv.FormatInt(now, 10), id)
		tx.Exec(`DELETE FROM secrets WHERE workload_id = ?`, id) // nothing will use them again
		if hosts, err = deleteClaims(tx, id); err != nil {
			return 500, err
		}
	} else {
		tx.Exec(`UPDATE workloads SET state = ? WHERE id = ?`, final, id)
	}
	if err := tx.Commit(); err != nil {
		return 500, err
	}
	s.domainsFreed(hosts)
	for _, m := range machines {
		s.waits.wake(m)
	}
	log.Printf("workload %s %s", name, final)
	return 200, nil
}
