//go:build linux

package labguest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteResolvConfReplacesALinkInsteadOfFollowingIt(t *testing.T) {
	etc, elsewhere := t.TempDir(), t.TempDir()
	target := filepath.Join(elsewhere, "stub-resolv.conf")
	if err := os.WriteFile(target, []byte("nameserver 127.0.0.53\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(etc, "resolv.conf")); err != nil {
		t.Fatal(err)
	}
	if err := writeResolvConf(etc, "nameserver 10.66.0.1\n"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(etc, "resolv.conf"))
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || fi.Mode().Perm() != 0o644 {
		t.Fatalf("resolv.conf: %v, %v", fi.Mode(), err)
	}
	if b, _ := os.ReadFile(filepath.Join(etc, "resolv.conf")); string(b) != "nameserver 10.66.0.1\n" {
		t.Fatalf("resolv.conf holds %q", b)
	}
	if b, _ := os.ReadFile(target); string(b) != "nameserver 127.0.0.53\n" {
		t.Fatalf("the link's target was changed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(etc, ".resolv.conf.labguest")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the temporary file stayed: %v", err)
	}
	// Again: the same, nothing left over.
	if err := writeResolvConf(etc, "nameserver 10.66.0.1\n"); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(etc); len(ents) != 1 {
		t.Fatalf("etc holds %d files", len(ents))
	}
}

func TestNetOpRefusesBadSettingsAndAMissingCard(t *testing.T) {
	conn := serve(t)
	var re *ReplyError
	err := SetNet(conn, NetConfig{Iface: "eth0", Address: "10.66.0.2/24", DNS: "8.8.8.8"})
	if !errors.As(err, &re) || re.Reply.Code != "invalid" {
		t.Fatalf("a name server off the card's network: %v", err)
	}
	// A card this machine doesn't have: refused before resolv.conf is touched.
	err = SetNet(serve(t), NetConfig{Iface: "ccnope0", Address: "10.66.0.2/24", DNS: "10.66.0.1"})
	if !errors.As(err, &re) || re.Reply.Code != "failed" {
		t.Fatalf("a missing card: %v", err)
	}
}

func TestPongSaysItAnswersTheNetOp(t *testing.T) {
	p, err := Ping(serve(t))
	if err != nil || p.Net != SandboxNet {
		t.Fatalf("pong: %+v, %v", p, err)
	}
	self, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	if !HasSandboxNet(self) {
		t.Fatal("this guest agent's program doesn't carry " + SandboxNet)
	}
	if !strings.HasPrefix(SandboxNet, "labguest/") {
		t.Fatal(SandboxNet)
	}
}
