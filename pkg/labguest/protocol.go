// Package labguest is the agent inside each lab microVM, and the host's way to
// talk to it.
//
// The host reaches the guest over vsock (with Firecracker: a Unix socket on
// the host, see internal/microvm). Every connection carries one request: a
// line of JSON. A ping or an exec is answered with one line of JSON. A pty is
// answered with one line of JSON, then the connection carries terminal frames
// both ways in the tunnel's format (tunnel.WriteFrame: TermData, TermResize,
// TermExit), so the agent can join a browser's terminal stream to it byte
// for byte.
package labguest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// Port is the vsock port the guest agent listens on.
const Port = 10789

// InitPath is where the guest agent sits in a lab disk; the kernel starts it
// as the machine's first process (init=InitPath), or, in a machine that
// boots its own systemd, systemd starts it as a service (SystemdUnit).
const InitPath = "/usr/local/bin/labguest"

// ServiceArg runs the guest agent as a service of the machine's own init
// instead of as its init.
const ServiceArg = "service"

// UnitName is the guest agent's systemd service.
const UnitName = "labguest.service"

// SystemdUnit is the guest agent's service in a machine that boots systemd
// (a vm: true machine, as in Edorax's own lab VM). It starts early and waits
// for nothing, mounts included, so a broken /etc/fstab (a storage lab plants
// one on purpose) can't cut the lab off from its checks and terminals.
// Isolating another target (emergency, rescue) leaves it running, and a
// restart of it stops only its own process: the learner's terminals and
// what they started go on.
const SystemdUnit = `[Unit]
Description=Lab guest agent: the lab platform's checks and terminals
DefaultDependencies=no
IgnoreOnIsolate=yes

[Service]
ExecStart=` + InitPath + ` ` + ServiceArg + `
Restart=always
RestartSec=200ms
KillMode=process
TasksMax=infinity

[Install]
WantedBy=sysinit.target
`

// The requests a connection can carry.
const (
	OpPing = "ping"
	OpExec = "exec"
	OpPTY  = "pty"
)

// MaxOutput is how much of an exec's output comes back: the last 4096 bytes,
// as the Labs API's ExecResult promises.
const MaxOutput = 4096

// MaxRequest is the longest request line the guest reads (a script is at most
// 64 KiB, and JSON may escape it).
const MaxRequest = 1 << 20

// Request is the first line of every connection.
type Request struct {
	Op string `json:"op"`
	// Script is the bash script an exec runs.
	Script string `json:"script,omitempty"`
	// User runs the exec or the shell; root when empty.
	User string `json:"user,omitempty"`
	// Timeout is an exec's time limit in seconds: 12 when 0, at most 600 (a
	// lab's setup; the Labs API allows checks up to 60).
	Timeout int `json:"timeout_seconds,omitempty"`
	// Cols and Rows are a pty's first size.
	Cols int `json:"cols,omitempty"`
	Rows int `json:"rows,omitempty"`

	// The sandbox ops' (sandbox.go). A run: Args, the program and its
	// arguments, run as they are (else Script, with bash -c); Dir, where it
	// starts (WorkDir when empty and it is there); Env, variables added to
	// its plain environment; Stdin, its standard input follows in frames.
	Args  []string          `json:"args,omitempty"`
	Dir   string            `json:"dir,omitempty"`
	Env   map[string]string `json:"env,omitempty"`
	Stdin bool              `json:"stdin,omitempty"`
	// Path is the file a write or a read is about, or the folder a list
	// lists: absolute. A write's file gets Mode (0644 when 0), belongs to
	// User, and has exactly Size bytes, which follow the request line.
	Path string `json:"path,omitempty"`
	Mode uint32 `json:"mode,omitempty"`
	Size int64  `json:"size,omitempty"`
	// An init's: the host's clock (Unix milliseconds), the machine's name,
	// random bytes for the kernel's random number generator, and /tmp's
	// size in MB (0 leaves it).
	UnixMS   int64  `json:"unix_ms,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	Seed     []byte `json:"seed,omitempty"`
	TmpMB    int    `json:"tmp_mb,omitempty"`
	// Wake: an init for a paused sandbox that just resumed (decision 0061),
	// not a new copy: it keeps its machine id. (A guest agent from before
	// this field gives it a new one, which does no harm.)
	Wake bool `json:"wake,omitempty"`
	// Net: an init's or a net op's network card settings (sandbox_net.go).
	Net *NetConfig `json:"net,omitempty"`
	// Port is the port a dial joins, on the sandbox's own loopback
	// (sandbox_dial.go).
	Port int `json:"port,omitempty"`
	// CA: an init's certificate authority, in PEM, that the sandbox's
	// machine's filter signs with when it adds API keys (decision 0063,
	// sandbox_env.go). With it, an init's Env is the variables every later
	// run, exec and shell gets: the keys' placeholders.
	CA string `json:"ca,omitempty"`
	// Volumes: what a mount mounts, or an unmount writes out and unmounts
	// (decision 0066, sandbox_volumes.go).
	Volumes []VolumeMount `json:"volumes,omitempty"`
}

// ExecResult answers an exec, with the Labs API's field names.
type ExecResult struct {
	ExitCode   int    `json:"exit_code"` // -1 when it timed out or could not start
	TimedOut   bool   `json:"timed_out"`
	Output     string `json:"output"` // standard output and error together, the end kept
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"` // why it could not start
}

