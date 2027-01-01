package cp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

func TestSandboxSecrets(t *testing.T) {
	s, base := newTestServer(t)
	sandboxRegistry(t, s)
	alice, bob := newWeb(t, base), newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	signup(t, bob, "bob@example.com", roleConsumer, "")
	var k, bk sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &k)
	bob.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "bob's"}, &bk)
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted)
VALUES ('m-sb', 'trusted-1', 'x', 4000, 8192, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	checkIn := func(internet, secrets bool) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		req := &proto.SyncRequest{Host: proto.HostReport{Labs: true, Arch: "amd64", AgentVersion: "v0.2.1", Sandboxes: true, SandboxInternet: internet, SandboxSecrets: secrets, SandboxEgress: internet}}
		if _, _, err := recordCheckIn(tx, "m-sb", req, "", nowMS()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	checkIn(false, true) // keys need the internet: not counted
	var can bool
	if s.db.QueryRow(`SELECT sandbox_secrets FROM machines WHERE id = 'm-sb'`).Scan(&can); can {
		t.Fatal("a machine without the internet adds keys")
	}
	checkIn(true, false)

	const plain = "sk-live-alice-0123456789"
	var e labErr
	put := func(key, name string, body any, out any) int {
		t.Helper()
		return sbCall(t, base, key, "PUT", "/sandbox/v1/secrets/"+name, body, out)
	}
	if c := put("", "OPENAI_API_KEY", map[string]any{"value": plain, "hosts": []string{"api.openai.com"}}, &e); c != 401 {
		t.Fatalf("without a key: %d", c)
	}
	for _, bad := range []struct {
		name string
		body map[string]any
	}{
		{"1A", map[string]any{"value": "x", "hosts": []string{"api.openai.com"}}},
		{"PATH", map[string]any{"value": "x", "hosts": []string{"api.openai.com"}}},
		{"SSL_CERT_FILE", map[string]any{"value": "x", "hosts": []string{"api.openai.com"}}},
		{"NEW", map[string]any{"value": "x"}},                                        // a new key needs its hosts
		{"NEW", map[string]any{"hosts": []string{"api.openai.com"}}},                 // and its value
		{"NEW", map[string]any{"value": "x", "hosts": []string{"*"}}},                // never any website
		{"NEW", map[string]any{"value": "x", "hosts": []string{"cc.test"}}},          // nor the platform's own
		{"NEW", map[string]any{"value": "x", "hosts": []string{"https://a.com/v1"}}}, // a name, not a URL
		{"NEW", map[string]any{"value": "two\nlines", "hosts": []string{"api.openai.com"}}},
		{"NEW", map[string]any{"value": "", "hosts": []string{"api.openai.com"}}},
	} {
		if c := put(k.Key, bad.name, bad.body, &e); c != 400 || e.Code != "invalid_request" {
			t.Errorf("%s %v: %d %+v", bad.name, bad.body, c, e)
		}
	}

	// A key: its value is never shown again, and is kept sealed.
	raw := func(method, path string, body any) (int, string) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, base+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+k.Key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(out)
	}
	c, body := raw("PUT", "/sandbox/v1/secrets/OPENAI_API_KEY", map[string]any{"value": plain, "hosts": []string{"API.openai.com"}})
	var v sandboxSecretView
	json.Unmarshal([]byte(body), &v)
	if c != 201 || strings.Contains(body, plain) || v.Name != "OPENAI_API_KEY" || !slices.Equal(v.Hosts, []string{"api.openai.com"}) {
		t.Fatalf("add a key: %d %s", c, body)
	}
	var sealed string
	s.db.QueryRow(`SELECT value FROM sandbox_secrets WHERE name = 'OPENAI_API_KEY'`).Scan(&sealed)
	if !strings.HasPrefix(sealed, sealedPrefix) || strings.Contains(sealed, plain) {
		t.Fatalf("kept as %q", sealed)
	}
	if c, body := raw("GET", "/sandbox/v1/secrets", nil); c != 200 || strings.Contains(body, plain) || !strings.Contains(body, `"OPENAI_API_KEY"`) {
		t.Fatalf("the list: %d %s", c, body)
	}
	var list struct {
		Secrets []sandboxSecretView `json:"secrets"`
	}
	if sbCall(t, base, bk.Key, "GET", "/sandbox/v1/secrets", nil, &list); len(list.Secrets) != 0 {
		t.Fatalf("bob sees alice's keys: %+v", list)
	}
	if c := sbCall(t, base, bk.Key, "DELETE", "/sandbox/v1/secrets/OPENAI_API_KEY", nil, &e); c != 404 {
		t.Fatalf("bob deletes alice's key: %d", c)
	}

	sandboxGateway(t, base, alice) // a sandbox's internet goes through one (decision 0081)
	// A sandbox with a key nobody kept, then with one, before any machine adds keys.
	create := func(key string, body map[string]any, out any) int {
		t.Helper()
		return sbCall(t, base, key, "POST", "/sandbox/v1/sandboxes", body, out)
	}
	if c := create(k.Key, map[string]any{"secrets": []string{"NOPE"}}, &e); c != 400 || e.Field != "secrets" || !strings.Contains(e.Error, "NOPE") {
		t.Fatalf("a key nobody kept: %d %+v", c, e)
	}
	if c := create(bk.Key, map[string]any{"secrets": []string{"OPENAI_API_KEY"}}, &e); c != 400 || e.Field != "secrets" {
		t.Fatalf("bob uses alice's key: %d %+v", c, e)
	}
	if c := create(k.Key, map[string]any{"secrets": []string{"OPENAI_API_KEY"}}, &e); c != 503 || e.Code != "no_capacity" || !strings.Contains(e.Error, "API keys") {
		t.Fatalf("no machine adds keys: %d %+v", c, e)
	}
	checkIn(true, true)
	var info struct {
		Secrets        bool `json:"secrets"`
		SecretMachines int  `json:"secret_machines"`
	}
	if alice.do("GET", "/api/v1/sandbox-info", nil, &info); !info.Secrets || info.SecretMachines != 1 {
		t.Fatalf("sandbox info: %+v", info)
	}

	var sb, sb2 sandboxView
	if c := create(k.Key, map[string]any{"secrets": []string{"OPENAI_API_KEY", "OPENAI_API_KEY"}, "internet": false}, &sb); c != 201 ||
		!slices.Equal(sb.Secrets, []string{"OPENAI_API_KEY"}) || sb.Internet != nil {
		t.Fatalf("create with a key: %d %+v", c, sb)
	}
	if c := create(k.Key, map[string]any{"secrets": []string{"OPENAI_API_KEY"}, "internet": map[string]any{"allow": []string{"pypi.org"}}}, &sb2); c != 201 {
		t.Fatalf("create with a key and a list: %d %+v", c, sb2)
	}
	s.placeLabs()
	labOf := func(id string) proto.LabSpec {
		t.Helper()
		want, err := s.desiredLabs("m-sb")
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range want {
			if l.ID == id {
				return l
			}
		}
		t.Fatalf("%s isn't among its machine's labs", id)
		return proto.LabSpec{}
	}
	l := labOf(sb.ID)
	if len(l.Secrets) != 1 || l.Secrets[0].Value != plain || l.Secrets[0].Name != "OPENAI_API_KEY" ||
		!strings.HasPrefix(l.Secrets[0].Placeholder, "meshly-secret-") || len(l.Secrets[0].Placeholder) != len("meshly-secret-")+32 ||
		!slices.Equal(l.Secrets[0].Hosts, []string{"api.openai.com"}) || l.Internet == nil || !slices.Equal(l.Internet.Allow, []string{"api.openai.com"}) {
		t.Fatalf("its machine's spec: %v %+v", l.Secrets, l.Internet)
	}
	l2 := labOf(sb2.ID)
	if len(l2.Secrets) != 1 || l2.Secrets[0].Placeholder == l.Secrets[0].Placeholder || l2.Internet == nil ||
		!slices.Equal(l2.Internet.Allow, []string{"pypi.org", "api.openai.com"}) {
		t.Fatalf("the second sandbox's spec: %v %+v", l2.Secrets, l2.Internet)
	}
	if again := labOf(sb.ID); again.Secrets[0].Placeholder != l.Secrets[0].Placeholder {
		t.Fatal("a sandbox's placeholder changed between syncs")
	}

	// A new value reaches its machine at once.
	version := func() (v int64) {
		s.db.QueryRow(`SELECT version FROM machines WHERE id = 'm-sb'`).Scan(&v)
		return v
	}
	before := version()
	if c := put(k.Key, "OPENAI_API_KEY", map[string]any{"value": "sk-rotated-9876543210"}, &v); c != 200 || !slices.Equal(v.Hosts, []string{"api.openai.com"}) {
		t.Fatalf("a new value: %d %+v", c, v)
	}
	if version() <= before || labOf(sb.ID).Secrets[0].Value != "sk-rotated-9876543210" {
		t.Fatalf("the new value didn't reach the machine: version %d to %d", before, version())
	}
	if c := put(k.Key, "OPENAI_API_KEY", map[string]any{"hosts": []string{"api.openai.com", "*.openai.azure.com"}}, &v); c != 200 || len(v.Hosts) != 2 {
		t.Fatalf("new hosts: %d %+v", c, v)
	}
	if l := labOf(sb.ID); !slices.Equal(l.Internet.Allow, []string{"api.openai.com", "*.openai.azure.com"}) {
		t.Fatalf("new hosts on its list: %+v", l.Internet)
	}

	// Deleted: no longer added, and its websites leave the list.
	before = version()
	if c := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/secrets/OPENAI_API_KEY", nil, nil); c != 200 {
		t.Fatalf("delete: %d", c)
	}
	if l := labOf(sb.ID); version() <= before || len(l.Secrets) != 0 || l.Internet != nil {
		t.Fatalf("after the key went: %v %+v", l.Secrets, l.Internet)
	}
	if l := labOf(sb2.ID); l.Internet == nil || !slices.Equal(l.Internet.Allow, []string{"pypi.org"}) {
		t.Fatalf("the second sandbox after the key went: %+v", l.Internet)
	}
	if c := sbCall(t, base, k.Key, "DELETE", "/sandbox/v1/secrets/OPENAI_API_KEY", nil, &e); c != 404 || e.Code != "not_found" {
		t.Fatalf("delete again: %d %+v", c, e)
	}

	// The dashboard's Secrets card.
	var dv sandboxSecretView
	if c := alice.do("PUT", "/api/v1/sandbox-secrets/GITHUB_TOKEN", map[string]any{"value": "ghp_x", "hosts": []string{"github.com", "*.github.com"}}, &dv); c != 200 ||
		!slices.Equal(dv.Hosts, []string{"github.com", "*.github.com"}) {
		t.Fatalf("the dashboard adds a key: %d %+v", c, dv)
	}
	if alice.do("GET", "/api/v1/sandbox-secrets", nil, &list); len(list.Secrets) != 1 || list.Secrets[0].Name != "GITHUB_TOKEN" {
		t.Fatalf("the dashboard's list: %+v", list)
	}
	if c := alice.do("PUT", "/api/v1/sandbox-secrets/HOME", map[string]any{"value": "x", "hosts": []string{"a.com"}}, nil); c != 400 {
		t.Fatalf("the dashboard takes a reserved name: %d", c)
	}
	if c := alice.do("DELETE", "/api/v1/sandbox-secrets/GITHUB_TOKEN", nil, nil); c != 200 {
		t.Fatalf("the dashboard deletes: %d", c)
	}
	if c := alice.do("DELETE", "/api/v1/sandbox-secrets/GITHUB_TOKEN", nil, nil); c != 404 {
		t.Fatalf("the dashboard deletes again: %d", c)
	}
}

