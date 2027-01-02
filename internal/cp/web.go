package cp

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// The dashboard: one React app for everyone (built into ui/ and embedded), and
// its API under /api/v1. People deploy apps (consumers), share machines
// (providers) and run the platform (admins); the desktop app and the CLI use
// the same API with their session tokens. contracts/openapi.yaml describes it.

//go:embed all:ui
var webFiles embed.FS

// appNameRe is an app's name, and so the first part of its address.
var appNameRe = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,28}[a-z0-9])?$`)

// reservedNames are addresses the platform uses itself, or that visitors would
// take for Meshly's own: login.meshlycloud.com asking for a password must never
// be someone's app. Only new apps are checked; one that has such a name keeps it.
var reservedNames = nameSet(
	"admin api app apps cp mail meshly piko registry status tunnel www",
	"auth forgot login logout oauth password register reset signin signup sign-in sign-up sso verify",
	"account accounts billing checkout credits invoice invoices pay payment payments refund refunds wallet",
	"docs download downloads help legal privacy security support terms",
	"console dashboard email gateway root staff system webmail")

func nameSet(lists ...string) map[string]bool {
	m := map[string]bool{}
	for _, l := range lists {
		for _, n := range strings.Fields(l) {
			m[n] = true
		}
	}
	return m
}

// downloads are the files the control plane hands out from DownloadDir.
var downloads = map[string]string{
	"Meshly.zip":           "the desktop app for Windows laptops",
	"meshly-desktop-macos": "the desktop app for Macs with Apple chips (install.sh sets it up)",
	"meshly-linux-amd64":   "the CLI for x86-64 Linux servers",
	"meshly-linux-arm64":   "the CLI for ARM Linux servers",
	// meshly on people's own computers: login and ssh to their VPSs.
	"meshly-macos-arm64":       "the CLI for Macs with Apple chips",
	"meshly-macos-amd64":       "the CLI for Intel Macs",
	"meshly-windows-amd64.exe": "the CLI for Windows",
	"agent-linux-amd64":        "the agent the CLI installs",
	"agent-linux-arm64":        "the agent for ARM Linux: the CLI installs it on servers, and the Mac app's VM at setup",
	// A gateway's program (decision 0044): install-gateway.sh fetches it. Its
	// files are named as the live server's meshly-deploy accepts
	// (meshly-WORD-WORD), so a release carrying them installs there as is.
	"meshly-gateway-amd64": "Meshly's gateway, for x86-64 servers (Linux)",
	"meshly-gateway-arm64": "Meshly's gateway, for ARM servers (Linux)",
	// The lab tools (scripts/labs-tools.sh), so that a machine with KVM may
	// share with Edorax's labs: the CLI installs its CPU's on Linux servers
	// (Meshly.zip carries the x86-64 ones for Windows laptops), and the Mac
	// app's VM downloads the ARM ones.
	"labs-linux-amd64.tar.gz": "the lab tools for x86-64 machines",
	"labs-linux-arm64.tar.gz": "the lab tools for ARM machines",
	// x86-64 servers without hardware virtualization (meshly labs pvm).
	"labs-pvm-linux-amd64.tar.gz": "the lab tools for x86-64 servers with PVM",
}

// unameNames are the Linux CLI under the CPU names uname -m gives, so one
// command to copy fits every server: .../download/meshly-linux-$(uname -m).
var unameNames = map[string]string{
	"meshly-linux-x86_64":  "meshly-linux-amd64",
	"meshly-linux-aarch64": "meshly-linux-arm64",
}

// The CLI was called ccloud until 2026-11-23 (decision 0033). A release may
// still carry its files under the old names, and old links still ask for
// them: each name finds the file under either.
func otherCLIName(name string) string {
	switch {
	case strings.HasPrefix(name, "meshly-"):
		return "ccloud-" + strings.TrimPrefix(name, "meshly-")
	case strings.HasPrefix(name, "ccloud-"):
		return "meshly-" + strings.TrimPrefix(name, "ccloud-")
	}
	return ""
}

func (s *Server) webRoutes(mux *http.ServeMux) {
	mux.Handle("GET /", s.spa())
	mux.HandleFunc("GET /download/{file}", s.handleDownload)
	mux.HandleFunc("GET /install.sh", s.handleInstallScript)
	mux.HandleFunc("GET /install-gateway.sh", s.handleGatewayInstallScript) // gateways (decision 0044)
	// Nothing under /api/ may be kept by a cache in front, such as Vercel's
	// when the dashboard is served there and passes /api/ on to here.
	api := func(pattern string, h http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			safeHeaders(w, r)
			h(w, r)
		})
	}
	api("GET /api/v1/downloads", s.handleDownloads)
	// A terminal signed in in the browser (device.go): it asks and waits; the
	// person answers on /activate.
	api("POST /api/v1/device/start", jsonWrites(s.handleDeviceStart))
	api("POST /api/v1/device/poll", jsonWrites(s.handleDevicePoll))
	api("GET /api/v1/device/{code}", s.signedIn(s.handleDeviceShow))
	api("POST /api/v1/device/{code}", s.signedIn(s.handleDeviceAnswer))
	// The desktop app signs in through the browser, which hands it back on 127.0.0.1 (desktopauth.go).
	api("POST /api/v1/desktop/authorize", s.signedIn(s.handleDesktopAuthorize))
	api("POST /api/v1/desktop/token", jsonWrites(s.handleDesktopToken))
	api("GET /api/v1/desktop/latest", s.handleDesktopLatest) // the app keeps itself current (decision 0060)
	// Accounts and organizations
	api("GET /api/v1/join-config", s.handleJoinConfig)
	api("GET /api/v1/invites/{code}", s.handleInvite)
	api("POST /api/v1/auth/signup", jsonWrites(s.handleSignup))
	api("POST /api/v1/auth/login", jsonWrites(s.handleLogin))
	api("POST /api/v1/auth/logout", jsonWrites(s.handleLogout))
	// A forgotten password (passwordreset.go, decision 0043)
	api("POST /api/v1/password/forgot", jsonWrites(s.handleForgot))
	api("POST /api/v1/password/code", jsonWrites(s.handleResetCode))
	api("POST /api/v1/password/look", jsonWrites(s.handleResetLook))
	api("POST /api/v1/password/reset", jsonWrites(s.handleReset))
	// Signing in with Google or GitHub (signin.go). GitHub comes back through
	// the GitHub App's callback, /api/v1/github/callback.
	api("GET /api/v1/auth/providers", s.handleProviders)
	api("GET /api/v1/site", s.handleSite) // analytics and the bot check (site.go)
	api("GET /api/v1/auth/{provider}/start", s.handleSigninStart)
	api("GET /api/v1/auth/google/callback", s.handleGoogleCallback)
	api("GET /api/v1/auth/pending", s.handlePending)
	api("DELETE /api/v1/auth/pending", jsonWrites(s.handleCancelPending))
	api("GET /api/v1/me", s.signedIn(s.handleMe))
	api("PUT /api/v1/me/role", s.signedIn(s.handleSetRole))
	api("GET /api/v1/me/sign-in", s.signedIn(s.handleMySignins))
	api("DELETE /api/v1/me/sign-in/{provider}", s.signedIn(s.handleUnlink))
	api("PUT /api/v1/me/password", s.signedIn(s.handleSetPassword))
	api("PUT /api/v1/me/name", s.signedIn(s.handleSetName)) // sessions.go
	api("GET /api/v1/me/sessions", s.signedIn(s.handleSessions))
	api("DELETE /api/v1/me/sessions/{id}", s.signedIn(s.handleEndSession))
	api("PUT /api/v1/me/email", s.signedIn(s.handleChangeEmail)) // emailconfirm.go, decision 0078
	api("DELETE /api/v1/me/email", s.signedIn(s.handleCancelEmail))
	api("POST /api/v1/me/email/confirm", s.signedIn(s.handleResendConfirm))
	api("POST /api/v1/email/look", jsonWrites(s.handleEmailLook))
	api("POST /api/v1/email/confirm", jsonWrites(s.handleEmailConfirm))
	api("GET /api/v1/me/data", s.signedIn(s.handleMyData)) // accountdata.go, decision 0080
	api("DELETE /api/v1/me", s.signedIn(s.handleDeleteMe))
	api("GET /api/v1/credits", s.signedIn(s.handleCredits))
	// Consumers: deploy
	api("GET /api/v1/pool", s.signedIn(s.handlePool))
	api("GET /api/v1/deployments", s.signedIn(s.handleListDeployments))
	api("POST /api/v1/deployments", s.signedIn(s.handleCreateDeployment))
	api("GET /api/v1/repositories/inspect", s.signedIn(s.handleInspectRepository))
	api("GET /api/v1/images/inspect", s.signedIn(s.handleInspectImage))
	api("POST /api/v1/imports", s.signedIn(s.handleImport))
	// Connecting GitHub
	api("GET /api/v1/github/connect", s.handleGitHubConnect)
	api("GET /api/v1/github/callback", s.handleGitHubCallback)
	api("POST /api/v1/github/webhook", s.handleGitHubWebhook)
	api("GET /api/v1/github/repositories", s.signedIn(s.handleGitHubRepositories))
	api("DELETE /api/v1/github", s.signedIn(s.handleGitHubDisconnect))
	api("GET /api/v1/deployments/{name}", s.signedIn(s.handleGetDeployment))
	api("DELETE /api/v1/deployments/{name}", s.signedIn(s.handleDeleteDeployment))
	api("POST /api/v1/deployments/{name}/redeploy", s.signedIn(s.handleRedeploy))
	api("GET /api/v1/deployments/{name}/builds", s.signedIn(s.handleBuilds))
	api("GET /api/v1/deployments/{name}/builds/{build}", s.signedIn(s.handleBuild))
	api("POST /api/v1/deployments/{name}/builds/{build}/deploy", s.signedIn(s.handleDeployBuild))
	api("GET /api/v1/deployments/{name}/metrics", s.signedIn(s.handleDeploymentMetrics))
	api("GET /api/v1/deployments/{name}/logs", s.signedIn(s.handleDeploymentLogs))
	api("GET /api/v1/deployments/{name}/logs/history", s.signedIn(s.handleDeploymentLogHistory))
	api("PUT /api/v1/deployments/{name}/secrets/{secret}", s.signedIn(s.handleSetSecret))
	api("PUT /api/v1/deployments/{name}/config", s.signedIn(s.handleSetConfig))
	// Custom domains (domains.go)
	api("GET /api/v1/deployments/{name}/domains", s.signedIn(s.handleListDomains))
	api("POST /api/v1/deployments/{name}/domains", s.signedIn(s.handleAddDomain))
	api("POST /api/v1/deployments/{name}/domains/{host}/verify", s.signedIn(s.handleCheckDomain))
	api("DELETE /api/v1/deployments/{name}/domains/{host}", s.signedIn(s.handleRemoveDomain))
	// Jobs: run now or on a schedule (jobs.go)
	api("GET /api/v1/jobs", s.signedIn(s.handleListJobs))
	api("POST /api/v1/jobs", s.signedIn(s.handleCreateJob))
	api("GET /api/v1/jobs/{name}", s.signedIn(s.handleGetJob))
	api("PUT /api/v1/jobs/{name}", s.signedIn(s.handleUpdateJob))
	api("DELETE /api/v1/jobs/{name}", s.signedIn(s.handleDeleteJob))
	api("POST /api/v1/jobs/{name}/runs", s.signedIn(s.handleRunJob))
	api("GET /api/v1/jobs/{name}/runs/{run}", s.signedIn(s.handleGetRun))
	api("POST /api/v1/jobs/{name}/runs/{run}/cancel", s.signedIn(s.handleCancelRun))
	api("GET /api/v1/schedules/next", s.signedIn(s.handleNextRuns))
	// VPSs (vps.go), and the sessions into them over the agents' tunnels (tunnel.go)
	api("GET /api/v1/vps", s.signedIn(s.handleListVPS))
	api("POST /api/v1/vps", s.signedIn(s.handleCreateVPS))
	api("GET /api/v1/vps-options", s.signedIn(s.handleVPSOptions))
	api("GET /api/v1/vps/{name}", s.signedIn(s.handleGetVPS))
	api("POST /api/v1/vps/{name}/power", s.signedIn(s.handleVPSPower))
	api("POST /api/v1/vps/{name}/move", s.signedIn(s.handleMoveVPS))
	api("DELETE /api/v1/vps/{name}/move", s.signedIn(s.handleCancelMove))
	api("PUT /api/v1/vps/{name}/settings", s.signedIn(s.handleVPSSettings))
	api("POST /api/v1/vps/{name}/systemd", s.signedIn(s.handleVPSSystemd)) // decision 0035 (vpsboot.go)
	api("POST /api/v1/vps/{name}/rescue", s.signedIn(s.handleVPSRescue))   // decision 0037 (vpsinside.go)
	api("POST /api/v1/vps/{name}/resize", s.signedIn(s.handleVPSResize))   // decision 0038 (vpsresize.go)
	api("POST /api/v1/vps/{name}/disk", s.signedIn(s.handleVPSGrowDisk))
	api("POST /api/v1/machines/{id}/move-vps", s.signedIn(s.handleMachineMoveVPS)) // decision 0041 (vpsmove.go)
	api("POST /api/v1/vps/{name}/snapshots", s.signedIn(s.handleVPSTakeSnapshot))  // decision 0039 (vpssnapshots.go)
	api("DELETE /api/v1/vps/{name}/snapshots/{id}", s.signedIn(s.handleVPSDeleteSnapshot))
	api("POST /api/v1/vps/{name}/snapshots/{id}/restore", s.signedIn(s.handleVPSRollBack))
	api("GET /api/v1/vps/{name}/metrics", s.signedIn(s.handleVPSMetrics))
	api("POST /api/v1/vps/{name}/ports", s.signedIn(s.handleVPSSharePort)) // VPS links (links.go, decision 0036)
	api("DELETE /api/v1/vps/{name}/ports/{port}", s.signedIn(s.handleVPSUnsharePort))
	api("GET /api/v1/vps/{name}/ports/{port}/domains", s.signedIn(s.handleListVPSDomains)) // vpsdomains.go
	api("POST /api/v1/vps/{name}/ports/{port}/domains", s.signedIn(s.handleAddVPSDomain))
	api("POST /api/v1/vps/{name}/ports/{port}/domains/{host}/verify", s.signedIn(s.handleCheckVPSDomain))
	api("DELETE /api/v1/vps/{name}/ports/{port}/domains/{host}", s.signedIn(s.handleRemoveVPSDomain))
	api("PUT /api/v1/vps/{name}/network", s.signedIn(s.handleVPSNetwork)) // decision 0044 (vpsnet.go)
	api("POST /api/v1/vps/{name}/public-ip", s.signedIn(s.handleVPSTakeIP))
	api("DELETE /api/v1/vps/{name}/public-ip", s.signedIn(s.handleVPSReleaseIP))
	api("POST /api/v1/vps/{name}/public-ip/move", s.signedIn(s.handleVPSMoveIP)) // decision 0045 (vpsfirewall.go)
	api("POST /api/v1/vps/{name}/forwards", s.signedIn(s.handleVPSOpenPort))     // decision 0071 (vpsforwards.go)
	api("DELETE /api/v1/vps/{name}/forwards/{proto}/{port}", s.signedIn(s.handleVPSClosePort))
	api("PUT /api/v1/vps/{name}/firewall", s.signedIn(s.handleVPSFirewall))
	api("PUT /api/v1/vps/{name}/protection", s.signedIn(s.handleVPSProtection))
	api("DELETE /api/v1/vps/{name}", s.signedIn(s.handleDeleteVPS))
	api("GET /api/v1/vps/{name}/terminal", s.handleVPSTerminal) // WebSockets: their own checks
	api("POST /api/v1/vps/{name}/terminal/ticket", s.signedIn(s.handleVPSTerminalTicket))
	api("GET /api/v1/vps/{name}/ssh", s.handleVPSSSH)
	// Agent sandboxes (sandboxes.go, decision 0046): keys and the person's sandboxes
	api("GET /api/v1/sandbox-info", s.signedIn(s.handleSandboxInfo))
	api("GET /api/v1/sandbox-keys", s.signedIn(s.handleListSandboxKeys))
	api("POST /api/v1/sandbox-keys", s.signedIn(s.handleCreateSandboxKey))
	api("DELETE /api/v1/sandbox-keys/{prefix}", s.signedIn(s.handleRevokeSandboxKey))
	api("GET /api/v1/sandboxes", s.signedIn(s.handleListMySandboxes))
	api("DELETE /api/v1/sandboxes/{id}", s.signedIn(s.handleEndMySandbox))
	api("POST /api/v1/sandboxes/{id}/pause", s.signedIn(s.handlePauseMySandbox))        // decision 0061
	api("POST /api/v1/sandboxes/{id}/resume", s.signedIn(s.handleResumeMySandbox))      // decision 0061
	api("POST /api/v1/sandboxes/{id}/terminals", s.signedIn(s.handleMySandboxTerminal)) // decision 0053
	// The sandbox's own page: more time, its internet list, and its files to
	// look at and download.
	api("POST /api/v1/sandboxes/{id}/timeout", s.signedIn(s.handleMySandboxTimeout))
	api("POST /api/v1/sandboxes/{id}/internet", s.signedIn(s.handleMySandboxInternet))
	api("GET /api/v1/sandboxes/{id}/files/list", s.signedIn(s.handleMySandboxListFiles))
	api("GET /api/v1/sandboxes/{id}/files", s.signedIn(s.handleMySandboxGetFile))
	// Preview links (decision 0062, sandboxpreview.go).
	api("POST /api/v1/sandboxes/{id}/previews", s.signedIn(s.handleShareMySandboxPort))
	api("DELETE /api/v1/sandboxes/{id}/previews/{port}", s.signedIn(s.handleCloseMySandboxPort))
	// API keys (decision 0063, sandboxsecrets.go).
	api("GET /api/v1/sandbox-secrets", s.signedIn(s.handleListMySandboxSecrets))
	api("PUT /api/v1/sandbox-secrets/{name}", s.signedIn(s.handlePutMySandboxSecret))
	api("DELETE /api/v1/sandbox-secrets/{name}", s.signedIn(s.handleDeleteMySandboxSecret))
	api("GET /api/v1/sandbox-templates", s.signedIn(s.handleListMySandboxTemplates)) // sandboxtemplates.go
	api("GET /api/v1/sandbox-templates/{name}", s.signedIn(s.handleGetMySandboxTemplate))
	api("PUT /api/v1/sandbox-templates/{name}", s.signedIn(s.handlePutMySandboxTemplate))
	api("DELETE /api/v1/sandbox-templates/{name}", s.signedIn(s.handleDeleteMySandboxTemplate))
	api("GET /api/v1/sandbox-volumes", s.signedIn(s.handleListMySandboxVolumes)) // sandboxvolumes.go
	api("POST /api/v1/sandbox-volumes", s.signedIn(s.handleCreateMySandboxVolume))
	api("DELETE /api/v1/sandbox-volumes/{name}", s.signedIn(s.handleDeleteMySandboxVolume))
	api("GET /api/v1/ssh-keys", s.signedIn(s.handleListSSHKeys))
	api("POST /api/v1/ssh-keys", s.signedIn(s.handleAddSSHKey))
	api("DELETE /api/v1/ssh-keys/{id}", s.signedIn(s.handleDeleteSSHKey))
	// Community apps' API calls: the real key is added here (egress.go). The app
	// proves itself with its stand-in token, not a session.
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		mux.HandleFunc(m+" /egress/", s.handleEgress)
	}
	// The image registry, for builders and machines (imagegate.go).
	for _, m := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"} {
		mux.HandleFunc(m+" /v2/", s.handleRegistry)
	}
	// Providers: share
	api("GET /api/v1/capacity", s.signedIn(s.handleListCapacity))
	api("POST /api/v1/capacity", s.signedIn(s.handlePromiseCapacity))
	api("POST /api/v1/capacity/{id}/key", s.signedIn(s.handleCapacityKey))
	api("DELETE /api/v1/capacity/{id}", s.signedIn(s.handleWithdrawCapacity))
	api("GET /api/v1/machines/{id}/metrics", s.signedIn(s.handleMachineMetrics))
	// Both: usage
	api("GET /api/v1/leases", s.signedIn(s.handleLeases))
	api("GET /api/v1/usage", s.signedIn(s.handleUsage))
	api("GET /api/v1/failovers", s.signedIn(s.handleFailovers))
	// An organization's admin and server maintainers: their own server key
	api("GET /api/v1/org/server-key", s.serversOnly(s.handleServerKey))
	api("POST /api/v1/org/server-key", s.serversOnly(s.handleNewServerKey))
	// An organization's admin: its invite links and people
	api("GET /api/v1/org", s.orgAdminOnly(s.handleOrg))
	api("POST /api/v1/org/invite", s.orgAdminOnly(s.handleNewInvite))
	api("POST /api/v1/org/maintainer-invite", s.orgAdminOnly(s.handleNewMaintainerInvite))
	api("GET /api/v1/org/members", s.orgAdminOnly(s.handleOrgMembers))
	api("PUT /api/v1/org/members/{id}", s.orgAdminOnly(s.handleSetMember))
	api("DELETE /api/v1/org/members/{id}", s.orgAdminOnly(s.handleRemoveMember))
	api("POST /api/v1/org/members/{id}/server-key", s.orgAdminOnly(s.handleNewMemberServerKey))
	// Admins: the platform admin everywhere, an organization's admin in it
	api("GET /api/v1/admin/overview", s.staffOnly(s.handleOverview))
	api("GET /api/v1/admin/trends", s.staffOnly(s.handleTrends))
	api("DELETE /api/v1/admin/machines/{id}", s.staffOnly(s.handleAdminRemoveMachine))
	api("PUT /api/v1/admin/machines/{id}/role", s.adminOnly(s.handleSetMachineRole))
	api("GET /api/v1/admin/sandbox-machines", s.adminOnly(s.handleListSandboxMachines))    // sandboxes.go
	api("PUT /api/v1/admin/machines/{id}/sandboxes", s.adminOnly(s.handleSetSandboxTrust)) // sandboxes.go
	api("GET /api/v1/admin/labs", s.adminOnly(s.handleAdminLabs))                          // labsadmin.go
	// Gateways: the private network, fixed outgoing and public addresses (gateways.go, decision 0044)
	api("GET /api/v1/admin/gateways", s.adminOnly(s.handleListGateways))
	api("POST /api/v1/admin/gateways", s.adminOnly(s.handleAddGateway))
	api("DELETE /api/v1/admin/gateways/{id}", s.adminOnly(s.handleRemoveGateway))
	api("POST /api/v1/admin/gateways/{id}/token", s.adminOnly(s.handleGatewayToken))
	api("POST /api/v1/admin/gateways/{id}/ips", s.adminOnly(s.handleAddGatewayIP))
	api("DELETE /api/v1/admin/gateways/{id}/ips/{ip}", s.adminOnly(s.handleRemoveGatewayIP))
	api("GET /api/v1/admin/addresses", s.adminOnly(s.handleAddressHistory))
	api("GET /api/v1/admin/builders", s.adminOnly(s.handleListBuilders))
	api("POST /api/v1/admin/builders", s.adminOnly(s.handleAddBuilder))
	api("GET /api/v1/orgs", s.adminOnly(s.handleListOrgs))
	api("GET /api/v1/admin/users", s.adminOnly(s.handleUsers))
	api("PUT /api/v1/admin/users", s.adminOnly(s.handleSetRole))
	api("GET /api/v1/admin/security", s.adminOnly(s.handleSecurityLog))
	api("POST /api/v1/admin/users/{id}/suspend", s.adminOnly(s.handleSuspend)) // suspend.go, decision 0079
	api("DELETE /api/v1/admin/users/{id}/suspend", s.adminOnly(s.handleRestore))
	api("POST /api/v1/admin/users/{id}/credits", s.adminOnly(s.handleGrantCredits)) // billing.go
	// Buying credits (payments.go, decision 0052).
	api("GET /api/v1/payments", s.signedIn(s.handlePayments))
	api("POST /api/v1/payments", s.signedIn(s.handleBuy))
	api("PUT /api/v1/payments/{id}", s.signedIn(s.handleClaimPayment))
	api("DELETE /api/v1/payments/{id}", s.signedIn(s.handleCancelPayment))
	api("POST /api/v1/payments/webhook/{provider}", s.handlePaymentWebhook)
	api("GET /api/v1/admin/payments", s.adminOnly(s.handleAdminPayments))
	api("POST /api/v1/admin/payments/{id}/{action}", s.adminOnly(s.handlePaymentAction))
	// Use case requests from the front page's form (usecases.go).
	api("POST /api/v1/use-cases", jsonWrites(s.handleAskUseCase))
	api("GET /api/v1/admin/use-cases", s.adminOnly(s.handleUseCaseRequests))
	api("PUT /api/v1/admin/use-cases/{id}", s.adminOnly(s.handleSetUseCaseRequest))
	api("DELETE /api/v1/admin/use-cases/{id}", s.adminOnly(s.handleDeleteUseCaseRequest))
}

// spa serves the dashboard: a file if there is one, otherwise index.html, so
// the React router's paths (/deploy, /admin/capacity, …) load on refresh. An
// address that is no page (pages.go) gets the same file, which says so, with 404.
func (s *Server) spa() http.Handler {
	ui, _ := fs.Sub(webFiles, "ui")
	files := http.FileServer(http.FS(ui))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		safeHeaders(w, r)
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if strings.HasPrefix(p, "api/") {
			fail(w, 404, "no such API")
			return
		}
		if p != "" {
			if st, err := fs.Stat(ui, p); err == nil && !st.IsDir() {
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
		}
		// A script of an older build, asked for by a tab opened before an
		// update: a page in its place would only confuse the browser.
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "no-store")
			fail(w, 404, "no such file")
			return
		}
		// When the dashboard is served from another host (DASHBOARD_URL, such
		// as Vercel), its pages open there. The files above (scripts, icons)
		// still load, for tabs opened before the move.
		if to := s.dashboardElsewhere(r); to != "" {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, to+r.URL.RequestURI(), http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		if !isPage(uiPages(), p) {
			page, _ := fs.ReadFile(ui, "index.html")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			w.Write(page)
			return
		}
		http.ServeFileFS(w, r, ui, pageHTML(ui, p))
	})
}

// pageHTML is the file for a page of the dashboard. Its build writes one for
// each public page (guides/deploy-an-app.html, and home.html for /), with that
// page's title, description and address: search engines and link previews read
// them without running the app. Every other page gets index.html.
func pageHTML(ui fs.FS, p string) string {
	if p == "" {
		p = "home"
	}
	if st, err := fs.Stat(ui, p+".html"); err == nil && !st.IsDir() {
		return p + ".html"
	}
	return "index.html"
}

// dashboardElsewhere is where this request's page lives when DASHBOARD_URL
// puts the dashboard on another host, or "" when it is served here. A request
// that already arrived at that host gets the page, so a mistaken DNS record
// can't make a loop.
func (s *Server) dashboardElsewhere(r *http.Request) string {
	to := s.dashboardURL()
	if to == s.publicURL() {
		return ""
	}
	u, err := url.Parse(to)
	if err != nil || u.Host == "" || strings.EqualFold(u.Host, r.Host) {
		return ""
	}
	return to
}

// handleMe tells the dashboard who is logged in, their credits, and what the
// platform offers them.
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, u account) {
	avail := map[string]bool{}
	for f := range downloads {
		avail[f] = s.downloadPath(f) != ""
	}
	writeJSON(w, 200, map[string]any{"user": u, "credits": s.creditsOf(u.ID), "billing": s.billingStatusOf(u.ID), "app_url": s.cfg.AppURL,
		"storage":    map[string]float64{"disk_gb_hour": s.cfg.Billing.DiskRate, "snapshot_gb_hour": s.cfg.Billing.SnapshotRate, "public_ip_hour": s.cfg.Billing.IPRate},
		"public_url": s.publicURL(), "downloads": avail, "sizes": sizesView(), "custom_size": customLimits(),
		"modes": []string{proto.ModeSpot, proto.ModeStandby, proto.ModeActive}, "builds": s.buildsOn(), "github": s.app != nil,
		"domains": domainsInfo{On: s.domainsOn(), HTTPS: s.cfg.DomainsHTTPS != "", Target: s.cfg.DomainsTarget}})
}

// downloadPath is a file this control plane hands out, if it has it.
func (s *Server) downloadPath(name string) string {
	if s.cfg.DownloadDir == "" || (downloads[name] == "" && downloads[otherCLIName(name)] == "") {
		return ""
	}
	for _, n := range []string{name, otherCLIName(name)} {
		if n == "" {
			continue
		}
		p := filepath.Join(s.cfg.DownloadDir, n)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// handleDownload hands out the desktop app, the CLI and the agent: built with
// this control plane's address and no secrets inside.
// handleDownloads lists what this server offers for download, with sizes,
// and its own address, for the download page. It is public, as the files are.
// The page may be served from another host (such as Vercel), so it links to
// the files at this address.
func (s *Server) handleDownloads(w http.ResponseWriter, r *http.Request) {
	files := map[string]int64{}
	for f := range downloads {
		if p := s.downloadPath(f); p != "" {
			if st, err := os.Stat(p); err == nil {
				files[f] = st.Size()
			}
		}
	}
	writeJSON(w, 200, map[string]any{"server": s.publicURL(), "files": files})
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if n, ok := unameNames[name]; ok {
		name = n
	}
	p := s.downloadPath(name)
	if p == "" {
		fail(w, 404, "that download is not available here yet")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeFile(w, r, p)
}

// --- consumers

type copyView struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Machine string `json:"machine"`
	State   string `json:"state"`
	Tunnel  bool   `json:"tunnel"`
	Attempt int    `json:"attempt"`
	Error   string `json:"error,omitempty"`
	Started int64  `json:"started,omitempty"`
	Updated int64  `json:"updated"`
	Digest  string `json:"digest,omitempty"` // the build it runs
	// Its health checks (health.go): starting, healthy or unhealthy; the last
	// failure; restarts for failing them. Empty from agents before health checks.
	Health      string `json:"health,omitempty"`
	HealthError string `json:"health_error,omitempty"`
	Restarts    int    `json:"restarts,omitempty"`
	Current     bool   `json:"current,omitempty"` // it runs the app's target build and variables
	// Listening: the ports its app listens on inside the container, as its
	// machine last saw them; absent while not known (decision 0032).
	Listening *[]proto.ListenPort `json:"listening,omitempty"`
}

// rolloutView is a redeploy under way: copies on the new build that serve
// (or, standbys, run warm), out of the copies the app wants.
type rolloutView struct {
	Done  int   `json:"done"`
	Of    int   `json:"of"`
	Since int64 `json:"since"`
}

type deploymentView struct {
	Name       string             `json:"name"`
	Kind       string             `json:"kind"`
	Image      string             `json:"image"`
	Port       int                `json:"port,omitempty"`
	Size       string             `json:"size,omitempty"`
	Units      int                `json:"units"`
	CPUMilli   int                `json:"cpu_milli"`
	MemMB      int                `json:"mem_mb"`
	Mode       string             `json:"mode"`
	Replicas   int                `json:"replicas"`
	Env        map[string]string  `json:"env,omitempty"`
	Secrets    []secretView       `json:"secrets,omitempty"` // names and where they are: never values
	URL        string             `json:"url,omitempty"`
	Status     string             `json:"status"` // building, serving, starting, waiting, retrying, failed, expired, paused, done
	Detail     string             `json:"detail,omitempty"`
	Owner      string             `json:"owner,omitempty"`
	OrgID      string             `json:"org_id,omitempty"`
	OrgName    string             `json:"org_name,omitempty"`
	Created    int64              `json:"created"`
	LeaseUntil int64              `json:"lease_until,omitempty"`
	Credits    float64            `json:"credits"` // spent on it so far
	Copies     []copyView         `json:"copies"`
	Logs       string             `json:"logs,omitempty"` // details only
	Failovers  []failoverView     `json:"failovers,omitempty"`
	Digest     string             `json:"digest,omitempty"`       // the build every copy should run; empty: never pinned
	DigestAt   int64              `json:"digest_at,omitempty"`    // when it became that build
	Rollout    *rolloutView       `json:"rollout,omitempty"`      // a redeploy under way
	UpdateErr  string             `json:"update_error,omitempty"` // why the last redeploy was rolled back (for a day)
	Source     *buildSource       `json:"source,omitempty"`       // built from source: where from
	Project    string             `json:"project,omitempty"`      // imported together with others: their shared label
	Build      *buildView         `json:"build,omitempty"`        // built from source: its newest build
	Health     *proto.HealthCheck `json:"health,omitempty"`       // how its copies are checked
	Warnings   []string           `json:"warnings,omitempty"`     // only when it was just deployed: what to check, such as its port
}

type workloadRec struct {
	id, name, kind, image, cmd, env, size, mode, state, owner, createdBy, orgID, orgName string
	digest, rolloutError, source, project, health, held                                  string
	port, cpu, mem, units, replicas                                                      int
	created, leaseUntil, digestAt, rolloutAt, rolloutErrorAt, configRev                  int64
	configChanging                                                                       bool
}

const workloadCols = `w.id, w.name, w.kind, w.image, w.cmd, w.env, w.size, w.mode, w.state, COALESCE(x.email, ''), w.created_by,
  COALESCE(w.org_id, ''), COALESCE(o.name, ''), w.port, w.cpu_milli, w.mem_mb, w.units, w.replicas, w.created_at, w.lease_until,
  w.digest, w.digest_at, w.rollout_at, w.rollout_error, w.source, w.project, w.rollout_error_at, w.config_rev, w.rollout_config <> '',
  w.health, w.held`

const workloadFrom = ` FROM workloads w LEFT JOIN users x ON x.id = w.created_by LEFT JOIN orgs o ON o.id = w.org_id`

func scanWorkload(sc interface{ Scan(...any) error }) (workloadRec, error) {
	var w workloadRec
	err := sc.Scan(&w.id, &w.name, &w.kind, &w.image, &w.cmd, &w.env, &w.size, &w.mode, &w.state, &w.owner, &w.createdBy,
		&w.orgID, &w.orgName, &w.port, &w.cpu, &w.mem, &w.units, &w.replicas, &w.created, &w.leaseUntil,
		&w.digest, &w.digestAt, &w.rolloutAt, &w.rolloutError, &w.source, &w.project, &w.rolloutErrorAt, &w.configRev, &w.configChanging, &w.health, &w.held)
	return w, err
}

// deployment works out what a consumer sees about a workload: its copies, and
// its state in plain words with the reason it waits or failed.
func (s *Server) deployment(rec workloadRec, details bool) deploymentView {
	v := deploymentView{Name: rec.name, Kind: rec.kind, Image: rec.image, Port: rec.port, Size: rec.size, Units: rec.units,
		CPUMilli: rec.cpu, MemMB: rec.mem, Mode: rec.mode, Replicas: rec.replicas, Owner: rec.owner, OrgID: rec.orgID,
		OrgName: rec.orgName, Created: rec.created, LeaseUntil: rec.leaseUntil, Copies: []copyView{},
		Digest: rec.digest, DigestAt: rec.digestAt, Source: decodeSource(rec.source), Project: rec.project}
	if v.Source != nil {
		if bs := s.buildsOf(rec, 1, ""); len(bs) > 0 {
			v.Build = &bs[0]
			if !details {
				v.Build.Logs = ""
			}
		}
	}
	if e := decodeEnv(rec.env); len(e) > 0 {
		v.Env = e
	}
	if sv := s.secretsOf(rec.id, rec.orgID); len(sv) > 0 {
		v.Secrets = sv
	}
	if rec.kind == proto.KindService {
		v.URL = s.appURL(rec.name)
		hc := decodeHealth(rec.health)
		v.Health = &hc
	}
	rows, err := s.db.Query(`SELECT i.id, i.role, COALESCE(m.name, i.machine_id), i.state, i.tunnel, i.attempt, i.error, i.started_at, i.updated_at, i.digest, i.output, i.config_rev,
  i.health, i.health_error, i.restarts, i.listening
