package detect

import (
	"context"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The second look: each app's source and example files, for the variables it
// reads, the port it listens on and what would go wrong once it is deployed.

var sourceExts = map[string]bool{
	".js": true, ".jsx": true, ".ts": true, ".tsx": true, ".mjs": true, ".cjs": true, ".vue": true, ".svelte": true,
	".py": true, ".go": true, ".rb": true, ".php": true, ".java": true, ".kt": true, ".rs": true, ".ex": true, ".exs": true, ".cs": true,
}

// firstRead: files with these names usually hold the config, so a repository
// with more source than we read still gives up its variables.
var firstRead = regexp.MustCompile(`(?i)(env|config|setting|server|index|main|app|api|client|http|axios|constant|db|database|redis|multer|upload)`)

var (
	testFile     = regexp.MustCompile(`(?i)(\.(test|spec)\.|_test\.|\.min\.|\.d\.ts$)`)
	exampleEnv   = regexp.MustCompile(`(?i)^(\.env\.(example|sample|template|dist|defaults)|\.env\.[a-z]+\.(example|sample)|(example|sample)\.env|env\.(example|sample))$`)
	committedEnv = regexp.MustCompile(`^\.env(\.(local|development|dev|production|prod|staging))?(\.local)?$`)
	envLine      = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)
	commentedVar = regexp.MustCompile(`^\s*#\s*([A-Z_][A-Z0-9_]*)=`)
)

// sourcesOf lists an app's source files, most likely to hold config first, and
// how many it has in all. The folders of other apps inside it are not its own.
func sourcesOf(a *App, files []File, apps []*App) (read []string, total int) {
	var found []string
	for _, f := range files {
		if !inApp(f.Path, a, apps) {
			continue
		}
		rest := strings.TrimPrefix(f.Path, prefixOf(a))
		dir, name := path.Split(rest)
		www := rest == "bin/www" // Express's generator starts here
		if !www && (skippedFolder(strings.TrimSuffix(dir, "/")) || !sourceExts[path.Ext(name)] || testFile.MatchString(name)) {
			continue
		}
		if f.Size > maxSourceSize {
			continue
		}
		found = append(found, f.Path)
	}
	rank := func(p string) int {
		if firstRead.MatchString(path.Base(p)) {
			return 0
		}
		return 1
	}
	sort.Slice(found, func(i, j int) bool {
		if ri, rj := rank(found[i]), rank(found[j]); ri != rj {
			return ri < rj
		}
		if di, dj := strings.Count(found[i], "/"), strings.Count(found[j], "/"); di != dj {
			return di < dj
		}
		return found[i] < found[j]
	})
	total = len(found)
	if len(found) > maxSourceFiles {
		found = found[:maxSourceFiles]
	}
	return found, total
}

func prefixOf(a *App) string {
	if a.Folder == "" {
		return ""
	}
	return a.Folder + "/"
}

func inApp(p string, a *App, apps []*App) bool {
	if !strings.HasPrefix(p, prefixOf(a)) {
		return false
	}
	for _, o := range apps {
		if o != a && o.Folder != "" && strings.HasPrefix(o.Folder+"/", prefixOf(a)) && strings.HasPrefix(p, o.Folder+"/") {
			return false
		}
	}
	return true
}

// envFilesOf finds an app's example files, and any real .env committed with
// it, no more than one folder down.
func envFilesOf(a *App, files []File, apps []*App) (examples, real []string) {
	for _, f := range files {
		if !inApp(f.Path, a, apps) {
			continue
		}
		rest := strings.TrimPrefix(f.Path, prefixOf(a))
		if strings.Count(rest, "/") > 1 {
			continue
		}
		switch name := path.Base(rest); {
		case exampleEnv.MatchString(name):
			examples = append(examples, f.Path)
		case committedEnv.MatchString(name):
			real = append(real, f.Path)
		}
	}
	return examples, real
}

