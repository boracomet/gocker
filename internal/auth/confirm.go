package auth

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

var (
	errConfirm = &core.Error{Status: 403, Code: "confirm_required", Message: core.T("Please type your password again to continue.", "Devam etmek için lütfen şifrenizi yeniden yazın.")}
	errRights  = &core.Error{Status: 403, Code: "token_not_allowed", Message: core.T("This needs a key with full control. You can also do it in the panel yourself.", "Bunun için tam yetkili bir anahtar gerekir. Panelde kendiniz de yapabilirsiniz.")}
	errToken   = &core.Error{Status: 403, Code: "token_not_allowed", Message: core.T("An API token cannot do this. Sign in to the panel and do it there.", "Bunu bir API anahtarıyla yapamazsınız. Panele giriş yapıp oradan yapın.")}
)

type confirmedKey struct{}

// Confirmed marks a request context as one whose person typed their password a moment ago.
// Authenticate sets it; tests of other modules may use it too.
func Confirmed(ctx context.Context) context.Context {
	return context.WithValue(ctx, confirmedKey{}, true)
}

// RequireConfirm lets a request through only when the person typed their password in this session
// within the last 10 minutes. Of the API tokens only those with full rights pass: somebody typed the password to make them.
func RequireConfirm() gin.HandlerFunc { return requireConfirm(true) }

// RequirePerson is RequireConfirm without the keys. It stands before what holds every account and secret, a copy of the
// whole panel, and before the terminal.
func RequirePerson() gin.HandlerFunc { return requireConfirm(false) }

func requireConfirm(keys bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		u := httpx.User(c)
		if u != nil && u.TokenID != "" && !keys {
			httpx.Fail(c, errToken)
			return
		}
		if u != nil && u.TokenID != "" && u.Full && !u.ReadOnly {
			return
		}
		if u == nil || u.TokenID != "" {
			httpx.Fail(c, errRights)
			return
		}
		if ok, _ := c.Request.Context().Value(confirmedKey{}).(bool); !ok {
			httpx.Fail(c, errConfirm)
		}
	}
}

// sessionOnly refuses API tokens, also those with full rights: they must not be able to change people, passwords, 2FA or
// tokens. Whoever finds one could otherwise stay in the panel after it was deleted.
func sessionOnly(c *gin.Context) {
	if u := httpx.User(c); u == nil || u.TokenID != "" {
		httpx.Fail(c, errToken)
	}
}
