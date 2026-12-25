package gitsrc

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

// repoRow is a repository with what only this module needs to know.
type repoRow struct {
	core.Repo
	problem core.Text // LastError in both languages
	apps    int
	hookID  string
	hookEnc string
	hookURL string // what GitHub was told

	remoteID string // the site's number for the repository, "" when it is not known

	publicKey, hostKey string // of a repository with an SSH address

	marks        bool // its Git server hears how every version went
	marksProblem core.Text
}

const repoCols = `r.id, COALESCE(r.account_id,''), r.provider, r.full_name, r.clone_url, r.default_branch, r.private, r.poll_seconds, r.webhook_on, r.last_checked_at, r.last_error, r.created_at, r.webhook_remote_id, r.webhook_secret_enc, r.webhook_url, r.remote_id, r.public_key, r.host_key, r.marks, r.marks_error, (SELECT COUNT(*) FROM apps a WHERE a.repo_id = r.id)`

func scanRepo(row interface{ Scan(...any) error }) (r repoRow, err error) {
	var problem, marks string
	err = row.Scan(&r.ID, &r.AccountID, &r.Provider, &r.FullName, &r.CloneURL, &r.DefaultBranch, &r.Private, &r.PollSeconds, &r.WebhookOn, &r.LastCheckedAt, &problem, &r.CreatedAt, &r.hookID, &r.hookEnc, &r.hookURL, &r.remoteID, &r.publicKey, &r.hostKey, &r.marks, &marks, &r.apps)
	r.problem, r.marksProblem = unpackText(problem), unpackText(marks)
	return r, err
}

func (s *Service) repo(ctx context.Context, id string) (repoRow, error) {
	r, err := scanRepo(s.store.DB.QueryRowContext(ctx, `SELECT `+repoCols+` FROM repos r WHERE r.id = ?`, id))
	return r, store.NotFound(err)
}

func (s *Service) repos(ctx context.Context) ([]repoRow, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT `+repoCols+` FROM repos r ORDER BY r.full_name COLLATE NOCASE, r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repoRow
	for rows.Next() {
		r, err := scanRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// repoView is a repository as the API shows it to one person.
type repoView struct {
	core.Repo
	Level core.Level `json:"level"`
	Apps  int        `json:"apps"`

	PublicKey string `json:"publicKey,omitempty"` // to add on the Git server
	HostKey   string `json:"hostKey,omitempty"`   // fingerprint of the server that was met
	Ready     bool   `json:"ready"`               // false while the key was not checked

	MayRead []string `json:"mayRead,omitempty"` // other repositories it may read as its submodules; only for whoever manages it
}

func (r repoRow) view(p *core.Principal) repoView {
	v := repoView{Repo: r.Repo, Level: p.RepoLevel(r.ID), Apps: r.apps, PublicKey: r.publicKey, HostKey: fingerprint(r.hostKey), Ready: r.publicKey == "" || r.hostKey != ""}
	v.LastError = r.problem.In(p.Locale)
	return v
}

// The last_error columns hold a core.Text as JSON, so each person reads it in their language.
func packText(t core.Text) string {
	if t.IsZero() {
		return ""
	}
	b, _ := json.Marshal(t)
	return string(b)
}

func unpackText(s string) (t core.Text) {
	if s != "" && json.Unmarshal([]byte(s), &t) != nil {
		t = core.Plain(s)
	}
	return t
}

// insertRepo stores a new repository. A role that cannot see every repository gets "manage" on
// this one; otherwise the person who connected it could not even open it.
func (s *Service) insertRepo(ctx context.Context, p *core.Principal, r core.Repo, remote string) (granted bool, err error) {
	account := any(nil)
	if r.AccountID != "" {
		account = r.AccountID
	}
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO repos (id, account_id, provider, full_name, clone_url, default_branch, private, poll_seconds, created_at, remote_id) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			r.ID, account, r.Provider, r.FullName, r.CloneURL, r.DefaultBranch, r.Private, r.PollSeconds, r.CreatedAt, remote); err != nil {
			return err
		}
		if p.RepoLevel(r.ID) >= core.LevelManage {
			return nil
		}
		granted = true
		_, err := tx.ExecContext(ctx, `INSERT INTO role_grants (role_id, kind, target_id, level) VALUES (?, 'repo', ?, ?)`, p.RoleID, r.ID, int(core.LevelManage))
		return err
	})
	return granted, err
}

// removeRepo deletes a repository and the grants on it. A repository with apps is refused by the database.
func (s *Service) removeRepo(ctx context.Context, id string) error {
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM repos WHERE id=?`, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM role_grants WHERE kind='repo' AND target_id=?`, id)
		return err
	})
	if err == nil {
		s.forgetLarge(id)
	}
	return err
}

func (s *Service) setHook(ctx context.Context, id string, on bool, remoteID, sealed, address string) error {
	_, err := s.store.DB.ExecContext(ctx, `UPDATE repos SET webhook_on=?, webhook_remote_id=?, webhook_secret_enc=?, webhook_url=? WHERE id=?`, on, remoteID, sealed, address, id)
	return err
}

func remoteID(g ghRepo) string {
	if g.ID == 0 {
		return ""
	}
	return itoa(g.ID)
}

