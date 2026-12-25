package deploy

import (
	"context"
	"log/slog"

	"github.com/boracomet/gocker/internal/core"
)

// markCommit tells the Git server how a version of a commit goes, for people who look at a pull request and have no
// account in the panel. What was live before says nothing new about its commit.
func (s *Service) markCommit(ctx context.Context, app core.App, d core.Deployment) {
	if s.o.Marks == nil || app.Source != core.SourceGit || d.CommitSHA == "" {
		return
	}
	switch d.Trigger {
	case core.TriggerRollback, core.TriggerMove, core.TriggerArrive, core.TriggerTakeover:
		return
	}
	m, note := core.CommitMark{SHA: d.CommitSHA}, core.Text{}
	switch d.Status {
	case core.DeployBuilding:
		m.State, note = core.MarkPending, core.Tf("Version #%d is on its way", "#%d numaralı sürüm yolda", d.Number)
	case core.DeployWaiting:
		m.State, note = core.MarkPending, core.Tf("Version #%d is ready and waits to go live", "#%d numaralı sürüm hazır, yayına girmeyi bekliyor", d.Number)
	case core.DeployLive:
		m.State, note = core.MarkGood, core.Tf("Version #%d is live", "#%d numaralı sürüm yayında", d.Number)
	case core.DeployTrial:
		m.State, note = core.MarkGood, core.Tf("Version #%d is on trial", "#%d numaralı sürüm deneniyor", d.Number)
	case core.DeployFailed:
		m.State, note = core.MarkBad, core.Tf("Version #%d did not go live. Its log in the panel says why", "#%d numaralı sürüm yayına alınamadı. Nedeni paneldeki günlükte yazar", d.Number)
	case core.DeployCanceled, core.DeploySuperseded:
		if s.liveCommit(ctx, app.ID) == d.CommitSHA { // another version of the same commit made it
			return
		}
		m.State, note = core.MarkCanceled, core.Tf("Version #%d was not needed any more", "#%d numaralı sürüme gerek kalmadı", d.Number)
	default:
		return
	}
	who := app.CreatedBy
	m.Name = "gocker/" + app.Slug
	if app.Preview.Of != "" { // one name for the previews of all requests, so that a rule can wait for it
		of, err := s.st.App(ctx, app.Preview.Of)
		if err != nil {
			return
		}
		who, m.Name = of.CreatedBy, "gocker/"+of.Slug+"/preview"
	}
	m.Note = note.In(s.localeOf(ctx, who))
	if m.State == core.MarkGood {
		m.URL = s.openAt(ctx, app)
	}
	s.o.Marks.MarkCommit(ctx, app.RepoID, m)
}

func (s *Service) liveCommit(ctx context.Context, appID string) (sha string) {
	_ = s.st.DB.QueryRowContext(ctx, `SELECT d.commit_sha FROM deployments d JOIN apps a ON a.current_id=d.id WHERE a.id=?`, appID).Scan(&sha)
	return sha
}

// openAt is where people outside find an app, "" when it has no address there. A new name counts too, although nobody
// has seen it work yet.
func (s *Service) openAt(ctx context.Context, app core.App) (url string) {
	all, err := s.st.Domains(ctx, app.ID)
	if err != nil {
		slog.Warn("address of an app not looked up", "app", app.ID, "err", err)
	}
	best := -1
	for _, d := range all {
		n := standing(d, app.Web)
		if n == 0 && (core.IsStar(d.Host) || d.Service != "") {
			continue
		}
		if n > best {
			best, url = n, s.domainURL(app, d)
		}
	}
	return url
}
