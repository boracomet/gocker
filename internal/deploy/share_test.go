package deploy

import (
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/share"
)

// fakeSharer opens every address at once.
type fakeSharer struct {
	mu   sync.Mutex
	open map[string]bool
	fail error
}

func (f *fakeSharer) Open(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail == nil {
		f.open[id] = true
	}
	return f.fail
}

func (f *fakeSharer) Close(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	had := f.open[id]
	delete(f.open, id)
	return had
}

func (f *fakeSharer) State(id string) *share.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.open[id] {
		return nil
	}
	return &share.State{Status: share.Open, URL: "https://quiet-whale.trycloudflare.com"}
}

func TestShare(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	a := "/apps/" + app.ID
	f := &fakeSharer{open: map[string]bool{}}
	if status, code, _ := w.call("owner", "POST", a+"/share", ""); status != 409 || code != "not_deployed" {
		t.Errorf("an app that was never live: %d %s", status, code)
	}
	w.live(app.ID)
	if status, code, _ := w.call("owner", "POST", a+"/share", ""); status != 503 || code != "no_shares" {
		t.Errorf("without the module: %d %s", status, code)
	}
	w.o.Share = f
	for who, want := range map[string]int{"nobody": 404, "viewer": 403, "dev": 403} {
		for _, method := range []string{"POST", "DELETE"} {
			if got, _, _ := w.call(who, method, a+"/share", ""); got != want {
				t.Errorf("%s as %s: %d, want %d", method, who, got, want)
			}
		}
	}
	if len(f.open) != 0 {
		t.Fatal("opened by somebody who may not")
	}
	shown := func(who string) string {
		s, _ := w.ok(who, "GET", a, "")["item"].(map[string]any)["share"].(map[string]any)
		url, _ := s["url"].(string)
		return url
	}
	if got := shown("owner"); got != "" {
		t.Errorf("shown before anybody asked: %q", got)
	}
	open := func() { t.Helper(); w.ok("owner", "POST", a+"/share", "") }
	open()
	if got := shown("viewer"); got != "https://quiet-whale.trycloudflare.com" {
		t.Errorf("who may see the app sees %q", got)
	}
	w.ok("owner", "DELETE", a+"/share", "")
	if got := shown("owner"); got != "" {
		t.Errorf("after closing: %q", got)
	}
	open()
	w.ok("owner", "PATCH", a, `{"web":false}`)
	if len(f.open) != 0 {
		t.Error("an app without a web page keeps its address")
	}
	if status, code, _ := w.call("owner", "POST", a+"/share", ""); status != 409 || code != "not_web" {
		t.Errorf("an app without a web page: %d %s", status, code)
	}
	w.ok("owner", "PATCH", a, `{"web":true}`)
	open()
	w.ok("owner", "DELETE", a, "")
	if len(f.open) != 0 {
		t.Error("a deleted app keeps its address")
	}
	f.fail = core.Conflict("too_many_shares", core.T("Too many.", "Çok fazla."))
	b := w.addApp(func(a *core.App) { a.Slug = "second" }, nil, nil)
	w.live(b.ID)
	if status, code, _ := w.call("owner", "POST", "/apps/"+b.ID+"/share", ""); status != 409 || code != "too_many_shares" {
		t.Errorf("refused: %d %s", status, code)
	}
}
