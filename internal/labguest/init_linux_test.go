package labguest

import (
	"strings"
	"testing"
)

func TestHostsFile(t *testing.T) {
	if got := hostsFile("box", ""); !strings.Contains(got, "127.0.0.1 localhost\n") || !strings.HasSuffix(got, "127.0.1.1 box\n") {
		t.Fatalf("one machine: %q", got)
	}
	got := hostsFile("web1", "control@10.66.0.2,web1@10.66.0.3")
	if strings.Contains(got, "127.0.1.1") || !strings.Contains(got, "10.66.0.2 control\n") || !strings.Contains(got, "10.66.0.3 web1\n") {
		t.Fatalf("a lab with more machines: %q", got)
	}
}
