package gitsrc

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/store"
)

// forge is a site that keeps Git repositories, is not github.com, and can list them.
type forge struct {
	title string
	home  string // where it is when nobody runs it on their own
	api   string
	list  string // the newest first, one page
	need  string // what the token must be allowed to do
	hooks string // and for webhooks
	marks string // and to mark commits
}

var forges = map[string]forge{
	providerGitLab: {"GitLab", "https://gitlab.com", "/api/v4", "/projects?membership=true&archived=false&order_by=last_activity_at&per_page=100&page=%d", "read_api, read_repository", "api", "api"},
	providerGitea:  {"Gitea", "", "/api/v1", "/user/repos?limit=50&page=%d", "read:user, read:repository", "write:repository", "write:repository"},
	providerGHE:    {"GitHub Enterprise", "", "/api/v3", "/user/repos?sort=pushed&per_page=100&page=%d", "repo", "admin:repo_hook", "repo:status"},
}

// siteName is how people call the place a repository comes from.
func siteName(provider string) core.Text {
	if f, ok := forges[provider]; ok {
		return core.Plain(f.title)
	} else if provider == providerGitHub {
		return core.Plain("GitHub")
	}
	return core.T("The Git server", "Git sunucusu")
}

// forgeRepo holds the names that GitLab uses next to those of the others.
type forgeRepo struct {
	ghRepo
	Path       string    `json:"path_with_namespace"`
	Visibility string    `json:"visibility"`
	Active     time.Time `json:"last_activity_at"`
	Updated    time.Time `json:"updated_at"`
}

func (r forgeRepo) plain(src source) ghRepo {
	g := r.ghRepo
	if r.Path != "" {
		g.FullName, g.Private = r.Path, r.Visibility != "public"
	}
	for _, t := range []time.Time{r.Active, r.Updated} {
		if g.PushedAt.IsZero() {
			g.PushedAt = t
		}
	}
	// Not the address the server gives: behind a proxy or a tunnel it is often wrong, and the token must stay with this server.
	g.URL = src.base + "/" + g.FullName + ".git"
	return g
}

// ask calls the API of a forge.
func (s *Service) ask(ctx context.Context, src source, method, path string, in, out any) (http.Header, error) {
	f := forges[src.provider]
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, src.base+f.api+path, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", "gocker")
	r.Header.Set("Accept", "application/json")
	r.Header.Set("Authorization", "Bearer "+src.token)
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.git.client.Do(r)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		return nil, hostError(r.URL.Hostname(), err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxForgeAnswer))
	if err != nil {
		return nil, hostError(r.URL.Hostname(), err)
	}
	cause := fmt.Errorf("%s %s: status %d: %s", method, r.URL.Path, resp.StatusCode, oneLine(string(b), 200))
	switch c := resp.StatusCode; {
	case c == http.StatusUnauthorized:
		return nil, errGitToken.With(cause)
	case c == http.StatusForbidden:
		return nil, errForgeRights(f, f.need).With(cause)
	case c == http.StatusNotFound:
		return nil, errForgeMissing.With(cause)
	case c < 200 || c > 299:
		return nil, core.Unavailable("git_unexpected", core.Tf("%s gave an answer we did not expect. Please try again in a few minutes.", "%s beklemediğimiz bir yanıt verdi. Lütfen birkaç dakika sonra tekrar deneyin.", f.title)).With(cause)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return nil, errNoForge(f).With(err)
		}
	}
	return resp.Header, nil
}

const maxForgeAnswer = 16 << 20

var errForgeMissing = core.Conflict("git_not_found", core.T(
	"The Git server cannot find this, or the token is not allowed to see it.",
	"Git sunucusu bunu bulamıyor ya da anahtarın onu görme izni yok."))

func errForgeRights(f forge, need string) *core.Error {
	return core.Conflict("git_token_rights", core.Tf(
		"%s does not allow this with the token. Create one with these permissions: %s.",
		"%s bu anahtarla buna izin vermiyor. Şu izinlerle bir anahtar oluşturun: %s.", f.title, need))
}

func errNoForge(f forge) *core.Error {
	return core.Bad("baseUrl", "git_no_such_site", core.Tf(
		"There is no %s at this address. Copy the address of its start page.",
		"Bu adreste bir %s yok. Giriş sayfasının adresini kopyalayın.", f.title))
}

var errNoList = core.Conflict("git_no_list", core.T(
	"This server cannot list repositories. Add each one with its address.",
	"Bu sunucu depoları listeleyemiyor. Her birini adresiyle ekleyin."))

