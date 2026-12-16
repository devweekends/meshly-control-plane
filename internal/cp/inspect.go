package cp

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/devweekends/meshly-control-plane/internal/detect"
)

// Looking at a repository before anything is built (the import page): which
// apps it holds and what they need. Nothing from the repository is run; the
// detect package only reads it.
//
// A commit never changes, so what was found is kept by commit and rules
// version, and two people asking about one commit share one look.

const (
	inspectTime    = 25 * time.Second
	inspectRate    = 0.2 // looks a second each person may take, over time
	inspectBurst   = 10  // and how many at once
	inspectAtOnce  = 4   // repositories being read at the same time
	inspectResults = 200 // results kept
)

var errInspectBusy = errors.New("we are looking at many repositories right now: try again in a moment")

type inspectCall struct {
	done chan struct{}
	res  *detect.Result
	err  error
}

type inspector struct {
	mu      sync.Mutex
	results map[string]*detect.Result
	order   []string // oldest first
	running map[string]*inspectCall
	limit   *egressLimiter // the same token buckets as /egress, per person
}

func newInspector() *inspector {
	return &inspector{results: map[string]*detect.Result{}, running: map[string]*inspectCall{},
		limit: &egressLimiter{rate: inspectRate, burst: inspectBurst, buckets: map[string]*bucket{}}}
}

// get returns what was found for key, running look if nobody has yet. The look
// has its own deadline: whoever asked first may leave without spoiling it for
// the others.
func (in *inspector) get(ctx context.Context, key string, look func(context.Context) (*detect.Result, error)) (*detect.Result, error) {
	in.mu.Lock()
	if r := in.results[key]; r != nil {
		in.mu.Unlock()
		return r, nil
	}
	if c := in.running[key]; c != nil {
		in.mu.Unlock()
		select {
		case <-c.done:
			return c.res, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if len(in.running) >= inspectAtOnce {
		in.mu.Unlock()
		return nil, errInspectBusy
	}
	c := &inspectCall{done: make(chan struct{})}
	in.running[key] = c
	in.mu.Unlock()

	lookCtx, cancel := context.WithTimeout(context.Background(), inspectTime)
	defer cancel()
	c.res, c.err = look(lookCtx)

	in.mu.Lock()
	delete(in.running, key)
	if c.err == nil && !c.res.Partial { // an incomplete look gets another try
		in.results[key] = c.res
		in.order = append(in.order, key)
		if len(in.order) > inspectResults {
			delete(in.results, in.order[0])
			in.order = in.order[1:]
		}
	}
	in.mu.Unlock()
	close(c.done)
	return c.res, c.err
}

// inspectView is what the import page gets.
type inspectView struct {
	Repo    string `json:"repo"`
	Owner   string `json:"owner"`
	Name    string `json:"name"`
	Branch  string `json:"branch"` // the branch that was read
	Commit  string `json:"commit"`
	Project string `json:"project"` // a name to start from
	Private bool   `json:"private,omitempty"`
	*detect.Result
}

func (s *Server) handleInspectRepository(w http.ResponseWriter, r *http.Request, u account) {
	if !s.buildsOn() {
		fail(w, 400, "this cloud does not build apps from source (no image registry)")
		return
	}
	src := buildSource{Repo: r.URL.Query().Get("repo"), Branch: r.URL.Query().Get("branch")}
	owner, repo, err := src.check()
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if !s.inspect.limit.allow(u.ID) {
		fail(w, 429, "you have looked at many repositories just now: wait a minute and try again")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), inspectTime+5*time.Second)
	defer cancel()
	// This comes first: what was found in a private repository is kept by
	// commit, and only someone who can read it may get there.
	private, err := s.privateRepo(ctx, u.ID, owner, repo)
	if err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	defaultBranchOf, commitOf, repoOf := s.defaultBranchOf, s.commitOf, s.repoOf
	if private != nil {
		g, err := s.app.repoClient(ctx, owner, repo)
		if err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		defaultBranchOf = func(context.Context, string, string) (string, error) { return private.DefaultBranch, nil }
		commitOf, repoOf = g.commit, g.open
	} else if s.github.low() {
		fail(w, 429, "GitHub is limiting requests right now: try again in a few minutes")
		return
	}
	// Asked even when a branch is given: this also turns away private repositories.
	branch, err := defaultBranchOf(ctx, owner, repo)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if src.Branch != "" {
		branch = src.Branch
	}
	commit, err := commitOf(ctx, owner, repo, branch)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	key := strings.ToLower(owner+"/"+repo) + "@" + commit + "#" + strconv.Itoa(detect.RulesVersion)
	res, err := s.inspect.get(ctx, key, func(ctx context.Context) (*detect.Result, error) {
		files, err := repoOf(ctx, owner, repo, commit)
		if err != nil {
			return nil, err
		}
		res, err := detect.Detect(ctx, files)
		if err != nil {
			return nil, err
		}
		if g, ok := files.(*githubRepo); ok && g.truncated {
			res.Warnings = append(res.Warnings, detect.Finding{Code: "truncated",
				Message: "This repository has more files than GitHub will list at once, so some folders were not looked at."})
		}
		return res, nil
	})
	switch {
	case errors.Is(err, errInspectBusy):
		fail(w, 503, err.Error())
		return
	case errors.Is(err, context.DeadlineExceeded):
		fail(w, 504, "reading this repository took too long: try again")
		return
	case err != nil:
		fail(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, inspectView{Repo: src.Repo, Owner: owner, Name: repo, Branch: branch, Commit: commit, Project: detect.ProjectName(repo), Private: private != nil, Result: res})
}
