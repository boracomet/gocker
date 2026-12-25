package update

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	settingAuto = "update.auto"
	settingSkip = "update.skip" // a version that does not work here; it is not tried again by itself
	settingWait = "update.wait" // a delay
	panelPage   = "/settings/panel"
)

// The steps of an installation, as the page shows them.
const (
	stepDownload = "download"
	stepSave     = "save"
	stepRestart  = "restart"
)

// Options is what New needs.
type Options struct {
	Store   *store.Store
	Audit   core.Auditor
	Notify  core.Notifier
	Confirm gin.HandlerFunc
	Version string
	Guard   *Guard

	Tokens  func(ctx context.Context) []string           // of GitHub accounts that may be able to read the releases
	Backup  func(ctx context.Context, w io.Writer) error // writes a copy of the panel's data
	Busy    func() core.Text                             // why a restart would disturb somebody right now
	Restart func(next *Next)                             // ends the panel, so that next can take over
	Failed  func(err error)                              // ends the panel because it does not answer
	Healthy func(ctx context.Context) error              // asks the panel for a sign of life, the way a browser would
	API     string                                       // another place than GitHub, for tests
}

// Service implements httpx.Module.
type Service struct {
	o   Options
	src *source
	tm  timings

	installing chan struct{} // held by whoever installs

	telling sync.Mutex

	mu        sync.Mutex
	latest    *release
	checkedAt time.Time
	problem   core.Text // why the last look failed
	step      string
	part      float64   // of the download, 0 to 1
	failed    core.Text // why the last installation stopped
	last      *state

	ready *Next // downloaded and tried, but not installed yet; belongs to whoever installs
}

// delay is a version that installs itself but could not yet.
type delay struct {
	Tag   string `json:"tag"`
	Since int64  `json:"since"`
	Told  bool   `json:"told"`
}

type timings struct {
	first, every time.Duration // when we look for a new version
	again        time.Duration // when we try once more after an installation that failed; longer each time
	patience     time.Duration // how long a version may be in the way of something before people hear of it
	settled      time.Duration // how long a new version has to answer before the old one is thrown away
	limit        time.Duration // when a new version that does not answer is given up
	tick         time.Duration
}

func New(o Options) *Service {
	s := &Service{o: o, src: newSource(o.API, o.Tokens), installing: make(chan struct{}, 1),
		tm: timings{first: time.Minute, every: 10 * time.Minute, again: time.Hour, patience: 24 * time.Hour, settled: 10 * time.Second, limit: 3 * time.Minute, tick: time.Second}}
	if g := o.Guard; g.st != nil && g.st.Phase != pending {
		last := *g.st
		s.last = &last
	}
	return s
}

func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/update", httpx.Need(core.CapAll))
	g.GET("", s.get)
	g.PUT("", s.o.Confirm, s.put)
	g.POST("/check", s.postCheck)
	g.POST("/install", s.o.Confirm, s.postInstall)
}

var (
	errReadOnly = core.Conflict("update_read_only", core.T(
		"The panel may not change the folder its program lies in. Run the installer again on that machine instead.",
		"Panelin, programının bulunduğu klasörü değiştirme izni yok. Bunun yerine o makinede kurulumu yeniden çalıştırın."))
	errContainer = core.Conflict("update_container", core.T(
		"Gocker runs in a container here. Replace the image by a newer one instead.", "Gocker burada bir konteynerde çalışıyor. Bunun yerine imajı yenisiyle değiştirin."))
	errRunning = core.Conflict("update_running", core.T("An update is already on its way.", "Bir güncelleme zaten sürüyor."))
	errNothing = core.Conflict("update_nothing", core.T("This is already the newest version.", "Bu zaten en yeni sürüm."))
	errNotKept = &core.Error{Code: "update_no_copy", Status: http.StatusInternalServerError, Message: core.T(
		"The panel's data could not be copied first, so nothing was changed.", "Panelin verileri önce kopyalanamadı, bu yüzden hiçbir şey değiştirilmedi.")}
)

// possible tells why this program cannot replace itself, or nil.
func (g *Guard) possible() error {
	exe := g.exe
	if exe == "" || strings.Contains(exe, "go-build") {
		return errReadOnly
	}
	for _, mark := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(mark); err == nil {
			return errContainer
		}
	}
	f, err := os.CreateTemp(filepath.Dir(exe), "."+filepath.Base(exe)+".new-*")
	if err != nil {
		return errReadOnly.With(err)
	}
	_ = f.Close()
	return os.Remove(f.Name())
}

