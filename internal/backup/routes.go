package backup

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Routes implements httpx.Module.
func (s *Service) Routes(open, api *gin.RouterGroup) {
	g := api.Group("/backups", httpx.Need(core.CapBackups))
	g.GET("", s.list)
	g.POST("", s.create)
	g.PUT("/schedule", s.putSchedule)
	g.POST("/upload", s.o.Confirm, s.receive)
	s.remoteRoutes(g)
	s.moveRoutes(open, g)
	s.standbyRoutes(open, g)
	s.momentRoutes(g)
	s.packageRoutes(g)
	g.GET("/test-data", s.getTestData)
	g.PUT("/test-data", s.o.Confirm, s.putTestData)
	g.GET("/:id/download", s.o.Confirm, s.download)
	g.POST("/:id/restore", s.o.Confirm, s.restore)
	g.POST("/:id/try", s.tryOut)
	g.DELETE("/:id", s.o.Confirm, s.remove)
}

type view struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	AppID     string `json:"appId"`
	AppName   string `json:"appName"`
	File      string `json:"file"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Status    string `json:"status"`
	Error     string `json:"error"` // in the language of the person who asks; also a note on a finished one
	CreatedAt int64  `json:"createdAt"`
	Remote    string `json:"remote"` // "waiting", "done" or "failed" when there is a copy in a storage
	Tried     *tried `json:"tried"`  // null when nobody has opened it yet
}

// tried is a trial as people read it.
type tried struct {
	At   int64  `json:"at"`
	OK   bool   `json:"ok"`
	Bad  bool   `json:"bad"` // the backup does not work. Neither ok nor bad: it could not be tried
	Text string `json:"text"`
}

func (s *Service) view(r record, app core.App, p *core.Principal) view {
	v := view{ID: r.ID, Kind: r.Kind, AppID: r.AppID, AppName: app.Name, File: r.File, Size: r.Size, SHA256: r.SHA256, Status: r.Status, Error: join(r.From, r.Note).In(p.Locale), CreatedAt: r.CreatedAt}
	if s.isRestoring(r.ID) {
		v.Status = statusRunning // the page then shows that something is going on and keeps looking
	}
	v.Tried = r.Tried.seen(p)
	return v
}

// may reports whether somebody may see and use the backups of an app. What they may not is answered like something
// that does not exist. A panel backup holds every secret, and nobody can say any more who managed a deleted app: both,
// which have no slug, are for people who may do everything.
func may(p *core.Principal, app core.App) bool {
	if app.Slug == "" {
		return p.Can(core.CapAll)
	}
	return p.LevelOn(app) >= core.LevelManage
}

// find returns the backup of the route together with its app, or answers the request itself.
func (s *Service) find(c *gin.Context) (r record, app core.App, ok bool) {
	ctx := c.Request.Context()
	r, err := s.record(ctx, c.Param("id"))
	if err == nil {
		if app = s.appOf(ctx, r); !may(httpx.User(c), app) {
			err = core.ErrNotFound
		}
	}
	if err != nil {
		httpx.Fail(c, err)
		return record{}, core.App{}, false
	}
	return r, app, true
}

func (s *Service) list(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	// Limited for each app alone, so one with many backups never hides those of another.
	all, err := s.records(ctx, `WHERE rowid IN (SELECT n FROM (SELECT rowid AS n, ROW_NUMBER() OVER (PARTITION BY kind, app_id ORDER BY rowid DESC) AS place FROM backups) numbered WHERE place<=?)
		ORDER BY created_at DESC, rowid DESC`, maxListed)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	apps, err := s.apps(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	copies, err := s.remoteStates(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	items := []view{}
	for _, r := range all {
		app, there := apps[r.AppID]
		if !there && r.Kind == kindApp {
			app = deletedApp(r)
		}
		if may(p, app) {
			v := s.view(r, app, p)
			v.Remote = copies[r.ID]
			items = append(items, v)
		}
	}
	plan, err := s.schedule(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	stored, err := s.storing(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	left, err := s.left(ctx, plan.schedule, stored)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items, "apps": names(p, stored), "left": names(p, left), "schedule": plan.seenBy(p, apps, stored), "planned": plan.Since > 0 || !plan.empty(), "folder": s.folder, "remote": s.connected(ctx)})
}

type appName struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// names returns those of some apps that somebody may manage, in the order of the alphabet.
func names(p *core.Principal, all []core.App) []appName {
	out := []appName{}
	for _, app := range all {
		if may(p, app) {
			out = append(out, appName{app.ID, app.Name})
		}
	}
	slices.SortFunc(out, func(a, b appName) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out
}

// left returns the apps with stored data that no daily backup holds.
func (s *Service) left(ctx context.Context, plan schedule, stored []core.App) ([]core.App, error) {
	chosen := plan.chosen(stored)
	var out []core.App
	for _, a := range stored {
		if a.CurrentID == "" || a.Preview.Of != "" || slices.Contains(chosen, a.ID) { // what never ran holds nothing
			continue
		}
		var nothing bool
		if _, err := s.st.Setting(ctx, settingNothing+a.ID, &nothing); err != nil {
			return nil, err
		}
		if !nothing {
			out = append(out, a)
		}
	}
	return out, nil
}

// seenBy names the apps that are copied, without those that somebody may not manage, and deleted ones.
func (v schedule) seenBy(p *core.Principal, apps map[string]core.App, stored []core.App) schedule {
	hidden := func(id string) bool { app, there := apps[id]; return !there || !may(p, app) }
	v.Apps = append([]string{}, slices.DeleteFunc(v.chosen(stored), hidden)...)
	v.Skip = slices.DeleteFunc(slices.Clone(v.Skip), hidden)
	return v
}

func (s *Service) apps(ctx context.Context) (map[string]core.App, error) {
	all, err := s.st.Apps(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]core.App{}
	for _, a := range all {
		out[a.ID] = a
	}
	return out, nil
}

func (s *Service) create(c *gin.Context) {
	var in struct {
		Kind  string   `json:"kind"`
		AppID string   `json:"appId"`
		Panel bool     `json:"panel"` // these two instead of the ones above: several at once
		Apps  []string `json:"apps"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	type job struct {
		kind string
		app  core.App
		r    *record
		end  func()
	}
	var jobs []*job
	many := in.Panel || len(in.Apps) > 0
	switch {
	case !many:
		jobs = []*job{{kind: in.Kind, app: core.App{ID: in.AppID}}}
	case in.Kind != "" || in.AppID != "":
		httpx.Fail(c, errBadKind)
		return
	default:
		if in.Panel {
			jobs = append(jobs, &job{kind: kindPanel})
		}
		for i, id := range in.Apps {
			if !slices.Contains(in.Apps[:i], id) {
				jobs = append(jobs, &job{kind: kindApp, app: core.App{ID: id}})
			}
		}
	}
	// The browser may leave as soon as it has asked: the job goes on without it.
	ctx, p := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	for _, j := range jobs {
		app, err := s.target(ctx, p, j.kind, j.app.ID)
		if err == nil {
			err = s.full(ctx, j.kind, app.ID)
		}
		if err != nil {
			if many && app.Name != "" {
				err = named(err, app.Name)
			}
			httpx.Fail(c, err)
			return
		}
		j.app = app
	}
	if !s.tryTake() {
		httpx.Fail(c, errBusy)
		return
	}
	undo := func(err error) {
		for _, j := range jobs {
			if j.r != nil {
				logIf("row not removed", s.forget(ctx, j.r.ID))
				j.end()
			}
		}
		s.give()
		httpx.Fail(c, err)
	}
	items := make([]view, 0, len(jobs))
	for _, j := range jobs {
		r, end, err := s.begin(ctx, j.kind, j.app, p.UserID, "")
		if err != nil {
			undo(err)
			return
		}
		j.r, j.end = r, end
		items = append(items, s.view(*r, j.app, p))
	}
	names := make([]map[string]any, len(jobs)) // written down before the job begins: it changes the records
	for i, j := range jobs {
		names[i] = map[string]any{"kind": j.kind, "app": j.app.Name}
	}
	started := s.launch(func(ctx context.Context) {
		defer s.give()
		for _, j := range jobs {
			defer j.end() // again, for a job that breaks off; once is enough otherwise
		}
		// One after the other, so only one app stands still at a time.
		for i, j := range jobs {
			if i > 0 && ctx.Err() == nil && j.kind == kindApp {
				if app, err := s.st.App(ctx, j.app.ID); err == nil { // it may have been published again meanwhile
					j.app = app
				}
			}
			_ = s.runBackup(ctx, j.r, j.app, 0) // it has told everybody itself
			j.end()
		}
	})
	if !started {
		undo(errClosing)
		return
	}
	for i := range items {
		s.audit(ctx, p, "backup.create", items[i].ID, names[i])
	}
	if many {
		httpx.OK(c, gin.H{"items": items})
		return
	}
	httpx.OK(c, gin.H{"item": items[0]})
}