// sameRepo asks GitHub what is behind the name of a repository now. A name can move: after a rename the old
// one leads to the new place only until somebody else takes it. So a new name is saved at once, and a
// repository that is not the one we connected is refused. standard is its main branch.
func (s *Service) sameRepo(ctx context.Context, r core.Repo, token string) (now core.Repo, standard string, err error) {
	g, err := s.gh.repo(ctx, token, r.FullName)
	if err != nil {
		return r, "", err
	}
	var known string
	if err := s.store.DB.QueryRowContext(ctx, `SELECT remote_id FROM repos WHERE id=?`, r.ID).Scan(&known); err != nil {
		return r, "", store.NotFound(err)
	}
	id := remoteID(g)
	if !validGitHubName(g.FullName) || id == "" {
		return r, "", errGitHubOdd.With(errors.New("no usable name or number of the repository"))
	}
	if known != "" && known != id {
		return r, "", errOtherRepo
	}
	if known == id && g.FullName == r.FullName {
		return r, g.DefaultBranch, nil
	}
	return s.newAddress(ctx, r, g.FullName, githubURL(g.FullName), id), g.DefaultBranch, nil
}

// newAddress saves where a repository is now.
func (s *Service) newAddress(ctx context.Context, r core.Repo, full, cloneURL, id string) core.Repo {
	r.FullName, r.CloneURL = full, cloneURL
	_, err := s.store.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE repos SET full_name=?, clone_url=?, remote_id=CASE WHEN ?='' THEN remote_id ELSE ? END WHERE id=?`, full, cloneURL, id, id, r.ID)
	if err != nil { // e.g. the new address was connected separately
		logWarn("new address of a repository not saved", r.ID, err)
	}
	return r
}

func hookScope(repoID string) string     { return "repos:" + repoID + ":webhook_secret" }
func tokenScope(accountID string) string { return "git_accounts:" + accountID + ":token" }

// accountToken opens the token of an account. Call it right before the token is used.
func (s *Service) accountToken(ctx context.Context, accountID string) (string, error) {
	a := ghApp{account: accountID}
	key, err := s.openKey(ctx, accountID, &a)
	if err != nil || a.id == "" {
		return key, err
	}
	a.key = key
	return s.appToken(ctx, a)
}

// openKey opens what an account keeps: a token, or the private key of its app. Then it also fills in a.
func (s *Service) openKey(ctx context.Context, accountID string, a *ghApp) (string, error) {
	var sealed string
	if err := s.store.DB.QueryRowContext(ctx, `SELECT token_enc, app_id, installation_id FROM git_accounts WHERE id=?`, accountID).Scan(&sealed, &a.id, &a.installation); err != nil {
		return "", store.NotFound(err)
	}
	t, err := s.store.Box.Open(tokenScope(accountID), sealed)
	if err != nil {
		return "", errTokenUnreadable.With(err)
	}
	return t, nil
}

// repoToken is the token to use for a repository, "" for public ones.
func (s *Service) repoToken(ctx context.Context, r core.Repo) (string, error) {
	if r.AccountID == "" {
		if r.Private {
			return "", errAccountGone
		}
		return "", nil
	}
	t, err := s.accountToken(ctx, r.AccountID)
	if errors.Is(err, core.ErrNotFound) {
		return "", errAccountGone.With(err)
	}
	return t, err
}

// noteAccount keeps the state people see on the accounts page. Successes are written at most
// once an hour: checks run every minute and must not write each time.
func (s *Service) noteAccount(ctx context.Context, accountID string, err error) {
	if accountID == "" {
		return
	}
	ctx, now := context.WithoutCancel(ctx), s.now().UnixMilli()
	var werr error
	switch {
	case err == nil:
		_, werr = s.store.DB.ExecContext(ctx, `UPDATE git_accounts SET last_ok_at=?, last_error='' WHERE id=? AND (last_error<>'' OR last_ok_at<?)`, now, accountID, now-3600_000)
	case errors.Is(err, errTokenRejected) || errors.Is(err, errTokenUnreadable) || errors.Is(err, errAppRemoved) || errors.Is(err, errGitToken):
		s.dropToken(accountID)
		_, werr = s.store.DB.ExecContext(ctx, `UPDATE git_accounts SET last_error=? WHERE id=?`, packText(asText(err)), accountID)
	}
	if werr != nil {
		logWarn("account state not saved", accountID, werr)
	}
}

// heads returns the recorded newest commit per branch.
func (s *Service) heads(ctx context.Context, repoID string) (map[string]string, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT branch, sha FROM repo_heads WHERE repo_id=?`, repoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var b, sha string
		if err := rows.Scan(&b, &sha); err != nil {
			return nil, err
		}
		out[b] = sha
	}
	return out, rows.Err()
}

// firstHead records a branch that was never seen before and leaves a known one alone.
func (s *Service) firstHead(ctx context.Context, repoID, branch, sha string) error {
	_, err := s.store.DB.ExecContext(ctx, `INSERT INTO repo_heads (repo_id, branch, sha, seen_at) VALUES (?,?,?,?) ON CONFLICT DO NOTHING`, repoID, branch, sha, s.now().UnixMilli())
	return err
}

// moveHead records that a branch went from one commit to another. Only one caller gets true for
// the same move, however many webhooks and checks see it, and that one starts the deployments.
func (s *Service) moveHead(ctx context.Context, repoID, branch, from, to string) (moved bool, err error) {
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE repo_heads SET sha=?, seen_at=? WHERE repo_id=? AND branch=? AND sha=? AND sha<>?`, to, s.now().UnixMilli(), repoID, branch, from, to)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		moved = n == 1
		return err
	})
	return moved && err == nil, err
}

// Tokens returns a token for every connected GitHub account that has a working one. The panel looks for new versions
// of itself with them, because those may lie in a private repository.
func (s *Service) Tokens(ctx context.Context) []string {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id FROM git_accounts WHERE provider='github' ORDER BY created_at, id`)
	if err != nil {
		logWarn("the GitHub accounts cannot be read", "", err)
		return nil
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Close()
	var out []string
	for _, id := range ids {
		if t, err := s.accountToken(ctx, id); err == nil && t != "" {
			out = append(out, t)
		}
	}
	return out
}
