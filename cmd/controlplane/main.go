package main

import (
	"flag"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"fyp/internal/cp"
	"fyp/internal/proto"
)

// envOr lets a setting come from the environment (FYP_...), so scripts/up.sh can
// pass portal settings through without new arguments.
func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	var c cp.Config
	exe, _ := os.Executable()
	piko, _ := exec.LookPath("piko")
	flag.StringVar(&c.Mode, "mode", proto.ModeMeshly, "meshly (laptops, live spare capacity) or atrium (servers, units)")
	flag.StringVar(&c.Addr, "addr", ":8080", "listen address")
	flag.StringVar(&c.DBPath, "db", "controlplane.db", "SQLite database file")
	flag.StringVar(&c.AdminToken, "admin-token", "dev-admin-token", "admin token (keys, units, everything)")
	flag.StringVar(&c.MemberToken, "member-token", "", "member token: run workloads and see the pool (empty = admins only)")
	flag.StringVar(&c.PikoSecret, "piko-secret", "", "HMAC secret shared with the Piko server (required)")
	flag.DurationVar(&c.Hold, "hold", 25*time.Second, "longest a sync request is held open")
	flag.DurationVar(&c.OfflineAfter, "offline-after", 60*time.Second, "no sync for this long marks a machine offline")
	flag.DurationVar(&c.LostAfter, "lost-after", 5*time.Minute, "silence this long marks a machine's instances lost")
	flag.DurationVar(&c.TokenTTL, "token-ttl", 24*time.Hour, "lifetime of Piko tokens (renewed on every sync)")
	// Portal (Atrium): organizations, invitations, deploy from the browser.
	flag.StringVar(&c.PublicURL, "public-url", envOr("FYP_PUBLIC_URL", "http://localhost:8080"), "address people and servers use to reach this control plane (env FYP_PUBLIC_URL)")
	flag.StringVar(&c.PikoUpstreamURL, "piko-upstream-url", envOr("FYP_PIKO_UPSTREAM_URL", "http://localhost:8001"), "address servers use to reach Piko's upstream port (env FYP_PIKO_UPSTREAM_URL)")
	flag.StringVar(&c.AppURL, "app-url", envOr("FYP_APP_URL", "http://{name}.localhost:8000/"), "public address of a service; {name} becomes its name (env FYP_APP_URL)")
	flag.StringVar(&c.SMTPAddr, "smtp-addr", envOr("FYP_SMTP_ADDR", ""), "SMTP host:port for invitation emails; empty = the portal shows invite links (env FYP_SMTP_ADDR)")
	flag.StringVar(&c.SMTPUser, "smtp-user", envOr("FYP_SMTP_USER", ""), "SMTP user name (env FYP_SMTP_USER)")
	flag.StringVar(&c.SMTPFrom, "smtp-from", envOr("FYP_SMTP_FROM", ""), "From address of invitation emails (env FYP_SMTP_FROM)")
	flag.StringVar(&c.AgentBin, "agent-bin", filepath.Join(filepath.Dir(exe), "agent"), "agent binary that servers download")
	flag.StringVar(&c.PikoBin, "piko-bin", piko, "piko binary that servers download")
	c.SMTPPass = os.Getenv("FYP_SMTP_PASS") // from the environment only, so it never shows in a process list
	flag.Parse()
	if c.PikoSecret == "" {
		log.Fatal("-piko-secret is required")
	}
	if c.Mode != proto.ModeMeshly && c.Mode != proto.ModeAtrium {
		log.Fatal("-mode must be meshly or atrium")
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
