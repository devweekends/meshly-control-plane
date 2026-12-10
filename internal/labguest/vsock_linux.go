package labguest

import (
	"os"

	"golang.org/x/sys/unix"
)

// Listener accepts vsock connections from the host.
type Listener struct{ fd int }

// ListenVsock listens on a vsock port, for connections from the host.
func ListenVsock(port uint32) (*Listener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); err != nil {
		unix.Close(fd)
		return nil, os.NewSyscallError("bind", err)
	}
	if err := unix.Listen(fd, 128); err != nil {
		unix.Close(fd)
		return nil, os.NewSyscallError("listen", err)
	}
	return &Listener{fd: fd}, nil
}

// Accept waits for the next connection. It is non-blocking underneath, so
// reads and writes on it use Go's poller.
func (l *Listener) Accept() (*os.File, error) {
	for {
		nfd, _, err := unix.Accept4(l.fd, unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, os.NewSyscallError("accept", err)
		}
		return os.NewFile(uintptr(nfd), "vsock"), nil
	}
}

func (l *Listener) Close() error { return unix.Close(l.fd) }
