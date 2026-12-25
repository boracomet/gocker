package gitsrc

import (
	"context"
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
	v, err := s.fullView(c.Request.Context(), r, httpx.User(c))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": v, "webhook": s.webhookInfo(r), "marks": s.marksInfo(c.Request.Context(), r)})
}

func (s *Service) fullView(ctx context.Context, r repoRow, p *core.Principal) (repoView, error) {
	v := r.view(p)
	if v.Level < core.LevelManage {
		return v, nil
	}
	all, err := s.mayReadIDs(ctx)
	v.MayRead = all[r.ID]
	return v, err
}

// addRepo connects a repository, through an account or by its public address.
func (s *Service) addRepo(c *gin.Context) {
	var in struct {
		AccountID string `json:"accountId"`
		FullName  string `json:"fullName"`
		CloneURL  string `json:"cloneUrl"`
		Username  string `json:"username"` // for a private repository of any other Git server
		Token     string `json:"token"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	var r core.Repo
	var remote string
	var err error
	switch {
	case in.CloneURL != "" && in.Token != "":
		r, err = s.findWithPassword(c.Request.Context(), in.CloneURL, in.Username, in.Token)
	case in.CloneURL != "":
		r, err = s.findByAddress(c.Request.Context(), in.CloneURL)
	default:
		r, remote, err = s.findOnAccount(c.Request.Context(), in.AccountID, in.FullName)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	v, err := s.attach(context.WithoutCancel(c.Request.Context()), httpx.User(c), r, remote)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": v})
}

// findByAddress takes a pasted address: of a public repository, of a private one on a server where an account is
// connected, or an SSH address, whose key is still to be added there.
func (s *Service) findByAddress(ctx context.Context, raw string) (core.Repo, error) {
	a, err := parseAddress(raw)
	if err != nil {
		return core.Repo{}, err
	}
	if isSSH(a.URL) {
		return core.Repo{Provider: a.Provider, FullName: a.FullName, CloneURL: a.URL, DefaultBranch: "main", Private: true}, nil
	}
	r, err := s.findPublic(ctx, s.git, a)
	if err != nil && a.Provider != providerGitHub {
		if known, found, ferr := s.findKnown(ctx, a); found || ferr != nil {
			return known, ferr
		}
	}
	return r, err
}

// findPublic checks an address by asking the server for its branches.
func (s *Service) findPublic(ctx context.Context, git *gitHost, a address) (core.Repo, error) {
	l, err := git.refs(ctx, a.URL)
	if err != nil {
		return core.Repo{}, err
	}
	// A renamed repository redirects: keep the address it really has.
	if l.URL != a.URL {
		if a, err = parseAddress(l.URL); err != nil {
			return core.Repo{}, err
		}
	}
	if l.Default == "" && len(l.Branches) > 0 && a.Provider == providerGitHub {
		if g, err := s.gh.repo(ctx, "", a.FullName); err == nil { // else the likeliest one is taken
			l.Default = g.DefaultBranch
		}
	}
	b, err := mainBranch(l)
	return core.Repo{Provider: a.Provider, FullName: a.FullName, CloneURL: a.URL, DefaultBranch: b}, err
}

func mainBranch(l refList) (string, error) {
	if len(l.Branches) == 0 {
		return "", errRepoEmpty
	}
	if l.Default == "" || l.Branches[l.Default] == "" {
		names := sortedBranches(l.Branches, "main")
		l.Default = names[0].Name
	}
	if checkBranch(l.Default) != nil {
		return "", errNotGit("unusable default branch")
	}
	return l.Default, nil
}

func (s *Service) findOnAccount(ctx context.Context, accountID, full string) (core.Repo, string, error) {
	full = strings.TrimSpace(full)
	if accountID == "" {
		return core.Repo{}, "", core.Bad("accountId", "account_missing", core.T("Please choose an account, or enter the address of a repository.", "Lütfen bir hesap seçin ya da bir deponun adresini yazın."))
	}
	if _, err := parseAddress("https://example.com/" + full); err != nil || !strings.Contains(full, "/") {
		return core.Repo{}, "", core.Bad("fullName", "repo_name_invalid", core.T("The repository name should look like owner/name.", "Depo adı sahip/ad biçiminde olmalı."))
	}
	src, err := s.source(ctx, accountID)
	if err != nil {
		s.noteAccount(ctx, accountID, err)
		return core.Repo{}, "", err
	}
	g, err := s.lookUp(ctx, src, full)
	if err == nil {
		err = s.readable(ctx, src, g)
	}
	s.noteAccount(ctx, accountID, err)
	if err != nil {
		return core.Repo{}, "", err
	}
	r, err := onAccount(src, g)
	return r, remoteID(g), err
}

func (s *Service) patchRepo(c *gin.Context, r repoRow) {
	var in struct {
		PollSeconds *int      `json:"pollSeconds"`
		MayRead     *[]string `json:"mayRead"`
		Marks       *bool     `json:"marks"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if (in.PollSeconds == nil && in.MayRead == nil && in.Marks == nil) || (in.PollSeconds != nil && !slices.Contains([]int{0, 30, 60, 300, 900}, *in.PollSeconds)) {
		httpx.Fail(c, core.Bad("pollSeconds", "poll_invalid", core.T("Please choose one of the offered intervals.", "Lütfen sunulan aralıklardan birini seçin.")))
		return
	}
	ctx, p := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	noted := map[string]any{"name": r.FullName}
	if in.MayRead != nil {
		if err := s.setMayRead(ctx, p, r.ID, *in.MayRead); err != nil {
			httpx.Fail(c, err)
			return
		}
		noted["mayRead"] = *in.MayRead
	}
	if in.Marks != nil {
		if err := s.setMarks(ctx, r, *in.Marks); err != nil {
			httpx.Fail(c, err)
			return
		}
		noted["marks"] = *in.Marks
	}
	if in.PollSeconds != nil {
		if _, err := s.store.DB.ExecContext(ctx, `UPDATE repos SET poll_seconds=? WHERE id=?`, *in.PollSeconds, r.ID); err != nil {
			httpx.Fail(c, err)
			return
		}
		s.newInterval(r.ID)
		r.PollSeconds, noted["pollSeconds"] = *in.PollSeconds, *in.PollSeconds
	}
	s.audit.Record(ctx, p, "repo.update", core.GrantRepo, r.ID, noted)
	v, err := s.fullView(ctx, r, p)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": v})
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
			logWarn("webhook left on the Git server", r.FullName, err)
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
	token, git, err := s.reach(ctx, r.Repo)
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
		l, err = git.refs(ctx, r.CloneURL)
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
