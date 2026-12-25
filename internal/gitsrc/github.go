package gitsrc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	githubAPI     = "https://api.github.com"
	githubVersion = "2022-11-28"
	userAgent     = "Gocker"
	apiTimeout    = 15 * time.Second
	maxAPIBody    = 8 << 20
	pageSize      = 100
)

// github is a small client for the parts of GitHub's REST API that Gocker needs.
type github struct {
	base  string       // no trailing slash
	api   *http.Client // follows redirects on the same host only
	files *http.Client // archives: no total time limit, never follows a redirect by itself
	now   func() time.Time

	mu     sync.Mutex
	paused map[[32]byte]pause // by token: GitHub's limits count per person, not per repository
}

// pause is GitHub's request to wait, with the answer that everybody gets until then.
type pause struct {
	until time.Time
	err   error
}

func (g *github) pausedFor(token string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := sha256.Sum256([]byte(token))
	p, ok := g.paused[key]
	if ok && !p.until.After(g.now()) {
		delete(g.paused, key)
		return nil
	}
	return p.err
}

func (g *github) pauseUntil(token string, until time.Time, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, p := range g.paused { // the access of an app changes every hour
		if !p.until.After(g.now()) {
			delete(g.paused, k)
		}
	}
	if key := sha256.Sum256([]byte(token)); until.IsZero() {
		delete(g.paused, key)
	} else {
		g.paused[key] = pause{until, err}
	}
}

func newGitHub(base string, rt http.RoundTripper, now func() time.Time) *github {
	return &github{
		base: base, now: now, paused: map[[32]byte]pause{},
		api: &http.Client{Transport: rt, Timeout: apiTimeout, CheckRedirect: func(r *http.Request, via []*http.Request) error {
			// Renamed repositories redirect inside the API. Anything else must not see the token.
			if len(via) > 3 || r.URL.Host != via[0].URL.Host || r.URL.Scheme != via[0].URL.Scheme {
				return errors.New("unexpected redirect")
			}
			return nil
		}},
		files: &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

// call is one API request.
type call struct {
	method string // GET when empty
	path   string // starts with /
	token  string
	need   need
	etag   string // sent as If-None-Match; a 304 answer is not an error
	in     any
	out    any     // a *string takes the answer as it is
	accept string  // another form of the answer than JSON
	from   *string // filled with the path that answered, which is another one after a rename
}

func (g *github) request(ctx context.Context, method, target, token string, body io.Reader) (*http.Request, error) {
	r, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Accept", "application/vnd.github+json")
	r.Header.Set("X-GitHub-Api-Version", githubVersion)
	r.Header.Set("User-Agent", userAgent)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r, nil
}

// do sends one request and returns the status and headers of the answer.
func (g *github) do(ctx context.Context, c call) (int, http.Header, error) {
	if err := g.pausedFor(c.token); err != nil {
		return 0, nil, err
	}
	method, body := c.method, io.Reader(nil)
	if method == "" {
		method = http.MethodGet
	}
	if c.in != nil {
		raw, err := json.Marshal(c.in)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(raw)
	}
	r, err := g.request(ctx, method, g.base+c.path, c.token, body)
	if err != nil {
		return 0, nil, err
	}
	if c.in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if c.etag != "" {
		r.Header.Set("If-None-Match", c.etag)
	}
	if c.accept != "" {
		r.Header.Set("Accept", c.accept)
	}
	resp, err := g.api.Do(r)
	if err != nil {
		return 0, nil, unreachable(ctx, err)
	}
	defer resp.Body.Close()
	if c.from != nil {
		*c.from = resp.Request.URL.Path
	}
	if resp.StatusCode == http.StatusNotModified && c.etag != "" {
		return resp.StatusCode, resp.Header, nil
	}
	if resp.StatusCode >= 300 {
		return resp.StatusCode, resp.Header, g.refused(resp, c.need, c.token)
	}
	if text, ok := c.out.(*string); ok {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		if err != nil {
			return 0, nil, unreachable(ctx, err)
		}
		*text = strings.TrimSpace(string(b))
	} else if c.out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxAPIBody)).Decode(c.out); err != nil {
			if ctx.Err() != nil {
				return 0, nil, ctx.Err()
			}
			return 0, nil, errGitHubOdd.With(err)
		}
	}
	return resp.StatusCode, resp.Header, nil
}

