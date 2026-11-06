package cp

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
)

// Image registry: where builds put the images machines run. The registry
// program (CNCF Distribution) listens on this server only (RegistryURL) and
// checks nobody. The control plane stands in front of it at /v2/ and decides
// every request, the way it does for /egress:
//
//	builder ──push, build token──►   /v2/apps/<app>/… ──► registry on 127.0.0.1
//	machine ──pull, machine token──► /v2/apps/<app>/… ──► registry on 127.0.0.1
//
//   - a build pushes with its one-time token (user "build"), only to its own
//     app's repository, and only while it runs;
//   - a machine pulls with its own machine token (user "machine"), only the
//     apps it has a copy of;
//   - nobody lists the registry or deletes from it, and a push cannot copy a
//     layer in from another app's repository (?mount=…&from=…), so no token
//     ever reaches another app's image.
//
// Docker and Podman send the token as HTTP Basic auth once /v2/ asks for it.

const registryMaxBody = 4 << 30 // one layer or manifest

// registryPath is an app's repository, apps/<workload ID>, and what in it.
var registryPath = regexp.MustCompile(`^/v2/apps/(w-[0-9a-f]{1,32})/(manifests|blobs|tags|referrers)/`)

// registryRepo is the repository an app's builds go to.
func registryRepo(workloadID string) string { return "apps/" + workloadID }

func newRegistryProxy(upstream *url.URL) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(upstream)
			pr.Out.Host = pr.In.Host
		},
		FlushInterval: -1, // layers stream through as they come
		ModifyResponse: func(resp *http.Response) error {
			// Upload addresses must lead back here, never to the registry's own
			// address: a relative one does, whatever name the client used.
			if loc, err := url.Parse(resp.Header.Get("Location")); err == nil && loc.IsAbs() {
				resp.Header.Set("Location", loc.RequestURI())
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			fail(w, http.StatusBadGateway, "the image registry does not answer")
		},
	}
}

func (s *Server) handleRegistry(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if s.registry == nil {
		fail(w, http.StatusNotFound, "this control plane has no image registry (no REGISTRY_URL)")
		return
	}
	app := ""
	if r.URL.Path != "/v2/" {
		m := registryPath.FindStringSubmatch(r.URL.Path)
		if m == nil {
			fail(w, http.StatusForbidden, "only apps/<app> repositories are served here")
			return
		}
		app = m[1]
	}
	if r.Method == http.MethodDelete {
		fail(w, http.StatusForbidden, "old images are removed by the control plane, not by clients")
		return
	}
	user, pass, _ := r.BasicAuth()
	push := r.Method != http.MethodGet && r.Method != http.MethodHead
	if code, msg := s.registryAccess(user, pass, app, push); code != 0 {
		if code == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Basic realm="Community Cloud registry"`)
		}
		fail(w, code, msg)
		return
	}
	// A push may ask to copy a layer from another repository rather than send
	// it. Dropping that ask makes it a plain upload, which every client handles.
	if q := r.URL.Query(); q.Has("mount") || q.Has("from") {
		q.Del("mount")
		q.Del("from")
		r.URL.RawQuery = q.Encode()
	}
	r.Header.Del("Authorization") // the registry checks nobody: tokens stop here
	r.Body = http.MaxBytesReader(w, r.Body, registryMaxBody)
	s.registry.ServeHTTP(w, r)
}

// registryAccess says whether user:pass may read app's repository (or write
// it, for push); app "" is the version check at /v2/. 0 means yes.
func (s *Server) registryAccess(user, pass, app string, push bool) (int, string) {
	switch user {
	case "machine":
		var id string
		if s.db.QueryRow(`SELECT id FROM machines WHERE token_hash = ? AND status != 'removed'`, hashToken(pass)).Scan(&id) != nil {
			return http.StatusUnauthorized, "unknown machine token"
		}
		if app == "" {
			return 0, ""
		}
		if push {
			return http.StatusForbidden, "machines only download images"
		}
		var n int
		s.db.QueryRow(`SELECT COUNT(*) FROM instances WHERE workload_id = ? AND machine_id = ? AND state IN `+active, app, id).Scan(&n)
		if n == 0 {
			return http.StatusForbidden, "this machine runs no copy of that app"
		}
		return 0, ""
	case "build":
		var wid string
		if s.db.QueryRow(`SELECT workload_id FROM builds WHERE token_hash = ? AND status = 'building'`, hashToken(pass)).Scan(&wid) != nil {
			return http.StatusUnauthorized, "unknown build, or it has finished"
		}
		if app != "" && app != wid {
			return http.StatusForbidden, "a build may only touch its own app's image"
		}
		return 0, ""
	}
	return http.StatusUnauthorized, `log in as "machine" with a machine token, or as "build" with a build's token`
}