func (s *Service) auto(ctx context.Context) bool {
	on := true
	if _, err := s.o.Store.Setting(ctx, settingAuto, &on); err != nil {
		slog.Error("setting not read", "key", settingAuto, "err", err)
		return false
	}
	return on
}

// Run proves that this version works when it is a new one, tells people about it, and then looks for the next.
func (s *Service) Run(ctx context.Context) {
	if s.o.Guard.Fresh() && !s.settle(ctx) {
		return
	}
	s.tell(ctx)
	next := time.NewTimer(s.tm.first)
	defer next.Stop()
	fails := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-next.C:
		}
		wait := s.tm.every
		if err := s.check(ctx); err == nil && s.wanted(ctx) {
			if why := s.o.Busy(); !why.IsZero() {
				wait = s.tm.first // somebody would notice; look again soon
				s.late(ctx, why)
			} else if err := s.install(ctx, nil); err != nil {
				slog.Warn("the update did not work", "err", err)
				wait = min(s.tm.again<<min(fails, 5), 24*time.Hour)
				fails++
				if !s.giveUp(ctx, err) {
					s.late(ctx, say(err))
				}
			}
		}
		next.Reset(wait)
	}
}

// late says once for each version that it has not been installed for a long time, and why.
func (s *Service) late(ctx context.Context, why core.Text) {
	s.mu.Lock()
	tag := s.latest.Tag
	s.mu.Unlock()
	var d delay
	if _, err := s.o.Store.Setting(ctx, settingWait, &d); err != nil {
		slog.Error("setting not read", "key", settingWait, "err", err)
		return
	}
	switch now := time.Now(); {
	case d.Tag != tag:
		d = delay{Tag: tag, Since: now.UnixMilli()}
	case d.Told || now.Sub(time.UnixMilli(d.Since)) < s.tm.patience:
		return
	default:
		d.Told = true
	}
	if err := s.o.Store.SetSetting(ctx, settingWait, d); err != nil {
		slog.Error("setting not saved", "key", settingWait, "err", err)
		return
	}
	if d.Told {
		s.o.Notify.Notify(ctx, core.Event{Kind: core.EventUpdate, Severity: core.SeverityWarning, Link: panelPage, Key: tag,
			Title: core.Tf("Gocker %s could not be installed for more than a day", "Gocker %s bir günden uzun süredir kurulamadı", tag), Body: why})
	}
}

// giveUp remembers a version that can never work here, so that it is not downloaded again and again, and says so.
// It reports false for every other problem.
func (s *Service) giveUp(ctx context.Context, err error) bool {
	if !errors.Is(err, errDoesNotRun) && !errors.Is(err, errCannotRead) {
		return false
	}
	s.mu.Lock()
	tag := s.latest.Tag
	s.mu.Unlock()
	if err := s.o.Store.SetSetting(ctx, settingSkip, tag); err != nil {
		slog.Error("setting not saved", "key", settingSkip, "err", err)
		return true
	}
	s.o.Notify.Notify(ctx, core.Event{Kind: core.EventUpdate, Severity: core.SeverityWarning, Link: panelPage, Key: tag,
		Title: core.Tf("Gocker %s was not installed", "Gocker %s kurulmadı", tag), Body: say(err)})
	return true
}

// settle waits until this new version has answered for a while.
func (s *Service) settle(ctx context.Context) bool {
	if err := s.o.Guard.settle(ctx, s.tm, s.o.Healthy); err != nil {
		s.o.Failed(err)
		return false
	}
	return ctx.Err() == nil
}

