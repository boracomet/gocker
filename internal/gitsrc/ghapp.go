package gitsrc

import (
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Connecting GitHub without copying a key. The panel sends the browser to GitHub with the description of a
// private GitHub App; the person creates it there, chooses the repositories, and GitHub sends the browser back.
// Each connection is an app of its own that belongs to the person or the organisation, so nobody else, not even
// the makers of Gocker, holds a key to the code. Its private key is sealed like a token; with it Gocker gets
// access for an hour at a time.

const (
	githubWeb = "https://github.com"
	homepage  = "https://github.com/boracomet/gocker"
	startTime = time.Hour // GitHub's limit for the whole way
	maxStarts = 200
)

// appStart remembers who set out for GitHub.
type appStart struct {
	userID string
	at     time.Time
}

// ghApp is the key of one connection.
type ghApp struct {
	account, id, installation string
	key                       string // PEM
}

type appToken struct {
	token string
	until time.Time
}

var (
	errStart = core.Bad("", "github_start_unknown", core.T(
		"This answer from GitHub is too old, or it was used already. Please start again with “Connect GitHub”.",
		"GitHub'dan gelen bu yanıt çok eski ya da daha önce kullanılmış. Lütfen “GitHub'ı bağla” ile yeniden başlayın."))
	errAppUnfinished = core.Conflict("github_unfinished", core.T(
		"This connection is not finished. Choose on GitHub which repositories Gocker may read.",
		"Bu bağlantı tamamlanmadı. Gocker'ın hangi depoları okuyabileceğini GitHub'da seçin."))
	errAppRemoved = core.Conflict("github_removed", core.T(
		"Gocker's access was removed or paused on GitHub. Choose the repositories on GitHub again.",
		"Gocker'ın erişimi GitHub'da kaldırılmış ya da durdurulmuş. Depoları GitHub'da yeniden seçin."))
	errAppUnknown = core.Conflict("github_removed", core.T(
		"GitHub does not know this connection any more. Check that the clock of this machine is right. If it is, disconnect the account and connect GitHub again.",
		"GitHub bu bağlantıyı artık tanımıyor. Bu makinenin saatinin doğru olduğunu kontrol edin. Doğruysa hesabın bağlantısını kesip GitHub'ı yeniden bağlayın."))
)

var (
	organisationName = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
	appCode          = lazyre.New(`^[A-Za-z0-9_-]{8,200}$`)
	appSlug          = lazyre.New(`^[a-z0-9][a-z0-9-]{0,99}$`)
)

// startApp answers what the browser has to send to GitHub.
func (s *Service) startApp(c *gin.Context) {
	var in struct {
		Organisation string `json:"organisation"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	target := githubWeb + "/settings/apps/new"
	if in.Organisation = strings.TrimSpace(in.Organisation); in.Organisation != "" {
		if !organisationName.MatchString(in.Organisation) {
			httpx.Fail(c, core.Bad("organisation", "organisation_invalid", core.T("Type the name as it is in the address of the organisation: github.com/name.", "Adı, kuruluşun adresinde yazdığı gibi yazın: github.com/ad.")))
			return
		}
		target = githubWeb + "/organizations/" + in.Organisation + "/settings/apps/new"
	}
	back := panelAddress(c) + "/"
	rights := gin.H{"contents": "read", "metadata": "read", "pull_requests": "read"}
	if s.hookBase() != "" { // only a panel that GitHub can reach has a use for webhooks
		rights["repository_hooks"] = "write"
	}
	manifest, err := json.Marshal(gin.H{
		"name": "Gocker " + strings.ToLower(rand.Text()[:6]), // unique on all of GitHub; the person can change it there
		"url":  homepage, "public": false, "redirect_url": back, "setup_url": back, "setup_on_update": true,
		"hook_attributes":     gin.H{"url": homepage, "active": false}, // GitHub wants an address even when it is not used
		"default_permissions": rights,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	state, now := rand.Text(), s.now()
	s.mu.Lock()
	for k, v := range s.starts {
		if now.Sub(v.at) > startTime || len(s.starts) >= maxStarts {
			delete(s.starts, k)
		}
	}
	s.starts[state] = appStart{httpx.User(c).UserID, now}
	s.mu.Unlock()
	httpx.OK(c, gin.H{"action": target + "?state=" + state, "manifest": string(manifest)})
}

// panelAddress is how the browser reached the panel. The origin check has compared it with the Host header.
func panelAddress(c *gin.Context) string {
	if u, err := url.Parse(c.GetHeader("Origin")); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
		return u.Scheme + "://" + u.Host
	}
	if c.Request.TLS != nil {
		return "https://" + c.Request.Host
	}
	return "http://" + c.Request.Host
}

// finishApp turns the code GitHub sent along into the key of the new app.
func (s *Service) finishApp(c *gin.Context) {
	var in struct {
		Code  string `json:"code"`
		State string `json:"state"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	p := httpx.User(c)
	s.mu.Lock()
	start, ok := s.starts[in.State]
	if ok = ok && start.userID == p.UserID; ok {
		delete(s.starts, in.State)
	}
	s.mu.Unlock()
	if !ok || s.now().Sub(start.at) > startTime || !appCode.MatchString(in.Code) {
		httpx.Fail(c, errStart)
		return
	}
	ctx := context.WithoutCancel(c.Request.Context()) // the code works once: a closed tab must not lose the key
	app, err := s.gh.convert(ctx, in.Code)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	now := s.now().UnixMilli()
	a := account{ID: core.NewID("git"), Provider: providerGitHub, Name: oneLine(app.Name, 100), Login: oneLine(app.Owner.Login, 100), CreatedAt: now, App: true, ManageURL: installURL(app.Slug)}
	if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO git_accounts (id, provider, name, login, token_enc, created_at, app_id, app_slug) VALUES (?,?,?,?,?,?,?,?)`,
		a.ID, a.Provider, a.Name, a.Login, s.store.Box.Seal(tokenScope(a.ID), app.PEM), now, itoa(app.ID), app.Slug); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit.Record(ctx, p, "git.account.create", "git_account", a.ID, map[string]any{"name": a.Login, "provider": a.Provider, "app": a.Name})
	httpx.OK(c, gin.H{"item": a})
}

// installURL is where a person chooses the repositories.
func installURL(slug string) string { return githubWeb + "/apps/" + slug + "/installations/new" }

// refreshApps asks GitHub which connections are finished. The browser may bring the number of an installation
// along; it only decides which account is opened, because the list comes from GitHub with our own key.
func (s *Service) refreshApps(c *gin.Context) {
	var in struct {
		InstallationID string `json:"installationId"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id FROM git_accounts WHERE app_id<>'' ORDER BY created_at DESC, id LIMIT 50`)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			httpx.Fail(c, err)
			return
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		httpx.Fail(c, err)
		return
	}
	connected, problem := "", error(nil)
	for _, id := range ids {
		inst, err := s.refreshApp(ctx, id)
		if errors.Is(err, errGitHubDown) || ctx.Err() != nil {
			problem = err
			break // the others would only wait as long
		}
		if err == nil && inst != "" && inst == in.InstallationID {
			connected = id
		}
	}
	if connected == "" && problem != nil {
		httpx.Fail(c, problem)
		return
	}
	httpx.OK(c, gin.H{"connected": connected})
}

// refreshApp saves where the app of an account is installed and returns that installation, "" for none.
func (s *Service) refreshApp(ctx context.Context, id string) (string, error) {
	app, err := s.ghApp(ctx, id)
	if err != nil {
		s.noteAccount(ctx, id, err)
		return "", err
	}
	var login, slug string
	if err := s.store.DB.QueryRowContext(ctx, `SELECT login, app_slug FROM git_accounts WHERE id=?`, id).Scan(&login, &slug); err != nil {
		return "", err
	}
	jwt, err := app.jwt(s.now())
	if err != nil {
		return "", err
	}
	list, err := s.gh.installations(ctx, jwt)
	if err != nil {
		s.noteAccount(ctx, id, err)
		return "", err
	}
	// The app is private, so it can only be installed where it belongs. The name decides should somebody have changed that.
	list = slices.DeleteFunc(list, func(i ghInstallation) bool { return i.SuspendedAt != nil })
	slices.SortStableFunc(list, func(a, b ghInstallation) int {
		return cmp.Compare(boolInt(!strings.EqualFold(a.Account.Login, login)), boolInt(!strings.EqualFold(b.Account.Login, login)))
	})
	ctx = context.WithoutCancel(ctx)
	s.dropToken(id) // the choice of repositories may have changed
	if len(list) == 0 {
		var problem string
		if app.installation != "" {
			problem = packText(errAppRemoved.Message)
		}
		_, err := s.store.DB.ExecContext(ctx, `UPDATE git_accounts SET installation_id='', manage_url='', last_error=CASE WHEN ?='' THEN last_error ELSE ? END WHERE id=?`, problem, problem, id)
		return "", err
	}
	found := list[0]
	if !strings.HasPrefix(found.HTMLURL, githubWeb+"/") {
		found.HTMLURL = ""
	}
	if name := oneLine(found.Account.Login, 100); name != "" {
		login = name
	}
	now := s.now().UnixMilli()
	_, err = s.store.DB.ExecContext(ctx, `UPDATE git_accounts SET installation_id=?, manage_url=?, login=?, last_ok_at=?, last_error='' WHERE id=?`, itoa(found.ID), found.HTMLURL, login, now, id)
	if err == nil && app.installation != itoa(found.ID) {
		s.checkSoon()
	}
	return itoa(found.ID), err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ghApp opens the key of an account that was connected through an app.
func (s *Service) ghApp(ctx context.Context, accountID string) (ghApp, error) {
	a := ghApp{account: accountID}
	key, err := s.openKey(ctx, accountID, &a)
	a.key = key
	return a, err
}

// appToken gives access for up to an hour. It is kept in memory only.
func (s *Service) appToken(ctx context.Context, a ghApp) (string, error) {
	if a.installation == "" {
		return "", errAppUnfinished
	}
	now := s.now()
	s.mu.Lock()
	t, ok := s.tokens[a.account]
	s.mu.Unlock()
	if ok && t.until.Sub(now) > 5*time.Minute { // a download may take a while
		return t.token, nil
	}
	jwt, err := a.jwt(now)
	if err != nil {
		return "", err
	}
	if t, err = s.gh.installationToken(ctx, jwt, a.installation); err != nil {
		return "", err
	}
	s.mu.Lock()
	s.tokens[a.account] = t
	s.mu.Unlock()
	return t.token, nil
}

func (s *Service) dropToken(accountID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, accountID)
}

// jwt proves to GitHub that we are the app.
func (a ghApp) jwt(now time.Time) (string, error) {
	key, err := parseAppKey(a.key)
	if err != nil {
		return "", errTokenUnreadable.With(err)
	}
	// A minute back, as GitHub advises, because clocks differ. Ten minutes are the most it accepts.
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(8 * time.Minute).Unix(), "iss": a.id})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	text := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(text))
	sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return text + "." + enc.EncodeToString(sig), nil
}

func parseAppKey(text string) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode([]byte(text))
	if b == nil {
		return nil, errors.New("not a PEM key")
	}
	if key, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return key, nil
	}
	any, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := any.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("not an RSA key")
	}
	return key, nil
}

// removeApp takes Gocker's access away on GitHub. The app itself can only be deleted by a person there; the
// address of the page for that is returned.
func (s *Service) removeApp(ctx context.Context, a ghApp, slug, manage string) string {
	if a.installation != "" {
		jwt, err := a.jwt(s.now())
		if err == nil {
			err = s.gh.uninstall(ctx, jwt, a.installation)
		}
		if err != nil {
			logWarn("access left on GitHub", a.account, err)
		}
	}
	return appSettings(slug, manage, "advanced")
}

// appSettings is a page on GitHub on which the owner of an app changes it.
func appSettings(slug, manage, page string) string {
	if rest, ok := strings.CutPrefix(manage, githubWeb+"/organizations/"); ok {
		if org, _, ok := strings.Cut(rest, "/"); ok && organisationName.MatchString(org) {
			return githubWeb + "/organizations/" + org + "/settings/apps/" + slug + "/" + page
		}
	}
	if manage == "" { // never installed, so we do not know whose it is; the app's own page leads its owner on
		return githubWeb + "/apps/" + slug
	}
	return githubWeb + "/settings/apps/" + slug + "/" + page
}

type ghNewApp struct {
	ID    int64  `json:"id"`
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	PEM   string `json:"pem"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
}

func (g *github) convert(ctx context.Context, code string) (a ghNewApp, err error) {
	_, _, err = g.do(ctx, call{method: http.MethodPost, path: "/app-manifests/" + code + "/conversions", out: &a})
	if st := apiStatus(err); st == http.StatusNotFound || st == http.StatusUnprocessableEntity {
		return a, errStart.With(err)
	}
	if err != nil {
		return a, err
	}
	if _, kerr := parseAppKey(a.PEM); kerr != nil || a.ID <= 0 || !appSlug.MatchString(a.Slug) || a.Owner.Login == "" {
		return a, errGitHubOdd.With(errors.Join(errors.New("unusable app"), kerr))
	}
	return a, nil
}

type ghInstallation struct {
	ID      int64  `json:"id"`
	HTMLURL string `json:"html_url"`
	Account struct {
		Login string `json:"login"`
	} `json:"account"`
	SuspendedAt *time.Time        `json:"suspended_at"`
	Permissions map[string]string `json:"permissions"`
}

func (g *github) installations(ctx context.Context, jwt string) (list []ghInstallation, err error) {
	_, _, err = g.do(ctx, call{path: "/app/installations?per_page=" + itoa(pageSize), token: jwt, out: &list})
	return list, appError(err, errAppUnknown)
}

func (g *github) installationToken(ctx context.Context, jwt, installation string) (appToken, error) {
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	_, _, err := g.do(ctx, call{method: http.MethodPost, path: "/app/installations/" + installation + "/access_tokens", token: jwt, out: &out})
	if err != nil {
		return appToken{}, appError(err, errAppRemoved)
	}
	if !isAppToken(out.Token) {
		return appToken{}, errGitHubOdd.With(errors.New("no installation token in the answer"))
	}
	return appToken{out.Token, out.ExpiresAt}, nil
}

func (g *github) uninstall(ctx context.Context, jwt, installation string) error {
	_, _, err := g.do(ctx, call{method: http.MethodDelete, path: "/app/installations/" + installation, token: jwt})
	if apiStatus(err) == http.StatusNotFound {
		return nil
	}
	return err
}

// appError explains a refusal of a question we asked as the app. A limit on requests explains itself.
func appError(err error, gone *core.Error) error {
	if !retryAfter(err).IsZero() {
		return err
	}
	switch apiStatus(err) {
	case http.StatusUnauthorized:
		return errAppUnknown.With(err)
	case http.StatusForbidden, http.StatusNotFound:
		return gone.With(err)
	}
	return err
}

// isAppToken tells the access of an app from a token a person made: GitHub marks its kinds of tokens.
func isAppToken(token string) bool { return strings.HasPrefix(token, "ghs_") }
