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

// scanApp scans one app and saves how it ended.
func (s *Service) scanApp(ctx context.Context, id string) {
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
	} else if app.CurrentID != "" {
		d, err := s.st.Deployment(ctx, app.CurrentID)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			s.fail(ctx, id, nil, err)
			return
		}
		sha = d.CommitSHA
	}
	limited, stop := context.WithTimeout(ctx, s.tm.longest)
	defer stop()
	r, err := s.checkoutAndScan(limited, app, &sha)
	if ctx.Err() != nil {
		return // Gocker is stopping; the next start says so
	}
	if err != nil {
		if limited.Err() != nil {
			err = errTooLong.With(err)
		}
		s.fail(ctx, id, &sha, err)
		return
	}
	s.finish(ctx, app, sha, r)
}

func (s *Service) checkoutAndScan(ctx context.Context, app core.App, sha *string) (result, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return result{}, err
	}
	dir := filepath.Join(s.o.DataDir, workDir, workName+core.NewSecret(10))
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return result{}, err
	}
	defer remove(dir)
	var c core.Commit
	if app.Source == core.SourceUpload {
		c, err = s.o.Code.Unpack(ctx, app.ID, dir, io.Discard)
	} else {
		c, err = s.o.Source.Checkout(ctx, app.RepoID, app.Branch, *sha, dir, io.Discard)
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
	in := options{prefix: strings.Trim(path.Clean("/"+strings.ReplaceAll(app.RootDir, `\`, "/")), "/"), committed: true, lim: s.lim}
	if set.Online {
		in.osv = s.osv
	}
	return scanDir(ctx, from, in)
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
	Base      []core.Text `json:"base"`      // the notes that have nothing to do with osv.dev
	Told      []string    `json:"told"`      // keys of the serious findings people know about
	Pkgs      []pkg       `json:"pkgs"`      // to ask again without the code
}

func (s *Service) finish(ctx context.Context, app core.App, sha string, r result) {
	old, err := s.report(ctx, app.ID)
	if err != nil {
		s.fail(ctx, app.ID, &sha, err)
		return
	}
	now := saved{Report: r.Report, Commit: sha, Base: r.base, Pkgs: r.pkgs}
	if r.Online && r.full {
		now.CheckedAt = core.Now()
	}
	news, err := s.compare(ctx, app.ID, old.Told, &now, r.full)
	if err == nil {
		err = s.markDone(ctx, app.ID, now)
	}
	if err != nil {
		s.fail(ctx, app.ID, &sha, err)
		return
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
	a, err := s.osv.lookup(limited, r.Pkgs)
	if err != nil || a.missed > 0 {
		return // the earlier answer stays until there is a complete new one; lookup wrote the reason to the log
	}
	list := append(slices.DeleteFunc(r.Findings, func(f Finding) bool { return f.Kind == KindPackage }), a.findings(r.Pkgs)...)
	r.Online, r.CheckedAt, r.Notes = true, core.Now(), r.Base
	r.setFindings(list, s.lim.findings)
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
		if !known[f.Key] && !ignored[f.Key] {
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
		body = core.Tf("New in the code: %d urgent.", "Kodda yeni bulunan: %d acil.", c)
	case c == 0:
		body = core.Tf("New in the code: %d serious.", "Kodda yeni bulunan: %d ciddi.", h)
	default:
		body = core.Tf("New in the code: %d urgent and %d serious.", "Kodda yeni bulunan: %d acil, %d ciddi.", c, h)
	}
	if _, err := s.st.App(ctx, app.ID); err != nil {
		return // deleted while it was scanned
	}
	s.o.Notify.Notify(ctx, core.Event{
		Kind: core.EventScanFound, Severity: core.SeverityWarning, AppID: app.ID, Link: "/apps/" + app.ID + "/scan",
		Title: core.Tf("%s: the code scan found something", "%s: kod taraması bir şey buldu", app.Name),
		Body:  join(body, core.T("Open the code scan of the app to see what to do.", "Ne yapacağınızı görmek için uygulamanın kod taramasını açın.")),
	})
}
