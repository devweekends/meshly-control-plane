package detect

import (
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The rules. Which language wins, and what Railpack does for it, follow
// Railpack's own code (railwayapp/railpack, core/providers), read on
// 2026-11-08 at version 0.43: when Railpack changes, these need checking.

// frameworkNode and the like name an app with no framework we recognize.
const (
	frameworkNode   = "node"
	frameworkDocker = "docker"
	frameworkStatic = "static"
)

// appFiles are the files that make a folder worth looking at.
var appFiles = map[string]bool{
	"package.json": true, "requirements.txt": true, "pyproject.toml": true, "Pipfile": true, "manage.py": true, "main.py": true,
	"app.py": true, "server.py": true, "go.mod": true, "main.go": true, "Gemfile": true, "composer.json": true, "index.php": true,
	"pom.xml": true, "build.gradle": true, "build.gradle.kts": true, "Cargo.toml": true, "mix.exs": true, "deno.json": true,
	"deno.jsonc": true, "Dockerfile": true, "index.html": true,
}

// manifests are the files read to tell what a folder holds.
var manifests = map[string]bool{
	"package.json": true, "requirements.txt": true, "pyproject.toml": true, "Pipfile": true, "go.mod": true, "Gemfile": true,
	"composer.json": true, "pom.xml": true, "build.gradle": true, "build.gradle.kts": true, "Cargo.toml": true, "mix.exs": true,
	"Dockerfile": true, ".nvmrc": true, ".node-version": true, ".python-version": true, "vite.config.js": true, "vite.config.ts": true,
	"next.config.js": true, "next.config.mjs": true, "next.config.ts": true, "astro.config.mjs": true, "astro.config.ts": true,
}

// skipFolders never hold an app of their own: installed packages, build
// output, tests, or a site's own assets.
var skipFolders = map[string]bool{
	"node_modules": true, "bower_components": true, "vendor": true, "dist": true, "build": true, "out": true, "target": true,
	"coverage": true, "venv": true, "env": true, "__pycache__": true, "site-packages": true, "bin": true, "obj": true,
	"public": true, "static": true, "assets": true, "test": true, "tests": true, "__tests__": true, "__mocks__": true, "e2e": true,
	"cypress": true, "fixtures": true, "testdata": true, "examples": true, "example": true, "samples": true, "sample": true,
	"tmp": true, "temp": true, "migrations": true,
}

// analyze says what app a folder holds, or nil. Languages are tried in the
// order Railpack tries them: a Rails app with a package.json is a Rails app.
func (d *detector) analyze(f *folder) *App {
	a := &App{Folder: f.path, Name: slug(path.Base(f.path)), Builder: BuilderRailpack, Port: DefaultPort, Size: "small", Reasons: []Reason{}}
	found := false
	switch {
	case f.has("composer.json", "index.php"):
		found = d.php(a, f)
	case f.has("go.mod", "main.go"):
		found = d.golang(a, f)
	case f.has("pom.xml", "build.gradle", "build.gradle.kts"):
		found = d.java(a, f)
	case f.has("Cargo.toml"):
		found = d.rust(a, f)
	case f.has("Gemfile"):
		found = d.ruby(a, f)
	case f.has("mix.exs"):
		found = d.elixir(a, f)
	case f.has("requirements.txt", "pyproject.toml", "Pipfile", "main.py", "app.py", "server.py"):
		found = d.python(a, f)
	case f.has("deno.json", "deno.jsonc"):
		a.set("deno", "Deno", KindBackend, "Deno", "`deno.json` is in this folder")
		found = true
	case csproj(f) != "":
		found = d.dotnet(a, f)
	case f.has("package.json"):
		found = d.node(a, f)
	case f.has("index.html"):
		a.set(frameworkStatic, "Static site", KindFrontend, "", "`index.html` and no package manifest")
		a.Static, a.Output = true, "."
		a.why("Port", "Railpack serves the files on $PORT")
		found = true
	}
	if f.has("Dockerfile") {
		d.dockerfile(a, f, found)
		found = true
	}
	if !found {
		return nil
	}
	return a
}

func (a *App) set(id, name, kind, runtime, why string) {
	a.Framework, a.FrameworkName, a.Kind, a.Runtime = id, name, kind, runtime
	a.why("Framework", why)
}

// sized records the size we suggest, and why, when it is not the smallest.
func (a *App) sized(size, why string) {
	a.Size = size
	a.why("Size", why)
}

// --- Node

type nodeFramework struct {
	id, name, kind, dep, size string
}

// nodeFrameworks: the first whose package is a dependency wins, so the ones
// built on top of others come first.
var nodeFrameworks = []nodeFramework{
	{"nextjs", "Next.js", KindFullstack, "next", "medium"},
	{"nuxt", "Nuxt", KindFullstack, "nuxt", "medium"},
	{"remix", "Remix", KindFullstack, "@remix-run/node", "medium"},
	{"react-router", "React Router", KindFullstack, "@react-router/dev", ""},
	{"tanstack-start", "TanStack Start", KindFullstack, "@tanstack/react-start", ""},
	{"sveltekit", "SvelteKit", KindFullstack, "@sveltejs/kit", ""},
	{"astro", "Astro", KindFrontend, "astro", ""},
	{"gatsby", "Gatsby", KindFrontend, "gatsby", ""},
	{"docusaurus", "Docusaurus", KindFrontend, "@docusaurus/core", ""},
	{"angular", "Angular", KindFrontend, "@angular/core", ""},
	{"nestjs", "NestJS", KindBackend, "@nestjs/core", ""},
	{"strapi", "Strapi", KindBackend, "@strapi/strapi", "medium"},
	{"adonis", "AdonisJS", KindBackend, "@adonisjs/core", ""},
	{"fastify", "Fastify", KindBackend, "fastify", ""},
	{"hono", "Hono", KindBackend, "hono", ""},
	{"koa", "Koa", KindBackend, "koa", ""},
	{"hapi", "hapi", KindBackend, "@hapi/hapi", ""},
	{"express", "Express", KindBackend, "express", ""},
	{"vite", "Vite", KindFrontend, "vite", ""},
	{"cra", "Create React App", KindFrontend, "react-scripts", ""},
	{"vue-cli", "Vue CLI", KindFrontend, "@vue/cli-service", ""},
}

type packageJSON struct {
	main, manager, nodeVersion string
	scripts, deps              map[string]string
	workspaces                 bool
	workspaceDep               string
}

func parsePackage(text string) (*packageJSON, bool) {
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &raw) != nil {
		return nil, false
	}
	p := &packageJSON{scripts: map[string]string{}, deps: map[string]string{}}
	// One field of an odd shape must not cost us the rest.
	get := func(k string, into any) {
		if v, ok := raw[k]; ok {
			json.Unmarshal(v, into)
		}
	}
	get("main", &p.main)
	get("packageManager", &p.manager)
	get("scripts", &p.scripts)
	var engines map[string]string
	get("engines", &engines)
	p.nodeVersion = engines["node"]
	for _, k := range []string{"dependencies", "devDependencies"} {
		var m map[string]string
		get(k, &m)
		for name, version := range m {
			p.deps[name] = version
			if strings.HasPrefix(version, "workspace:") && p.workspaceDep == "" {
				p.workspaceDep = name
			}
		}
	}
	_, p.workspaces = raw["workspaces"]
	return p, true
}

