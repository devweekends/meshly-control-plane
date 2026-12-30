package labguest

// A sandbox's API keys (decision 0063). The sandbox never holds a key: its
// programs see a placeholder in the key's variable, and its machine's filter
// puts the key in place of the placeholder in the calls it makes to the
// key's websites. To read those calls, the filter answers them with a
// certificate of its own, signed by its machine's certificate authority.
//
// An init for a sandbox with keys carries that authority (Request.CA) and
// the placeholders (Request.Env). The guest agent puts the authority in the
// sandbox's trust store, the files most programs read for the authorities
// they trust, and writes the variables down (sandbox.env); every run, exec
// and shell from then on gets them (asUser), and a run's own variables win.
// Programs that bring their own list of authorities are told of the files
// too: Python's requests and httpx, Node, Deno.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// SandboxEnv is in every guest agent whose init takes a certificate
// authority and variables; the host's agent looks for it (HasSandboxEnv)
// before it says its machine can add sandboxes' API keys.
const SandboxEnv = "labguest/sandbox-env/v1"

// HasSandboxEnv reports whether a guest agent's program takes a CA and
// variables in its init.
func HasSandboxEnv(program []byte) bool {
	return strings.Contains(string(program), SandboxEnv)
}

// envRoot is the machine's root: a test's own folder in tests.
var envRoot = "/"

const (
	envFile   = "etc/meshly/sandbox.env"                             // the variables, one KEY=value a line
	caFile    = "usr/local/share/ca-certificates/meshly-sandbox.crt" // the authority alone
	caBegin   = "# Meshly sandbox CA (decision 0063): begin"
	caEnd     = "# Meshly sandbox CA (decision 0063): end"
	maxEnv    = 64
	maxEnvLen = 16 << 10
)

// caBundles are the files a distribution keeps its trusted authorities in,
// all of them in one: Debian and Ubuntu, Fedora and its kin, Alpine.
var caBundles = []string{"etc/ssl/certs/ca-certificates.crt", "etc/pki/tls/certs/ca-bundle.crt", "etc/ssl/cert.pem"}

// writeSandboxEnv puts ca, when given, in the sandbox's trust store, and
// writes env, with the variables that point programs at the store, down for
// every later process. Run again (a paused sandbox that resumed), it
// replaces what it wrote before.
func writeSandboxEnv(env map[string]string, ca string) error {
	if len(env) > maxEnv {
		return errors.New("too many variables")
	}
	vars := map[string]string{}
	for k, v := range env {
		if !envName(k) || strings.ContainsAny(v, "\r\n\x00") || len(v) > maxEnvLen {
			return errors.New("not an environment variable: " + strconv.Quote(k))
		}
		vars[k] = v
	}
	if ca != "" {
		if !strings.HasPrefix(strings.TrimSpace(ca), "-----BEGIN CERTIFICATE-----") || len(ca) > 16<<10 {
			return errors.New("the certificate authority is not one PEM certificate")
		}
		own := filepath.Join(envRoot, caFile)
		if err := writeFile(own, []byte(strings.TrimSpace(ca)+"\n"), 0o644); err != nil {
			return err
		}
		bundle := ""
		for _, b := range trustBundles() {
			if err := addToBundle(b, ca); err != nil {
				return err
			}
			if bundle == "" {
				bundle = b
			}
		}
		// A list of its own replaces the program's: only one that has every
		// public authority too will do, so only the distribution's bundle.
		if bundle != "" {
			for _, k := range []string{"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"} {
				vars[k] = bundle
			}
		}
		// These add to the program's own list.
		vars["NODE_EXTRA_CA_CERTS"] = own
		vars["DENO_CERT"] = own
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + vars[k] + "\n")
	}
	return writeFile(filepath.Join(envRoot, envFile), []byte(b.String()), 0o644)
}

// sandboxEnv is the variables writeSandboxEnv wrote down, as KEY=value;
// none outside a sandbox with keys.
func sandboxEnv() []string {
	return readEnvFile(envFile, nil)
}

// imageEnvFile is the variables the machine's image set (its Dockerfile's
// ENV, decision 0065), written into its disk by the host's agent when it
// made the template: runs get them as a container of the image would, before
// a sandbox's own (sandboxEnv) and a run's.
const imageEnvFile = "etc/meshly/image.env"

// imageEnv is the image's variables, but those that name the user a run is
// for: asUser sets them.
func imageEnv() []string {
	return readEnvFile(imageEnvFile, []string{"HOME", "USER", "LOGNAME"})
}

// mergeEnv is base with each of more's variables set in turn: one of each
// name, where it first was, with the last value given (so a run's own,
// setEnv, replaces the one that counts).
func mergeEnv(base []string, more ...[]string) []string {
	out := slices.Clone(base)
	at := map[string]int{}
	for i, kv := range out {
		k, _, _ := strings.Cut(kv, "=")
		at[k] = i
	}
	for _, list := range more {
		for _, kv := range list {
			k, _, _ := strings.Cut(kv, "=")
			if i, ok := at[k]; ok {
				out[i] = kv
				continue
			}
			at[k] = len(out)
			out = append(out, kv)
		}
	}
	return out
}

// readEnvFile is a file's KEY=value lines, those whose name is a variable's
// and not in skip.
func readEnvFile(name string, skip []string) []string {
	b, err := os.ReadFile(filepath.Join(envRoot, name))
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		if k, _, ok := strings.Cut(line, "="); ok && envName(k) && !slices.Contains(skip, k) {
			out = append(out, line)
		}
	}
	return out
}

func envName(k string) bool {
	if k == "" || len(k) > 128 {
		return false
	}
	for i, r := range k {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// trustBundles are the distribution's bundles that are there, each once
// (Alpine's cert.pem is a link to its ca-certificates.crt).
func trustBundles() []string {
	var out []string
	seen := map[string]bool{}
	for _, b := range caBundles {
		p, err := filepath.EvalSymlinks(filepath.Join(envRoot, b))
		if err != nil || seen[p] {
			continue
		}
		if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// addToBundle puts ca at the end of a bundle, in place of one it put there
// before.
func addToBundle(path, ca string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if i := bytes.Index(b, []byte(caBegin)); i >= 0 {
		rest := b[i:]
		if j := bytes.Index(rest, []byte(caEnd)); j >= 0 {
			b = append(b[:i:i], rest[j+len(caEnd):]...)
		} else {
			b = b[:i]
		}
		b = bytes.TrimRight(b, "\n")
		if len(b) > 0 {
			b = append(b, '\n')
		}
	}
	if len(b) > 0 && b[len(b)-1] != '\n' {
		b = append(b, '\n')
	}
	b = append(b, caBegin+"\n"+strings.TrimSpace(ca)+"\n"+caEnd+"\n"...)
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	return writeFile(path, b, st.Mode().Perm())
}

// writeFile writes a file whole: aside first, then renamed over the old one.
func writeFile(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".meshly-new"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
