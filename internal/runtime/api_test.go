package runtime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

type signIn struct{ who *core.Principal }

func (s signIn) Authenticate(*http.Request, string) (*core.Principal, error) {
	if s.who == nil {
		return nil, core.ErrUnauthorized
	}
	return s.who, nil
}

func TestDriversAPI(t *testing.T) {
	f := newFakeEngine(t)
	f.srv.Close()
	module := NewAPI(core.NewDrivers(map[string]core.Driver{"process": newTestProcess(t, t.TempDir()), "docker": f.driver("")}))
	ask := func(who *core.Principal) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		httpx.New(httpx.Options{Auth: signIn{who}, Modules: []httpx.Module{module}}).ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/drivers", nil))
		return w
	}
	if w := ask(nil); w.Code != 401 {
		t.Errorf("without signing in: %d", w.Code)
	}
	w := ask(&core.Principal{UserID: "u", RoleID: core.RoleViewer})
	var out struct{ Items []core.DriverStatus }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || len(out.Items) != 2 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if d := out.Items[0]; d.Name != "docker" || d.Available || d.Problem.EN == "" || d.Fix.TR == "" {
		t.Errorf("%+v", d)
	}
	if p := out.Items[1]; p.Name != "process" || !p.Available || p.Engine != "This machine" {
		t.Errorf("%+v", p)
	}
}
