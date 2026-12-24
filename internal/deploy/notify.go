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
	case core.DeployTrial:
		s.o.Notify.Notify(ctx, core.Event{
			Kind: core.EventDeployLive, Severity: core.SeverityInfo, AppID: app.ID, Link: link,
			Title: core.Tf("%s: a new version is on trial", "%s: yeni bir sürüm deneniyor", app.Name),
			Body: core.Tf("Version #%d runs beside the live one. In the panel you decide who gets it.",
				"#%d numaralı sürüm yayındakinin yanında çalışıyor. Kimlerin göreceğine panelde siz karar verirsiniz.", d.Number),
		})
	case core.DeployWaiting:
		if d.WaitsFor != core.WaitsForApproval {
			return // it goes live by itself
		}
		s.o.Notify.Notify(ctx, core.Event{
			Kind: core.EventDeployWaiting, Severity: core.SeverityInfo, AppID: app.ID, Link: link,
			Title: core.Tf("%s: version #%d waits for an approval", "%s: #%d numaralı sürüm onay bekliyor", app.Name, d.Number),
			Body: core.T("It is ready. Somebody who manages the app decides in the panel whether it goes live.",
				"Hazır. Yayına girip girmeyeceğine uygulamayı yöneten biri panelde karar verir."),
		})
	case core.DeployFailed:
		s.o.Notify.Notify(ctx, core.Event{
			Kind: core.EventDeployFailed, Severity: core.SeverityWarning, AppID: app.ID, Link: link,
			Title: core.Tf("%s: version #%d did not go live", "%s: #%d numaralı sürüm yayına alınamadı", app.Name, d.Number), Body: d.Error,
		})
	}
}

// notifyCertificate is about names that visitors already use, the panel's own name included.
func (s *Service) notifyCertificate(ctx context.Context, host, severity string, why core.Text) {
	e := core.Event{
		Kind: core.EventCertificate, Severity: severity, Link: "/settings", Key: host,
		Title: core.Tf("%s: the certificate could not be renewed", "%s: sertifika yenilenemedi", host), Body: why,
	}
	if s.st.DB.QueryRowContext(ctx, `SELECT app_id FROM domains WHERE host=?`, host).Scan(&e.AppID) == nil {
		e.Link = "/apps/" + e.AppID
	}
	s.o.Notify.Notify(ctx, e)
}

func (s *Service) notifyCrash(ctx context.Context, app core.App, exitCode int) {
	s.o.Notify.Notify(ctx, core.Event{
		Kind: core.EventAppCrashed, Severity: core.SeverityCritical, AppID: app.ID, Link: "/apps/" + app.ID,
		Title: core.Tf("%s keeps stopping", "%s sürekli kapanıyor", app.Name),
		Body:  crashText(exitCode),
	})
}
