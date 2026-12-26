package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// fakeChanges is a repository with change requests.
type fakeChanges struct {
	mu     sync.Mutex
	open   []core.ChangeRequest
	unseen map[int]bool // open, but not in the list
	away   error
	asked  int
}

func (f *fakeChanges) ChangeRequests(context.Context, string) (core.ChangeRequests, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	return core.ChangeRequests{Open: slices.Clone(f.open), Foreign: 1}, f.away
}

func (f *fakeChanges) ChangeOpen(_ context.Context, _ string, n int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.unseen[n], f.away
}

func (f *fakeChanges) set(numbers ...int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open = nil
	for _, n := range numbers {
		f.open = append(f.open, core.ChangeRequest{Number: n, Title: fmt.Sprintf("Change %d", n), URL: fmt.Sprintf("https://example.com/%d", n), Branch: fmt.Sprintf("work-%d", n), Into: "main"})
	}
}

// previews lists the previews of an app by the number of their request.
func (w *web) previews(of string) map[int]core.App {
	w.t.Helper()
	apps, err := w.st.Apps(bg)
	w.must(err)
	out := map[int]core.App{}
	for _, a := range apps {
		if a.Preview.Of == of {
			out[a.Preview.Number] = a
		}
	}
	return out
}

func numbers(m map[int]core.App) string {
	var out []int
	for n := range m {
		out = append(out, n)
	}
	slices.Sort(out)
	return fmt.Sprint(out)
}

func previewWeb(t *testing.T) (*web, *fakeChanges, core.App, core.App) {
	w, f := newWeb(t), &fakeChanges{}
	w.o.Changes = f
	db := w.addApp(func(a *core.App) { a.Name = "Shop DB" }, nil, nil)
	app := w.addGitApp("one")
	w.must(w.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "MODE", Value: "live"}, {Key: "KEY", Value: "s3cret", Secret: true},
		{Key: "DATABASE_URL", Value: "postgres://u:db-secret@" + db.Slug + ":5432/x", Secret: true}}))
	w.must(w.st.SetVolumes(bg, app.ID, []core.Volume{{Name: "data", Path: "/data"}}))
	w.must(w.st.SetGuard(bg, app.ID, core.Guard{PerMinute: 60}))
	w.must(w.st.SetConfigFiles(bg, app.ID, []core.ConfigFile{{Path: "/etc/a.conf", Content: "a"}, {Path: "/etc/b.conf", Content: "b-secret", Secret: true}}))
	return w, f, app, db
}

