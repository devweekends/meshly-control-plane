package cp

import (
	"context"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

// Starting and stopping. The control plane stops gracefully when Run's
// context ends: on SIGTERM (systemd stopping or restarting the service, as
// scripts/ops/update.sh does on every update) or Ctrl-C. Then:
//
//   - it stops taking new connections, and requests in flight get up to
//     cfg.Drain to finish; what is still open after that is cut;
//   - held agent syncs are answered at once, so agents don't sit out -hold
//     and reach the next control plane as soon as it is up;
//   - each background loop finishes the round it is in and starts no other,
//     so a round of scheduling, billing or checks is never cut halfway.
//
// Before, the process simply died, wherever its requests and rounds were.

const defaultDrain = 10 * time.Second

// Run serves the control plane until ctx ends, then stops gracefully. It
// returns nil after a graceful stop, or the error of a listener that failed.
func (s *Server) Run(ctx context.Context) error {
	ln, network, err := listenOn(s.cfg.Addr)
	if err != nil {
		return err
	}
	log.Printf("control plane listening on %s (%s)", s.cfg.Addr, network)
	return s.serve(ctx, ln)
}

// serve runs the control plane on an open listener until ctx ends or a
// listener fails (tests pass their own listener).
func (s *Server) serve(ctx context.Context, ln net.Listener) error {
	// Custom domains' listeners open now too, so a busy port fails at start.
	doms, err := s.openDomainListeners()
	if err != nil {
		ln.Close()
		return err
	}
	door, sshd, err := s.openSSHDoor() // decision 0071 (sshdoor.go)
	if err != nil {
		ln.Close()
		return err
	}
	s.startLoops()
	api := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: idleTimeout}
	servers := []*http.Server{api}
	errs := make(chan error, 2+len(doms))
	go func() { errs <- api.Serve(ln) }()
	if door != nil {
		defer door.Close()
		go func() {
			if err := sshd.serve(door); err != nil {
				errs <- err
			}
		}()
	}
	for _, d := range doms {
		servers = append(servers, d.srv)
		go func() { errs <- d.serve() }()
	}
	var failed error
	select {
	case <-ctx.Done():
		log.Printf("control plane: stopping; requests in flight have up to %s to finish", s.cfg.Drain)
	case failed = <-errs: // a listener failed: stop the rest as well
		log.Printf("control plane: stopping: %v", failed)
	}
	s.shutdown(servers)
	return failed
}

// shutdown stops the loops and the servers, giving requests in flight and the
// loops' current rounds up to cfg.Drain together.
func (s *Server) shutdown(servers []*http.Server) {
	s.stopOnce.Do(func() { close(s.stopping) })
	// Agents' tunnels and VPS sessions are hijacked connections, which the
	// servers' Shutdown doesn't wait for: they end with s.stopping, and this
	// closes the tunnels so agents reconnect to the next control plane at once.
	defer s.agentTunnels().closeAll()
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.Drain)
	defer cancel()
	loopsDone := make(chan struct{})
	go func() { s.loops.Wait(); close(loopsDone) }()
	var wg sync.WaitGroup
	for _, srv := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := srv.Shutdown(ctx); err != nil {
				log.Printf("control plane: cutting connections still open after %s", s.cfg.Drain)
				srv.Close()
			}
		}()
	}
	wg.Wait()
	select {
	case <-loopsDone:
	case <-ctx.Done():
		log.Print("control plane: a background round is still running; stopping anyway")
	}
	log.Print("control plane: stopped")
}

// startLoops starts the background loops; shutdown waits for them.
func (s *Server) startLoops() {
	loops := []func(){s.assignLoop, s.livenessLoop, s.meterLoop, s.billingLoop, s.platformMetricsLoop, s.renewLoop, s.cronLoop, s.copiesLoop, s.labsAlertLoop}
	if s.domainsOn() {
		loops = append(loops, s.domainLoop)
	}
	for _, run := range loops {
		s.loops.Add(1)
		go func() {
			defer s.loops.Done()
			run()
		}()
	}
}

// loop runs once at every tick of every, or sooner when wake fires (a nil
// wake never does), until the control plane stops. A round that has begun
// always finishes; none begins after the stop.
func (s *Server) loop(every time.Duration, wake <-chan struct{}, once func()) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.stopping:
			return
		case <-wake:
		case <-t.C:
		}
		select {
		case <-s.stopping: // a tick and the stop at the same moment: the stop wins
			return
		default:
		}
		once()
	}
}