// tell lets people know once how the last update ended.
func (s *Service) tell(ctx context.Context) {
	g := s.o.Guard
	if g.st == nil {
		return
	}
	s.mu.Lock()
	last := *g.st
	s.last = &last
	s.mu.Unlock()
	if last.Told {
		return
	}
	event := core.Event{Kind: core.EventUpdate, Severity: core.SeverityInfo, Link: panelPage, Key: last.To}
	if last.Phase == done {
		event.Title = core.Tf("Gocker was updated to %s", "Gocker %s sürümüne güncellendi", last.To)
		event.Body = core.Tf("It ran %s before.", "Önceki sürüm: %s.", last.From)
		s.o.Audit.Record(ctx, nil, "panel.update", "panel", "", map[string]any{"from": last.From, "to": last.To})
	} else {
		event.Severity = core.SeverityWarning
		event.Title = core.Tf("The update to %s was undone", "%s sürümüne güncelleme geri alındı", last.To)
		event.Body = core.Tf("The new version did not come up on this machine, so %s runs again. This version is not tried again by itself.",
			"Yeni sürüm bu makinede açılmadı, bu yüzden %s yeniden çalışıyor. Bu sürüm kendiliğinden bir daha denenmez.", last.From)
		if err := s.o.Store.SetSetting(ctx, settingSkip, last.To); err != nil {
			slog.Error("setting not saved", "key", settingSkip, "err", err)
		}
		s.o.Audit.Record(ctx, nil, "panel.update_undone", "panel", "", map[string]any{"from": last.From, "to": last.To})
	}
	s.o.Notify.Notify(ctx, event)
	g.st.Told = true
	if err := g.write(); err != nil {
		slog.Error("the result of the update cannot be noted", "err", err)
	}
}

