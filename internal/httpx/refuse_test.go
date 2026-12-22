package httpx

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

// Whoever types a name the panel does not know gets a page in words, programs keep getting JSON.
func TestRefuseSpeaksToPeople(t *testing.T) {
	for _, c := range []struct {
		path, accept string
		page         bool
	}{{"/", "text/html,*/*", true}, {"/", "*/*", false}, {"/api/v1/me", "text/html", false}} {
		w := httptest.NewRecorder()
		g, _ := gin.CreateTestContext(w)
		g.Request = httptest.NewRequest("GET", c.path, nil)
		g.Request.Header.Set("Accept", c.accept)
		refuse(g, &core.Error{Status: 421, Code: "x", Message: core.T("Hello <you>", "Merhaba")})
		g.Writer.WriteHeaderNow()
		body := w.Body.String()
		if w.Code != 421 || !g.IsAborted() || strings.HasPrefix(body, "<!doctype") != c.page || strings.Contains(body, "<you>") {
			t.Errorf("%s %s: %d %s", c.path, c.accept, w.Code, body)
		}
	}
}
