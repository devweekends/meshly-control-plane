package cp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Health checks (agent: internal/agent/health.go). Each service has one: the
// owner's, or a TCP check of its port with the defaults. The agent checks
// every copy, restarts one that keeps failing, and after
// proto.HealthMaxRestarts restarts reports it failed, which applySync treats
// like any failed copy: the scheduler moves it to another machine (a standby
// is promoted first), and a build that fails on several machines gives up.
// The check is saved complete, defaults filled in, so what the dashboard shows
// is exactly what the agent does.

// checkHealth validates an owner's check and fills in the defaults. A nil
// check is the default TCP check.
func checkHealth(in *proto.HealthCheck) (proto.HealthCheck, error) {
	hc := proto.HealthCheck{}
	if in != nil {
		hc = *in
	}
	hc.Type = strings.ToLower(strings.TrimSpace(hc.Type))
	hc.Path = strings.TrimSpace(hc.Path)
	switch hc.Type {
	case "":
		hc.Type = proto.CheckTCP
	case proto.CheckTCP, proto.CheckHTTP:
	default:
		return hc, errors.New("a health check is http or tcp")
	}
	if hc.Type == proto.CheckTCP {
		hc.Path = ""
	} else {
		if hc.Path == "" {
			hc.Path = "/"
		}
		if !validHealthPath(hc.Path) {
			return hc, errors.New("a health check's path starts with / and has no spaces, e.g. /healthz")
		}
	}
	if hc.IntervalS == 0 {
		hc.IntervalS = proto.HealthIntervalS
	}
	if hc.TimeoutS == 0 {
		hc.TimeoutS = min(proto.HealthTimeoutS, hc.IntervalS)
	}
	if hc.Failures == 0 {
		hc.Failures = proto.HealthFailures
	}
	if hc.GraceS == 0 { // unset: most apps load within a minute; a slow one sets more
		hc.GraceS = proto.HealthGraceS
	}
	switch {
	case hc.IntervalS < 1 || hc.IntervalS > proto.HealthMaxIntervalS:
		return hc, fmt.Errorf("a health check runs every 1 to %d seconds", proto.HealthMaxIntervalS)
	case hc.TimeoutS < 1 || hc.TimeoutS > hc.IntervalS:
		return hc, errors.New("a health check's timeout is 1 second up to its interval")
	case hc.Failures < 1 || hc.Failures > 10:
		return hc, errors.New("1 to 10 failed checks in a row make a copy unhealthy")
	case hc.GraceS < 0 || hc.GraceS > proto.HealthMaxGraceS:
		return hc, fmt.Errorf("the start-up grace period is 0 to %d seconds", proto.HealthMaxGraceS)
	}
	return hc, nil
}

// validHealthPath: a URL path the agent can put in a request line as it is.
func validHealthPath(p string) bool {
	if !strings.HasPrefix(p, "/") || len(p) > 200 {
		return false
	}
	for _, r := range p {
		if r <= ' ' || r == 0x7f || r == '#' {
			return false
		}
	}
	return true
}

func encodeHealth(hc proto.HealthCheck) string {
	b, _ := json.Marshal(hc)
	return string(b)
}

// decodeHealth reads a saved check; apps saved before health checks get the
// default TCP check.
func decodeHealth(s string) proto.HealthCheck {
	var hc proto.HealthCheck
	if s != "" && json.Unmarshal([]byte(s), &hc) == nil {
		if out, err := checkHealth(&hc); err == nil {
			return out
		}
	}
	out, _ := checkHealth(nil)
	return out
}

// healthWhat says in a few words what a check asks, for the dashboard.
func healthWhat(hc *proto.HealthCheck, port int) string {
	if hc != nil && hc.Type == proto.CheckHTTP {
		return "GET " + hc.Path
	}
	return fmt.Sprintf("port %d accepts connections", port)
}