FROM instances i LEFT JOIN machines m ON m.id = i.machine_id WHERE i.workload_id = ? ORDER BY i.created_at DESC LIMIT 20`, rec.id)
	var lastLogs, lastErr string
	if err == nil {
		for rows.Next() {
			var c copyView
			var out, listen string
			var rev int64
			rows.Scan(&c.ID, &c.Role, &c.Machine, &c.State, &c.Tunnel, &c.Attempt, &c.Error, &c.Started, &c.Updated, &c.Digest, &out, &rev,
				&c.Health, &c.HealthError, &c.Restarts, &listen)
			if listen != "" {
				var ports []proto.ListenPort
				if json.Unmarshal([]byte(listen), &ports) == nil {
					c.Listening = &ports
				}
			}
			c.Current = c.Digest == rec.digest && rev == rec.configRev
			if lastLogs == "" && out != "" && (c.Role == proto.RolePrimary || details) {
				lastLogs = out
			}
			if lastErr == "" && c.Error != "" {
				lastErr = c.Error
			}
			v.Copies = append(v.Copies, c)
		}
		rows.Close()
	}
	var serving, starting, answering, live, unhealthy int
	unhealthyErr := ""
	recentFail := false
	for _, c := range v.Copies {
		switch c.State {
		case proto.StateRunning:
			live++
			if c.Role == proto.RolePrimary && (c.Tunnel || rec.kind == proto.KindJob) {
				serving++
			} else if c.Role == proto.RolePrimary {
				starting++
				answering++ // running: its tunnel opens once the app passes its health check
			}
			if c.Health == proto.HealthUnhealthy || (c.Health == proto.HealthStarting && c.Restarts > 0) {
				unhealthy++
				if unhealthyErr == "" {
					unhealthyErr = c.HealthError
				}
			}
		case proto.StateAssigned, proto.StateStarting:
			live++
			if c.Role == proto.RolePrimary {
				starting++
			}
		case proto.StateFailed, proto.StateLost, proto.StateEvicted:
			if c.Updated > nowMS()-failedRecently.Milliseconds() {
				recentFail = true
			}
		}
	}
	switch {
	case rec.state == "building" && v.Build != nil && v.Build.Status == "queued":
		v.Status, v.Detail = "building", "waiting for a builder"
	case rec.state == "building":
		v.Status, v.Detail = "building", "building it from "+v.Source.Repo
	case rec.state == "failed" && v.Build != nil && v.Build.Status == proto.BuildFailed && rec.digest == "":
		v.Status, v.Detail = "failed", "the build failed: "+v.Build.Error
	case rec.state == "failed":
		v.Status, v.Detail = "failed", lastErr
		if v.Detail == "" {
			v.Detail = lastLine(lastLogs)
		}
	case rec.state == "expired":
		v.Status, v.Detail = "expired", "its organization's lease ended"
	case rec.state == "paused" && rec.held == heldSuspended:
		v.Status, v.Detail = "paused", suspendedNote
	case rec.state == "paused": // the stop at zero (billing.go)
		v.Status, v.Detail = "paused", "its account ran out of credits: add credits and it starts again by itself"
	case rec.state == "done":
		v.Status = "done"
	case serving > 0:
		v.Status = "serving"
		if unhealthy > 0 {
			v.Detail = fmt.Sprintf("%d copy failing its health check (%s): restarting it", unhealthy, unhealthyErr)
		}
	case starting > 0 && answering == starting && unhealthy > 0:
		v.Status, v.Detail = "starting", "failing its health check ("+unhealthyErr+"): restarting it"
	case starting > 0 && answering == starting && rec.port > 0:
		v.Status, v.Detail = "starting", "started: waiting for it to pass its health check ("+healthWhat(v.Health, rec.port)+")"
	case starting > 0:
		v.Status, v.Detail = "starting", "downloading the image and starting it"
	case recentFail:
		v.Status, v.Detail = "retrying", lastErr+": trying another machine"
	default:
		v.Status, v.Detail = "waiting", s.waitingReason(rec)
	}
	if rec.rolloutAt > 0 && rec.state == "active" {
		wantP, wantS := workloadRow{mode: rec.mode, replicas: rec.replicas}.wants()
		ro := &rolloutView{Of: wantP + wantS, Since: rec.rolloutAt}
		for _, c := range v.Copies {
			if c.Current && c.State == proto.StateRunning && (c.Tunnel || c.Role == proto.RoleStandby) {
				ro.Done++
			}
		}
		ro.Done = min(ro.Done, ro.Of)
		v.Rollout = ro
		if v.Status == "serving" {
			what := "updating to the new build"
			if rec.configChanging {
				what = "applying the new variables"
			}
			v.Detail = fmt.Sprintf("%s: %d of %d copies done", what, ro.Done, ro.Of)
		}
	} else if rec.rolloutError != "" && nowMS()-max(rec.digestAt, rec.rolloutErrorAt) < (24*time.Hour).Milliseconds() {
		v.UpdateErr = rec.rolloutError
		if v.Status == "serving" {
			v.Detail = "the last redeploy was rolled back, " + rec.rolloutError
		}
	}
	if details {
		v.Logs = lastLogs
		v.Failovers = s.failoversOf(` AND f.workload_id = ?`, rec.id)
	}
	var mc int64
	s.db.QueryRow(`SELECT COALESCE(SUM(-x.delta_mc), 0) FROM credit_ledger x JOIN leases l ON l.id = x.lease_id
