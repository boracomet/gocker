package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// scanView is the part of a scan we show; the panel and scan.Dir use the same names.
type scanView struct {
	Status     string      `json:"status"`
	Error      core.Text   `json:"error"`
	CommitSHA  string      `json:"commitSha"`
	Online     bool        `json:"online"`
	FinishedAt int64       `json:"finishedAt"`
	Files      int         `json:"files"`
	Packages   int         `json:"packages"`
	Counts     counts      `json:"counts"`
	Notes      []core.Text `json:"notes"`
	Findings   []finding   `json:"findings"`
}

// counts holds every finding that is not ignored; the list itself can be shorter.
type counts struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
}

type finding struct {
	Severity string    `json:"severity"`
	Title    core.Text `json:"title"`
	Detail   core.Text `json:"detail"`
	Fix      core.Text `json:"fix"`
	File     string    `json:"file"`
	Line     int       `json:"line"`
	Package  string    `json:"package"`
	Version  string    `json:"version"`
	FixedIn  string    `json:"fixedIn"`
	Advisory string    `json:"advisory"`
	Link     string    `json:"link"`
	Ignored  bool      `json:"ignored"`
}

// empty reports a result that says nothing: no file was read. It must never look like good news.
func (v scanView) empty() bool { return v.Files+v.Packages+len(v.Findings) == 0 }

// failed reports whether a build has to stop here.
func (v scanView) failed() bool { return v.empty() || v.Counts.Critical+v.Counts.High > 0 }

var severities = []string{"critical", "high", "medium", "low"}

func (s *session) scan(ctx context.Context, in input) error {
	if in.has("app") {
		if len(in.words) > 0 || in.has("online") {
			return misused("--app shows the panel's scan and takes no folder and no --online.", "--app panelin taramasını gösterir; klasör ya da --online almaz.")
		}
		return s.scanOfApp(ctx, in)
	}
	dir := "."
	if len(in.words) == 1 {
		dir = in.words[0]
	}
	if at, err := os.Stat(dir); err != nil || !at.IsDir() {
		return problem("no_folder", "There is no folder called %s.", "%s adında bir klasör yok.", word(dir))
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return problem("no_folder", "The folder you are in no longer exists.", "Bulunduğunuz klasör artık yok.").With(err)
	}
	s.note(core.Tf("Scanning %s …", "%s taranıyor …", word(dir)))
	raw, err := scanDir(ctx, dir, in.has("online"))
	if err != nil {
		var known *core.Error
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.As(err, &known):
			return err
		}
		return problem("scan_failed", "The scan could not finish. Check that you may read this folder and try again.", "Tarama tamamlanamadı. Bu klasörü okuma izniniz olduğunu kontrol edip yeniden deneyin.").With(err)
	}
	var v scanView
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	if in.has("json") {
		if err := s.writeJSON(raw); err != nil {
			return err
		}
	} else {
		s.showScan(v, core.T("Add --online to ask osv.dev about them.", "osv.dev'e sormak için --online ekleyin."))
	}
	if v.failed() {
		return &ExitError{exitFailed}
	}
	return nil
}

func (s *session) scanOfApp(ctx context.Context, in input) error {
	app, err := s.findApp(ctx, in.options["app"])
	if err != nil {
		return err
	}
	var v scanView
	raw, err := s.panel.get(ctx, appPath(app)+"/scan", &v)
	if err != nil {
		return err
	}
	if in.has("json") {
		err = s.writeJSON(raw)
	} else {
		s.showLastScan(v)
	}
	if err == nil && v.Status != "unsupported" && v.Status != "never" && (v.Status == "failed" || v.failed()) {
		return &ExitError{exitFailed}
	}
	return err
}

