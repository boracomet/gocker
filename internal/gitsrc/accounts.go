package gitsrc

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/store"
)

// account is a connected Git account. The token never leaves the database through it.
type account struct {
	ID        string `json:"id"`
	Provider  string `json:"provider"`
	Name      string `json:"name"`
	Login     string `json:"login"`
	CreatedAt int64  `json:"createdAt"`
	LastOKAt  int64  `json:"lastOkAt"`
	LastError string `json:"lastError"`

	App       bool   `json:"app"`       // approved on GitHub, not with a token
	Installed bool   `json:"installed"` // the repositories were chosen
	ManageURL string `json:"manageUrl"` // where they are chosen
	Follow    bool   `json:"follow"`    // new repositories are added by themselves
	BaseURL   string `json:"baseUrl"`   // of a server that is not github.com
}

const accountCols = `id, provider, name, login, created_at, last_ok_at, last_error, app_id, app_slug, installation_id, manage_url, base_url`

func scanAccount(row interface{ Scan(...any) error }, locale string) (a account, err error) {
	var app, slug, installation string
	err = row.Scan(&a.ID, &a.Provider, &a.Name, &a.Login, &a.CreatedAt, &a.LastOKAt, &a.LastError, &app, &slug, &installation, &a.ManageURL, &a.BaseURL)
	a.LastError = unpackText(a.LastError).In(locale)
	if a.App, a.Installed = app != "", installation != ""; a.App && a.ManageURL == "" {
		a.ManageURL = installURL(slug)
	}
	return a, err
}

