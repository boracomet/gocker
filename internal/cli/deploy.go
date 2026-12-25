package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// deployment is one row of an app's history.
type deployment struct {
	core.Deployment
	CreatedByName string `json:"createdByName"`
	CanRollback   bool   `json:"canRollback"`
}

func (s *session) deploy(ctx context.Context, in input) error {
	commit := strings.TrimSpace(in.options["commit"])
	if in.has("commit") && commit == "" { // an unset variable in a script; the panel would take the newest one
		return misused("The commit after --commit is empty.", "--commit seçeneğinden sonraki commit boş.")
	}
	if commit != "" && len(in.words) == 2 {
		return misused("--commit takes code from a Git repository; it cannot go together with a folder.", "--commit kodu bir Git deposundan alır; bir klasörle birlikte kullanılamaz.")
	}
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	extra := func(body map[string]any) map[string]any {
		if in.has("trial") {
			body["trial"] = true
		}
		return hurried(body, in.has("anyway"))
	}
	if commit != "" && app.Source != core.SourceGit {
		return problem("no_commits", "%s does not come from a Git repository, so it has no commits. Nothing was started. Without --commit: gocker deploy %s", "%s bir Git deposundan gelmiyor, bu yüzden commit'i yok. Hiçbir şey başlatılmadı. --commit olmadan: gocker deploy %s", word(app.Name), word(app.Slug))
	}
	if n := len(commit); n >= 7 && n < 40 { // the way "gocker versions" and Git itself show them
		ds, _, _ := s.history(ctx, app) // without it the panel judges what was typed
		whole := ""
		for _, d := range ds {
			if strings.HasPrefix(d.CommitSHA, strings.ToLower(commit)) && d.CommitSHA != whole {
				if whole != "" { // two commits begin like that, so the panel says what it needs
					whole = commit
					break
				}
				whole = d.CommitSHA
			}
		}
		commit = cmp.Or(whole, commit)
	}
	if len(in.words) == 2 {
		return s.deployCode(ctx, app, in.words[1], in.has("no-wait"), extra)
	}
	if app.Source == core.SourceUpload {
		s.note(core.Tf("Publishing the code you sent before once more. To send new code: gocker deploy %s .", "Daha önce gönderdiğiniz kod yeniden yayınlanıyor. Yeni kod göndermek için: gocker deploy %s .", word(app.Slug)))
	}
	return s.publish(ctx, app, "/deploy", extra(map[string]any{"commitSha": commit}), in.has("no-wait"))
}

// hurried asks for a version to go live although none does right now. Older panels do not know the word, so it is only
// sent when somebody wants it.
func hurried(body map[string]any, anyway bool) map[string]any {
	if anyway {
		body["inFreeze"] = true
	}
	return body
}

// publish starts a deployment and follows it to its end.
func (s *session) publish(ctx context.Context, app appView, action string, body any, noWait bool) error {
	var started struct {
		Deployment core.Deployment `json:"deployment"`
	}
	if _, err := s.panel.call(ctx, http.MethodPost, appPath(app)+action, body, &started); err != nil {
		return err
	}
	if started.Deployment.ID == "" {
		return errNotGocker
	}
	return s.follow(ctx, app, started.Deployment, noWait)
}

// follow shows a deployment's log to its end.
func (s *session) follow(ctx context.Context, app appView, d core.Deployment, noWait bool) error {
	s.say(core.Tf("Version %d of %s is on its way.", "%[2]s uygulamasının %[1]d numaralı sürümü hazırlanıyor.", d.Number, word(app.Name)))
	if noWait {
		s.say(core.Tf("See how it went: gocker versions %s", "Sonucu görmek için: gocker versions %s", app.Slug))
		return nil
	}
	w := &deployWatcher{s: s, id: d.ID, last: d}
	var known *core.Error
	switch err := s.watch(ctx, w); {
	case ctx.Err() != nil:
		s.note(core.Tf(
			"You stopped watching. The deployment goes on in the panel. See how it went: gocker versions %s",
			"İzlemeyi bıraktınız. Yayına alma panelde sürüyor. Sonucu görmek için: gocker versions %s", app.Slug))
		return &ExitError{exitFailed} // a script must not take this for a success
	case errors.As(err, &known) && (known.Status >= 400 && known.Status < 500 || s.out.err != nil): // we know the reason
		s.warn(known.Message)
		if known.Status != http.StatusNotFound { // else the app was deleted, and its deployment with it
			s.note(core.T("The deployment itself goes on in the panel.", "Yayına alma panelde sürüyor."))
		}
		return &ExitError{exitFailed}
	case err != nil:
		return problem("lost", "We lost the connection to the panel. The deployment goes on without us. See how it went: gocker versions %s", "Panelle bağlantımız koptu. Yayına alma biz olmadan sürüyor. Sonucu görmek için: gocker versions %s", word(app.Slug)).With(err)
	}
	return s.outcome(ctx, app, w.last)
}

