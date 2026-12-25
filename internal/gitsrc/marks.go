package gitsrc

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

// Marks on commits: a Git server shows beside a commit and on its pull request whether a version of it went live, and
// where. What has to be told is written down first, so that a restart or a server that is away for a while leaves no
// commit waiting for ever.

const (
	markAge   = 24 * time.Hour // after that nobody waits for it any more
	markPause = time.Minute    // before it is told again; longer each time
)

var (
	errNoMarks = core.Conflict("no_commit_marks", core.T(
		"Gocker can only mark the commits of a repository that comes from a connected account on GitHub, GitLab or Gitea. Connect the account under Code and add the repository from there.",
		"Gocker yalnızca bağlı bir GitHub, GitLab ya da Gitea hesabından eklenen depoların commit'lerini işaretleyebilir. Hesabı Kodlar sayfasında bağlayıp depoyu oradan ekleyin."))
	errMarkRight = core.Conflict("github_status_right", core.T(
		"This connection to GitHub may only read. To mark commits it needs one more permission, “Commit statuses: Read and write”. Allow it on GitHub, then turn this on again.",
		"Bu GitHub bağlantısı yalnızca okuyabiliyor. Commit'leri işaretlemek için bir izin daha gerekiyor: “Commit statuses: Read and write”. Bunu GitHub'da verin, sonra burayı yeniden açın."))
)

// MarkCommit implements core.CommitMarker.
func (s *Service) MarkCommit(ctx context.Context, repoID string, m core.CommitMark) {
	ctx = context.WithoutCancel(ctx)
	var on bool
	err := s.store.DB.QueryRowContext(ctx, `SELECT marks FROM repos WHERE id=?`, repoID).Scan(&on)
	if err == nil && on && validSHA(m.SHA) {
		_, err = s.store.DB.ExecContext(ctx, `INSERT INTO commit_marks (repo_id, sha, name, state, note, url, at) VALUES (?,?,?,?,?,?,?)
			ON CONFLICT (repo_id, sha, name) DO UPDATE SET state=excluded.state, note=excluded.note, url=excluded.url, at=excluded.at, turn=commit_marks.turn+1, tries=0, next_at=0`,
			repoID, m.SHA, m.Name, m.State, m.Note, m.URL, s.now().UnixMilli())
		s.markSoon()
	}
	if err != nil {
		logWarn("mark of a commit not noted", repoID, err)
	}
}

func (s *Service) markSoon() {
	select {
	case s.marked <- struct{}{}:
	default:
	}
}

// markLoop tells what is written down. It sleeps while there is nothing.
func (s *Service) markLoop(ctx context.Context) {
	for {
		var later <-chan time.Time
		if wait := s.sendMarks(ctx); wait > 0 {
			later = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.marked:
		case <-later:
		}
	}
}

type waitingMark struct {
	core.CommitMark
	repo        string
	turn, tries int
}

// sendMarks tells everything whose time has come and returns when to look again, 0 = when there is something new.
func (s *Service) sendMarks(ctx context.Context) time.Duration {
	now := s.now()
	list, err := s.waitingMarks(ctx, now)
	if err != nil {
		if ctx.Err() == nil {
			logWarn("marks of commits not read", "", err)
		}
		return markPause
	}
	away := map[string]bool{} // no need to wait for the same server again
	for _, m := range list {
		if away[m.repo] {
			s.markLater(ctx, m)
			continue
		}
		err := s.sendMark(ctx, m)
		if ctx.Err() != nil {
			return 0
		}
		s.noteMarks(ctx, m.repo, err)
		if err != nil && !refusedMark(err) {
			away[m.repo] = true
			s.markLater(ctx, m)
			continue
		}
		if _, err := s.store.DB.ExecContext(ctx, `DELETE FROM commit_marks WHERE repo_id=? AND sha=? AND name=? AND turn=?`, m.repo, m.SHA, m.Name, m.turn); err != nil {
			logWarn("mark of a commit not crossed out", m.repo, err)
		}
	}
	var next int64
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COALESCE(MIN(next_at), -1) FROM commit_marks`).Scan(&next); err != nil {
		return markPause
	} else if next < 0 {
		return 0
	}
	return max(time.UnixMilli(next).Sub(s.now()), time.Second)
}

func (s *Service) waitingMarks(ctx context.Context, now time.Time) ([]waitingMark, error) {
	if _, err := s.store.DB.ExecContext(ctx, `DELETE FROM commit_marks WHERE at<?`, now.Add(-markAge).UnixMilli()); err != nil {
		return nil, err
	}
	rows, err := s.store.DB.QueryContext(ctx, `SELECT repo_id, sha, name, state, note, url, turn, tries FROM commit_marks WHERE next_at<=? ORDER BY at LIMIT 100`, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []waitingMark
	for rows.Next() {
		var m waitingMark
		if err := rows.Scan(&m.repo, &m.SHA, &m.Name, &m.State, &m.Note, &m.URL, &m.turn, &m.tries); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Service) markLater(ctx context.Context, m waitingMark) {
	at := s.now().Add(min(markPause<<min(m.tries, 8), time.Hour)).UnixMilli()
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE commit_marks SET tries=tries+1, next_at=? WHERE repo_id=? AND sha=? AND name=? AND turn=?`, at, m.repo, m.SHA, m.Name, m.turn); err != nil {
		logWarn("mark of a commit not put off", m.repo, err)
	}
}