// check looks for a newer version. The first time one is seen and people have to install it themselves, they are told.
func (s *Service) check(ctx context.Context) error {
	r, err := s.src.latest(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.mu.Lock()
	s.checkedAt = time.Now()
	s.problem = core.Text{}
	if err != nil {
		s.problem = say(err)
	} else {
		s.latest = r
	}
	s.mu.Unlock()
	if err != nil {
		slog.Info("no answer about new versions", "err", err)
		return err
	}
	if newer(r.Tag, s.o.Version) && (!s.auto(ctx) || s.o.Guard.possible() != nil) {
		s.telling.Lock() // somebody may press "Check now" while the timer does the same
		defer s.telling.Unlock()
		var told string
		if _, err := s.o.Store.Setting(ctx, "update.told", &told); err == nil && told != r.Tag {
			if err := s.o.Store.SetSetting(ctx, "update.told", r.Tag); err != nil {
				return err
			}
			s.o.Notify.Notify(ctx, core.Event{Kind: core.EventUpdate, Severity: core.SeverityInfo, Link: panelPage, Key: r.Tag,
				Title: core.Tf("Gocker %s is out", "Gocker %s yayınlandı", r.Tag),
				Body:  core.T("You can install it under Settings, Panel.", "Ayarlar, Panel bölümünden kurabilirsiniz.")})
		}
	}
	return nil
}

func say(err error) core.Text {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return core.T("Something went wrong. The log of the panel says more.", "Bir şeyler ters gitti. Ayrıntısı panelin günlüğünde.")
}

// wanted reports whether the newest version shall be installed without asking anybody.
func (s *Service) wanted(ctx context.Context) bool {
	s.mu.Lock()
	r := s.latest
	s.mu.Unlock()
	var skip string
	if _, err := s.o.Store.Setting(ctx, settingSkip, &skip); err != nil {
		return false
	}
	return r != nil && newer(r.Tag, s.o.Version) && r.Tag != skip && s.auto(ctx) && s.o.Guard.possible() == nil
}

func (s *Service) doing(step string, part float64) {
	s.mu.Lock()
	s.step, s.part = step, part
	s.mu.Unlock()
}

// install brings the newest version and hands the panel over to it. p is nil when nobody asked for it.
func (s *Service) install(ctx context.Context, p *core.Principal) (err error) {
	select {
	case s.installing <- struct{}{}:
	default:
		return errRunning
	}
	s.mu.Lock()
	r := s.latest
	s.failed = core.Text{}
	s.mu.Unlock()
	defer func() {
		if err != nil {
			s.mu.Lock()
			s.step, s.failed = "", say(err)
			s.mu.Unlock()
			<-s.installing
		}
	}()
	if r == nil || r.Tag == s.o.Version {
		return errNothing
	}
	if err := s.o.Guard.possible(); err != nil {
		return err
	}
	slog.Info("installing a new version", "from", s.o.Version, "to", r.Tag)
	file, err := s.fetch(ctx, r)
	if err != nil {
		return err
	}
	s.doing(stepSave, 1)
	if err := s.o.Guard.save(ctx, s.o.Backup); err != nil {
		return errNotKept.With(err)
	}
	s.doing(stepRestart, 1)
	s.o.Audit.Record(ctx, p, "panel.update_start", "panel", "", map[string]any{"from": s.o.Version, "to": r.Tag})
	s.ready = nil
	s.o.Restart(&Next{file: file, version: r.Tag}) // from here on this version only closes what is open
	return nil
}

// fetch brings the program of r and tries it. It stays when the installation stops after that, so that the next attempt
// does not download it again. A start of Gocker throws it away.
func (s *Service) fetch(ctx context.Context, r *release) (file string, err error) {
	if s.ready != nil && s.ready.version == r.Tag {
		if _, err := os.Stat(s.ready.file); err == nil {
			return s.ready.file, nil
		}
	} else if s.ready != nil {
		_ = os.Remove(s.ready.file)
	}
	s.ready = nil
	s.doing(stepDownload, 0)
	file, err = s.src.download(ctx, r, s.o.Guard.exe, func(part, whole int64) { s.doing(stepDownload, float64(part)/float64(max(whole, 1))) })
	if err != nil {
		return "", err
	}
	if err := try(ctx, file, r.Tag); err != nil {
		_ = os.Remove(file)
		return "", err
	}
	s.ready = &Next{file: file, version: r.Tag}
	return file, nil
}

type view struct {
	Version   string    `json:"version"`
	Auto      bool      `json:"auto"`
	Possible  bool      `json:"possible"`
	Why       core.Text `json:"why"` // it is not possible
	CheckedAt int64     `json:"checkedAt"`
	Problem   core.Text `json:"problem"`
	Newer     bool      `json:"newer"`
	Latest    *found    `json:"latest"`
	Step      string    `json:"step"`
	Part      float64   `json:"part"`
	Failed    core.Text `json:"failed"`
	Busy      core.Text `json:"busy"`
	Last      *result   `json:"last"`
}

type found struct {
	Version     string `json:"version"`
	PublishedAt int64  `json:"publishedAt"`
	Notes       string `json:"notes"`
	Page        string `json:"page"`
}

type result struct {
	From string `json:"from"`
	To   string `json:"to"`
	OK   bool   `json:"ok"`
}

func (s *Service) get(c *gin.Context) {
	ctx := c.Request.Context()
	v := view{Version: s.o.Version, Auto: s.auto(ctx), Possible: true, Busy: s.o.Busy()}
	if err := s.o.Guard.possible(); err != nil {
		v.Possible, v.Why = false, say(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v.Problem, v.Step, v.Part, v.Failed = s.problem, s.step, s.part, s.failed
	if !s.checkedAt.IsZero() {
		v.CheckedAt = s.checkedAt.UnixMilli()
	}
	if r := s.latest; r != nil {
		_, known := parse(s.o.Version)
		v.Newer = newer(r.Tag, s.o.Version) || !known // a program somebody built by hand can be replaced, but only by hand
		v.Latest = &found{Version: r.Tag, PublishedAt: r.Published.UnixMilli(), Notes: r.Notes, Page: r.Page}
	}
	if s.last != nil && s.last.Phase != undoing {
		v.Last = &result{From: s.last.From, To: s.last.To, OK: s.last.Phase == done}
	}
	httpx.OK(c, v)
}

func (s *Service) put(c *gin.Context) {
	var in struct {
		Auto bool `json:"auto"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	if err := s.o.Store.SetSetting(ctx, settingAuto, in.Auto); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "panel.update_auto", "panel", "", map[string]any{"on": in.Auto})
	s.get(c)
}

func (s *Service) postCheck(c *gin.Context) {
	if err := s.check(c.Request.Context()); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.get(c)
}

func (s *Service) postInstall(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	if err := s.check(ctx); err != nil {
		httpx.Fail(c, err)
		return
	}
	if len(s.installing) > 0 {
		httpx.Fail(c, errRunning)
		return
	}
	go func() { // the page asks how it goes; closing it does not stop the update
		if err := s.install(context.WithoutCancel(ctx), p); err != nil {
			slog.Warn("the update did not work", "err", err)
		}
	}()
	c.Status(http.StatusAccepted)
	httpx.OK(c, gin.H{"started": true})
}