// outcome says how a deployment ended.
func (s *session) outcome(ctx context.Context, app appView, d core.Deployment) error {
	name := word(app.Name)
	var now struct {
		Item appView `json:"item"`
	}
	_, err := s.panel.get(ctx, appPath(app), &now)
	known := err == nil && now.Item.ID == app.ID
	switch d.Status {
	case core.DeployLive, core.DeployReplaced: // replaced: it was live and a newer one already followed
		s.good(core.Tf("Version %d of %s is live.", "%[2]s uygulamasının %[1]d numaralı sürümü yayında.", d.Number, name))
		if known && now.Item.URL != "" {
			s.put(s.out, "", word(now.Item.URL))
		}
		return nil
	case core.DeployTrial:
		s.good(core.Tf("Version %d of %s runs beside the live one. Who gets it: gocker trial %s", "%[2]s uygulamasının %[1]d numaralı sürümü yayındakinin yanında çalışıyor. Kimlerin gördüğü: gocker trial %[3]s", d.Number, name, word(app.Slug)))
		return nil
	case core.DeployWaiting:
		s.good(core.Tf("Version %d of %s is ready.", "%[2]s uygulamasının %[1]d numaralı sürümü hazır.", d.Number, name))
		if d.WaitsFor == core.WaitsForApproval {
			s.say(core.Tf("It goes live when somebody who manages the app agrees: gocker approve %s", "Uygulamayı yöneten biri onaylayınca yayına girer: gocker approve %s", word(app.Slug)))
		} else if known && now.Item.Waiting != nil {
			s.say(core.Tf("It goes live by itself on %s.", "%s tarihinde kendiliğinden yayına girer.", when(now.Item.Waiting.Until)))
		}
		return nil
	case core.DeploySkipped:
		s.say(core.Tf("Version %d of %s was not needed. What is live stays.", "%[2]s uygulamasının %[1]d numaralı sürümü gerekmedi. Yayındaki sürüm kalıyor.", d.Number, name))
		return nil
	case core.DeployCanceled:
		s.warn(core.Tf("Version %d of %s was canceled.", "%[2]s uygulamasının %[1]d numaralı sürümü iptal edildi.", d.Number, name))
	case core.DeploySuperseded:
		s.warn(core.Tf("Version %d of %s was skipped because a newer one was asked for.", "%[2]s uygulamasının %[1]d numaralı sürümü, yenisi istendiği için atlandı.", d.Number, name))
	default:
		s.warn(core.Tf("Version %d of %s did not go live.", "%[2]s uygulamasının %[1]d numaralı sürümü yayına giremedi.", d.Number, name))
		if !d.Error.IsZero() {
			s.warn(d.Error)
		}
	}
	if known && now.Item.Current != nil && now.Item.Current.ID != d.ID && now.Item.State == "running" {
		s.say(core.Tf("Version %d is still live.", "%d numaralı sürüm hâlâ yayında.", now.Item.Current.Number))
	}
	return &ExitError{exitFailed}
}

// deployWatcher prints a deployment's log. The panel sends all lines from the start on every connection,
// so counting them is enough to print none twice.
type deployWatcher struct {
	s             *session
	id            string
	seen, printed int // lines of this connection, and of all
	last          core.Deployment
}

func (w *deployWatcher) path() string {
	w.seen = 0
	return "/deployments/" + url.PathEscape(w.id) + "/stream"
}

func (w *deployWatcher) pause(bool) {}

func (w *deployWatcher) event(e event) (news, done bool) {
	switch e.name {
	case "log":
		if w.seen++; w.seen > w.printed {
			w.printed++
			w.s.logLine(e.data)
			return true, false
		}
	case "status":
		var d core.Deployment
		if json.Unmarshal(e.data, &d) == nil && d.ID == w.id {
			news = d.Status != w.last.Status
			w.last = d
			return news, false
		}
	case "end":
		return true, true
	}
	return false, false
}

// logLine prints one line of a log. Only its colours survive, and only on a terminal that shows them.
func (s *session) logLine(data []byte) {
	var l struct {
		Line string `json:"line"`
	}
	if json.Unmarshal(data, &l) == nil {
		s.write(s.out, clean(strings.ReplaceAll(l.Line, "\n", " "), s.out.colour))
	}
}

