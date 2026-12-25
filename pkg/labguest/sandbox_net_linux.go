package labguest

import (
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// setNet gives the sandbox's network card its address and brings it up,
// without ip(8) (a sandbox's image may not have it), and makes the filter its
// only name server. Doing it again changes nothing.
func setNet(cfg *NetConfig) Reply {
	p, dns, err := cfg.check()
	if err != nil {
		return replyErr("invalid", err)
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return replyErr("failed", err)
	}
	defer unix.Close(fd)
	set := func(req uint, addr []byte) error {
		ifr, err := unix.NewIfreq(cfg.Iface)
		if err != nil {
			return err
		}
		if err := ifr.SetInet4Addr(addr); err != nil {
			return err
		}
		return unix.IoctlIfreq(fd, req, ifr)
	}
	addr := p.Addr().As4()
	if err := set(unix.SIOCSIFADDR, addr[:]); err != nil {
		return replyErr("failed", err)
	}
	mask := net.CIDRMask(p.Bits(), 32)
	if err := set(unix.SIOCSIFNETMASK, mask); err != nil {
		return replyErr("failed", err)
	}
	ifr, err := unix.NewIfreq(cfg.Iface)
	if err != nil {
		return replyErr("failed", err)
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return replyErr("failed", err)
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr); err != nil {
		return replyErr("failed", err)
	}
	if err := writeResolvConf("/etc", resolvConf(dns)); err != nil {
		return replyErr("failed", err)
	}
	return Reply{OK: true}
}

// writeResolvConf puts resolv.conf in etc as a file of its own: renamed over
// what was there, so a link an image left (Ubuntu's points into
// systemd-resolved's folder, which a sandbox doesn't have) is replaced, not
// followed.
func writeResolvConf(etc, content string) error {
	tmp := filepath.Join(etc, ".resolv.conf.labguest")
	os.Remove(tmp)
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(etc, "resolv.conf")); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
