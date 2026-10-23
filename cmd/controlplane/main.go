package main

import (
	"flag"
	"log"
	"os"
	"time"

	"fyp/internal/cp"
)

// envOr lets a setting come from the environment (FYP_...), so scripts can pass
// it without new arguments.
func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	var c cp.Config
	flag.StringVar(&c.Addr, "addr", ":8080", "listen address")
	flag.StringVar(&c.DBPath, "db", "controlplane.db", "SQLite database file")
	flag.StringVar(&c.MetricsPath, "metrics-db", "", "SQLite file for metrics readings (default: next to -db)")
	flag.StringVar(&c.AdminToken, "admin-token", "dev-admin-token", "admin token for the fyp CLI")
	flag.StringVar(&c.MemberToken, "member-token", "", "optional CLI token that may run workloads and see the pool")
	flag.StringVar(&c.PikoSecret, "piko-secret", "", "HMAC secret shared with the Piko server (required)")
	flag.DurationVar(&c.Hold, "hold", 10*time.Second, "longest a sync request is held open")
	flag.DurationVar(&c.OfflineAfter, "offline-after", 30*time.Second, "no sync for this long marks a machine offline")
	flag.DurationVar(&c.LostAfter, "lost-after", 2*time.Minute, "silence this long marks a machine's instances lost")
	flag.DurationVar(&c.TokenTTL, "token-ttl", 24*time.Hour, "lifetime of Piko tokens (renewed on every sync)")
	flag.StringVar(&c.AppURL, "app-url", envOr("FYP_APP_URL", "http://{name}.localhost:8000/"), "public address of an app; {name} becomes its name (env FYP_APP_URL)")
	flag.StringVar(&c.DownloadDir, "download-dir", "", "folder with Meshly.zip, the provider app the web app offers (empty = none)")
	flag.String("mode", "meshly", "ignored: Meshly is the only mode (kept so old scripts still start)")
	flag.Parse()
	if c.PikoSecret == "" {
		log.Fatal("-piko-secret is required")
	}
	// A healthy agent's request can be held for up to -hold, so its last-seen time
	// can be that old. Offline must allow at least two rounds, or idle machines flap.
	if c.OfflineAfter < 2*c.Hold {
		log.Fatalf("-offline-after (%s) must be at least twice -hold (%s)", c.OfflineAfter, c.Hold)
	}
	s, err := cp.New(c)
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(s.Run())
}