WHERE l.workload_id = ? AND x.delta_mc < 0`, rec.id).Scan(&mc)
	v.Credits = float64(mc) / 1000
	return v
}

// lastLine is the last line a program printed, usually its error.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

// waitingReason says why a workload has no copy placed yet.
func (s *Server) waitingReason(rec workloadRec) string {
	cond, args := scope{Org: rec.orgID}.cond("m.org_id")
	ms, err := s.machines(` AND m.status = 'online' AND m.role = '' AND `+cond, args...)
	switch {
	case err != nil:
		return "being placed on a machine"
	case len(ms) == 0:
		return "no machine in this cloud is online right now: it starts as soon as one joins"
	}
	for _, m := range ms {
		if m.CPUMilli >= rec.cpu && m.MemMB >= rec.mem {
			return "no machine has room for this size right now: it starts when one frees up"
		}
	}
	return "no machine online shares this much: pick a smaller size, or wait for a bigger machine"
}

// ownDeployment loads a deployment its consumer, or an admin of its cloud, may see.
func (s *Server) ownDeployment(name string, u account) (workloadRec, error) {
	rec, err := scanWorkload(s.db.QueryRow(`SELECT `+workloadCols+workloadFrom+` WHERE w.name = ? AND w.state != 'removed' AND w.job_id = ''`, name))
	if err != nil || (rec.createdBy != u.ID && !u.manages(rec.orgID)) {
		return rec, errors.New("no such app")
	}
	return rec, nil
}

func (s *Server) listDeployments(where string, args ...any) ([]deploymentView, error) {
	// A job's runs are on its own page (jobs.go), not among the deployments.
	rows, err := s.db.Query(`SELECT `+workloadCols+workloadFrom+` WHERE w.state != 'removed' AND w.job_id = ''`+where+` ORDER BY w.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	var recs []workloadRec
	for rows.Next() {
		if rec, err := scanWorkload(rows); err == nil {
			recs = append(recs, rec)
		}
	}
	rows.Close()
	out := []deploymentView{}
	for _, rec := range recs {
		out = append(out, s.deployment(rec, false))
	}
	return out, nil
}

