package deploy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/appfile"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Previews: every open change request (pull request) of an app gets a copy of the app with the code of that request and
// an address of its own. It follows the branch like any other app, and it goes with its data when the request is closed.
// The code in it has not been looked at yet, so it gets no secret by itself, and requests from other people's copies of
// the repository get no preview at all.

const (
	previewEvery = time.Minute
	previewPause = 5 * time.Second // between two looks, however many pushes arrive
	maxPreviews  = 20
	somePreviews = 3 // when nobody said how many
)

var (
	errPreviewSource = core.Conflict("no_previews", core.T(
		"Only an app whose code comes from a Git repository can have previews.",
		"Yalnızca kodu bir Git deposundan gelen uygulamaların önizlemesi olabilir."))
	errPreviewMachine = core.Conflict("no_previews", core.T(
		"This app may use the machine itself. The code of a request has not been looked at yet, so it does not run there.",
		"Bu uygulama makinenin kendisini kullanabiliyor. Bir isteğin kodu henüz incelenmemiştir, bu yüzden orada çalıştırılmaz."))
	errIsPreview = core.Conflict("is_preview", core.T(
		"This is a preview of another app. Do this with that app instead.",
		"Bu, başka bir uygulamanın önizlemesi. Bunu o uygulamada yapın."))
)

// mayPreview tells why an app cannot have previews.
func mayPreview(a core.App) error {
	switch {
	case a.Preview.Of != "":
		return errIsPreview
	case a.Source != core.SourceGit:
		return errPreviewSource
	case a.OnMachine() || a.Compose.Project != "":
		return errPreviewMachine
	}
	return nil
}

// look is what the last look at the requests of an app found.
type look struct {
	at               int64
	waiting, foreign int // requests without a place, and those from elsewhere
	problem          core.Text
}

// LookAtChanges looks at the change requests soon, because something moved in a repository.
func (s *Service) LookAtChanges() {
	select {
	case s.lookSoon <- struct{}{}:
	default:
	}
}

func (s *Service) watchChanges() {
	t := time.NewTicker(previewEvery)
	defer t.Stop()
	for {
		s.lookAtChanges(s.base)
		select {
		case <-s.base.Done():
			return
		case <-t.C:
			continue
		case <-s.lookSoon:
		}
		select {
		case <-s.base.Done():
			return
		case <-time.After(previewPause):
		}
	}
}

// lookAtChanges makes the previews fit the open requests. Only one of these runs at a time.
func (s *Service) lookAtChanges(ctx context.Context) {
	// The apps first: a preview that somebody deletes in between is still in this list, or else already among the skipped.
	apps, err := s.st.Apps(ctx)
	rules, rerr := s.st.PreviewRules(ctx, "")
	if err = errors.Join(err, rerr); err != nil {
		if ctx.Err() == nil {
			slog.Error("change requests not looked at", "err", err)
		}
		return
	}
	copies := map[string][]core.App{}
	for _, a := range apps {
		if a.Preview.Of != "" {
			copies[a.Preview.Of] = append(copies[a.Preview.Of], a)
		}
	}
	type answer struct {
		list core.ChangeRequests
		err  error
	}
	asked := map[string]answer{} // several apps often come from one repository
	for _, app := range apps {
		r, on := rules[app.ID]
		if !on {
			continue
		}
		have := copies[app.ID]
		delete(copies, app.ID)
		a, known := asked[app.RepoID]
		if !known {
			a.list, a.err = s.o.Changes.ChangeRequests(ctx, app.RepoID)
			asked[app.RepoID] = a
		}
		if ctx.Err() != nil {
			return
		}
		l := s.fitPreviews(ctx, app, r, have, a.list, a.err)
		s.mu.Lock()
		s.looks[app.ID] = l
		s.mu.Unlock()
	}
	for _, rest := range copies { // switched off, or the app is gone
		for _, a := range rest {
			_ = s.closePreview(ctx, a)
		}
	}
}

