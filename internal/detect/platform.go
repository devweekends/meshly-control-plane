package detect

import (
	"context"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// Our machines and the builder are x86 (linux/amd64). A repository made on an
// ARM computer (an Apple Silicon Mac, a Raspberry Pi) sometimes says so in a
// way that builds an image our machines can't run, or downloads a program
// that won't start on them. Each is a warning: the owner decides.

const (
	maxScripts      = 10 // shell scripts read for one app
	maxScriptDepth  = 2  // folders below the app's own that are looked in
	maxComposeFiles = 5  // compose files read for one repository
)

var (
	fromLine = regexp.MustCompile(`(?im)^[ \t]*FROM[ \t]+([^\r\n]+)`)
	// Docker's own images for one CPU type: arm64v8/node, arm32v7/nginx.
	armBase = regexp.MustCompile(`^(?:(?:docker\.io|index\.docker\.io)/)?(?:arm64v8|arm32v[5-7]|aarch64)/(.+)$`)
	urlIn   = regexp.MustCompile(`https?://[^\s"'<>()\\]+`)
	// arm64, aarch64, armv7(l), armhf, as a word of their own in an address.
	armWord = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:arm64|aarch64|armv7l?|armhf)(?:[^a-z0-9]|$)`)
	// A file that also names x86 picks one by machine: nothing to warn about.
	amdWord        = regexp.MustCompile(`(?i)amd64|x86_64|x86-64|\bx64\b`)
	composeArm     = regexp.MustCompile(`(?im)^[ \t]*platform:[ \t]*["']?(linux/arm[^\s"'#]*)`)
	composeNames   = map[string]bool{"docker-compose.yml": true, "docker-compose.yaml": true, "compose.yml": true, "compose.yaml": true}
	scriptSkipDirs = map[string]bool{
		"node_modules": true, "bower_components": true, "vendor": true, "venv": true, "env": true, "site-packages": true,
		"__pycache__": true, "test": true, "tests": true, "e2e": true, "fixtures": true, "testdata": true,
		"examples": true, "example": true, "samples": true, "sample": true,
	}
)

// checkPlatforms reads each app's Dockerfile and shell scripts, and the
// repository's compose files, for ARM-only choices.
func (d *detector) checkPlatforms(ctx context.Context, apps []*App) {
	scripts := map[*App][]string{}
	var composes, wanted []string
	for _, a := range apps {
		scripts[a] = scriptsOf(a, d.files, apps)
		wanted = append(wanted, scripts[a]...)
	}
	for _, f := range d.files {
		dir, name := path.Split(f.Path)
		dir = strings.TrimSuffix(dir, "/")
		if composeNames[name] && !skippedFolder(dir) && strings.Count(f.Path, "/") <= maxDepth && len(composes) < maxComposeFiles {
			composes = append(composes, f.Path)
		}
	}
	wanted = append(wanted, composes...)
	if err := d.r.fetch(ctx, wanted); err != nil {
		d.res.Partial = true
	}
	for _, a := range apps {
		if a.Builder == BuilderDockerfile {
			file := prefixOf(a) + "Dockerfile"
			text := d.r.text(file)
			dockerfileArm(a, text, file)
			armDownload(a, text, file)
		}
		for _, f := range scripts[a] {
			armDownload(a, d.r.text(f), f)
		}
	}
	for _, f := range composes {
		if m := composeArm.FindStringSubmatch(d.r.text(f)); m != nil {
			d.warn("arm_compose", "This file sets `platform: "+clip(m[1])+"`. Our machines are x86 (amd64), so an image built or pulled for ARM won't run here.", f)
		}
	}
}

// scriptsOf lists an app's shell scripts: in its folder and up to two below.
func scriptsOf(a *App, files []File, apps []*App) []string {
	var out []string
	for _, f := range files {
		if len(out) >= maxScripts {
			break
		}
		if !inApp(f.Path, a, apps) || path.Ext(f.Path) != ".sh" || f.Size > maxSourceSize {
			continue
		}
		dir := path.Dir(strings.TrimPrefix(f.Path, prefixOf(a)))
		if dir != "." && (strings.Count(dir, "/") >= maxScriptDepth || scriptSkipped(dir)) {
			continue
		}
		out = append(out, f.Path)
	}
	return out
}

func scriptSkipped(dir string) bool {
	for _, s := range strings.Split(dir, "/") {
		if strings.HasPrefix(s, ".") || scriptSkipDirs[strings.ToLower(s)] {
			return true
		}
	}
	return false
}

// dockerfileArm warns about stages pinned to ARM, by --platform or by an
// ARM-only base image. A platform from a variable ($BUILDPLATFORM) is fine.
func dockerfileArm(a *App, text, file string) {
	for _, m := range fromLine.FindAllStringSubmatch(text, -1) {
		image := ""
		for _, tok := range strings.Fields(m[1]) {
			if p, ok := strings.CutPrefix(strings.ToLower(tok), "--platform="); ok {
				if !strings.Contains(p, "$") && (strings.HasPrefix(p, "linux/arm") || strings.HasPrefix(p, "arm")) {
					a.warn("arm_platform", "The Dockerfile asks for an ARM build (`FROM --platform="+clip(p)+"`). Our machines are x86 (amd64), so the image wouldn't run here: remove `--platform="+clip(p)+"`.", file)
				}
				continue
			}
			if !strings.HasPrefix(tok, "--") {
				image = tok
				break
			}
		}
		if b := armBase.FindStringSubmatch(image); b != nil {
			a.warn("arm_base_image", "The Dockerfile starts from `"+clip(image)+"`, which is built only for ARM. Our machines are x86 (amd64): use `"+clip(b[1])+"` instead, which is built for both.", file)
		}
	}
}

// armDownload warns about a file that downloads a program built for ARM and
// names no x86 one: a script that picks by machine names both.
func armDownload(a *App, text, file string) {
	if text == "" || amdWord.MatchString(text) {
		return
	}
	for _, raw := range urlIn.FindAllString(text, -1) {
		// Only the host and path are looked at and quoted: a user, a
		// password or a query (a token) may be private.
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue
		}
		shown := u.Scheme + "://" + u.Host + u.Path
		if !armWord.MatchString(u.Host + u.Path) {
			continue
		}
		a.warn("arm_download", "This file downloads a program built for ARM (`"+clip(shown)+"`). Our machines are x86 (amd64), so it won't run here: download the amd64 (x86_64) version.", file)
		return
	}
}