// named puts the name of the app in front of an answer that is about one of several.
func named(err error, app string) error {
	var e *core.Error
	if !errors.As(err, &e) {
		return err
	}
	c := *e
	c.Message = core.Join(": ", core.Plain(app), e.Message)
	return &c
}

// target checks what somebody wants to back up. Mistakes that can be known at once are answered at once.
func (s *Service) target(ctx context.Context, p *core.Principal, kind, appID string) (core.App, error) {
	switch {
	case kind == kindPanel && appID == "":
		if !may(p, core.App{}) {
			return core.App{}, core.ErrNotFound
		}
		return core.App{}, nil
	case kind != kindApp:
		return core.App{}, errBadKind
	}
	app, err := s.managed(ctx, p, appID)
	if err != nil {
		return core.App{}, err
	}
	if _, err := s.driver(app); err != nil {
		return core.App{}, err
	}
	return app, s.hasStorage(ctx, app)
}

func (s *Service) managed(ctx context.Context, p *core.Principal, appID string) (core.App, error) {
	app, err := s.st.App(ctx, appID)
	if err == nil && !may(p, app) {
		err = core.ErrNotFound
	}
	return app, err
}

func (s *Service) hasStorage(ctx context.Context, app core.App) error {
	vols, err := s.volumes(ctx, app)
	if err == nil && len(vols) == 0 {
		return errNoStorage
	}
	return err
}