// scan reads each app's files. A file that can't be read costs only what it
// would have told us, so failures here make the result Partial, not an error.
func (d *detector) scan(ctx context.Context, apps []*App) {
	type plan struct {
		examples, real, sources []string
	}
	plans := map[*App]plan{}
	var wanted []string
	for _, a := range apps {
		var p plan
		p.sources, a.SourceFiles = sourcesOf(a, d.files, apps)
		p.examples, p.real = envFilesOf(a, d.files, apps)
		plans[a] = p
		wanted = append(append(append(wanted, p.examples...), p.real...), p.sources...)
	}
	if err := d.r.fetch(ctx, wanted); err != nil {
		d.res.Partial = true
	}
	for _, a := range apps {
		p := plans[a]
		seen := map[string]*Variable{}
		var order []string
		add := func(v Variable) *Variable {
			if have := seen[v.Name]; have != nil {
				if !have.listed { // an example file says what it means; code only hints
					have.Optional = have.Optional && v.Optional
				}
				return have
			}
			if ignoredVariable(v.Name) {
				return nil
			}
			classify(&v)
			nv := v
			seen[v.Name] = &nv
			order = append(order, v.Name)
			return &nv
		}
		for _, f := range p.examples {
			readExample(d.r.text(f), f, true, add)
		}
		for _, f := range p.real {
			readExample(d.r.text(f), f, false, add) // real values: only the names are taken
		}
		listens := listening{}
		for _, f := range p.sources {
			text := d.r.text(f)
			if text == "" {
				continue
			}
			a.Scanned++
			readSource(text, f, a, add, &listens)
		}
		a.settlePort(&listens)
		for _, n := range order {
			a.Env = append(a.Env, *seen[n])
		}
		if len(a.Env) > maxVariables {
			a.Env = a.Env[:maxVariables]
			a.warn("many_variables", "It reads more variables than we list: only the first 60 are shown.", "")
		}
		for i := range a.Env {
			if a.Env[i].BuildTime && secretName(publicRe.ReplaceAllString(a.Env[i].Name, "")) && riskyPublic.MatchString(a.Env[i].Name) {
				a.warn("public_secret", "`"+a.Env[i].Name+"` looks like a secret, but this name puts it in the JavaScript every visitor downloads.", a.Env[i].From)
			}
		}
		a.linkNeeds()
	}
}

// readExample takes the names out of a .env-style file. With shapes, an
// example value is looked at to see whether it is an address, and only its
// path is kept. A real .env gets no such look: its values are left alone.
func readExample(text, file string, shapes bool, add func(Variable) *Variable) {
	optional := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			optional = false
			continue
		case commentedVar.MatchString(line):
			add(Variable{Name: commentedVar.FindStringSubmatch(line)[1], Optional: true, From: file, listed: true})
			continue
		case strings.HasPrefix(trimmed, "#"):
			optional = optional || strings.Contains(strings.ToLower(trimmed), "optional")
			continue
		}
		m := envLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		v := add(Variable{Name: m[1], Optional: optional, From: file, listed: true})
		if v == nil || !shapes {
			continue
		}
		value := strings.Trim(strings.TrimSpace(m[2]), `"'`)
		if u, err := url.Parse(value); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") && len(u.Path) <= maxExamplePath {
			v.exampleURL, v.examplePath = true, strings.TrimRight(u.Path, "/")
		}
	}
}

type varPattern struct {
	re      *regexp.Regexp
	callArg bool // a second argument to the call is a default
}

var varPatterns = []varPattern{
	{regexp.MustCompile(`process\.env\.([A-Za-z_][A-Za-z0-9_]*)`), false},
	{regexp.MustCompile("process\\.env\\[\\s*[\"'`]([A-Za-z_][A-Za-z0-9_]*)[\"'`]\\s*\\]"), false},
	{regexp.MustCompile(`import\.meta\.env\.([A-Za-z_][A-Za-z0-9_]*)`), false},
	{regexp.MustCompile(`os\.environ\[\s*["']([A-Za-z_][A-Za-z0-9_]*)["']\s*\]`), false},
	{regexp.MustCompile(`os\.(?:environ\.get|getenv)\(\s*["']([A-Za-z_][A-Za-z0-9_]*)["']`), true},
	{regexp.MustCompile(`os\.(?:Getenv|LookupEnv)\(\s*"([A-Za-z_][A-Za-z0-9_]*)"`), false},
	{regexp.MustCompile(`ENV\[\s*["']([A-Za-z_][A-Za-z0-9_]*)["']\s*\]`), false},
	{regexp.MustCompile(`ENV\.fetch\(\s*["']([A-Za-z_][A-Za-z0-9_]*)["']`), true},
	{regexp.MustCompile(`\b(?:env|getenv|config)\(\s*['"]([A-Z][A-Z0-9_]*)['"]`), true},
	{regexp.MustCompile(`System\.getenv\(\s*"([A-Za-z_][A-Za-z0-9_]*)"`), false},
	{regexp.MustCompile(`env::var\(\s*"([A-Za-z_][A-Za-z0-9_]*)"`), false},
}