// customStart is hasCustomStartCommand in Railpack: a start script makes it
// run that instead of serving the build as a static site, unless the script
// is one of the frameworks' development defaults.
func customStart(start string) bool {
	switch start {
	case "", "ng serve", "react-scripts start", "next start", "expo start", "react-router-serve ./build/server/index.js":
		return false
	}
	return true
}

var (
	viteOutDir   = regexp.MustCompile(`outDir:\s*['"](.+?)['"]`)
	devServerRe  = regexp.MustCompile(`(^|\s)(vite(\s+(dev|serve))?|gatsby develop|docusaurus start|next dev|nuxt dev|nodemon)(\s|$)`)
	nextExportRe = regexp.MustCompile(`output:\s*['"]export['"]`)
)

func (d *detector) node(a *App, f *folder) bool {
	p, ok := parsePackage(d.r.text(f.file("package.json")))
	if !ok {
		d.warn("bad_manifest", "This package.json is not valid JSON, so the folder was skipped.", f.file("package.json"))
		return false
	}
	manager := nodeManager(p, f)
	a.PackageManager = manager
	run := func(script string) string { return manager + " run " + script }
	starter := "node "
	if manager == "bun" {
		starter = "bun "
	}
	has := func(dep string) bool { _, ok := p.deps[dep]; return ok }
	start, build := p.scripts["start"], p.scripts["build"]
	lowBuild := strings.ToLower(build)

	output := ""
	switch {
	case has("vite") && build != "" && !has("@sveltejs/kit") && !has("@tanstack/react-start") &&
		(strings.Contains(lowBuild, "vite build") || f.has("vite.config.js", "vite.config.ts")):
		output = "dist"
		if m := viteOutDir.FindStringSubmatch(d.r.text(f.file(f.first("vite.config.js", "vite.config.ts")))); m != nil {
			output = m[1]
		}
	case has("astro") && !astroServer(p):
		output = "dist"
	case has("next") && nextExportRe.MatchString(d.r.text(f.file(f.first("next.config.js", "next.config.mjs", "next.config.ts")))):
		output = "out"
	case has("react-scripts") && strings.Contains(lowBuild, "react-scripts build"):
		output = "build"
	case has("@angular/core") && f.has("angular.json") && strings.Contains(lowBuild, "ng build"):
		output = "dist"
	}
	static := output != "" && !customStart(start)

	var fw *nodeFramework
	for i := range nodeFrameworks {
		c := &nodeFrameworks[i]
		if has(c.dep) && !(static && c.kind == KindBackend) {
			fw = c
			break
		}
	}
	generic := fw == nil
	if generic {
		entry := f.has("index.js", "index.ts", "server.js", "app.js")
		library := strings.HasPrefix(f.path, "packages/") || strings.HasPrefix(f.path, "libs/")
		if start == "" && (library || !entry) {
			return false // a library, or a package.json that only holds tooling
		}
		a.set(frameworkNode, "Node.js", KindBackend, "Node", "`package.json` with a way to start it, and no framework we recognize")
	} else {
		a.set(fw.id, fw.name, fw.kind, "Node", "`"+fw.dep+"` is in package.json")
		if fw.size != "" {
			a.sized(fw.size, fw.name+" uses more memory than the smallest size has")
		}
	}
	if static {
		a.Kind = KindFrontend
	}
	if has("next") || has("nuxt") {
		a.why("Port", a.FrameworkName+" listens on $PORT by itself")
	}
	if v := nodeVersion(p, d, f); v != "" {
		a.Runtime = "Node " + v
	}
	a.why("Package manager", managerReason(p, f, manager))

	if build != "" {
		a.Build = run("build")
		a.why("Build", "the `build` script in package.json: `"+clip(build)+"`")
	}
	switch {
	case static:
		a.Static, a.Output = true, clip(output)
		a.why("Start", "no server to start: Railpack serves `"+a.Output+"` as a static site")
		a.why("Port", "Railpack serves the files on $PORT")
	case start != "":
		a.Start = run("start")
		a.why("Start", "the `start` script in package.json: `"+clip(start)+"`")
		if devServerRe.MatchString(start) {
			a.warn("dev_server", "Its `start` script runs a development server (`"+clip(start)+"`), which is slow and not meant for visitors.", f.file("package.json"))
		}
	case p.main != "":
		a.Start = starter + clip(p.main)
		a.why("Start", "`main` in package.json, since it has no `start` script")
	case f.has("index.js"):
		a.Start = starter + "index.js"
		a.why("Start", "`index.js`, since it has no `start` script")
	case f.has("index.ts"):
		a.Start = starter + "index.ts"
		a.why("Start", "`index.ts`, since it has no `start` script")
	case has("nuxt"):
		a.Start = "node .output/server/index.mjs"
		a.why("Start", "Nuxt's server, which it builds to `.output`")
	case !generic && fw.kind != KindFrontend && !has("@sveltejs/kit") && !has("@tanstack/react-start"):
		a.warn("no_start", "It has no `start` script, no `main` and no index.js, so the build won't know how to start it.", f.file("package.json"))
	}
	for _, r := range nodeNeeds {
		if has(r.dep) {
			a.need(r, "`"+r.dep+"` is in package.json")
		}
	}
	if has("better-sqlite3") || has("sqlite3") {
		a.warn("data_on_disk", "It uses SQLite, which keeps its data in a file on the app's disk. That file is lost every time the app moves or redeploys.", f.file("package.json"))
	}
	if p.workspaceDep != "" {
		a.warn("workspace_dep", "It depends on `"+p.workspaceDep+"` from elsewhere in this repository, but only this folder is built, so the build will fail.", f.file("package.json"))
	}
	return true
}