func TestPreviewsFollowTheRequests(t *testing.T) {
	w, f, app, db := previewWeb(t)
	path := "/apps/" + app.ID + "/previews"
	f.set(12)
	f.open = append(f.open, core.ChangeRequest{Number: 13, Title: "Into another branch", Branch: "x", Into: "next"})
	v := w.ok("owner", "GET", path, "")
	if item(v, "item", "on") != false || len(item(v, "item", "left").([]any)) != 2 || fmt.Sprint(item(v, "item", "leftFiles")) != "[/etc/b.conf]" {
		t.Errorf("%v", v)
	}
	w.lookAtChanges(bg)
	if got := w.previews(app.ID); len(got) != 0 || f.asked != 0 {
		t.Fatalf("nobody switched them on: %v", got)
	}

	v = w.ok("owner", "PUT", path, `{"on":true,"most":2,"values":[{"key":"MODE","value":"test"},{"key":"KEY","same":true}],"files":[]}`)
	if raw, _ := json.Marshal(v); strings.Contains(string(raw), "s3cret") || strings.Contains(string(raw), `"test"`) {
		t.Errorf("a value came back: %s", raw)
	}
	w.lookAtChanges(bg)
	got := w.previews(app.ID)
	if numbers(got) != "[12]" {
		t.Fatal(numbers(got))
	}
	p := got[12]
	if p.Name != app.Name+" #12" || p.Branch != "work-12" || !p.AutoDeploy || !p.NoIndex || p.SleepAfter != core.DefaultSleepAfter || p.CreatedBy != "user_owner" || p.Preview.Title != "Change 12" {
		t.Errorf("%+v", p)
	}
	d := w.live(p.ID)
	s := w.spec(d)
	if value(s.Env, "MODE") != "test" || value(s.Env, "KEY") != "s3cret" || value(s.Env, "DATABASE_URL") != "missing" {
		t.Errorf("%+v", s.Env)
	}
	if !s.Apart {
		t.Error("it can reach the other apps")
	}
	if len(s.Files) != 1 || s.Files[0].Path != "/etc/a.conf" {
		t.Errorf("%+v", s.Files)
	}
	if g, err := w.st.Guards(bg, p.ID); err != nil || g[p.ID].PerMinute != 60 {
		t.Errorf("more open than its app: %v %v", g, err)
	}
	v = w.ok("owner", "GET", path, "")
	if items := item(v, "item", "items").([]any); len(items) != 1 || item(v, "item", "foreign") != 1.0 || item(v, "item", "checkedAt") == 0.0 {
		t.Errorf("%v", v)
	}
	// What the app gets later, its previews get with their next version. A new secret stays out by itself.
	w.must(w.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "COLOR", Value: "red"}, {Key: "NEW", Value: "hidden", Secret: true}, {Key: "DB", Value: db.Slug + ":5432"}}))
	env, err := w.st.StartEnv(bg, p)
	if err != nil || value(env, "COLOR") != "red" || value(env, "NEW") != "missing" || value(env, "DB") != "missing" || value(env, "MODE") != "test" {
		t.Errorf("%+v %v", env, err)
	}

	// Somebody decides that previews may use another app. A file in the code of the request cannot decide that.
	if apart, err := w.st.Apart(bg, p); err != nil || !apart {
		t.Error(apart, err)
	}
	w.must(w.st.SetPreviewRules(bg, app.ID, &core.PreviewRules{Most: 2, By: "user_owner", Values: []core.PreviewValue{{Key: "DB", Value: "redis://" + db.Slug}}}))
	if apart, err := w.st.Apart(bg, p); err != nil || apart {
		t.Error(apart, err)
	}
	if apart, err := w.st.Apart(bg, app); err != nil || apart {
		t.Error("the app itself is kept apart", err)
	}

	// The newest requests wait when every place is taken; a closed one makes room.
	f.set(12, 14, 15)
	w.lookAtChanges(bg)
	if got := numbers(w.previews(app.ID)); got != "[12 15]" {
		t.Error(got)
	}
	if v := w.ok("owner", "GET", path, ""); item(v, "item", "waiting") != 1.0 {
		t.Errorf("%v", v)
	}
	f.set(14, 15)
	w.lookAtChanges(bg)
	if got := numbers(w.previews(app.ID)); got != "[14 15]" {
		t.Error(got)
	}
	if h := w.drv.history(); !strings.Contains(h, "data") {
		t.Errorf("its data stayed: %s", h)
	}
	if st, _ := w.state(app.ID); st == stateDeleted {
		t.Error("the app itself is gone")
	}
	if _, err := w.st.App(bg, app.ID); err != nil {
		t.Error(err)
	}

	// Not even the owner lets the code of a request use the machine.
	some := w.previews(app.ID)[14]
	if _, err := w.st.DB.Exec(`UPDATE apps SET driver='compose' WHERE id=?`, some.ID); err != nil {
		t.Fatal(err)
	}
	w.refuse("owner", "PATCH", "/apps/"+some.ID, `{"compose":{"trusted":true}}`, errPreviewMachine.Code)
	if a, err := w.st.App(bg, some.ID); err != nil || a.OnMachine() {
		t.Error("it may use the machine", err)
	}
	if _, err := w.st.DB.Exec(`UPDATE apps SET driver='docker' WHERE id=?`, some.ID); err != nil {
		t.Fatal(err)
	}

	w.ok("owner", "PUT", path, `{"on":false}`)
	w.lookAtChanges(bg)
	if got := numbers(w.previews(app.ID)); got != "[]" {
		t.Error(got)
	}
	if v := w.ok("owner", "PUT", path, `{"on":true,"most":2}`); item(v, "item", "checkedAt") != 0.0 {
		t.Errorf("an old look is shown as a new one: %v", v)
	}
}

