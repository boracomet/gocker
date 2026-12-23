package files

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type box struct {
	core.Driver
	list  []core.Instance
	asked string
}

func (b *box) List(context.Context) ([]core.Instance, error) { return b.list, nil }

func (b *box) Files(_ context.Context, id, dir string) ([]core.File, bool, error) {
	b.asked = id + ":" + dir
	return []core.File{{Name: "a", Kind: core.FileFile, Size: 1}}, true, nil
}

func (b *box) ReadFile(_ context.Context, id, name string) (core.File, io.ReadCloser, error) {
	b.asked = id + ":" + name
	switch name {
	case "/broken":
		return core.File{Name: "broken", Kind: core.FileFolder}, io.NopCloser(io.MultiReader(strings.NewReader("begin"), failing{})), nil
	case "/":
		return core.File{Name: "/", Kind: core.FileFolder}, io.NopCloser(strings.NewReader("tar")), nil
	}
	return core.File{Name: "ş \"x\".html", Kind: core.FileFile, Size: 5}, io.NopCloser(strings.NewReader("<b>hi")), nil
}

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, errors.New("the engine is gone") }

func TestFiles(t *testing.T) {
	keys, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for _, a := range []core.App{{ID: "a", Driver: core.DriverDocker}, {ID: "p", Driver: core.DriverProcess}, {ID: "c", Driver: core.DriverCompose}, {ID: "f", Driver: core.DriverDocker, ServerID: "srv_far"}} {
		a.Slug, a.Name, a.Source = a.ID+"-app", a.ID, core.SourceImage
		if err := st.CreateApp(t.Context(), a, nil, []core.Volume{{Name: "data", Path: "/data/"}}); err != nil {
			t.Fatal(err)
		}
	}
	b := &box{list: []core.Instance{{ID: "other", AppID: "x", Running: true}, {ID: "off", AppID: "a"}, {ID: "on", AppID: "a", Running: true}}}
	far := &box{list: []core.Instance{{ID: "there", AppID: "f", Running: true}}}
	confirmed := 0
	s := New(Options{Store: st, Audit: st, Confirm: func(*gin.Context) { confirmed++ }, Drivers: core.NewDrivers(map[string]core.Driver{core.DriverDocker: b, core.DriverProcess: struct{ core.Driver }{}, core.DriverCompose: struct{ core.Driver }{}})})
	s.o.Drivers.Set(core.Place(core.DriverDocker, "srv_far"), far)
	who := &core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	s.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, who) }))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	ask := func(p string) (*http.Response, string, error) {
		t.Helper()
		res, err := http.Get(srv.URL + p)
		if err != nil {
			return nil, "", err
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		return res, string(raw), err
	}
	if res, body, _ := ask("/apps/a/files?path=" + url.QueryEscape("/data/../etc//x/")); res.StatusCode != 200 || b.asked != "on:/etc/x" || !strings.Contains(body, `"more":true`) || !strings.Contains(body, `"kept":["/data"]`) {
		t.Errorf("%d %s %s", res.StatusCode, b.asked, body)
	}
	res, body, _ := ask("/apps/a/files/content?path=/x")
	if body != "<b>hi" || res.ContentLength != 5 || res.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment; filename") {
		t.Errorf("%q %v", body, res.Header)
	}
	if res, _, _ := ask("/apps/a/files/content?path=/"); res.Header.Get("Content-Disposition") != "attachment; filename=a-app.tar" {
		t.Errorf("%v", res.Header)
	}
	if _, body, err := ask("/apps/a/files/content?path=/broken"); err == nil {
		t.Errorf("a part passes for the whole: %q", body)
	}
	if confirmed < 4 { // Go asks again when an answer broke off
		t.Errorf("confirmed %d times", confirmed)
	}
	for p, want := range map[string]int{"/apps/a/files?path=etc": 400, "/apps/a/files?path=%2Fa%00": 400, "/apps/p/files": 409, "/apps/none/files": 404, "/apps/c/files": 409} {
		if res, _, _ := ask(p); res.StatusCode != want {
			t.Errorf("%s: %d, want %d", p, res.StatusCode, want)
		}
	}
	if _, body, _ := ask("/apps/c/files"); !strings.Contains(body, "several_containers") {
		t.Errorf("a project: %s", body)
	}
	if res, body, _ := ask("/apps/f/files?path=/far"); res.StatusCode != 200 || far.asked != "there:/far" {
		t.Errorf("on another server: %d %s %s", res.StatusCode, far.asked, body)
	}
	b.list = b.list[:2]
	if res, _, _ := ask("/apps/a/files"); res.StatusCode != 409 {
		t.Errorf("not running: %d", res.StatusCode)
	}
	who = &core.Principal{UserID: "v"}
	if res, _, _ := ask("/apps/a/files"); res.StatusCode != 404 {
		t.Errorf("a stranger: %d", res.StatusCode)
	}
}