func (g *github) refused(resp *http.Response, n need, token string) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	err := githubError(resp.StatusCode, resp.Header, b, n, token, g.now())
	if until := retryAfter(err); !until.IsZero() {
		g.pauseUntil(token, until, err)
	}
	return err
}

// unreachable keeps "the caller gave up" apart from "GitHub does not answer".
func unreachable(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	return errGitHubDown.With(err)
}

func repoPath(full, rest string) string { return "/repos/" + full + rest }

// escapeRef keeps the slashes of a branch name and escapes the rest.
func escapeRef(ref string) string { return (&url.URL{Path: ref}).EscapedPath() }

type ghUser struct {
	Login string `json:"login"`
	Name  string `json:"name"`
}

func (g *github) user(ctx context.Context, token string) (ghUser, http.Header, error) {
	var u ghUser
	_, h, err := g.do(ctx, call{path: "/user", token: token, out: &u})
	return u, h, err
}

type ghRepo struct {
	ID            int64     `json:"id"`
	FullName      string    `json:"full_name"`
	Private       bool      `json:"private"`
	DefaultBranch string    `json:"default_branch"`
	Description   string    `json:"description"`
	PushedAt      time.Time `json:"pushed_at"`

	URL string `json:"-"` // for git, when it is not on github.com
}

func (g *github) repo(ctx context.Context, token, full string) (ghRepo, error) {
	var r ghRepo
	_, _, err := g.do(ctx, call{path: repoPath(full, ""), token: token, out: &r})
	return r, err
}

// repos lists what the token can see, newest push first. next is the page to continue with, 0 at the end.
func (g *github) repos(ctx context.Context, token string, page int) (list []ghRepo, next int, err error) {
	if isAppToken(token) {
		return g.chosenRepos(ctx, token, page)
	}
	q := url.Values{"sort": {"pushed"}, "per_page": {itoa(pageSize)}, "page": {itoa(page)}}
	_, h, err := g.do(ctx, call{path: "/user/repos?" + q.Encode(), token: token, out: &list})
	if err != nil {
		return nil, 0, err
	}
	if hasNext(h) {
		next = page + 1
	}
	return list, next, nil
}

// chosenRepos lists what the person chose for our app. GitHub cannot sort this list, so only each page is in order.
func (g *github) chosenRepos(ctx context.Context, token string, page int) (list []ghRepo, next int, err error) {
	var out struct {
		Repositories []ghRepo `json:"repositories"`
	}
	_, h, err := g.do(ctx, call{path: "/installation/repositories?per_page=" + itoa(pageSize) + "&page=" + itoa(page), token: token, out: &out})
	if err != nil {
		return nil, 0, err
	}
	slices.SortStableFunc(out.Repositories, func(a, b ghRepo) int { return b.PushedAt.Compare(a.PushedAt) })
	if hasNext(h) {
		next = page + 1
	}
	return out.Repositories, next, nil
}

func hasNext(h http.Header) bool { return strings.Contains(h.Get("Link"), `rel="next"`) }

const maxBranchPages = 10

