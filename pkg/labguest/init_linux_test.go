package labguest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostsFile(t *testing.T) {
	if got := hostsFile("box", ""); !strings.Contains(got, "127.0.0.1 localhost\n") || !strings.HasSuffix(got, "127.0.1.1 box\n") {
		t.Fatalf("one machine: %q", got)
	}
	got := hostsFile("web1", "control@10.66.0.2,web1@10.66.0.3")
	if strings.Contains(got, "127.0.1.1") || !strings.Contains(got, "10.66.0.2 control\n") || !strings.Contains(got, "10.66.0.3 web1\n") {
		t.Fatalf("a lab with more machines: %q", got)
	}
}

func TestSkipDiskFlushes(t *testing.T) {
	sys := t.TempDir()
	cache := func(dev string) string { return filepath.Join(sys, "block", dev, "queue", "write_cache") }
	for _, dev := range []string{"vda", "vdb", "loop0"} {
		os.MkdirAll(filepath.Dir(cache(dev)), 0o755)
		os.WriteFile(cache(dev), []byte("write back\n"), 0o644)
	}
	skipDiskFlushes(sys)
	for dev, want := range map[string]string{"vda": "write through", "vdb": "write through", "loop0": "write back\n"} {
		if b, _ := os.ReadFile(cache(dev)); string(b) != want {
			t.Errorf("%s: %q, want %q", dev, b, want)
		}
	}
}