// handleListDeployments: the person's own apps; ?all=1 lets an admin see
// every app in the scope (an organization's admin: every app in it).
func (s *Server) handleListDeployments(w http.ResponseWriter, r *http.Request, u account) {
	var where string
	var args []any
	if (u.IsAdmin || u.runsOrg()) && r.URL.Query().Get("all") != "" {
		cond, a := s.scopeOf(r, u).cond("w.org_id")
		where, args = ` AND `+cond, a
	} else {
		where, args = ` AND w.created_by = ?`, []any{u.ID}
	}
	out, err := s.listDeployments(where, args...)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// handleCreateDeployment deploys an image as a service; its address comes back
// at once and works as soon as a copy runs. The size is small, medium, large,
// or custom with its own CPU and memory. An organization's app may have a
// lease: it stops when the lease ends.
func (s *Server) handleCreateDeployment(w http.ResponseWriter, r *http.Request, u account) {
	var req appRequest
	if !readJSON(w, r, &req) {
		return
	}
	org := s.scopeOf(r, u).target(u)
	spec, code, err := s.appSpec(r.Context(), &req, u, org)
	if err == nil && org == "" && s.refuseRunway(w, u.ID, spendOf(spec), "this app can't start") {
		return // on community machines its creator pays (billing.go)
	}
	var v proto.WorkloadView
	if err == nil {
		v, code, err = s.createWorkload(spec)
	}
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	what := req.Image
	if req.Source != nil {
		what = req.Source.Repo
	}
	log.Printf("web: %s deployed %s (%s, %s: %d mCPU %d MB, %s) in %q", u.Email, req.Name, what, req.Size, spec.CPUMilli, spec.MemMB, req.Mode, org)
	rec, _ := s.ownDeployment(req.Name, u)
	out := s.deployment(rec, false)
	out.Warnings = v.Warnings
	writeJSON(w, 200, out)
}

// maxImportApps is the most apps one import can create.
const maxImportApps = 10

// handleImport deploys the apps of one repository as one project: all of them
// or, if any has a problem, none. A failed import leaves nothing behind to pay
// for or clean up.
func (s *Server) handleImport(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Project      string       `json:"project"`
		Mode         string       `json:"mode"`
		Replicas     int          `json:"replicas"`
		LeaseMinutes int          `json:"lease_minutes"`
		Apps         []appRequest `json:"apps"`
	}
	// Larger than readJSON allows: several apps' variables and secrets.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&req); err != nil {
		fail(w, 400, "bad request body")
		return
	}
	req.Project = strings.ToLower(strings.TrimSpace(req.Project))
	switch {
	case !appNameRe.MatchString(req.Project):
		fail(w, 400, "the project name must be 1 to 30 lowercase letters, digits or dashes, starting with a letter")
		return
	case len(req.Apps) == 0 || len(req.Apps) > maxImportApps:
		fail(w, 400, fmt.Sprintf("a project has 1 to %d apps", maxImportApps))
		return
	}
	org := s.scopeOf(r, u).target(u)
	seen := map[string]bool{}
	specs := make([]workloadSpec, len(req.Apps))
	for i := range req.Apps {
		a := &req.Apps[i]
		a.Mode, a.Replicas, a.LeaseMinutes = req.Mode, req.Replicas, req.LeaseMinutes
		if a.Source == nil {
			fail(w, 400, "every app in a project comes from a repository")
			return
		}
		spec, code, err := s.appSpec(r.Context(), a, u, org)
		if err != nil {
			fail(w, code, a.Name+": "+err.Error())
			return
		}
		if seen[spec.Name] {
			fail(w, 400, spec.Name+" is used for two apps: give each its own name")
			return
		}
		seen[spec.Name] = true
		spec.Project = req.Project
		specs[i] = spec
	}
	if org == "" {
		var spend int64
		for _, spec := range specs {
			spend += spendOf(spec)
		}
		if s.refuseRunway(w, u.ID, spend, "these apps can't start") {
			return
		}
	}
	if _, code, err := s.createWorkloads(specs); err != nil {
		fail(w, code, err.Error())
		return
	}
	out := make([]deploymentView, 0, len(specs))
	for _, spec := range specs {
		log.Printf("web: %s imported %s (%s) as part of %s in %q", u.Email, spec.Name, spec.Source.Repo, req.Project, org)
		if rec, err := s.ownDeployment(spec.Name, u); err == nil {
			out = append(out, s.deployment(rec, false))
		}
	}
	writeJSON(w, 200, map[string]any{"project": req.Project, "deployments": out})
}

