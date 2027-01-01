package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/wgkey"
)

// reapplyEvery: what the gateway should do is applied again this often even
// when nothing changed, in case something on the server flushed it.
const reapplyEvery = 10 * time.Minute

// Config is how a gateway runs.
type Config struct {
	Server   string // the control plane, e.g. https://meshlycloud.com
	Token    string // from Admin → Gateways
	StateDir string // its WireGuard key, and the addresses it put on its interface
	// WGDir is where it writes the file wg syncconf reads; "" = StateDir.
	// Ubuntu's AppArmor lets wg read files only under /etc/wireguard, so
	// the gateway itself uses /etc/wireguard/meshly.
	WGDir string
	Iface string // its WireGuard interface; "" = mgw0
	WAN   string // its internet-facing interface; "" = the default route's
	Port  int    // the UDP port WireGuard listens on; 0 = proto.GatewayPort
	// Proxy is where it takes sandboxes' connections (decision 0064), TCP:
	// "" = every address, port proto.GatewayProxyPort; "off" = none.
	Proxy string
	// DayGB is what one person's sandboxes may carry through the proxy each
	// day (decision 0081): 0 = ProxyDayGB; below 0 = no limit.
	DayGB int
	// Run runs its commands (ip, wg, nft, sysctl); nil runs them here
	// (tests run them inside a network namespace).
	Run Runner
}

// Runner runs a command (with stdin, when not empty) and says what it printed.
type Runner func(stdin, name string, args ...string) (string, error)

func execRunner(stdin, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) > 3 {
			lines = lines[len(lines)-3:]
		}
		return string(out), fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.Join(lines, " / "))
	}
	return string(out), nil
}

// Gateway is one gateway server's loop: ask, apply, report.
type Gateway struct {
	cfg       Config
	run       Runner
	client    *http.Client
	priv, pub string // its WireGuard key
	applied   int64  // the version it last applied
	appliedAt time.Time
	appliedAs string // what it applied (stateKey), without the sandboxes
	lastErr   string

	proxy     *Proxy       // nil: it takes no sandboxes' connections
	proxyPort atomic.Int32 // where the proxy listens; 0 while it doesn't
}

// New loads the gateway's WireGuard key, making it on its first start: the
// private half never leaves this server.
func New(cfg Config) (*Gateway, error) {
	if cfg.Server == "" || cfg.Token == "" {
		return nil, errors.New("give the control plane's address and this gateway's token (Admin → Gateways)")
	}
	if cfg.Iface == "" {
		cfg.Iface = "mgw0"
	}
	if cfg.Port == 0 {
		cfg.Port = proto.GatewayPort
	}
	g := &Gateway{cfg: cfg, run: cfg.Run, client: &http.Client{Timeout: 2 * time.Minute}}
	if g.run == nil {
		g.run = execRunner
	}
	if err := g.loadKey(); err != nil {
		return nil, err
	}
	if cfg.Proxy != "off" {
		p, err := LoadProxy(cfg.StateDir)
		if err != nil {
			return nil, fmt.Errorf("the proxy for sandboxes: %w", err)
		}
		switch {
		case cfg.DayGB > 0:
			p.DayLimit = int64(cfg.DayGB) << 30
		case cfg.DayGB < 0:
			p.DayLimit = 0
		}
		g.proxy = p
	}
	return g, nil
}

// PublicKey is the gateway's WireGuard public key.
func (g *Gateway) PublicKey() string { return g.pub }