// noteMarks keeps for the panel why a server did not take a mark.
func (s *Service) noteMarks(ctx context.Context, repoID string, problem error) {
	text := ""
	if problem != nil {
		logWarn("commit not marked", repoID, problem)
		text = packText(asText(problem))
	}
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE repos SET marks_error=? WHERE id=? AND marks_error<>?`, text, repoID, text); err != nil {
		logWarn("result of a mark not saved", repoID, err)
	}
}

// refusedMark tells that asking again changes nothing, unlike with a server that is away.
func refusedMark(err error) bool {
	if st := apiStatus(err); st == http.StatusNotFound || st == http.StatusUnprocessableEntity {
		return true
	}
	var e *core.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case errMarkRight.Code, errNoMarks.Code, errForgeMissing.Code, "github_permission", "git_token_rights":
		return true
	}
	return false
}

// markWords are the names of the states: on GitHub, GitHub Enterprise and Gitea, and on GitLab.
var markWords = map[string][2]string{
	core.MarkPending: {"pending", "pending"}, core.MarkGood: {"success", "success"}, core.MarkBad: {"failure", "failed"}, core.MarkCanceled: {"error", "canceled"},
}

func (s *Service) sendMark(ctx context.Context, m waitingMark) error {
	r, err := s.repo(ctx, m.repo)
	if err != nil {
		return err
	}
	if !canMark(r) {
		return errNoMarks
	}
	src, err := s.source(ctx, r.AccountID)
	if err != nil {
		return err
	}
	words := markWords[m.State]
	in := gin.H{"state": words[0], "context": m.Name, "description": m.Note}
	if m.URL != "" {
		in["target_url"] = m.URL
	}
	path := "/repos/" + escaped(r.FullName) + "/statuses/" + m.SHA
	switch src.provider {
	case providerGitHub:
		_, _, err = s.gh.do(ctx, call{method: http.MethodPost, path: path, token: src.token, need: needStatuses, in: in})
		return err
	case providerGitLab:
		delete(in, "context")
		in["state"], in["name"] = words[1], m.Name
		path = "/projects/" + url.PathEscape(r.remoteID) + "/statuses/" + m.SHA
	}
	_, err = s.ask(ctx, src, http.MethodPost, path, in, nil)
	if errors.Is(err, errForgeRights(forge{}, "")) {
		f := forges[src.provider]
		return errForgeRights(f, f.marks).With(err)
	}
	if src.provider == providerGitLab && err != nil && strings.Contains(err.Error(), "Cannot transition status") {
		return nil // it shows this state already
	}
	return err
}

func canMark(r repoRow) bool { return r.AccountID != "" && r.Provider != providerGit }

// marksInfo is the part of GET /repos/:id about marks on commits.
type marksInfo struct {
	On       bool      `json:"on"`
	Possible bool      `json:"possible"`
	Problem  core.Text `json:"problem"`  // why the last one was not taken
	Need     string    `json:"need"`     // what a token must be allowed to do, "" when GitHub is connected without one
	AllowURL string    `json:"allowUrl"` // where that connection gets the right
	AgreeURL string    `json:"agreeUrl"` // and where it is confirmed
}

func (s *Service) marksInfo(ctx context.Context, r repoRow) marksInfo {
	m := marksInfo{On: r.marks, Possible: canMark(r), Problem: r.marksProblem}
	if !m.Possible {
		return m
	}
	if m.Need = forges[r.Provider].marks; r.Provider == providerGitHub {
		m.Need = "Commit statuses: Read and write"
		var slug, manage string
		if err := s.store.DB.QueryRowContext(ctx, `SELECT app_slug, manage_url FROM git_accounts WHERE id=?`, r.AccountID).Scan(&slug, &manage); err == nil && slug != "" {
			m.Need, m.AllowURL, m.AgreeURL = "", appSettings(slug, manage, "permissions"), cmp.Or(manage, installURL(slug))
		}
	}
	return m
}

// setMarks turns the marks of a repository on or off.
func (s *Service) setMarks(ctx context.Context, r repoRow, on bool) error {
	if on {
		if !canMark(r) {
			return errNoMarks
		}
		if err := s.mayMark(ctx, r); err != nil {
			return err
		}
	} else if _, err := s.store.DB.ExecContext(ctx, `DELETE FROM commit_marks WHERE repo_id=?`, r.ID); err != nil {
		return err
	}
	_, err := s.store.DB.ExecContext(ctx, `UPDATE repos SET marks=?, marks_error='' WHERE id=?`, on, r.ID)
	return err
}

// mayMark asks GitHub whether our app there has the right. What a token may do shows only when it is used.
func (s *Service) mayMark(ctx context.Context, r repoRow) error {
	if r.Provider != providerGitHub {
		return nil
	}
	app, err := s.ghApp(ctx, r.AccountID)
	if err != nil || app.id == "" {
		return err
	}
	jwt, err := app.jwt(s.now())
	if err != nil {
		return err
	}
	list, err := s.gh.installations(ctx, jwt)
	if err != nil {
		return err
	}
	for _, i := range list {
		if itoa(i.ID) == app.installation && i.Permissions["statuses"] == "write" {
			s.dropToken(r.AccountID) // the one in use was given out before
			return nil
		}
	}
	return errMarkRight
}