// Pong answers a ping.
type Pong struct {
	OK bool `json:"ok"`
	// BootID changes with each boot of the guest kernel. Clones restored from
	// one snapshot share it: their identity must be made fresh after a restore.
	BootID string  `json:"boot_id"`
	Uptime float64 `json:"uptime"` // seconds since the guest booted
	// Ops is SandboxOps when the guest answers the sandbox ops.
	Ops string `json:"ops,omitempty"`
	// Net is SandboxNet when it answers the net op too.
	Net string `json:"net,omitempty"`
	// Dial is SandboxDial when it answers the dial op too.
	Dial string `json:"dial,omitempty"`
	// Env is SandboxEnv when an init takes a CA and variables too.
	Env string `json:"env,omitempty"`
	// Vol is SandboxVolumes when it answers the mount and unmount ops too.
	Vol string `json:"vol,omitempty"`
}

// PTYReply answers a pty request before the frames start.
type PTYReply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// Ping asks the guest whether it is up.
func Ping(conn net.Conn) (Pong, error) {
	var p Pong
	err := call(conn, Request{Op: OpPing}, &p)
	if err == nil && !p.OK {
		err = errors.New("labguest: the guest answered the ping with ok false")
	}
	return p, err
}

// Exec runs a script in the guest and waits for its result. The call ends a
// few seconds after the script's own time limit at the latest.
func Exec(conn net.Conn, req Request) (ExecResult, error) {
	req.Op = OpExec
	var r ExecResult
	conn.SetDeadline(time.Now().Add(time.Duration(timeoutOf(req)+5) * time.Second))
	return r, call(conn, req, &r)
}

// OpenPTY starts a login shell in the guest. Afterwards conn carries terminal
// frames: write TermData and TermResize, read TermData until TermExit.
func OpenPTY(conn net.Conn, req Request) error {
	req.Op = OpPTY
	var r PTYReply
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := call(conn, req, &r); err != nil {
		return err
	}
	conn.SetDeadline(time.Time{})
	if !r.OK {
		return fmt.Errorf("labguest: no shell: %s", r.Error)
	}
	return nil
}

// call sends one request line and reads one answer line. The answer is read a
// byte at a time, so nothing after it (a pty's frames) is swallowed.
func call(conn net.Conn, req Request, answer any) error {
	line, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return err
	}
	reply, err := readLine(conn, 1<<16)
	if err != nil {
		return fmt.Errorf("labguest: no answer to %s: %w", req.Op, err)
	}
	return json.Unmarshal(reply, answer)
}

// readLine reads up to '\n', one byte at a time.
func readLine(r io.Reader, limit int) ([]byte, error) {
	var buf bytes.Buffer
	b := make([]byte, 1)
	for buf.Len() < limit {
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		if b[0] == '\n' {
			return buf.Bytes(), nil
		}
		buf.WriteByte(b[0])
	}
	return nil, errors.New("labguest: line too long")
}

func timeoutOf(req Request) int {
	switch {
	case req.Timeout <= 0:
		return 12
	case req.Timeout > 600:
		return 600
	}
	return req.Timeout
}
