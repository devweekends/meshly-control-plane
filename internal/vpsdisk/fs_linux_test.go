//go:build linux

package vpsdisk

import (
	"bytes"
	"crypto/rand"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// needStore skips unless this machine can make a store for real: root, loop
// devices and mkfs.xfs (WSL: apt install xfsprogs).
func needStore(t *testing.T) *Store {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root (loop devices and mounts)")
	}
	if _, err := exec.LookPath("mkfs.xfs"); err != nil {
		t.Skip("needs mkfs.xfs (xfsprogs)")
	}
	dir := t.TempDir()
	s, err := OpenStore(dir, 2)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { Unmount(s.Dir) })
	return s
}

// A disk is photographed while it is written, and only the changed blocks are
// kept from the second photo on; rebuilt from what was shipped, the copy is
// the second photo, byte for byte.
func TestPhotosShipEveryChange(t *testing.T) {
	s := needStore(t)
	img, mnt := filepath.Join(s.Dir, "disk.img"), filepath.Join(t.TempDir(), "root")
	if err := CreateImage(img, 256); err != nil {
		t.Fatal(err)
	}
	if err := MountImage(img, mnt); err != nil {
		t.Fatal(err)
	}
	defer Unmount(mnt)
	write := func(name string, n int) {
		b := make([]byte, n)
		rand.Read(b)
		if err := os.WriteFile(filepath.Join(mnt, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a", 3<<20)
	write("b", 100<<10)
	first := filepath.Join(s.Dir, "1.img")
	if err := Photo(img, mnt, first); err != nil {
		t.Fatal(err)
	}
	if !Mounted(mnt) {
		t.Fatal("the photo left it unmounted")
	}
	// Reached through a symlink (a state folder linked elsewhere), it is
	// still mounted, and mounting it again does nothing.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(mnt), link); err != nil {
		t.Fatal(err)
	}
	via := filepath.Join(link, filepath.Base(mnt))
	if !Mounted(via) {
		t.Fatal("a mount reached through a symlink doesn't count as mounted")
	}
	if err := MountImage(img, via); err != nil {
		t.Fatalf("mounting it again through a symlink: %v", err)
	}
	// The disk keeps working after the photo (it was thawed).
	write("c", 2<<20)
	write("b", 5000) // rewrite
	os.Remove(filepath.Join(mnt, "a"))
	second := filepath.Join(s.Dir, "2.img")
	if err := Photo(img, mnt, second); err != nil {
		t.Fatal(err)
	}
	size := int64(256 << 20)
	e1, err := Extents(first)
	if err != nil {
		t.Fatal(err)
	}
	e2, _ := Extents(second)
	all := Changed(nil, e1, size)
	delta := Changed(e1, e2, size)
	if len(delta) == 0 || len(delta) >= len(Changed(nil, e2, size)) {
		t.Fatalf("delta of %d blocks (first photo %d)", len(delta), len(all))
	}
	// Rebuild: the first photo's blocks, then the delta's, into a new file.
	rebuilt := filepath.Join(t.TempDir(), "rebuilt.img")
	out, _ := os.Create(rebuilt)
	out.Truncate(size)
	copyBlocks := func(from string, blocks []int64) {
		in, _ := os.Open(from)
		defer in.Close()
		buf := make([]byte, BlockSize)
		for _, b := range blocks {
			n, err := in.ReadAt(buf, b*BlockSize)
			if err != nil && err != io.EOF {
				t.Fatal(err)
			}
			out.WriteAt(buf[:n], b*BlockSize)
		}
	}
	copyBlocks(first, all)
	copyBlocks(second, delta)
	out.Close()
	want, _ := os.ReadFile(second)
	got, _ := os.ReadFile(rebuilt)
	if !bytes.Equal(want, got) {
		t.Fatal("the copy rebuilt from the shipped blocks is not the second photo")
	}
	if s.FreeMB() <= 0 || UsedMB(img) <= 0 {
		t.Fatalf("free %d MB, used %d MB", s.FreeMB(), UsedMB(img))
	}
}
