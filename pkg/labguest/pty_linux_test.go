package labguest

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/tunnel"
)

func TestPTYRunsAShellWithResizeAndExit(t *testing.T) {
	conn := serve(t)
	if err := OpenPTY(conn, Request{Cols: 100, Rows: 30}); err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	tunnel.WriteFrame(conn, proto.TermData, []byte("echo pty-$((6*7)); stty size\n"))
	var out strings.Builder
	resized := false
	for {
		typ, payload, err := tunnel.ReadFrame(conn)
		if err != nil {
			t.Fatalf("%v; output %q", err, out.String())
		}
		switch typ {
		case proto.TermData:
			out.Write(payload)
			if !resized && strings.Contains(out.String(), "pty-42") && strings.Contains(out.String(), "30 100") {
				size, _ := json.Marshal(tunnel.Size{Cols: 120, Rows: 40})
				tunnel.WriteFrame(conn, proto.TermResize, size)
				tunnel.WriteFrame(conn, proto.TermData, []byte("stty size; exit 7\n"))
				resized = true
			}
		case proto.TermExit:
			var e struct{ Code int }
			json.Unmarshal(payload, &e)
			if e.Code != 7 || !strings.Contains(out.String(), "40 120") {
				t.Fatalf("exit %d; output %q", e.Code, out.String())
			}
			return
		}
	}
}
