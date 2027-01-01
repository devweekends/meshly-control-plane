// Command gateway is Meshly's gateway (decision 0044): a WireGuard hub on a
// server Meshly rents, which gives VPSs their private network, a fixed
// outgoing address and public addresses of their own. install-gateway.sh
// (served by the control plane) installs it as a systemd service.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"

	"github.com/devweekends/meshly-control-plane/pkg/gateway"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func main() {
	var cfg gateway.Config
	flag.StringVar(&cfg.Server, "server", os.Getenv("SERVER"), "the control plane, e.g. https://meshlycloud.com (env SERVER)")
	tokenFile := flag.String("token-file", "", "a file holding this gateway's token (otherwise env TOKEN)")
	flag.StringVar(&cfg.StateDir, "state", "/var/lib/meshly-gateway", "where its WireGuard key is kept")
	flag.StringVar(&cfg.WGDir, "wg-dir", "/etc/wireguard/meshly", "where it writes the file wg reads (Ubuntu's AppArmor lets wg read only under /etc/wireguard)")
	flag.StringVar(&cfg.Iface, "iface", "mgw0", "its WireGuard interface")
	flag.StringVar(&cfg.WAN, "wan", "", "its internet-facing interface (empty: the default route's)")
	flag.IntVar(&cfg.Port, "port", proto.GatewayPort, "the UDP port WireGuard listens on")
	flag.StringVar(&cfg.Proxy, "proxy", "", "where it takes sandboxes' connections, TCP (empty: every address, port 443; off: none; decision 0064)")
	dayGB, _ := strconv.Atoi(os.Getenv("OWNER_GB_DAY"))
	flag.IntVar(&cfg.DayGB, "owner-gb-day", dayGB, "what one person's sandboxes may carry through its proxy each day, in GB (env OWNER_GB_DAY; 0 = 50; -1 = no limit; decision 0081)")
	version := flag.Bool("version", false, "say which build this is and stop")
	flag.Parse()
	if *version {
		rev := "unknown"
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" {
					rev = s.Value
				}
			}
		}
		log.Printf("meshly gateway, build %s", rev)
		return
	}
	cfg.Token = os.Getenv("TOKEN")
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			log.Fatal(err)
		}
		cfg.Token = strings.TrimSpace(string(b))
	}
	g, err := gateway.New(cfg)
	if err != nil {
		log.Fatalf("gateway: %v", err)
	}
	log.Printf("gateway: asking %s; its WireGuard key is %s, on UDP port %d", cfg.Server, g.PublicKey(), cfg.Port)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	g.Run(ctx)
	log.Printf("gateway: stopping; VPSs keep their tunnels until it is back")
}