func (s *Service) fitPreviews(ctx context.Context, app core.App, r core.PreviewRules, have []core.App, list core.ChangeRequests, err error) look {
	l := look{at: core.Now(), foreign: list.Foreign}
	into := app.Branch
	if err == nil {
		err = mayPreview(app)
	}
	if err == nil && into == "" {
		err = s.st.DB.QueryRowContext(ctx, `SELECT default_branch FROM repos WHERE id=?`, app.RepoID).Scan(&into)
	}
	if err != nil { // nothing is closed because of an answer that did not come
		l.problem = messageOf(err)
		return l
	}
	open, elsewhere := map[int]core.ChangeRequest{}, map[int]bool{}
	for _, c := range list.Open {
		if c.Into == into {
			open[c.Number] = c
		} else {
			elsewhere[c.Number] = true
		}
	}
	s.forgetSkipped(ctx, app.ID, r, open)
	kept := 0
	slices.SortFunc(have, func(a, b core.App) int { return b.Preview.Number - a.Preview.Number })
	for _, a := range have {
		n := a.Preview.Number
		c, there := open[n]
		delete(open, n)
		if !there && !elsewhere[n] { // the list may have been too long to hold it
			still, err := s.o.Changes.ChangeOpen(ctx, app.RepoID, n)
			if err != nil {
				l.problem = messageOf(err)
			}
			there = still || err != nil
		} else if there {
			s.refreshPreview(ctx, app, a, c)
			s.firstVersion(ctx, a)
		}
		if there && kept >= r.Most { // fewer are wanted now
			l.waiting++
			there = false
		}
		if !there {
			there = s.closePreview(ctx, a) != nil // then it still takes its place
		}
		if there {
			kept++
		}
	}
	for _, n := range slices.Backward(slices.Sorted(maps.Keys(open))) {
		switch {
		case slices.Contains(r.Skip, n):
		case kept >= r.Most:
			l.waiting++
		default:
			if err := s.openPreview(ctx, app, r.By, open[n]); err != nil {
				slog.Warn("no preview for a change request", "app", app.ID, "request", n, "err", err)
				l.problem = messageOf(err)
			}
			kept++
		}
	}
	return l
}

// openPreview makes the copy for one request and starts it.
func (s *Service) openPreview(ctx context.Context, from core.App, by string, c core.ChangeRequest) error {
	d, err := s.likeness(ctx, from)
	if err != nil {
		return err
	}
	suffix := fmt.Sprintf(" #%d", c.Number)
	a, name := &d.app, []rune(from.Name)
	a.Name = string(name[:min(len(name), maxName-len(suffix))]) + suffix
	a.Branch, a.TagPattern, a.AutoDeploy, a.Desired, a.CreatedBy = c.Branch, "", true, core.StateRunning, by
	if a.SleepAfter == 0 && s.restless(*a) == nil { // few are looked at for long, and a visit is all it takes
		a.SleepAfter = core.DefaultSleepAfter
	}
	a.Preview = core.Preview{Of: from.ID, Number: c.Number, Title: c.Title, URL: c.URL}
	if err := checkApp(a); err != nil {
		return err
	}
	made, err := s.insert(ctx, d)
	if err != nil {
		return err
	}
	undo := func(err error) error { return errors.Join(err, s.Delete(context.WithoutCancel(ctx), made, true)) }
	if err := s.copyGuard(ctx, from, made); err != nil {
		return undo(err)
	}
	s.welcome(ctx, nil, made)
	if _, err := s.Deploy(ctx, core.DeployRequest{AppID: made.ID, Trigger: core.TriggerCreate}); err != nil {
		return undo(err)
	}
	s.o.Audit.Record(ctx, nil, "app.create", "app", made.ID, map[string]any{"name": made.Name, "from": from.Name, "request": c.Number})
	return nil
}

