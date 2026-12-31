//go:build linux

package labguest

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// sysBlock is where the kernel shows each disk (a variable for the tests).
var sysBlock = "/sys/block"

// mountVolumes answers a mount: each volume's disk, once it shows the
// volume's size (its machine has just given the spare disk the volume's
// file), mounted at its path, made if need be. noinit_itable: the kernel
// leaves a new volume's inode tables as they are, never writing zeros over
// the whole disk in the background (its machine made it sparse).
func mountVolumes(vols []VolumeMount) Reply {
	if r := checkVolumes(vols); !r.OK {
		return r
	}
	for _, v := range vols {
		dev := volumeDevice(v.Slot)
		if err := waitDiskSize(dev, v.SizeBytes, volumeWait); err != nil {
			return Reply{Code: "failed", Error: err.Error()}
		}
		if mountedAt(v.Path, "/dev/"+dev) {
			continue // resumed from saved memory: it still is
		}
		if err := os.MkdirAll(v.Path, 0o755); err != nil {
			return Reply{Code: "failed", Error: "making the volume's folder: " + err.Error()}
		}
		if err := unix.Mount("/dev/"+dev, v.Path, "ext4", unix.MS_NOATIME, "noinit_itable"); err != nil {
			return Reply{Code: "failed", Error: fmt.Sprintf("mounting the volume at %s: %v", v.Path, err)}
		}
	}
	return Reply{OK: true}
}

// unmountVolumes answers an unmount: each volume written out (syncfs), then
// unmounted; one a program still uses (busy) stays mounted, written out all
// the same. Its machine stops the sandbox next.
func unmountVolumes(vols []VolumeMount) Reply {
	if r := checkVolumes(vols); !r.OK {
		return r
	}
	var failed []string
	for _, v := range vols {
		fd, err := unix.Open(v.Path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			continue // no folder: nothing mounted there
		}
		if err := unix.Syncfs(fd); err != nil {
			failed = append(failed, v.Path+": "+err.Error())
		}
		unix.Close(fd)
		unix.Unmount(v.Path, 0)
	}
	if len(failed) > 0 {
		return Reply{Code: "failed", Error: "writing out " + strings.Join(failed, "; ")}
	}
	return Reply{OK: true}
}

// waitDiskSize waits until the disk dev shows size bytes.
func waitDiskSize(dev string, size int64, wait time.Duration) error {
	file := sysBlock + "/" + dev + "/size"
	deadline := time.Now().Add(wait)
	for {
		b, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			return fmt.Errorf("the sandbox has no disk %s: its template has no spare disks for volumes", dev)
		}
		sectors, perr := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if err == nil && perr == nil && sectors*512 == size {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the volume's disk %s shows %d bytes, not the volume's %d", dev, sectors*512, size)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// mountedAt reports whether dev is mounted at dir.
func mountedAt(dir, dev string) bool {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if fs := strings.Fields(sc.Text()); len(fs) >= 2 && fs[0] == dev && fs[1] == dir {
			return true
		}
	}
	return false
}