func (s *Service) putSchedule(c *gin.Context) {
	var in struct {
		Panel bool     `json:"panel"`
		Apps  []string `json:"apps"`
		All   *bool    `json:"all"`  // left out: as it was
		Skip  []string `json:"skip"` // with all: not these; left out: as it was, without those in apps
		Hour  *int     `json:"hour"`
		Every *int     `json:"every"` // left out: as it was
		Keep  int      `json:"keep"`
		Try   *bool    `json:"try"` // left out: as it was
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	if in.Hour == nil || *in.Hour < 0 || *in.Hour > 23 {
		httpx.Fail(c, core.Bad("hour", "bad_hour", core.T("Choose an hour from 0 to 23.", "0 ile 23 arasında bir saat seçin.")))
		return
	}
	if in.Keep < 1 || in.Keep > maxKeep {
		httpx.Fail(c, core.Bad("keep", "bad_keep", core.Tf("Keep between 1 and %d backups.", "1 ile %d arasında yedek saklayın.", maxKeep)))
		return
	}
	s.planning.Lock()
	defer s.planning.Unlock()
	old, err := s.schedule(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if in.Try == nil {
		in.Try = &old.Try
	}
	if in.All == nil {
		in.All = &old.All
	}
	if in.Every == nil {
		in.Every = &old.Every
	}
	if !slices.Contains(everyHours, *in.Every) {
		httpx.Fail(c, core.Bad("every", "bad_every", core.T("Choose 1, 2, 3, 6, 12 or 24 hours.", "1, 2, 3, 6, 12 ya da 24 saat seçin.")))
		return
	}
	// These six concern every app and the panel itself.
	if !p.Can(core.CapAll) && (*in.All != old.All || in.Panel != old.Panel || *in.Hour != old.Hour || *in.Every != old.Every || in.Keep != old.Keep || *in.Try != old.Try) {
		httpx.Fail(c, errNotYourSchedule)
		return
	}
	apps, err := s.apps(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	chosen, err := s.scheduledApps(ctx, p, apps, in.Apps, old.Apps, *in.All)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var skip []string
	if *in.All {
		if in.Skip == nil {
			in.Skip = slices.DeleteFunc(old.seenBy(p, apps, nil).Skip, func(id string) bool { return slices.Contains(in.Apps, id) })
		}
		if skip, err = s.scheduledApps(ctx, p, apps, in.Skip, old.Skip, true); err != nil {
			httpx.Fail(c, err)
			return
		}
		chosen = slices.DeleteFunc(chosen, func(id string) bool { return slices.Contains(skip, id) })
	}
	stored, err := s.storing(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	next := savedSchedule{schedule{Panel: in.Panel, Apps: chosen, All: *in.All, Skip: skip, Hour: *in.Hour, Every: *in.Every, Keep: in.Keep, Try: *in.Try}, old.Since}
	if old.empty() || old.Hour != next.Hour || old.Every != next.Every {
		next.Since = s.now().UnixMilli()
	}
	if err := s.st.SetSetting(ctx, settingSchedule, next); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(ctx, p, "backup.schedule", "", map[string]any{"panel": next.Panel, "apps": len(next.Apps), "all": next.All, "hour": next.Hour, "every": next.Every, "keep": next.Keep, "try": next.Try})
	httpx.OK(c, next.seenBy(p, apps, stored))
}

// scheduledApps checks the chosen apps. Apps that this person may not manage are not shown to them, so they stay as
// they were. IDs of apps that were deleted meanwhile are dropped. With loose, apps without storage are fine as well.
func (s *Service) scheduledApps(ctx context.Context, p *core.Principal, apps map[string]core.App, ids, before []string, loose bool) ([]string, error) {
	out := []string{}
	for _, id := range before {
		if app, there := apps[id]; there && !may(p, app) {
			out = append(out, id)
		}
	}
	for _, id := range uniq(ids) {
		app, there := apps[id]
		if !there || slices.Contains(out, id) {
			continue
		}
		if !may(p, app) {
			return nil, core.ErrNotFound
		}
		if !loose && !slices.Contains(before, id) {
			switch err := s.hasStorage(ctx, app); {
			case errors.Is(err, errNoStorage):
				return nil, core.Bad("apps", "no_storage", core.Tf(
					"%s has no storage, so there is no data to copy. Its settings are part of the panel backup.",
					"%s uygulamasının depolama alanı yok, bu yüzden kopyalanacak veri de yok. Ayarları panel yedeğinin içindedir.", app.Name))
			case err != nil:
				return nil, err
			}
		}
		out = append(out, id)
	}
	return out, nil
}

func (s *Service) download(c *gin.Context) {
	r, app, ok := s.find(c)
	if !ok {
		return
	}
	if r.Kind == kindPanel { // every account and secret is in it
		if s.o.Person(c); c.IsAborted() {
			return
		}
	}
	f, err := s.openBackup(r)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// A copy of the panel or of an app's data leaves the machine: that belongs in the activity list.
	s.audit(c.Request.Context(), httpx.User(c), "backup.download", r.ID, map[string]any{"kind": r.Kind, "app": app.Name})
	c.Header("Content-Type", "application/gzip")
	c.Header("Content-Disposition", `attachment; filename="`+r.File+`"`) // our own name, see filePattern
	http.ServeContent(c.Writer, c.Request, "", st.ModTime(), f)
}

func (s *Service) restore(c *gin.Context) {
	var in struct {
		AppID string `json:"appId"` // "" = the app it was made of
	}
	r, app, ok := s.find(c)
	if !ok || c.Request.ContentLength != 0 && !httpx.Bind(c, &in) {
		return
	}
	ctx, p := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	if in.AppID != "" && in.AppID != app.ID {
		var err error
		if app, err = s.managed(ctx, p, in.AppID); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if err := s.canRestore(ctx, r, app); err != nil {
		httpx.Fail(c, err)
		return
	}
	if !s.tryTake() {
		httpx.Fail(c, errBusy)
		return
	}
	if !s.workOn(r.ID, func(ctx context.Context) { _ = s.runRestore(ctx, r, app, p.UserID) }) {
		httpx.Fail(c, errClosing)
		return
	}
	s.audit(ctx, p, "backup.restore", r.ID, map[string]any{"app": app.Name, "from": r.CreatedAt})
	httpx.OK(c, nil)
}

// workOn does something with a backup in the background, for whoever has taken the slot. It gives the slot back.
func (s *Service) workOn(id string, job func(ctx context.Context)) bool {
	end := s.hold(id)
	s.setRestoring(id)
	done := func() {
		s.setRestoring("")
		end()
		s.give()
	}
	started := s.launch(func(ctx context.Context) {
		defer done()
		job(ctx)
	})
	if !started {
		done()
	}
	return started
}

// tryOut opens a backup to see whether it works. Nothing that is in use changes, so nobody has to confirm it.
func (s *Service) tryOut(c *gin.Context) {
	r, app, ok := s.find(c)
	if !ok {
		return
	}
	f, err := s.openBackup(r) // what can be known at once is answered at once
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	f.Close()
	if !s.tryTake() {
		httpx.Fail(c, errBusy)
		return
	}
	if !s.workOn(r.ID, func(ctx context.Context) { s.runTrial(ctx, r, app) }) {
		httpx.Fail(c, errClosing)
		return
	}
	s.audit(context.WithoutCancel(c.Request.Context()), httpx.User(c), "backup.try", r.ID, map[string]any{"kind": r.Kind, "app": app.Name})
	httpx.OK(c, nil)
}

// canRestore answers the mistakes that can be known without reading the whole file.
func (s *Service) canRestore(ctx context.Context, r record, app core.App) error {
	switch {
	case r.Kind == kindPanel:
		return errPanelRestore
	case app.Slug == "":
		return errAppGone
	}
	if _, err := s.driver(app); err != nil {
		return err
	}
	f, err := s.openBackup(r)
	if err != nil {
		return err
	}
	defer f.Close()
	m, err := peek(f, kindApp)
	if err != nil {
		return err
	}
	if m.App == nil {
		return errDamaged
	}
	return s.volumesExist(ctx, app, m)
}

func (s *Service) remove(c *gin.Context) {
	r, app, ok := s.find(c)
	if !ok {
		return
	}
	if s.held(r.ID) || r.Status == statusRunning {
		httpx.Fail(c, errInUse)
		return
	}
	if needed, err := s.needed(c.Request.Context(), r); err != nil {
		httpx.Fail(c, err)
		return
	} else if needed {
		httpx.Fail(c, errNeeded)
		return
	}
	// The file goes first: a file without an entry would stay on the disk, with everything that is in it.
	if err := s.removeFile(r); err != nil {
		httpx.Fail(c, errNotDeleted.With(err))
		return
	}
	ctx := context.WithoutCancel(c.Request.Context())
	if err := s.forget(ctx, r.ID); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(ctx, httpx.User(c), "backup.delete", r.ID, map[string]any{"kind": r.Kind, "app": app.Name})
	httpx.OK(c, nil)
}
