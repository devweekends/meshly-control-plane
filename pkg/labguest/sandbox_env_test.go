package labguest

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const testCA = "-----BEGIN CERTIFICATE-----\nMIIBfake\n-----END CERTIFICATE-----\n"

// inRoot points the guest agent's files at a folder of the test's own.
func inRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	old := envRoot
	envRoot = root
	t.Cleanup(func() { envRoot = old })
	return root
}

func TestSandboxEnvPutsTheCAInTheBundleOnce(t *testing.T) {
	root := inRoot(t)
	bundle := filepath.Join(root, "etc/ssl/certs/ca-certificates.crt")
	os.MkdirAll(filepath.Dir(bundle), 0o755)
	public := "-----BEGIN CERTIFICATE-----\nPUBLIC\n-----END CERTIFICATE-----" // no newline at the end
	os.WriteFile(bundle, []byte(public), 0o644)
	env := map[string]string{"OPENAI_API_KEY": "meshly-secret-abc"}
	for range 2 { // a resumed sandbox's init again
		if err := writeSandboxEnv(env, testCA); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(bundle)
	got := string(b)
	if !strings.HasPrefix(got, public+"\n") || strings.Count(got, caBegin) != 1 || strings.Count(got, "MIIBfake") != 1 || !strings.HasSuffix(got, caEnd+"\n") {
		t.Errorf("the bundle:\n%s", got)
	}
	own, _ := os.ReadFile(filepath.Join(root, caFile))
	if string(own) != testCA {
		t.Errorf("the CA's own file: %q", own)
	}
	vars := sandboxEnv()
	for _, want := range []string{"OPENAI_API_KEY=meshly-secret-abc", "SSL_CERT_FILE=" + bundle, "REQUESTS_CA_BUNDLE=" + bundle,
		"NODE_EXTRA_CA_CERTS=" + filepath.Join(root, caFile)} {
		if !slices.Contains(vars, want) {
			t.Errorf("the variables %q lack %q", vars, want)
		}
	}
	// A new CA (the machine's changed) takes the old one's place.
	if err := writeSandboxEnv(env, strings.Replace(testCA, "MIIBfake", "MIIBnew", 1)); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(bundle)
	if got := string(b); strings.Contains(got, "MIIBfake") || strings.Count(got, "MIIBnew") != 1 || !strings.HasPrefix(got, public+"\n") {
		t.Errorf("the bundle after a new CA:\n%s", got)
	}
}

func TestSandboxEnvWithoutABundle(t *testing.T) {
	root := inRoot(t)
	if err := writeSandboxEnv(map[string]string{"K": "v"}, testCA); err != nil {
		t.Fatal(err)
	}
	vars := sandboxEnv()
	for _, v := range vars {
		// Pointing requests at a list with only this CA would break every other website.
		if strings.HasPrefix(v, "SSL_CERT_FILE=") || strings.HasPrefix(v, "REQUESTS_CA_BUNDLE=") {
			t.Errorf("with no bundle, %s", v)
		}
	}
	if !slices.Contains(vars, "NODE_EXTRA_CA_CERTS="+filepath.Join(root, caFile)) || !slices.Contains(vars, "K=v") {
		t.Errorf("the variables: %q", vars)
	}
}

func TestSandboxEnvFollowsALinkedBundleOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links")
	}
	root := inRoot(t)
	real := filepath.Join(root, "etc/ssl/certs/ca-certificates.crt")
	os.MkdirAll(filepath.Dir(real), 0o755)
	os.WriteFile(real, []byte("PUBLIC\n"), 0o644)
	os.Symlink("certs/ca-certificates.crt", filepath.Join(root, "etc/ssl/cert.pem")) // Alpine
	if err := writeSandboxEnv(nil, testCA); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(real)
	if strings.Count(string(b), caBegin) != 1 {
		t.Errorf("the bundle:\n%s", b)
	}
	if fi, err := os.Lstat(filepath.Join(root, "etc/ssl/cert.pem")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v", err)
	}
}

func TestSandboxEnvRefusesBadInput(t *testing.T) {
	inRoot(t)
	for _, c := range []struct {
		env map[string]string
		ca  string
	}{
		{map[string]string{"A=B": "x"}, ""},
		{map[string]string{"1A": "x"}, ""},
		{map[string]string{"A": "two\nlines"}, ""},
		{nil, "not a certificate"},
	} {
		if err := writeSandboxEnv(c.env, c.ca); err == nil {
			t.Errorf("writeSandboxEnv(%q, %q) took it", c.env, c.ca)
		}
	}
	if vars := sandboxEnv(); len(vars) != 0 {
		t.Errorf("after refusals, the variables: %q", vars)
	}
}

func TestRunsGetTheSandboxEnv(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("runs are Linux's")
	}
	inRoot(t)
	if err := writeSandboxEnv(map[string]string{"OPENAI_API_KEY": "meshly-secret-abc", "MINE": "theirs"}, ""); err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("env")
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	if err := asUser(cmd, me.Username); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cmd.Env, "OPENAI_API_KEY=meshly-secret-abc") {
		t.Errorf("a run's variables: %q", cmd.Env)
	}
	// A run's own variables win (serveRun sets them after).
	if got := setEnv(cmd.Env, "MINE", "mine"); !slices.Contains(got, "MINE=mine") || slices.Contains(got, "MINE=theirs") {
		t.Errorf("a run's own variable: %q", got)
	}
}

func TestPongSaysItTakesKeys(t *testing.T) {
	if p := pong(); p.Env != SandboxEnv || !HasSandboxEnv([]byte("x"+SandboxEnv+"y")) {
		t.Errorf("pong %+v", p)
	}
}