// appRequest is one app to deploy.
type appRequest struct {
	Name         string             `json:"name"`
	Image        string             `json:"image"`
	Source       *buildSource       `json:"source"` // instead of an image: build it from this repository
	Port         int                `json:"port"`
	Size         string             `json:"size"`
	CPUMilli     int                `json:"cpu_milli"` // custom size only
	MemMB        int                `json:"mem_mb"`    // custom size only
	Mode         string             `json:"mode"`
	Replicas     int                `json:"replicas"`
	Env          map[string]string  `json:"env"`
	Secrets      []secretInput      `json:"secrets"`
	LeaseMinutes int                `json:"lease_minutes"`
	Health       *proto.HealthCheck `json:"health"` // nil: a TCP check of the port with the defaults
}

// appSpec checks an app request and turns it into a workload to create.
func (s *Server) appSpec(ctx context.Context, req *appRequest, u account, org string) (workloadSpec, int, error) {
	req.Name, req.Image = strings.ToLower(strings.TrimSpace(req.Name)), strings.TrimSpace(req.Image)
	if req.Size == "" {
		req.Size = "small"
	}
	cpu, mem := req.CPUMilli, req.MemMB
	if units, ok := appSizes[req.Size]; ok {
		cpu, mem = units*unitCPU, units*unitMem
	}
	var none workloadSpec
	switch {
	case !appNameRe.MatchString(req.Name):
		return none, 400, errors.New("the name must be 1 to 30 lowercase letters, digits or dashes, starting with a letter")
	case reservedNames[req.Name], req.Name == s.targetName():
		return none, 409, errors.New("that name is reserved: pick another")
	case appSizes[req.Size] == 0 && req.Size != "custom":
		return none, 400, errors.New("size must be small, medium, large or custom")
	case cpu < customMinCPU || cpu > customMaxCPU || mem < customMinMem || mem > customMaxMem:
		return none, 400, fmt.Errorf("a custom size is %g to %d cores and %d MB to %d GB",
			float64(customMinCPU)/1000, customMaxCPU/1000, customMinMem, customMaxMem/1024)
	case req.LeaseMinutes < 0 || req.LeaseMinutes > 7*24*60:
		return none, 400, errors.New("a lease is 1 minute to 7 days")
	}
	if req.Source != nil {
		if code, err := s.checkSource(ctx, req.Source, u); err != nil {
			return none, code, err
		}
	}
	var leaseUntil int64
	if req.LeaseMinutes > 0 {
		leaseUntil = time.Now().Add(time.Duration(req.LeaseMinutes) * time.Minute).UnixMilli()
	}
	if req.Source != nil && req.Image != "" {
		return none, 400, errors.New("give an image or a repository to build, not both")
	}
	return workloadSpec{
		WorkloadRequest: proto.WorkloadRequest{Name: req.Name, Kind: proto.KindService, Image: req.Image, Port: req.Port,
			CPUMilli: cpu, MemMB: mem, Mode: req.Mode, Replicas: req.Replicas, Env: req.Env, Owner: u.Email, Health: req.Health},
		CreatedBy: u.ID, Size: req.Size, OrgID: org, LeaseUntil: leaseUntil, Secrets: req.Secrets, Source: req.Source}, 200, nil
}

