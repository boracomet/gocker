package gitsrc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/boracomet/gocker/internal/core"
)

// Change requests: pull requests on GitHub, Gitea and Forgejo, merge requests on GitLab.

const maxChangePages = 3

var _ core.ChangeLister = (*Service)(nil)

var errNoChanges = core.Conflict("no_change_requests", core.T(
	"Gocker can only see the change requests of a repository that comes from a connected account on GitHub, GitLab or Gitea. Connect the account under Code and add the repository from there.",
	"Gocker değişiklik isteklerini yalnızca bağlı bir GitHub, GitLab ya da Gitea hesabından eklenen depolarda görebilir. Hesabı Kodlar sayfasında bağlayıp depoyu oradan ekleyin."))

// forgeChange holds the names that GitLab uses next to those of the others.
type forgeChange struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"html_url"`
	State  string `json:"state"`
	Head   side   `json:"head"`
	Base   side   `json:"base"`

	IID    int    `json:"iid"`
	WebURL string `json:"web_url"`
	From   string `json:"source_branch"`
	Into   string `json:"target_branch"`
	FromID int64  `json:"source_project_id"`
	IntoID int64  `json:"target_project_id"`
}

type side struct {
	Ref  string `json:"ref"`
	Repo *struct {
		ID int64 `json:"id"`
	} `json:"repo"` // null when somebody deleted it
}

func (s side) repo() int64 {
	if s.Repo == nil {
		return 0
	}
	return s.Repo.ID
}

func (c forgeChange) open() bool { return c.State == "open" || c.State == "opened" }

// plain brings a request into one form. own is false when its code lies in another repository, or in none any more.
func (c forgeChange) plain() (r core.ChangeRequest, into int64, own bool) {
	r = core.ChangeRequest{Number: c.Number, Title: oneLine(c.Title, 200), URL: c.URL, Branch: c.Head.Ref, Into: c.Base.Ref}
	from, into := c.Head.repo(), c.Base.repo()
	if c.IID != 0 {
		r.Number, r.URL, r.Branch, r.Into, from, into = c.IID, c.WebURL, c.From, c.Into, c.FromID, c.IntoID
	}
	if u, err := url.Parse(r.URL); err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || len(r.URL) > 500 {
		r.URL = ""
	}
	return r, into, from != 0 && from == into
}

// changesAt returns the way to ask the server of a repository about its requests: get reads one path below them.
func (s *Service) changesAt(ctx context.Context, repoID string) (r repoRow, list string, get func(path string, out any) (http.Header, error), err error) {
	if r, err = s.repo(ctx, repoID); err != nil {
		return r, "", nil, err
	}
	if r.AccountID == "" || r.Provider == providerGit {
		return r, "", nil, errNoChanges
	}
	src, err := s.source(ctx, r.AccountID)
	if errors.Is(err, core.ErrNotFound) {
		err = errAccountGone.With(err)
	}
	if err != nil {
		return r, "", nil, err
	}
	switch src.provider {
	case providerGitHub:
		return r, "?state=open&sort=created&direction=desc&per_page=100&page=%d", func(path string, out any) (http.Header, error) {
			_, h, err := s.gh.do(ctx, call{path: repoPath(r.FullName, "/pulls"+path), token: src.token, need: needChanges, out: out})
			return h, err
		}, nil
	case providerGitLab:
		return r, "?state=opened&order_by=created_at&sort=desc&per_page=100&page=%d", func(path string, out any) (http.Header, error) {
			return s.ask(ctx, src, http.MethodGet, "/projects/"+url.PathEscape(r.remoteID)+"/merge_requests"+path, nil, out)
		}, nil
	case providerGitea, providerGHE:
		size := "limit=50"
		if src.provider == providerGHE {
			size = "per_page=100"
		}
		return r, "?state=open&" + size + "&page=%d", func(path string, out any) (http.Header, error) {
			return s.ask(ctx, src, http.MethodGet, "/repos/"+escaped(r.FullName)+"/pulls"+path, nil, out)
		}, nil
	}
	return r, "", nil, errNoChanges
}

// ours refuses an answer about another repository, which may have taken over the name of the connected one.
func (r repoRow) ours(into int64) error {
	if r.remoteID != "" && into != 0 && itoa(into) != r.remoteID {
		return errOtherRepo
	}
	return nil
}

// ChangeRequests implements core.ChangeLister.
func (s *Service) ChangeRequests(ctx context.Context, repoID string) (out core.ChangeRequests, err error) {
	r, list, get, err := s.changesAt(ctx, repoID)
	if err != nil {
		return out, err
	}
	seen := map[int]bool{} // a new request moves the others to the next page while we read
	for page := 1; page <= maxChangePages; page++ {
		var got []forgeChange
		h, err := get(fmt.Sprintf(list, page), &got)
		if err != nil {
			return core.ChangeRequests{}, err
		}
		for _, c := range got {
			one, into, own := c.plain()
			if err := r.ours(into); err != nil {
				return core.ChangeRequests{}, err
			}
			if !c.open() || one.Number <= 0 || seen[one.Number] {
				continue
			}
			seen[one.Number] = true
			switch {
			case !own:
				out.Foreign++
			case checkBranch(one.Branch) == nil:
				out.Open = append(out.Open, one)
			}
		}
		if !hasNext(h) {
			break
		}
	}
	return out, nil
}

// ChangeOpen implements core.ChangeLister.
func (s *Service) ChangeOpen(ctx context.Context, repoID string, number int) (bool, error) {
	r, _, get, err := s.changesAt(ctx, repoID)
	if err != nil {
		return false, err
	}
	var c forgeChange
	_, err = get(fmt.Sprintf("/%d", number), &c)
	if e := (*core.Error)(nil); errors.As(err, &e) && (e.Code == errForgeMissing.Code || e.Code == errGitHubNotFound.Code) {
		return false, nil // somebody deleted it; whoever asks has just read the list, so the repository is there
	}
	if err != nil {
		return false, err
	}
	_, into, own := c.plain()
	return c.open() && own, r.ours(into)
}

// tellOfChanges says that something moved in a repository, so that its requests are looked at soon.
func (s *Service) tellOfChanges() {
	if d, ok := s.deploys().(interface{ LookAtChanges() }); ok {
		d.LookAtChanges()
	}
}