func astroServer(p *packageJSON) bool {
	for dep := range p.deps {
		if strings.HasPrefix(dep, "@astrojs/") && (strings.HasSuffix(dep, "node") || strings.HasSuffix(dep, "vercel") ||
			strings.HasSuffix(dep, "netlify") || strings.HasSuffix(dep, "cloudflare")) {
			return true
		}
	}
	return false
}

func nodeManager(p *packageJSON, f *folder) string {
	name, _, _ := strings.Cut(p.manager, "@")
	switch name {
	case "npm", "pnpm", "yarn", "bun":
		return name
	}
	switch {
	case f.has("pnpm-lock.yaml"):
		return "pnpm"
	case f.has("bun.lockb", "bun.lock"):
		return "bun"
	case f.has("yarn.lock", ".yarnrc.yml"):
		return "yarn"
	}
	return "npm"
}

func managerReason(p *packageJSON, f *folder, manager string) string {
	if p.manager != "" {
		return "`packageManager` in package.json"
	}
	if lock := f.first("pnpm-lock.yaml", "bun.lockb", "bun.lock", "yarn.lock", ".yarnrc.yml", "package-lock.json"); lock != "" {
		return "`" + lock + "` is in this folder"
	}
	return "no lock file, so " + manager + " by default"
}

func nodeVersion(p *packageJSON, d *detector, f *folder) string {
	v := p.nodeVersion
	if n := f.first(".nvmrc", ".node-version"); v == "" && n != "" {
		v = d.r.text(f.file(n))
	}
	return clip(strings.TrimPrefix(strings.TrimSpace(v), "v"))
}

