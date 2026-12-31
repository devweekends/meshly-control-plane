package labguest

// Agent sandboxes (decision 0046, contracts/sandbox-api.yaml): a sandbox is a
// one-machine lab session made for an AI agent's small jobs. Besides ping,
// exec and pty, its guest agent answers these ops, which the control plane
// speaks through the agent's tunnel, byte for byte, as it does for labs:
//
//	run    a command whose output comes back as it is written, in frames
//	write  a file sent in: the request line, then exactly Size bytes
//	read   a file sent out: the reply line, then exactly Size bytes
//	list   a folder's entries
//	init   a copy just restored from its template's snapshot: the clock, a
//	       name, fresh randomness and a fresh machine id, /work and /tmp,
//	       its network card's settings when it has the internet, and its
//	       API keys' placeholders and CA when it has keys (sandbox_env.go)
//	net    the network card's settings, for a running sandbox given the
//	       internet (sandbox_net.go)
//	dial   a connection to a port on the sandbox's own loopback, for a
//	       preview link's visitor (sandbox_dial.go)
//
// Every one of them answers first with one line of JSON (Reply).

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/tunnel"
)

// The sandbox ops.
const (
	OpRun   = "run"
	OpWrite = "write"
	OpRead  = "read"
	OpList  = "list"
	OpInit  = "init"
	OpNet   = "net" // sandbox_net.go
)

// SandboxOps is in every guest agent that answers the sandbox ops (its pong
// carries it). The host's agent looks for it in its guest agent's program
// (HasSandboxOps) before it tells the control plane the machine can run
// sandboxes: a guest agent from older lab tools answers "unknown op".
const SandboxOps = "labguest/sandbox-ops/v1"

// HasSandboxOps reports whether a guest agent's program answers the sandbox ops.
func HasSandboxOps(program []byte) bool {
	return strings.Contains(string(program), SandboxOps)
}

// The frames of a run, after its reply line, in the tunnel's frame format
// (tunnel.WriteFrame).
const (
	FrameStdout   = 'o' // guest to host: standard output, as it is written
	FrameStderr   = 'e' // guest to host: standard error
	FrameExit     = 'x' // guest to host: the RunResult, as JSON; the last frame
	FrameStdin    = 'i' // host to guest: standard input (with Request.Stdin)
	FrameStdinEnd = 'c' // host to guest: no more standard input
	FrameSignal   = 's' // host to guest: one byte, a signal for every process of the run
)

const (
	// RunDefaultSecs is a run's time limit when the request gives none, and
	// RunMaxSecs the most it may ask for.
	RunDefaultSecs = 60
	RunMaxSecs     = 3600
	// WorkDir is where a run starts, unless it says, and where the control
	// plane puts files given with a relative path.
	WorkDir = "/work"
	// MaxFile is the largest file write or read carries.
	MaxFile = 1 << 30
	// MaxList is the most entries a list answers with.
	MaxList = 10000
	// frameChunk is the most output one frame carries.
	frameChunk = 64 << 10
)

// Reply answers every sandbox op first, with one line of JSON. An older guest
// agent answers an op it doesn't know with {"ok":false,"error":"unknown op ..."}.
type Reply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Code says what kind of error, for the control plane's status: not_found,
	// is_dir, not_dir, too_large, invalid, failed.
	Code string `json:"code,omitempty"`
	// Size: a read's bytes, which follow the line; a write's, as written.
	Size int64 `json:"size,omitempty"`
	// Mode: a read file's permissions.
	Mode uint32 `json:"mode,omitempty"`
	// Entries: a list's, sorted by name; Truncated when there were more than MaxList.
	Entries   []Entry `json:"entries,omitempty"`
	Truncated bool    `json:"truncated,omitempty"`
}

// Entry is one entry of a folder.
type Entry struct {
	Name       string `json:"name"`
	Type       string `json:"type"` // file, dir, link or other
	Size       int64  `json:"size"`
	Mode       uint32 `json:"mode"`
	ModifiedMS int64  `json:"modified_ms"`
}

