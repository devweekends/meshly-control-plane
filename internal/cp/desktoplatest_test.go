package cp

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The latest desktop app: the release Meshly.zip says it is (Meshly/VERSION),
// and the SHA-256 of the file each system downloads (decision 0060).
func TestDesktopLatest(t *testing.T) {
	dir := t.TempDir()
	writeZip := func(version string) []byte {
		p := filepath.Join(dir, "Meshly.zip")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		z := zip.NewWriter(f)
		w, _ := z.Create("Meshly/Meshly.exe")
		w.Write([]byte("the app " + version))
		if version != "" {
			w, _ = z.Create("Meshly/VERSION")
			w.Write([]byte(version + "\n"))
		}
		z.Close()
		f.Close()
		b, _ := os.ReadFile(p)
		return b
	}
	folder := func(v string) { // the downloads folder's VERSION
		os.WriteFile(filepath.Join(dir, versionFile), []byte(v+"\n"), 0o644)
	}
	s, base := newTestServerWith(t, func(c *Config) { c.DownloadDir = dir })
	get := func(q string) (int, desktopLatest) {
		s.latest.mu.Lock()
		s.latest.at = time.Time{} // read the folder's VERSION again, not the minute's copy
		s.latest.mu.Unlock()
		res, err := http.Get(base + "/api/v1/desktop/latest" + q)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var v desktopLatest
		json.NewDecoder(res.Body).Decode(&v)
		return res.StatusCode, v
	}
	sum := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

	if c, _ := get(""); c != 404 {
		t.Fatalf("no Meshly.zip: %d", c)
	}
	writeZip("") // a release from before the zip said which it is
	if c, _ := get(""); c != 404 {
		t.Fatalf("no Meshly/VERSION: %d", c)
	}
	for _, bad := range []string{"0123456789ab 1798000000", "v0.2.0-3-gabc1234", "latest"} {
		writeZip(bad)
		if c, _ := get(""); c != 404 {
			t.Errorf("zip saying %q: %d", bad, c)
		}
	}
	b := writeZip("v0.2.0")
	folder("v0.2.0")
	c, v := get("?os=windows")
	if c != 200 || v.Version != "v0.2.0" || v.File != "Meshly.zip" ||
		v.URL != "https://cc.test/download/Meshly.zip" || v.SHA256 != sum(b) || v.Size != int64(len(b)) {
		t.Fatalf("windows: %d %+v", c, v)
	}
	// A new release is a new file: never the old hash.
	b = writeZip("v0.10.0")
	if _, v := get(""); v.Version != "v0.10.0" || v.SHA256 != sum(b) {
		t.Fatalf("after a new release: %+v", v)
	}
	folder("v0.10.0")
	if c, _ := get("?os=mac"); c != 404 {
		t.Fatalf("no Mac app: %d", c)
	}
	mac := []byte("the Mac app")
	os.WriteFile(filepath.Join(dir, "meshly-desktop-macos"), mac, 0o644)
	if c, v := get("?os=mac"); c != 200 || v.Version != "v0.10.0" || v.File != "meshly-desktop-macos" || v.SHA256 != sum(mac) {
		t.Fatalf("mac: %d %+v", c, v)
	}
	// Halfway through installing v0.11.0: the folder says it, the zip doesn't
	// yet. Windows is offered what the zip really is, and the Mac app, which
	// can't say, waits.
	folder("v0.11.0")
	if _, v := get(""); v.Version != "v0.10.0" {
		t.Errorf("windows while the folder is half replaced: %+v", v)
	}
	if c, _ := get("?os=mac"); c != 404 {
		t.Errorf("mac while the folder is half replaced: %d", c)
	}
	if c, _ := get("?os=plan9"); c != 400 {
		t.Fatalf("another system: %d", c)
	}
}