// page lists what an account can see, one page at a time. next is 0 at the end.
func (s *Service) page(ctx context.Context, src source, n int) (list []ghRepo, next int, err error) {
	if src.provider == providerGitHub {
		return s.gh.repos(ctx, src.token, n)
	}
	f, ok := forges[src.provider]
	if !ok {
		return nil, 0, errNoList
	}
	var got []forgeRepo
	h, err := s.ask(ctx, src, http.MethodGet, fmt.Sprintf(f.list, n), nil, &got)
	if err != nil {
		return nil, 0, err
	}
	for _, r := range got {
		list = append(list, r.plain(src))
	}
	if hasNext(h) {
		next = n + 1
	}
	return list, next, nil
}

// lookUp finds one repository of an account by its name.
func (s *Service) lookUp(ctx context.Context, src source, full string) (ghRepo, error) {
	path := "/repos/" + escaped(full)
	switch src.provider {
	case providerGitHub:
		return s.gh.repo(ctx, src.token, full)
	case providerGitLab:
		path = "/projects/" + url.PathEscape(full)
	case providerGit:
		return ghRepo{}, errNoList
	}
	var r forgeRepo
	_, err := s.ask(ctx, src, http.MethodGet, path, nil, &r)
	return r.plain(src), err
}

// addHook makes the site tell us about pushes; dropHook ends that.
func (s *Service) addHook(ctx context.Context, src source, r repoRow, target, secret string) (string, error) {
	if src.provider == providerGitHub {
		return s.gh.createHook(ctx, src.token, r.FullName, target, secret)
	}
	path, in := hooksPath(src, r), any(gin.H{
		"name": "web", "type": "gitea", "active": true, "events": []string{"push"}, "config": gin.H{"url": target, "content_type": "json", "secret": secret},
	})
	if src.provider == providerGitLab {
		in = gin.H{"url": target, "token": secret, "push_events": true, "tag_push_events": true, "enable_ssl_verification": true}
	}
	var out struct {
		ID int64 `json:"id"`
	}
	_, err := s.ask(ctx, src, http.MethodPost, path, in, &out)
	if errors.Is(err, errForgeMissing) || errors.Is(err, errForgeRights(forge{}, "")) {
		err = errForgeRights(forges[src.provider], forges[src.provider].hooks).With(err)
	}
	return itoa(out.ID), err
}

func (s *Service) dropHook(ctx context.Context, src source, r repoRow) error {
	if src.provider == providerGitHub {
		return s.gh.deleteHook(ctx, src.token, r.FullName, r.hookID)
	}
	_, err := s.ask(ctx, src, http.MethodDelete, hooksPath(src, r)+"/"+url.PathEscape(r.hookID), nil, nil)
	if errors.Is(err, errForgeMissing) { // somebody removed it there
		return nil
	}
	return err
}

func hooksPath(src source, r repoRow) string {
	if src.provider == providerGitLab {
		return "/projects/" + url.PathEscape(r.remoteID) + "/hooks"
	}
	return "/repos/" + escaped(r.FullName) + "/hooks"
}

func escaped(path string) string { return (&url.URL{Path: path}).EscapedPath() }

var anyToken = lazyre.New(`^[!-~]{1,1000}$`)

