package labguest

import (
	"log"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// RunInit makes the guest agent the machine's init: it mounts what a Linux
// system needs, names the machine, brings up loopback, then runs the agent
// (this same program with "serve") as its child and reaps every orphan, as
// Docker's --init (tini) does for Edorax's lab containers today. There is no
// systemd: a lab's setup starts the services it needs, as in a container.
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
	// The machine's name, and in a lab with more machines their addresses:
	// labs.hostname=NAME and labs.hosts=NAME@IP,NAME@IP on the kernel's
	// command line (the kernel's ip= gives this machine its own address).
	args := kernelArgs()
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
	hosts := "127.0.0.1 localhost\n::1 localhost ip6-localhost ip6-loopback\n"
	if args["labs.hosts"] == "" && name != "" {
		hosts += "127.0.1.1 " + name + "\n"
	}
	for _, h := range strings.Split(args["labs.hosts"], ",") {
		if n, ip, ok := strings.Cut(h, "@"); ok && n != "" && ip != "" {
			hosts += ip + " " + n + "\n"
		}
	}
	os.WriteFile("/etc/hosts", []byte(hosts), 0o644)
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
