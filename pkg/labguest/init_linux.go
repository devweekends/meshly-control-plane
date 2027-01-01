package labguest

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// RunInit makes the guest agent the machine's init: it mounts what a Linux
// system needs, names the machine, brings up loopback, then runs the agent
// (this same program with "serve") as its child and reaps every orphan, as
// Docker's --init (tini) does for Edorax's lab containers today. There is no
// systemd: a lab's setup starts the services it needs, as in a container.
// (A vm: true machine boots its own systemd instead, with the agent as one
// of its services: SystemdUnit, PrepareService.)
func RunInit() {
	log.SetPrefix("labguest init: ")
	mounts := []struct{ src, dst, fstype, data string }{
		{"proc", "/proc", "proc", ""},
		{"sysfs", "/sys", "sysfs", ""},
		{"devtmpfs", "/dev", "devtmpfs", "mode=0755"},
		{"devpts", "/dev/pts", "devpts", "ptmxmode=0666,mode=0620,gid=5"},
		{"tmpfs", "/dev/shm", "tmpfs", "mode=1777"},
		{"tmpfs", "/run", "tmpfs", "mode=0755"},
		// The same small /tmp Edorax's desktop app gives a machine: 32 MB,
		// programs may run from it, and the disk labs fill it on purpose.
		{"tmpfs", "/tmp", "tmpfs", "mode=1777,size=32m"},
		{"cgroup2", "/sys/fs/cgroup", "cgroup2", ""},
	}
	for _, m := range mounts {
		os.MkdirAll(m.dst, 0o755)
		if err := unix.Mount(m.src, m.dst, m.fstype, 0, m.data); err != nil && err != unix.EBUSY {
			log.Printf("mount %s: %v", m.dst, err)
		}
	}
	os.MkdirAll("/run/lock", 0o1777)
	// The links a container's /dev has (Docker makes them) and devtmpfs
	// doesn't: bash's <(...) needs /dev/fd, and Edorax's checks use it.
	for link, target := range devLinks {
		if _, err := os.Lstat(link); err != nil {
			os.Symlink(target, link)
		}
	}
	applyNames(kernelArgs())
	skipDiskFlushes("/sys")
	if err := loopbackUp(); err != nil {
		log.Printf("loopback: %v", err)
	}
	os.Setenv("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")

	// The agent, restarted if it ever ends.
	var child int
	start := func() {
		cmd := exec.Command("/proc/self/exe", "serve")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			log.Printf("starting the agent: %v", err)
			return
		}
		child = cmd.Process.Pid
	}
	start()
	for {
		var status unix.WaitStatus
		pid, err := unix.Wait4(-1, &status, 0, nil)
		if err == unix.ECHILD {
			time.Sleep(100 * time.Millisecond)
			if child == 0 {
				start()
			}
			continue
		}
		if err != nil || pid != child {
			continue // an orphan, now reaped
		}
		log.Printf("the agent ended (%v); starting it again", status)
		child = 0
		time.Sleep(200 * time.Millisecond)
		start()
	}
}

// devLinks are /dev's standard links to the process's own file descriptors.
var devLinks = map[string]string{
	"/dev/fd":     "/proc/self/fd",
	"/dev/stdin":  "/proc/self/fd/0",
	"/dev/stdout": "/proc/self/fd/1",
	"/dev/stderr": "/proc/self/fd/2",
}

// PrepareService readies a guest agent that runs as a service of the
// machine's own init (ServiceArg: systemd, which mounts, names the machine
// and brings loopback up itself). Only names the kernel's command line gives
// are applied: on a template's first boot, and in a lab with more machines.
// Any other boot leaves the machine's names as its owner, the learner, left
// them, as on a real server.
func PrepareService() {
	log.SetPrefix("labguest: ")
	skipDiskFlushes("/sys")
	if args := kernelArgs(); args["labs.hostname"] != "" {
		applyNames(args)
	}
}

// skipDiskFlushes tells the kernel the machine's disks (sys is where sysfs
// is mounted) keep no writes of their own to flush, so it sends them no
// flushes. Firecracker's disks already say so: they don't offer flushes
// (cache_type Unsafe, its default). Cloud Hypervisor's do, and it turns each
// one into an fsync of the disk's file on the host. On a cloud server's disk
// those took about 100 ms each, and the Kubernetes labs' etcd, which flushes
// on every write, was then too slow for the API server to finish starting:
// the labs' setup timed out. The writes still reach the disk's file on the
// host, where snapshots and the disk store read them; only a crash of the
// host itself could lose them, and lab sessions don't outlive that anyway.
func skipDiskFlushes(sys string) {
	files, _ := filepath.Glob(filepath.Join(sys, "block", "vd*", "queue", "write_cache"))
	for _, f := range files {
		if err := os.WriteFile(f, []byte("write through"), 0o644); err != nil {
			log.Printf("%s: %v", f, err)
		}
	}
}

// applyNames names the machine, and in a lab with more machines gives it the
// others' addresses: labs.hostname=NAME and labs.hosts=NAME@IP,NAME@IP on
// the kernel's command line (the kernel's ip= gives this machine its own
// address). Without labs.hostname, the name is the one in /etc/hostname.
func applyNames(args map[string]string) {
	name := args["labs.hostname"]
	if name == "" {
		if b, err := os.ReadFile("/etc/hostname"); err == nil {
			name = strings.TrimSpace(string(b))
		}
	}
	if name != "" {
		unix.Sethostname([]byte(name))
		os.WriteFile("/etc/hostname", []byte(name+"\n"), 0o644)
	}
	os.WriteFile("/etc/hosts", []byte(hostsFile(name, args["labs.hosts"])), 0o644)
}

// hostsFile is /etc/hosts for a machine named name, with the others in hosts
// (NAME@IP,NAME@IP).
func hostsFile(name, hosts string) string {
	out := "127.0.0.1 localhost\n::1 localhost ip6-localhost ip6-loopback\n"
	if hosts == "" && name != "" {
		out += "127.0.1.1 " + name + "\n"
	}
	for _, h := range strings.Split(hosts, ",") {
		if n, ip, ok := strings.Cut(h, "@"); ok && n != "" && ip != "" {
			out += ip + " " + n + "\n"
		}
	}
	return out
}

// kernelArgs reads the kernel's command line as key=value pairs.
func kernelArgs() map[string]string {
	out := map[string]string{}
	b, _ := os.ReadFile("/proc/cmdline")
	for _, f := range strings.Fields(string(b)) {
		if k, v, ok := strings.Cut(f, "="); ok {
			out[k] = v
		}
	}
	return out
}

// loopbackUp sets the loopback interface up, without ip(8): a lab image may
// not have it.
func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return err
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}
