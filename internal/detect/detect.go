// Package detect works out what a repository holds before anything is built:
// its apps, their frameworks and commands, the variables they read and what
// they depend on.
//
// It only reads files, and what it reads is untrusted: nothing here builds or
// runs them, and a variable's value never leaves this package, only its name.
// Railpack still does the real build, so the commands predicted here must be
// the ones it would choose (rules.go follows its code; TestMatchesRailpack
// holds what it actually did).
package detect

import (
	"context"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// RulesVersion goes up whenever the rules change, so a result saved for a
// commit is not reused after that.
const RulesVersion = 2 // 2: ARM-only choices (platform.go)

const (
	KindFrontend  = "frontend"
	KindBackend   = "backend"
	KindFullstack = "fullstack"

	BuilderRailpack   = "railpack"
	BuilderDockerfile = "dockerfile"

	// DefaultPort is what an app that listens on $PORT is given (cp.sourcePort).
	DefaultPort = 8080
)

const (
	maxDepth       = 3         // folders below the root that can hold an app
	maxFolders     = 150       // folders with a manifest that are looked at
	maxApps        = 20        // apps reported
	maxFileSize    = 512 << 10 // larger files are not read
	maxReads       = 400       // files read for one repository
	maxSourceFiles = 60        // source files read for one app
	parallelReads  = 12        // files read at once
	maxSourceSize  = 256 << 10 // larger source files are generated or bundled
	maxExamplePath = 200       // longest path taken from an example value
	maxVariables   = 60        // variables reported for one app (an app may have 64)
	maxQuoted      = 120       // longest piece of a repository quoted in a reason
)

// File is one file in a repository.
type File struct {
	Path string
	Size int64
}

// Repo is what detection needs from a repository: GitHub in production, a map
// in tests. Files lists every file and is already in memory; Read may be slow.
type Repo interface {
	Files() []File
	Read(ctx context.Context, path string) ([]byte, error)
}

// Result is everything found in a repository.
type Result struct {
	Apps     []*App    `json:"apps"`
	Warnings []Finding `json:"warnings,omitempty"` // about the repository as a whole
	Files    int       `json:"files"`              // files in the repository
	Read     int       `json:"read"`               // files actually read
	// Partial: some source files could not be read in time, so variables and
	// warnings may be missing. The apps themselves are still right.
	Partial bool `json:"partial,omitempty"`
}

// App is one deployable app and what we predict about it. A prediction always
// comes with its reason, in Reasons.
type App struct {
	Folder         string     `json:"folder"` // "" for the repository's root
	Name           string     `json:"name"`   // from the folder; "" for the root
	Framework      string     `json:"framework"`
	FrameworkName  string     `json:"framework_name"`
	Kind           string     `json:"kind"`
	Runtime        string     `json:"runtime,omitempty"` // Node 20, Python 3.12
	Builder        string     `json:"builder"`
	PackageManager string     `json:"package_manager,omitempty"`
	Build          string     `json:"build,omitempty"`  // empty: no build step, or worked out at build time
	Start          string     `json:"start,omitempty"`  // empty: a static site, or worked out at build time
	Output         string     `json:"output,omitempty"` // a static site: the folder it is served from
	Static         bool       `json:"static,omitempty"`
	Port           int        `json:"port"`
	Route          string     `json:"route"` // where it would sit under one address: "/" or "/api"
	Size           string     `json:"size"`
	Env            []Variable `json:"env,omitempty"`
	Needs          []Need     `json:"needs,omitempty"`
	Reasons        []Reason   `json:"reasons"`
	Warnings       []Finding  `json:"warnings,omitempty"`
	Scanned        int        `json:"scanned"`      // source files read
	SourceFiles    int        `json:"source_files"` // source files it has

	mounts map[string]int // where a backend mounts its routes, and how often
}

// Reason says why we predicted something.
type Reason struct {
	About string `json:"about"`
	Why   string `json:"why"`
}

// Finding is something the owner should know before deploying.
type Finding struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	File    string `json:"file,omitempty"`
}

