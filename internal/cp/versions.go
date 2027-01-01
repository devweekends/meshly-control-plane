package cp

// Which release each machine's agent runs, and whether it should update
// (decision 0057). Agents say their release in every sync (proto.HostReport
// AgentVersion, from v0.1.0 on). The newest release is the one this server
// hands out: the deploy writes it to VERSION in the downloads folder. An
// agent older than that, or one that says nothing (older than v0.1.0), is
// shown to its owner and the admins with the release to update to.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// versionFile, in the downloads folder, holds the release of the downloads
// there, such as v0.1.0 (scripts/ops/update.sh writes it).
const versionFile = "VERSION"

// latestEvery is how often the server reads versionFile again.
const latestEvery = time.Minute

type latestRelease struct {
	mu   sync.Mutex
	at   time.Time
	name string
}

// cleanVersion keeps what an agent says its release is to something short
// and printable: it is shown on pages.
func cleanVersion(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > 64 {
		v = v[:64]
	}
	return strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, v)
}

// latestAgent is the release of this server's downloads, "" when it doesn't
// know (no downloads folder, or no VERSION in it).
func (s *Server) latestAgent() string {
	s.latest.mu.Lock()
	defer s.latest.mu.Unlock()
	if s.cfg.DownloadDir == "" {
		return ""
	}
	if time.Since(s.latest.at) < latestEvery {
		return s.latest.name
	}
	s.latest.at = time.Now()
	s.latest.name = ""
	if b, err := os.ReadFile(filepath.Join(s.cfg.DownloadDir, versionFile)); err == nil {
		if v := cleanVersion(string(b)); semver(v) != nil {
			s.latest.name = v
		}
	}
	return s.latest.name
}

// updateTo is the release a machine whose agent runs have should update to,
// or "" when it needn't: it runs the newest release or a later one, or the
// server doesn't know the newest. A build from no release (dev) is never told.
func (s *Server) updateTo(have string) string {
	latest := s.latestAgent()
	if latest == "" {
		return ""
	}
	if have == "" {
		return latest // older than v0.1.0: agents say their release since then
	}
	h := semver(have)
	if h == nil {
		return "" // dev, or something this server can't compare
	}
	if olderVersion(h, semver(latest)) {
		return latest
	}
	return ""
}

// semver reads vMAJOR.MINOR.PATCH, with an optional -suffix from git describe
// (v0.1.0-3-gabc1234: three commits after v0.1.0) or a pre-release; nil when
// v isn't one.
func semver(v string) []int {
	v, ok := strings.CutPrefix(v, "v")
	if !ok {
		return nil
	}
	core, _, _ := strings.Cut(v, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return nil
	}
	out := make([]int, 3)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil
		}
		out[i] = n
	}
	return out
}

// olderVersion: a comes before b. Only the numbers count, so a build a few
// commits after a release is as new as that release.
func olderVersion(a, b []int) bool {
	for i := range 3 {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// minLabAgent is the oldest agent release that lab sessions go to. Before
// v0.1.1, a lab's first start on a machine could kill its Firecracker while it
// saved the lab's snapshot (the memory limit of its container had no room for
// the page cache the memory file goes through), and the learner saw
// `Put "http://firecracker/snapshot/create": EOF`: on the live site on
// 2026-12-28 and again on 2027-01-01, from a laptop whose agent was older than
// v0.1.0. Raise it when a release fixes a fault that breaks labs.
const minLabAgent = "v0.1.1"

// labAgentTooOld says why a machine whose agent runs release have takes no
// lab sessions, or "" when it may: it runs minLabAgent or later. A build from
// no release (dev) is never held back, as updateTo never tells it to update.
func labAgentTooOld(have string) string {
	min := semver(minLabAgent)
	if have == "" {
		return fmt.Sprintf("Its agent is older than v0.1.0, and labs need %s or later: update it by setting the machine up again.", minLabAgent)
	}
	h := semver(have)
	if h == nil || !olderVersion(h, min) {
		return ""
	}
	return fmt.Sprintf("Its agent is %s, and labs need %s or later: update it (sudo meshly update, or the Meshly app's update).", have, minLabAgent)
}
