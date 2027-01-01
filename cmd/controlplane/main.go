package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/devweekends/meshly-control-plane/internal/cp"
)

// envOr lets a setting come from the environment, so systemd units and scripts
// can pass it (and keep secrets out of the process list).
func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "polar-setup" {
		if err := cp.PolarSetup(context.Background(), os.Args[2:], os.Stdin, os.Stdout); err != nil {
			log.Fatal("polar-setup: ", err)
		}
		return
	}
	var c cp.Config
	flag.StringVar(&c.Addr, "addr", ":8080", "listen address")
	flag.StringVar(&c.DatabaseURL, "database-url", envOr("DATABASE_URL", "postgres://cc:cc@127.0.0.1:5433/cc"), "PostgreSQL URL (env DATABASE_URL)")
	flag.StringVar(&c.VMURL, "vm-url", envOr("VM_URL", ""), "VictoriaMetrics URL, e.g. http://127.0.0.1:8428 (env VM_URL; empty = SQLite metrics)")
	flag.StringVar(&c.VLURL, "vl-url", envOr("VL_URL", ""), "VictoriaLogs URL for the log history, e.g. http://127.0.0.1:9428 (env VL_URL; empty = each copy's latest lines only)")
	flag.StringVar(&c.RegistryURL, "registry-url", envOr("REGISTRY_URL", ""), "the image registry builds push to, on this server only, e.g. http://127.0.0.1:5000 (env REGISTRY_URL; empty = no builds)")
	flag.StringVar(&c.RegistryHost, "registry-host", envOr("REGISTRY_HOST", ""), "the registry's public name in image references, e.g. registry.meshlycloud.com (env REGISTRY_HOST)")
	flag.StringVar(&c.GitHubToken, "github-token", envOr("GITHUB_TOKEN", ""), "a GitHub token with no access to private repositories: 5,000 API requests an hour instead of 60 shared by everyone (env GITHUB_TOKEN)")
	flag.StringVar(&c.GitHubClientID, "github-client-id", envOr("GITHUB_CLIENT_ID", ""), "the GitHub App's client ID (env GITHUB_CLIENT_ID); with the next three, people can connect GitHub")
	flag.StringVar(&c.GitHubClientSecret, "github-client-secret", envOr("GITHUB_CLIENT_SECRET", ""), "the GitHub App's client secret (env GITHUB_CLIENT_SECRET)")
	flag.StringVar(&c.GitHubAppKey, "github-app-key", envOr("GITHUB_APP_KEY", ""), "the GitHub App's private key (.pem) in base64 (env GITHUB_APP_KEY)")
	flag.StringVar(&c.GitHubWebhookSecret, "github-webhook-secret", envOr("GITHUB_WEBHOOK_SECRET", ""), "the GitHub App's webhook secret (env GITHUB_WEBHOOK_SECRET)")
	flag.StringVar(&c.GoogleClientID, "google-client-id", envOr("GOOGLE_CLIENT_ID", ""), "the Google OAuth client's ID (env GOOGLE_CLIENT_ID); with the secret, people can sign in with Google")
	flag.StringVar(&c.GoogleClientSecret, "google-client-secret", envOr("GOOGLE_CLIENT_SECRET", ""), "the Google OAuth client's secret (env GOOGLE_CLIENT_SECRET)")
	flag.StringVar(&c.ResendKey, "resend-key", envOr("RESEND_API_KEY", ""), "Resend's API key, for the emails this server sends, such as password resets (env RESEND_API_KEY; empty = no email, and no password resets)")
	flag.StringVar(&c.MailFrom, "mail-from", envOr("MAIL_FROM", ""), `who emails come from, at a domain Resend has verified (env MAIL_FROM; default "Meshly <no-reply@meshlycloud.com>")`)
	flag.StringVar(&c.MailReplyTo, "mail-reply-to", envOr("MAIL_REPLY_TO", ""), "where replies to emails go, such as support@meshlycloud.com (env MAIL_REPLY_TO; empty = the sender)")
	flag.StringVar(&c.LabsAlertSlack, "labs-alert-slack", envOr("LABS_ALERT_SLACK_WEBHOOK", ""), "a Slack incoming webhook for the alert when no lab machine is online (env LABS_ALERT_SLACK_WEBHOOK; empty = email to platform admins only)")
	flag.BoolVar(&c.MailLog, "mail-log", os.Getenv("MAIL_LOG") != "", "write emails to the log instead of sending them, for development only: reset links in a log let its readers in (env MAIL_LOG)")
	flag.StringVar(&c.MetricsPath, "metrics-db", "metrics.db", "SQLite file for metrics when -vm-url is empty")
	flag.StringVar(&c.PikoAdmin, "piko-admin", envOr("PIKO_ADMIN", ""), "Piko's admin address for tunnel status, e.g. http://127.0.0.1:8002 (env PIKO_ADMIN)")
	flag.StringVar(&c.PublicURL, "public-url", envOr("PUBLIC_URL", ""), "this control plane's public address, shown in join commands (env PUBLIC_URL)")
	flag.StringVar(&c.DashboardURL, "dashboard-url", envOr("DASHBOARD_URL", ""), "where people open the dashboard when it is served elsewhere, such as Vercel; default PUBLIC_URL (env DASHBOARD_URL)")
	flag.StringVar(&c.TunnelURL, "tunnel-url", envOr("TUNNEL_URL", ""), "Piko's public upstream address agents connect to (env TUNNEL_URL)")
	flag.StringVar(&c.AdminToken, "admin-token", envOr("ADMIN_TOKEN", ""), "admin token for the fyp CLI (env ADMIN_TOKEN)")
	flag.StringVar(&c.MemberToken, "member-token", envOr("MEMBER_TOKEN", ""), "optional CLI token that may run workloads and see the pool (env MEMBER_TOKEN)")
	flag.StringVar(&c.PikoSecret, "piko-secret", envOr("PIKO_SECRET", ""), "HMAC secret shared with the Piko server (env PIKO_SECRET, required)")
	flag.DurationVar(&c.Hold, "hold", 10*time.Second, "longest a sync request is held open")
	flag.DurationVar(&c.OfflineAfter, "offline-after", 30*time.Second, "no sync for this long marks a machine offline")
	flag.DurationVar(&c.LostAfter, "lost-after", 2*time.Minute, "silence this long marks a machine's instances lost")
	flag.DurationVar(&c.FastDownAfter, "fast-down-after", 15*time.Second, "silence this long with its Piko tunnels gone marks a machine down at once")
	flag.DurationVar(&c.TokenTTL, "token-ttl", 10*time.Minute, "lifetime of Piko tokens (renewed on every sync)")
	flag.DurationVar(&c.MeterEvery, "meter-every", time.Minute, "how often leases are billed")
	flag.DurationVar(&c.Billing.Grace, "billing-grace", envDuration("BILLING_GRACE", time.Hour), "how long a person may stay at zero credits before their apps pause and VPSs power off; sandboxes end at once (env BILLING_GRACE)")
	flag.StringVar(&c.Billing.Packs, "billing-packs", envOr("BILLING_PACKS", ""), `what people can buy, a price and the credits it buys, e.g. "USD 5=5000,USD 10=10000" (env BILLING_PACKS; empty = nobody can buy credits)`)
	flag.StringVar(&c.Billing.Bank, "billing-bank", envOr("BILLING_BANK", ""), `the account people pay into by bank transfer, as they should see it, lines between |, e.g. "Meezan Bank|Title: Meshly|IBAN: PK00 MEZN 0000 0000 0000 0000|Raast ID: 0300 0000000" (env BILLING_BANK; empty = no bank transfers)`)
	flag.StringVar(&c.Billing.Polar.Token, "polar-token", envOr("POLAR_ACCESS_TOKEN", ""), "a Polar organization access token: people can then buy the packs by card (env POLAR_ACCESS_TOKEN; empty = no cards). \"controlplane polar-setup\" fills this and the next three in")
	flag.StringVar(&c.Billing.Polar.WebhookSecret, "polar-webhook-secret", envOr("POLAR_WEBHOOK_SECRET", ""), "what Polar signs its webhooks with (env POLAR_WEBHOOK_SECRET)")
	flag.StringVar(&c.Billing.Polar.Products, "polar-products", envOr("POLAR_PRODUCTS", ""), `each pack's product on Polar, e.g. "usd-5=<id>,usd-10=<id>" (env POLAR_PRODUCTS)`)
	flag.StringVar(&c.Billing.Polar.API, "polar-api", envOr("POLAR_API", ""), "Polar's address (env POLAR_API; empty = "+cp.PolarAPI+"). "+cp.PolarSandboxAPI+" takes test cards, which would give real credits: for development only")
	flag.StringVar(&c.Billing.Seller, "billing-seller", envOr("BILLING_SELLER", ""), "who sells credits, as receipts say it (env BILLING_SELLER; empty = Meshly)")
	flag.Float64Var(&c.Billing.DiskRate, "billing-disk-rate", envCredits("BILLING_DISK_RATE", 0.088), "credits an hour for each GB of a VPS's disk, while it is kept, on or off (env BILLING_DISK_RATE; 0 = free)")
	flag.Float64Var(&c.Billing.SnapshotRate, "billing-snapshot-rate", envCredits("BILLING_SNAPSHOT_RATE", 0.055), "credits an hour for each GB a VPS snapshot holds (env BILLING_SNAPSHOT_RATE; 0 = free)")
	flag.Float64Var(&c.Billing.IPRate, "billing-ip-rate", envCredits("BILLING_IP_RATE", 4), "credits an hour for a public address given to a VPS; set it to cover what an address costs you (env BILLING_IP_RATE; 0 = free)")
	flag.StringVar(&c.AppURL, "app-url", envOr("APP_URL", "http://{name}.localhost:8000/"), "public address of an app; {name} becomes its name (env APP_URL)")
	flag.StringVar(&c.DownloadDir, "download-dir", "", "folder with Meshly.zip, meshly-linux-amd64 and agent-linux-amd64 (empty = none)")
	flag.StringVar(&c.SecretsKey, "secrets-key", envOr("SECRETS_KEY", ""), "32 random bytes in base64 that encrypt apps' secrets, e.g. openssl rand -base64 32 (env SECRETS_KEY; empty = apps cannot have secrets)")
	flag.Float64Var(&c.EgressRate, "egress-rate", 10, "API calls a second each copy of a community app may make through /egress")
	flag.BoolVar(&c.PrivateRegistries, "private-registries", os.Getenv("PRIVATE_REGISTRIES") != "",
		"let image checks reach registries on loopback and private addresses, plain HTTP too: development only (env PRIVATE_REGISTRIES)")
	// Custom domains: people point their own names at -domains-target, prove
	// them with a TXT record, and the listeners below serve them over HTTPS.
	flag.StringVar(&c.ClientIPHeader, "client-ip-header", envOr("CLIENT_IP_HEADER", ""), "the header the proxy in front sets to a visitor's address, replacing any the visitor sent, e.g. X-Real-IP (env CLIENT_IP_HEADER; empty = VPS links can't be limited to some addresses, decision 0042)")
	flag.IntVar(&c.SignupsPerHour, "signups-per-hour", envInt("SIGNUPS_PER_HOUR", 5), "how many accounts one network may make in an hour; raise it for a campus or office signing up together (env SIGNUPS_PER_HOUR; 0 = any number; needs -client-ip-header behind a proxy)")
	// The web app's analytics and bot check (site.go): all off when empty.
	flag.StringVar(&c.GoogleAnalytics, "google-analytics", envOr("GOOGLE_ANALYTICS", ""), "a Google Analytics 4 measurement ID (G-…) the web app reports visits to (env GOOGLE_ANALYTICS; empty = none)")
	flag.StringVar(&c.PostHogKey, "posthog-key", envOr("POSTHOG_KEY", ""), "a PostHog project key: the web app sends PostHog visits, clicks and session replays, with signed-in pages' text masked (env POSTHOG_KEY; empty = none)")
	flag.StringVar(&c.PostHogHost, "posthog-host", envOr("POSTHOG_HOST", ""), "where PostHog events go, e.g. https://eu.i.posthog.com (env POSTHOG_HOST; empty = https://us.i.posthog.com)")
	flag.StringVar(&c.TurnstileSiteKey, "turnstile-site-key", envOr("TURNSTILE_SITE_KEY", ""), "a Cloudflare Turnstile widget's site key, for the bot check on sign-up, password resets and the use case form (env TURNSTILE_SITE_KEY; empty = no bot check)")
	flag.StringVar(&c.TurnstileSecret, "turnstile-secret", envOr("TURNSTILE_SECRET", ""), "that widget's secret key, which checks its tokens (env TURNSTILE_SECRET; a secret: set it in the env file, not on the command line)")
	flag.StringVar(&c.VPSLinkURL, "vps-link-url", envOr("VPS_LINK_URL", ""), "a shared VPS port's link, with {port} and {name} in its host, e.g. https://{port}-{name}.meshlycloud.com/ (env VPS_LINK_URL; empty = no links, decision 0036)")
	flag.StringVar(&c.VPSEgress, "vps-egress", envOr("VPS_EGRESS", "optin"), "whose VPSs send all their internet traffic through a gateway once one is set up: optin (their owners choose), community (every community-cloud VPS too) or all (env VPS_EGRESS, decision 0044)")
	flag.IntVar(&c.VPSPublicIPs, "vps-public-ips", envInt("VPS_PUBLIC_IPS", 0), "how many public addresses of their own one person's VPSs may hold at once (env VPS_PUBLIC_IPS; 0 = give out none: VPSs are reached through links, the SSH door and forwarded ports, decision 0071)")
	flag.StringVar(&c.SSHDoor, "ssh-door", envOr("SSH_DOOR", ""), "where the SSH door listens, e.g. :2222: ssh -J reaches any VPS through it with no address of its own (env SSH_DOOR; empty = no door, decision 0071)")
	flag.BoolVar(&c.VPSForwards, "vps-forwards", envOr("VPS_FORWARDS", "") == "on", "let people open VPS ports at ports of the gateway's shared address (env VPS_FORWARDS=on; needs the gateway's firewall to let TCP and UDP 20000-32767 in, decision 0071)")
	flag.StringVar(&c.SSHDoorHost, "ssh-door-host", envOr("SSH_DOOR_HOST", ""), "what people type to reach the SSH door, e.g. ssh.meshlycloud.com:2222, a name not behind Cloudflare's proxy (env SSH_DOOR_HOST; empty = -public-url's host and -ssh-door's port)")
	flag.StringVar(&c.DomainsTarget, "domains-target", envOr("DOMAINS_TARGET", ""), "the name people point a custom domain's CNAME at, e.g. custom.meshlycloud.com (env DOMAINS_TARGET; empty = custom domains off)")
	flag.StringVar(&c.DomainsHTTPS, "domains-https", envOr("DOMAINS_HTTPS", ""), "the HTTPS listener for custom domains, e.g. :443 (env DOMAINS_HTTPS; empty = none)")
	flag.StringVar(&c.DomainsHTTP, "domains-http", envOr("DOMAINS_HTTP", ""), "a plain HTTP listener for custom domains, e.g. :80: answers Let's Encrypt's HTTP-01 challenges and redirects the rest to HTTPS (env DOMAINS_HTTP; empty = none)")
	flag.StringVar(&c.PikoProxy, "piko-proxy", envOr("PIKO_PROXY", ""), "Piko's proxy address, where custom-domain requests go, e.g. http://127.0.0.1:8000 (env PIKO_PROXY; required with -domains-https)")
	flag.StringVar(&c.ACMEDirectory, "acme-directory", envOr("ACME_DIRECTORY", "https://acme-v02.api.letsencrypt.org/directory"), "where custom-domain certificates come from; Let's Encrypt's staging is https://acme-staging-v02.api.letsencrypt.org/directory (env ACME_DIRECTORY)")
	flag.StringVar(&c.ACMEEmail, "acme-email", envOr("ACME_EMAIL", ""), "optional contact address for the ACME account (env ACME_EMAIL)")
	flag.StringVar(&c.DomainsResolver, "domains-resolver", envOr("DOMAINS_RESOLVER", ""), "a DNS server, host:port, for the custom-domain checks (env DOMAINS_RESOLVER; empty = the system's)")
	flag.DurationVar(&c.Drain, "drain", 10*time.Second, "when the control plane stops (SIGTERM, Ctrl-C), how long requests in flight may take to finish")
	// VPS copies (decision 0021): where they are kept. The keys come from the
	// environment only, never the command line.
	flag.StringVar(&c.Copies.URL, "vps-copies", envOr("VPS_COPIES", ""), "where VPS copies are kept: an absolute folder, or s3://bucket/prefix (env VPS_COPIES; empty = no copies, a VPS can't outlive its machine)")
	flag.StringVar(&c.Copies.Endpoint, "vps-copies-endpoint", envOr("VPS_COPIES_ENDPOINT", ""), "S3 only: the endpoint, e.g. https://s3.ap-southeast-2.amazonaws.com or R2's (env VPS_COPIES_ENDPOINT; empty = AWS's for the region)")
	flag.StringVar(&c.Copies.Region, "vps-copies-region", envOr("VPS_COPIES_REGION", "us-east-1"), "S3 only: the region; R2 takes auto (env VPS_COPIES_REGION)")
	flag.BoolVar(&c.Copies.PathStyle, "vps-copies-path-style", os.Getenv("VPS_COPIES_PATH_STYLE") != "", "S3 only: https://endpoint/bucket/key addresses (env VPS_COPIES_PATH_STYLE)")
	c.Copies.AccessKey, c.Copies.SecretKey = os.Getenv("VPS_COPIES_ACCESS_KEY"), os.Getenv("VPS_COPIES_SECRET_KEY")
	flag.DurationVar(&c.CopyEvery, "vps-copy-every", time.Minute, "how often a machine sends what changed on its VPSs' disks")
	flag.Parse()
	if c.PikoSecret == "" {
		log.Fatal("-piko-secret is required")
	}
	// A healthy agent's request can be held for up to -hold, so its last-seen time
	// can be that old. Offline must allow at least two rounds, or idle machines flap.
	if c.OfflineAfter < 2*c.Hold || c.FastDownAfter <= c.Hold {
		log.Fatalf("-offline-after (%s) must be at least twice -hold (%s), and -fast-down-after more than -hold", c.OfflineAfter, c.Hold)
	}
	s, err := cp.New(c)
	if err != nil {
		log.Fatal(err)
	}
	// SIGTERM (systemd stopping or restarting the service) or Ctrl-C stops the
	// control plane gracefully; a second one stops it at once.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() { <-ctx.Done(); stop() }()
	err = s.Run(ctx)
	s.Close()
	if err != nil {
		log.Fatal(err)
	}
}

// envDuration is the duration in the environment variable name, such as 30m,
// or def when it is unset or not a duration.
func envDuration(name string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(name)); err == nil && d > 0 {
		return d
	}
	return def
}

// envInt is the whole number in the environment variable name, or def when
// it is unset or not a number.
func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n >= 0 {
		return n
	}
	return def
}

// envCredits is the number of credits in the environment variable name, such
// as 0.5, or def when it is unset or not a number; 0 is a number (free).
func envCredits(name string, def float64) float64 {
	if f, err := strconv.ParseFloat(os.Getenv(name), 64); err == nil && f >= 0 {
		return f
	}
	return def
}