// --- what apps depend on

type needRule struct {
	dep, kind, name string
	variable        *regexp.Regexp // the kind of name its address goes in
}

var (
	mongoVar = regexp.MustCompile(`MONGO|^(DB|DATABASE)_(URL|URI)$`)
	sqlVar   = regexp.MustCompile(`POSTGRES|^PG|MYSQL|^(DB|DATABASE)_(URL|URI)$`)
	redisVar = regexp.MustCompile(`REDIS|CACHE_URL|VALKEY`)
	amqpVar  = regexp.MustCompile(`AMQP|RABBIT`)
	kafkaVar = regexp.MustCompile(`KAFKA`)
)

var nodeNeeds = []needRule{
	{"mongoose", "database", "MongoDB", mongoVar}, {"mongodb", "database", "MongoDB", mongoVar},
	{"pg", "database", "PostgreSQL", sqlVar}, {"postgres", "database", "PostgreSQL", sqlVar},
	{"mysql2", "database", "MySQL", sqlVar}, {"mysql", "database", "MySQL", sqlVar},
	{"@prisma/client", "database", "SQL database", sqlVar}, {"sequelize", "database", "SQL database", sqlVar},
	{"typeorm", "database", "SQL database", sqlVar}, {"knex", "database", "SQL database", sqlVar},
	{"ioredis", "cache", "Redis", redisVar}, {"redis", "cache", "Redis", redisVar},
	{"bullmq", "queue", "Redis", redisVar}, {"bull", "queue", "Redis", redisVar},
	{"amqplib", "queue", "RabbitMQ", amqpVar}, {"kafkajs", "queue", "Kafka", kafkaVar},
}