func (s *Service) listAccounts(c *gin.Context) {
	ctx := c.Request.Context()
	rows, err := s.store.DB.QueryContext(ctx, `SELECT `+accountCols+` FROM git_accounts ORDER BY created_at, id`)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer rows.Close()
	items := []account{}
	for rows.Next() {
		a, err := scanAccount(rows, httpx.User(c).Locale)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		items = append(items, a)
	}
	err = rows.Err()
	var f followed
	if err == nil {
		_ = rows.Close()
		f, err = s.follows(ctx)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	for i := range items {
		_, items[i].Follow = f[items[i].ID]
	}
	httpx.OK(c, gin.H{"items": items})
}

var tokenPattern = lazyre.New(`^[A-Za-z0-9_.-]{20,1000}$`)

type newAccount struct {
	Provider  string `json:"provider"`
	BaseURL   string `json:"baseUrl"` // of a server that is not github.com
	Token     string `json:"token"`
	AccountID string `json:"accountId"`
}

// addAccount connects a Git account. With accountId it gives that account a new token, which is how an
// expired one is renewed without touching the repositories. Without it a second token of the same person is
// an account of its own: GitHub limits the recommended kind of token to one owner, so whoever has personal
// repositories and an organisation needs two.
func (s *Service) addAccount(c *gin.Context) {
	var in newAccount
	if !httpx.Bind(c, &in) {
		return
	}
	switch in.Provider {
	case providerGitHub:
	case providerGit:
		s.renewPassword(c, in)
		return
	default:
		s.addServer(c, in)
		return
	}
	in.Token = strings.TrimSpace(in.Token)
	if !tokenPattern.MatchString(in.Token) {
		httpx.Fail(c, core.Bad("token", "token_invalid", core.T("This does not look like a GitHub token. Copy it again; it usually starts with github_pat_ or ghp_.", "Bu bir GitHub anahtarına benzemiyor. Yeniden kopyalayın; genellikle github_pat_ ya da ghp_ ile başlar.")))
		return
	}
	s.gh.pauseUntil(in.Token, time.Time{}, nil) // a person asked: look now
	u, h, err := s.gh.user(c.Request.Context(), in.Token)
	if errors.Is(err, errTokenRejected) {
		err = core.Bad("token", "token_rejected", core.T("GitHub does not accept this token. Check that you copied all of it and that it has not expired.", "GitHub bu anahtarı kabul etmiyor. Tamamını kopyaladığınızı ve süresinin dolmadığını kontrol edin.")).With(err)
	} else if err == nil && u.Login == "" {
		err = errGitHubOdd.With(errors.New("no login in the answer"))
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.keepAccount(c, account{Provider: providerGitHub, Name: u.Name, Login: u.Login}, in.Token, in.AccountID, tokenWarnings(h, s.now()))
}

// keepAccount saves an account that was just seen to work, and answers.
func (s *Service) keepAccount(c *gin.Context, a account, token, id string, warnings []core.Text) {
	ctx := context.WithoutCancel(c.Request.Context())
	a, renewed, err := s.saveAccount(ctx, a, token, id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	action := "git.account.create"
	if renewed {
		action = "git.account.update"
		s.checkSoon()
	}
	s.audit.Record(ctx, httpx.User(c), action, "git_account", a.ID, map[string]any{"name": a.Login, "provider": a.Provider})
	if warnings == nil {
		warnings = []core.Text{}
	}
	httpx.OK(c, gin.H{"item": a, "warnings": warnings})
}

// renewPassword gives an account of a plain Git server, which came with its first repository, a new token.
func (s *Service) renewPassword(c *gin.Context, in newAccount) {
	ctx := c.Request.Context()
	a, err := scanAccount(s.store.DB.QueryRowContext(ctx, `SELECT `+accountCols+` FROM git_accounts WHERE id=? AND provider=?`, in.AccountID, providerGit), httpx.User(c).Locale)
	if err = store.NotFound(err); err == nil && !anyToken.MatchString(strings.TrimSpace(in.Token)) {
		err = core.Bad("token", "token_invalid", core.T("This does not look like a token. Copy it again.", "Bu bir anahtara benzemiyor. Yeniden kopyalayın."))
	}
	var one string
	if err == nil { // such a server cannot be asked about an account, only about a repository
		err = s.store.DB.QueryRowContext(ctx, `SELECT COALESCE(MIN(clone_url),'') FROM repos WHERE account_id=?`, a.ID).Scan(&one)
	}
	if err == nil && one != "" {
		_, err = s.git.as(access{user: a.Login, secret: strings.TrimSpace(in.Token)}).refs(ctx, one)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.keepAccount(c, a, strings.TrimSpace(in.Token), a.ID, nil)
}

// saveAccount stores a token. id names the account to renew. Without it, an account of the same person is
// renewed when GitHub refuses its token anyway; in every other case the token is a new account.
func (s *Service) saveAccount(ctx context.Context, a account, token, id string) (_ account, renewed bool, err error) {
	now := s.now().UnixMilli()
	a.ID, a.Name, a.Login, a.CreatedAt, a.LastOKAt, a.LastError = core.NewID("git"), oneLine(a.Name, 100), oneLine(a.Login, 100), now, now, ""
	if a.Name == "" {
		a.Name = a.Login
	}
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		if id != "" {
			var login string
			if err := tx.QueryRowContext(ctx, `SELECT login FROM git_accounts WHERE id=? AND app_id=''`, id).Scan(&login); err != nil {
				return store.NotFound(err)
			}
			if !strings.EqualFold(login, a.Login) {
				return core.Bad("token", "token_other_account", core.Tf(
					"This token belongs to “%s”, but the account is “%s”. Create the token while you are signed in there as that person.",
					"Bu anahtar “%s” hesabına ait, bağlı hesap ise “%s”. Anahtarı orada o hesapla giriş yapmışken oluşturun.", a.Login, login))
			}
			err = tx.QueryRowContext(ctx, `SELECT id, created_at FROM git_accounts WHERE id=?`, id).Scan(&a.ID, &a.CreatedAt)
		} else {
			err = tx.QueryRowContext(ctx, `SELECT id, created_at FROM git_accounts WHERE provider=? AND base_url=? AND login=? COLLATE NOCASE AND app_id='' AND (last_error<>'' OR base_url<>'') ORDER BY created_at LIMIT 1`, a.Provider, a.BaseURL, a.Login).Scan(&a.ID, &a.CreatedAt)
		}
		if renewed = err == nil; renewed {
			_, err = tx.ExecContext(ctx, `UPDATE git_accounts SET name=?, token_enc=?, last_ok_at=?, last_error='' WHERE id=?`, a.Name, s.store.Box.Seal(tokenScope(a.ID), token), now, a.ID)
			return err
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO git_accounts (id, provider, base_url, name, login, token_enc, created_at, last_ok_at) VALUES (?,?,?,?,?,?,?,?)`, a.ID, a.Provider, a.BaseURL, a.Name, a.Login, s.store.Box.Seal(tokenScope(a.ID), token), now, now)
		return err
	})
	return a, renewed, err
}

// tokenWarnings looks at what GitHub tells about a token. Only classic tokens have scopes.
func tokenWarnings(h http.Header, now time.Time) []core.Text {
	out := []core.Text{}
	if _, classic := h["X-Oauth-Scopes"]; classic {
		var scopes []string
		full := false
		for v := range strings.SplitSeq(h.Get("X-OAuth-Scopes"), ",") {
			if v = oneLine(v, 40); v != "" {
				scopes = append(scopes, v)
				full = full || v == "repo"
			}
		}
		if full || len(scopes) > 1 {
			out = append(out, core.Tf(
				"This is a classic token with wide access (%s): it opens every repository of the account. A fine-grained token for only the repositories you deploy is safer. It needs Contents: Read-only, Metadata: Read-only and, for webhooks, Webhooks: Read and write.",
				"Bu, geniş yetkili klasik bir anahtar (%s): hesabın bütün depolarını açar. Yalnızca yayınladığınız depolar için ince ayarlı (fine-grained) bir anahtar daha güvenlidir. Gereken izinler: Contents: Read-only, Metadata: Read-only ve webhook için Webhooks: Read and write.", strings.Join(scopes[:min(len(scopes), 20)], ", ")))
		}
		if !full {
			out = append(out, core.T(
				"This classic token cannot read private repositories. If you need them, create a token that may.",
				"Bu klasik anahtar özel depoları okuyamaz. Onlara ihtiyacınız varsa okuyabilen bir anahtar oluşturun."))
		}
	}
	// GitHub sends e.g. "2027-01-31 10:00:00 UTC" or a numeric offset.
	for _, layout := range []string{"2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700"} {
		if t, err := time.Parse(layout, h.Get("GitHub-Authentication-Token-Expiration")); err == nil && t.Before(now.AddDate(0, 3, 0)) {
			day := t.Format("2006-01-02")
			out = append(out, core.Tf(
				"This token expires on %s. After that day Gocker cannot get new versions until you connect the account again with a new token.",
				"Bu anahtarın süresi %s tarihinde doluyor. O günden sonra hesabı yeni bir anahtarla yeniden bağlayana kadar Gocker yeni sürümleri alamaz.", day))
			break
		}
	}
	return out
}

func (s *Service) deleteAccount(c *gin.Context) {
	id := c.Param("id")
	ctx := context.WithoutCancel(c.Request.Context())
	var login, slug, manage string
	app, keyErr := s.ghApp(ctx, id) // an account whose key cannot be opened can still be removed
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT login, app_slug, manage_url FROM git_accounts WHERE id=?`, id).Scan(&login, &slug, &manage); err != nil {
			return store.NotFound(err)
		}
		// Private repositories stop working now; say so at once instead of at the next check.
		if _, err := tx.ExecContext(ctx, `UPDATE repos SET last_error=? WHERE account_id=? AND private=1`, packText(errAccountGone.Message), id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM git_accounts WHERE id=?`, id) // repositories stay, without an account
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit.Record(ctx, httpx.User(c), "git.account.delete", "git_account", id, map[string]any{"name": login})
	s.dropToken(id)
	left := ""
	if slug != "" {
		if keyErr != nil {
			app.installation = ""
		}
		left = s.removeApp(ctx, app, slug, manage)
	}
	httpx.OK(c, gin.H{"left": left})
}

type remoteRepo struct {
	FullName      string `json:"fullName"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"defaultBranch"`
	Description   string `json:"description"`
	PushedAt      int64  `json:"pushedAt"`
	ConnectedID   string `json:"connectedId"`
}

const (
	searchPages = 10 // pages one search looks through
	searchHits  = 30 // enough to fill the list
)

// accountRepos lists what the account's token can see. nextPage is 0 at the end.
func (s *Service) accountRepos(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	page := 1
	if v := c.Query("page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 10000 {
			httpx.Fail(c, core.Bad("page", "page_invalid", core.T("This page number is not valid.", "Bu sayfa numarası geçerli değil.")))
			return
		}
		page = n
	}
	q := strings.ToLower(strings.TrimSpace(c.Query("q")))
	if len(q) > 100 {
		httpx.Fail(c, core.Bad("q", "search_too_long", core.T("Please search for something shorter.", "Lütfen daha kısa bir şey arayın.")))
		return
	}
	id := c.Param("id")
	src, err := s.source(ctx, id)
	if err != nil {
		s.noteAccount(ctx, id, err)
		httpx.Fail(c, err)
		return
	}
	connected := map[string]string{}
	rows, err := s.repos(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	for _, r := range rows {
		// One that does not work through another account is offered here, so that it can be moved.
		if p.RepoLevel(r.ID) >= core.LevelView && r.AccountID != "" && (r.AccountID == id || r.problem.IsZero()) {
			connected[strings.ToLower(r.CloneURL)] = r.ID
		}
	}
	items := []remoteRepo{}
	next := page
	for range searchPages {
		var list []ghRepo
		list, next, err = s.page(ctx, src, next)
		s.noteAccount(ctx, id, err)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		for _, r := range list {
			if q != "" && !strings.Contains(strings.ToLower(r.FullName), q) {
				continue
			}
			address := r.URL
			if address == "" {
				address = githubURL(r.FullName)
			}
			items = append(items, remoteRepo{FullName: r.FullName, Private: r.Private, DefaultBranch: r.DefaultBranch, Description: oneLine(r.Description, 200),
				PushedAt: millis(r.PushedAt), ConnectedID: connected[strings.ToLower(address)]})
		}
		if next == 0 || q == "" || len(items) >= searchHits {
			break
		}
	}
	httpx.OK(c, gin.H{"items": items, "nextPage": next})
}