func (s *Server) handleGetDeployment(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, s.deployment(rec, true))
}

func (s *Server) handleDeleteDeployment(w http.ResponseWriter, r *http.Request, u account) {
	name := r.PathValue("name")
	if _, err := s.ownDeployment(name, u); err != nil {
		fail(w, 404, err.Error())
		return
	}
	if code, err := s.stopWorkload(name, "removed"); err != nil {
		fail(w, code, err.Error())
		return
	}
	log.Printf("web: %s removed %s", u.Email, name)
	writeJSON(w, 200, map[string]string{"removed": name})
}

// window reads ?minutes= for graphs: 5 minutes to 30 days, 30 minutes by default.
func window(r *http.Request) time.Duration {
	m, err := strconv.Atoi(r.URL.Query().Get("minutes"))
	if err != nil || m <= 0 {
		m = 30
	}
	return time.Duration(min(max(m, 5), 30*24*60)) * time.Minute
}

func (s *Server) handleDeploymentMetrics(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	ids := s.ids(`SELECT id FROM instances WHERE workload_id = ? AND started_at > 0`, rec.id)
	// ?instance= narrows the graphs to one copy.
	if one := r.URL.Query().Get("instance"); one != "" {
		if !slices.Contains(ids, one) {
			fail(w, 404, "no such copy of this app")
			return
		}
		ids = []string{one}
	}
	pts, err := s.metrics.instancesSeries(ids, window(r))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	// Request numbers (traffic.go); without them the CPU and memory still show.
	traffic, err := s.metrics.trafficSeries(ids, window(r))
	if err != nil {
		log.Printf("metrics: requests to %s: %v", rec.id, err)
		traffic = []trafficPoint{}
	}
	writeJSON(w, 200, map[string]any{"usage": pts, "traffic": traffic, "cpu_milli": rec.cpu, "mem_mb": rec.mem})
}