var pythonNeeds = []needRule{
	{"psycopg2", "database", "PostgreSQL", sqlVar}, {"psycopg2-binary", "database", "PostgreSQL", sqlVar},
	{"psycopg", "database", "PostgreSQL", sqlVar}, {"asyncpg", "database", "PostgreSQL", sqlVar},
	{"pymongo", "database", "MongoDB", mongoVar}, {"motor", "database", "MongoDB", mongoVar},
	{"mysqlclient", "database", "MySQL", sqlVar}, {"pymysql", "database", "MySQL", sqlVar},
	{"sqlalchemy", "database", "SQL database", sqlVar},
	{"redis", "cache", "Redis", redisVar}, {"celery", "queue", "Redis", redisVar},
}

var goNeeds = []needRule{
	{"github.com/lib/pq", "database", "PostgreSQL", sqlVar}, {"github.com/jackc/pgx", "database", "PostgreSQL", sqlVar},
	{"go.mongodb.org/mongo-driver", "database", "MongoDB", mongoVar}, {"github.com/go-sql-driver/mysql", "database", "MySQL", sqlVar},
	{"gorm.io/gorm", "database", "SQL database", sqlVar}, {"github.com/redis/go-redis", "cache", "Redis", redisVar},
}

var rubyNeeds = []needRule{
	{"pg", "database", "PostgreSQL", sqlVar}, {"mysql2", "database", "MySQL", sqlVar},
	{"mongoid", "database", "MongoDB", mongoVar}, {"redis", "cache", "Redis", redisVar}, {"sidekiq", "queue", "Redis", redisVar},
}

// need adds what the rule stands for, once for each thing needed.
func (a *App) need(r needRule, reason string) {
	for _, n := range a.Needs {
		if n.Name == r.name {
			return
		}
	}
	a.Needs = append(a.Needs, Need{Kind: r.kind, Name: r.name, Reason: reason, match: r.variable})
}

// --- other languages

// usesDep looks for a package's name as a whole word in a dependency file.
func usesDep(text, dep string) bool {
	re := regexp.MustCompile(`(?im)(^|["'\s:/])` + regexp.QuoteMeta(dep) + `($|["'\s=<>!~;\[,:/])`)
	return re.MatchString(text)
}