func (g *github) branches(ctx context.Context, token, full string) (map[string]string, error) {
	out := map[string]string{}
	for page := 1; page <= maxBranchPages; page++ {
		var list []struct {
			Name   string `json:"name"`
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		_, h, err := g.do(ctx, call{path: repoPath(full, "/branches?per_page="+itoa(pageSize)+"&page="+itoa(page)), token: token, need: needContents, out: &list})
		if err != nil {
			return nil, err
		}
		for _, b := range list {
			out[b.Name] = b.Commit.SHA
		}
		if !hasNext(h) {
			break
		}
	}
	return out, nil
}

// cachedHead remembers an answer so the next question can cost nothing (HTTP 304).
type cachedHead struct{ etag, sha string }

// head returns the newest commit of a branch; see noBranch for a missing one. moved tells that the
// repository has another name now. This is the form GitHub documents for asking again and again: its
// answer about a Git reference would want five minutes between two questions.
func (g *github) head(ctx context.Context, token, full, branch string, old cachedHead) (h cachedHead, moved bool, err error) {
	path := repoPath(full, "/commits/heads/"+escapeRef(branch))
	var sha, from string
	status, hdr, err := g.do(ctx, call{path: path, token: token, need: needContents, etag: old.etag, accept: "application/vnd.github.sha", out: &sha, from: &from})
	if err != nil {
		return cachedHead{}, false, err
	}
	moved = !strings.HasSuffix(from, repoPath(full, "/commits/heads/"+branch))
	if status == http.StatusNotModified {
		return old, moved, nil
	}
	if !validSHA(sha) {
		return cachedHead{}, false, errGitHubOdd.With(errors.New("no commit in the answer"))
	}
	return cachedHead{etag: hdr.Get("ETag"), sha: sha}, moved, nil
}

// noBranch tells whether err is GitHub's way to say that a branch is not there: 404 or 422, or 409 while
// the repository has no commit at all.
func noBranch(err error) bool {
	st := apiStatus(err)
	return st == http.StatusNotFound || st == http.StatusUnprocessableEntity || st == http.StatusConflict
}

// commit describes ref, which is a commit SHA or "heads/<branch>".
func (g *github) commit(ctx context.Context, token, full, ref string) (core.Commit, error) {
	var c struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
			Author  struct {
				Name string    `json:"name"`
				Date time.Time `json:"date"`
			} `json:"author"`
		} `json:"commit"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	// One entry per page keeps the list of changed files, which we do not need, short.
	if _, _, err := g.do(ctx, call{path: repoPath(full, "/commits/"+escapeRef(ref)+"?per_page=1"), token: token, need: needContents, out: &c}); err != nil {
		return core.Commit{}, err
	}
	if !validSHA(c.SHA) {
		return core.Commit{}, errGitHubOdd.With(errors.New("no commit in the answer"))
	}
	out := core.Commit{SHA: c.SHA, Message: oneLine(c.Commit.Message, 200), Author: oneLine(c.Commit.Author.Name, 100), At: millis(c.Commit.Author.Date)}
	if len(c.Parents) > 0 {
		out.Parent = c.Parents[0].SHA
	}
	return out, nil
}

// contains reports whether sha is part of a branch. GitHub also serves commits of
// forks under the parent's name, so "it exists" would not be enough.
func (g *github) contains(ctx context.Context, token, full, branch, sha string) (bool, error) {
	var c struct {
		Status string `json:"status"`
	}
	// The second page leaves out the changed files.
	_, _, err := g.do(ctx, call{path: repoPath(full, "/compare/"+sha+"..."+escapeRef(branch)+"?per_page=1&page=2"), token: token, need: needContents, out: &c})
	if apiStatus(err) == http.StatusNotFound {
		return false, nil
	}
	return c.Status == "ahead" || c.Status == "identical", err
}

// submodule returns the commit that a project names for the submodule in the folder name, "" when there is none.
// The archives of GitHub only hold an empty folder in its place.
func (g *github) submodule(ctx context.Context, token, full, sha, name string) (string, error) {
	var raw json.RawMessage // a list when it is a normal folder
	_, _, err := g.do(ctx, call{path: repoPath(full, "/contents/"+escapeRef(name)+"?ref="+sha), token: token, need: needContents, out: &raw})
	if apiStatus(err) == http.StatusNotFound {
		return "", nil
	} else if err != nil {
		return "", err
	}
	var c struct{ Type, SHA string }
	if json.Unmarshal(raw, &c) != nil || c.Type != "submodule" {
		return "", nil
	}
	if !validSHA(c.SHA) {
		return "", errGitHubOdd.With(errors.New("no commit of the submodule in the answer"))
	}
	return c.SHA, nil
}

// archive opens the .tar.gz of one commit. GitHub sends us on to another host for the
// download; the address it gives is enough there, so the token is not sent along.
func (g *github) archive(ctx context.Context, token, full, sha string) (io.ReadCloser, error) {
	api, err := url.Parse(g.base)
	if err != nil {
		return nil, err
	}
	target := g.base + repoPath(full, "/tarball/"+sha)
	for range 5 {
		r, err := g.request(ctx, http.MethodGet, target, token, nil)
		if err != nil {
			return nil, err
		}
		resp, err := g.files.Do(r)
		if err != nil {
			return nil, unreachable(ctx, withoutURL(err))
		}
		if resp.StatusCode == http.StatusOK {
			return resp.Body, nil
		}
		loc, locErr := resp.Location()
		if resp.StatusCode < 300 || resp.StatusCode >= 400 || locErr != nil {
			err := g.refused(resp, needContents, token)
			_ = resp.Body.Close()
			return nil, err
		}
		_ = resp.Body.Close()
		if loc.Scheme != api.Scheme {
			return nil, errGitHubOdd.With(errors.New("the download address is not https"))
		}
		if loc.Host != api.Host {
			token = ""
		}
		target = loc.String()
	}
	return nil, errGitHubOdd.With(errors.New("too many redirects"))
}

// withoutURL drops the address from a request error: download addresses hold a short-lived key.
func withoutURL(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

type ghHook struct {
	ID     int64        `json:"id"`
	Config ghHookConfig `json:"config"`
}

type ghHookConfig struct {
	URL         string `json:"url"`
	ContentType string `json:"content_type"`
	Secret      string `json:"secret,omitempty"`
	InsecureSSL string `json:"insecure_ssl"`
}

// createHook asks GitHub to call target after every push and returns the hook's ID.
func (g *github) createHook(ctx context.Context, token, full, target, secret string) (string, error) {
	in := map[string]any{"name": "web", "active": true, "events": []string{"push"},
		"config": ghHookConfig{URL: target, ContentType: "json", Secret: secret, InsecureSSL: "0"}}
	var out ghHook
	_, _, err := g.do(ctx, call{method: http.MethodPost, path: repoPath(full, "/hooks"), token: token, need: needWebhooks, in: in, out: &out})
	if apiStatus(err) != http.StatusUnprocessableEntity {
		return itoa(out.ID), hookError(err, token)
	}
	// 422: a hook with this address is there already, left from an attempt whose answer got lost. Take it over.
	var list []ghHook
	if _, _, lerr := g.do(ctx, call{path: repoPath(full, "/hooks?per_page=100"), token: token, need: needWebhooks, out: &list}); lerr != nil {
		return "", hookError(lerr, token)
	}
	for _, h := range list {
		if h.Config.URL == target {
			id := itoa(h.ID)
			delete(in, "name")
			_, _, perr := g.do(ctx, call{method: http.MethodPatch, path: repoPath(full, "/hooks/"+id), token: token, need: needWebhooks, in: in})
			return id, hookError(perr, token)
		}
	}
	return "", core.Conflict("webhook_refused", core.T(
		"GitHub did not accept the webhook address of this panel. Gocker keeps checking the branch by itself, so your apps are still updated.",
		"GitHub bu panelin webhook adresini kabul etmedi. Gocker dalı kendisi kontrol etmeye devam eder, uygulamalarınız yine güncellenir.")).With(err)
}

func (g *github) deleteHook(ctx context.Context, token, full, id string) error {
	_, _, err := g.do(ctx, call{method: http.MethodDelete, path: repoPath(full, "/hooks/"+url.PathEscape(id)), token: token, need: needWebhooks})
	if apiStatus(err) != http.StatusNotFound {
		return err
	}
	// Either somebody deleted it on GitHub already, or the token may not see it. Being able to list hooks tells which.
	_, _, err = g.do(ctx, call{path: repoPath(full, "/hooks?per_page=1"), token: token, need: needWebhooks})
	return hookError(err, token)
}

// hookError: GitHub hides hooks behind a 404 when the token may not manage them.
func hookError(err error, token string) error {
	if apiStatus(err) == http.StatusNotFound {
		return core.Conflict("github_permission", permissionText(needWebhooks, token)).With(err)
	}
	return err
}
