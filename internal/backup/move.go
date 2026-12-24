package backup

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// The panel can go to another computer. Everything it needs there goes into one encrypted file: its own backup and the
// data of the apps that run beside it. Those apps stand still from the moment their data is read, so nothing that
// somebody writes meanwhile is lost; they start again when the move is called off, and also when Gocker starts again.
// Apps on other servers are not touched: the new panel finds them there.

// leaving is a move that was begun here. All of it is guarded by Service.mu.
type leaving struct {
	step     string // "stop", "data", "pack", "ready"
	app      string // whose turn it is
	part, of int
	pack     *sealed
	since    int64
	resting  bool // the other computer takes over, so nothing starts again here
	cancel   context.CancelFunc
}

var (
	textForMove = core.T("Made for the move to another computer.", "Başka bir bilgisayara taşınmak için alındı.")

	errNoMove = core.Conflict("no_move", core.T(
		"There is no file for the move. Prepare it first.",
		"Taşıma dosyası yok. Önce dosyayı hazırlayın."))
	errWrongMovePassword = core.Bad("passphrase", "wrong_passphrase", core.T(
		"The password does not fit this file, or the file is damaged. It is the password you chose on the old computer for the move.",
		"Parola bu dosyaya uymuyor ya da dosya bozulmuş. Gereken parola, eski bilgisayarda taşıma için seçtiğiniz paroladır."))
)

func shortPassphrase() error {
	return core.Bad("passphrase", "short_passphrase", core.Tf("Use at least %d characters.", "En az %d karakter kullanın.", minPassphrase))
}

func (s *Service) moveRoutes(open, api *gin.RouterGroup) {
	g := api.Group("/move", httpx.Need(core.CapAll)) // the file holds every secret
	g.GET("", s.getMove)
	g.POST("", s.o.Person, s.postMove)
	g.GET("/file", s.o.Person, s.moveFile)
	g.DELETE("", s.deleteMove)
	g.POST("/rest", s.o.Person, s.postRest)
	g.POST("/arrival", s.retryArrival)
	g.DELETE("/arrival", s.hideArrival)
	open.GET("/setup/move", s.getArrival)
	open.POST("/setup/move", s.takeArrival)
	open.POST("/setup/move/open", s.openArrival)
}

// stays tells that an app belongs to a project that was there before Gocker. Its files are not ours to take along.
func stays(a core.App) bool { return a.Compose.Project != "" }

