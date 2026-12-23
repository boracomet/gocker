package deploy

import (
	"context"
	"log/slog"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/share"
)

// Sharer gives apps a temporary address on the internet. share.Service is the real one.
type Sharer interface {
	Open(appID string) error
	Close(appID string) bool
	State(appID string) *share.State
}

var (
	errNotWeb = core.Conflict("not_web", core.T(
		"This app has no web page, so it cannot have a name. You can change that in its settings.",
		"Bu uygulamanın web sayfası yok, bu yüzden ona ad verilemez. Bunu ayarlarından değiştirebilirsiniz."))
	errNoShare = core.Unavailable("no_shares", core.T("Temporary addresses are not available here.", "Geçici adresler burada kullanılamıyor."))
)

func (s *Service) shared(appID string) *share.State {
	if s.o.Share == nil {
		return nil
	}
	return s.o.Share.State(appID)
}

// openShare asks for a temporary address. The answer comes at once; the state in it tells how it goes on.
func (s *Service) openShare(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	err := error(errNoShare)
	switch {
	case !app.Web || app.Port == 0:
		err = errNotWeb
	case app.CurrentID == "":
		err = errNotDeployed
	case s.o.Share != nil:
		err = s.o.Share.Open(app.ID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx := c.Request.Context()
	s.o.Audit.Record(ctx, p, "share.open", "app", app.ID, map[string]any{"name": app.Name})
	s.tellNow(ctx, app, nil)
	httpx.OK(c, gin.H{"share": s.shared(app.ID)})
}

func (s *Service) closeShare(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if s.endShare(app.ID) {
		s.o.Audit.Record(ctx, p, "share.close", "app", app.ID, map[string]any{"name": app.Name})
		s.tellNow(ctx, app, nil)
	}
	httpx.OK(c, nil)
}

func (s *Service) endShare(appID string) bool { return s.o.Share != nil && s.o.Share.Close(appID) }

// ShareChanged is called when a temporary address began to work, stopped working or could not be had.
func (s *Service) ShareChanged(appID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.base), 10*time.Second)
	defer cancel()
	app, err := s.st.App(ctx, appID)
	if err != nil {
		slog.Debug("temporary address of an app that is gone", "app", appID, "err", err)
		return
	}
	s.tellNow(ctx, app, nil)
}
