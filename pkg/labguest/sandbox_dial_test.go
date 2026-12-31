package labguest

import (
	"bufio"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
)

// echoOn listens on the loopback and answers each line with "got " and it.
func echoOn(t *testing.T, network, addr string) int {
	t.Helper()
	l, err := net.Listen(network, addr)
	if err != nil {
		t.Skipf("no %s loopback here: %v", network, err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				in := bufio.NewReader(c)
				for {
					line, err := in.ReadString('\n')
					if err != nil {
						return
					}
					io.WriteString(c, "got "+line)
				}
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func TestDialCarriesBytesBothWays(t *testing.T) {
	port := echoOn(t, "tcp4", "127.0.0.1:0")
	conn := serve(t)
	if err := Dial(conn, port); err != nil {
		t.Fatal(err)
	}
	in := bufio.NewReader(conn)
	for _, msg := range []string{"one\n", "two\n"} {
		io.WriteString(conn, msg)
		if got, err := in.ReadString('\n'); err != nil || got != "got "+msg {
			t.Fatalf("got %q, %v", got, err)
		}
	}
}

func TestDialReachesAProgramOnlyOnIPv6Loopback(t *testing.T) {
	port := echoOn(t, "tcp6", "[::1]:0")
	conn := serve(t)
	if err := Dial(conn, port); err != nil {
		t.Fatal(err)
	}
	io.WriteString(conn, "six\n")
	if got, err := bufio.NewReader(conn).ReadString('\n'); err != nil || got != "got six\n" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// Bytes sent right behind the request line, before the reply, still reach
// the program: the guest's reader of the line passes them on.
func TestDialKeepsBytesSentWithTheRequest(t *testing.T) {
	port := echoOn(t, "tcp4", "127.0.0.1:0")
	conn := serve(t)
	go io.WriteString(conn, `{"op":"dial","port":`+strconv.Itoa(port)+"}\nearly\n")
	in := bufio.NewReader(conn)
	if line, err := in.ReadString('\n'); err != nil || !strings.Contains(line, `"ok":true`) {
		t.Fatalf("reply %q, %v", line, err)
	}
	if got, err := in.ReadString('\n'); err != nil || got != "got early\n" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestDialSaysWhenNothingAnswers(t *testing.T) {
	l, _ := net.Listen("tcp4", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	err := Dial(serve(t), port)
	var re *ReplyError
	if !errors.As(err, &re) || re.Reply.Code != "refused" || !strings.HasPrefix(re.Reply.Error, "nothing answers on port") {
		t.Fatalf("got %v", err)
	}
}

func TestDialRefusesABadPort(t *testing.T) {
	for _, p := range []int{0, -1, 70000} {
		var re *ReplyError
		if err := Dial(serve(t), p); !errors.As(err, &re) || re.Reply.Code != "invalid" {
			t.Fatalf("port %d: got %v", p, err)
		}
	}
}

func TestPongSaysItDials(t *testing.T) {
	p, err := Ping(serve(t))
	if err != nil || p.Dial != SandboxDial || !HasSandboxDial([]byte("x"+SandboxDial+"y")) || HasSandboxDial([]byte(SandboxNet)) {
		t.Fatalf("got %+v, %v", p, err)
	}
}