var (
	destructured = regexp.MustCompile(`\{([^{}]{1,1000})\}\s*=\s*process\.env\b`)
	hasFallback  = regexp.MustCompile(`^\s*(\|\||\?\?)`)
	nextArg      = regexp.MustCompile(`^\s*,`)

	readsPort = regexp.MustCompile(`process\.env\.PORT\b|process\.env\[.PORT.\]|\bPORT\b[^\n]{0,20}=\s*process\.env|os\.(environ|getenv)[^\n]{0,12}PORT|Getenv\("PORT"\)|ENV[^\n]{0,10}PORT`)
	fixedPort = []*regexp.Regexp{
		regexp.MustCompile(`\.listen\(\s*(\d{2,5})\b`),
		regexp.MustCompile(`(?:const|let|var)\s+(?i:port)\s*=\s*(\d{2,5})\b`),
		regexp.MustCompile(`\.run\([^)\n]*port\s*=\s*(\d{2,5})\b`),
		regexp.MustCompile(`ListenAndServe\(\s*"[^"]*:(\d{2,5})"`),
		regexp.MustCompile(`\.(?:Run|Start)\(\s*":(\d{2,5})"`),
	}

	diskUpload = regexp.MustCompile(`multer\.diskStorage|multer\(\s*\{\s*dest\s*:`)
	mountRe    = regexp.MustCompile("\\b(?:app|router|server)\\.(?:use|register)\\(\\s*[\"'`](/api[^\"'`]*)[\"'`]")
	localURL   = regexp.MustCompile(`https?://(localhost|127\.0\.0\.1)[:/"'` + "`" + `]`)
	localSkip  = regexp.MustCompile(`console\.|logger\.|\blog\.|print\(|process\.env|import\.meta\.env|os\.environ|getenv|\|\||\?\?`)
	toolConfig = regexp.MustCompile(`(?i)(\.config\.|setupproxy)`)
)

type listening struct {
	envFile   string // a file that reads $PORT
	fixed     int    // a port written into the code
	fixedFile string
}

func readSource(text, file string, a *App, add func(Variable) *Variable, l *listening) {
	for _, p := range varPatterns {
		for _, m := range p.re.FindAllStringSubmatchIndex(text, -1) {
			rest := text[m[1]:min(m[1]+8, len(text))]
			add(Variable{Name: text[m[2]:m[3]], From: file, Optional: hasFallback.MatchString(rest) || (p.callArg && nextArg.MatchString(rest))})
		}
	}
	for _, m := range destructured.FindAllStringSubmatch(text, -1) {
		for _, part := range strings.Split(m[1], ",") {
			name, def, _ := strings.Cut(part, "=")
			name, _, _ = strings.Cut(name, ":")
			if name = strings.TrimSpace(name); isVarName(name) {
				add(Variable{Name: name, From: file, Optional: strings.TrimSpace(def) != ""})
			}
		}
	}
	if l.envFile == "" && readsPort.MatchString(text) {
		l.envFile = file
	}
	if l.fixed == 0 {
		for _, re := range fixedPort {
			if m := re.FindStringSubmatch(text); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && n < 65536 {
					l.fixed, l.fixedFile = n, file
					break
				}
			}
		}
	}
	if diskUpload.MatchString(text) {
		a.warn("uploads_to_disk", "Uploaded files are saved to the app's disk, and are lost every time it moves or redeploys.", file)
	}
	for _, m := range mountRe.FindAllStringSubmatch(text, -1) {
		if a.mounts == nil {
			a.mounts = map[string]int{}
		}
		a.mounts[m[1]]++
	}
	if !toolConfig.MatchString(path.Base(file)) && a.warnings("localhost_url") < 3 {
		for _, line := range strings.Split(text, "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "*") || !localURL.MatchString(t) || localSkip.MatchString(t) {
				continue
			}
			a.warn("localhost_url", "This file has a `localhost` address written into it, which won't work once the app is deployed.", file)
			break
		}
	}
}

func (a *App) warnings(code string) (n int) {
	for _, w := range a.Warnings {
		if w.Code == code {
			n++
		}
	}
	return n
}