// An answer that did not come, or a list that was too long, closes nothing.
func TestPreviewsStayWhenNobodyKnows(t *testing.T) {
	w, f, app, _ := previewWeb(t)
	f.set(12, 13)
	w.ok("owner", "PUT", "/apps/"+app.ID+"/previews", `{"on":true,"most":3,"values":[],"files":["/etc/b.conf","/etc/none"]}`)
	w.lookAtChanges(bg)
	w.live(w.previews(app.ID)[12].ID)
	if files, err := w.st.StartFiles(bg, w.previews(app.ID)[12]); err != nil || len(files) != 2 {
		t.Errorf("%v %v", files, err)
	}
	f.set()
	f.away = core.Unavailable("github_unreachable", core.T("away", "yok"))
	w.lookAtChanges(bg)
	if got := numbers(w.previews(app.ID)); got != "[12 13]" {
		t.Error(got)
	}
	if v := w.ok("owner", "GET", "/apps/"+app.ID+"/previews", ""); item(v, "item", "problem", "en") != "away" || item(v, "item", "loose") != false {
		t.Errorf("%v", v)
	}
	w.drv.with(func() { w.drv.loose = true }) // Docker Desktop: people have to know
	if v := w.ok("owner", "GET", "/apps/"+app.ID+"/previews", ""); item(v, "item", "loose") != true {
		t.Errorf("%v", v)
	}
	f.away, f.unseen = nil, map[int]bool{13: true}
	w.lookAtChanges(bg)
	if got := numbers(w.previews(app.ID)); got != "[13]" {
		t.Error(got)
	}
	// Somebody deletes one by hand: it does not come back, until its request was closed and is opened again.
	f.set(13)
	w.ok("owner", "DELETE", "/apps/"+w.previews(app.ID)[13].ID+"?data=1", "")
	w.lookAtChanges(bg)
	if got := numbers(w.previews(app.ID)); got != "[]" {
		t.Error(got)
	}
	f.set()
	w.lookAtChanges(bg)
	f.set(13)
	w.lookAtChanges(bg)
	if got := numbers(w.previews(app.ID)); got != "[13]" {
		t.Error(got)
	}
	// With the app its previews go too.
	w.ok("owner", "DELETE", "/apps/"+app.ID, "")
	w.lookAtChanges(bg)
	if got := numbers(w.previews(app.ID)); got != "[]" {
		t.Error(got)
	}
}

func TestWhoMayHavePreviews(t *testing.T) {
	w, f, app, db := previewWeb(t)
	path := "/apps/" + app.ID + "/previews"
	w.refuse("dev", "GET", path, "", "forbidden")
	w.refuse("dev", "PUT", path, `{"on":true,"most":2}`, "forbidden")
	w.refuse("owner", "PUT", path, `{"on":true,"most":0}`, "bad_number")
	w.refuse("owner", "PUT", path, `{"on":true,"most":2,"values":[{"key":"KEY"}]}`, "missing_value")
	w.refuse("owner", "PUT", path, `{"on":true,"most":2,"values":[{"key":"A B","value":"x"}]}`, "bad_variable_name")
	w.refuse("owner", "PUT", "/apps/"+db.ID+"/previews", `{"on":true,"most":2}`, "no_previews")
	proc := w.addApp(func(a *core.App) {
		a.Source, a.Image, a.RepoID, a.Branch, a.Driver = core.SourceGit, "", app.RepoID, "main", core.DriverProcess
	}, nil, nil)
	w.refuse("owner", "PUT", "/apps/"+proc.ID+"/previews", `{"on":true,"most":2}`, "no_previews")
	f.away = core.Conflict("no_change_requests", core.T("x", "x"))
	w.refuse("owner", "PUT", path, `{"on":true,"most":2}`, "no_change_requests")
	f.away = nil
	f.set(12)
	w.ok("owner", "PUT", path, `{"on":true,"most":2,"values":[{"key":"KEY","value":"kept"}]}`)
	w.ok("owner", "PUT", path, `{"on":true,"most":3,"values":[{"key":"KEY"}]}`)
	if r, err := w.st.PreviewRules(bg, app.ID); err != nil || r[app.ID].Values[0].Value != "kept" || r[app.ID].Most != 3 {
		t.Errorf("%+v %v", r, err)
	}
	w.lookAtChanges(bg)
	p := w.previews(app.ID)[12]
	w.refuse("owner", "PUT", "/apps/"+p.ID+"/previews", `{"on":true,"most":2}`, "is_preview")
	w.refuse("owner", "POST", "/apps/"+p.ID+"/copy", `{"name":"X"}`, "is_preview")
	w.people["one"] = &core.Principal{UserID: "user_one", Grants: grants(core.GrantApp, app.ID, core.LevelUse)}
	w.ok("one", "GET", "/apps/"+p.ID, "")
}
