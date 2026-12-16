package cp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// fakeAPI stands in for api.example.test: it echoes what reached it. /egress
// dials it whatever the host, and trusts its certificate.
func fakeAPI(t *testing.T, s *Server) {
	t.Helper()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		json.NewEncoder(w).Encode(map[string]string{"auth": r.Header.Get("Authorization"), "x-api-key": r.Header.Get("X-Api-Key"),
			"basic": user + ":" + pass, "path": r.URL.Path, "query": r.URL.RawQuery, "host": r.Host, "xff": r.Header.Get("X-Forwarded-For")})
	}))
	t.Cleanup(api.Close)
	tr := api.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.ServerName = "example.com" // the name on httptest's certificate
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, api.Listener.Addr().String())
	}
	s.egressTransport = tr
}

// callEgress makes one API call the way an app would, through /egress.
func callEgress(t *testing.T, base, method, path string, header map[string]string) (int, map[string]string) {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, strings.NewReader(`{"model":"x"}`))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]string{}
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// A community app: its API key stays in the control plane and the container gets
// a stand-in token; a secret the app uses itself goes into the container.
func TestCommunitySecrets(t *testing.T) {
	s, base := newTestServer(t)
	fakeAPI(t, s)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	k, _ := s.createKey("", "", "", 1, time.Hour)
	m := enroll(t, base, k.Key, "m")
	m.sync(proto.SyncRequest{})

	var dep deploymentView
	if code := alice.do("POST", "/api/v1/deployments", map[string]any{"name": "bot", "image": "docker.io/library/nginx", "port": 80,
		"env": map[string]string{"MODE": "prod"},
		"secrets": []map[string]string{
			{"name": "OPENAI_API_KEY", "value": "sk-real-1", "host": "https://API.example.test/", "url_env": "OPENAI_BASE_URL", "url_path": "/v1"},
			{"name": "JWT_SECRET", "value": "jwt-real"}}}, &dep); code != 200 {
		t.Fatalf("deploy with secrets: %d", code)
	}
	if len(dep.Secrets) != 2 || dep.Secrets[0].Name != "JWT_SECRET" || dep.Secrets[0].Where != secretInStrange ||
		dep.Secrets[1].Where != secretInCP || dep.Secrets[1].Host != "api.example.test" {
		t.Fatalf("secrets shown: %+v", dep.Secrets)
	}
	// Nobody reads a value back: not the API, not the database.
	resp, _ := alice.c.Get(base + "/api/v1/deployments/bot")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var stored string
	s.db.QueryRow(`SELECT string_agg(value, ' ') FROM secrets`).Scan(&stored)
	for _, plain := range []string{"sk-real-1", "jwt-real"} {
		if strings.Contains(string(body), plain) || strings.Contains(stored, plain) {
			t.Fatalf("%s can be read back: %s / %s", plain, body, stored)
		}
	}

	// The machine gets a stand-in token for the API key, the proxy's address,
	// and the secret the app uses itself.
	s.assignOnce()
	d, _ := m.sync(proto.SyncRequest{})
	spec, ok := findSpec(d, "bot")
	tok := spec.Env["OPENAI_API_KEY"]
	if !ok || !strings.HasPrefix(tok, "ccs_"+spec.ID+".") || spec.Env["OPENAI_BASE_URL"] != "https://cc.test/egress/v1" ||
		spec.Env["JWT_SECRET"] != "jwt-real" || spec.Env["MODE"] != "prod" || strings.Contains(spec.Env["OPENAI_API_KEY"], "sk-real") {
		t.Fatalf("env on the machine: %+v", spec.Env)
	}
	m.sync(running(spec.ID))

	// The real key reaches the API wherever the app put its token, and only there.
	code, out := callEgress(t, base, "POST", "/egress/v1/chat/completions?stream=1", map[string]string{
		"Authorization": "Bearer " + tok, "X-Forwarded-For": "198.51.100.7"})
	if code != 200 || out["auth"] != "Bearer sk-real-1" || out["path"] != "/v1/chat/completions" || out["query"] != "stream=1" ||
		out["host"] != "api.example.test" || out["xff"] != "" {
		t.Fatalf("bearer call: %d %v", code, out)
	}
	if code, out = callEgress(t, base, "GET", "/egress/v1/models", map[string]string{"X-Api-Key": tok}); code != 200 || out["x-api-key"] != "sk-real-1" {
		t.Fatalf("header call: %d %v", code, out)
	}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("acct:"+tok))
	if code, out = callEgress(t, base, "GET", "/egress/v1/models", map[string]string{"Authorization": basic}); code != 200 || out["basic"] != "acct:sk-real-1" {
		t.Fatalf("basic auth call: %d %v", code, out)
	}
	if code, out = callEgress(t, base, "GET", "/egress/v1/models?key="+tok, nil); code != 200 || out["query"] != "key=sk-real-1" {
		t.Fatalf("query call: %d %v", code, out)
	}
	forged := tok[:len(tok)-1] + map[bool]string{true: "A", false: "B"}[!strings.HasSuffix(tok, "A")]
	for _, h := range []map[string]string{nil, {"Authorization": "Bearer " + forged}, {"Authorization": "Bearer sk-real-1"}} {
		if code, _ := callEgress(t, base, "POST", "/egress/v1/chat/completions", h); code != 401 {
			t.Fatalf("call with %v: %d", h, code)
		}
	}

	// A new key works at once; a secret inside the container needs a new deployment.
	if code := alice.do("PUT", "/api/v1/deployments/bot/secrets/OPENAI_API_KEY", map[string]string{"value": "sk-real-2"}, nil); code != 200 {
		t.Fatalf("change the key: %d", code)
	}
	if _, out = callEgress(t, base, "POST", "/egress/v1/x", map[string]string{"Authorization": "Bearer " + tok}); out["auth"] != "Bearer sk-real-2" {
		t.Fatalf("after the change: %v", out)
	}
	if code := alice.do("PUT", "/api/v1/deployments/bot/secrets/JWT_SECRET", map[string]string{"value": "x"}, nil); code != 409 {
		t.Fatalf("changed a secret inside the container: %d", code)
	}
	bob := newWeb(t, base)
	signup(t, bob, "bob@example.com", roleConsumer, "")
	if code := bob.do("PUT", "/api/v1/deployments/bot/secrets/OPENAI_API_KEY", map[string]string{"value": "sk-bob"}, nil); code != 404 {
		t.Fatalf("someone else changed the key: %d", code)
	}
	var uses int64 // counted in the background: give it a moment
	for i := 0; i < 50 && uses < 5; i++ {
		time.Sleep(20 * time.Millisecond)
		s.db.QueryRow(`SELECT uses FROM secrets WHERE name = 'OPENAI_API_KEY'`).Scan(&uses)
	}
	if uses != 5 {
		t.Fatalf("uses counted: %d", uses)
	}

	// Removing the app kills its tokens and deletes its secrets.
	alice.do("DELETE", "/api/v1/deployments/bot", nil, nil)
	if code, _ := callEgress(t, base, "POST", "/egress/v1/x", map[string]string{"Authorization": "Bearer " + tok}); code != 401 {
		t.Fatalf("a removed app's token still works: %d", code)
	}
	var left int
	if s.db.QueryRow(`SELECT COUNT(*) FROM secrets`).Scan(&left); left != 0 {
		t.Fatalf("secrets left after removal: %d", left)
	}
}

