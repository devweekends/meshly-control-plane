package cp

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The CLI was renamed from ccloud to meshly (decision 0033): a release may
// still carry its files under the old names, and old links still ask for
// them. Both names find the file, whichever it is stored under.
func TestCLIDownloadsUnderEitherName(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ccloud-linux-amd64"), []byte("old-named file"), 0o644)
	os.WriteFile(filepath.Join(dir, "meshly-macos-arm64"), []byte("new-named file"), 0o644)
	_, base := newTestServerWith(t, func(c *Config) { c.DownloadDir = dir })
	get := func(name string) (int, string) {
		resp, err := http.Get(base + "/download/" + name)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for name, want := range map[string]string{
		"meshly-linux-amd64": "old-named file", "ccloud-linux-amd64": "old-named file",
		"meshly-macos-arm64": "new-named file", "ccloud-macos-arm64": "new-named file",
	} {
		if code, body := get(name); code != 200 || body != want {
			t.Errorf("%s: %d %q", name, code, body)
		}
	}
	// What $(uname -m) gives in the copied command: the same files.
	os.WriteFile(filepath.Join(dir, "ccloud-linux-arm64"), []byte("ARM file"), 0o644)
	for name, want := range map[string]string{
		"meshly-linux-x86_64": "old-named file", "meshly-linux-aarch64": "ARM file", "meshly-linux-arm64": "ARM file",
	} {
		if code, body := get(name); code != 200 || body != want {
			t.Errorf("%s: %d %q", name, code, body)
		}
	}
	for _, name := range []string{"meshly-linux-riscv64", "meshly-windows-amd64.exe", "ccloud-other", "meshly-other"} {
		if code, _ := get(name); code != 404 {
			t.Errorf("%s: %d, want 404", name, code)
		}
	}
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var me struct{ Downloads map[string]bool }
	alice.do("GET", "/api/v1/me", nil, &me)
	if !me.Downloads["meshly-linux-amd64"] || !me.Downloads["meshly-linux-arm64"] || !me.Downloads["meshly-macos-arm64"] || me.Downloads["meshly-windows-amd64.exe"] {
		t.Fatalf("what the dashboard offers: %v", me.Downloads)
	}
}

// /download is the download page, one of the dashboard's pages; the files are
// under /download/. The page asks for the Windows app's size with HEAD.
func TestDownloadPageBesideTheFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Meshly.zip"), []byte("zip bytes"), 0o644)
	_, base := newTestServerWith(t, func(c *Config) { c.DownloadDir = dir })
	resp, err := http.Get(base + "/download")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") || !strings.Contains(string(b), `id="root"`) {
		t.Fatalf("/download: %d %s\n%.200s", resp.StatusCode, resp.Header.Get("Content-Type"), b)
	}
	head, err := http.Head(base + "/download/Meshly.zip")
	if err != nil {
		t.Fatal(err)
	}
	head.Body.Close()
	if head.StatusCode != 200 || head.ContentLength != int64(len("zip bytes")) {
		t.Fatalf("HEAD /download/Meshly.zip: %d, length %d", head.StatusCode, head.ContentLength)
	}
}
