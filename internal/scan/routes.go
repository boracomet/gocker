package scan

import (
	"cmp"
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const (
	statusNever       = "never"
	statusUnsupported = "unsupported"
)

var (
	errUnsupported = core.Conflict("scan_unsupported", core.T(
		"There is nothing to scan: this app has neither code that we can get nor an image.",
		"Taranacak bir şey yok: bu uygulamanın ne alabileceğimiz bir kodu ne de bir imajı var."))
	errNoFinding = core.Bad("key", "finding_unknown", core.T(
		"This finding is not in the last scan any more. Reload the page.",
		"Bu bulgu son taramada artık yok. Sayfayı yenileyin."))
)

// app loads the app of the route and checks access. It answers the request itself when it returns false.
func (s *Service) app(c *gin.Context, need core.Level) (core.App, bool) {
	app, err := s.st.App(c.Request.Context(), c.Param("id"))
	if err == nil {
		switch l := httpx.User(c).LevelOn(app); {
		case l < core.LevelView:
			err = core.ErrNotFound // names do not leak
		case l < need:
			err = core.ErrForbidden
		}
	}
	if err != nil {
		httpx.Fail(c, err)
		return core.App{}, false
	}
	return app, true
}

// hasScan tells whether an app has anything to look at: code, or an image.
func hasScan(a core.App) bool { return a.HasCode() || a.Driver != core.DriverProcess }

type view struct {
	Status     string      `json:"status"`
	Error      core.Text   `json:"error"`
	CommitSHA  string      `json:"commitSha"` // the version the findings belong to
	Online     bool        `json:"online"`
	StartedAt  int64       `json:"startedAt"`
	FinishedAt int64       `json:"finishedAt"`
	Files      int         `json:"files"`
	Packages   int         `json:"packages"` // that the code asks for
	Images     []Image     `json:"images"`
	Truncated  bool        `json:"truncated"`
	Counts     Counts      `json:"counts"`
	Notes      []core.Text `json:"notes"`
	Findings   []Finding   `json:"findings"`
}

func (s *Service) getScan(c *gin.Context) {
	app, ok := s.app(c, core.LevelUse)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	v := view{Status: statusUnsupported, Images: []Image{}, Notes: []core.Text{}, Findings: []Finding{}}
	if !hasScan(app) {
		httpx.OK(c, v)
		return
	}
	set, err := s.settings(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := s.scanRow(ctx, app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	v.Status, v.Online = statusNever, set.Online
	if r == nil {
		httpx.OK(c, v)
		return
	}
	var last struct { // the report without its long lists of packages
		Report
		Commit string `json:"commit"`
		Image  struct {
			List []Image `json:"list"`
		} `json:"image"`
	}
	ignored, err := s.ignoredKeys(ctx, app.ID)
	if err == nil {
		err = s.reportInto(ctx, app.ID, &last)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	v.Status, v.Error, v.CommitSHA, v.StartedAt, v.FinishedAt = r.status, r.err, r.commit, r.startedAt, r.finishedAt
	if last.Findings != nil {
		for i := range last.Findings {
			last.Findings[i].Ignored = ignored[last.Findings[i].Key]
		}
		v.CommitSHA, v.Online, v.Files, v.Packages, v.Truncated = cmp.Or(last.Commit, r.commit), last.Online, last.Files, last.Packages, last.Truncated
		v.Notes, v.Findings, v.Counts = last.Notes, last.Findings, count(last.Findings)
		v.Images = append(v.Images, last.Image.List...)
	}
	if app.Source != core.SourceGit {
		v.CommitSHA = "" // it is our own mark there
	}
	httpx.OK(c, v)
}

func (s *Service) startScan(c *gin.Context) {
	app, ok := s.app(c, core.LevelUse)
	if !ok {
		return
	}
	if !scannable(app) && (app.Driver == core.DriverProcess || app.CurrentID == "") {
		httpx.Fail(c, errUnsupported)
		return
	}
	ctx := c.Request.Context()
	before, err := s.scanRow(ctx, app.ID)
	if err == nil {
		err = s.enqueue(ctx, app.ID, jobScan)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if before == nil || before.status != "running" {
		s.o.Audit.Record(ctx, httpx.User(c), "scan.start", "app", app.ID, nil)
	}
	httpx.OK(c, nil)
}

func (s *Service) ignore(c *gin.Context) {
	app, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var body struct {
		Key     string `json:"key"`
		Ignored bool   `json:"ignored"`
	}
	if !httpx.Bind(c, &body) {
		return
	}
	ctx := c.Request.Context()
	var last Report
	if err := s.reportInto(ctx, app.ID, &last); err != nil {
		httpx.Fail(c, err)
		return
	}
	at := slices.IndexFunc(last.Findings, func(f Finding) bool { return f.Key == body.Key })
	if at < 0 {
		httpx.Fail(c, errNoFinding)
		return
	}
	if err := s.setIgnored(ctx, app.ID, body.Key, body.Ignored); err != nil {
		httpx.Fail(c, err)
		return
	}
	f := last.Findings[at]
	s.o.Audit.Record(ctx, httpx.User(c), "scan.ignore", "app", app.ID, map[string]any{
		"ignored": body.Ignored, "kind": f.Kind, "severity": f.Severity, "title": f.Title.EN, "file": f.File, "package": f.Package, "advisory": f.Advisory,
	})
	httpx.OK(c, nil)
}

func (s *Service) listScans(c *gin.Context) {
	ctx := c.Request.Context()
	apps, err := s.st.Apps(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	all, err := s.summaries(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	type item struct {
		AppID      string `json:"appId"`
		AppName    string `json:"appName"`
		Status     string `json:"status"`
		FinishedAt int64  `json:"finishedAt"`
		Counts     Counts `json:"counts"`
	}
	items := []item{}
	for _, a := range apps {
		if !hasScan(a) || httpx.User(c).LevelOn(a) < core.LevelUse {
			continue
		}
		one := item{AppID: a.ID, AppName: a.Name, Status: statusNever}
		if r := all[a.ID]; r != nil {
			one.Status, one.FinishedAt, one.Counts = r.status, r.finishedAt, r.counts
		}
		items = append(items, one)
	}
	httpx.OK(c, gin.H{"items": items})
}

func (s *Service) getSettings(c *gin.Context) {
	set, err := s.settings(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, set)
}

func (s *Service) putSettings(c *gin.Context) {
	ctx := c.Request.Context()
	set, err := s.settings(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !httpx.Bind(c, &set) {
		return
	}
	if err := s.st.SetSetting(ctx, settingsKey, set); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "scan.settings", "settings", "scan", map[string]any{"online": set.Online, "afterDeploy": set.AfterDeploy})
	poke(s.changed)
	httpx.OK(c, set)
}
