package proto

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestSandboxHost(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"example.com", "example.com", true},
		{"Example.COM.", "example.com", true},
		{"a-b.c_d.example.co.uk", "a-b.c_d.example.co.uk", true},
		{"xn--bcher-kva.example", "xn--bcher-kva.example", true},
		{"localhost", "", false}, // one label
		{"1.2.3.4", "", false},   // an address
		{"::1", "", false},       // an address
		{"2606:4700::1111", "", false},
		{"a..b", "", false},
		{"-a.com", "", false},
		{"a-.com", "", false},
		{"a.123", "", false}, // the last label is all digits
		{"", "", false},
		{".", "", false},
		{"exa mple.com", "", false},
		{"exa*mple.com", "", false},
		{"é.com", "", false},
		{strings.Repeat("a", 64) + ".com", "", false},
		{strings.Repeat("a.", 127) + "com", "", false}, // 257 characters
	} {
		got, ok := SandboxHost(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("SandboxHost(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestCleanInternetAllow(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want []string
		err  string
	}{
		{nil, nil, ""},
		{[]string{}, nil, ""},
		{[]string{"PyPI.org.", " files.pythonhosted.org "}, []string{"pypi.org", "files.pythonhosted.org"}, ""},
		{[]string{"b.com", "a.com", "B.com"}, []string{"b.com", "a.com"}, ""}, // each once, in order
		{[]string{"*.github.com", "github.com"}, []string{"*.github.com", "github.com"}, ""},
		{[]string{"a.com", "*", "b.com"}, []string{"*"}, ""},
		{[]string{"*.com"}, []string{"*.com"}, ""},
		{[]string{"https://example.com"}, nil, "not a website's name"},
		{[]string{"example.com/path"}, nil, "not a website's name"},
		{[]string{"example.com:443"}, nil, "not a website's name"},
		{[]string{"user@example.com"}, nil, "not a website's name"},
		{[]string{"exa mple.com"}, nil, "not a website's name"},
		{[]string{"1.2.3.4"}, nil, "an IP address"},
		{[]string{"::1"}, nil, "not a website's name"}, // has a colon
		{[]string{"localhost"}, nil, "not a website's name"},
		{[]string{"a.*.com"}, nil, "* may only stand alone"},
		{[]string{"*example.com"}, nil, "* may only stand alone"},
		{[]string{"*."}, nil, "* may only stand alone"},
		{[]string{" * "}, []string{"*"}, ""},
		{[]string{"*.-a.com"}, nil, "not a website's name"},
		{[]string{""}, nil, "not a website's name"},
	} {
		got, err := CleanInternetAllow(c.in)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("CleanInternetAllow(%q): error %v, want one saying %q", c.in, err, c.err)
			}
			continue
		}
		if err != nil || !slices.Equal(got, c.want) || (c.want == nil) != (got == nil) {
			t.Errorf("CleanInternetAllow(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	var many []string
	for i := range InternetMaxAllow + 1 {
		many = append(many, fmt.Sprintf("site%d.example.com", i))
	}
	if _, err := CleanInternetAllow(many); err == nil {
		t.Errorf("CleanInternetAllow took %d names", len(many))
	}
	if got, err := CleanInternetAllow(many[:InternetMaxAllow]); err != nil || len(got) != InternetMaxAllow {
		t.Errorf("CleanInternetAllow(%d names) = %d, %v", InternetMaxAllow, len(got), err)
	}
}

func TestInternetAllows(t *testing.T) {
	allow := []string{"pypi.org", "*.github.com", "*.co.uk"}
	for host, want := range map[string]bool{
		"pypi.org":                  true,
		"www.pypi.org":              false, // a name only
		"api.github.com":            true,
		"a.b.github.com":            true,
		"github.com":                false, // *. is under it, not it
		"evilgithub.com":            false,
		"github.com.evil.org":       false,
		"bbc.co.uk":                 true,
		"files.pythonhosted.org":    false,
		"pypi.org.evil.example.com": false,
	} {
		if got := InternetAllows(allow, host); got != want {
			t.Errorf("InternetAllows(%q) = %v, want %v", host, got, want)
		}
	}
	if !InternetAllows([]string{"*"}, "anything.example") {
		t.Error("* doesn't allow everything")
	}
	if InternetAllows(nil, "example.com") {
		t.Error("an empty list allows something")
	}
}
