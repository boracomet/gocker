package deploy

import (
	"context"

	"github.com/boracomet/gocker/internal/core"
)

func (s *Service) notifyDeployment(ctx context.Context, app core.App, d core.Deployment) {
	link := "/apps/" + app.ID
	switch d.Status {
	case core.DeployLive:
		body := core.Tf("Version #%d is live.", "#%d numaralı sürüm yayında.", d.Number)
		if d.CommitMessage != "" {
			body = core.Tf("Version #%d is live: %s", "#%d numaralı sürüm yayında: %s", d.Number, d.CommitMessage)
		}
		s.o.Notify.Notify(ctx, core.Event{
			Kind: core.EventDeployLive, Severity: core.SeverityInfo, AppID: app.ID, Link: link,
			Title: core.Tf("%s: new version is live", "%s: yeni sürüm yayında", app.Name), Body: body,
		})
	case core.DeployFailed:
		s.o.Notify.Notify(ctx, core.Event{
			Kind: core.EventDeployFailed, Severity: core.SeverityWarning, AppID: app.ID, Link: link,
			Title: core.Tf("%s: version #%d did not go live", "%s: #%d numaralı sürüm yayına alınamadı", app.Name, d.Number), Body: d.Error,
		})
	}
}

func (s *Service) notifyCrash(ctx context.Context, app core.App, exitCode int) {
	s.o.Notify.Notify(ctx, core.Event{
		Kind: core.EventAppCrashed, Severity: core.SeverityCritical, AppID: app.ID, Link: "/apps/" + app.ID,
		Title: core.Tf("%s keeps stopping", "%s sürekli kapanıyor", app.Name),
		Body:  crashText(exitCode),
	})
}
