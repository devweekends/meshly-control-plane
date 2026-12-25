package cp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/andydunstall/yamux"

	"github.com/devweekends/meshly-control-plane/pkg/labguest"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
	"github.com/devweekends/meshly-control-plane/pkg/tunnel"
)

// fakeSandboxTunnel gives machine an agent tunnel whose streams this process
// answers with the real guest agent (labguest.Serve), as an agent joins a
// stream to its sandbox's guest agent byte for byte (serveLab).
func fakeSandboxTunnel(t *testing.T, s *Server, machine string) {
	t.Helper()
	cpEnd, agentEnd := net.Pipe()
	srv, err := yamux.Server(cpEnd, tunnel.Yamux())
	if err != nil {
		t.Fatal(err)
	}
	cli, err := yamux.Client(agentEnd, tunnel.Yamux())
	if err != nil {
		t.Fatal(err)
	}
	s.agentTunnels().set(machine, srv)
	go func() {
		for {
			st, err := cli.Accept()
			if err != nil {
				return
			}
			go func() {
				var open proto.TunnelOpen
				if tunnel.ReadLine(st, &open) != nil || open.Op != proto.TunnelLab {
					st.Close()
					return
				}
				tunnel.WriteLine(st, proto.TunnelReply{OK: true})
				labguest.Serve(st)
			}()
		}
	}()
	t.Cleanup(func() { cli.Close(); srv.Close() })
}

// sbCall sends one Sandbox API request with a key.
func sbCall(t *testing.T, base, key, method, path string, in any, out any, header ...string) int {
	t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, base+path, body)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if out != nil {
		json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode
}

// sandboxRegistry answers what the sandbox tests' images are built for, so
// no test asks a real registry.
func sandboxRegistry(t *testing.T, s *Server) {
	both := []string{"linux/amd64", "linux/arm64/v8"}
	reg := &labRegistry{t: t, built: map[string][]string{
		"docker.io/library/ubuntu:24.04": both, "docker.io/library/python:3.12-slim": both,
		"docker.io/library/node:22-slim": both, "docker.io/library/debian:12": both,
	}}
	s.digestOf, s.imageInfoOf = reg.digestOf, reg.imageInfoOf
}

