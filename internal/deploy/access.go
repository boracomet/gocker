package deploy

import (
	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// allow answers "not found" to people who may not even see the app, so names do not leak.
func allow(p *core.Principal, app core.App, need core.Level) error {
	switch l := p.LevelOn(app); {
	case l < core.LevelView:
		return core.ErrNotFound
	case l < need:
		return core.ErrForbidden
	}
	return nil
}

// onHost guards everything that decides which program runs directly on the machine: managing the app is not enough.
func onHost(p *core.Principal, app core.App) error {
	if app.Driver == core.DriverProcess && !p.Can(core.CapHostRun) {
		return core.ErrForbidden
	}
	return nil
}

// app loads the app of the route and checks access. It answers the request itself when it returns false.
func (s *Service) app(c *gin.Context, need core.Level) (core.App, *core.Principal, bool) {
	p := httpx.User(c)
	app, err := s.st.App(c.Request.Context(), c.Param("id"))
	if err == nil {
		err = allow(p, app, need)
	}
	if err != nil {
		httpx.Fail(c, err)
		return core.App{}, nil, false
	}
	return app, p, true
}

// deployment does the same for the routes that name a deployment.
func (s *Service) deployment(c *gin.Context, need core.Level) (core.Deployment, core.App, bool) {
	d, err := s.st.Deployment(c.Request.Context(), c.Param("id"))
	var app core.App
	if err == nil {
		app, err = s.st.App(c.Request.Context(), d.AppID)
	}
	if err == nil {
		err = allow(httpx.User(c), app, need)
	}
	if err != nil {
		httpx.Fail(c, err)
		return core.Deployment{}, core.App{}, false
	}
	return d, app, true
}
