package cp

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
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
	for _, name := range []string{"meshly-windows-amd64.exe", "ccloud-other", "meshly-other"} {
		if code, _ := get(name); code != 404 {
			t.Errorf("%s: %d, want 404", name, code)
		}
	}
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var me struct{ Downloads map[string]bool }
	alice.do("GET", "/api/v1/me", nil, &me)
	if !me.Downloads["meshly-linux-amd64"] || !me.Downloads["meshly-macos-arm64"] || me.Downloads["meshly-windows-amd64.exe"] {
		t.Fatalf("what the dashboard offers: %v", me.Downloads)
	}
}