// Variable is an environment variable the app reads: its name, never a value.
type Variable struct {
	Name string `json:"name"`
	// Secret: it should be stored as a secret. Secrets never reach a build.
	Secret bool `json:"secret,omitempty"`
	// BuildTime: baked into the app when it is built (VITE_… and the like).
	BuildTime bool   `json:"build_time,omitempty"`
	Optional  bool   `json:"optional,omitempty"`
	From      string `json:"from"`           // the file it was found in
	Wire      *Wire  `json:"wire,omitempty"` // it holds another app's address

	listed      bool   // it is in an example file
	exampleURL  bool   // the example file's value is an address
	examplePath string // and this is its path
}

// Wire says a variable holds the address of another app in the repository.
type Wire struct {
	To   string `json:"to"`             // backend or frontend
	Path string `json:"path,omitempty"` // added after the address; never ends in a slash
	// Sure: we can see how the code uses it. If not, the value is left for the
	// owner to fill in, since a wrong one is baked in by the build.
	Sure bool   `json:"sure"`
	Why  string `json:"why"`
}

// Need is something the app depends on that it cannot run without or that it
// expects to find running, such as a database.
type Need struct {
	Kind     string `json:"kind"` // database, cache, queue
	Name     string `json:"name"` // MongoDB
	Reason   string `json:"reason"`
	Variable string `json:"variable,omitempty"` // holds its address
	Optional bool   `json:"optional,omitempty"`

	match *regexp.Regexp // the kind of name that holds its address
}

// folder is a folder that may hold an app.
type folder struct {
	path  string          // "" for the root
	names map[string]bool // the files directly in it
}

func (f *folder) file(name string) string { return path.Join(f.path, name) }

func (f *folder) has(names ...string) bool {
	for _, n := range names {
		if f.names[n] {
			return true
		}
	}
	return false
}

func (f *folder) first(names ...string) string {
	for _, n := range names {
		if f.names[n] {
			return n
		}
	}
	return ""
}

// reader reads files once, several at a time, and keeps what it read.
type reader struct {
	repo  Repo
	sizes map[string]int64
	mu    sync.Mutex
	cache map[string][]byte
	count int
}

// fetch reads paths into the cache and returns the first error. It carries on
// past a failed file, so what could be read is there either way.
func (r *reader) fetch(ctx context.Context, paths []string) error {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
		slots = make(chan struct{}, parallelReads)
	)
	for _, p := range paths {
		r.mu.Lock()
		_, have := r.cache[p]
		over := r.count >= maxReads
		if !have && !over && r.sizes[p] <= maxFileSize {
			r.cache[p] = nil // claimed, so it is read once
			r.count++
		} else {
			have = true
		}
		r.mu.Unlock()
		if have {
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()
		}
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			defer func() { <-slots }()
			b, err := r.repo.Read(ctx, p)
			if err != nil {
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
				return
			}
			r.mu.Lock()
			r.cache[p] = b
			r.mu.Unlock()
		}(p)
	}
	wg.Wait()
	return first
}

func (r *reader) text(p string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.cache[p])
}

type detector struct {
	files []File
	r     *reader
	res   *Result
}

func (d *detector) warn(code, message, file string) {
	d.res.Warnings = append(d.res.Warnings, Finding{Code: code, Message: message, File: file})
}

func (a *App) why(about, why string) { a.Reasons = append(a.Reasons, Reason{about, why}) }

func (a *App) warn(code, message, file string) {
	for _, w := range a.Warnings {
		if w.Code == code && w.File == file {
			return
		}
	}
	a.Warnings = append(a.Warnings, Finding{Code: code, Message: message, File: file})
}