// approve lets a version go live that waits for somebody to agree, or for the end of a time without versions.
func (s *session) approve(ctx context.Context, in input) error {
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	if app.Waiting == nil {
		return problem("none_waiting", "No version of %s waits. See all of them: gocker versions %s", "%s uygulamasının bekleyen bir sürümü yok. Hepsini görmek için: gocker versions %s", word(app.Name), word(app.Slug))
	}
	var done struct {
		Deployment core.Deployment `json:"deployment"`
	}
	path := "/deployments/" + url.PathEscape(app.Waiting.Deployment.ID) + "/approve"
	if _, err := s.panel.call(ctx, http.MethodPost, path, map[string]bool{"now": in.has("anyway")}, &done); err != nil {
		return err
	}
	d := done.Deployment
	if d.ID == "" {
		return errNotGocker
	}
	if d.Status == core.DeployWaiting {
		s.good(core.Tf("Approved. Version %d goes live by itself on %s. At once: gocker approve %s --anyway", "Onaylandı. %d numaralı sürüm %s tarihinde kendiliğinden yayına girer. Hemen yayınlamak için: gocker approve %s --anyway", d.Number, when(app.Waiting.Until), word(app.Slug)))
		return nil
	}
	return s.follow(ctx, app, d, in.has("no-wait"))
}

func (s *session) history(ctx context.Context, app appView) ([]deployment, []byte, error) {
	var list struct {
		Items []deployment `json:"items"`
	}
	raw, err := s.panel.get(ctx, appPath(app)+"/deployments?limit=200", &list)
	return newest(list.Items), raw, err
}

func (s *session) versions(ctx context.Context, in input) error {
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	ds, raw, err := s.history(ctx, app)
	if err != nil {
		return err
	}
	if in.has("json") {
		return s.writeJSON(raw)
	}
	if len(ds) == 0 {
		s.say(core.Tf("There is no version yet. Create the first one: gocker deploy %s", "Henüz bir sürüm yok. İlkini oluşturun: gocker deploy %s", app.Slug))
		return nil
	}
	rows := make([][]cell, 0, len(ds))
	canGoBack := false
	for _, d := range ds {
		status, style := s.statusName(d.Status)
		back := ""
		if d.CanRollback {
			back, canGoBack = s.text("yes", "evet"), true
		}
		rows = append(rows, []cell{
			{strconv.Itoa(d.Number), bold}, {status, style}, {when(d.CreatedAt), ""}, {d.CommitSHA[:min(7, len(d.CommitSHA))], ""},
			{back, ""}, {short(word(d.CreatedByName), 24), ""}, {short(word(d.CommitMessage), 60), ""},
		})
	}
	s.table([]string{
		s.text("NUMBER", "NUMARA"), s.text("STATUS", "DURUM"), s.text("CREATED", "TARİH"), s.text("COMMIT", "COMMIT"),
		s.text("CAN GO BACK", "DÖNÜLEBİLİR"), s.text("BY", "KİM"), s.text("MESSAGE", "MESAJ"),
	}, rows)
	if canGoBack {
		s.note(core.Tf("Go back with: gocker rollback %s <number>", "Geri dönmek için: gocker rollback %s <numara>", app.Slug))
	}
	return nil
}

func when(ms int64) string {
	if ms == 0 {
		return "-"
	}
	return time.UnixMilli(ms).Format("2006-01-02 15:04")
}

// statusName uses the words of the panel.
func (s *session) statusName(status string) (name, style string) {
	switch status {
	case core.DeployQueued:
		return s.text("Waiting", "Sırada"), yellow
	case core.DeployBuilding:
		return s.text("Building", "Hazırlanıyor"), yellow
	case core.DeployStarting:
		return s.text("Starting", "Başlatılıyor"), yellow
	case core.DeployWaiting:
		return s.text("Waits to go live", "Yayına girmeyi bekliyor"), yellow
	case core.DeployLive:
		return s.text("Live", "Yayında"), green
	case core.DeployTrial:
		return s.text("On trial", "Deneniyor"), green
	case core.DeployReplaced:
		return s.text("Earlier version", "Önceki sürüm"), ""
	case core.DeployFailed:
		return s.text("Failed", "Başarısız"), red
	case core.DeployCanceled:
		return s.text("Canceled", "İptal edildi"), faint
	case core.DeploySuperseded:
		return s.text("Skipped for a newer one", "Yenisi geldiği için atlandı"), faint
	case core.DeploySkipped:
		return s.text("Not needed", "Gerekmedi"), faint
	}
	return status, ""
}

