//go:build linux

package vpsdisk

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ioctl numbers x/sys/unix doesn't define (linux/fs.h, linux/fiemap.h).
const (
	ioctlFreeze = 0xC0045877 // FIFREEZE
	ioctlThaw   = 0xC0045878 // FITHAW
	ioctlFiemap = 0xC020660B // FS_IOC_FIEMAP
	fiemapSync  = 0x1        // FIEMAP_FLAG_SYNC: write out dirty data first
)

func ioctl(fd uintptr, req uintptr, arg uintptr) error {
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, fd, req, arg); e != 0 {
		return e
	}
	return nil
}

// Clone makes dst an instant copy of src (a reflink): they share their data
// on disk until one of them is written. Both must be on one XFS or btrfs
// filesystem.
func Clone(src, dst string) error {
	s, err := os.Open(src)
	if err != nil {
		return err
	}
	defer s.Close()
	d, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := unix.IoctlFileClone(int(d.Fd()), int(s.Fd())); err != nil {
		d.Close()
		os.Remove(dst)
		return fmt.Errorf("clone %s: %w", filepath.Base(src), err)
	}
	return d.Close()
}

// CanReflink says whether files in dir can be cloned.
func CanReflink(dir string) error {
	a, err := os.CreateTemp(dir, ".reflink-test-*")
	if err != nil {
		return err
	}
	defer os.Remove(a.Name())
	a.Write(make([]byte, 4096))
	a.Close()
	b := a.Name() + ".clone"
	defer os.Remove(b)
	return Clone(a.Name(), b)
}

// Freeze stops writes to the filesystem mounted at mnt, after writing out
// everything it holds: until thaw, its disk doesn't change and is
// consistent. Keep it short: programs writing to it wait meanwhile.
func Freeze(mnt string) (thaw func(), err error) {
	f, err := os.Open(mnt)
	if err != nil {
		return nil, err
	}
	if err := ioctl(f.Fd(), ioctlFreeze, 0); err != nil {
		f.Close()
		return nil, fmt.Errorf("freeze %s: %w", mnt, err)
	}
	return func() {
		ioctl(f.Fd(), ioctlThaw, 0)
		f.Close()
	}, nil
}

// Thaw lets writes go to the filesystem at mnt again, in case an agent that
// froze it stopped before thawing. Thawing one that isn't frozen does nothing.
func Thaw(mnt string) {
	f, err := os.Open(mnt)
	if err != nil {
		return
	}
	ioctl(f.Fd(), ioctlThaw, 0)
	f.Close()
}

// Photo takes a consistent copy of a VPS's disk image: its filesystem (mounted
// at mnt) is frozen for as long as the clone takes (milliseconds), so the copy
// is as if the filesystem had been unmounted. A filesystem that can't be
// frozen (not mounted, say) is cloned as it is.
func Photo(image, mnt, out string) error {
	if mnt != "" && Mounted(mnt) {
		if thaw, err := Freeze(mnt); err == nil {
			defer thaw()
		}
	}
	return Clone(image, out)
}

// Extents reads where a file's data sits on disk (FIEMAP), in order.
func Extents(path string) ([]Extent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const batch = 512
	const head, size = 32, 56 // struct fiemap, struct fiemap_extent
	buf := make([]byte, head+batch*size)
	var out []Extent
	ne := binary.NativeEndian
	flags := uint32(fiemapSync)
	for start := uint64(0); ; {
		clear(buf)
		ne.PutUint64(buf[0:], start)
		ne.PutUint64(buf[8:], ^uint64(0)-start) // to the end of the file
		ne.PutUint32(buf[16:], flags)
		ne.PutUint32(buf[24:], batch)
		err := ioctl(f.Fd(), ioctlFiemap, uintptr(unsafe.Pointer(&buf[0])))
		runtime.KeepAlive(buf)
		if err != nil {
			return nil, fmt.Errorf("fiemap %s: %w", filepath.Base(path), err)
		}
		flags = 0
		n := int(ne.Uint32(buf[20:]))
		if n == 0 {
			return out, nil
		}
		last := false
		for i := range n {
			o := head + i*size
			e := Extent{Logical: ne.Uint64(buf[o:]), Physical: ne.Uint64(buf[o+8:]), Length: ne.Uint64(buf[o+16:]), Flags: ne.Uint32(buf[o+40:])}
			out = append(out, e)
			last = last || e.Flags&ExtentLast != 0
		}
		if last {
			return out, nil
		}
		e := out[len(out)-1]
		start = e.Logical + e.Length
	}
}