// followFor is how long logs stream after the dashboard last asked.
const followFor = 30 * time.Second

// handleDeploymentLogs returns each copy's latest log lines. With ?follow=1
// the agents send new lines every few seconds for the next followFor, so the
// dashboard can show them live while someone watches.
func (s *Server) handleDeploymentLogs(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if r.URL.Query().Get("follow") != "" {
		var was int64
		s.db.QueryRow(`SELECT logs_until FROM workloads WHERE id = ?`, rec.id).Scan(&was)
		s.db.Exec(`UPDATE workloads SET logs_until = ? WHERE id = ?`, time.Now().Add(followFor).UnixMilli(), rec.id)
		if was < nowMS() {
			// Just started following: tell the agents now, not at their next sync.
			for _, m := range s.ids(`SELECT DISTINCT machine_id FROM instances WHERE workload_id = ? AND state IN `+active, rec.id) {
				s.db.Exec(`UPDATE machines SET version = version + 1 WHERE id = ?`, m)
				s.waits.wake(m)
			}
		}
	}
	// The copies that run come first (the serving ones first of all), then the
	// newest that stopped. Newest first alone hid the serving copy of an app
	// whose standby had been replaced five times since it started.
	rows, err := s.db.Query(`SELECT i.id, i.role, COALESCE(m.name, ''), i.state, i.output, i.updated_at FROM instances i
LEFT JOIN machines m ON m.id = i.machine_id WHERE i.workload_id = ? AND (i.state IN `+active+` OR i.output != '')
ORDER BY (i.state IN `+active+`) DESC, (i.role = 'primary') DESC, i.created_at DESC LIMIT 10`, rec.id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	type logsView struct {
		Instance string `json:"instance"`
		Role     string `json:"role"`
		Machine  string `json:"machine"`
		State    string `json:"state"`
		Logs     string `json:"logs"`
		Updated  int64  `json:"updated"`
	}
	out := []logsView{}
	for rows.Next() {
		var l logsView
		rows.Scan(&l.Instance, &l.Role, &l.Machine, &l.State, &l.Logs, &l.Updated)
		out = append(out, l)
	}
	writeJSON(w, 200, out)
}

// copyID is the shape of a copy's id (newID("i")).
var copyID = regexp.MustCompile(`^i-[0-9a-f]{4,32}$`)

// handleDeploymentLogHistory searches an app's past lines in VictoriaLogs:
// ?minutes= the window (30 by default), ?q= text to look for (any case),
// ?instance= one copy's lines, ?limit= the most lines (the newest are kept).
func (s *Server) handleDeploymentLogHistory(w http.ResponseWriter, r *http.Request, u account) {
	rec, err := s.ownDeployment(r.PathValue("name"), u)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	if s.logs == nil {
		fail(w, 501, "this control plane keeps no log history (no VictoriaLogs): only the latest lines")
		return
	}
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit <= 0 {
		limit = 500
	}
	limit = min(limit, 2000)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 200 {
		fail(w, 400, "search for at most 200 characters")
		return
	}
	instance := r.URL.Query().Get("instance")
	if instance != "" && !copyID.MatchString(instance) {
		fail(w, 400, "instance: a copy's id, such as i-1a2b3c4d")
		return
	}
	lines, err := s.logs.search(rec.id, instance, q, window(r), limit)
	if err != nil {
		log.Printf("logs: %v", err)
		fail(w, 502, "the log history is unavailable right now")
		return
	}
	writeJSON(w, 200, map[string]any{"lines": lines, "limit": limit})
}

// --- providers

// handleMachineMetrics graphs a machine: the whole device, and the platform's
// part of it. Its provider and the admins of its cloud may look.
func (s *Server) handleMachineMetrics(w http.ResponseWriter, r *http.Request, u account) {
	ms, err := s.machines(` AND m.id = ?`, r.PathValue("id"))
	if err != nil || len(ms) == 0 || (ms[0].ownerID != u.ID && !u.manages(ms[0].orgID)) {
		fail(w, 404, "no such machine")
		return
	}
	device, err1 := s.metrics.machineSeries(ms[0].ID, "", window(r))
	apps, err2 := s.metrics.machineSeries(ms[0].ID, "*", window(r))
	if err := errors.Join(err1, err2); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"device": device, "apps": apps})
}

