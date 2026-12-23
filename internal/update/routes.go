package update

import (
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Routes implements httpx.Module. Replacing the program is the same as a shell on the machine, so it needs every right
// and the password; Confirm never lets an API token through.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/update", httpx.Need(core.CapSettings))
	g.GET("", s.view)
	g.PUT("", s.put)
	g.POST("/look", s.postLook)
	g.POST("", httpx.Need(core.CapAll), s.o.Confirm, s.post)
}

func (s *Service) view(c *gin.Context) {
	set, err := s.settings(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.mu.Lock()
	r := s.latest
	s.mu.Unlock()
	out := gin.H{"version": s.o.Version, "daily": set.Daily, "latest": nil, "newer": false, "problem": nil, "last": s.last()}
	if r.Version != "" {
		out["latest"], out["newer"] = r, newer(r.Version, s.o.Version)
	}
	if !versionRule.MatchString(s.o.Version) {
		out["problem"] = errOwnBuild.Message
	} else if err := s.o.Ready(c.Request.Context()); err != nil {
		why := ErrByHand
		_ = errors.As(err, &why)
		out["problem"] = why.Message
	}
	httpx.OK(c, out)
}

func (s *Service) postLook(c *gin.Context) {
	if _, err := s.look(c.Request.Context()); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.view(c)
}

func (s *Service) put(c *gin.Context) {
	var in struct {
		Daily bool `json:"daily"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	s.mu.Lock()
	set, err := s.settings(ctx)
	if err == nil {
		set.Daily = in.Daily
		err = s.o.Store.SetSetting(ctx, settingsKey, set)
	}
	s.mu.Unlock()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "settings.update", "settings", "update", map[string]any{"daily": in.Daily})
	select {
	case s.wake <- struct{}{}:
	default:
	}
	s.view(c)
}

func (s *Service) post(c *gin.Context) {
	var in struct {
		Version string `json:"version"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	u := httpx.User(c)
	if err := s.start(c.Request.Context(), u, in.Version, u.Locale); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nil)
}