// Mounted says whether something is mounted at dir.
func Mounted(dir string) bool {
	want, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	// The kernel lists the real path: a state folder reached through a
	// symlink must be compared as that.
	if real, err := filepath.EvalSymlinks(want); err == nil {
		want = real
	}
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) > 4 && unescapeMount(fields[4]) == want {
			return true
		}
	}
	return false
}

// MountSource is what is mounted at dir: its device, such as /dev/loop3
// (decision 0038: a disk that grows grows through it).
func MountSource(dir string) (string, error) {
	want, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(want); err == nil {
		want = real
	}
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	source := ""
	for sc.Scan() {
		// id parent major:minor root mountpoint options [optional...] - fstype source superoptions
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 || unescapeMount(fields[4]) != want {
			continue
		}
		for i, f := range fields {
			if f == "-" && i+2 < len(fields) {
				source = unescapeMount(fields[i+2]) // the last mount there is the one in use
			}
		}
	}
	if source == "" {
		return "", fmt.Errorf("nothing is mounted at %s", dir)
	}
	return source, nil
}

// ReadOnly says whether the filesystem mounted at dir is read-only: mounted
// so, or turned so by the kernel after an error. ext4 whose journal stopped
// on an I/O error says emergency_ro among its options, and still rw:
//
//	275 82 43:0 / /var/lib/meshly-server/vps-root/v-1 rw,noatime - ext4 /dev/nbd0 rw,noinit_itable,emergency_ro
//
// Nothing mounted there is not read-only.
func ReadOnly(dir string) bool {
	want, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	if real, err := filepath.EvalSymlinks(want); err == nil {
		want = real
	}
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	return readOnlyIn(string(b), want)
}

// readOnlyIn is ReadOnly for mountinfo's text: the last mount at dir is the
// one in use.
func readOnlyIn(mountinfo, dir string) bool {
	ro := false
	for _, line := range strings.Split(mountinfo, "\n") {
		// id parent major:minor root mountpoint options [optional...] - fstype source superoptions
		fields := strings.Fields(line)
		if len(fields) < 6 || unescapeMount(fields[4]) != dir {
			continue
		}
		opts := strings.Split(fields[5], ",")
		for i, f := range fields {
			if f == "-" && i+3 < len(fields) {
				opts = append(opts, strings.Split(fields[i+3], ",")...)
			}
		}
		ro = false
		for _, o := range opts {
			if o == "ro" || o == "emergency_ro" {
				ro = true
			}
		}
	}
	return ro
}

// Repair checks a disk image's filesystem, unmounted, and mends what it
// finds (e2fsck -f -y). It returns what e2fsck said, and an error when
// errors are left or it couldn't run.
func Repair(image string) (string, error) {
	out, err := exec.Command("e2fsck", "-f", "-y", image).CombinedOutput()
	msg := strings.TrimSpace(string(out))
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() >= 1 && ee.ExitCode() <= 3 {
		return msg, nil // 1: errors mended; 2: mended, and the system on it should restart (it is about to start)
	}
	if err != nil {
		last := msg
		if i := strings.LastIndex(msg, "\n"); i >= 0 {
			last = msg[i+1:]
		}
		return msg, fmt.Errorf("e2fsck: %v: %s", err, last)
	}
	return msg, nil
}

// unescapeMount undoes mountinfo's octal escapes (\040 for a space).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var v int
			if _, err := fmt.Sscanf(s[i+1:i+4], "%03o", &v); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s: %s", name, msg)
	}
	return nil
}

