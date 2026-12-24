package gitsrc

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	allPages      = 50 // of 100 repositories each
	manyNames     = 1000
	settingFollow = "git.follow"
	followEvery   = 10 * time.Minute
)

// everyRepo lists what an account can see, page by page, until take returns false.
func (s *Service) everyRepo(ctx context.Context, accountID string, take func(src source, r ghRepo) (more bool, err error)) error {
	src, err := s.source(ctx, accountID)
	for page := 1; err == nil && page > 0 && page <= allPages; {
		var list []ghRepo
		if list, page, err = s.page(ctx, src, page); err != nil {
			break
		}
		for _, r := range list {
			more, terr := take(src, r)
			if terr != nil || !more {
				s.noteAccount(ctx, accountID, terr)
				return terr
			}
		}
	}
	s.noteAccount(ctx, accountID, err)
	return err
}

// readable makes sure that a token opens code and not only names. Find out now, not at the first deployment.
func (s *Service) readable(ctx context.Context, src source, g ghRepo) error {
	if src.provider != providerGitHub {
		git, err := s.gitAs(src, g.URL)
		if err == nil {
			_, err = git.refs(ctx, g.URL)
		}
		return err
	}
	_, _, err := s.gh.head(ctx, src.token, g.FullName, g.DefaultBranch, cachedHead{})
	if noBranch(err) && (g.DefaultBranch != "" || apiStatus(err) == http.StatusConflict) {
		return nil // empty repository: fine, code can come later
	}
	return err
}

func onAccount(src source, g ghRepo) (core.Repo, error) {
	if src.provider != providerGitHub {
		if g.DefaultBranch == "" { // still empty
			g.DefaultBranch = "main"
		}
		a, err := parseAddress(g.URL)
		if err != nil || checkBranch(g.DefaultBranch) != nil {
			return core.Repo{}, errNotGit("unusable name or branch")
		}
		return core.Repo{AccountID: src.id, Provider: src.provider, FullName: g.FullName, CloneURL: a.URL, DefaultBranch: g.DefaultBranch, Private: g.Private}, nil
	}
	if !validGitHubName(g.FullName) || checkBranch(g.DefaultBranch) != nil {
		return core.Repo{}, errGitHubOdd
	}
	return core.Repo{AccountID: src.id, Provider: providerGitHub, FullName: g.FullName, CloneURL: githubURL(g.FullName), DefaultBranch: g.DefaultBranch, Private: g.Private}, nil
}

type notAdded struct {
	FullName string `json:"fullName"`
	Error    string `json:"error"`
}