// showLastScan prints what the panel knows about an app. While a scan runs and after one that failed, that is the
// result of the one before it, if there was one.
func (s *session) showLastScan(v scanView) {
	switch v.Status {
	case "unsupported":
		s.say(core.T("Only apps made from your own code can be scanned.", "Yalnızca kendi kodunuzdan oluşturulan uygulamalar taranabilir."))
		return
	case "never":
		s.say(core.T("This app was not scanned yet. Start a scan on its page in the panel.", "Bu uygulama henüz taranmadı. Panelde uygulamanın sayfasından bir tarama başlatın."))
		return
	case "running":
		if v.empty() {
			s.say(core.T("The first scan of this app is still running. Look again in a moment.", "Bu uygulamanın ilk taraması hâlâ sürüyor. Birazdan yeniden bakın."))
			return
		}
		s.note(core.T("A new scan is running. This is the result of the one before it.", "Yeni bir tarama sürüyor. Bu, bir öncekinin sonucudur."))
	case "failed":
		s.warn(core.T("The last scan could not finish.", "Son tarama tamamlanamadı."))
		if !v.Error.IsZero() {
			s.warn(v.Error)
		}
		if v.empty() {
			s.say(core.T("There is no earlier result, so nothing is known about this code.", "Daha eski bir sonuç yok, bu yüzden bu kod hakkında bir şey bilinmiyor."))
			return
		}
		s.note(core.T("This is the result of the one before it.", "Bu, bir öncekinin sonucudur."))
		v.FinishedAt = 0 // the time of the attempt that failed
	}
	about := v.CommitSHA[:min(7, len(v.CommitSHA))]
	if v.FinishedAt > 0 {
		about = when(v.FinishedAt) + " " + about
	}
	if about = strings.TrimSpace(about); about != "" {
		s.put(s.out, faint, about)
	}
	s.showScan(v, core.T("An administrator can allow this on the security page of the panel.", "Bir yönetici buna panelin güvenlik sayfasından izin verebilir."))
}

// showScan prints a result. toAllow says how to let osv.dev be asked about the packages.
func (s *session) showScan(v scanView, toAllow core.Text) {
	open := slices.DeleteFunc(slices.Clone(v.Findings), func(f finding) bool { return f.Ignored })
	rank := func(f finding) int { // an unknown severity comes first: better to look at it
		return slices.Index(severities, f.Severity)
	}
	slices.SortStableFunc(open, func(a, b finding) int { return rank(a) - rank(b) })
	for _, f := range open {
		name, style := s.severity(f.Severity)
		s.write(s.out, s.out.paint(style, name+":")+" "+s.out.paint(bold, word(f.Title.In(s.locale))))
		if place := f.place(); place != "" {
			s.detailLine(place)
		}
		if f.Package != "" {
			line := word(f.Package + " " + f.Version)
			if f.FixedIn != "" {
				line += " → " + word(f.FixedIn)
			}
			s.detailLine(line)
		}
		s.indented(f.Detail.In(s.locale))
		s.indented(f.Fix.In(s.locale))
		if f.Link != "" {
			s.detailLine(word(f.Link))
		}
		s.write(s.out, "")
	}
	for _, n := range v.Notes {
		s.note(n)
	}
	if v.empty() {
		s.warn(core.T("No file was looked at, so this says nothing about the code. Check the folder and its .gitignore file.", "Hiçbir dosyaya bakılmadı, bu yüzden kod hakkında bir şey söylenemez. Klasörü ve içindeki .gitignore dosyasını kontrol edin."))
		return
	}
	if v.Packages > 0 && !v.Online {
		s.note(core.T("Packages were not compared with the list of known holes. "+toAllow.EN, "Paketler bilinen açıklar listesiyle karşılaştırılmadı. "+toAllow.TR))
	}
	looked := fmt.Sprintf(s.text("%d files, %d packages", "%d dosya, %d paket"), v.Files, v.Packages)
	if len(open) == 0 {
		s.good(core.Tf("Nothing found (%s).", "Bir şey bulunmadı (%s).", looked))
		return
	}
	var found []string
	for i, n := range []int{v.Counts.Critical, v.Counts.High, v.Counts.Medium, v.Counts.Low} {
		if n > 0 {
			name, _ := s.severity(severities[i])
			found = append(found, fmt.Sprintf("%s: %d", name, n))
		}
	}
	s.put(s.out, bold, strings.Join(found, " · ")+" ("+looked+")")
}

func (s *session) detailLine(text string) { s.put(s.out, faint, "  "+text) }

func (f finding) place() string {
	if f.File == "" || f.Line == 0 {
		return word(f.File)
	}
	return fmt.Sprintf("%s:%d", word(f.File), f.Line)
}

// severity uses the words of the panel.
func (s *session) severity(level string) (name, style string) {
	switch level {
	case "critical":
		return s.text("Urgent", "Acil"), red
	case "high":
		return s.text("Serious", "Ciddi"), red
	case "medium":
		return s.text("Medium", "Orta"), yellow
	case "low":
		return s.text("Minor", "Küçük"), faint
	}
	return word(level), ""
}
