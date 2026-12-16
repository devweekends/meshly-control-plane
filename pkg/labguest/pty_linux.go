package labguest

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/tunnel"

	"golang.org/x/sys/unix"
)

// servePTY runs a login shell on a new pseudo-terminal and carries it over
// conn as terminal frames, until the shell ends or the host hangs up.
func servePTY(conn io.Writer, frames io.Reader, req Request) {
	master, slavePath, err := openPTY()
	if err != nil {
		writeJSON(conn, PTYReply{Error: err.Error()})
		return
	}
	defer master.Close()
	size := tunnel.Size{Cols: req.Cols, Rows: req.Rows}.Clamp()
	if size.Cols == 0 || size.Rows == 0 {
		size = tunnel.Size{Cols: 80, Rows: 24}
	}
	setSize(master, size)
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		writeJSON(conn, PTYReply{Error: err.Error()})
		return
	}
	cmd := exec.Command("bash", "-l")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := asUser(cmd, req.User); err != nil {
		slave.Close()
		writeJSON(conn, PTYReply{Error: err.Error()})
		return
	}
	cmd.Env = append(cmd.Env, "TERM=xterm-256color", "SHELL=/bin/bash")
	err = cmd.Start()
	slave.Close() // the shell holds its own copy
	if err != nil {
		writeJSON(conn, PTYReply{Error: err.Error()})
		return
	}
	var wmu sync.Mutex
	send := func(typ byte, payload []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return tunnel.WriteFrame(conn, typ, payload)
	}
	wmu.Lock()
	writeJSON(conn, PTYReply{OK: true})
	wmu.Unlock()

	// The shell's output to the host. It ends with EIO once every program on
	// the terminal has exited.
	output := make(chan struct{})
	go func() {
		defer close(output)
		buf := make([]byte, 32<<10)
		for {
			n, err := master.Read(buf)
			if n > 0 && send(proto.TermData, buf[:n]) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()
	// The host's typing and resizes to the shell. When the host hangs up, the
	// shell gets SIGHUP, as on a real terminal.
	go func() {
		for {
			typ, payload, err := tunnel.ReadFrame(frames)
			if err != nil {
				syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
				return
			}
			switch typ {
			case proto.TermData:
				master.Write(payload)
			case proto.TermResize:
				var s tunnel.Size
				if json.Unmarshal(payload, &s) == nil {
					setSize(master, s.Clamp())
				}
			}
		}
	}()
	code := exitCode(cmd.Wait())
	select {
	case <-output:
	case <-time.After(time.Second): // a background program still holds the terminal
	}
	b, _ := json.Marshal(map[string]int{"code": code})
	send(proto.TermExit, b)
}

// openPTY opens a new pseudo-terminal pair: the master side, and the path of
// the slave side.
func openPTY() (*os.File, string, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", err
	}
	var n uint32
	var ioErr error
	raw, err := master.SyscallConn()
	if err == nil {
		err = raw.Control(func(fd uintptr) {
			if ioErr = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); ioErr != nil {
				return
			}
			n, ioErr = unix.IoctlGetUint32(int(fd), unix.TIOCGPTN)
		})
	}
	if err == nil {
		err = ioErr
	}
	if err != nil {
		master.Close()
		return nil, "", fmt.Errorf("pseudo-terminal: %w", err)
	}
	return master, fmt.Sprintf("/dev/pts/%d", n), nil
}

func setSize(master *os.File, s tunnel.Size) {
	if raw, err := master.SyscallConn(); err == nil {
		raw.Control(func(fd uintptr) {
			unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(s.Rows), Col: uint16(s.Cols)})
		})
	}
}
