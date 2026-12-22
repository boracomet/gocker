package gitsrc

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const defaultPoll = 60 // seconds

func (s *Service) listRepos(c *gin.Context) {
	rows, err := s.repos(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	p := httpx.User(c)
	items := []repoView{}
	for _, r := range rows {
		if p.RepoLevel(r.ID) >= core.LevelView {
			items = append(items, r.view(p))
		}
	}
	httpx.OK(c, gin.H{"items": items})
}

func (s *Service) getRepo(c *gin.Context, r repoRow) {
	httpx.OK(c, gin.H{"item": r.view(httpx.User(c)), "webhook": s.webhookInfo(r)})
}

// addRepo connects a repository, through an account or by its public address.
func (s *Service) addRepo(c *gin.Context) {
	var in struct {
		AccountID string `json:"accountId"`
		FullName  string `json:"fullName"`
		CloneURL  string `json:"cloneUrl"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	var r core.Repo
	var remote string
	var err error
	if in.CloneURL != "" {
		r, err = s.findPublic(c.Request.Context(), in.CloneURL)
	} else {
		r, remote, err = s.findOnAccount(c.Request.Context(), in.AccountID, in.FullName)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r.ID, r.PollSeconds, r.CreatedAt = core.NewID("repo"), defaultPoll, s.now().UnixMilli()

	ctx, p := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	granted, err := s.insertRepo(ctx, p, r, remote)
	if store.IsUnique(err) {
		s.reconnect(c, r, remote)
		return
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit.Record(ctx, p, "repo.create", core.GrantRepo, r.ID, map[string]any{"name": r.FullName, "private": r.Private, "roleGranted": granted})
	v := repoRow{Repo: r}.view(p)
	v.Level = core.LevelManage
	httpx.OK(c, gin.H{"item": v})
}

// findPublic checks a pasted address by asking the server for its branches.
func (s *Service) findPublic(ctx context.Context, raw string) (core.Repo, error) {
	a, err := parseAddress(raw)
	if err != nil {
		return core.Repo{}, err
	}
	l, err := s.git.refs(ctx, a.URL)
	if err != nil {
		return core.Repo{}, err
	}
	// A renamed repository redirects: keep the address it really has.
	if l.URL != a.URL {
		if a, err = parseAddress(l.URL); err != nil {
			return core.Repo{}, err
		}
	}
	if len(l.Branches) == 0 {
		return core.Repo{}, errRepoEmpty
	}
	if l.Default == "" || l.Branches[l.Default] == "" {
		names := sortedBranches(l.Branches, "main")
		l.Default = names[0].Name
	}
	if checkBranch(l.Default) != nil {
		return core.Repo{}, errNotGit("unusable default branch")
	}
	return core.Repo{Provider: a.Provider, FullName: a.FullName, CloneURL: a.URL, DefaultBranch: l.Default}, nil
}

func (s *Service) findOnAccount(ctx context.Context, accountID, full string) (core.Repo, string, error) {
	full = strings.TrimSpace(full)
	if accountID == "" {
		return core.Repo{}, "", core.Bad("accountId", "account_missing", core.T("Please choose a GitHub account, or enter the address of a public repository.", "Lütfen bir GitHub hesabı seçin ya da herkese açık bir deponun adresini yazın."))
	}
	if !validGitHubName(full) {
		return core.Repo{}, "", core.Bad("fullName", "repo_name_invalid", core.T("The repository name should look like owner/name.", "Depo adı sahip/ad biçiminde olmalı."))
	}
	token, err := s.accountToken(ctx, accountID)
	if err != nil {
		s.noteAccount(ctx, accountID, err)
		return core.Repo{}, "", err
	}
	g, err := s.gh.repo(ctx, token, full)
	if err == nil {
		// Metadata alone is not enough to deploy. Find out now, not at the first deployment.
		_, _, err = s.gh.head(ctx, token, full, g.DefaultBranch, cachedHead{})
		if noBranch(err) && (g.DefaultBranch != "" || apiStatus(err) == http.StatusConflict) {
			err = nil // empty repository: fine, code can come later
		}
	}
	s.noteAccount(ctx, accountID, err)
	if err != nil {
		return core.Repo{}, "", err
	}
	if !validGitHubName(g.FullName) || checkBranch(g.DefaultBranch) != nil {
		return core.Repo{}, "", errGitHubOdd
	}
	return core.Repo{AccountID: accountID, Provider: providerGitHub, FullName: g.FullName, CloneURL: githubURL(g.FullName), DefaultBranch: g.DefaultBranch, Private: g.Private}, remoteID(g), nil
}

// reconnect handles a repository that is connected already. When it has no account, or does not work with
// the one it has, the account given now is attached; otherwise there is nothing to do.
func (s *Service) reconnect(c *gin.Context, r core.Repo, remote string) {
	ctx, p := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	old, err := scanRepo(s.store.DB.QueryRowContext(ctx, `SELECT `+repoCols+` FROM repos r WHERE r.clone_url = ?`, r.CloneURL))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	works := old.AccountID != "" && (old.AccountID == r.AccountID || old.problem.IsZero())
	if r.AccountID == "" || works || p.RepoLevel(old.ID) < core.LevelManage {
		httpx.Fail(c, core.Conflict("repo_exists", core.T(
			"This repository is already connected. If you cannot see it in the list, ask an administrator for access.",
			"Bu depo zaten bağlı. Listede göremiyorsanız bir yöneticiden erişim isteyin.")))
		return
	}
	if old.remoteID != "" && old.remoteID != remote {
		httpx.Fail(c, errOtherRepo)
		return
	}
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE repos SET account_id=?, private=?, remote_id=?, last_error='' WHERE id=?`, r.AccountID, r.Private, remote, old.ID); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.forget(old.ID) // starts with a clean schedule
	s.audit.Record(ctx, p, "repo.reconnect", core.GrantRepo, old.ID, map[string]any{"name": old.FullName})
	if old, err = s.repo(ctx, old.ID); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": old.view(p)})
}

func (s *Service) patchRepo(c *gin.Context, r repoRow) {
	var in struct {
		PollSeconds *int `json:"pollSeconds"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if in.PollSeconds == nil || !slices.Contains([]int{0, 30, 60, 300, 900}, *in.PollSeconds) {
		httpx.Fail(c, core.Bad("pollSeconds", "poll_invalid", core.T("Please choose one of the offered intervals.", "Lütfen sunulan aralıklardan birini seçin.")))
		return
	}
	ctx, p := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE repos SET poll_seconds=? WHERE id=?`, *in.PollSeconds, r.ID); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.newInterval(r.ID)
	s.audit.Record(ctx, p, "repo.update", core.GrantRepo, r.ID, map[string]any{"name": r.FullName, "pollSeconds": *in.PollSeconds})
	r.PollSeconds = *in.PollSeconds
	httpx.OK(c, gin.H{"item": r.view(p)})
}

func (s *Service) deleteRepo(c *gin.Context, r repoRow) {
	ctx := context.WithoutCancel(c.Request.Context())
	err := s.removeRepo(ctx, r.ID)
	if store.IsForeignKey(err) {
		err = core.Conflict("repo_in_use", core.T("Apps are still deployed from this repository. Delete those apps first.", "Bu depodan yayınlanan uygulamalar var. Önce o uygulamaları silin."))
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.forget(r.ID)
	s.audit.Record(ctx, httpx.User(c), "repo.delete", core.GrantRepo, r.ID, map[string]any{"name": r.FullName})
	if r.WebhookOn {
		// The repository is gone from Gocker either way; calls from a hook left behind are ignored.
		if err := s.dropRemoteHook(ctx, r); err != nil {
			logWarn("webhook left on GitHub", r.FullName, err)
		}
	}
	httpx.OK(c, nil)
}

type branchView struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

// sortedBranches puts one branch first and the rest in alphabetical order.
func sortedBranches(m map[string]string, first string) []branchView {
	out := make([]branchView, 0, len(m))
	for n, sha := range m {
		out = append(out, branchView{n, sha})
	}
	slices.SortFunc(out, func(a, b branchView) int {
		if (a.Name == first) != (b.Name == first) {
			if a.Name == first {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

func (s *Service) listBranches(c *gin.Context, r repoRow) {
	ctx := c.Request.Context()
	token, err := s.repoToken(ctx, r.Repo)
	var m map[string]string
	standard := ""
	switch {
	case err != nil:
	case token != "":
		if r.Repo, standard, err = s.sameRepo(ctx, r.Repo, token); err == nil {
			m, err = s.gh.branches(ctx, token, r.FullName)
		}
	default:
		var l refList
		l, err = s.git.refs(ctx, r.CloneURL)
		m, standard = l.Branches, l.Default
	}
	s.noteAccount(ctx, r.AccountID, err)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// The main branch may have been renamed since: new apps must not start from the old one.
	if standard != "" && standard != r.DefaultBranch && m[standard] != "" && checkBranch(standard) == nil {
		r.DefaultBranch = standard
		if _, err := s.store.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE repos SET default_branch=? WHERE id=?`, standard, r.ID); err != nil {
			logWarn("default branch not saved", r.ID, err)
		}
	}
	httpx.OK(c, gin.H{"items": sortedBranches(m, r.DefaultBranch), "defaultBranch": r.DefaultBranch})
}

// checkNow is the "check for changes" button.
func (s *Service) checkNow(c *gin.Context, r repoRow) {
	ctx, p := c.Request.Context(), httpx.User(c)
	st := s.state(r.ID)
	if err := st.lock(ctx); err != nil {
		httpx.Fail(c, err)
		return
	}
	defer st.unlock()
	res, err := s.check(ctx, st, r.ID, checkRequest{trigger: core.TriggerPoll, userID: p.UserID, manual: true})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if res.Deployed > 0 {
		s.audit.Record(context.WithoutCancel(ctx), p, "repo.check", core.GrantRepo, r.ID, map[string]any{"name": r.FullName, "deployed": res.Deployed})
	}
	httpx.OK(c, res)
}