// addMany connects the chosen repositories of an account, or all of them. One that cannot be connected does not stop
// the others.
func (s *Service) addMany(c *gin.Context) {
	var in struct {
		AccountID string   `json:"accountId"`
		FullNames []string `json:"fullNames"`
		All       bool     `json:"all"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if in.All == (len(in.FullNames) > 0) || len(in.FullNames) > manyNames {
		httpx.Fail(c, core.Bad("fullNames", "repos_missing", core.T("Please choose at least one repository.", "Lütfen en az bir depo seçin.")))
		return
	}
	want := make(map[string]bool, len(in.FullNames))
	for _, n := range in.FullNames {
		want[n] = true
	}
	ctx, p := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	added, failed, asked := 0, []notAdded{}, false
	err := s.everyRepo(ctx, in.AccountID, func(src source, g ghRepo) (bool, error) {
		if !in.All && !want[g.FullName] {
			return true, nil
		}
		if !asked { // the answer is the same for every repository of this account
			if err := s.readable(ctx, src, g); err != nil {
				return false, err
			}
			asked = true
		}
		r, err := onAccount(src, g)
		if err == nil {
			_, err = s.attach(ctx, p, r, remoteID(g))
		}
		switch {
		case err == nil:
			added++
		case !errors.Is(err, errRepoExists): // that one is where it should be already
			var e *core.Error
			if !errors.As(err, &e) {
				return false, err
			}
			failed = append(failed, notAdded{g.FullName, e.Message.In(p.Locale)})
		}
		delete(want, g.FullName)
		return in.All || len(want) > 0, nil
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	for _, n := range slices.Sorted(maps.Keys(want)) {
		failed = append(failed, notAdded{n, core.T("The Git server does not show it to this account any more.", "Git sunucusu onu bu hesaba artık göstermiyor.").In(p.Locale)})
	}
	httpx.OK(c, gin.H{"added": added, "failed": failed})
}

// followed says of which accounts new repositories are added by themselves. For each it keeps the numbers of those that
// were seen: whatever a person took out of the list does not come back.
type followed map[string][]int64

func (s *Service) follows(ctx context.Context) (followed, error) {
	f := followed{}
	_, err := s.store.Setting(ctx, settingFollow, &f)
	return f, err
}

func (s *Service) putFollow(c *gin.Context) {
	var in struct {
		On bool `json:"on"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, id := context.WithoutCancel(c.Request.Context()), c.Param("id")
	seen := []int64{}
	if in.On { // what is there today is for the person to choose
		if err := s.everyRepo(ctx, id, func(_ source, g ghRepo) (bool, error) { seen = append(seen, g.ID); return true, nil }); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if err := s.setFollow(ctx, id, in.On, seen); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit.Record(ctx, httpx.User(c), "git.follow", "git_account", id, map[string]any{"on": in.On})
	httpx.OK(c, gin.H{"on": in.On})
}

func (s *Service) setFollow(ctx context.Context, accountID string, on bool, seen []int64) error {
	s.following.Lock()
	defer s.following.Unlock()
	f, err := s.follows(ctx)
	if err != nil {
		return err
	}
	if delete(f, accountID); on {
		f[accountID] = seen
	}
	return s.store.SetSetting(ctx, settingFollow, f)
}

func (s *Service) followLoop(ctx context.Context) {
	t := time.NewTicker(followEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.follow(ctx)
		}
	}
}

// follow adds the repositories that are new since the last time.
func (s *Service) follow(ctx context.Context) {
	f, err := s.follows(ctx)
	if err != nil {
		logWarn("accounts to follow not read", "", err)
		return
	}
	for id, seen := range f {
		var fresh []ghRepo
		var from source
		err := s.everyRepo(ctx, id, func(src source, g ghRepo) (bool, error) {
			from = src
			if !slices.Contains(seen, g.ID) {
				fresh = append(fresh, g)
			}
			return true, nil
		})
		if errors.Is(err, core.ErrNotFound) { // the account was disconnected
			err = s.setFollow(ctx, id, false, nil)
		}
		if err != nil {
			logWarn("new repositories not looked for", id, err)
			continue
		}
		if len(fresh) == 0 {
			continue
		}
		for _, g := range fresh {
			seen = append(seen, g.ID)
			r, err := onAccount(from, g)
			if err == nil {
				_, err = s.attach(ctx, &core.Principal{Caps: []core.Cap{core.CapAll}}, r, remoteID(g))
			}
			if err != nil && !errors.Is(err, errRepoExists) {
				logWarn("new repository not added", g.FullName, err)
			}
		}
		s.following.Lock()
		now, err := s.follows(ctx)
		if _, still := now[id]; err == nil && still { // somebody may have turned it off meanwhile
			now[id] = seen
			err = s.store.SetSetting(ctx, settingFollow, now)
		}
		s.following.Unlock()
		if err != nil {
			logWarn("new repositories not noted", id, err)
		}
	}
}

var errRepoExists = core.Conflict("repo_exists", core.T(
	"This repository is already connected. If you cannot see it in the list, ask an administrator for access.",
	"Bu depo zaten bağlı. Listede göremiyorsanız bir yöneticiden erişim isteyin."))

// attach connects a repository. When it is connected already and has no account, or does not work with the one it has,
// it gets the account given now; otherwise there is nothing to do and the answer is errRepoExists.
func (s *Service) attach(ctx context.Context, p *core.Principal, r core.Repo, remote string) (repoView, error) {
	r.ID, r.PollSeconds, r.CreatedAt = core.NewID("repo"), defaultPoll, s.now().UnixMilli()
	who := p
	if p.UserID == "" {
		who = nil // Gocker itself
	}
	granted, err := s.insertRepo(ctx, p, r, remote)
	if err == nil {
		if isSSH(r.CloneURL) {
			if err := s.setKey(ctx, r.ID); err != nil {
				return repoView{}, errors.Join(err, s.removeRepo(ctx, r.ID))
			}
		}
		s.audit.Record(ctx, who, "repo.create", core.GrantRepo, r.ID, map[string]any{"name": r.FullName, "private": r.Private, "roleGranted": granted})
		row := repoRow{Repo: r}
		if isSSH(r.CloneURL) { // for its new key
			if row, err = s.repo(ctx, r.ID); err != nil {
				return repoView{}, err
			}
		}
		v := row.view(p)
		v.Level = core.LevelManage
		return v, nil
	}
	if !store.IsUnique(err) {
		return repoView{}, err
	}
	old, err := scanRepo(s.store.DB.QueryRowContext(ctx, `SELECT `+repoCols+` FROM repos r WHERE r.clone_url = ?`, r.CloneURL))
	if err != nil {
		return repoView{}, err
	}
	works := old.AccountID != "" && (old.AccountID == r.AccountID || old.problem.IsZero())
	if r.AccountID == "" || works || p.RepoLevel(old.ID) < core.LevelManage {
		return repoView{}, errRepoExists
	}
	if old.remoteID != "" && old.remoteID != remote {
		return repoView{}, errOtherRepo
	}
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE repos SET account_id=?, private=?, remote_id=?, last_error='' WHERE id=?`, r.AccountID, r.Private, remote, old.ID); err != nil {
		return repoView{}, err
	}
	s.forget(old.ID) // starts with a clean schedule
	s.audit.Record(ctx, who, "repo.reconnect", core.GrantRepo, old.ID, map[string]any{"name": old.FullName})
	if old, err = s.repo(ctx, old.ID); err != nil {
		return repoView{}, err
	}
	return old.view(p), nil
}
