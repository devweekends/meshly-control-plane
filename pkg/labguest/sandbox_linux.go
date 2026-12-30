package labguest

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// initCopy readies a sandbox just restored from its template's snapshot.
// Every copy of one snapshot wakes with the clock, the random number
// generator's state and the machine id the template had when it was saved:
// the clock is set to the host's, the generator gets the host's random bytes
// and reseeds, and the machine gets a name and an id of its own. /work is
// made, /tmp (a small tmpfs in a lab) grows to req.TmpMB, and a sandbox with
// the internet gets its network settings (req.Net, setNet), and one with API
// keys its filter's certificate authority and their placeholders (req.CA and
// req.Env, writeSandboxEnv). A paused sandbox
// that just resumed (req.Wake) wakes with its own clock and generator state
// from when it paused: it gets the clock and fresh random bytes, and keeps
// its id.
func initCopy(req Request) Reply {
	var problems []string
	if req.UnixMS > 0 {
		tv := unix.NsecToTimeval(req.UnixMS * 1e6)
		if err := unix.Settimeofday(&tv); err != nil {
			problems = append(problems, "the clock: "+err.Error())
		}
	}
	if len(req.Seed) > 0 {
		if err := addEntropy(req.Seed); err != nil {
			problems = append(problems, "the random number generator: "+err.Error())
		}
	}
	if req.Hostname != "" {
		if err := unix.Sethostname([]byte(req.Hostname)); err != nil {
			problems = append(problems, "the name: "+err.Error())
		}
		os.WriteFile("/etc/hostname", []byte(req.Hostname+"\n"), 0o644)
		os.WriteFile("/etc/hosts", []byte(hostsFile(req.Hostname, "")), 0o644)
	}
	if !req.Wake {
		id := make([]byte, 16)
		rand.Read(id)
		if err := os.WriteFile("/etc/machine-id", []byte(fmt.Sprintf("%x\n", id)), 0o444); err != nil {
			problems = append(problems, "the machine id: "+err.Error())
		}
	}
	if err := os.MkdirAll(WorkDir, 0o755); err != nil {
		problems = append(problems, WorkDir+": "+err.Error())
	}
	if req.TmpMB > 0 {
		if err := unix.Mount("tmpfs", "/tmp", "tmpfs", unix.MS_REMOUNT, fmt.Sprintf("mode=1777,size=%dm", req.TmpMB)); err != nil {
			problems = append(problems, "/tmp: "+err.Error())
		}
	}
	if req.Net != nil { // a sandbox with the internet (sandbox_net.go)
		if r := setNet(req.Net); !r.OK {
			problems = append(problems, "the network: "+r.Error)
		}
	}
	if req.CA != "" || len(req.Env) > 0 { // a sandbox with API keys (sandbox_env.go)
		if err := writeSandboxEnv(req.Env, req.CA); err != nil {
			problems = append(problems, "the API keys: "+err.Error())
		}
	}
	if len(problems) > 0 {
		return Reply{Code: "failed", Error: strings.Join(problems, "; ")}
	}
	return Reply{OK: true}
}

// addEntropy gives the kernel's random number generator seed, credited, and
// makes it reseed now, so this copy's random numbers are its own.
func addEntropy(seed []byte) error {
	f, err := os.OpenFile("/dev/urandom", os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// struct rand_pool_info { int entropy_count; int buf_size; __u32 buf[]; }
	buf := make([]byte, 8+(len(seed)+3)/4*4)
	binary.NativeEndian.PutUint32(buf[0:], uint32(len(seed)*8))
	binary.NativeEndian.PutUint32(buf[4:], uint32(len(seed)))
	copy(buf[8:], seed)
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), unix.RNDADDENTROPY, uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		// Not allowed (no CAP_SYS_ADMIN, as in a test): mixed in uncredited.
		if _, err := f.Write(seed); err != nil {
			return err
		}
		return nil
	}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), unix.RNDRESEEDCRNG, 0); errno != 0 && errno != unix.ENOTTY && errno != unix.EINVAL {
		return errno
	}
	return nil
}
