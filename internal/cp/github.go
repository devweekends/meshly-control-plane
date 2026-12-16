package cp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/devweekends/meshly-control-plane/internal/detect"
)

// GitHub, the one place that talks to it. With a token (-github-token) the
// control plane has 5,000 API requests an hour; without one, 60, shared by
// everyone on the platform. Deploys ask GitHub for a commit from the same
// allowance, so looking at repositories must not use it all up (low).

const (
	commitCheckTime = 10 * time.Second
	githubReserve   = 20         // without a token: API requests kept back for deploys
	githubMaxTree   = 32 << 20   // the most we read of a repository's file list
	githubMaxFile   = 1024 << 10 // the most we read of one file
)

type githubClient struct {
	token     string
	api       string       // GitHub's API
	viaAPI    bool         // a private repository: its files come through the API, not the public raw host
	remaining atomic.Int64 // API requests left this hour, as GitHub last said; -1: not known yet
}

func newGitHub(token string) *githubClient {
	g := &githubClient{token: token, api: githubAPI}
	g.remaining.Store(-1)
	return g
}

func (g *githubClient) get(ctx context.Context, url, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach GitHub: %v", err)
	}
	if n, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Remaining"), 10, 64); err == nil {
		g.remaining.Store(n)
	}
	return resp, nil
}

// low says the shared allowance is nearly gone: what is left is for deploys.
func (g *githubClient) low() bool {
	n := g.remaining.Load()
	return g.token == "" && n >= 0 && n < githubReserve
}

func githubError(status int) error {
	switch status {
	case 404, 422:
		return errors.New("GitHub has no such repository or branch, or the repository is private")
	case 403, 429:
		return errors.New("GitHub is limiting requests right now: try again in a few minutes")
	case 401:
		return errors.New("GitHub refused this server's token: the platform's admin needs to replace it")
	}
	return fmt.Errorf("GitHub answered %d", status)
}

func (g *githubClient) repoURL(owner, repo string) string {
	return g.api + "/repos/" + owner + "/" + repo
}

// commit asks GitHub which commit ref (a branch, or HEAD for the default one)
// points to now, so a build always says exactly what it built.
func (g *githubClient) commit(ctx context.Context, owner, repo, ref string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commitCheckTime)
	defer cancel()
	resp, err := g.get(ctx, g.repoURL(owner, repo)+"/commits/"+ref, "application/vnd.github.sha")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	sha := strings.TrimSpace(string(body))
	if resp.StatusCode == 200 && commitRe.MatchString(sha) {
		return sha, nil
	}
	return "", githubError(resp.StatusCode)
}

// defaultBranch names a public repository's default branch. A private one is
// refused here as if it did not exist: a token that happens to reach it must
// not let everyone on the platform look inside.
func (g *githubClient) defaultBranch(ctx context.Context, owner, repo string) (string, error) {
	resp, err := g.get(ctx, g.repoURL(owner, repo), "application/vnd.github+json")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", githubError(resp.StatusCode)
	}
	var info struct {
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return "", errors.New("GitHub sent something we could not read")
	}
	if info.Private {
		return "", githubError(404)
	}
	return info.DefaultBranch, nil
}

// githubRepo is a repository at one commit, for detect.
type githubRepo struct {
	g                   *githubClient
	owner, repo, commit string
	files               []detect.File
	truncated           bool // GitHub left some files out of the list
}

// open lists a commit's files with one API request; the files themselves come
// from raw.githubusercontent.com, outside the API's allowance.
func (g *githubClient) open(ctx context.Context, owner, repo, commit string) (detect.Repo, error) {
	resp, err := g.get(ctx, g.repoURL(owner, repo)+"/git/trees/"+commit+"?recursive=1", "application/vnd.github+json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, githubError(resp.StatusCode)
	}
	var tree struct {
		Truncated bool `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Mode string `json:"mode"`
			Type string `json:"type"`
			Size int64  `json:"size"`
		} `json:"tree"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, githubMaxTree)).Decode(&tree); err != nil {
		return nil, errors.New("this repository is too large to look through")
	}
	r := &githubRepo{g: g, owner: owner, repo: repo, commit: commit, truncated: tree.Truncated}
	for _, e := range tree.Tree {
		if e.Type == "blob" && e.Mode != "120000" { // a symlink's content is only a path
			r.files = append(r.files, detect.File{Path: e.Path, Size: e.Size})
		}
	}
	return r, nil
}

func (r *githubRepo) Files() []detect.File { return r.files }

func (r *githubRepo) Read(ctx context.Context, path string) ([]byte, error) {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	file, accept := "https://raw.githubusercontent.com/"+r.owner+"/"+r.repo+"/"+r.commit+"/"+strings.Join(parts, "/"), "*/*"
	if r.g.viaAPI {
		file, accept = r.g.repoURL(r.owner, r.repo)+"/contents/"+strings.Join(parts, "/")+"?ref="+r.commit, "application/vnd.github.raw+json"
	}
	resp, err := r.g.get(ctx, file, accept)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, githubError(resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, githubMaxFile))
}
