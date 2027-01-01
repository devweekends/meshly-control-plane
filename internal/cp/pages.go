package cp

import (
	"io/fs"
	"net/http"
	"strings"
	"sync"
)

// pagesFile lists the dashboard's own paths, one pattern a line (/deploy,
// /deploy/:name), written by the dashboard's build. It lets this server answer
// 404 for an address that is no page, instead of 200 with the dashboard in it.
const pagesFile = "pages.txt"

// hstsMaxAge is how long a browser that opened the dashboard over HTTPS
// refuses plain HTTP, and certificate errors, for this name: 30 days. Short
// on purpose: once the DNS records stopped being proxied and the origin's
// certificate showed (incident 2026-11-06), which nobody could click past
// while this holds. It names no subdomains: apps are their owners'.
const hstsMaxAge = "max-age=2592000"

// safeHeaders are sent with the dashboard's pages and its API, never with
// people's apps, which don't pass through here. Nobody may put the dashboard
// in a frame: an app on a sibling name counts as the same site, so a hidden
// frame there would be signed in, and could be clicked through.
func safeHeaders(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	h.Set("X-Frame-Options", "DENY") // the same, for browsers that don't know the line above
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	if overHTTPS(r) {
		h.Set("Strict-Transport-Security", hstsMaxAge)
	}
}

// uiPages are the patterns in pagesFile; none when the embedded dashboard is
// older than the file.
var uiPages = sync.OnceValue(func() [][]string {
	b, err := fs.ReadFile(webFiles, "ui/"+pagesFile)
	if err != nil {
		return nil
	}
	return parsePages(string(b))
})

func parsePages(list string) [][]string {
	var out [][]string
	for _, l := range strings.Split(list, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "/") {
			out = append(out, pathParts(l))
		}
	}
	return out
}

func pathParts(p string) []string {
	return strings.FieldsFunc(p, func(c rune) bool { return c == '/' })
}

// isPage reports whether p is one of pages. With no list every path is: the
// dashboard then says "Page not found" itself, as it always did.
func isPage(pages [][]string, p string) bool {
	if len(pages) == 0 {
		return true
	}
	parts := pathParts(p)
next:
	for _, page := range pages {
		if len(page) != len(parts) {
			continue
		}
		for i, want := range page {
			if !strings.HasPrefix(want, ":") && want != parts[i] {
				continue next
			}
		}
		return true
	}
	return false
}
