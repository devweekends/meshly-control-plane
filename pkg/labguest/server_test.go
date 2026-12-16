package labguest

import (
	"net"
	"strings"
	"testing"
	"time"
)

func TestRunExecReturnsCodeAndOutput(t *testing.T) {
	r := RunExec(Request{Script: "echo out; echo err >&2; exit 3"})
	if r.ExitCode != 3 || r.TimedOut || r.Output != "out\nerr\n" {
		t.Fatalf("got %+v", r)
	}
}

func TestRunExecStopsAtTheTimeLimit(t *testing.T) {
	r := RunExec(Request{Script: "sleep 20", Timeout: 1})
	if !r.TimedOut || r.ExitCode != -1 || r.DurationMS > 5000 {
		t.Fatalf("got %+v", r)
	}
}

func TestRunExecKeepsTheEndOfLongOutput(t *testing.T) {
	r := RunExec(Request{Script: `head -c 10000 /dev/zero | tr '\0' a; printf END`})
	if len(r.Output) != MaxOutput || !strings.HasSuffix(r.Output, "aEND") {
		t.Fatalf("got %d bytes ending %q", len(r.Output), r.Output[max(0, len(r.Output)-8):])
	}
}

func TestRunExecDoesNotWaitForBackgroundPrograms(t *testing.T) {
	r := RunExec(Request{Script: "sleep 20 & echo started"})
	if r.ExitCode != 0 || strings.TrimSpace(r.Output) != "started" || r.DurationMS > 3000 {
		t.Fatalf("got %+v", r)
	}
}

func TestRunExecUnknownUser(t *testing.T) {
	r := RunExec(Request{Script: "true", User: "no-such-user-here"})
	if r.ExitCode != -1 || r.Error == "" {
		t.Fatalf("got %+v", r)
	}
}

func serve(t *testing.T) net.Conn {
	t.Helper()
	host, guest := net.Pipe()
	go Serve(guest)
	host.SetDeadline(time.Now().Add(30 * time.Second))
	t.Cleanup(func() { host.Close() })
	return host
}

func TestServeExecAndPing(t *testing.T) {
	r, err := Exec(serve(t), Request{Script: "echo hi; exit 4"})
	if err != nil || r.ExitCode != 4 || r.Output != "hi\n" {
		t.Fatalf("exec: %+v, %v", r, err)
	}
	if p, err := Ping(serve(t)); err != nil || !p.OK {
		t.Fatalf("ping: %+v, %v", p, err)
	}
}

func TestServeRefusesAnUnknownOp(t *testing.T) {
	conn := serve(t)
	var r PTYReply
	if err := call(conn, Request{Op: "reboot"}, &r); err != nil || r.OK || !strings.Contains(r.Error, "unknown op") {
		t.Fatalf("got %+v, %v", r, err)
	}
}