func isVarName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if !(r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (i > 0 && r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

// settlePort decides the port from what the source showed. Reading $PORT wins:
// the platform sets it, and a number nearby is usually the local default.
func (a *App) settlePort(l *listening) {
	if a.Static || a.Builder == BuilderDockerfile {
		return
	}
	for _, r := range a.Reasons {
		if r.About == "Port" {
			return // the way it is started already gives it the port
		}
	}
	switch {
	case l.envFile != "":
		a.why("Port", "`"+l.envFile+"` reads $PORT, so it listens where we tell it to")
	case l.fixed != 0:
		a.Port = l.fixed
		a.why("Port", "`"+l.fixedFile+"` always listens on "+strconv.Itoa(l.fixed))
		a.warn("fixed_port", "It always listens on "+strconv.Itoa(l.fixed)+" and ignores $PORT. It will work, but other platforms expect $PORT.", l.fixedFile)
	default:
		a.why("Port", "we couldn't see where it listens, so we expect $PORT, the usual way")
	}
}

// linkNeeds points each need at the variable that holds its address.
func (a *App) linkNeeds() {
	for i := range a.Needs {
		for _, v := range a.Env {
			if a.Needs[i].match.MatchString(v.Name) {
				a.Needs[i].Variable, a.Needs[i].Optional = v.Name, v.Optional
				break
			}
		}
	}
}

// --- variables

// ignoredVariable: the platform or the tools set these, so nobody should be
// asked for them.
func ignoredVariable(name string) bool {
	switch name {
	case "PORT", "NODE_ENV", "RAILS_ENV", "RACK_ENV", "APP_ENV", "HOME", "PATH", "PWD", "USER", "HOSTNAME", "CI", "TZ", "LANG", "DEBUG",
		"BASE_URL", "MODE", "DEV", "PROD", "SSR", "NEXT_RUNTIME", "NEXT_PHASE", "VERCEL", "VERCEL_ENV", "VERCEL_URL":
		return true
	}
	return strings.HasPrefix(name, "npm_") || strings.HasPrefix(name, "npm_config_")
}

var (
	publicRe    = regexp.MustCompile(`^(VITE_|NEXT_PUBLIC_|NUXT_PUBLIC_|REACT_APP_|PUBLIC_|GATSBY_|EXPO_PUBLIC_|VUE_APP_)`)
	notSecretRe = regexp.MustCompile(`PUBLISHABLE|PUBLIC_KEY|_PUBLIC$`)
	secretRe    = regexp.MustCompile(`SECRET|PASSWORD|PASSWD|PWD|TOKEN|PRIVATE|CREDENTIAL|API_?KEY|ACCESS_KEY|AUTH_KEY|SIGNING|ENCRYPTION|SALT|_KEY$|^KEY$|DSN|` +
		`(^|_)(DB|DATABASE|MONGO|MONGODB|POSTGRES|PG|MYSQL|REDIS|AMQP|RABBIT|CONN|CONNECTION)[A-Z_]*(URL|URI|STRING)$`)
	riskyPublic = regexp.MustCompile(`SECRET|PASSWORD|PRIVATE`)
)

// BuildTimeName says a variable's name puts it in the app when it is built.
func BuildTimeName(name string) bool { return publicRe.MatchString(name) }

func secretName(name string) bool {
	return !notSecretRe.MatchString(name) && secretRe.MatchString(name)
}

// classify says how a variable should be stored. One with a public prefix is
// built into the page, and secrets never reach a build, so it can't be one.
func classify(v *Variable) {
	if publicRe.MatchString(v.Name) {
		v.BuildTime = true
		return
	}
	v.Secret = secretName(v.Name)
}

// --- how the apps fit together

var (
	backendAddress  = regexp.MustCompile(`^(BASE_)?(API|BACKEND|SERVER)(_(BASE|URL|URI|ORIGIN|ENDPOINT|ADDRESS|ROOT))*$`)
	frontendAddress = regexp.MustCompile(`^(FRONTEND|FRONT_END|CLIENT|WEB|CORS|CORS_ALLOWED|ALLOWED)(_(URL|URI|ORIGIN|ORIGINS|ENDPOINT))+$`)
)

// link assigns routes and works out which variables hold another app's address.
func link(apps []*App, d *detector) {
	var fronts, backs []*App
	for _, a := range apps {
		if a.Kind == KindBackend {
			backs = append(backs, a)
		} else {
			fronts = append(fronts, a)
		}
	}
	for i, a := range fronts {
		a.Route = "/"
		if i > 0 {
			a.Route = "/" + a.Name
		}
	}
	for i, a := range backs {
		switch {
		case i == 0 && len(fronts) == 0:
			a.Route = "/"
		case i == 0:
			a.Route = "/api"
		default:
			a.Route = "/api/" + a.Name
		}
	}
	if len(backs) == 0 || len(fronts) == 0 {
		return
	}
	prefix := apiPrefix(backs[0])
	for _, a := range fronts {
		var texts []string
		sources, _ := sourcesOf(a, d.files, apps)
		for _, f := range sources {
			texts = append(texts, d.r.text(f))
		}
		for i := range a.Env {
			v := &a.Env[i]
			if !backendAddress.MatchString(publicRe.ReplaceAllString(v.Name, "")) {
				continue
			}
			v.Wire = wireToBackend(v, texts, prefix)
			if len(backs) > 1 {
				v.Wire.Sure, v.Wire.Why = false, "this repository has several backends, so we can't tell which one"
			}
		}
	}
	for _, a := range backs {
		for i := range a.Env {
			v := &a.Env[i]
			if !frontendAddress.MatchString(v.Name) {
				continue
			}
			v.Wire = &Wire{To: KindFrontend, Sure: true, Why: "its name says it holds the frontend's address"}
			if len(fronts) > 1 {
				v.Wire.Sure, v.Wire.Why = false, "this repository has several frontends, so we can't tell which one"
			}
		}
	}
}

// apiPrefix is where a backend mounts most of its routes, such as /api/v1.
func apiPrefix(a *App) string {
	counts := map[string]int{}
	for mount, n := range a.mounts {
		parts := strings.Split(strings.Trim(mount, "/"), "/")
		p := "/" + parts[0]
		if len(parts) > 1 && regexp.MustCompile(`^v\d+$`).MatchString(parts[1]) {
			p += "/" + parts[1]
		}
		counts[p] += n
	}
	best, most := "", 0
	for p, n := range counts {
		if n > most || (n == most && p > best) {
			best, most = p, n
		}
	}
	return best
}

type usage struct {
	fallback *string // what the code uses if the variable isn't set
	appended string  // the path the code adds after it
}

// findUsage reads how one file uses a variable, including through a name it
// is assigned to first: const base = import.meta.env.X || ""; `${base}/api`.
func findUsage(name, text string, u *usage) {
	q := regexp.QuoteMeta(name)
	if u.fallback == nil {
		if m := regexp.MustCompile(q + "\\s*(?:\\|\\||\\?\\?)\\s*[\"'`]([^\"'`]*)[\"'`]").FindStringSubmatch(text); m != nil {
			v := m[1]
			u.fallback = &v
		}
	}
	names := []string{q}
	for _, m := range regexp.MustCompile(`(?:const|let|var)\s+(\w+)\s*=[^;\n]*\b`+q+`\b`).FindAllStringSubmatch(text, 8) {
		names = append(names, m[1])
	}
	for _, n := range names {
		if u.appended != "" {
			return
		}
		for _, re := range []string{
			"\\$\\{[^}]*\\b" + n + "\\b[^}]*\\}(/[^`\"'\\s$]*)",
			"\\b" + n + "\\s*\\+\\s*[\"'`](/[^\"'`]*)",
		} {
			if m := regexp.MustCompile(re).FindStringSubmatch(text); m != nil {
				u.appended = m[1]
				break
			}
		}
	}
}

// urlPath is the path part of what a fallback holds, without a trailing slash.
func urlPath(s string) string {
	if strings.HasPrefix(s, "/") {
		return strings.TrimRight(s, "/")
	}
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return strings.TrimRight(u.Path, "/")
	}
	return ""
}

// wireToBackend works out what a frontend's backend variable should hold. The
// address is known; what isn't is whether a path belongs after it, so this
// says Sure only when the code or the example file shows that.
func wireToBackend(v *Variable, texts []string, prefix string) *Wire {
	var u usage
	for _, t := range texts {
		findUsage(v.Name, t, &u)
	}
	w := &Wire{To: KindBackend, Sure: true}
	switch {
	case u.fallback != nil && urlPath(*u.fallback) != "":
		w.Path = urlPath(*u.fallback)
		w.Why = "the code falls back to `" + clip(*u.fallback) + "`, so the value includes the path"
	case u.fallback != nil:
		w.Why = "the code adds the rest of the path itself"
	case v.exampleURL:
		w.Path = v.examplePath
		w.Why = "the example value in `" + v.From + "` has that shape"
	case u.appended != "" && (strings.HasPrefix(u.appended, "/api") || (prefix != "" && strings.HasPrefix(u.appended, prefix))):
		w.Why = "the code adds `" + clip(u.appended) + "` after it"
	case u.appended != "" && prefix != "":
		w.Path = prefix
		w.Why = "the code adds `" + clip(u.appended) + "` after it, and the backend's routes start with `" + clip(prefix) + "`"
	default:
		w.Sure = false
		w.Why = "probably the backend's address, but we can't tell whether a path such as /api belongs after it"
	}
	return w
}

// checkEnvFiles warns about real .env files anywhere in the repository.
func (d *detector) checkEnvFiles(files []File) {
	for _, f := range files {
		if strings.Contains(f.Path, "node_modules/") {
			continue
		}
		if committedEnv.MatchString(path.Base(f.Path)) {
			d.warn("env_committed", "This file is in the repository, so anyone who can read the repository can read its values. Change any passwords or keys in it.", f.Path)
		}
	}
}
