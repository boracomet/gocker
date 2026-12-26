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

// shelf is a box that files can be put into.
type shelf struct {
	box
	did []string
}

func (s *shelf) PutFile(_ context.Context, id, dir, name string, size int64, replace bool, from io.Reader) (bool, error) {
	b, err := io.ReadAll(from)
	if err != nil {
		return false, err
	}
	if int64(len(b)) != size {
		return false, errors.New("wrong size")
	}
	how := "new"
	if replace {
		how = "replace"
	}
	s.did = append(s.did, strings.Join([]string{id, dir, name, string(b), how}, "|"))
	return true, nil
}

func (s *shelf) MakeFolder(_ context.Context, id, dir, name string) (bool, error) {
	s.did = append(s.did, "folder|"+dir+"|"+name)
	return false, nil
}

func (s *shelf) DeleteFile(_ context.Context, id, p string) error {
	s.did = append(s.did, "delete|"+p)
	return nil
}

func TestChangeFiles(t *testing.T) {
	keys, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for _, a := range []core.App{{ID: "a", Copies: 1}, {ID: "many", Copies: 2}, {ID: "load", Copies: 1}} {
		a.Slug, a.Name, a.Source, a.Driver = a.ID+"-app", a.ID, core.SourceImage, core.DriverDocker
		if err := st.CreateApp(t.Context(), a, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB.Exec(`UPDATE apps SET copies_max=3 WHERE id='load'`); err != nil {
		t.Fatal(err)
	}
	d := &shelf{box: box{list: []core.Instance{{ID: "on", AppID: "a", Running: true}, {ID: "m", AppID: "many", Running: true}, {ID: "l", AppID: "load", Running: true}}}}
	confirmed := true
	s := New(Options{Store: st, Audit: st, Drivers: core.NewDrivers(map[string]core.Driver{core.DriverDocker: d}), Confirm: func(c *gin.Context) {
		if !confirmed {
			httpx.Fail(c, core.ErrForbidden)
		}
	}})
	level := core.LevelManage
	gin.SetMode(gin.TestMode)
	r := gin.New()
	s.Routes(nil, r.Group("", func(c *gin.Context) {
		httpx.SetUser(c, &core.Principal{UserID: "m", Grants: []core.Grant{{Kind: core.GrantApp, TargetID: "*", Level: level}}})
	}))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	do := func(method, p string, body io.Reader) int {
		t.Helper()
		q, _ := http.NewRequest(method, srv.URL+p, body)
		res, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	up := func(app, name, how string) string {
		return "/apps/" + app + "/files/content?" + url.Values{"path": {"/data/../data"}, "name": {name}, "conflict": {how}}.Encode()
	}
	if got := do("POST", up("a", "ş '1'.txt", ""), strings.NewReader("hi")); got != 200 || d.did[0] != "on|/data|ş '1'.txt|hi|new" {
		t.Errorf("%d %v", got, d.did)
	}
	if got := do("POST", up("a", "x", "replace"), strings.NewReader("")); got != 200 || d.did[1] != "on|/data|x||replace" {
		t.Errorf("%d %v", got, d.did)
	}
	if got := do("POST", "/apps/a/files/folders?path=/data", strings.NewReader(`{"name":"new"}`)); got != 200 || d.did[2] != "folder|/data|new" {
		t.Errorf("%d %v", got, d.did)
	}
	if got := do("DELETE", "/apps/a/files?path=/data/x", nil); got != 200 || d.did[3] != "delete|/data/x" {
		t.Errorf("%d %v", got, d.did)
	}
	d.did = nil
	for _, name := range []string{"", "..", ".", "a/b", "a\nb", strings.Repeat("x", 256)} {
		if got := do("POST", up("a", name, ""), strings.NewReader("hi")); got != 400 {
			t.Errorf("%q: %d", name, got)
		}
	}
	if got := do("POST", up("a", "x", "skip"), strings.NewReader("hi")); got != 400 {
		t.Errorf("a choice that is none: %d", got)
	}
	if got := do("POST", up("a", "x", ""), io.MultiReader(strings.NewReader("hi"))); got != http.StatusLengthRequired {
		t.Errorf("without a length: %d", got)
	}
	if got := do("DELETE", "/apps/a/files", nil); got != 400 {
		t.Errorf("deleting without a path: %d", got)
	}
	for _, app := range []string{"many", "load"} {
		if got := do("POST", up(app, "x", ""), strings.NewReader("hi")); got != 409 {
			t.Errorf("%s: %d", app, got)
		}
	}
	level = core.LevelUse
	for _, m := range []string{"POST", "DELETE"} {
		p := map[string]string{"POST": up("a", "x", ""), "DELETE": "/apps/a/files?path=/x"}[m]
		if got := do(m, p, strings.NewReader("hi")); got != 403 {
			t.Errorf("%s by somebody who only uses the app: %d", m, got)
		}
	}
	level, confirmed = core.LevelManage, false
	if got := do("DELETE", "/apps/a/files?path=/x", nil); got != 403 {
		t.Errorf("not confirmed: %d", got)
	}
	if len(d.did) > 0 {
		t.Errorf("done all the same: %v", d.did)
	}
}

func TestLastLook(t *testing.T) {
	may := true
	read := func() (string, error) {
		b, err := io.ReadAll(&lastLook{strings.NewReader("whole file"), 10, func() bool { return may }})
		return string(b), err
	}
	if s, err := read(); s != "whole file" || err != nil {
		t.Errorf("%q %v", s, err)
	}
	may = false // the right was taken away while the file travelled
	if s, err := read(); s == "whole file" || !errors.Is(err, core.ErrForbidden) {
		t.Errorf("%q %v", s, err)
	}
}