// ours lists the apps of this machine that go along, databases last, and the names of those that stay.
func (s *Service) ours(ctx context.Context) (go_ []core.App, stay []string, far []core.App, err error) {
	all, err := s.st.Apps(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, a := range all {
		switch {
		case a.ServerID != "":
			far = append(far, a)
		case stays(a):
			stay = append(stay, a.Name)
		default:
			go_ = append(go_, a)
		}
	}
	slices.SortStableFunc(go_, func(a, b core.App) int { return rank(a) - rank(b) })
	return go_, stay, far, nil
}

func rank(a core.App) int {
	if engines[a.TemplateID].dump != nil || a.Source == core.SourceTemplate {
		return 1 // others write to it until they are stopped
	}
	return 0
}

func (s *Service) getMove(c *gin.Context) {
	ctx := c.Request.Context()
	move, stay, far, err := s.ours(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	names := make([]string, len(move))
	for i, a := range move {
		names[i] = a.Name
	}
	out := gin.H{"step": "", "apps": names, "stay": append([]string{}, stay...), "far": len(far), "possible": s.o.Again != nil}
	s.mu.Lock()
	if l := s.leaving; l != nil {
		out["step"], out["app"], out["part"], out["of"], out["since"] = l.step, l.app, l.part, l.of, l.since
		if l.pack != nil {
			out["size"] = l.pack.size()
		}
	}
	if !s.moveProblem.IsZero() {
		out["problem"] = s.moveProblem.In(httpx.User(c).Locale)
	}
	s.mu.Unlock()
	if a, there, err := s.arrival(ctx); err != nil {
		httpx.Fail(c, err)
		return
	} else if there {
		out["arrival"] = s.arrivalView(ctx, a, httpx.User(c).Locale)
	}
	httpx.OK(c, out)
}

func (s *Service) postMove(c *gin.Context) {
	var in struct {
		Passphrase string `json:"passphrase"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if len([]rune(in.Passphrase)) < minPassphrase {
		httpx.Fail(c, shortPassphrase())
		return
	}
	if s.o.Again == nil || s.o.Deployer == nil {
		httpx.Fail(c, errNoDriver)
		return
	}
	if err := s.allThere(c.Request.Context()); err != nil {
		httpx.Fail(c, err)
		return
	}
	if !s.tryTake() {
		httpx.Fail(c, errBusy)
		return
	}
	p := httpx.User(c)
	ctx, cancel := context.WithCancel(s.base)
	l := &leaving{step: "stop", since: core.Now(), cancel: cancel}
	s.mu.Lock()
	s.leaving, s.moveProblem = l, core.Text{}
	s.mu.Unlock()
	if !s.launch(func(context.Context) { s.leave(ctx, l, in.Passphrase, p.UserID) }) {
		cancel()
		s.give()
		httpx.Fail(c, errClosing)
		return
	}
	s.audit(c.Request.Context(), p, "panel.move", "", nil)
	httpx.OK(c, nil)
}

// allThere says no before anything stops when Docker does not answer: without it nothing can be stopped or copied.
func (s *Service) allThere(ctx context.Context) error {
	apps, _, _, err := s.ours(ctx)
	if err != nil {
		return err
	}
	asked := map[string]bool{}
	for _, a := range apps {
		place := a.Place()
		if asked[place] {
			continue
		}
		if a.CurrentID == "" && a.Driver != core.DriverCompose { // nothing to stop, but perhaps data to copy
			if vols, err := s.st.Volumes(ctx, a.ID); err != nil {
				return err
			} else if len(vols) == 0 {
				continue
			}
		}
		asked[place] = true
		d := s.o.Drivers.Get(place)
		if d == nil {
			return errNoDriver
		}
		if st := d.Status(ctx); !st.Available {
			return core.Unavailable("containers_unavailable", core.Join(" ", core.T("The apps on this computer cannot be packed now.", "Bu bilgisayardaki uygulamalar şu an paketlenemiyor."), st.Problem, st.Fix))
		}
	}
	return nil
}

// leave does everything for a move and then waits until somebody calls it off or puts this panel to rest.
func (s *Service) leave(ctx context.Context, l *leaving, passphrase, userID string) {
	defer s.give()
	defer l.cancel()
	var still []*pause
	var free []func()
	clean, err := s.packMove(ctx, l, passphrase, userID, &still, &free)
	if err == nil {
		s.moving(l, "ready", "", 0, 0)
		<-ctx.Done()
	}
	s.mu.Lock()
	resting := l.resting
	s.mu.Unlock()
	clean()
	if !resting && s.base.Err() == nil { // otherwise the next start of Gocker brings the apps back
		for _, f := range free {
			f()
		}
		slices.Reverse(still) // databases first
		var down error
		for _, p := range still {
			down = errors.Join(down, s.resume(ctx, p))
		}
		if down != nil {
			err = explain(errors.Join(err, down), textNotBack)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leaving = nil
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("the move was not prepared", "err", err)
		s.moveProblem = messageOf(err)
	}
}

func (s *Service) moving(l *leaving, step, app string, part, of int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l.step, l.app, l.part, l.of = step, app, part, of
}

// packMove stops the apps and writes the file. Whatever was stopped is in still, also when it fails.
func (s *Service) packMove(ctx context.Context, l *leaving, passphrase, userID string, still *[]*pause, free *[]func()) (clean func(), err error) {
	clean = func() {}
	apps, _, far, err := s.ours(ctx)
	if err != nil {
		return clean, err
	}
	root, err := s.openFolder()
	if err != nil {
		return clean, err
	}
	defer root.Close()
	name, drop, err := s.workFolder(root, core.NewID("mov"))
	if err != nil {
		return clean, err
	}
	clean = drop
	work := filepath.Join(s.folder, name)

	if h, ok := s.o.Deployer.(holder); ok { // a new version that the other panel knows nothing about would be lost
		for _, a := range far {
			*free = append(*free, h.Hold(a.ID))
		}
	}
	m := newManifest(kindMove, s.now())
	host, _ := os.Hostname()
	m.Move = &manifestMove{From: host, Apps: []movedApp{}}
	files := map[string]string{} // where each lies now

	for i, a := range apps {
		say := func(step string) { s.moving(l, step, a.Name, i+1, len(apps)) }
		moved, r, err := s.takeAlong(ctx, a, userID, say, still)
		if err != nil {
			return clean, core.Conflict("not_packed", core.Join(": ", core.Plain(a.Name), messageOf(err))).With(err)
		}
		if r != nil {
			files[r.File] = filepath.Join(s.folder, r.File)
			m.Files = append(m.Files, manifestFile{Name: r.File, Size: r.Size, SHA256: r.SHA256})
		}
		m.Move.Apps = append(m.Move.Apps, moved)
	}
	slices.Reverse(m.Move.Apps) // a database has to be there before those who use it

	s.moving(l, "pack", "", 0, 0)
	if err := s.gather(ctx, &m, files, far, work); err != nil {
		return clean, err
	}
	if err := s.need(work, m.size()); err != nil {
		return clean, err
	}
	whole := filepath.Join(work, "package")
	if err := createFile(whole, func(w io.Writer) error {
		return pack(ctx, &roomWriter{s: s, w: w}, m, func(i int) (io.ReadCloser, error) { return os.Open(files[m.Files[i].Name]) }, nil)
	}); err != nil {
		return clean, err
	}
	f, err := os.Open(whole)
	if err != nil {
		return clean, err
	}
	clean = func() { _ = f.Close(); drop() }
	st, err := f.Stat()
	if err != nil {
		return clean, err
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	x, err := newSealed(f, st.Size(), master(passphrase, salt), salt)
	if err != nil {
		return clean, err
	}
	s.mu.Lock()
	l.pack = x
	s.mu.Unlock()
	return clean, nil
}

// gather adds to m what the panel needs on another computer beside the data of apps: its own backup, which is written to
// work, the code that people sent, and the files of those projects among apps. files tells where each lies.
func (s *Service) gather(ctx context.Context, m *manifest, files map[string]string, apps []core.App, work string) error {
	add := func(f string) error { // a file of the data folder; nothing when it is not there
		from := filepath.Join(s.o.DataDir, filepath.FromSlash(f))
		if !exists(from) {
			return nil
		}
		v, err := describe(ctx, from)
		if err == nil {
			v.Name, files[f] = f, from
			m.Files = append(m.Files, v)
		}
		return err
	}
	for _, a := range apps { // the panel keeps the files of these projects, also of those that run elsewhere
		if a.Driver != core.DriverCompose || a.CurrentID == "" || stays(a) {
			continue
		}
		d, err := s.st.Deployment(ctx, a.CurrentID)
		if err != nil {
			return err
		}
		for _, end := range []string{".json", ".tar.gz"} {
			if f := d.Artifact + end; versionFile.MatchString(f) {
				if err := add(f); err != nil {
					return err
				}
			}
		}
	}
	code, err := s.sentCode(ctx)
	if err != nil {
		return err
	}
	for _, f := range code { // the new panel builds the apps again, and nobody else has this code
		if err := add(f); err != nil {
			return err
		}
	}
	own := filepath.Join(work, panelName)
	if err := createFile(own, func(w io.Writer) error { _, err := s.writePanel(ctx, w, work, noCode); return err }); err != nil {
		return err
	}
	v, err := describe(ctx, own)
	if err != nil {
		return err
	}
	files[panelName] = own
	m.Files = append([]manifestFile{v}, m.Files...)
	return nil
}

// sentCode names the files with the code that people sent for their apps.
func (s *Service) sentCode(ctx context.Context) (out []string, err error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT id FROM uploads WHERE app_id IS NOT NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if f := "uploads/" + id + ".tar.gz"; codeFile.MatchString(f) {
			out = append(out, f)
		}
	}
	return out, rows.Err()
}

// takeAlong stops an app and makes a backup of its data. r is nil when it has none.
func (s *Service) takeAlong(ctx context.Context, a core.App, userID string, say func(step string), still *[]*pause) (moved movedApp, r *record, err error) {
	say("stop")
	moved.ID = a.ID
	r, end, err := s.begin(ctx, kindApp, a, userID, "")
	if err != nil {
		return moved, nil, err
	}
	defer end()
	defer func() {
		if (err != nil || moved.Backup == "") && s.base.Err() == nil {
			logIf("file not removed", s.removeFile(*r), "backup", r.ID)
			logIf("entry not removed", s.forget(context.WithoutCancel(ctx), r.ID), "backup", r.ID)
		}
		if moved.Backup == "" {
			r = nil
		}
	}()
	r.From = textForMove
	// A database writes its data out itself, as long as it runs. Whoever uses it was stopped before.
	saved := s.backupByDump(ctx, r, a)
	if saved != nil && !errors.Is(saved, errNoDump) && ctx.Err() == nil {
		slog.Warn("move: the database did not write its data out, copying its files instead", "app", a.ID, "err", saved)
	}
	p, err := s.pause(ctx, a.ID, "", 0)
	if err != nil {
		return moved, r, err
	}
	*still = append(*still, p)
	if moved.Run = p.note.Start; p.app.CurrentID != "" {
		d, err := s.st.Deployment(ctx, p.app.CurrentID)
		if err != nil {
			return moved, r, err
		}
		moved.Commit = d.CommitSHA
	}
	say("data")
	if saved != nil {
		saved = s.saveApp(ctx, r, p.app, nil)
	}
	if errors.Is(saved, errNothingStored) || errors.Is(saved, errNoStorage) {
		return moved, r, nil
	}
	if saved != nil {
		return moved, r, saved
	}
	r.Status = statusDone
	if err = s.settle(ctx, r); err == nil {
		moved.Backup = r.ID
		s.queue(ctx, *r, p.app)
	}
	return moved, r, err
}

// ready returns the move whose file is complete.
func (s *Service) ready() *leaving {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leaving != nil && s.leaving.step == "ready" && !s.leaving.resting {
		return s.leaving
	}
	return nil
}

func (s *Service) moveFile(c *gin.Context) {
	l := s.ready()
	if l == nil {
		httpx.Fail(c, errNoMove)
		return
	}
	s.audit(c.Request.Context(), httpx.User(c), "panel.move.download", "", nil)
	at := time.UnixMilli(l.since)
	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", `attachment; filename="gocker-move-`+at.Format("20060102-1504")+`.enc"`)
	http.ServeContent(c.Writer, c.Request, "", at, io.NewSectionReader(&sealedView{s: l.pack, no: -1}, 0, l.pack.size()))
}

func (s *Service) deleteMove(c *gin.Context) {
	s.mu.Lock()
	l := s.leaving
	s.moveProblem = core.Text{}
	s.mu.Unlock()
	if l != nil {
		l.cancel()
		s.audit(c.Request.Context(), httpx.User(c), "panel.move.cancel", "", nil)
	}
	httpx.OK(c, nil)
}

func (s *Service) postRest(c *gin.Context) {
	s.mu.Lock()
	l := s.leaving
	good := l != nil && l.step == "ready" && !l.resting
	if good {
		l.resting = true
	}
	s.mu.Unlock()
	if !good {
		httpx.Fail(c, errNoMove)
		return
	}
	s.audit(c.Request.Context(), httpx.User(c), "panel.rest", "", nil)
	if err := lieDown(s.o.DataDir); err != nil {
		s.mu.Lock()
		l.resting = false
		s.mu.Unlock()
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nil)
	time.AfterFunc(s.tm.leave, s.o.Again) // the answer goes out first
}