func TestSandboxSecretsWithoutAVault(t *testing.T) {
	s, base := newTestServerWith(t, func(c *Config) { c.SecretsKey = "" })
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var k sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "agent"}, &k)
	var e labErr
	if c := sbCall(t, base, k.Key, "PUT", "/sandbox/v1/secrets/OPENAI_API_KEY", map[string]any{"value": "x", "hosts": []string{"api.openai.com"}}, &e); c != 409 || e.Code != "not_supported" {
		t.Fatalf("a key without SECRETS_KEY: %d %+v", c, e)
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"secrets": []string{"OPENAI_API_KEY"}}, &e); c != 409 || e.Field != "secrets" {
		t.Fatalf("a sandbox with keys without SECRETS_KEY: %d %+v", c, e)
	}
	_ = s
}

func TestPlaceholderFor(t *testing.T) {
	v, err := newVault("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	a := v.placeholderFor("sbx_a", "K")
	if a != v.placeholderFor("sbx_a", "K") || a == v.placeholderFor("sbx_b", "K") || a == v.placeholderFor("sbx_a", "L") {
		t.Fatal("placeholders aren't one a sandbox and key")
	}
	if strings.Trim(a[len(sandboxPlaceholderMark):], "0123456789abcdef") != "" {
		t.Fatalf("a placeholder a URL would escape: %q", a)
	}
}

func TestWithSecretHosts(t *testing.T) {
	keys := []proto.LabSecret{{Hosts: []string{"api.openai.com", "a.example.com"}}, {Hosts: []string{"api.openai.com"}}}
	if got := withSecretHosts([]string{"*.example.com"}, keys); !slices.Equal(got, []string{"*.example.com", "api.openai.com"}) {
		t.Fatalf("got %q", got)
	}
	if got := withSecretHosts(nil, nil); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}
