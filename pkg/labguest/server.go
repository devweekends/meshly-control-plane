package labguest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Serve answers the one request a connection carries, then closes it.
func Serve(conn io.ReadWriteCloser) {
	defer conn.Close()
	in := bufio.NewReader(io.LimitReader(conn, MaxRequest))
	line, err := in.ReadBytes('\n')
	if err != nil {
		return
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		writeJSON(conn, PTYReply{Error: "bad request: " + err.Error()})
		return
	}
	switch req.Op {
	case OpPing:
		writeJSON(conn, pong())
	case OpExec:
		writeJSON(conn, RunExec(req))
	case OpPTY:
		// The frames that follow come through the same reader, past the limit.
		servePTY(conn, bufio.NewReader(io.MultiReader(in, conn)), req)
	case OpRun:
		serveRun(conn, bufio.NewReader(io.MultiReader(in, conn)), req)
	case OpWrite:
		// The file's bytes follow the line, past the request's limit.
		serveWrite(conn, io.MultiReader(in, conn), req)
	case OpRead:
		serveRead(conn, req)
	case OpList:
		writeJSON(conn, list(req))
	case OpInit:
		writeJSON(conn, initCopy(req))
	case OpNet:
		writeJSON(conn, setNet(req.Net))
	case OpDial:
		// The connection's bytes follow the line, past the request's limit.
		serveDial(conn, io.MultiReader(in, conn), req)
	case OpMount:
		writeJSON(conn, mountVolumes(req.Volumes))
	case OpUnmount:
		writeJSON(conn, unmountVolumes(req.Volumes))
	default:
		writeJSON(conn, PTYReply{Error: "unknown op " + strconv.Quote(req.Op)})
	}
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

func pong() Pong {
	p := Pong{OK: true, Ops: SandboxOps, Net: SandboxNet, Dial: SandboxDial, Env: SandboxEnv, Vol: SandboxVolumes}
	if b, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		p.BootID = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			p.Uptime, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	return p
}

// RunExec runs req.Script with bash as req.User, with no input, and keeps the
// end of its output. At the time limit its whole process group is killed.
// Programs it starts in the background keep running (a setup script starts
// services that way); their output is not waited for.
func RunExec(req Request) ExecResult {
	start := time.Now()
	cmd := exec.Command("bash", "-c", req.Script)
	var out tail
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 500 * time.Millisecond
	if err := asUser(cmd, req.User); err != nil {
		return ExecResult{ExitCode: -1, Error: err.Error()}
	}
	if err := cmd.Start(); err != nil {
		return ExecResult{ExitCode: -1, Error: err.Error(), DurationMS: time.Since(start).Milliseconds()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutOf(req))*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	r := ExecResult{}
	select {
	case err := <-done:
		r.ExitCode = exitCode(err)
	case <-ctx.Done():
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		r.ExitCode, r.TimedOut = -1, true
	}
	r.Output = out.String()
	r.DurationMS = time.Since(start).Milliseconds()
	return r
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			return code
		}
		return 128 + int(exit.Sys().(syscall.WaitStatus).Signal())
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return 0 // it exited; only a background program still held its output
	}
	return -1
}

// asUser makes cmd run as name (root when empty), with that user's home and a
// plain environment.
func asUser(cmd *exec.Cmd, name string) error {
	if name == "" {
		name = "root"
	}
	u, err := user.Lookup(name)
	if err != nil {
		return err
	}
	if name != "root" {
		uid, _ := strconv.ParseUint(u.Uid, 10, 32)
		gid, _ := strconv.ParseUint(u.Gid, 10, 32)
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	}
	cmd.Dir = u.HomeDir
	if syscall.Access(cmd.Dir, 1) != nil { // no home, or not ours to enter (tests as a plain user)
		cmd.Dir = "/"
	}
	cmd.Env = mergeEnv([]string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=" + u.HomeDir,
		"USER=" + name,
		"LOGNAME=" + name,
		"LANG=C.UTF-8",
	},
		imageEnv(),   // its image's ENV (sandbox_env.go, decision 0065)
		sandboxEnv(), // a sandbox's keys' placeholders (sandbox_env.go)
	)
	return nil
}

// tail keeps the last MaxOutput bytes written to it.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - MaxOutput; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
