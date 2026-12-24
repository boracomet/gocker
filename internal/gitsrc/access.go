package gitsrc

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

// access is what opens a private repository. Empty means that everybody may read it.
type access struct {
	user, secret string // over HTTPS

	key     string  // over SSH: the private key
	hostKey string  // the server as it was seen the first time
	met     *string // set only while a person gets to know a server: takes its key instead of comparing it
}

// as returns a host that shows a on every request.
func (g *gitHost) as(a access) *gitHost {
	c := *g
	c.access = a
	return &c
}

func (a access) header() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(a.user+":"+a.secret))
}

// reach says how a repository is read: through GitHub's API with the token, or, when that is "", by asking the Git server.
func (s *Service) reach(ctx context.Context, r core.Repo) (token string, g *gitHost, err error) {
	if r.Provider == providerGitHub {
		token, err = s.repoToken(ctx, r)
		return token, s.git, err
	}
	g, err = s.gitFor(ctx, r)
	return "", g, err
}

func (s *Service) gitFor(ctx context.Context, r core.Repo) (*gitHost, error) {
	if isSSH(r.CloneURL) {
		a, err := s.repoKey(ctx, r.ID)
		if err == nil && a.hostKey == "" {
			err = errKeyWaits
		}
		return s.git.as(a), err
	}
	if r.AccountID == "" {
		if r.Private {
			return nil, errAccountGone
		}
		return s.git, nil
	}
	src, err := s.source(ctx, r.AccountID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, errAccountGone.With(err)
	} else if err != nil {
		return nil, err
	}
	return s.gitAs(src, r.CloneURL)
}

// gitAs shows the token of an account, and only to the server it is for.
func (s *Service) gitAs(src source, repoURL string) (*gitHost, error) {
	if u, err := url.Parse(repoURL); err != nil || src.base == "" || originOf(src.base) != originOf(u.String()) {
		return nil, errOtherHost
	}
	return s.git.as(access{user: src.gitUser(), secret: src.token}), nil
}

// originOf cuts the path off a checked https address.
func originOf(address string) string {
	rest, ok := strings.CutPrefix(address, "https://")
	if !ok {
		return ""
	}
	host, _, _ := strings.Cut(rest, "/")
	return "https://" + strings.ToLower(host)
}

// source is a connected account, opened.
type source struct{ id, provider, base, login, token string }

// source opens an account. Call it right before it is used.
func (s *Service) source(ctx context.Context, id string) (source, error) {
	src := source{id: id}
	if err := s.store.DB.QueryRowContext(ctx, `SELECT provider, base_url, login FROM git_accounts WHERE id=?`, id).Scan(&src.provider, &src.base, &src.login); err != nil {
		return src, store.NotFound(err)
	}
	var err error
	src.token, err = s.accountToken(ctx, id)
	return src, err
}

// gitUser is the name that goes with the token when git asks for a password.
func (src source) gitUser() string {
	switch src.provider {
	case providerGitLab:
		return "oauth2"
	case providerGHE:
		return "x-access-token"
	}
	return src.login
}

var (
	errOtherHost = core.Conflict("git_other_host", core.T(
		"This repository lies on another server than its account, so Gocker does not send the token there. Remove the repository and add it again.",
		"Bu depo, hesabının bulunduğu sunucudan başka bir sunucuda; Gocker anahtarı oraya göndermez. Depoyu kaldırıp yeniden ekleyin."))
	errGitToken = core.Conflict("git_token_rejected", core.T(
		"The Git server does not accept this user name and token any more. Create a new token there and renew it here.",
		"Git sunucusu bu kullanıcı adını ve anahtarı artık kabul etmiyor. Orada yeni bir anahtar oluşturup burada yenileyin."))
	errGitNoAccess = core.Conflict("git_no_access", core.T(
		"The Git server does not show this repository to the connected account. Check the address, and that the token may read repositories.",
		"Git sunucusu bu depoyu bağlı hesaba göstermiyor. Adresi ve anahtarın depoları okuma izni olduğunu kontrol edin."))
)

// noAccess says what a refused answer means for a host with credentials.
func noAccess(status int) *core.Error {
	if status == http.StatusUnauthorized {
		return errGitToken
	}
	return errGitNoAccess
}
