//go:build linux

package labguest

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type output struct {
	mu             sync.Mutex
	stdout, stderr bytes.Buffer
	frames         int
}

func (o *output) add(stream byte, p []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.frames++
	if stream == FrameStderr {
		o.stderr.Write(p)
	} else {
		o.stdout.Write(p)
	}
	return nil
}

func TestRunStreamsBothOutputsAndTheExitCode(t *testing.T) {
	var out output
	res, err := Run(serve(t), Request{Script: "echo one; echo two >&2; printf three; exit 7"}, nil, out.add)
	if err != nil || res.ExitCode != 7 || res.TimedOut {
		t.Fatalf("run: %+v, %v", res, err)
	}
	if out.stdout.String() != "one\nthree" || out.stderr.String() != "two\n" {
		t.Fatalf("stdout %q, stderr %q", out.stdout.String(), out.stderr.String())
	}
}

func TestRunOutputComesAsItIsWritten(t *testing.T) {
	conn := serve(t)
	first := make(chan time.Time, 1)
	start := time.Now()
	res, err := Run(conn, Request{Script: "echo early; sleep 1.5; echo late"}, nil, func(_ byte, p []byte) error {
		if strings.Contains(string(p), "early") {
			first <- time.Now()
		}
		return nil
	})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("run: %+v, %v", res, err)
	}
	if at := (<-first).Sub(start); at > time.Second {
		t.Fatalf("the first line came after %s, at the end instead of when it was written", at)
	}
}

func TestRunArgsEnvDirAndStdin(t *testing.T) {
	dir := t.TempDir()
	var out output
	res, err := Run(serve(t), Request{Args: []string{"bash", "-c", `pwd; echo "$GREETING $WHO"; cat`}, Dir: dir,
		Env: map[string]string{"GREETING": "hello", "WHO": "sandbox"}}, strings.NewReader("from stdin\n"), out.add)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("run: %+v, %v (stderr %q)", res, err, out.stderr.String())
	}
	if want := dir + "\nhello sandbox\nfrom stdin\n"; out.stdout.String() != want {
		t.Fatalf("got %q, want %q", out.stdout.String(), want)
	}
}

func TestRunWithoutStdinReadsNothing(t *testing.T) {
	var out output
	res, err := Run(serve(t), Request{Script: "cat; echo done"}, nil, out.add)
	if err != nil || res.ExitCode != 0 || out.stdout.String() != "done\n" {
		t.Fatalf("run: %+v, %v, %q", res, err, out.stdout.String())
	}
}

func TestRunStopsAtItsTimeLimit(t *testing.T) {
	var out output
	res, err := Run(serve(t), Request{Script: "echo started; sleep 30", Timeout: 1}, nil, out.add)
	if err != nil || !res.TimedOut || res.ExitCode != -1 || res.DurationMS > 5000 || out.stdout.String() != "started\n" {
		t.Fatalf("run: %+v, %v, %q", res, err, out.stdout.String())
	}
}

func TestRunEndsWhenTheHostHangsUp(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "still-running")
	conn := serve(t)
	errStop := errors.New("enough")
	_, err := Run(conn, Request{Script: "echo go; sleep 2; touch " + mark}, nil, func(byte, []byte) error { return errStop })
	if !errors.Is(err, errStop) {
		t.Fatalf("run: %v", err)
	}
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the run went on after the host hung up")
	}
}

