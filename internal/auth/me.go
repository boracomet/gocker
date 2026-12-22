package auth

import (
	"database/sql"
	"runtime"
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func (s *Service) getMe(c *gin.Context) {
	u := httpx.User(c)
	p, err := personByID(c.Request.Context(), s.store.DB, u.UserID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// The panel asks this when it opens, which is the moment to renew the cookies.
	if cookie, err := c.Request.Cookie(cookieName(c.Request, sessionCookie)); err == nil && u.SessionID != "" {
		setCookie(c, cookie.Value)
		s.rememberBrowser(c, p.email)
	}
	create := u.Can(core.CapAppsCreate)
	httpx.OK(c, gin.H{
		"user": s.view(p), "version": s.opt.Version, "os": runtime.GOOS, "arch": runtime.GOARCH,
		"canCreateFrom": gin.H{"git": create && usesSomeRepo(u), "image": create, "template": create, "process": create && u.Can(core.CapHostRun)},
	})
}

func usesSomeRepo(u *core.Principal) bool {
	return u.Can(core.CapAll) || slices.ContainsFunc(u.Grants, func(g core.Grant) bool {
		return g.Kind == core.GrantRepo && g.Level >= core.LevelUse
	})
}

func (s *Service) patchMe(c *gin.Context) {
	var in struct {
		Name   *string `json:"name"`
		Locale *string `json:"locale"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	var err error
	if in.Name != nil {
		if *in.Name, err = validName(*in.Name); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if in.Locale != nil {
		if *in.Locale, err = validLocale(*in.Locale); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	u, ctx := httpx.User(c), c.Request.Context()
	changed := map[string]any{}
	var p person
	err = s.store.Tx(ctx, func(tx *sql.Tx) (err error) {
		if _, err := s.caller(ctx, tx, u); err != nil {
			return err
		}
		// What was not sent stays as it is now, not as it was when the request began.
		if p, err = personByID(ctx, tx, u.UserID); err != nil {
			return err
		}
		if in.Name != nil && *in.Name != p.name {
			p.name, changed["name"], changed["oldName"] = *in.Name, *in.Name, p.name
		}
		if in.Locale != nil && *in.Locale != p.locale {
			p.locale, changed["locale"] = *in.Locale, *in.Locale
		}
		if len(changed) == 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE users SET name = ?, locale = ? WHERE id = ?`, p.name, p.locale, p.id)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if len(changed) > 0 {
		s.recordOwn(ctx, u, "user.update", changed)
	}
	httpx.OK(c, gin.H{"user": s.view(p)})
}