// --- failovers

type failoverView struct {
	App         string  `json:"app"`
	FromMachine string  `json:"from_machine"`
	ToMachine   string  `json:"to_machine,omitempty"`
	How         string  `json:"how,omitempty"` // standby promoted, new copy
	Reason      string  `json:"reason"`
	DownAt      int64   `json:"down_at"`
	DetectedAt  int64   `json:"detected_at"`
	ServingAt   int64   `json:"serving_at,omitempty"` // 0 while not yet serving again
	Seconds     float64 `json:"seconds,omitempty"`    // down to serving again
	// AppState is the app's state now: a failover of an app that failed or
	// was deleted since will never be back, and the dashboard says so.
	AppState string `json:"app_state"`
}

// comingBack: a failover still open is waiting for room only while its app
// may still run (not failed, deleted or past its lease).
const comingBack = ` AND f.serving_at = 0 AND w.state IN ('active','building')`

func (s *Server) failoversOf(where string, args ...any) []failoverView {
	rows, err := s.db.Query(`SELECT w.name, COALESCE(fm.name, f.from_machine), COALESCE(tm.name, f.to_machine), f.how, f.reason,
  f.down_at, f.detected_at, f.serving_at, w.state
FROM failovers f JOIN workloads w ON w.id = f.workload_id
LEFT JOIN machines fm ON fm.id = f.from_machine LEFT JOIN machines tm ON tm.id = f.to_machine
WHERE TRUE`+where+` ORDER BY f.detected_at DESC LIMIT 100`, args...)
	out := []failoverView{}
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var f failoverView
		rows.Scan(&f.App, &f.FromMachine, &f.ToMachine, &f.How, &f.Reason, &f.DownAt, &f.DetectedAt, &f.ServingAt, &f.AppState)
		if i := strings.IndexByte(f.App, '~'); i > 0 { // a deleted app's name was freed
			f.App = f.App[:i]
		}
		if f.ServingAt > 0 {
			f.Seconds = float64(f.ServingAt-f.DownAt) / 1000
		}
		out = append(out, f)
	}
	return out
}

// handleFailovers: an admin's scope, or a consumer's own apps.
func (s *Server) handleFailovers(w http.ResponseWriter, r *http.Request, u account) {
	if u.IsAdmin || u.runsOrg() {
		cond, args := s.scopeOf(r, u).cond("w.org_id")
		writeJSON(w, 200, s.failoversOf(` AND `+cond, args...))
		return
	}
	writeJSON(w, 200, s.failoversOf(` AND w.created_by = ?`, u.ID))
}

// --- admins

type cloudSummary struct {
	Cloud       string         `json:"cloud"` // "community" or an organization's name
	OrgID       string         `json:"org_id,omitempty"`
	Capacity    map[string]int `json:"capacity"` // promises by status
	Mem         map[string]int `json:"mem_mb"`   // memory shared, by status
	MemFree     int            `json:"mem_free_mb"`
	Machines    int            `json:"machines"`
	Deployments map[string]int `json:"deployments"` // by status
	Members     int            `json:"members"`
}

// handleOverview sums up each cloud in the scope: capacity by status (the
// lifecycle the admin watches), memory, machines and apps.
func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request, u account) {
	sc := s.scopeOf(r, u)
	caps, err := s.capacities(sc, "")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	clouds := map[string]*cloudSummary{}
	get := func(org, name string) *cloudSummary {
		c := clouds[org]
		if c == nil {
			if name == "" {
				name = "community"
			}
			c = &cloudSummary{Cloud: name, OrgID: org, Capacity: map[string]int{}, Mem: map[string]int{}, Deployments: map[string]int{}}
			for _, st := range []string{capPromised, capProvisioned, capUsable, capUsed, capOffline} {
				c.Capacity[st], c.Mem[st] = 0, 0
			}
			clouds[org] = c
		}
		return c
	}
	if sc.All || sc.Org == "" {
		get("", "community")
	}
	orgRows, _ := s.db.Query(`SELECT id, name FROM orgs`)
	orgNames := map[string]string{}
	for orgRows != nil && orgRows.Next() {
		var id, name string
		orgRows.Scan(&id, &name)
		orgNames[id] = name
		if sc.All || sc.Org == id {
			get(id, name)
		}
	}
	if orgRows != nil {
		orgRows.Close()
	}
	for _, c := range caps {
		if c.Role == machineBuilder {
			continue // builds images, shares nothing apps could use
		}
		cs := get(c.OrgID, orgNames[c.OrgID])
		cs.Capacity[c.Status]++
		cs.Mem[c.Status] += c.AllocMem
		cs.MemFree += c.FreeMem
		if c.MachineID != "" && c.Status != capOffline {
			cs.Machines++
		}
	}
	deps, _ := s.listDeployments(``)
	for _, d := range deps {
		if cs := clouds[d.OrgID]; cs != nil {
			cs.Deployments[d.Status]++
		}
	}
	for org, cs := range clouds {
		cond, args := scope{Org: org}.cond("org_id")
		s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE `+cond, args...).Scan(&cs.Members)
	}
	out := []cloudSummary{}
	if c := clouds[""]; c != nil {
		out = append(out, *c)
	}
	for org, c := range clouds {
		if org != "" {
			out = append(out, *c)
		}
	}
	// The apps waiting for room after a failover, each once, and only those that
	// can still come back: counting every failover of deleted and failed apps
	// made the warning say 49 when 4 apps existed (decision 0031).
	cond, args := sc.cond("w.org_id")
	var waiting int
	s.db.QueryRow(`SELECT COUNT(DISTINCT f.workload_id) FROM failovers f JOIN workloads w ON w.id = f.workload_id WHERE TRUE`+comingBack+` AND `+cond, args...).Scan(&waiting)
	writeJSON(w, 200, map[string]any{"clouds": out, "capacity": caps, "failovers": waiting})
}

// handleTrends graphs the platform over time (VictoriaMetrics): memory shared
// by status, apps by state, and failover times, for the scope's cloud.
func (s *Server) handleTrends(w http.ResponseWriter, r *http.Request, u account) {
	sc := s.scopeOf(r, u)
	sel := ""
	if !sc.All {
		sel = `org="` + orgLabel(sc.Org) + `"`
	}
	win := window(r)
	mem, err1 := s.metrics.trend(`sum by (status) (cc_capacity_mem_mb{`+sel+`})`, "status", win)
	deps, err2 := s.metrics.trend(`sum by (state) (cc_deployments{`+sel+`})`, "state", win)
	if err := errors.Join(err1, err2); err != nil {
		fail(w, 502, err.Error())
		return
	}
	out := map[string]any{"mem_mb": mem, "deployments": deps}
	if sc.All { // failover times are labelled by app only
		fo, err := s.metrics.trend(`max by (app) (cc_failover_seconds)`, "app", win)
		if err != nil {
			fail(w, 502, err.Error())
			return
		}
		out["failover_seconds"] = fo
	}
	writeJSON(w, 200, out)
}

// handleAdminRemoveMachine takes a machine out of the pool: the platform admin
// any machine, an organization's admin its servers.
func (s *Server) handleAdminRemoveMachine(w http.ResponseWriter, r *http.Request, u account) {
	ms, err := s.machines(` AND m.id = ?`, r.PathValue("id"))
	if err != nil || len(ms) == 0 || !u.manages(ms[0].orgID) {
		fail(w, 404, "no such machine")
		return
	}
	id, err := s.removeMachine(ms[0].ID)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	log.Printf("web: admin %s removed machine %s", u.Email, id)
	writeJSON(w, 200, map[string]string{"removed": id})
}