// firstVersion starts a preview that Gocker made and could not start any more before it ended.
func (s *Service) firstVersion(ctx context.Context, a core.App) {
	var any bool
	err := s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE app_id=?)`, a.ID).Scan(&any)
	if err == nil && !any {
		_, err = s.Deploy(ctx, core.DeployRequest{AppID: a.ID, Trigger: core.TriggerCreate})
	}
	if err != nil {
		slog.Warn("first version of a preview not started", "app", a.ID, "err", err)
	}
}

// refreshPreview keeps what the panel says about a request up to date.
func (s *Service) refreshPreview(ctx context.Context, from, a core.App, c core.ChangeRequest) {
	now := a
	now.Preview.Title, now.Preview.URL, now.Branch, now.EnvironmentID = c.Title, c.URL, c.Branch, from.EnvironmentID
	if now == a {
		return
	}
	if err := s.st.SetPreview(ctx, now); err != nil {
		slog.Warn("preview not brought up to date", "app", a.ID, "err", err)
	}
}

// closePreview deletes a preview with everything in it.
func (s *Service) closePreview(ctx context.Context, a core.App) error {
	err := s.Delete(ctx, a, true)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	} else if err != nil {
		slog.Warn("preview not deleted yet", "app", a.ID, "err", err)
		return err
	}
	s.o.Audit.Record(ctx, nil, "app.delete", "app", a.ID, map[string]any{"name": a.Name, "data": true, "request": a.Preview.Number})
	return nil
}

// skipRequest remembers that somebody deleted a preview by hand, so that it does not come back.
func (s *Service) skipRequest(ctx context.Context, a core.App) error {
	return s.changeRules(ctx, a.Preview.Of, func(r *core.PreviewRules) {
		if !slices.Contains(r.Skip, a.Preview.Number) {
			r.Skip = append(r.Skip, a.Preview.Number)
		}
	})
}

func (s *Service) forgetSkipped(ctx context.Context, appID string, r core.PreviewRules, open map[int]core.ChangeRequest) {
	closed := func(n int) bool { _, there := open[n]; return !there }
	if !slices.ContainsFunc(r.Skip, closed) {
		return
	}
	if err := s.changeRules(ctx, appID, func(r *core.PreviewRules) { r.Skip = slices.DeleteFunc(r.Skip, closed) }); err != nil {
		slog.Warn("preview settings not tidied", "app", appID, "err", err)
	}
}

func (s *Service) changeRules(ctx context.Context, appID string, change func(*core.PreviewRules)) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	all, err := s.st.PreviewRules(ctx, appID)
	r, on := all[appID]
	if err != nil || !on {
		return err
	}
	change(&r)
	return s.st.SetPreviewRules(ctx, appID, &r)
}

type previewValue struct {
	Key   string  `json:"key"`
	Value *string `json:"value,omitempty"` // null keeps the old one; it is never sent back
	Same  bool    `json:"same"`
}

// previewsView is what the panel shows about the previews of an app.
type previewsView struct {
	On        bool           `json:"on"`
	Most      int            `json:"most"`
	Values    []previewValue `json:"values"`
	Files     []string       `json:"files"`
	Left      []core.LeftOut `json:"left"`      // variables that previews do not get by themselves
	LeftFiles []string       `json:"leftFiles"` // and secret files
	Items     []AppView      `json:"items"`
	Waiting   int            `json:"waiting"` // requests without a place
	Foreign   int            `json:"foreign"` // requests from other people's copies of the repository
	Problem   core.Text      `json:"problem"`
	CheckedAt int64          `json:"checkedAt"`
	Refused   core.Text      `json:"refused"`  // why this app can have none
	Address   bool           `json:"address"`  // new apps get an address by themselves
	Straight  bool           `json:"straight"` // they get none, because visitors go straight to the server of this app
	Loose     bool           `json:"loose"`    // the machine does not keep them away from the other apps completely
}

func (s *Service) previewsView(ctx context.Context, p *core.Principal, app core.App) (v previewsView, err error) {
	v = previewsView{Most: somePreviews, Values: []previewValue{}, Files: []string{}, Left: []core.LeftOut{}, LeftFiles: []string{}, Items: []AppView{}}
	if err := mayPreview(app); err != nil {
		v.Refused = messageOf(err)
		return v, nil
	}
	all, err := s.st.PreviewRules(ctx, app.ID)
	if err != nil {
		return v, err
	}
	r, on := all[app.ID]
	if on {
		v.On, v.Most, v.Files = true, r.Most, append(v.Files, r.Files...)
		for _, o := range r.Values {
			v.Values = append(v.Values, previewValue{Key: o.Key, Same: o.Same})
		}
	}
	if _, v.Left, err = s.st.PreviewEnv(ctx, app, r); err != nil {
		return v, err
	}
	files, err := s.st.ConfigFiles(ctx, app.ID)
	if err != nil {
		return v, err
	}
	for _, f := range files {
		if f.Secret {
			v.LeftFiles = append(v.LeftFiles, f.Path)
		}
	}
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return v, err
	}
	apps = slices.DeleteFunc(apps, func(a core.App) bool { return a.Preview.Of != app.ID || p.LevelOn(a) < core.LevelView })
	slices.SortFunc(apps, func(a, b core.App) int { return b.Preview.Number - a.Preview.Number })
	if len(apps) > 0 {
		if v.Items, err = s.views(ctx, p, apps); err != nil {
			return v, err
		}
	}
	if drv, ok := s.o.Drivers.Get(app.Place()).(interface {
		KeepsApart(ctx context.Context) (bool, error)
	}); ok {
		apart, err := drv.KeepsApart(ctx)
		v.Loose = err == nil && !apart
	}
	b, err := s.baseName(ctx)
	v.Address, v.Straight = b.Host != "" && !s.unreached(b, app), s.unreached(b, app)
	if on {
		s.mu.Lock()
		l := s.looks[app.ID]
		s.mu.Unlock()
		v.Waiting, v.Foreign, v.Problem, v.CheckedAt = l.waiting, l.foreign, l.problem, l.at
	}
	return v, err
}

func (s *Service) getPreviews(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	v, err := s.previewsView(c.Request.Context(), p, app)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": v})
}

func (s *Service) putPreviews(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var b struct {
		On     bool           `json:"on"`
		Most   int            `json:"most"`
		Values []previewValue `json:"values"`
		Files  []string       `json:"files"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	if b.On {
		err := mayPreview(app)
		if err == nil { // better to hear now that the connection may not see requests
			_, err = s.o.Changes.ChangeRequests(ctx, app.RepoID)
		}
		if err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if err := s.savePreviews(ctx, p, app.ID, b.On, b.Most, b.Values, b.Files); err != nil {
		httpx.Fail(c, err)
		return
	}
	if !b.On { // what was found then says nothing when they are switched on again
		s.mu.Lock()
		delete(s.looks, app.ID)
		s.mu.Unlock()
	}
	s.o.Audit.Record(ctx, p, "app.previews", "app", app.ID, map[string]any{"name": app.Name, "on": b.On, "most": b.Most})
	s.LookAtChanges()
	v, err := s.previewsView(ctx, p, app)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": v})
}