func (g *Gateway) loadKey() error {
	path := filepath.Join(g.cfg.StateDir, "private.key")
	b, err := os.ReadFile(path)
	if err == nil {
		priv := strings.TrimSpace(string(b))
		pub, err := wgkey.Public(priv)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		g.priv, g.pub = priv, pub
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	priv, pub, err := wgkey.New()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(g.cfg.StateDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", []byte(priv+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	g.priv, g.pub = priv, pub
	return nil
}

// Run asks the control plane what to do and does it, until ctx ends. What it
// did stays in place when it stops: VPSs keep their network while it
// restarts.
func (g *Gateway) Run(ctx context.Context) {
	if g.proxy != nil {
		go g.serveProxy(ctx)
	}
	wait := time.Second
	for ctx.Err() == nil {
		st, err := g.sync(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("gateway: asking the control plane: %v (again in %s)", err, wait)
			sleep(ctx, wait)
			wait = min(wait*2, 30*time.Second)
			continue
		}
		wait = time.Second
		if g.proxy != nil {
			g.proxy.SetState(st) // every answer: an ended sandbox drops off
		}
		if st.Version == g.applied && time.Since(g.appliedAt) < reapplyEvery && g.inPlace() {
			continue
		}
		// Only its sandboxes changed (one started): nothing to apply.
		if st.Version != g.applied && stateKey(st) == g.appliedAs && time.Since(g.appliedAt) < reapplyEvery && g.inPlace() {
			g.applied = st.Version
			continue
		}
		if err := g.Apply(st); err != nil {
			g.lastErr = err.Error()
			log.Printf("gateway: %v", err)
			sleep(ctx, 5*time.Second) // the control plane answers at once while this version isn't applied
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// wan is the internet-facing interface.
func (g *Gateway) wan() string {
	if g.cfg.WAN != "" {
		return g.cfg.WAN
	}
	out, err := g.run("", "ip", "-4", "route", "show", "default")
	if err != nil {
		return ""
	}
	return DefaultDevice(out)
}

// sync reports and asks, held by the control plane while nothing changes.
func (g *Gateway) sync(ctx context.Context) (proto.GatewayState, error) {
	var st proto.GatewayState
	req := proto.GatewaySyncRequest{HaveVersion: g.applied, PublicKey: g.pub, ListenPort: g.cfg.Port, Error: g.lastErr}
	if port := g.proxyPort.Load(); port > 0 {
		req.ProxyPort, req.ProxyPin = int(port), g.proxy.Pin()
	}
	if out, err := g.run("", "wg", "show", g.cfg.Iface, "dump"); err == nil {
		req.Peers = ParseDump(out)
	}
	if wan := g.wan(); wan != "" {
		if out, err := g.run("", "ip", "-4", "-o", "addr", "show", "dev", wan); err == nil {
			req.Addresses = Addresses(out)
		}
	}
	body, _ := json.Marshal(req)
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(g.cfg.Server, "/")+proto.GatewaySyncPath, bytes.NewReader(body))
	if err != nil {
		return st, err
	}
	hr.Header.Set("Authorization", "Bearer "+g.cfg.Token)
	hr.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(hr)
	if err != nil {
		return st, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return st, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&st)
	return st, err
}

// Apply does what st says: its firewall first (so nothing crosses unchecked),
// then forwarding, its WireGuard peers and the public addresses it holds.
func (g *Gateway) Apply(st proto.GatewayState) error {
	wan := g.wan()
	if wan == "" {
		return errors.New("which interface faces the internet? There is no default route (start it with -wan)")
	}
	if err := g.ensureIface(); err != nil {
		return err
	}
	peers, bad := ValidPeers(st.Peers, wgkey.Valid)
	st.Peers = peers
	if _, err := g.run(Rules(g.cfg.Iface, wan, st), "nft", "-f", "-"); err != nil {
		return fmt.Errorf("its firewall: %w", err)
	}
	if _, err := g.run("", "sysctl", "-q", "-w", "net.ipv4.ip_forward=1"); err != nil {
		return fmt.Errorf("turning on forwarding: %w", err)
	}
	dir := g.cfg.WGDir
	if dir == "" {
		dir = g.cfg.StateDir
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	conf := filepath.Join(dir, "wg.conf")
	if err := os.WriteFile(conf+".new", []byte(WGConfig(g.priv, g.cfg.Port, peers)), 0o600); err != nil {
		return err
	}
	if err := os.Rename(conf+".new", conf); err != nil {
		return err
	}
	if _, err := g.run("", "wg", "syncconf", g.cfg.Iface, conf); err != nil {
		return fmt.Errorf("its WireGuard peers: %w", err)
	}
	if err := g.syncAddresses(wan, st.Addresses); err != nil {
		return err
	}
	g.applied, g.appliedAt, g.appliedAs, g.lastErr = st.Version, time.Now(), stateKey(st), ""
	if len(bad) > 0 {
		g.lastErr = fmt.Sprintf("left out %d VPS(s) whose key or address isn't valid: %s", len(bad), strings.Join(bad, ", "))
		log.Printf("gateway: %s", g.lastErr)
	}
	egress, public, walled := 0, 0, 0
	for _, p := range peers {
		if p.Egress || p.PublicIP != "" {
			egress++
		}
		if p.PublicIP != "" {
			public++
			if p.Firewall != nil {
				walled++
			}
		}
	}
	log.Printf("gateway: version %d: %d VPS(s), %d of them reaching the internet through here, %d with a public address of their own (%d behind a firewall)",
		st.Version, len(peers), egress, public, walled)
	return nil
}

// inPlace says whether its interface is still there and up, and its firewall
// still there: something else on the server (a firewall service restarting,
// say) may have taken them away or down, and then it applies again at once,
// not minutes later.
func (g *Gateway) inPlace() bool {
	if out, err := g.run("", "ip", "link", "show", "dev", g.cfg.Iface); err != nil || !LinkUp(out) {
		return false
	}
	_, err := g.run("", "nft", "list", "chain", "inet", Table, "through")
	return err == nil
}

// ensureIface makes its WireGuard interface if it isn't there: 100.64.0.1 on
// the whole private range, its MTU the tunnels' (proto.NetMTU).
func (g *Gateway) ensureIface() error {
	if _, err := g.run("", "ip", "link", "show", "dev", g.cfg.Iface); err != nil {
		if _, err := g.run("", "ip", "link", "add", "dev", g.cfg.Iface, "type", "wireguard"); err != nil {
			return fmt.Errorf("making its WireGuard interface (is WireGuard in this kernel? Linux 5.6 and newer have it): %w", err)
		}
	}
	for _, c := range [][]string{
		{"address", "replace", proto.GatewayAddress + "/10", "dev", g.cfg.Iface},
		{"link", "set", "dev", g.cfg.Iface, "mtu", strconv.Itoa(proto.NetMTU), "up"},
	} {
		if _, err := g.run("", "ip", c...); err != nil {
			return err
		}
	}
	return nil
}

// syncAddresses puts the public addresses it holds for VPSs on its
// internet-facing interface, and takes away those it put there and holds no
// longer. One it didn't put there (its own) is never taken away.
func (g *Gateway) syncAddresses(wan string, want []string) error {
	path := filepath.Join(g.cfg.StateDir, "addresses")
	var added []string
	if b, err := os.ReadFile(path); err == nil {
		added = strings.Fields(string(b))
	}
	out, err := g.run("", "ip", "-4", "-o", "addr", "show", "dev", wan)
	if err != nil {
		return err
	}
	have := Addresses(out)
	var keep []string
	for _, a := range added {
		switch {
		case slicesContains(want, a):
			keep = append(keep, a)
		case slicesContains(have, a):
			if _, err := g.run("", "ip", "address", "del", a+"/32", "dev", wan); err != nil {
				log.Printf("gateway: taking %s off %s: %v", a, wan, err)
				keep = append(keep, a) // tried again next time
			}
		}
	}
	for _, a := range want {
		if slicesContains(have, a) {
			continue
		}
		if _, err := g.run("", "ip", "address", "add", a+"/32", "dev", wan); err != nil {
			return fmt.Errorf("putting %s on %s: %w", a, wan, err)
		}
		if !slicesContains(keep, a) {
			keep = append(keep, a)
		}
	}
	return os.WriteFile(path, []byte(strings.Join(keep, "\n")+"\n"), 0o600)
}

// stateKey is what Apply writes from st: all of it but its sandboxes, which
// only the proxy takes.
func stateKey(st proto.GatewayState) string {
	b, _ := json.Marshal(struct {
		Peers      []proto.GatewayPeer
		Addresses  []string
		Translated map[string]string
	}{st.Peers, st.Addresses, st.Translated})
	return string(b)
}

// serveProxy takes sandboxes' connections (proxy.go) until ctx ends; while
// its port can't be had, it says so and tries again each minute.
func (g *Gateway) serveProxy(ctx context.Context) {
	addr := g.cfg.Proxy
	if addr == "" {
		addr = ":" + strconv.Itoa(proto.GatewayProxyPort)
	}
	for ctx.Err() == nil {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			log.Printf("gateway: the proxy for sandboxes can't listen on %s: %v (again in a minute)", addr, err)
			sleep(ctx, time.Minute)
			continue
		}
		g.proxyPort.Store(int32(ln.Addr().(*net.TCPAddr).Port))
		log.Printf("gateway: taking sandboxes' connections on %s (pin %s)", ln.Addr(), g.proxy.Pin())
		stop := context.AfterFunc(ctx, func() { ln.Close() })
		err = g.proxy.Serve(ln)
		stop()
		g.proxyPort.Store(0)
		if ctx.Err() == nil {
			log.Printf("gateway: the proxy for sandboxes stopped: %v", err)
			sleep(ctx, time.Second)
		}
	}
}
