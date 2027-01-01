package detect

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// mapRepo is a repository in memory: path to content.
type mapRepo map[string]string

func (m mapRepo) Files() []File {
	var out []File
	for p, c := range m {
		out = append(out, File{Path: p, Size: int64(len(c))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func (m mapRepo) Read(_ context.Context, p string) ([]byte, error) {
	c, ok := m[p]
	if !ok {
		return nil, errors.New("no such file")
	}
	return []byte(c), nil
}

func run(t *testing.T, repo Repo) *Result {
	t.Helper()
	res, err := Detect(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func app(t *testing.T, res *Result, folder string) *App {
	t.Helper()
	for _, a := range res.Apps {
		if a.Folder == folder {
			return a
		}
	}
	t.Fatalf("no app in %q; found %v", folder, folders(res))
	return nil
}

func folders(res *Result) []string {
	out := []string{}
	for _, a := range res.Apps {
		out = append(out, a.Folder)
	}
	return out
}

func variable(t *testing.T, a *App, name string) Variable {
	t.Helper()
	for _, v := range a.Env {
		if v.Name == name {
			return v
		}
	}
	t.Fatalf("%s has no variable %s", a.Name, name)
	return Variable{}
}

func hasWarning(a *App, code string) bool { return a.warnings(code) > 0 }

// multivendor is the real repository this feature was built against
// (Taimoo-r/Multivendor-ecommerce-application), cut down to what matters.
func multivendor() mapRepo {
	return mapRepo{
		"README.md": "# shop",
		"backend/package.json": `{"name":"multivendor-mern-app","main":"server.js","scripts":{"dev":"nodemon server.js","start":"node server.js","seed":"node seed/seed.js"},
			"dependencies":{"cookie-parser":"^1.4.7","cors":"^2.8.5","express":"^5.2.1","ioredis":"^6.0.0","mongoose":"^8.18.0","multer":"^2.0.2","nodemailer":"^10.0.15","stripe":"^20.3.1"},
			"devDependencies":{"nodemon":"^3.1.10"}}`,
		"backend/package-lock.json": "{}",
		"backend/.env.example": `NODE_ENV=production
PORT=8000
# Where the frontend is served from. Used for CORS and for links in emails.
FRONTEND_URL=https://example.com

DB_URL=mongodb+srv://user:password@cluster/db
# Set if your resolver refuses Atlas SRV lookups
# DNS_SERVERS=1.1.1.1

JWT_SECRET_KEY=change-me
STRIPE_SECRET_KEY=sk_test_x
STRIPE_PUBLISHABLE_KEY=pk_test_x
SMTP_HOST=smtp.gmail.com
SMTP_PASSWORD=abc

# Cache, rate limits and session revocation. Optional: without it the app falls back to memory.
REDIS_URL=redis://127.0.0.1:6379
`,
		"backend/lib/redis.js": `const url = process.env.REDIS_URL; const dns = process.env.DNS_SERVERS;`,
		"backend/server.js": `const app = require("./app");
const server = app.listen(process.env.PORT, () => {
  console.log("Server is running on http://localhost:" + process.env.PORT);
});`,
		"backend/app.js": `app.use(cors({ origin: process.env.FRONTEND_URL || "http://localhost:5173", credentials: true }));
app.use("/api", limits.api);
app.use("/api/v1/user", user);
app.use("/api/v1/shop", shop);
app.use("/api/v1/product", product);`,
		"backend/multer.js":                   `const storage = multer.diskStorage({ destination: "uploads/" });`,
		"backend/uploads/.gitkeep":            "",
		"frontend/package.json":               `{"name":"vendorzone-frontend","scripts":{"dev":"vite","build":"vite build","preview":"vite preview"},"dependencies":{"axios":"^1.13.5","react":"^18.3.1"},"devDependencies":{"vite":"^7.1.2"}}`,
		"frontend/package-lock.json":          "{}",
		"frontend/index.html":                 "<!doctype html>",
		"frontend/vite.config.js":             `export default defineConfig({ server: { proxy: { "/api": "http://localhost:8000" } } });`,
		"frontend/src/lib/api.js":             "const base = import.meta.env.VITE_API_BASE || \"\";\nexport const api = axios.create({ baseURL: `${base}/api/v1`, withCredentials: true });",
		"frontend/src/App.jsx":                "export default function App() { return null; }",
		"frontend/public/index.html":          "<p>not an app</p>",
		"deploy/nginx/vendorzone.conf":        "server {}",
		"backend/node_modules/x/package.json": `{"scripts":{"start":"node x"},"dependencies":{"express":"1"}}`,
	}
}

func TestMultivendor(t *testing.T) {
	res := run(t, multivendor())
	if got := folders(res); len(got) != 2 || got[0] != "backend" || got[1] != "frontend" {
		t.Fatalf("apps: %v", got)
	}

	back := app(t, res, "backend")
	if back.FrameworkName != "Express" || back.Kind != KindBackend || back.Start != "npm run start" || back.Build != "" || back.Port != DefaultPort || back.Route != "/api" {
		t.Fatalf("backend: %+v", back)
	}
	for _, name := range []string{"DB_URL", "JWT_SECRET_KEY", "STRIPE_SECRET_KEY", "SMTP_PASSWORD", "REDIS_URL"} {
		if !variable(t, back, name).Secret {
			t.Errorf("%s should be a secret", name)
		}
	}
	for _, name := range []string{"STRIPE_PUBLISHABLE_KEY", "SMTP_HOST", "FRONTEND_URL"} {
		if variable(t, back, name).Secret {
			t.Errorf("%s should not be a secret", name)
		}
	}
	for _, v := range back.Env {
		if v.Name == "PORT" || v.Name == "NODE_ENV" {
			t.Errorf("%s is the platform's to set", v.Name)
		}
	}
	if !variable(t, back, "DNS_SERVERS").Optional || !variable(t, back, "REDIS_URL").Optional {
		t.Error("a commented-out variable and one described as optional are optional")
	}
	if w := variable(t, back, "FRONTEND_URL").Wire; w == nil || w.To != KindFrontend || !w.Sure || w.Path != "" {
		t.Fatalf("FRONTEND_URL wire: %+v", w)
	}
	needs := map[string]Need{}
	for _, n := range back.Needs {
		needs[n.Name] = n
	}
	if needs["MongoDB"].Variable != "DB_URL" || needs["Redis"].Variable != "REDIS_URL" || !needs["Redis"].Optional {
		t.Fatalf("needs: %+v", back.Needs)
	}
	if !hasWarning(back, "uploads_to_disk") {
		t.Fatalf("uploads to disk: %+v", back.Warnings)
	}
	if hasWarning(back, "localhost_url") {
		t.Fatalf("a log line and a fallback are not hard-coded addresses: %+v", back.Warnings)
	}

	front := app(t, res, "frontend")
	if front.FrameworkName != "Vite" || front.Kind != KindFrontend || !front.Static || front.Output != "dist" || front.Build != "npm run build" || front.Start != "" || front.Route != "/" {
		t.Fatalf("frontend: %+v", front)
	}
	v := variable(t, front, "VITE_API_BASE")
	if !v.BuildTime || v.Secret {
		t.Fatalf("VITE_API_BASE: %+v", v)
	}
	// The code adds /api/v1 itself: with it in the value too, calls went wrong.
	if v.Wire == nil || v.Wire.To != KindBackend || !v.Wire.Sure || v.Wire.Path != "" {
		t.Fatalf("VITE_API_BASE wire: %+v", v.Wire)
	}
	if front.Scanned == 0 || front.Scanned != front.SourceFiles || res.Partial {
		t.Fatalf("scanned %d of %d, partial %v", front.Scanned, front.SourceFiles, res.Partial)
	}
}

// Folder names mean nothing: the frameworks say what the apps are.
func TestAnyFolderNames(t *testing.T) {
	res := run(t, mapRepo{
		"client/package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7"}}`,
		"server/package.json": `{"scripts":{"start":"node index.js"},"dependencies":{"fastify":"5"}}`,
		"server/index.js":     `app.listen({ port: process.env.PORT })`,
	})
	if app(t, res, "client").Kind != KindFrontend || app(t, res, "server").FrameworkName != "Fastify" {
		t.Fatalf("%+v", folders(res))
	}
}

// Express at the root with the frontend inside it: two apps, each reading only its own files.
func TestAppInsideAnApp(t *testing.T) {
	res := run(t, mapRepo{
		"package.json":        `{"scripts":{"start":"node server.js"},"dependencies":{"express":"4"}}`,
		"server.js":           `app.listen(process.env.PORT); const x = process.env.ROOT_ONLY;`,
		"client/package.json": `{"scripts":{"start":"react-scripts start","build":"react-scripts build"},"dependencies":{"react-scripts":"5"}}`,
		"client/src/index.js": `const y = process.env.REACT_APP_CHILD_ONLY;`,
	})
	root, client := app(t, res, ""), app(t, res, "client")
	if root.FrameworkName != "Express" || !client.Static || client.Output != "build" {
		t.Fatalf("root %+v client %+v", root, client)
	}
	for _, v := range root.Env {
		if v.Name == "REACT_APP_CHILD_ONLY" {
			t.Fatal("the root read its child app's files")
		}
	}
	for _, v := range client.Env {
		if v.Name == "ROOT_ONLY" {
			t.Fatal("the child read the root's files")
		}
	}
}

func TestMonorepo(t *testing.T) {
	res := run(t, mapRepo{
		"package.json":             `{"workspaces":["apps/*","packages/*"],"scripts":{"start":"turbo run start"},"devDependencies":{"turbo":"2"}}`,
		"pnpm-workspace.yaml":      "packages:\n  - apps/*",
		"apps/web/package.json":    `{"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"15","@acme/ui":"workspace:*"}}`,
		"apps/api/package.json":    `{"scripts":{"start":"node index.js"},"dependencies":{"express":"4"}}`,
		"apps/api/index.js":        `app.listen(process.env.PORT)`,
		"packages/ui/package.json": `{"main":"index.js","dependencies":{"react":"18"}}`,
		"packages/ui/index.js":     `export const a = 1;`,
	})
	if got := folders(res); len(got) != 2 || got[0] != "apps/api" || got[1] != "apps/web" {
		t.Fatalf("the workspace's root and library are not apps: %v", got)
	}
	if !hasWarning(app(t, res, "apps/web"), "workspace_dep") {
		t.Fatal("only the app's folder is built, so a workspace dependency must warn")
	}
}

func TestPorts(t *testing.T) {
	res := run(t, mapRepo{
		"a/package.json": `{"scripts":{"start":"node index.js"},"dependencies":{"express":"4"}}`,
		"a/index.js":     `app.listen(3456)`,
		"b/package.json": `{"scripts":{"start":"node index.js"},"dependencies":{"express":"4"}}`,
		"b/index.js":     `const PORT = process.env.PORT || 3000; app.listen(PORT)`,
		"c/Dockerfile":   "FROM nginx\nEXPOSE 8000\nEXPOSE 9000\n",
	})
	if a := app(t, res, "a"); a.Port != 3456 || !hasWarning(a, "fixed_port") {
		t.Fatalf("a fixed port: %+v", a)
	}
	if b := app(t, res, "b"); b.Port != DefaultPort || hasWarning(b, "fixed_port") {
		t.Fatalf("reads $PORT: %+v", b)
	}
	if c := app(t, res, "c"); c.Port != 9000 || c.Builder != BuilderDockerfile || c.FrameworkName != "Docker" {
		t.Fatalf("Dockerfile: %+v", c)
	}
}

// A Dockerfile decides how the app is built, whatever else the folder holds,
// because that is what the builder does.
func TestDockerfileWins(t *testing.T) {
	a := app(t, run(t, mapRepo{
		"Dockerfile":   "FROM node\nEXPOSE 3000",
		"package.json": `{"scripts":{"build":"tsc","start":"node x"},"dependencies":{"express":"4"}}`,
	}), "")
	if a.Builder != BuilderDockerfile || a.Build != "" || a.Start != "" || a.FrameworkName != "Express" || a.Port != 3000 {
		t.Fatalf("%+v", a)
	}
}

// What the code shows decides the value; if it shows nothing, it stays empty.
func TestWiring(t *testing.T) {
	back := `{"scripts":{"start":"node i.js"},"dependencies":{"express":"4"}}`
	front := `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7"}}`
	cases := []struct {
		name, source, example, backend string
		sure                           bool
		path                           string
	}{
		{"fallback with a path", `const b = import.meta.env.VITE_API_URL || "http://localhost:8000/api/v2/";`, "", "", true, "/api/v2"},
		{"empty fallback", "const b = import.meta.env.VITE_API_URL ?? \"\"; fetch(`${b}/users`)", "", "", true, ""},
		{"example value", `fetch(import.meta.env.VITE_API_URL)`, "VITE_API_URL=http://localhost:8000/api/", "", true, "/api"},
		{"adds the api path", "fetch(`${import.meta.env.VITE_API_URL}/api/users`)", "", "", true, ""},
		{"adds a path, routes known", "fetch(`${import.meta.env.VITE_API_URL}/users`)", "", `app.use("/api/v1/users", u); app.use("/api/v1/x", x);`, true, "/api/v1"},
		{"can't tell", `axios.create({ baseURL: import.meta.env.VITE_API_URL })`, "", "", false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := mapRepo{"api/package.json": back, "api/i.js": c.backend, "web/package.json": front, "web/vite.config.js": "", "web/src/api.js": c.source}
			if c.example != "" {
				repo["web/.env.example"] = c.example
			}
			w := variable(t, app(t, run(t, repo), "web"), "VITE_API_URL").Wire
			if w == nil || w.Sure != c.sure || w.Path != c.path {
				t.Fatalf("wire: %+v", w)
			}
		})
	}
	// Two backends: which one is the owner's call.
	res := run(t, mapRepo{"a/package.json": back, "a/i.js": "", "b/package.json": back, "b/i.js": "", "web/package.json": front, "web/vite.config.js": "",
		"web/src/api.js": `const b = import.meta.env.VITE_API_URL || "";`})
	if w := variable(t, app(t, res, "web"), "VITE_API_URL").Wire; w == nil || w.Sure {
		t.Fatalf("several backends: %+v", w)
	}
}

func TestSecretNames(t *testing.T) {
	for name, want := range map[string]bool{
		"DATABASE_URL": true, "MONGO_URI": true, "DB_URL": true, "REDIS_URL": true, "API_KEY": true, "OPENAI_API_KEY": true, "JWT_SECRET": true,
		"AWS_SECRET_ACCESS_KEY": true, "SESSION_TOKEN": true, "SENTRY_DSN": true, "SMTP_PWD": true, "ENCRYPTION_KEY": true,
		"STRIPE_PUBLISHABLE_KEY": false, "FRONTEND_URL": false, "FEEDBACK_URL": false, "LOG_LEVEL": false, "SMTP_PORT": false, "CLIENT_ID": false,
	} {
		if got := secretName(name); got != want {
			t.Errorf("%s: secret = %v", name, got)
		}
	}
	v := Variable{Name: "VITE_STRIPE_KEY"}
	classify(&v)
	if v.Secret || !v.BuildTime {
		t.Fatalf("a public name is built into the page, so it can't be a secret: %+v", v)
	}
}

// A value in any .env file must never come back, not even in part.
func TestValuesNeverLeave(t *testing.T) {
	const secret = "hunter2-do-not-repeat"
	res := run(t, mapRepo{
		"package.json": `{"scripts":{"start":"node i.js"},"dependencies":{"express":"4"}}`,
		"i.js":         `app.listen(process.env.PORT)`,
		".env":         "API_URL=https://example.com/" + secret + "\nDB_PASSWORD=" + secret + "\n",
		".env.example": "OTHER_PASSWORD=" + secret + "\n",
	})
	out, _ := json.Marshal(res)
	if strings.Contains(string(out), secret) {
		t.Fatalf("a value left the package: %s", out)
	}
	a := app(t, res, "")
	if !variable(t, a, "DB_PASSWORD").Secret || !variable(t, a, "OTHER_PASSWORD").Secret {
		t.Fatalf("the names should still be there: %+v", a.Env)
	}
	found := false
	for _, w := range res.Warnings {
		found = found || (w.Code == "env_committed" && w.File == ".env")
	}
	if !found {
		t.Fatalf("a committed .env must warn: %+v", res.Warnings)
	}
}

func TestChecks(t *testing.T) {
	res := run(t, mapRepo{
		"a/package.json":   `{"scripts":{"start":"vite"},"dependencies":{"vite":"7","better-sqlite3":"9"}}`,
		"b/package.json":   `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7"}}`,
		"b/vite.config.js": "",
		"b/src/x.js":       "const s = import.meta.env.VITE_CLIENT_SECRET;\nfetch('http://localhost:8000/users');",
		"bad/package.json": `{ not json`,
	})
	a := app(t, res, "a")
	if a.Static || !hasWarning(a, "dev_server") || !hasWarning(a, "data_on_disk") {
		t.Fatalf("a: %+v", a)
	}
	b := app(t, res, "b")
	if !hasWarning(b, "public_secret") || !hasWarning(b, "localhost_url") {
		t.Fatalf("b: %+v", b.Warnings)
	}
	if len(res.Warnings) != 1 || res.Warnings[0].Code != "bad_manifest" {
		t.Fatalf("a broken package.json skips the folder and says so: %+v", res.Warnings)
	}
}

func TestStaticAndLibraries(t *testing.T) {
	res := run(t, mapRepo{"index.html": "<!doctype html>", "docs/guide.md": "x"})
	if a := app(t, res, ""); !a.Static || a.Kind != KindFrontend {
		t.Fatalf("%+v", a)
	}
	if got := folders(run(t, mapRepo{"package.json": `{"main":"lib.js","dependencies":{"lodash":"4"}}`, "requirements.txt": "pytest\n"})); len(got) != 0 {
		t.Fatalf("tooling is not an app: %v", got)
	}
	// Angular's src/index.html belongs to the app around it.
	got := folders(run(t, mapRepo{
		"package.json": `{"scripts":{"build":"ng build","start":"ng serve"},"dependencies":{"@angular/core":"19"}}`,
		"angular.json": "{}", "src/index.html": "<app-root></app-root>",
	}))
	if len(got) != 1 || got[0] != "" {
		t.Fatalf("%v", got)
	}
}

// failing is a repository where some reads fail.
type failing struct {
	mapRepo
	fail func(p string) bool
	n    *atomic.Int64
}

func (f failing) Read(ctx context.Context, p string) ([]byte, error) {
	if f.n != nil {
		f.n.Add(1)
	}
	if f.fail(p) {
		return nil, errors.New("GitHub said no")
	}
	return f.mapRepo.Read(ctx, p)
}

// The manifests say what the apps are, so without them there is no answer;
// without a source file there still is one, marked incomplete.
func TestFailures(t *testing.T) {
	repo := mapRepo{
		"package.json": `{"scripts":{"start":"node i.js"},"dependencies":{"express":"4"}}`,
		"i.js":         `process.env.FROM_SOURCE`,
	}
	if _, err := Detect(context.Background(), failing{mapRepo: repo, fail: func(p string) bool { return p == "package.json" }}); err == nil {
		t.Fatal("no manifest, no answer")
	}
	res, err := Detect(context.Background(), failing{mapRepo: repo, fail: func(p string) bool { return p == "i.js" }})
	if err != nil || !res.Partial || len(res.Apps) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestReadsAreLimited(t *testing.T) {
	repo := mapRepo{"package.json": `{"scripts":{"start":"node index.js"},"dependencies":{"express":"4"}}`, "src/index.js": `process.env.FIRST_READ`}
	for i := 0; i < 500; i++ {
		repo["src/zz/file"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+time.Duration(i).String()+".js"] = "x"
	}
	repo["huge.js"] = strings.Repeat("x", maxSourceSize+1)
	var n atomic.Int64
	res, err := Detect(context.Background(), failing{mapRepo: repo, fail: func(p string) bool { return false }, n: &n})
	if err != nil {
		t.Fatal(err)
	}
	a := app(t, res, "")
	if a.SourceFiles < maxSourceFiles || a.Scanned != maxSourceFiles || n.Load() > maxSourceFiles+2 {
		t.Fatalf("%d of %d scanned, %d reads", a.Scanned, a.SourceFiles, n.Load())
	}
	variable(t, a, "FIRST_READ") // files likely to hold config are read first
}

func TestProjectName(t *testing.T) {
	for in, want := range map[string]string{
		"Multivendor-ecommerce-application":     "multivendor-ecommerce",
		"shop":                                  "shop",
		"My_Cool.App":                           "my-cool-app",
		"3d-viewer":                             "app-3d-viewer",
		"averyveryveryveryveryveryverylongname": "averyveryveryveryvery",
	} {
		if got := ProjectName(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// The size named is the smallest with the memory the framework needs: 512 MB
// for Next.js and Rails, which a small app has, and 1 GB for Java.
func TestSizes(t *testing.T) {
	res := run(t, mapRepo{
		"web/package.json": `{"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"15"}}`,
		"shop/Gemfile":     `gem "rails"`,
		"api/pom.xml":      `<artifactId>spring-boot-starter-web</artifactId>`,
	})
	for folder, want := range map[string]string{"web": "small", "shop": "small", "api": "medium"} {
		if got := app(t, res, folder).Size; got != want {
			t.Errorf("%s: size %s, want %s", folder, got, want)
		}
	}
}
