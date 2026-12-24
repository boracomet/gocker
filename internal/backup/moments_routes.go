package backup

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func (s *Service) momentRoutes(g *gin.RouterGroup) {
	g.GET("/moments", s.listMoments)
	g.PUT("/moments/:app", s.followIt)
	g.DELETE("/moments/:app", s.o.Confirm, s.unfollow)
	g.POST("/moments/:app", s.goBack)
}

type momentView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	On      bool   `json:"on"`
	Days    int    `json:"days"`
	Size    int64  `json:"size"`
	Spans   []span `json:"spans"`
	Problem string `json:"problem"` // in the language of the person who asks
}

func (s *Service) momentView(app core.App, plan momentPlan, p *core.Principal) momentView {
	v := momentView{ID: app.ID, Name: app.Name, On: plan.Days > 0, Days: plan.Days, Spans: []span{}}
	if !v.On {
		v.Days = defaultDays
		return v
	}
	h, err := s.historyOf(app.ID)
	if err != nil {
		v.Problem = messageOf(err).In(p.Locale)
		return v
	}
	v.Size, v.Spans = h.size(), h.spans()
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case !h.problem.IsZero():
		v.Problem = h.problem.In(p.Locale)
	case !h.copyWrong.IsZero():
		v.Problem = h.copyWrong.In(p.Locale)
	}
	return v
}

func (s *Service) listMoments(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	plans, err := s.momentPlans(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	apps, err := s.st.Apps(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	items := []momentView{}
	for _, a := range apps {
		if a.TemplateID == momentEngine && may(p, a) {
			items = append(items, s.momentView(a, plans[a.ID], p))
		}
	}
	slices.SortFunc(items, func(a, b momentView) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	httpx.OK(c, gin.H{"items": items})
}

var errOtherApp = core.Conflict("not_postgres", core.T(
	"This works with PostgreSQL from the catalogue only.",
	"Bu yalnızca katalogdaki PostgreSQL ile çalışır."))

// postgres returns the app of a route when it is one that can go back, or answers the request itself.
func (s *Service) postgres(c *gin.Context) (core.App, bool) {
	app, err := s.managed(c.Request.Context(), httpx.User(c), c.Param("app"))
	if err == nil && app.TemplateID != momentEngine {
		err = errOtherApp
	}
	if err != nil {
		httpx.Fail(c, err)
	}
	return app, err == nil
}

func (s *Service) followIt(c *gin.Context) {
	var in struct {
		Days int `json:"days"`
	}
	app, ok := s.postgres(c)
	if !ok || !httpx.Bind(c, &in) {
		return
	}
	if in.Days < 1 || in.Days > maxDays {
		httpx.Fail(c, core.Bad("days", "bad_days", core.Tf("Choose between 1 and %d days.", "1 ile %d gün arasında seçin.", maxDays)))
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	plans, err := s.momentPlans(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if plans[app.ID].Days == 0 { // what can be known at once is answered at once
		if err := s.canFollow(ctx, app); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	plan := momentPlan{Days: in.Days}
	if err := s.changePlans(ctx, func(all map[string]momentPlan) { all[app.ID] = plan }); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(ctx, p, "backup.moments", app.ID, map[string]any{"app": app.Name, "days": plan.Days})
	httpx.OK(c, gin.H{"item": s.momentView(app, plan, p)})
}

func (s *Service) canFollow(ctx context.Context, app core.App) error {
	d, err := s.serverOf(ctx, app)
	if err != nil {
		if hasCode(err, errNoDriver.Code) {
			return err
		}
		return errStartFirst.With(err)
	}
	p, err := s.logState(ctx, d)
	if err != nil {
		return errStartFirst.With(err)
	}
	return p.unfit()
}

var errStartFirst = core.Conflict("start_first", core.T(
	"The database does not answer. Start this app first, then turn this on.",
	"Veritabanı yanıt vermiyor. Önce bu uygulamayı başlatın, sonra bunu açın."))

func (s *Service) unfollow(c *gin.Context) {
	app, ok := s.postgres(c)
	if !ok {
		return
	}
	ctx := context.WithoutCancel(c.Request.Context())
	h, err := s.historyOf(app.ID)
	if err == nil {
		h.mu.Lock()
		if h.using > 0 {
			err = errInUse
		}
		h.mu.Unlock()
	}
	if err == nil {
		err = s.changePlans(ctx, func(all map[string]momentPlan) {
			if _, on := all[app.ID]; on {
				all[app.ID] = momentPlan{} // the database has to hear of it as well
			}
		})
	}
	if err == nil {
		err = s.dropHistory(app.ID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(ctx, httpx.User(c), "backup.moments", app.ID, map[string]any{"app": app.Name, "days": 0})
	httpx.OK(c, nil)
}

// goBack sets up an earlier moment as a backup. With back it is put back at once, which replaces the data in use.
func (s *Service) goBack(c *gin.Context) {
	var in struct {
		At   int64 `json:"at"`
		Back bool  `json:"back"`
	}
	app, ok := s.postgres(c)
	if !ok || !httpx.Bind(c, &in) {
		return
	}
	if in.Back {
		if s.o.Confirm(c); c.IsAborted() {
			return
		}
	}
	ctx, p := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	h, err := s.historyOf(app.ID)
	if err == nil {
		err = s.full(ctx, kindApp, app.ID)
	}
	if err == nil && in.Back && app.Desired != core.StateRunning {
		err = errStartApp
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	m, done, err := h.find(in.At)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !s.tryTake() {
		done()
		httpx.Fail(c, errBusy)
		return
	}
	r := s.draft(kindApp, app, p.UserID, markMoment)
	r.From = core.Tf("As it was on %s.", "%s anındaki hâli.", time.UnixMilli(in.At).Format("2006-01-02 15:04:05"))
	end := s.hold(r.ID)
	free := func() { end(); done(); s.give() }
	if err := s.insert(ctx, *r); err != nil {
		free()
		httpx.Fail(c, err)
		return
	}
	answer := s.view(*r, app, p)
	started := s.launch(func(ctx context.Context) {
		defer free()
		s.runMoment(ctx, r, app, h, m, in.Back, p.UserID)
	})
	if !started {
		logIf("row not removed", s.forget(ctx, r.ID))
		free()
		httpx.Fail(c, errClosing)
		return
	}
	s.audit(ctx, p, "backup.moment", r.ID, map[string]any{"app": app.Name, "at": in.At, "back": in.Back})
	httpx.OK(c, gin.H{"item": answer})
}
