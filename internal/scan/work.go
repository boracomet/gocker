package scan

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/build"
	"github.com/boracomet/gocker/internal/core"
)

var (
	errInterrupted = &core.Error{Status: 500, Code: "interrupted", Message: core.T(
		"Gocker was restarted while this scan ran. Please scan again.",
		"Bu tarama sürerken Gocker yeniden başlatıldı. Lütfen yeniden tarayın.")}
	errTooLong = &core.Error{Status: 500, Code: "scan_too_long", Message: core.T(
		"The scan took too long and was stopped. Please try again later.",
		"Tarama çok uzun sürdü ve durduruldu. Lütfen daha sonra tekrar deneyin.")}
	errScan = &core.Error{Status: 500, Code: "scan_failed", Message: core.T(
		"The scan could not finish because of a problem on this machine. The details are in Gocker's log.",
		"Bu makinedeki bir sorun yüzünden tarama tamamlanamadı. Ayrıntılar Gocker günlüğünde.")}
)

// scanApp looks at the code of an app and at the images it runs from, and saves how that ended. Unless everything is
// asked for, code that was scanned before is not looked at again.
func (s *Service) scanApp(ctx context.Context, id string, everything bool) {
	app, err := s.st.App(ctx, id)
	if err != nil {
		if errors.Is(err, core.ErrNotFound) {
			return // deleted while it waited
		}
		s.fail(ctx, id, nil, err)
		return
	}
	sha := ""
	if app.Source == core.SourceUpload {
		if sha, err = s.sentCode(ctx, id); err != nil {
			s.fail(ctx, id, nil, err)
			return
		}
	} else if app.HasCode() && app.CurrentID != "" {
		d, err := s.st.Deployment(ctx, app.CurrentID)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			s.fail(ctx, id, nil, err)
			return
		}
		sha = d.CommitSHA
		if strings.HasPrefix(d.Branch, core.TagRef) { // its commit may lie on no branch
			app.Branch = d.Branch
		}
	}
	now, err := s.report(ctx, id)
	if err != nil {
		s.fail(ctx, id, &sha, err)
		return
	}
	limited, stop := context.WithTimeout(ctx, s.tm.longest)
	defer stop()
	var codeErr error
	own := slices.DeleteFunc(now.Findings, func(f Finding) bool { return f.Kind == KindPackage || f.Kind == KindImage })
	if scannable(app) && (everything || sha == "" || sha != now.Commit) {
		var r result
		if r, codeErr = s.checkoutAndScan(limited, app, &sha); codeErr == nil {
			own = r.Findings
			now.Report, now.Base, now.Pkgs, now.Cut = r.Report, r.base, r.pkgs, r.Truncated
			now.Commit = sha
		}
	}
	image, imageErr := s.lookIntoImages(limited, app)
	now.Image = image
	if codeErr == nil && !scannable(app) {
		codeErr = imageErr // there was nothing else to look at
	}
	if err := s.judge(limited, app, &now, own); err != nil {
		codeErr = err
	}
	if ctx.Err() != nil {
		return // Gocker is stopping; the next start says so
	}
	if codeErr != nil && limited.Err() != nil {
		codeErr = errTooLong.With(codeErr)
	}
	s.finish(ctx, app, sha, now, codeErr)
}

// scannable tells whether there is code of an app that we can get.
func scannable(a core.App) bool {
	return a.HasCode() && (a.Source != core.SourceGit || a.RepoID != "")
}

// workFolder is a new place for files that are gone after the scan. It does not exist yet.
func (s *Service) workFolder() string {
	return filepath.Join(s.o.DataDir, workDir, workName+core.NewSecret(10))
}

