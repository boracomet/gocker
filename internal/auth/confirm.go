package auth

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

var (
	errConfirm = &core.Error{Status: 403, Code: "confirm_required", Message: core.T("Please type your password again to continue.", "Devam etmek için lütfen şifrenizi yeniden yazın.")}
	errToken   = &core.Error{Status: 403, Code: "token_not_allowed", Message: core.T("An API token cannot do this. Sign in to the panel and do it there.", "Bunu bir API anahtarıyla yapamazsınız. Panele giriş yapıp oradan yapın.")}
)

type confirmedKey struct{}

// Confirmed marks a request context as one whose person typed their password a moment ago.
// Authenticate sets it; tests of other modules may use it too.
func Confirmed(ctx context.Context) context.Context {
	return context.WithValue(ctx, confirmedKey{}, true)
}

// RequireConfirm lets a request through only when the person typed their password in this session
// within the last 10 minutes. API tokens never pass.
func RequireConfirm() gin.HandlerFunc {
	return func(c *gin.Context) {
		if u := httpx.User(c); u == nil || u.TokenID != "" {
			httpx.Fail(c, errToken)
			return
		}
		if ok, _ := c.Request.Context().Value(confirmedKey{}).(bool); !ok {
			httpx.Fail(c, errConfirm)
		}
	}
}

// sessionOnly refuses API tokens: they must not be able to change people, passwords, 2FA or tokens.
func sessionOnly(c *gin.Context) {
	if u := httpx.User(c); u == nil || u.TokenID != "" {
		httpx.Fail(c, errToken)
	}
}
