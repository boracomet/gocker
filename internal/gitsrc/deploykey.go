package gitsrc

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// A repository with an SSH address is connected at once and gets a key of its own. It can be used as soon as a person
// has added the public half on the server and pressed "Check".

var (
	errKeyWaits = core.Conflict("git_key_waits", core.T(
		"The key of this repository was not checked yet. Open the repository here, add the key on the Git server and press “Check”.",
		"Bu deponun anahtarı henüz kontrol edilmedi. Depoyu burada açın, anahtarı Git sunucusuna ekleyip “Kontrol et” düğmesine basın."))
	errKeyRefused = core.Conflict("git_key_refused", core.T(
		"The Git server does not let this key read the repository. Check the address, and that the key was added to exactly this repository.",
		"Git sunucusu bu anahtarın depoyu okumasına izin vermiyor. Adresi ve anahtarın tam olarak bu depoya eklendiğini kontrol edin."))
	errKeyUnreadable = core.Conflict("git_key_unreadable", core.T(
		"Gocker cannot open the stored key of this repository any more. Make a new key and add it on the Git server.",
		"Gocker bu deponun kayıtlı anahtarını artık açamıyor. Yeni bir anahtar oluşturup Git sunucusuna ekleyin."))
	errNoDeployKey = core.Conflict("git_no_key", core.T("This repository does not use a key.", "Bu depo anahtar kullanmıyor."))
)

func keyScope(repoID string) string { return "repos:" + repoID + ":key" }

// repoKey opens the key of a repository.
func (s *Service) repoKey(ctx context.Context, repoID string) (a access, err error) {
	var sealed string
	if err := s.store.DB.QueryRowContext(ctx, `SELECT key_enc, host_key FROM repos WHERE id=?`, repoID).Scan(&sealed, &a.hostKey); err != nil {
		return a, store.NotFound(err)
	}
	if a.key, err = s.store.Box.Open(keyScope(repoID), sealed); err != nil {
		return a, errKeyUnreadable.With(err)
	}
	return a, nil
}

// setKey gives a repository a new key. The old one stops working for it at once.
func (s *Service) setKey(ctx context.Context, repoID string) error {
	private, public, err := newDeployKey()
	if err != nil {
		return err
	}
	_, err = s.store.DB.ExecContext(ctx, `UPDATE repos SET key_enc=?, public_key=?, last_error=? WHERE id=?`, s.store.Box.Seal(keyScope(repoID), private), public, packText(errKeyWaits.Message), repoID)
	return err
}

// renewKey is for a key that somebody else may have seen.
func (s *Service) renewKey(c *gin.Context, r repoRow) {
	ctx := context.WithoutCancel(c.Request.Context())
	if !isSSH(r.CloneURL) {
		httpx.Fail(c, errNoDeployKey)
		return
	}
	err := s.setKey(ctx, r.ID)
	if err == nil {
		r, err = s.repo(ctx, r.ID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit.Record(ctx, httpx.User(c), "repo.key.renew", core.GrantRepo, r.ID, map[string]any{"name": r.FullName})
	httpx.OK(c, gin.H{"item": r.view(httpx.User(c))})
}

// checkKey tries the key. The first time, and when a person says so, it also takes the server as it is now.
func (s *Service) checkKey(c *gin.Context, r repoRow) {
	var in struct {
		Trust bool `json:"trust"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if !isSSH(r.CloneURL) {
		httpx.Fail(c, errNoDeployKey)
		return
	}
	ctx := c.Request.Context()
	a, err := s.repoKey(ctx, r.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	seen := a.hostKey
	if in.Trust || seen == "" {
		a.met = &seen
	}
	l, err := s.git.as(a).refs(ctx, r.CloneURL)
	if err == nil {
		r.DefaultBranch, err = mainBranch(l)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx = context.WithoutCancel(ctx)
	if _, err = s.store.DB.ExecContext(ctx, `UPDATE repos SET host_key=?, default_branch=?, last_error='' WHERE id=?`, seen, r.DefaultBranch, r.ID); err == nil {
		s.forget(r.ID) // looks for new code from now on
		r, err = s.repo(ctx, r.ID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit.Record(ctx, httpx.User(c), "repo.key.check", core.GrantRepo, r.ID, map[string]any{"name": r.FullName, "server": fingerprint(seen)})
	httpx.OK(c, gin.H{"item": r.view(httpx.User(c))})
}
