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

// A filesystem the kernel turned read-only after an error still says rw in
// both option lists; emergency_ro tells it (incident 2026-12-24).
func TestReadOnlyFromMountinfo(t *testing.T) {
	const info = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
275 82 43:0 / /var/lib/m/vps-root/v-1 rw,noatime - ext4 /dev/nbd0 rw,noinit_itable,emergency_ro
276 82 43:32 / /var/lib/m/vps-root/v-2 rw,noatime - ext4 /dev/nbd1 rw,noinit_itable
277 82 7:3 / /var/lib/m/vps-root/v-3 ro,noatime - ext4 /dev/loop3 ro
278 82 43:64 / /var/lib/m/vps-root/v-4 rw,noatime shared:9 - ext4 /dev/nbd2 ro,noinit_itable
279 82 7:4 / /var/lib/m/vps-root/v-5 ro,noatime - ext4 /dev/loop4 ro
280 82 7:5 / /var/lib/m/vps-root/v-5 rw,noatime - ext4 /dev/loop5 rw
281 82 7:6 / /var/lib/m/vps\040root/v-6 rw - ext4 /dev/loop6 rw,emergency_ro
`
	for dir, want := range map[string]bool{
		"/var/lib/m/vps-root/v-1": true,  // the kernel stopped its journal
		"/var/lib/m/vps-root/v-2": false, // fine
		"/var/lib/m/vps-root/v-3": true,  // mounted read-only
		"/var/lib/m/vps-root/v-4": true,  // remounted read-only after an error
		"/var/lib/m/vps-root/v-5": false, // the last mount there is the one in use
		"/var/lib/m/vps root/v-6": true,
		"/var/lib/m/vps-root/v-7": false, // nothing mounted
	} {
		if got := readOnlyIn(info, dir); got != want {
			t.Errorf("%s: read-only %v, want %v", dir, got, want)
		}
	}
}

// A real disk: read-only once remounted so, and checked by Repair.
func TestReadOnlyAndRepair(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root (loop devices and mounts)")
	}
	for _, tool := range []string{"mkfs.ext4", "e2fsck"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	dir := t.TempDir()
	img, mnt := filepath.Join(dir, "disk.img"), filepath.Join(dir, "mnt")
	if err := CreateImage(img, 64); err != nil {
		t.Fatal(err)
	}
	if err := MountImage(img, mnt); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Unmount(mnt) })
	os.WriteFile(filepath.Join(mnt, "hello"), []byte("hi"), 0o644)
	if ReadOnly(mnt) {
		t.Fatal("a disk just mounted reads as read-only")
	}
	if out, err := exec.Command("mount", "-o", "remount,ro", mnt).CombinedOutput(); err != nil {
		t.Fatalf("remount: %v %s", err, out)
	}
	if !ReadOnly(mnt) {
		t.Fatal("a disk remounted read-only doesn't read as read-only")
	}
	if err := Unmount(mnt); err != nil {
		t.Fatal(err)
	}
	if out, err := Repair(img); err != nil {
		t.Fatalf("repair: %v\n%s", err, out)
	}
	if ReadOnly(mnt) {
		t.Fatal("nothing mounted reads as read-only")
	}
}