// sbReady is what the sandbox's agent says once it has restored it.
func sbReady(t *testing.T, s *Server, machine, id string) {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	applyLabs(tx, machine, []proto.LabReport{{ID: id, Generation: 1, State: proto.LabReady}})
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := syncLabLeases(s.db, nowMS(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxAPI(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the guest agent behind the fake tunnel runs on Linux")
	}
	s, base := newTestServer(t)
	sandboxRegistry(t, s)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "") // the first account is the platform's admin
	alice, bob := newWeb(t, base), newWeb(t, base)
	aliceAcct := signup(t, alice, "alice@example.com", roleConsumer, "")
	signup(t, bob, "bob@example.com", roleConsumer, "")

	// Keys: made on the dashboard, shown once.
	var e labErr
	if c := alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": ""}, nil); c != 400 {
		t.Fatalf("a key without a name: %d", c)
	}
	var k sandboxKeyView
	if c := alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "chartbot"}, &k); c != 201 || !strings.HasPrefix(k.Key, "sbk_") || k.Prefix != k.Key[:16] {
		t.Fatalf("key: %d %+v", c, k)
	}
	var keys []sandboxKeyView
	if c := alice.do("GET", "/api/v1/sandbox-keys", nil, &keys); c != 200 || len(keys) != 1 || keys[0].Key != "" || keys[0].Name != "chartbot" {
		t.Fatalf("keys: %d %+v", c, keys)
	}
	var bk sandboxKeyView
	bob.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "bob's"}, &bk)
	ak := k.Key

	if c := sbCall(t, base, "", "GET", "/sandbox/v1/sandboxes", nil, &e); c != 401 || e.Code != "unauthorized" {
		t.Fatalf("no key: %d %+v", c, e)
	}
	if c := sbCall(t, base, "sbk_wrong", "GET", "/sandbox/v1/sandboxes", nil, &e); c != 401 {
		t.Fatalf("a wrong key: %d", c)
	}
	var tpls struct{ Templates []sandboxTemplate }
	if c := sbCall(t, base, ak, "GET", "/sandbox/v1/templates", nil, &tpls); c != 200 || len(tpls.Templates) != 3 || tpls.Templates[1].Name != "python" {
		t.Fatalf("templates: %d %+v", c, tpls)
	}

	// No machine runs sandboxes yet.
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{}, &e); c != 503 || e.Code != "no_capacity" || !strings.Contains(e.Error, "admin") {
		t.Fatalf("no machine: %d %+v", c, e)
	}
	// A lab machine whose guest agent can, but that nobody trusts yet.
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes)
VALUES ('m-sb', 'trusted-1', 'x', 4000, 2048, 'online', ?, ?, ?, 'labs', TRUE, TRUE)`, nowMS(), nowMS(), nowMS()); err != nil {
		t.Fatal(err)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{}, &e); c != 503 {
		t.Fatalf("an untrusted machine: %d %+v", c, e)
	}
	if d := s.desiredSandboxTemplates("m-sb"); len(d) != 0 {
		t.Fatalf("an untrusted machine makes templates: %+v", d)
	}
	if c := alice.do("PUT", "/api/v1/admin/machines/m-sb/sandboxes", map[string]bool{"trusted": true}, nil); c != 403 {
		t.Fatalf("alice trusts a machine: %d", c)
	}
	if c := admin.do("PUT", "/api/v1/admin/machines/m-sb/sandboxes", map[string]bool{"trusted": true}, nil); c != 204 {
		t.Fatalf("the admin trusts it: %d", c)
	}
	if d := s.desiredSandboxTemplates("m-sb"); len(d) != 3 || d[1].Image != "docker.io/library/python:3.12-slim" || d[1].MemMB != 512 {
		t.Fatalf("a trusted machine's templates: %+v", d)
	}
	// The admin's list has every lab machine, however it joined.
	var sms []sandboxMachineView
	if c := alice.do("GET", "/api/v1/admin/sandbox-machines", nil, &sms); c != 403 {
		t.Fatalf("alice lists the sandbox machines: %d", c)
	}
	if c := admin.do("GET", "/api/v1/admin/sandbox-machines", nil, &sms); c != 200 || len(sms) == 0 {
		t.Fatalf("the admin's list: %d %+v", c, sms)
	}
	for _, m := range sms {
		if m.ID == "m-sb" && (!m.CanRun || !m.Trusted || m.Live != 0) {
			t.Fatalf("the trusted machine on the list: %+v", m)
		}
	}

	// Requests the contract refuses.
	for _, bad := range []struct {
		body  map[string]any
		field string
	}{
		{map[string]any{"memory_mb": 3000}, "memory_mb"},
		{map[string]any{"cpus": 3}, "cpus"},
		{map[string]any{"template": "rust"}, "template"},
		{map[string]any{"timeout_seconds": 5}, "timeout_seconds"},
		{map[string]any{"image": "python:latest"}, "image"},
		{map[string]any{"image": "python"}, "image"},
		{map[string]any{"packages": []string{"curl"}}, "image"},
		{map[string]any{"image": "python:3.12", "packages": []string{"Bad Name"}}, "packages"},
		{map[string]any{"metadata": map[string]string{"a b": "c"}}, "metadata"},
	} {
		if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", bad.body, &e); c != 400 || e.Field != bad.field {
			t.Fatalf("%v: %d %+v, want field %s", bad.body, c, e, bad.field)
		}
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{"templates": "python"}, &e); c != 400 {
		t.Fatalf("an unknown field: %d", c)
	}

	// A sandbox from the python template.
	var sb sandboxView
	body := map[string]any{"template": "python", "timeout_seconds": 120, "metadata": map[string]string{"task": "chart"}}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", body, &sb, "Idempotency-Key", "make-chart-1"); c != 201 ||
		!strings.HasPrefix(sb.ID, "sbx_") || sb.State != "starting" || sb.Template != "python" || sb.MemoryMB != 512 || sb.Metadata["task"] != "chart" {
		t.Fatalf("create: %d %+v", c, sb)
	}
	var again sandboxView
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", body, &again, "Idempotency-Key", "make-chart-1"); c != 201 || again.ID != sb.ID {
		t.Fatalf("a retry with the same Idempotency-Key: %d %+v", c, again)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{}, &e, "Idempotency-Key", "make-chart-1"); c != 409 {
		t.Fatalf("the same Idempotency-Key with another body: %d", c)
	}
	// Only its owner sees it; the Labs API never does.
	if c := sbCall(t, base, bk.Key, "GET", "/sandbox/v1/sandboxes/"+sb.ID, nil, &e); c != 404 {
		t.Fatalf("bob gets alice's sandbox: %d", c)
	}
	var lk struct{ Key string }
	labCall(t, base, "admin", "POST", "/v1/lab-keys", "", map[string]any{"name": "edorax"}, &lk)
	if c := labCall(t, base, lk.Key, "GET", "/labs/v1/sessions/"+sb.ID, "", nil, &e); c != 404 {
		t.Fatalf("the Labs API sees a sandbox: %d", c)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{"command": "true"}, &e); c != 409 || e.Code != "not_ready" {
		t.Fatalf("exec while starting: %d %+v", c, e)
	}

	// Placed on the trusted machine, which gets it as a sandbox.
	s.placeLabs()
	want, err := s.desiredLabs("m-sb")
	if err != nil || len(want) != 1 || want[0].ID != sb.ID || !want[0].Sandbox || len(want[0].Machines) != 1 ||
		want[0].Machines[0].Image != "docker.io/library/python:3.12-slim" || !strings.HasPrefix(want[0].Machines[0].Setup, "mkdir -p /work") {
		t.Fatalf("desired: %+v, %v", want, err)
	}
	before := time.Now()
	sbReady(t, s, "m-sb", sb.ID)
	if c := sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+sb.ID, nil, &sb); c != 200 || sb.State != "running" {
		t.Fatalf("after ready: %d %+v", c, sb)
	}
	if exp, _ := time.Parse(time.RFC3339, sb.ExpiresAt); exp.Before(before.Add(115*time.Second)) || exp.After(time.Now().Add(125*time.Second)) {
		t.Fatalf("its time starts when it is ready: expires %s", sb.ExpiresAt)
	}
	var lease struct {
		consumer, role string
		units          int
	}
	if err := s.db.QueryRow(`SELECT consumer_id, role, units FROM leases WHERE instance_id = ? AND end_at = 0`, sb.ID).Scan(&lease.consumer, &lease.role, &lease.units); err != nil ||
		lease.consumer != aliceAcct.ID || lease.units != 2 {
		t.Fatalf("its lease: %+v, %v", lease, err)
	}
	// Two minutes of it, billed: the credit history names the sandbox.
	s.db.Exec(`UPDATE leases SET start_at = start_at - 120000, billed_until = billed_until - 120000 WHERE instance_id = ?`, sb.ID)
	if err := s.meterOnce(nowMS()); err != nil {
		t.Fatal(err)
	}
	var paid int64
	s.db.QueryRow(`SELECT COALESCE(-SUM(delta_mc), 0) FROM credit_ledger WHERE user_id = ? AND reason = ?`, aliceAcct.ID, "ran sandbox "+sb.ID+" (lab)").Scan(&paid)
	if paid < 2*2*rateMC("lab") {
		t.Fatalf("two minutes of a 512 MB sandbox cost %d mc", paid)
	}

	// Without the agent's tunnel, nothing reaches it.
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{"command": "true"}, &e); c != 503 {
		t.Fatalf("exec without a tunnel: %d %+v", c, e)
	}
	fakeSandboxTunnel(t, s, "m-sb")

	// exec: one answer at the end.
	var res sandboxExecResult
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{
		"command": `echo "hello $WHO"; echo oops >&2; cat; exit 3`, "env": map[string]string{"WHO": "agent"}, "stdin": "piped in\n"}, &res); c != 200 ||
		res.ExitCode != 3 || res.Stdout != "hello agent\npiped in\n" || res.Stderr != "oops\n" || res.TimedOut {
		t.Fatalf("exec: %d %+v", c, res)
	}
	work := t.TempDir()
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{"args": []string{"pwd"}, "cwd": work}, &res); c != 200 || res.Stdout != work+"\n" {
		t.Fatalf("exec with args and cwd: %d %+v", c, res)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{"command": "sleep 5", "timeout_seconds": 1}, &res); c != 200 || !res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("exec past its time: %d %+v", c, res)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{"args": []string{"/no/such/program"}}, &e); c != 500 || e.Code != "failed" {
		t.Fatalf("exec of a program that isn't there: %d %+v", c, e)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{"command": "true", "args": []string{"true"}}, &e); c != 400 || e.Field != "command" {
		t.Fatalf("command and args: %d %+v", c, e)
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{"command": "true", "env": map[string]string{"1X": "y"}}, &e); c != 400 || e.Field != "env" {
		t.Fatalf("a bad variable: %d %+v", c, e)
	}
	// A long output keeps its last MiB, cut at a character's start.
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{
		"command": `for i in $(seq 1 120000); do echo "line $i é"; done`}, &res); c != 200 || !res.StdoutTruncated ||
		len(res.Stdout) > sandboxMaxOutput || !strings.HasSuffix(res.Stdout, "line 120000 é\n") || !utf8.ValidString(res.Stdout) {
		t.Fatalf("a long output: %d, %d bytes, truncated %v", c, len(res.Stdout), res.StdoutTruncated)
	}

	// exec, streamed: a line of JSON per event, as it comes.
	req, _ := http.NewRequest("POST", base+"/sandbox/v1/sandboxes/"+sb.ID+"/exec?stream=1",
		strings.NewReader(`{"command":"echo first; sleep 1; printf 'h\u00e9llo' >&2; exit 2"}`))
	req.Header.Set("Authorization", "Bearer "+ak)
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("stream: %v %v", resp, err)
	}
	var events []map[string]any
	var firstAt time.Duration
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var ev map[string]any
		json.Unmarshal(sc.Bytes(), &ev)
		if len(events) == 0 {
			firstAt = time.Since(start)
		}
		events = append(events, ev)
	}
	resp.Body.Close()
	if len(events) != 3 || events[0]["type"] != "stdout" || events[0]["data"] != "first\n" || events[1]["type"] != "stderr" ||
		events[1]["data"] != "héllo" || events[2]["type"] != "exit" || events[2]["exit_code"] != float64(2) || firstAt > 900*time.Millisecond {
		t.Fatalf("stream events (first after %s): %+v", firstAt, events)
	}

	// Files: in, out, listed.
	dir := t.TempDir()
	csv := strings.Repeat("month,total\njan,10\n", 5000)
	put := func(path, body string, query ...string) (int, map[string]any) {
		q := "?path=" + path
		for _, x := range query {
			q += "&" + x
		}
		req, _ := http.NewRequest("PUT", base+"/sandbox/v1/sandboxes/"+sb.ID+"/files"+q, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+ak)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	get := func(path string) (int, string, http.Header) {
		req, _ := http.NewRequest("GET", base+"/sandbox/v1/sandboxes/"+sb.ID+"/files?path="+path, nil)
		req.Header.Set("Authorization", "Bearer "+ak)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	if c, out := put(dir+"/in/sales.csv", csv); c != 200 || out["size"] != float64(len(csv)) || out["path"] != dir+"/in/sales.csv" {
		t.Fatalf("put: %d %+v", c, out)
	}
	if c, out := put(dir+"/run.sh", "#!/bin/sh\necho ran\n", "mode=755"); c != 200 {
		t.Fatalf("put with a mode: %d %+v", c, out)
	}
	if st, err := os.Stat(dir + "/run.sh"); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("its mode: %v %v", st, err)
	}
	if c, b, h := get(dir + "/in/sales.csv"); c != 200 || b != csv || h.Get("X-File-Mode") != "644" || h.Get("Content-Length") != fmt.Sprint(len(csv)) {
		t.Fatalf("get: %d, %d bytes, %v", c, len(b), h)
	}
	if c, b, _ := get(dir + "/missing.png"); c != 404 || !strings.Contains(b, "not_found") {
		t.Fatalf("get a missing file: %d %s", c, b)
	}
	if c, b, _ := get(dir); c != 400 || !strings.Contains(b, "is_dir") {
		t.Fatalf("get a folder: %d %s", c, b)
	}
	if c, out := put(dir+"/in", "x"); c != 400 || out["code"] != "is_dir" {
		t.Fatalf("put over a folder: %d %+v", c, out)
	}
	var ls struct {
		Path    string
		Entries []struct{ Name, Path, Type, Mode string }
	}
	if c := sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+sb.ID+"/files/list?path="+dir, nil, &ls); c != 200 || len(ls.Entries) != 2 ||
		ls.Entries[0].Name != "in" || ls.Entries[0].Type != "dir" || ls.Entries[1].Name != "run.sh" || ls.Entries[1].Mode != "755" ||
		ls.Entries[1].Path != filepath.Join(dir, "run.sh") {
		t.Fatalf("list: %d %+v", c, ls)
	}
	if p, _ := sandboxPath("out/chart.png"); p != "/work/out/chart.png" {
		t.Fatalf("a relative path: %s", p)
	}

	// More time.
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/timeout", map[string]int{"timeout_seconds": 3600}, &sb); c != 200 {
		t.Fatalf("timeout: %d", c)
	}
	if exp, _ := time.Parse(time.RFC3339, sb.ExpiresAt); time.Until(exp) < 59*time.Minute {
		t.Fatalf("after more time it expires %s", sb.ExpiresAt)
	}

	// The dashboard lists it, with its key.
	var mine []sandboxView
	if c := alice.do("GET", "/api/v1/sandboxes", nil, &mine); c != 200 || len(mine) != 1 || mine[0].ID != sb.ID || mine[0].Key != k.Prefix {
		t.Fatalf("dashboard list: %d %+v", c, mine)
	}
	var bobs []sandboxView
	if bob.do("GET", "/api/v1/sandboxes", nil, &bobs); len(bobs) != 0 {
		t.Fatalf("bob's list: %+v", bobs)
	}

	// Ended: its machine drops it, its billing stops, nothing reaches it.
	if c := sbCall(t, base, ak, "DELETE", "/sandbox/v1/sandboxes/"+sb.ID, nil, nil); c != 204 {
		t.Fatalf("delete: %d", c)
	}
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+sb.ID, nil, &sb)
	if sb.State != "ended" || sb.EndReason != "deleted" || sb.EndedAt == "" {
		t.Fatalf("after delete: %+v", sb)
	}
	if want, _ := s.desiredLabs("m-sb"); len(want) != 0 {
		t.Fatalf("its machine still keeps it: %+v", want)
	}
	var open int
	s.db.QueryRow(`SELECT COUNT(*) FROM leases WHERE instance_id = ? AND end_at = 0`, sb.ID).Scan(&open)
	if open != 0 {
		t.Fatal("its lease is still open")
	}
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes/"+sb.ID+"/exec", map[string]any{"command": "true"}, &e); c != 410 || e.Code != "gone" {
		t.Fatalf("exec after delete: %d %+v", c, e)
	}
	if c := sbCall(t, base, ak, "DELETE", "/sandbox/v1/sandboxes/"+sb.ID, nil, nil); c != 204 {
		t.Fatalf("deleting an ended sandbox: %d", c)
	}

	// Its time runs out: ended, for timeout.
	var short sandboxView
	sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "base"}, &short)
	s.placeLabs()
	sbReady(t, s, "m-sb", short.ID)
	s.db.Exec(`UPDATE lab_sessions SET expires_at = 1 WHERE id = ?`, short.ID)
	s.reapLabs()
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+short.ID, nil, &short)
	if short.State != "ended" || short.EndReason != "timeout" {
		t.Fatalf("after its time: %+v", short)
	}

	// Never idle-stopped, as a lab is.
	var idle sandboxView
	sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{"template": "node", "timeout_seconds": 600}, &idle)
	s.placeLabs()
	sbReady(t, s, "m-sb", idle.ID)
	s.db.Exec(`UPDATE lab_sessions SET last_active_at = 1 WHERE id = ?`, idle.ID)
	s.reapLabs()
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+idle.ID, nil, &idle)
	if idle.State != "running" {
		t.Fatalf("an idle sandbox: %+v", idle)
	}

	// A template that takes too long to make fails it.
	var slow sandboxView
	sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{"image": "docker.io/library/debian:12", "build": "true"}, &slow)
	if slow.Template != "custom" {
		t.Fatalf("a custom template: %+v", slow)
	}
	s.db.Exec(`UPDATE lab_sessions SET expires_at = 1 WHERE id = ?`, slow.ID)
	s.reapLabs()
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+slow.ID, nil, &slow)
	if slow.State != "failed" || !strings.Contains(slow.Error, "did not start") {
		t.Fatalf("a slow start: %+v", slow)
	}

	// The admin stops trusting the machine: its sandboxes end at once.
	if c := admin.do("PUT", "/api/v1/admin/machines/m-sb/sandboxes", map[string]bool{"trusted": false}, nil); c != 204 {
		t.Fatalf("untrust: %d", c)
	}
	sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes/"+idle.ID, nil, &idle)
	if idle.State != "failed" || !strings.Contains(idle.Error, "no longer trusted") {
		t.Fatalf("after untrust: %+v", idle)
	}
	admin.do("PUT", "/api/v1/admin/machines/m-sb/sandboxes", map[string]bool{"trusted": true}, nil)

	// No credits, no sandbox on a community machine.
	s.db.Exec(`INSERT INTO credit_ledger(user_id, delta_mc, reason, at) VALUES (?, ?, 'test', ?)`, aliceAcct.ID, -10_000_000, nowMS())
	if c := sbCall(t, base, ak, "POST", "/sandbox/v1/sandboxes", map[string]any{}, &e); c != 402 || e.Code != "no_credits" {
		t.Fatalf("without credits: %d %+v", c, e)
	}

	// A revoked key stops working at once.
	if c := alice.do("DELETE", "/api/v1/sandbox-keys/"+k.Prefix, nil, nil); c != 204 {
		t.Fatalf("revoke: %d", c)
	}
	if c := sbCall(t, base, ak, "GET", "/sandbox/v1/sandboxes", nil, &e); c != 401 {
		t.Fatalf("a revoked key: %d", c)
	}
	if c := bob.do("DELETE", "/api/v1/sandbox-keys/"+k.Prefix, nil, nil); c != 404 {
		t.Fatalf("bob revokes alice's key: %d", c)
	}
}

// Sandboxes count against a machine's room as lab sessions do, and never go
// to an organization's machine for someone outside it.
func TestSandboxPlacement(t *testing.T) {
	s, base := newTestServer(t)
	sandboxRegistry(t, s)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	alice := newWeb(t, base)
	signup(t, alice, "alice@example.com", roleConsumer, "")
	var k sandboxKeyView
	alice.do("POST", "/api/v1/sandbox-keys", map[string]string{"name": "x"}, &k)
	s.db.Exec(`INSERT INTO orgs(id, name, invite_code, created_at) VALUES ('o-uni', 'uni', 'inv-uni', 0)`)
	for _, m := range []struct{ id, org string }{{"m-org", "o-uni"}, {"m-com", ""}} {
		if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, org_id, cpu_milli, mem_mb, status, last_seen, synced_at, created_at, role, labs, sandboxes, sandbox_trusted)
VALUES (?, ?, 'x', ?, 4000, 1024, 'online', ?, ?, ?, 'labs', TRUE, TRUE, TRUE)`, m.id, m.id, nullStr(m.org), nowMS(), nowMS(), nowMS()); err != nil {
			t.Fatal(err)
		}
	}
	var a, b sandboxView
	var e labErr
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"memory_mb": 1024}, &a); c != 201 {
		t.Fatalf("first: %d", c)
	}
	s.placeLabs()
	var where string
	s.db.QueryRow(`SELECT machine_id FROM lab_sessions WHERE id = ?`, a.ID).Scan(&where)
	if where != "m-com" {
		t.Fatalf("alice's sandbox went to %q, want the community machine", where)
	}
	// The community machine is full now, and the organization's isn't hers.
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"memory_mb": 1024}, &e); c != 503 || e.Code != "no_capacity" {
		t.Fatalf("second: %d %+v", c, e)
	}
	if c := sbCall(t, base, k.Key, "POST", "/sandbox/v1/sandboxes", map[string]any{"memory_mb": 512}, &b); c != 503 {
		t.Fatalf("a smaller one: %d", c)
	}
}