// addServer connects an account on a Git server that is not github.com, or renews its token.
func (s *Service) addServer(c *gin.Context, in newAccount) {
	ctx := c.Request.Context()
	src := source{id: in.AccountID, provider: in.Provider, token: strings.TrimSpace(in.Token)}
	f, ok := forges[in.Provider]
	if !ok {
		httpx.Fail(c, core.Bad("provider", "provider_unknown", core.T("Gocker does not know this kind of Git server.", "Gocker bu tür bir Git sunucusunu tanımıyor.")))
		return
	}
	if !anyToken.MatchString(src.token) {
		httpx.Fail(c, core.Bad("token", "token_invalid", core.T("This does not look like a token. Copy it again.", "Bu bir anahtara benzemiyor. Yeniden kopyalayın.")))
		return
	}
	var err error
	if in.AccountID != "" {
		err = store.NotFound(s.store.DB.QueryRowContext(ctx, `SELECT base_url FROM git_accounts WHERE id=? AND provider=?`, in.AccountID, in.Provider).Scan(&src.base))
	} else {
		src.base, err = cleanBase(in.BaseURL, f.home)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var u struct {
		ghUser
		Username string `json:"username"`
		FullName string `json:"full_name"`
	}
	_, err = s.ask(ctx, src, http.MethodGet, "/user", nil, &u)
	if u.Login == "" {
		u.Login = u.Username
	}
	switch {
	case errors.Is(err, errGitToken):
		err = core.Bad("token", "token_rejected", core.Tf("%s does not accept this token. Check that you copied all of it and that it has not expired.", "%s bu anahtarı kabul etmiyor. Tamamını kopyaladığınızı ve süresinin dolmadığını kontrol edin.", f.title)).With(err)
	case errors.Is(err, errForgeMissing), err == nil && u.Login == "":
		err = errNoForge(f)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if u.Name == "" {
		u.Name = u.FullName
	}
	s.keepAccount(c, account{Provider: in.Provider, BaseURL: src.base, Name: u.Name, Login: u.Login}, src.token, in.AccountID, nil)
}

// cleanBase checks the address of a Git server.
func cleanBase(raw, home string) (string, error) {
	if raw = strings.TrimSpace(raw); raw == "" && home != "" {
		return home, nil
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	bad := core.Bad("baseUrl", "url_invalid", core.T("Please enter the address of your Git server, for example https://git.example.com.", "Lütfen Git sunucunuzun adresini yazın, örneğin https://git.example.com."))
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || len(raw) > maxAddress {
		return "", bad
	}
	if u.Scheme != "https" {
		return "", core.Bad("baseUrl", "url_not_https", core.T("The address must start with https://, because the token travels there. A server without a certificate can be used with the SSH address of a repository.", "Anahtar oraya gönderildiği için adres https:// ile başlamalı. Sertifikası olmayan bir sunucu, deponun SSH adresiyle kullanılabilir."))
	}
	host, ok := cleanHost(u.Hostname(), u.Port())
	if !ok || strings.Contains(u.Path, "..") || hasControl(u.Path) {
		return "", bad
	}
	if host == "github.com" || host == "www.github.com" {
		return "", core.Bad("baseUrl", "use_github", core.T("This is GitHub itself. Connect it with “Connect GitHub”.", "Bu, GitHub'ın kendisi. Onu “GitHub'ı bağla” ile bağlayın."))
	}
	return "https://" + host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

// findWithPassword connects one private repository of any Git server with a user name and a token.
func (s *Service) findWithPassword(ctx context.Context, raw, user, token string) (core.Repo, error) {
	a, err := parseAddress(raw)
	if err != nil {
		return core.Repo{}, err
	}
	if user, token = strings.TrimSpace(user), strings.TrimSpace(token); user == "" {
		user = "git" // most servers only look at the token
	}
	switch {
	case a.Provider == providerGitHub:
		return core.Repo{}, core.Bad("cloneUrl", "use_github", core.T("This repository is on GitHub. Connect it with “Connect GitHub”: that needs no token.", "Bu depo GitHub'da. Onu “GitHub'ı bağla” ile ekleyin: anahtar gerekmez."))
	case isSSH(a.URL):
		return core.Repo{}, core.Bad("cloneUrl", "url_ssh", core.T("An SSH address needs no user name and no token. Leave them empty.", "SSH adresi için kullanıcı adı ve anahtar gerekmez. Onları boş bırakın."))
	case !anyToken.MatchString(token) || strings.Contains(user, ":") || hasControl(user) || len(user) > 200:
		return core.Repo{}, core.Bad("token", "token_invalid", core.T("This user name or token cannot be used. Copy both again.", "Bu kullanıcı adı ya da anahtar kullanılamaz. İkisini de yeniden kopyalayın."))
	}
	r, err := s.findPublic(ctx, s.git.as(access{user: user, secret: token}), a)
	if err != nil {
		return r, err
	}
	base, now := originOf(r.CloneURL), s.now().UnixMilli()
	r.AccountID, r.Private = core.NewID("git"), true
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT id FROM git_accounts WHERE provider=? AND base_url=? AND login=?`, providerGit, base, user).Scan(&r.AccountID)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.ExecContext(ctx, `INSERT INTO git_accounts (id, provider, base_url, name, login, token_enc, created_at, last_ok_at) VALUES (?,?,?,?,?,?,?,?)`,
				r.AccountID, providerGit, base, strings.TrimPrefix(base, "https://"), user, s.store.Box.Seal(tokenScope(r.AccountID), token), now, now)
		} else if err == nil { // the newer token works, that much is known
			_, err = tx.ExecContext(ctx, `UPDATE git_accounts SET token_enc=?, last_ok_at=?, last_error='' WHERE id=?`, s.store.Box.Seal(tokenScope(r.AccountID), token), now, r.AccountID)
		}
		return err
	})
	return r, err
}

// findKnown tries the accounts on the server of an address, for a repository that strangers may not read.
func (s *Service) findKnown(ctx context.Context, a address) (r core.Repo, found bool, err error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id, base_url FROM git_accounts WHERE base_url<>'' ORDER BY created_at, id`)
	if err != nil {
		return r, false, err
	}
	var ids []string
	for rows.Next() {
		var id, base string
		if err := rows.Scan(&id, &base); err != nil {
			_ = rows.Close()
			return r, false, err
		}
		if originOf(base) == originOf(a.URL) {
			ids = append(ids, id)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return r, false, err
	}
	for _, id := range ids {
		src, err := s.source(ctx, id)
		if err != nil {
			continue
		}
		g, err := s.gitAs(src, a.URL)
		if err != nil {
			continue
		}
		if r, err = s.findPublic(ctx, g, a); err == nil {
			r.AccountID, r.Private = id, true
			return r, true, nil
		}
	}
	return r, false, nil
}
