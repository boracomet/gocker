package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Nobody knows whether a backup is good before somebody has opened it. A trial does that in time: it reads the backup the
// way a restore does, but away from everything that is in use. The panel's database is opened beside the real one, and
// what a database wrote out goes into an empty copy of its app that has no network and is deleted afterwards.

const (
	settingTried = "backup.tried"         // when the schedule last tried a backup, by target
	tryEvery     = (7*24 - 6) * time.Hour // the schedule is not always on time to the minute
	copyEvery    = 30 * 24 * time.Hour    // the same for the copies in a storage, which cost a download
)

// trial is how it went.
type trial struct {
	At   int64     `json:"at"`
	OK   bool      `json:"ok"`
	Bad  bool      `json:"bad,omitempty"` // the backup is the problem, and not what was needed to try it
	Text core.Text `json:"text"`
}

func (t trial) JSON() string {
	if t.At == 0 {
		return ""
	}
	raw, _ := json.Marshal(t)
	return string(raw)
}

// seen is a trial for the person who asks, nil when there was none.
func (t trial) seen(p *core.Principal) *tried {
	if t.At == 0 {
		return nil
	}
	return &tried{t.At, t.OK, t.Bad, t.Text.In(p.Locale)}
}

// sparer is a Deployer that can describe the live version of an app.
type sparer interface {
	Spare(ctx context.Context, app core.App) (core.InstanceSpec, error)
}

var (
	errBroken = core.Conflict("backup_broken", core.T(
		"This backup is damaged and could not be put back. Make a new one now.",
		"Bu yedek bozulmuş, geri yüklenemezdi. Şimdi yeni bir yedek alın."))
	errRefused = core.Conflict("backup_refused", core.T(
		"The database did not take this backup, so it could not be put back. Make a new one now; the details are in Gocker's log.",
		"Veritabanı bu yedeği kabul etmedi, yani geri yüklenemezdi. Şimdi yeni bir yedek alın; ayrıntılar Gocker günlüğünde."))
	errNotAwake = core.Unavailable("trial_not_started", core.T(
		"The copy of the database for the trial did not start in time. This says nothing about the backup.",
		"Deneme için açılan veritabanı kopyası zamanında başlamadı. Bu, yedeğin kötü olduğu anlamına gelmez."))
	errNoTrial = core.Unavailable("trial_failed", core.T(
		"The backup could not be tried. This says nothing about the backup; the details are in Gocker's log.",
		"Yedek denenemedi. Bu, yedeğin kötü olduğu anlamına gelmez; ayrıntılar Gocker günlüğünde."))

	textFilesRead = core.T(
		"Every file in it can be read. Whether the app is happy with them only shows after a restore.",
		"İçindeki bütün dosyalar okunuyor. Uygulamanın onlarla çalışıp çalışmadığı ancak geri yükleyince görülür.")
	textDumpRead = core.T(
		"The file is complete. No database could read it, because the app is not there any more.",
		"Dosya eksiksiz. Uygulama artık olmadığı için bir veritabanında denenemedi.")
	textDumpLoaded = core.T("A database read all of it.", "Bir veritabanı hepsini okudu.")
)

// prove opens a backup and tells what was in it.
func (s *Service) prove(ctx context.Context, r record, app core.App) (core.Text, error) {
	f, err := s.openBackup(r)
	if err != nil {
		return core.Text{}, err
	}
	defer f.Close()
	sum, _, err := sumOf(ctx, f)
	if err != nil {
		return core.Text{}, damaged(ctx, err)
	}
	if sum != r.SHA256 {
		return core.Text{}, errDamaged.With(errors.New("the file does not match its checksum"))
	}
	if r.Kind == kindPanel {
		return s.provePanel(ctx, f, r)
	}
	m, err := unpackAgain(ctx, f, kindApp, nil, func(v manifestFile, in io.Reader) error {
		if v.Dump != "" {
			return nil // unpack compares the checksum
		}
		return checkVolume(in)
	})
	switch {
	case err != nil:
		return core.Text{}, err
	case m.App == nil:
		return core.Text{}, errDamaged.With(errors.New("the backup names no app"))
	case m.Version != dumpVersion:
		return textFilesRead, nil
	case app.CurrentID == "" || s.engineOf(ctx, app) != m.App.Engine:
		return textDumpRead, nil
	}
	return s.proveDump(ctx, f, m, app)
}