// CreateImage makes a VPS's disk: a sparse file of sizeMB with an ext4
// filesystem on it. Its inode tables are left unwritten (they read as
// zeros), so a new disk uses, and ships, only what is in it.
func CreateImage(path string, sizeMB int) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = f.Truncate(int64(sizeMB) << 20)
	f.Close()
	if err == nil {
		err = run("mkfs.ext4", "-q", "-F", "-m", "1", "-E", "lazy_itable_init=1,lazy_journal_init=1,nodiscard", path)
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

// MountImage mounts a disk image at mnt (once). noinit_itable keeps ext4
// from filling its inode tables with zeros in the background, writes every
// copy would otherwise ship.
func MountImage(image, mnt string) error {
	if Mounted(mnt) {
		return nil
	}
	if err := os.MkdirAll(mnt, 0o700); err != nil {
		return err
	}
	return run("mount", "-o", "loop,noatime,noinit_itable", image, mnt)
}

// MountDevice mounts a block device holding a disk (a VPS's NBD device,
// decision 0022) at mnt, once, with the same options as MountImage.
func MountDevice(dev, mnt string) error {
	if Mounted(mnt) {
		return nil
	}
	if err := os.MkdirAll(mnt, 0o700); err != nil {
		return err
	}
	return run("mount", "-o", "noatime,noinit_itable", dev, mnt)
}

// Unmount unmounts mnt, if mounted; its loop device goes with it. Every
// mount stacked there goes: a VPS's disk has two while it runs, its own and
// the runtime's idmapped one on top. The runtime takes its own away when its
// container stops, but not when the container died stuck on a dead device;
// one umount then took only the top one, and the disk's device stayed held
// until the machine restarted (O-16 in the VPS move test of 2026-12-28).
func Unmount(mnt string) error {
	return unmountAll(mnt)
}

// LazyUnmount detaches every mount stacked at mnt at once; what still has
// files open there closes them in its own time. For a disk whose device is
// dead: nothing it holds can be written any more.
func LazyUnmount(mnt string) error {
	return unmountAll(mnt, "-l")
}

// maxStacked is the most mounts unmountAll takes off one folder.
const maxStacked = 8

func unmountAll(mnt string, opts ...string) error {
	for i := 0; Mounted(mnt); i++ {
		if i == maxStacked {
			return fmt.Errorf("umount: %s is still mounted after %d unmounts", mnt, maxStacked)
		}
		if err := run("umount", append(opts, mnt)...); err != nil {
			return err
		}
	}
	return nil
}

// Store is where a machine keeps its VPSs' disks: a folder on a filesystem
// that clones files. When the machine's own disk can't (ext4, say, as in WSL),
// it is an XFS filesystem in a sparse file, mounted over a loop device.
type Store struct {
	Dir   string // the VPSs' disks live here
	Image string // the XFS image Dir is mounted from; "" when Dir is on the machine's own disk
}

// ErrNoXFS: the store needs an XFS image, and mkfs.xfs isn't installed.
var ErrNoXFS = errors.New("this machine's disk can't clone files, and mkfs.xfs isn't installed to make one that can: install xfsprogs")

// OpenStore finds or makes the store under stateDir. sizeGB is the most the
// XFS image may grow to; it only takes the space its disks use.
func OpenStore(stateDir string, sizeGB int) (*Store, error) {
	dir := filepath.Join(stateDir, "vps-store")
	img := filepath.Join(stateDir, "vps-store.xfs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if Mounted(dir) {
		return &Store{Dir: dir, Image: img}, CanReflink(dir)
	}
	if _, err := os.Stat(img); err != nil && CanReflink(stateDir) == nil {
		return &Store{Dir: dir}, nil // the machine's own disk clones (XFS or btrfs)
	}
	if _, err := os.Stat(img); err != nil {
		if _, err := exec.LookPath("mkfs.xfs"); err != nil {
			return nil, ErrNoXFS
		}
		f, err := os.OpenFile(img, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		err = f.Truncate(int64(sizeGB) << 30)
		f.Close()
		if err == nil {
			err = run("mkfs.xfs", "-q", "-m", "reflink=1", img)
		}
		if err != nil {
			os.Remove(img)
			return nil, err
		}
	}
	if err := run("mount", "-o", "loop,noatime", img, dir); err != nil {
		return nil, err
	}
	return &Store{Dir: dir, Image: img}, CanReflink(dir)
}

// FreeMB is the room left for disks: on the store's filesystem and, for an
// XFS image, on the machine's disk under it too.
func (s *Store) FreeMB() int {
	free := freeMB(s.Dir)
	if s.Image != "" {
		free = min(free, freeMB(filepath.Dir(s.Image)))
	}
	return free
}

func freeMB(dir string) int {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		return 0
	}
	return int(st.Bavail * uint64(st.Bsize) >> 20)
}

// UsedMB is how much of a file is really on disk (a sparse file's holes are not).
func UsedMB(path string) int {
	var st unix.Stat_t
	if unix.Stat(path, &st) != nil {
		return 0
	}
	return int(st.Blocks * 512 >> 20)
}
