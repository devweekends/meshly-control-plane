package main

import (
	"flag"
	"log"
	"time"

	"fyp/internal/cp"
	"fyp/internal/proto"
)

func main() {
	var c cp.Config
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