func (s *Service) provePanel(ctx context.Context, f io.ReadSeeker, r record) (core.Text, error) {
	root, err := s.openFolder()
	if err != nil {
		return core.Text{}, err
	}
	defer root.Close()
	work, clean, err := s.workFolder(root, r.ID)
	if err != nil {
		return core.Text{}, err
	}
	defer clean()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return core.Text{}, err
	}
	tmp := filepath.Join(s.folder, work)
	if _, err := s.openPanel(ctx, f, tmp); err != nil {
		return core.Text{}, damaged(ctx, err)
	}
	db, err := openDB(filepath.Join(tmp, dbName), "rw") // it belongs to us, and the check above has left it in another mode
	if err != nil {
		return core.Text{}, err
	}
	defer db.Close()
	var apps, people int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM apps), (SELECT COUNT(*) FROM users)`).Scan(&apps, &people); err != nil {
		return core.Text{}, err
	}
	return core.Tf("The panel in it opens. Apps: %d, people: %d.", "İçindeki panel açılıyor. Uygulama: %d, kişi: %d.", apps, people), nil
}

// proveDump lets a database that was only started for this read a dump.
func (s *Service) proveDump(ctx context.Context, f *os.File, m *manifest, app core.App) (core.Text, error) {
	if err := s.need(s.folder, 2*m.size()); err != nil {
		return core.Text{}, err
	}
	d, drop, err := s.spareServer(ctx, app, m.App.Engine, "")
	if err != nil {
		return core.Text{}, err
	}
	defer drop()
	if err := s.awake(ctx, d); err != nil {
		return core.Text{}, err
	}
	if err := s.load(ctx, d, f); err != nil {
		var ended *scriptError
		if errors.As(err, &ended) {
			return core.Text{}, errRefused.With(err)
		}
		return core.Text{}, damaged(ctx, err)
	}
	if d.count == "" {
		return textDumpLoaded, nil
	}
	tables := 0
	for _, part := range m.Files {
		if part.Dump == d.extra && d.extra != "" {
			continue
		}
		var out bytes.Buffer
		if err := d.run(ctx, d.count, []string{"GOCKER_DB=" + part.Dump}, nil, &atMost{&out, 100, errors.New("too much for a number")}); err != nil {
			return core.Text{}, errRefused.With(err)
		}
		n, err := strconv.Atoi(strings.TrimSpace(out.String()))
		if err != nil {
			return core.Text{}, errRefused.With(err)
		}
		tables += n
	}
	return join(textDumpLoaded, core.Tf("Tables: %d.", "Tablo: %d.", tables)), nil
}

// spareServer starts an empty copy of a database that has no network. Until drop is called it is there for us alone.
// With a command it does that instead of starting its database.
func (s *Service) spareServer(ctx context.Context, app core.App, engine, command string) (d *server, drop func(), err error) {
	drv, err := s.driver(app)
	if err != nil {
		return nil, nil, err
	}
	box, ok := drv.(interface {
		core.Execer
		core.Sandboxer
	})
	dep, known := s.o.Deployer.(sparer)
	if !ok || !known {
		return nil, nil, errNoDriver
	}
	spec, err := dep.Spare(ctx, app)
	if err != nil {
		return nil, nil, err
	}
	if command != "" {
		spec.App.RunCmd = command
	}
	id, drop, err := box.Sandbox(ctx, spec)
	if err != nil {
		return nil, nil, err
	}
	return &server{recipe: engines[engine], engine: engine, app: app, drv: box, id: id}, drop, nil
}

// awake waits until a new database takes commands. While it sets itself up it answers for a moment, ends and starts
// again, so one answer is not enough.
func (s *Service) awake(ctx context.Context, d *server) error {
	var err error
	inARow := 0
	for end := time.Now().Add(s.tm.wake); inARow < 3; {
		if err = d.run(ctx, d.ready, nil, nil, nil); err == nil {
			inARow++
		} else if inARow = 0; time.Now().After(end) {
			return errNotAwake.With(err)
		}
		if !sleep(ctx, s.tm.look) {
			return context.Cause(ctx)
		}
	}
	return nil
}

// runTrial tries a backup and writes down how it went. People are told when it did not work.
func (s *Service) runTrial(ctx context.Context, r record, app core.App) {
	text, err := s.prove(ctx, r, app)
	if ctx.Err() != nil {
		return // Gocker is stopping
	}
	if hasCode(err, errDamaged.Code) || hasCode(err, errNewerPanel.Code) {
		err = errBroken.With(err)
	}
	if err != nil {
		slog.Error("a backup did not pass its trial", "backup", r.ID, "kind", r.Kind, "app", r.AppID, "err", err)
		text = errNoTrial.Message
		if known := (*core.Error)(nil); errors.As(err, &known) {
			text = known.Message
		}
	}
	bad := hasCode(err, errBroken.Code) || hasCode(err, errRefused.Code)
	saved, serr := s.record(ctx, r.ID)
	if serr == nil {
		saved.Tried = trial{At: s.now().UnixMilli(), OK: err == nil, Bad: bad, Text: text}
		serr = s.amend(ctx, saved)
	}
	logIf("result of the trial not saved", serr, "backup", r.ID)
	if err != nil {
		s.tellTrial(ctx, r, app, bad, text)
	}
}

func (s *Service) tellTrial(ctx context.Context, r record, app core.App, bad bool, why core.Text) {
	e := core.Event{Severity: core.SeverityWarning, AppID: app.ID, Body: why}
	switch panel := r.Kind == kindPanel; {
	case bad && panel:
		e.Title = core.T("The newest backup of the panel does not work", "Panelin son yedeği çalışmıyor")
	case bad && app.Name == "": // it was deleted
		e.Title = core.T("The backup of a deleted app does not work", "Silinmiş bir uygulamanın yedeği çalışmıyor")
	case bad:
		e.Title = core.Tf("The backup of %s does not work", "%s yedeği çalışmıyor", app.Name)
	case panel:
		e.Title = core.T("The backup of the panel could not be tried", "Panel yedeği denenemedi")
	case app.Name == "":
		e.Title = core.T("The backup of a deleted app could not be tried", "Silinmiş bir uygulamanın yedeği denenemedi")
	default:
		e.Title = core.Tf("The backup of %s could not be tried", "%s yedeği denenemedi", app.Name)
	}
	s.notify(ctx, e)
}

// trialDue tells whether it is time to try the backup that was just made. That is written down before it begins: what
// takes Gocker down must not be tried again the next night.
func (s *Service) trialDue(ctx context.Context, target string, every time.Duration) bool {
	tried := map[string]int64{}
	if _, err := s.st.Setting(ctx, settingTried, &tried); err != nil {
		logIf("last trials not read", err)
		return false
	}
	now := s.now().UnixMilli()
	if at := tried[target]; at <= now && now-at < every.Milliseconds() {
		return false
	}
	for t, at := range tried {
		if now-at > (100 * 24 * time.Hour).Milliseconds() { // its app is gone or not in the schedule any more
			delete(tried, t)
		}
	}
	tried[target] = now
	if err := s.keep(ctx, settingTried, tried); err != nil {
		logIf("trial not written down", err)
		return false
	}
	return true
}