func TestRunSignal(t *testing.T) {
	host := serve(t)
	got := make(chan struct{}, 1)
	done := make(chan RunResult, 1)
	go func() {
		res, _ := Run(host, Request{Script: "echo ready; sleep 30"}, nil, func(byte, []byte) error {
			select {
			case got <- struct{}{}:
			default:
			}
			return nil
		})
		done <- res
	}()
	<-got
	if err := Signal(host, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		if res.ExitCode != 128+int(syscall.SIGTERM) {
			t.Fatalf("got %+v", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the signal did not end the run")
	}
}

func TestRunRefusesNothingToRunAndBadEnv(t *testing.T) {
	var re *ReplyError
	if _, err := Run(serve(t), Request{}, nil, nil); !errors.As(err, &re) || re.Reply.Code != "invalid" {
		t.Fatalf("nothing to run: %v", err)
	}
	if _, err := Run(serve(t), Request{Script: "true", Env: map[string]string{"A=B": "c"}}, nil, nil); !errors.As(err, &re) || re.Reply.Code != "invalid" {
		t.Fatalf("a bad variable: %v", err)
	}
	if _, err := Run(serve(t), Request{Args: []string{"/no/such/program"}}, nil, nil); !errors.As(err, &re) || re.Reply.Code != "failed" {
		t.Fatalf("no such program: %v", err)
	}
}

func TestWriteReadAndList(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deep", "er", "sales.csv")
	body := bytes.Repeat([]byte("month,total\njan,10\n"), 20000) // 380 KB: more than one buffer
	r, err := WriteFile(serve(t), path, 0o600, "", int64(len(body)), bytes.NewReader(body))
	if err != nil || r.Size != int64(len(body)) {
		t.Fatalf("write: %+v, %v", r, err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("written file: %v, %v", st, err)
	}
	conn := serve(t)
	r, err = ReadFile(conn, path)
	if err != nil || r.Size != int64(len(body)) || r.Mode != 0o600 {
		t.Fatalf("read: %+v, %v", r, err)
	}
	got, err := io.ReadAll(io.LimitReader(conn, r.Size))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("read %d bytes, %v", len(got), err)
	}
	// Writing again replaces it whole.
	if _, err := WriteFile(serve(t), path, 0, "", 3, strings.NewReader("new")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "new" {
		t.Fatalf("after the second write: %q", b)
	}
	os.Mkdir(filepath.Join(dir, "deep", "sub"), 0o755)
	os.Symlink("er", filepath.Join(dir, "deep", "link"))
	l, err := List(serve(t), filepath.Join(dir, "deep"))
	if err != nil || len(l.Entries) != 3 {
		t.Fatalf("list: %+v, %v", l, err)
	}
	types := map[string]string{}
	for _, e := range l.Entries {
		types[e.Name] = e.Type
	}
	if types["er"] != "dir" || types["sub"] != "dir" || types["link"] != "link" {
		t.Fatalf("entries: %+v", l.Entries)
	}
	l, err = List(serve(t), filepath.Join(dir, "deep", "er"))
	if err != nil || len(l.Entries) != 1 || l.Entries[0].Name != "sales.csv" || l.Entries[0].Type != "file" || l.Entries[0].Size != 3 {
		t.Fatalf("list of a folder with a file: %+v, %v", l, err)
	}
	// No temporary file is left behind.
	if des, _ := os.ReadDir(filepath.Dir(path)); len(des) != 1 {
		t.Fatalf("left in the folder: %v", des)
	}
}

func TestFileErrors(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a-file"), []byte("x"), 0o644)
	code := func(err error) string {
		var re *ReplyError
		if errors.As(err, &re) {
			return re.Reply.Code
		}
		return "no reply: " + errString(err)
	}
	if _, err := ReadFile(serve(t), filepath.Join(dir, "missing")); code(err) != "not_found" {
		t.Fatalf("read a missing file: %v", err)
	}
	if _, err := ReadFile(serve(t), dir); code(err) != "is_dir" {
		t.Fatalf("read a folder: %v", err)
	}
	if _, err := ReadFile(serve(t), "relative/path"); code(err) != "invalid" {
		t.Fatalf("read a relative path: %v", err)
	}
	if _, err := List(serve(t), filepath.Join(dir, "a-file")); code(err) != "not_dir" {
		t.Fatalf("list a file: %v", err)
	}
	if _, err := List(serve(t), filepath.Join(dir, "missing")); code(err) != "not_found" {
		t.Fatalf("list a missing folder: %v", err)
	}
	// A failed write still reads every byte, so its answer comes back.
	if _, err := WriteFile(serve(t), dir, 0, "", 5, strings.NewReader("12345")); code(err) != "is_dir" {
		t.Fatalf("write over a folder: %v", err)
	}
	if _, err := WriteFile(serve(t), filepath.Join(dir, "a-file", "under"), 0, "", 2, strings.NewReader("hi")); code(err) != "not_dir" {
		t.Fatalf("write under a file: %v", err)
	}
	// The connection is still usable after each: the answers came after the bytes.
	if _, err := WriteFile(serve(t), filepath.Join(dir, "ok"), 0, "", 2, strings.NewReader("hi")); err != nil {
		t.Fatal(err)
	}
}

func errString(err error) string {
	if err == nil {
		return "nil"
	}
	return err.Error()
}

func TestGuestCarriesTheSandboxMark(t *testing.T) {
	if p, err := Ping(serve(t)); err != nil || p.Ops != SandboxOps {
		t.Fatalf("pong: %+v, %v", p, err)
	}
	self, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	if !HasSandboxOps(self) || HasSandboxOps([]byte("an older guest agent")) {
		t.Fatal("HasSandboxOps")
	}
}

func TestInitMakesTheWorkFolderAndSaysWhatFailed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root this would set this machine's clock and name")
	}
	conn := serve(t)
	err := Init(conn, Request{UnixMS: time.Now().UnixMilli(), Hostname: "sandbox", Seed: []byte("0123456789abcdef")})
	var re *ReplyError
	if !errors.As(err, &re) || !strings.Contains(re.Reply.Error, "the clock") {
		t.Fatalf("init as a plain user: %v", err)
	}
}