// An organization's app runs on its own servers: every secret goes in as it is,
// and /egress is not for it.
func TestOrganizationSecrets(t *testing.T) {
	s, base := newTestServer(t)
	fakeAPI(t, s)
	carol := newWeb(t, base)
	signup(t, carol, "carol@lab.test", roleConsumer, "create:Lab")
	srv := enroll(t, base, serverKey(t, carol), "lab-1")
	srv.sync(proto.SyncRequest{})
	var dep deploymentView
	if code := carol.do("POST", "/api/v1/deployments", map[string]any{"name": "lab-bot", "image": "docker.io/library/nginx", "port": 80,
		"secrets": []map[string]string{
			{"name": "OPENAI_API_KEY", "value": "sk-org", "host": "api.example.test", "url_env": "OPENAI_BASE_URL", "url_path": "/v1"},
			{"name": "DB_PASSWORD", "value": "pw"}}}, &dep); code != 200 || len(dep.Secrets) != 2 ||
		dep.Secrets[0].Where != secretInside || dep.Secrets[1].Where != secretInside {
		t.Fatalf("deploy: %d %+v", code, dep.Secrets)
	}
	s.assignOnce()
	d, _ := srv.sync(proto.SyncRequest{})
	spec, _ := findSpec(d, "lab-bot")
	if spec.Env["OPENAI_API_KEY"] != "sk-org" || spec.Env["OPENAI_BASE_URL"] != "https://api.example.test/v1" || spec.Env["DB_PASSWORD"] != "pw" {
		t.Fatalf("env on the org's server: %+v", spec.Env)
	}
	var sid string
	s.db.QueryRow(`SELECT id FROM secrets WHERE name = 'OPENAI_API_KEY'`).Scan(&sid)
	if code, _ := callEgress(t, base, "POST", "/egress/v1/x", map[string]string{"Authorization": "Bearer " + s.vault.standIn(spec.ID, sid)}); code != 401 {
		t.Fatalf("an organization's key went through /egress: %d", code)
	}
	if code := carol.do("PUT", "/api/v1/deployments/lab-bot/secrets/OPENAI_API_KEY", map[string]string{"value": "x"}, nil); code != 409 {
		t.Fatalf("changed a key inside the container: %d", code)
	}
}

