package cp

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// The desktop app keeps itself current (decision 0060): it asks this server
// which Meshly is the latest, downloads it, checks it against the SHA-256 given
// here, and swaps itself in. Meshly.zip says which release it is in
// Meshly/VERSION (meshly-agent's scripts/package-provider.sh), and that is the
// version answered: what the zip says it is, not what the downloads folder's
// VERSION says, so a folder caught halfway through being replaced never offers
// an old zip as the new release. The Mac app (meshly-desktop-macos) has no
// such file of its own: it is offered only while the folder's VERSION and the
// zip agree, both written by the same release.

type desktopLatest struct {
	Version string `json:"version"` // vMAJOR.MINOR.PATCH
	File    string `json:"file"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

// latestCache keeps what a file's hash and version are while it is the same
// file (path, size and time): hashing Meshly.zip takes a moment, and every
// running Meshly asks a few times a day.
var latestCache struct {
	sync.Mutex
	m map[string]latestEntry
}

type latestEntry struct {
	size    int64
	mod     time.Time
	sum     string
	version string // Meshly/VERSION's first line, Meshly.zip only
}

func fileFacts(p string, readVersion bool) (latestEntry, error) {
	st, err := os.Stat(p)
	if err != nil {
		return latestEntry{}, err
	}
	latestCache.Lock()
	e, ok := latestCache.m[p]
	latestCache.Unlock()
	if ok && e.size == st.Size() && e.mod.Equal(st.ModTime()) {
		return e, nil
	}
	f, err := os.Open(p)
	if err != nil {
		return latestEntry{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return latestEntry{}, err
	}
	e = latestEntry{size: st.Size(), mod: st.ModTime(), sum: hex.EncodeToString(h.Sum(nil))}
	if readVersion {
		if z, err := zip.NewReader(f, st.Size()); err == nil {
			for _, zf := range z.File {
				if zf.Name != "Meshly/VERSION" {
					continue
				}
				if r, err := zf.Open(); err == nil {
					b, _ := io.ReadAll(io.LimitReader(r, 256))
					r.Close()
					e.version = strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
				}
			}
		}
	}
	latestCache.Lock()
	if latestCache.m == nil {
		latestCache.m = map[string]latestEntry{}
	}
	latestCache.m[p] = e
	latestCache.Unlock()
	return e, nil
}

// handleDesktopLatest is GET /api/v1/desktop/latest?os=windows|mac: the latest
// desktop app for that system. Public, as the files are.
func (s *Server) handleDesktopLatest(w http.ResponseWriter, r *http.Request) {
	zipPath := s.downloadPath("Meshly.zip")
	if zipPath == "" {
		fail(w, 404, "this server has no desktop app to hand out")
		return
	}
	z, err := fileFacts(zipPath, true)
	if err != nil {
		fail(w, 500, "could not read the desktop app")
		return
	}
	// Only a release: a build some commits after one (v0.2.0-3-gabc1234) or
	// with changes (-dirty) is never offered to anyone's laptop.
	v := cleanVersion(z.version)
	if semver(v) == nil || strings.Contains(v, "-") {
		fail(w, 404, "the desktop app here doesn't say which release it is (one from before decision 0060)")
		return
	}
	out := desktopLatest{Version: v, File: "Meshly.zip", SHA256: z.sum, Size: z.size}
	switch r.URL.Query().Get("os") {
	case "", "windows":
	case "mac", "darwin":
		if s.latestAgent() != v {
			fail(w, 404, "the downloads here are being replaced: ask again in a few minutes")
			return
		}
		p := s.downloadPath("meshly-desktop-macos")
		if p == "" {
			fail(w, 404, "this server has no Mac app to hand out")
			return
		}
		m, err := fileFacts(p, false)
		if err != nil {
			fail(w, 500, "could not read the Mac app")
			return
		}
		out.File, out.SHA256, out.Size = "meshly-desktop-macos", m.sum, m.size
	default:
		fail(w, 400, "os is windows or mac")
		return
	}
	out.URL = s.publicURL() + "/download/" + out.File
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, out)
}