// RunResult is how a run ended: its last frame.
type RunResult struct {
	ExitCode   int    `json:"exit_code"` // -1 when it timed out; 128+N when signal N ended it
	TimedOut   bool   `json:"timed_out,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

func replyErr(code string, err error) Reply {
	return Reply{Code: code, Error: err.Error()}
}

// fileErr is a file op's error, with its code.
func fileErr(err error) Reply {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return replyErr("not_found", err)
	case errors.Is(err, syscall.EISDIR):
		return replyErr("is_dir", err)
	case errors.Is(err, syscall.ENOTDIR):
		return replyErr("not_dir", err)
	}
	return replyErr("failed", err)
}

// cleanPath checks a path an op was given: absolute, and nothing odd in it.
func cleanPath(p string) (string, error) {
	if p == "" || !strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) || len(p) > 4096 {
		return "", errors.New("the path must be absolute (start with /)")
	}
	return filepath.Clean(p), nil
}

// --- run

// frameWriter writes one stream's output as frames; the streams share one
// connection, so a frame is written whole, under the lock.
type frameWriter struct {
	mu   *sync.Mutex
	conn io.Writer
	typ  byte
}

func (f frameWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for off := 0; off < len(p); off += frameChunk {
		end := min(off+frameChunk, len(p))
		if err := tunnel.WriteFrame(f.conn, f.typ, p[off:end]); err != nil {
			return off, err
		}
	}
	return len(p), nil
}

func runTimeout(req Request) time.Duration {
	switch {
	case req.Timeout <= 0:
		return RunDefaultSecs * time.Second
	case req.Timeout > RunMaxSecs:
		return RunMaxSecs * time.Second
	}
	return time.Duration(req.Timeout) * time.Second
}

// serveRun runs req's command (Args as they are, or Script with bash -c) as
// req.User, in req.Dir (WorkDir when it has one), with req.Env added, and
// streams its output as frames until it ends. At its time limit, or when the
// host hangs up, its whole process group is killed. Programs it starts in the
// background keep running, as with exec.
func serveRun(conn io.Writer, frames io.Reader, req Request) {
	var cmd *exec.Cmd
	switch {
	case len(req.Args) > 0:
		cmd = exec.Command(req.Args[0], req.Args[1:]...)
	case req.Script != "":
		cmd = exec.Command("bash", "-c", req.Script)
	default:
		writeJSON(conn, Reply{Code: "invalid", Error: "nothing to run: give args or a script"})
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 500 * time.Millisecond
	if err := asUser(cmd, req.User); err != nil {
		writeJSON(conn, replyErr("invalid", err))
		return
	}
	if req.Dir != "" {
		cmd.Dir = req.Dir
	} else if st, err := os.Stat(WorkDir); err == nil && st.IsDir() && req.User == "" {
		cmd.Dir = WorkDir
	}
	keys := make([]string, 0, len(req.Env))
	for k := range req.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(req.Env[k], 0) {
			writeJSON(conn, Reply{Code: "invalid", Error: "not an environment variable: " + strconv.Quote(k)})
			return
		}
		cmd.Env = setEnv(cmd.Env, k, req.Env[k])
	}
	var mu sync.Mutex
	cmd.Stdout = frameWriter{&mu, conn, FrameStdout}
	cmd.Stderr = frameWriter{&mu, conn, FrameStderr}
	var stdin io.WriteCloser
	if req.Stdin {
		var err error
		if stdin, err = cmd.StdinPipe(); err != nil {
			writeJSON(conn, replyErr("failed", err))
			return
		}
	}
	start := time.Now()
	// The reply goes before any frame: output may come the moment it starts.
	mu.Lock()
	if err := cmd.Start(); err != nil {
		writeJSON(conn, replyErr("failed", err))
		mu.Unlock()
		return
	}
	err := writeJSON(conn, Reply{OK: true})
	mu.Unlock()
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if err != nil { // the host is gone already
		syscall.Kill(-pgid, syscall.SIGKILL)
		<-done
		return
	}
	// What the host sends while it runs: input, its end, signals. The host
	// hanging up ends the run.
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for {
			typ, p, err := tunnel.ReadFrame(frames)
			if err != nil {
				return
			}
			switch typ {
			case FrameStdin:
				if stdin != nil {
					stdin.Write(p)
				}
			case FrameStdinEnd:
				if stdin != nil {
					stdin.Close()
				}
			case FrameSignal:
				if len(p) == 1 && p[0] > 0 && p[0] < 65 {
					syscall.Kill(-pgid, syscall.Signal(p[0]))
				}
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout(req))
	defer cancel()
	var res RunResult
	select {
	case err := <-done:
		res.ExitCode = exitCode(err)
	case <-ctx.Done():
		syscall.Kill(-pgid, syscall.SIGKILL)
		<-done
		res.ExitCode, res.TimedOut = -1, true
	case <-gone:
		syscall.Kill(-pgid, syscall.SIGKILL)
		<-done
		return
	}
	if stdin != nil {
		stdin.Close()
	}
	res.DurationMS = time.Since(start).Milliseconds()
	b, _ := json.Marshal(res)
	mu.Lock()
	tunnel.WriteFrame(conn, FrameExit, b)
	mu.Unlock()
}

// setEnv sets k in env, replacing a value it had.
func setEnv(env []string, k, v string) []string {
	for i, kv := range env {
		if strings.HasPrefix(kv, k+"=") {
			env[i] = k + "=" + v
			return env
		}
	}
	return append(env, k+"="+v)
}

// --- files

// owner is the user a file op's files belong to: root when empty.
func owner(name string) (uid, gid int, err error) {
	if name == "" || name == "root" {
		return 0, 0, nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	return uid, gid, nil
}

// serveWrite writes the req.Size bytes that follow the request line to
// req.Path, made anew: into a file beside it first, which then takes its
// place, so a reader never sees half of it. The folders on its way are made.
// The bytes are always read, even when the write fails, so the host can
// read the answer after sending them all.
func serveWrite(conn io.Writer, data io.Reader, req Request) {
	if req.Size < 0 || req.Size > MaxFile {
		writeJSON(conn, Reply{Code: "too_large", Error: fmt.Sprintf("a file is at most %d bytes", MaxFile)})
		return
	}
	body := io.LimitReader(data, req.Size)
	fail := func(r Reply) {
		io.Copy(io.Discard, body)
		writeJSON(conn, r)
	}
	path, err := cleanPath(req.Path)
	if err != nil {
		fail(replyErr("invalid", err))
		return
	}
	uid, gid, err := owner(req.User)
	if err != nil {
		fail(replyErr("invalid", err))
		return
	}
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		fail(Reply{Code: "is_dir", Error: path + " is a folder"})
		return
	}
	dir := filepath.Dir(path)
	if err := mkdirAs(dir, uid, gid); err != nil {
		fail(fileErr(err))
		return
	}
	tmp, err := os.CreateTemp(dir, ".labguest-write-*")
	if err != nil {
		fail(fileErr(err))
		return
	}
	n, err := io.Copy(tmp, body)
	if err == nil && n != req.Size {
		err = fmt.Errorf("the connection ended after %d of %d bytes", n, req.Size)
	}
	mode := os.FileMode(req.Mode & 0o7777)
	if mode == 0 {
		mode = 0o644
	}
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil && (uid != 0 || gid != 0) {
		err = tmp.Chown(uid, gid)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		io.Copy(io.Discard, body)
		writeJSON(conn, fileErr(err))
		return
	}
	writeJSON(conn, Reply{OK: true, Size: n})
}

// mkdirAs makes dir and the folders on its way, as uid's.
func mkdirAs(dir string, uid, gid int) error {
	if st, err := os.Stat(dir); err == nil {
		if !st.IsDir() {
			return &fs.PathError{Op: "mkdir", Path: dir, Err: syscall.ENOTDIR}
		}
		return nil
	}
	if err := mkdirAs(filepath.Dir(dir), uid, gid); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if uid != 0 || gid != 0 {
		return os.Chown(dir, uid, gid)
	}
	return nil
}

// serveRead sends req.Path, a regular file: the reply line with its size,
// then its bytes.
func serveRead(conn io.Writer, req Request) {
	path, err := cleanPath(req.Path)
	if err != nil {
		writeJSON(conn, replyErr("invalid", err))
		return
	}
	f, err := os.Open(path)
	if err != nil {
		writeJSON(conn, fileErr(err))
		return
	}
	defer f.Close()
	st, err := f.Stat()
	switch {
	case err != nil:
		writeJSON(conn, fileErr(err))
		return
	case st.IsDir():
		writeJSON(conn, Reply{Code: "is_dir", Error: path + " is a folder"})
		return
	case !st.Mode().IsRegular():
		writeJSON(conn, Reply{Code: "invalid", Error: path + " is not a regular file"})
		return
	case st.Size() > MaxFile:
		writeJSON(conn, Reply{Code: "too_large", Error: fmt.Sprintf("%s has %d bytes; a read is at most %d", path, st.Size(), MaxFile)})
		return
	}
	if writeJSON(conn, Reply{OK: true, Size: st.Size(), Mode: uint32(st.Mode().Perm())}) != nil {
		return
	}
	io.CopyN(conn, f, st.Size())
}

// list answers req.Path's entries, sorted by name.
func list(req Request) Reply {
	path, err := cleanPath(req.Path)
	if err != nil {
		return replyErr("invalid", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		return fileErr(err)
	}
	if !st.IsDir() {
		return Reply{Code: "not_dir", Error: path + " is not a folder"}
	}
	des, err := os.ReadDir(path)
	if err != nil {
		return fileErr(err)
	}
	r := Reply{OK: true, Entries: []Entry{}}
	if len(des) > MaxList {
		des, r.Truncated = des[:MaxList], true
	}
	for _, de := range des {
		e := Entry{Name: de.Name(), Type: "other"}
		switch t := de.Type(); {
		case t.IsDir():
			e.Type = "dir"
		case t.IsRegular():
			e.Type = "file"
		case t&fs.ModeSymlink != 0:
			e.Type = "link"
		}
		if info, err := de.Info(); err == nil {
			e.Size, e.Mode, e.ModifiedMS = info.Size(), uint32(info.Mode().Perm()), info.ModTime().UnixMilli()
		}
		r.Entries = append(r.Entries, e)
	}
	return r
}

// --- the host's side

// startOp sends req and reads the reply line, up to limit bytes.
func startOp(conn net.Conn, req Request, limit int) (Reply, error) {
	line, err := json.Marshal(req)
	if err != nil {
		return Reply{}, err
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return Reply{}, err
	}
	b, err := readLine(conn, limit)
	if err != nil {
		return Reply{}, fmt.Errorf("labguest: no answer to %s: %w", req.Op, err)
	}
	var r Reply
	if err := json.Unmarshal(b, &r); err != nil {
		return Reply{}, fmt.Errorf("labguest: a bad answer to %s: %w", req.Op, err)
	}
	return r, nil
}

// ReplyError is a sandbox op the guest refused or failed: its Reply.
type ReplyError struct{ Reply Reply }

func (e *ReplyError) Error() string { return e.Reply.Error }

func refused(r Reply) error {
	if r.Error == "" {
		r.Error = "the guest answered ok false"
	}
	return &ReplyError{r}
}

// Run runs req (OpRun) and calls out with each piece of output as it comes
// (stream FrameStdout or FrameStderr), until the run ends. stdin, when not
// nil, is sent as the run's standard input (req.Stdin must be true). A run
// that can't start comes back as a *ReplyError; an error from out ends the
// run (the connection is closed, and the guest kills it).
func Run(conn net.Conn, req Request, stdin io.Reader, out func(stream byte, p []byte) error) (RunResult, error) {
	req.Op = OpRun
	req.Stdin = stdin != nil
	conn.SetDeadline(time.Now().Add(runTimeout(req) + 30*time.Second))
	defer conn.SetDeadline(time.Time{})
	r, err := startOp(conn, req, 1<<16)
	if err != nil {
		return RunResult{}, err
	}
	if !r.OK {
		return RunResult{}, refused(r)
	}
	if stdin != nil {
		go func() {
			buf := make([]byte, 32<<10)
			for {
				n, err := stdin.Read(buf)
				if n > 0 && tunnel.WriteFrame(conn, FrameStdin, buf[:n]) != nil {
					return
				}
				if err != nil {
					tunnel.WriteFrame(conn, FrameStdinEnd, nil)
					return
				}
			}
		}()
	}
	for {
		typ, p, err := tunnel.ReadFrame(conn)
		if err != nil {
			return RunResult{}, fmt.Errorf("labguest: the run's connection ended: %w", err)
		}
		switch typ {
		case FrameStdout, FrameStderr:
			if err := out(typ, p); err != nil {
				conn.Close()
				return RunResult{}, err
			}
		case FrameExit:
			var res RunResult
			if err := json.Unmarshal(p, &res); err != nil {
				return RunResult{}, err
			}
			return res, nil
		}
	}
}

// Signal sends sig to every process of the run on conn.
func Signal(conn net.Conn, sig syscall.Signal) error {
	return tunnel.WriteFrame(conn, FrameSignal, []byte{byte(sig)})
}

// WriteFile sends size bytes from data to path in the guest, with mode
// (0644 when 0), owned by user (root when "").
func WriteFile(conn net.Conn, path string, mode uint32, user string, size int64, data io.Reader) (Reply, error) {
	conn.SetDeadline(time.Time{})
	line, err := json.Marshal(Request{Op: OpWrite, Path: path, Mode: mode, User: user, Size: size})
	if err != nil {
		return Reply{}, err
	}
	w := bufio.NewWriterSize(conn, 64<<10)
	w.Write(append(line, '\n'))
	n, err := io.CopyN(w, data, size)
	if err == nil {
		err = w.Flush()
	}
	if err != nil {
		return Reply{}, fmt.Errorf("sending the file (%d of %d bytes): %w", n, size, err)
	}
	conn.SetDeadline(time.Now().Add(60 * time.Second))
	b, err := readLine(conn, 1<<16)
	if err != nil {
		return Reply{}, fmt.Errorf("labguest: no answer to write: %w", err)
	}
	var r Reply
	if err := json.Unmarshal(b, &r); err != nil {
		return Reply{}, err
	}
	if !r.OK {
		return r, refused(r)
	}
	return r, nil
}

// ReadFile asks for path: the reply says its size, and the connection then
// carries exactly that many bytes.
func ReadFile(conn net.Conn, path string) (Reply, error) {
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	r, err := startOp(conn, Request{Op: OpRead, Path: path}, 1<<16)
	conn.SetDeadline(time.Time{})
	if err != nil {
		return r, err
	}
	if !r.OK {
		return r, refused(r)
	}
	return r, nil
}

// List asks for a folder's entries.
func List(conn net.Conn, path string) (Reply, error) {
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	defer conn.SetDeadline(time.Time{})
	r, err := startOp(conn, Request{Op: OpList, Path: path}, 8<<20)
	if err != nil {
		return r, err
	}
	if !r.OK {
		return r, refused(r)
	}
	return r, nil
}

// Init readies a copy just restored from a snapshot (OpInit): req's clock,
// name, seed and /tmp size.
func Init(conn net.Conn, req Request) error {
	req.Op = OpInit
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	defer conn.SetDeadline(time.Time{})
	r, err := startOp(conn, req, 1<<16)
	if err != nil {
		return err
	}
	if !r.OK {
		return refused(r)
	}
	return nil
}
