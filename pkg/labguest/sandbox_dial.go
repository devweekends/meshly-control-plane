package labguest

// Preview links (decision 0062). A sandbox has no network the platform can
// reach: a visit to one of its preview links comes to its guest agent the way
// runs and files do, over vsock, and the dial op joins it to a port on the
// sandbox's own loopback, where the caller's program listens. After its
// reply line, the connection carries that program's bytes both ways, as they
// are: HTTP, WebSockets, server-sent events.
//
// Only the sandbox's loopback: a dial never reaches another address, so a
// preview can't be used to reach anything but the sandbox's own programs.

import (
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// OpDial joins the connection to Request.Port on the sandbox's loopback.
const OpDial = "dial"

// SandboxDial is in every guest agent that answers the dial op; the host's
// agent looks for it in its guest agent's program (HasSandboxDial) before it
// says its machine can carry preview links.
const SandboxDial = "labguest/sandbox-dial/v1"

// HasSandboxDial reports whether a guest agent's program answers the dial op.
func HasSandboxDial(program []byte) bool {
	return strings.Contains(string(program), SandboxDial)
}

// dialWait is how long a dial waits for the program to take the connection.
const dialWait = 3 * time.Second

// dialLoopback connects to port on the sandbox's loopback: 127.0.0.1, or ::1
// for a program that listens only there (Node, asked to listen on
// localhost, may take ::1 alone).
func dialLoopback(port int) (net.Conn, error) {
	p := strconv.Itoa(port)
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", p), dialWait)
	if err == nil {
		return c, nil
	}
	if c6, err6 := net.DialTimeout("tcp", net.JoinHostPort("::1", p), dialWait); err6 == nil {
		return c6, nil
	}
	return nil, err
}

// serveDial answers a dial: one reply line, then the bytes of a connection to
// the port, both ways, until either side ends. in carries what the host
// sends (the request line's reader, then the connection).
func serveDial(conn io.ReadWriteCloser, in io.Reader, req Request) {
	if req.Port < 1 || req.Port > 65535 {
		writeJSON(conn, Reply{Error: "a port is a number from 1 to 65535", Code: "invalid"})
		return
	}
	c, err := dialLoopback(req.Port)
	if err != nil {
		writeJSON(conn, Reply{Error: fmt.Sprintf("nothing answers on port %d", req.Port), Code: "refused"})
		return
	}
	defer c.Close()
	if writeJSON(conn, Reply{OK: true}) != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(c, in); done <- struct{}{} }()
	go func() { io.Copy(conn, c); done <- struct{}{} }()
	<-done // either side ended: both close (c here, conn as Serve returns)
}

// Dial asks the guest agent for a connection to port on the sandbox's
// loopback (OpDial). Afterwards conn carries that connection's bytes. A
// port nothing answers on comes back as a *ReplyError with code refused; a
// guest agent from before the dial op answers "unknown op".
func Dial(conn net.Conn, port int) error {
	conn.SetDeadline(time.Now().Add(dialWait*2 + 5*time.Second))
	r, err := startOp(conn, Request{Op: OpDial, Port: port}, 1<<16)
	conn.SetDeadline(time.Time{})
	if err != nil {
		return err
	}
	if !r.OK {
		return refused(r)
	}
	return nil
}