func (s *Service) savePreviews(ctx context.Context, p *core.Principal, appID string, on bool, most int, values []previewValue, files []string) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	if !on {
		return s.st.SetPreviewRules(ctx, appID, nil)
	}
	if most < 1 || most > maxPreviews {
		return core.Bad("most", "bad_number", core.Tf("Choose a number from 1 to %d.", "1 ile %d arasında bir sayı seçin.", maxPreviews))
	}
	all, err := s.st.PreviewRules(ctx, appID)
	if err != nil {
		return err
	}
	old, was := all[appID]
	r := core.PreviewRules{Most: most, By: old.By, Values: []core.PreviewValue{}, Files: []string{}, Skip: old.Skip}
	if !was {
		r.By = p.UserID
	}
	var env []core.EnvVar
	for _, v := range values {
		n := core.PreviewValue{Key: v.Key, Same: v.Same}
		switch i := slices.IndexFunc(old.Values, func(o core.PreviewValue) bool { return o.Key == v.Key && !o.Same }); {
		case v.Same:
		case v.Value != nil:
			n.Value = *v.Value
		case i >= 0:
			n.Value = old.Values[i].Value
		default:
			return core.Bad("values", "missing_value", core.Tf("Give %s a value for previews.", "%s için önizlemelerde geçerli bir değer yazın.", v.Key))
		}
		r.Values = append(r.Values, n)
		env = append(env, core.EnvVar{Key: n.Key, Value: n.Value})
	}
	if err := checkEnv(env); err != nil {
		return err
	}
	there, err := s.st.ConfigFiles(ctx, appID)
	if err != nil {
		return err
	}
	for _, f := range there { // names that are no file of the app any more are left out
		if slices.Contains(files, f.Path) {
			r.Files = append(r.Files, f.Path)
		}
	}
	return s.st.SetPreviewRules(ctx, appID, &r)
}

// likeness is the start of every copy: the settings that people chose in the panel, without data, name and owner.
func (s *Service) likeness(ctx context.Context, from core.App) (d draft, err error) {
	d = draft{app: from}
	if d.vols, err = s.st.Volumes(ctx, from.ID); err != nil {
		return d, err
	}
	// What gocker.yaml decides comes with the code again, so the copy gets the settings from the panel.
	if d.vols, err = (appfile.File{}).Apply(&d.app, d.vols); err != nil {
		return d, err
	}
	a, now := &d.app, core.Now()
	a.ID, a.CurrentID, a.CreatedAt, a.UpdatedAt = core.NewID("app"), "", now, now
	a.Copies, a.CopiesMax, a.AlsoOn, a.AsleepAt = 1, 0, "", 0
	a.NoIndex = true // two sites with the same pages confuse search engines
	return d, nil
}

// copyGuard sees to it that a copy is never more open than its app.
func (s *Service) copyGuard(ctx context.Context, from, made core.App) error {
	guards, err := s.st.Guards(ctx, from.ID)
	if err != nil {
		return err
	}
	if g, ok := guards[from.ID]; ok {
		return s.st.SetGuard(ctx, made.ID, g)
	}
	return nil
}