// numberAt reads the number of a version, 0 when none was given.
func numberAt(words []string, i int) (int, error) {
	if len(words) <= i {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(words[i], "#"))
	if err != nil || n < 1 {
		return 0, misused("The version is a number, for example 12.", "Sürüm bir sayıdır, örneğin 12.")
	}
	return n, nil
}

// promote takes a version from one app to another one.
func (s *session) promote(ctx context.Context, in input) error {
	number, err := numberAt(in.words, 2)
	if err != nil {
		return err
	}
	from, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	to, err := s.findApp(ctx, in.words[1])
	if err != nil {
		return err
	}
	ds, _, err := s.history(ctx, from)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ds, func(d deployment) bool {
		return number == 0 && d.ID == from.CurrentID || number > 0 && d.Number == number
	})
	if i < 0 {
		if number == 0 {
			return problem("not_live", "No version of %s is live.", "%s uygulamasının yayında bir sürümü yok.", word(from.Name))
		}
		return problem("no_version", "There is no version %d. See them all: gocker versions %s", "%d numaralı bir sürüm yok. Hepsini görün: gocker versions %s", number, word(from.Slug))
	}
	var targets struct {
		Items []struct {
			ID      string   `json:"id"`
			Differs []string `json:"differs"`
		} `json:"items"`
	}
	if _, err := s.panel.get(ctx, appPath(from)+"/targets", &targets); err != nil {
		return err
	}
	for _, t := range targets.Items {
		if t.ID == to.ID && len(t.Differs) > 0 {
			s.note(core.Tf("These variables have another value in %s: %s. What was written into this version while it was built stays as it is.",
				"%s uygulamasında şu değişkenlerin başka bir değeri var: %s. Bu sürüm hazırlanırken içine yazılanlar olduğu gibi kalır.", to.Slug, word(strings.Join(t.Differs, ", "))))
		}
	}
	s.say(core.Tf("Version %d of %s goes to %s, unchanged.", "%[2]s uygulamasının %[1]d numaralı sürümü değiştirilmeden %[3]s uygulamasına gidiyor.", ds[i].Number, from.Slug, to.Slug))
	return s.publish(ctx, to, "/promote", map[string]string{"deploymentId": ds[i].ID}, in.has("no-wait"))
}

func (s *session) rollback(ctx context.Context, in input) error {
	number, err := numberAt(in.words, 1)
	if err != nil {
		return err
	}
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	ds, _, err := s.history(ctx, app)
	if err != nil {
		return err
	}
	to, err := target(app, ds, number)
	if err != nil {
		return err
	}
	about := word(to.CommitSHA[:min(7, len(to.CommitSHA))] + " " + short(word(to.CommitMessage), 60))
	if about != "" {
		about = " (" + about + ")"
	}
	s.say(core.Tf("Going back to version %d%s.", "%d numaralı sürüme dönülüyor%s.", to.Number, about))
	return s.publish(ctx, app, "/rollback", map[string]string{"deploymentId": to.ID}, in.has("no-wait"))
}

// target picks the version to go back to; number 0 means the newest earlier one that is still kept.
func target(app appView, ds []deployment, number int) (deployment, error) {
	if number > 0 {
		for _, d := range ds {
			switch {
			case d.Number != number:
			case d.ID == app.CurrentID:
				return d, problem("already_live", "Version %d is live already.", "%d numaralı sürüm zaten yayında.", number)
			case !d.CanRollback:
				return d, problem("not_kept",
					"We cannot go back to version %d: it never went live or is no longer kept. See which ones can be used: gocker versions %s",
					"%d numaralı sürüme dönülemez: hiç yayına girmedi ya da artık saklanmıyor. Hangilerine dönülebileceğini görün: gocker versions %s", number, word(app.Slug))
			default:
				return d, nil
			}
		}
		return deployment{}, problem("no_version", "There is no version %d. See them all: gocker versions %s", "%d numaralı bir sürüm yok. Hepsini görün: gocker versions %s", number, word(app.Slug))
	}
	if live := app.Current; live != nil {
		// After a rollback the live version is a copy of an older one. Earlier means earlier than that one,
		// so going back twice does not return to the version somebody just left.
		from := live.Number
		if live.Trigger == core.TriggerRollback {
			for _, d := range ds {
				if d.Artifact == live.Artifact {
					from = min(from, d.Number)
				}
			}
		}
		for _, d := range ds {
			if d.Number < from && d.CanRollback && d.Artifact != live.Artifact {
				return d, nil
			}
		}
	}
	return deployment{}, problem("no_earlier", "There is no earlier version of %s to go back to.", "%s uygulamasının dönülebilecek daha eski bir sürümü yok.", word(app.Name))
}
