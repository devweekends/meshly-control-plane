package main

import (
	"flag"
	"log"
	"os"
	"time"

	"fyp/internal/cp"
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
	flag.StringVar(&c.MetricsPath, "metrics-db", "metrics.db", "SQLite file for metrics when -vm-url is empty")
	flag.StringVar(&c.PikoAdmin, "piko-admin", envOr("PIKO_ADMIN", ""), "Piko's admin address for tunnel status, e.g. http://127.0.0.1:8002 (env PIKO_ADMIN)")
	flag.StringVar(&c.PublicURL, "public-url", envOr("PUBLIC_URL", ""), "this control plane's public address, shown in join commands (env PUBLIC_URL)")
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
	flag.StringVar(&c.AppURL, "app-url", envOr("APP_URL", "http://{name}.localhost:8000/"), "public address of an app; {name} becomes its name (env APP_URL)")
	flag.StringVar(&c.DownloadDir, "download-dir", "", "folder with Meshly.zip, ccloud-linux-amd64 and agent-linux-amd64 (empty = none)")
	flag.StringVar(&c.SecretsKey, "secrets-key", envOr("SECRETS_KEY", ""), "32 random bytes in base64 that encrypt apps' secrets, e.g. openssl rand -base64 32 (env SECRETS_KEY; empty = apps cannot have secrets)")
	flag.Float64Var(&c.EgressRate, "egress-rate", 10, "API calls a second each copy of a community app may make through /egress")
	flag.BoolVar(&c.PrivateRegistries, "private-registries", os.Getenv("PRIVATE_REGISTRIES") != "",
		"let image checks reach registries on loopback and private addresses, plain HTTP too: development only (env PRIVATE_REGISTRIES)")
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
	log.Fatal(s.Run())
}