func (s *Service) checkoutAndScan(ctx context.Context, app core.App, sha *string) (result, error) {
	dir := s.workFolder()
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return result{}, err
	}
	defer remove(dir)
	var c core.Commit
	var err error
	if app.Source == core.SourceUpload {
		c, err = s.o.Code.Unpack(ctx, app.ID, dir, io.Discard)
	} else {
		c, err = s.o.Source.Checkout(core.CodeOnly(ctx), app.RepoID, app.Branch, *sha, dir, io.Discard)
	}
	if err != nil {
		return result{}, err
	}
	if *sha == "" {
		*sha = c.SHA
	}
	from, err := build.SourceDir(dir, app.RootDir)
	if err != nil {
		return result{}, err
	}
	return scanDir(ctx, from, options{prefix: strings.Trim(path.Clean("/"+strings.ReplaceAll(app.RootDir, `\`, "/")), "/"), committed: true, lim: s.lim})
}

var errNoContainer = core.Conflict("no_container", core.T(
	"There is no container of this app to look into right now. Publish it first.",
	"Şu anda bu uygulamanın içine bakılacak bir konteyneri yok. Önce yayınlayın."))

// lookIntoImages reads the lists of packages in the images of the live version. It returns nil for an app that has none.
// After an error the result still says which version it was about, so that it is not tried again and again.
func (s *Service) lookIntoImages(ctx context.Context, app core.App) (*images, error) {
	if app.Driver == core.DriverProcess || app.CurrentID == "" {
		return nil, nil
	}
	out := &images{Of: app.CurrentID, List: []Image{}, Pkgs: []pkg{}}
	err := func() error {
		drv := s.o.Drivers.Get(app.Place())
		look, ok := drv.(core.Imager)
		if !ok {
			return errNoContainer
		}
		all, err := drv.List(ctx)
		if err != nil {
			return err
		}
		id := ""
		for _, in := range all { // a stopped one can be read as well
			if in.AppID == app.ID && in.DeploymentID == app.CurrentID && (id == "" || in.Running) {
				id = in.ID
			}
		}
		if id == "" {
			return errNoContainer
		}
		list, err := look.Images(ctx, id)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return errNoContainer
		}
		for _, one := range list {
			im := Image{Name: one.Name, Service: one.Service}
			if len(list) == 1 && im.Name == "" && !app.HasCode() {
				im.Name = app.Image
			}
			im.File = im.Name
			if one.Service != "" {
				im.File = strings.TrimSuffix(one.Service+": "+im.Name, ": ")
			}
			dir := s.workFolder()
			pkgs, err := readImage(ctx, func(ctx context.Context, name string) (core.File, io.ReadCloser, error) {
				return look.ReadFile(ctx, one.Container, name)
			}, dir, &im)
			remove(dir)
			if err != nil {
				return err
			}
			out.List, out.Pkgs = append(out.List, im), append(out.Pkgs, pkgs...)
		}
		return nil
	}()
	out.Count = len(out.Pkgs)
	if err != nil {
		slog.Info("image not looked at", "app", app.ID, "err", err)
		out.Failed, out.Count, out.List, out.Pkgs = 1, 0, []Image{}, []pkg{}
	}
	return out, err
}

func originOf(a core.App) origin {
	switch {
	case a.Driver == core.DriverCompose:
		return composed
	case a.HasCode():
		return builtHere
	}
	return readyMade
}

// judge compares every package in r with what is known today and puts the report together. own are the findings that
// have nothing to do with packages. It fails only when ctx ends.
func (s *Service) judge(ctx context.Context, app core.App, r *saved, own []Finding) error {
	set, err := s.settings(ctx)
	if err != nil {
		return err
	}
	r.Notes, r.Online, r.full, r.Truncated = slices.Clip(r.Base), set.Online, set.Online, r.Cut
	var a answers
	if pkgs := slices.Concat(r.Pkgs, r.Image.packages()); set.Online && len(pkgs) > 0 {
		if a, err = s.osv.lookup(ctx, pkgs); err != nil {
			return err
		}
		r.full = a.missed == 0
		r.Notes = append(r.Notes, a.notes()...)
	}
	list := slices.Concat(own, a.findings(r.Pkgs))
	if r.Image != nil {
		list = append(list, a.imageFindings(r.Image.List, r.Image.Pkgs, originOf(app))...)
		if r.Image.Failed == 1 {
			r.Notes = append(r.Notes, core.T(
				"The image the app runs from could not be looked at. We try again every hour.",
				"Uygulamanın çalıştığı imaja bakılamadı. Her saat yeniden deneriz."))
		}
	}
	if r.CheckedAt = 0; r.full {
		r.CheckedAt = core.Now()
	}
	if r.Notes == nil {
		r.Notes = []core.Text{}
	}
	r.setFindings(list, s.lim.findings)
	return nil
}

func (s *Service) fail(ctx context.Context, id string, sha *string, err error) {
	var e *core.Error
	if !errors.As(err, &e) {
		e = errScan.With(err)
	}
	slog.Warn("scan failed", "app", id, "code", e.Code, "err", err)
	// Without this entry the page would show a scan that never ends.
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), s.tm.write)
	defer stop()
	if err := s.markFailed(ctx, id, sha, e); err != nil {
		slog.Error("end of the scan not saved", "app", id, "err", err)
	}
}

// saved is the report in the database, with what later scans need.
type saved struct {
	Report
	Commit    string      `json:"commit"`
	CheckedAt int64       `json:"checkedAt"` // when osv.dev last answered about every package, 0 = never
	Base      []core.Text `json:"base"`      // the notes about the code that have nothing to do with osv.dev
	Cut       bool        `json:"cut"`       // a limit ended the scan of the code early
	Told      []string    `json:"told"`      // keys of the serious findings people know about
	Pkgs      []pkg       `json:"pkgs"`      // to ask again without the code
	Image     *images     `json:"image,omitempty"`

	full bool // osv.dev answered about every package
}

// images is what is known about the images of one version.
type images struct {
	Of     string  `json:"of"`     // the version
	Failed int     `json:"failed"` // 1 when they could not be read
	Count  int     `json:"count"`
	List   []Image `json:"list"`
	Pkgs   []pkg   `json:"pkgs"`
}

func (i *images) packages() []pkg {
	if i == nil {
		return nil
	}
	return i.Pkgs
}

// finish saves a report. When problem is set, the scan as a whole failed, but what was found out stays.
func (s *Service) finish(ctx context.Context, app core.App, sha string, now saved, problem error) {
	news, err := s.compare(ctx, app.ID, now.Told, &now, now.full)
	switch {
	case err != nil:
	case problem != nil:
		err = s.updateReport(ctx, app.ID, now)
	default:
		err = s.markDone(ctx, app.ID, sha, now)
	}
	if err != nil {
		s.fail(ctx, app.ID, &sha, err)
		return
	}
	if problem != nil {
		s.fail(ctx, app.ID, &sha, problem)
	}
	s.tell(ctx, app, news)
}

// askAgain compares the packages of the last report with what is known today.
func (s *Service) askAgain(ctx context.Context, id string) {
	app, err := s.st.App(ctx, id)
	if err != nil {
		return // deleted, or the next look tries again
	}
	r, err := s.report(ctx, id)
	if err != nil {
		slog.Error("report not read", "app", id, "err", err)
		return
	}
	limited, stop := context.WithTimeout(ctx, s.tm.longest)
	defer stop()
	own := slices.DeleteFunc(r.Findings, func(f Finding) bool { return f.Kind == KindPackage || f.Kind == KindImage })
	if err := s.judge(limited, app, &r, own); err != nil || !r.full {
		return // the earlier answer stays until there is a complete new one; lookup wrote the reason to the log
	}
	news, err := s.compare(ctx, id, r.Told, &r, true)
	if err == nil {
		err = s.updateReport(ctx, id, r)
	}
	if err != nil {
		slog.Error("new answers about packages not saved", "app", id, "err", err)
		return
	}
	s.tell(ctx, app, news)
}

// compare counts the serious findings nobody was told about yet and notes them in r.
func (s *Service) compare(ctx context.Context, appID string, told []string, r *saved, full bool) (news Counts, err error) {
	ignored, err := s.ignoredKeys(ctx, appID)
	if err != nil {
		return news, err
	}
	known := map[string]bool{}
	for _, k := range told {
		known[k] = true
	}
	r.Told = []string{}
	for _, f := range r.Findings {
		if f.Severity != Critical && f.Severity != High {
			continue
		}
		// Every week systems repair serious holes. A message for each of them would soon be read by nobody.
		if quiet := f.Kind == KindImage && f.Severity != Critical; !known[f.Key] && !ignored[f.Key] && !quiet {
			news.add(f.Severity, 1)
		}
		delete(known, f.Key)
		r.Told = append(r.Told, f.Key)
	}
	if !full {
		// Package findings are missing because nobody answered. They are no news when they come back.
		for _, k := range told {
			if known[k] && len(r.Told) < 2*s.lim.findings {
				r.Told = append(r.Told, k)
			}
		}
	}
	return news, nil
}

func (s *Service) tell(ctx context.Context, app core.App, news Counts) {
	var body core.Text
	switch c, h := news.Critical, news.High; {
	case c == 0 && h == 0:
		return
	case h == 0:
		body = core.Tf("New: %d urgent.", "Yeni bulunan: %d acil.", c)
	case c == 0:
		body = core.Tf("New: %d serious.", "Yeni bulunan: %d ciddi.", h)
	default:
		body = core.Tf("New: %d urgent and %d serious.", "Yeni bulunan: %d acil, %d ciddi.", c, h)
	}
	if _, err := s.st.App(ctx, app.ID); err != nil {
		return // deleted while it was scanned
	}
	s.o.Notify.Notify(ctx, core.Event{
		Kind: core.EventScanFound, Severity: core.SeverityWarning, AppID: app.ID, Link: "/apps/" + app.ID + "/scan",
		Title: core.Tf("%s: the security scan found something", "%s: güvenlik taraması bir şey buldu", app.Name),
		Body:  join(body, core.T("Open the security scan of the app to see what to do.", "Ne yapacağınızı görmek için uygulamanın güvenlik taramasını açın.")),
	})
}
