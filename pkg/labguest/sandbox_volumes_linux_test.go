//go:build linux

package labguest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A mount waits for the volume's disk to show the volume's size: its machine
// has just given the spare disk the volume's file.
func TestWaitDiskSize(t *testing.T) {
	old := sysBlock
	sysBlock = t.TempDir()
	t.Cleanup(func() { sysBlock = old })
	os.MkdirAll(filepath.Join(sysBlock, "vdb"), 0o755)
	size := filepath.Join(sysBlock, "vdb", "size")
	os.WriteFile(size, []byte("2048\n"), 0o644) // the 1 MB spare disk
	go func() {
		time.Sleep(150 * time.Millisecond)
		os.WriteFile(size, []byte("2097152\n"), 0o644) // 1 GB: the volume
	}()
	if err := waitDiskSize("vdb", 1<<30, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := waitDiskSize("vdb", 2<<30, 200*time.Millisecond); err == nil || !strings.Contains(err.Error(), "not the volume's") {
		t.Fatalf("got %v", err)
	}
	if err := waitDiskSize("vdc", 1<<30, time.Second); err == nil || !strings.Contains(err.Error(), "no spare disks") {
		t.Fatalf("got %v", err)
	}
}
