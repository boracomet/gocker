package registry

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/runtime"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

func TestRegistries(t *testing.T) {
	box, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	refused := core.Bad("password", "login_refused", core.T("no", "hayır"))
	s := New(Options{Store: st, Audit: st, Confirm: func(*gin.Context) {}, Try: func(_ context.Context, l runtime.Login) error {
		if l.Password == "wrong" {
			return refused
		}
		return nil
	}})
	who := &core.Principal{UserID: "u", Caps: []core.Cap{core.CapSettings}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	s.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, who) }))
	do := func(method, url, body string) (int, string) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	for body, want := range map[string]int{
		`{"host":"ghcr.io","username":"me","password":"wrong"}`: 400,
		`{"host":"intranet","username":"me","password":"x"}`:    400, // an image of it could not be told from one of the Hub
		`{"host":"","username":"me","password":"x"}`:            400,
		`{"host":"ghcr.io","username":"","password":"x"}`:       400,
		`{"host":"ghcr.io","username":"me","password":""}`:      400,
	} {
		if code, out := do("PUT", "/registries", body); code != want {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	for _, body := range []string{
		`{"host":"https://GHCR.io/me/","username":"me","password":"first"}`, `{"host":"ghcr.io","username":"me","password":"second"}`,
		`{"host":"hub.docker.com","username":"me","password":"hub"}`, `{"host":"10.0.0.5:5000","username":"me","password":"x"}`,
	} {
		if code, out := do("PUT", "/registries", body); code != 200 {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	code, out := do("GET", "/registries", "")
	if code != 200 || strings.Contains(out, "second") || strings.Contains(out, "secret") || strings.Count(out, `"host"`) != 3 {
		t.Errorf("%d %s", code, out)
	}
	got := map[string]string{}
	for _, l := range s.Logins(t.Context()) {
		got[l.Host] = l.Password
	}
	if len(got) != 3 || got["ghcr.io"] != "second" || got["docker.io"] != "hub" || got["10.0.0.5:5000"] != "x" {
		t.Errorf("%v", got)
	}
	all, _ := s.all(t.Context())
	if code, _ := do("DELETE", "/registries/"+all[0].ID, ""); code != 200 {
		t.Error(code)
	}
	if code, _ := do("DELETE", "/registries/"+all[0].ID, ""); code != 404 {
		t.Error(code)
	}
	who.Caps = []core.Cap{core.CapMonitoring}
	if code, _ := do("GET", "/registries", ""); code != 403 {
		t.Error(code)
	}
}