// Detect looks through repo. Only trouble reading the manifests is an error:
// they say what the apps are. Anything after that makes the result Partial.
func Detect(ctx context.Context, repo Repo) (*Result, error) {
	files := repo.Files()
	sizes := make(map[string]int64, len(files))
	for _, f := range files {
		sizes[f.Path] = f.Size
	}
	d := &detector{files: files, r: &reader{repo: repo, sizes: sizes, cache: map[string][]byte{}},
		res: &Result{Apps: []*App{}, Files: len(files)}}

	folders := d.foldersOf(files)
	var wanted []string
	for _, f := range folders {
		for n := range f.names {
			if manifests[n] || strings.HasSuffix(n, ".csproj") {
				wanted = append(wanted, f.file(n))
			}
		}
	}
	sort.Strings(wanted)
	if err := d.r.fetch(ctx, wanted); err != nil {
		return nil, err
	}

	var apps []*App
	for _, f := range folders {
		if a := d.analyze(f); a != nil {
			apps = append(apps, a)
		}
	}
	apps = dropWrappers(apps)
	if len(apps) > maxApps {
		d.warn("many_apps", "This repository holds more apps than we list: only the first 20 are shown.", "")
		apps = apps[:maxApps]
	}
	d.scan(ctx, apps)
	d.checkPlatforms(ctx, apps)
	link(apps, d)
	d.checkEnvFiles(files)
	d.res.Apps = append(d.res.Apps, apps...)
	d.res.Read = d.r.count
	return d.res, nil
}

// foldersOf groups the repository's files by folder, leaving out folders no
// app is in and those too deep to look at.
func (d *detector) foldersOf(files []File) []*folder {
	by := map[string]*folder{}
	for _, f := range files {
		dir, name := path.Split(f.Path)
		dir = strings.TrimSuffix(dir, "/")
		if skippedFolder(dir) || (dir != "" && strings.Count(dir, "/") >= maxDepth) {
			continue
		}
		if by[dir] == nil {
			by[dir] = &folder{path: dir, names: map[string]bool{}}
		}
		by[dir].names[name] = true
	}
	out := make([]*folder, 0, len(by))
	for _, f := range by {
		if f.path == "" || hasManifest(f) {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	if len(out) > maxFolders {
		d.warn("many_folders", "This repository is too large to look through completely: some folders were skipped.", "")
		out = out[:maxFolders]
	}
	return out
}

// skippedFolder: nothing in this folder is an app of its own.
func skippedFolder(dir string) bool {
	if dir == "" {
		return false
	}
	for _, s := range strings.Split(dir, "/") {
		if strings.HasPrefix(s, ".") || skipFolders[strings.ToLower(s)] {
			return true
		}
	}
	return false
}

func hasManifest(f *folder) bool {
	for n := range f.names {
		if appFiles[n] || strings.HasSuffix(n, ".csproj") {
			return true
		}
	}
	return false
}

// dropWrappers removes what isn't an app after all once the rest are known: a
// root whose package.json only starts the real apps, and an index.html that
// belongs to the app around it (Angular's src/index.html).
func dropWrappers(apps []*App) []*App {
	if len(apps) > 1 && apps[0].Folder == "" && apps[0].Framework == frameworkNode {
		apps = apps[1:]
	}
	out := apps[:0:0]
	for _, a := range apps {
		inside := false
		for _, o := range apps {
			inside = inside || (o != a && a.Framework == frameworkStatic && strings.HasPrefix(a.Folder+"/", prefixOf(o)))
		}
		if !inside {
			out = append(out, a)
		}
	}
	return out
}

// ProjectName makes a name from the repository's: lowercase, and short enough
// that "-frontend" still fits in an app's 30 characters.
func ProjectName(repo string) string {
	s := slug(repo)
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		s = strings.Trim("app-"+s, "-")
	}
	const most = 21
	if len(s) <= most {
		return s
	}
	cut := strings.LastIndexByte(s[:most+1], '-')
	if cut < 8 { // no sensible place to cut: a word that long
		cut = most
	}
	return strings.TrimRight(s[:cut], "-")
}

// clip shortens text taken from a repository before it is quoted back.
func clip(s string) string {
	if len(s) > maxQuoted {
		return s[:maxQuoted] + "…"
	}
	return s
}

func slug(s string) string {
	var b strings.Builder
	dash := true // no dash at the start
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}