func (d *detector) depsText(f *folder, names ...string) string {
	var b strings.Builder
	for _, n := range names {
		if f.names[n] {
			b.WriteString(d.r.text(f.file(n)))
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func (d *detector) needs(a *App, text string, rules []needRule, file string) {
	for _, r := range rules {
		if usesDep(text, r.dep) {
			a.need(r, "`"+r.dep+"` is in "+file)
		}
	}
}

func (d *detector) python(a *App, f *folder) bool {
	text := d.depsText(f, "requirements.txt", "pyproject.toml", "Pipfile")
	file := f.first("requirements.txt", "pyproject.toml", "Pipfile")
	main := f.first("main.py", "app.py", "start.py", "bot.py", "hello.py", "server.py")
	uses := func(dep string) bool { return usesDep(text, dep) }
	switch {
	case f.has("manage.py") && uses("django"):
		a.set("django", "Django", KindBackend, "Python", "`manage.py`, and `django` in "+file)
		if m := d.wsgiModule(f); m != "" {
			a.Start = "python manage.py migrate && gunicorn --bind 0.0.0.0:${PORT:-8000} " + m + ":application"
			a.why("Start", "Railpack's way of starting Django, with `"+m+"` from wsgi.py")
		}
		if !uses("gunicorn") {
			a.warn("no_server", "Django is started with gunicorn, but `gunicorn` is not in its requirements.", f.file(file))
		}
		a.why("Port", "Railpack starts it on $PORT")
	case uses("fastapi"):
		a.set("fastapi", "FastAPI", KindBackend, "Python", "`fastapi` is in "+file)
		switch {
		case main != "" && uses("uvicorn"):
			a.Start = "uvicorn main:app --host 0.0.0.0 --port ${PORT:-8000}"
			a.why("Start", "Railpack's way of starting FastAPI")
			a.why("Port", "Railpack starts it on $PORT")
		case main != "":
			a.Start = "python " + main
			a.why("Start", "`"+main+"`, since `uvicorn` is not in its requirements")
		}
	case uses("flask"):
		a.set("flask", "Flask", KindBackend, "Python", "`flask` is in "+file)
		switch {
		case main != "" && uses("gunicorn"):
			a.Start = "gunicorn --bind 0.0.0.0:${PORT:-8000} main:app"
			a.why("Start", "Railpack's way of starting Flask")
			a.why("Port", "Railpack starts it on $PORT")
		case main != "":
			a.Start = "python " + main
			a.why("Start", "`"+main+"`, since `gunicorn` is not in its requirements")
		}
	case uses("streamlit"):
		a.set("streamlit", "Streamlit", KindFullstack, "Python", "`streamlit` is in "+file)
	default:
		if main == "" {
			return false // only tooling
		}
		a.set("python", "Python", KindBackend, "Python", "`"+main+"` is in this folder")
		a.Start = "python " + main
		a.why("Start", "`"+main+"`, the first of the entry files Railpack looks for")
	}
	if v := strings.TrimSpace(d.r.text(f.file(".python-version"))); v != "" {
		a.Runtime = "Python " + clip(v)
	}
	if file != "" {
		d.needs(a, text, pythonNeeds, file)
	}
	return true
}

// wsgiModule finds Django's project package, the folder holding wsgi.py.
func (d *detector) wsgiModule(f *folder) string {
	prefix := ""
	if f.path != "" {
		prefix = f.path + "/"
	}
	for _, x := range d.files {
		rest, ok := strings.CutPrefix(x.Path, prefix)
		if !ok {
			continue
		}
		if pkg, ok := strings.CutSuffix(rest, "/wsgi.py"); ok && !strings.Contains(pkg, "/") {
			return pkg + ".wsgi"
		}
	}
	return ""
}

func (d *detector) ruby(a *App, f *folder) bool {
	text := d.r.text(f.file("Gemfile"))
	switch {
	case usesDep(text, "rails"):
		a.set("rails", "Rails", KindBackend, "Ruby", "`rails` is in the Gemfile")
		a.Build = "bundle exec rake assets:precompile"
		a.Start = "bundle exec bin/rails server -b 0.0.0.0 -p ${PORT:-3000}"
		a.why("Start", "Railpack's way of starting Rails")
		a.why("Port", "Railpack starts it on $PORT")
		a.sized("medium", "Rails needs more memory than a small app has")
	case usesDep(text, "sinatra"):
		a.set("sinatra", "Sinatra", KindBackend, "Ruby", "`sinatra` is in the Gemfile")
	case f.has("config.ru"):
		a.set("rack", "Rack", KindBackend, "Ruby", "`config.ru` is in this folder")
	default:
		return false
	}
	d.needs(a, text, rubyNeeds, "the Gemfile")
	return true
}

func (d *detector) golang(a *App, f *folder) bool {
	text := d.r.text(f.file("go.mod"))
	hasMain := f.has("main.go")
	prefix := ""
	if f.path != "" {
		prefix = f.path + "/"
	}
	for _, x := range d.files {
		if rest, ok := strings.CutPrefix(x.Path, prefix+"cmd/"); ok && strings.HasSuffix(rest, "/main.go") {
			hasMain = true
			break
		}
	}
	if !hasMain {
		return false // a library
	}
	name, id := "Go", "go"
	for _, c := range [][3]string{{"github.com/gin-gonic/gin", "gin", "Gin"}, {"github.com/labstack/echo", "echo", "Echo"},
		{"github.com/gofiber/fiber", "fiber", "Fiber"}, {"github.com/go-chi/chi", "chi", "chi"}} {
		if strings.Contains(text, c[0]) {
			id, name = c[1], c[2]
			break
		}
	}
	a.set(id, name, KindBackend, "Go", "`go.mod` and a main package")
	if m := regexp.MustCompile(`(?m)^go\s+(\d+\.\d+)`).FindStringSubmatch(text); m != nil {
		a.Runtime = "Go " + m[1]
	}
	d.needs(a, text, goNeeds, "go.mod")
	return true
}

func (d *detector) php(a *App, f *folder) bool {
	text := d.r.text(f.file("composer.json"))
	switch {
	case strings.Contains(text, `"laravel/framework"`):
		a.set("laravel", "Laravel", KindBackend, "PHP", "`laravel/framework` is in composer.json")
		a.why("Port", "Railpack starts it on $PORT")
	case strings.Contains(text, `"symfony/framework-bundle"`):
		a.set("symfony", "Symfony", KindBackend, "PHP", "`symfony/framework-bundle` is in composer.json")
	case f.has("index.php"):
		a.set("php", "PHP", KindBackend, "PHP", "`index.php` is in this folder")
	default:
		return false
	}
	return true
}

func (d *detector) java(a *App, f *folder) bool {
	text := d.depsText(f, "pom.xml", "build.gradle", "build.gradle.kts")
	if strings.Contains(text, "spring-boot") {
		a.set("spring-boot", "Spring Boot", KindBackend, "Java", "`spring-boot` is in the build file")
	} else {
		a.set("java", "Java", KindBackend, "Java", "a Maven or Gradle build file")
	}
	a.sized("large", "a Java server needs more memory than the smaller sizes have")
	return true
}

func (d *detector) rust(a *App, f *folder) bool {
	text := d.r.text(f.file("Cargo.toml"))
	id, name := "rust", "Rust"
	for _, c := range [][2]string{{"axum", "Axum"}, {"actix-web", "Actix Web"}, {"rocket", "Rocket"}} {
		if usesDep(text, c[0]) {
			id, name = c[0], c[1]
			break
		}
	}
	a.set(id, name, KindBackend, "Rust", "`Cargo.toml`")
	return true
}

func (d *detector) elixir(a *App, f *folder) bool {
	if strings.Contains(d.r.text(f.file("mix.exs")), ":phoenix") {
		a.set("phoenix", "Phoenix", KindBackend, "Elixir", "`:phoenix` is in mix.exs")
	} else {
		a.set("elixir", "Elixir", KindBackend, "Elixir", "`mix.exs`")
	}
	return true
}

func csproj(f *folder) string {
	var found []string
	for n := range f.names {
		if strings.HasSuffix(n, ".csproj") {
			found = append(found, n)
		}
	}
	sort.Strings(found)
	if len(found) == 0 {
		return ""
	}
	return found[0]
}

func (d *detector) dotnet(a *App, f *folder) bool {
	if strings.Contains(d.r.text(f.file(csproj(f))), "Microsoft.NET.Sdk.Web") {
		a.set("aspnet", "ASP.NET Core", KindBackend, ".NET", "`Microsoft.NET.Sdk.Web` is in the project file")
		return true
	}
	return false // a library or a tool
}

var exposeRe = regexp.MustCompile(`(?im)^\s*EXPOSE\s+(\d{2,5})`)

// dockerfile: the builder uses a Dockerfile if the folder has one, whatever
// else is there, so the commands are the Dockerfile's.
func (d *detector) dockerfile(a *App, f *folder, known bool) {
	if !known {
		a.set(frameworkDocker, "Docker", KindBackend, "", "a `Dockerfile` and nothing else we recognize")
	}
	a.Builder = BuilderDockerfile
	a.Build, a.Start, a.Output, a.Static, a.PackageManager = "", "", "", false, ""
	a.Reasons = withoutReasons(a.Reasons, "Build", "Start", "Port", "Package manager")
	a.why("Build", "the `Dockerfile` in this folder is used instead of Railpack")
	all := exposeRe.FindAllStringSubmatch(d.r.text(f.file("Dockerfile")), -1)
	if len(all) == 0 {
		a.why("Port", "the Dockerfile has no `EXPOSE`, so we expect it to listen on $PORT")
		return
	}
	if n, err := strconv.Atoi(all[len(all)-1][1]); err == nil && n > 0 && n < 65536 {
		a.Port = n
		a.why("Port", "`EXPOSE "+all[len(all)-1][1]+"` in the Dockerfile")
	}
}

func withoutReasons(rs []Reason, about ...string) []Reason {
	out := rs[:0]
	for _, r := range rs {
		drop := false
		for _, a := range about {
			drop = drop || r.About == a
		}
		if !drop {
			out = append(out, r)
		}
	}
	return out
}