func TestSecretChecks(t *testing.T) {
	_, base := newTestServer(t)
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	deploy := func(env map[string]string, secrets ...map[string]string) int {
		return alice.do("POST", "/api/v1/deployments", map[string]any{"name": "my-app", "image": "docker.io/library/nginx", "port": 80,
			"env": env, "secrets": secrets}, nil)
	}
	key := func(host string) map[string]string { return map[string]string{"name": "K", "value": "v", "host": host} }
	for _, bad := range [][]map[string]string{
		{key("localhost")}, {key("10.0.0.1")}, {key("api.example.test:8443")}, {key("http://169.254.169.254")},
		{key("cc.test")}, {key("bot.apps.test")}, {key("api.example.test/v1")},
		{{"name": "1BAD", "value": "v"}}, {{"name": "K", "value": ""}}, {{"name": "K", "value": "two\nlines"}},
		{{"name": "K", "value": "v"}, {"name": "K", "value": "w"}},
		{{"name": "K", "value": "v", "url_env": "K_URL"}},
		{{"name": "K", "value": "v", "host": "api.example.test", "url_path": "/v1"}},
		{{"name": "K", "value": "v", "host": "api.example.test", "url_env": "K_URL", "url_path": "v1 x"}},
	} {
		if code := deploy(nil, bad...); code != 400 {
			t.Fatalf("secrets %v were accepted: %d", bad, code)
		}
	}
	if code := deploy(map[string]string{"K": "plain"}, map[string]string{"name": "K", "value": "v"}); code != 400 {
		t.Fatalf("a secret named like a variable was accepted: %d", code)
	}
	if code := deploy(nil, key("API.Example.test")); code != 200 {
		t.Fatalf("a good key was refused: %d", code)
	}

	// Without SECRETS_KEY the control plane keeps no secrets, and says so.
	_, base2 := newTestServerWith(t, func(c *Config) { c.SecretsKey = "" })
	dan := newWeb(t, base2)
	signup(t, dan, "dan@example.com", roleConsumer, "")
	if code := dan.do("POST", "/api/v1/deployments", map[string]any{"name": "my-app", "image": "docker.io/library/nginx", "port": 80,
		"secrets": []map[string]string{{"name": "K", "value": "v"}}}, nil); code != 400 {
		t.Fatalf("secrets without SECRETS_KEY: %d", code)
	}
}

func TestEgressRefusesPrivateAddresses(t *testing.T) {
	for ip, want := range map[string]bool{"8.8.8.8": true, "2606:4700::1111": true, "127.0.0.1": false, "10.1.2.3": false,
		"172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false,
		"::1": false, "fd00::1": false, "fe80::1": false, "::ffff:127.0.0.1": false, "224.0.0.1": false} {
		if publicIP(net.ParseIP(ip)) != want {
			t.Errorf("publicIP(%s) = %v", ip, !want)
		}
	}
	tr := newEgressTransport()
	for _, addr := range []string{"127.0.0.1:443", "localhost:443", "169.254.169.254:443", "example.com:80"} {
		if c, err := tr.DialContext(context.Background(), "tcp", addr); err == nil {
			c.Close()
			t.Errorf("dialled %s", addr)
		}
	}
}

func TestEgressLimiter(t *testing.T) {
	l := newEgressLimiter(1) // 1 a second, a burst of 2
	if !l.allow("i-1") || !l.allow("i-1") || l.allow("i-1") || !l.allow("i-2") {
		t.Fatal("the limiter lets the wrong calls through")
	}
}

func TestVault(t *testing.T) {
	v, err := newVault("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	sealed := v.seal("s-1", "hunter2")
	if got, err := v.open("s-1", sealed); err != nil || got != "hunter2" {
		t.Fatalf("open: %q %v", got, err)
	}
	if _, err := v.open("s-2", sealed); err == nil {
		t.Fatal("a sealed value opened under another secret's id")
	}
	tok := v.standIn("i-1a2b", "s-3c4d")
	if i, s, ok := v.checkStandIn(tok); !ok || i != "i-1a2b" || s != "s-3c4d" {
		t.Fatalf("check %s: %s %s %v", tok, i, s, ok)
	}
	if _, _, ok := v.checkStandIn(strings.Replace(tok, "i-1a2b", "i-1a2c", 1)); ok {
		t.Fatal("a token for another copy passed")
	}
	if _, err := newVault("too-short"); err == nil {
		t.Fatal("a bad SECRETS_KEY was accepted")
	}
}
