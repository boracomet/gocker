// Package update looks for a newer Gocker and puts it in place of the running one. The work is done by the installer
// that came with this program: it checks the download, keeps a copy of the data and goes back to the old version when
// the new one does not answer. It has to run outside of the service, because it stops the service.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

const (
	latestURL   = "https://api.github.com/repos/boracomet/gocker/releases/latest"
	settingsKey = "update"
	stateFile   = "update.json"
	logName     = "update.log"
	lookEvery   = 24 * time.Hour
	giveUp      = 15 * time.Minute // a run that is older than this ended without a word
	maxNotes    = 20000
)

// Options is what the service needs.
type Options struct {
	Store   *store.Store
	Notify  core.Notifier
	Audit   core.Auditor
	DataDir string
	Version string // of this program, such as v0.3.0
	// Ready tells why this program cannot replace itself, nil when it can. Gocker started by hand cannot: nobody would
	// start it again.
	Ready func(ctx context.Context) error
	// Launch runs the installer outside of the service, with the variables env and its output in the file log.
	Launch  func(ctx context.Context, script []byte, env []string, log string) error
	Confirm gin.HandlerFunc
}

// Service implements httpx.Module.
type Service struct {
	o      Options
	now    func() time.Time
	client *http.Client
	url    string
	script []byte

	mu     sync.Mutex
	latest release
	wake   chan struct{}
}

type release struct {
	Version string `json:"version"`
	Notes   string `json:"notes"`
	URL     string `json:"url"`
	At      int64  `json:"publishedAt"`
}

type settings struct {
	Daily bool   `json:"daily"`
	Told  string `json:"told"` // the version people were told about
	Last  int64  `json:"last"`
}

// state is what is written down before the program is replaced, for the one that comes after it.
type state struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Started int64  `json:"started"`
}

var (
	errOwnBuild = core.Conflict("own_build", core.T("This Gocker was built by hand and has no version number, so it cannot be compared with the published ones.", "Bu Gocker elle derlenmiş ve bir sürüm numarası yok, bu yüzden yayımlananlarla karşılaştırılamıyor."))
	errNewest   = core.Conflict("newest", core.T("There is nothing newer than what runs here.", "Burada çalışandan daha yeni bir sürüm yok."))
	errRunning  = core.Conflict("update_running", core.T("An update is already running.", "Zaten bir güncelleme sürüyor."))
	errNotFound = core.Unavailable("no_answer", core.T("GitHub could not be asked for the newest version. Check the internet connection of this machine and try again later.", "En yeni sürüm GitHub'a sorulamadı. Bu makinenin internet bağlantısını kontrol edip daha sonra yeniden deneyin."))
	errHidden   = core.Unavailable("not_public", core.T("GitHub shows no published version. That is so while the repository of Gocker is private; update with the installer then.", "GitHub yayımlanmış bir sürüm göstermiyor. Gocker'ın deposu özel olduğu sürece böyledir; o zaman kurulum betiğiyle güncelleyin."))
	// ErrByHand is the answer of Options.Ready for a Gocker that is not the service the installer made.
	ErrByHand = core.Conflict("by_hand", core.T("This Gocker was not started as a service by its installer, so it cannot replace itself. Run the installer again on the machine.", "Bu Gocker kurulum betiğinin kurduğu servis olarak çalışmıyor, bu yüzden kendini yenileyemez. Kurulumu makinede yeniden çalıştırın."))
)

// New prepares the service. script is the installer.
func New(o Options, script []byte) *Service {
	return &Service{o: o, now: time.Now, url: latestURL, script: script, wake: make(chan struct{}, 1), client: &http.Client{Timeout: 20 * time.Second}}
}

var versionRule = regexp.MustCompile(`^v?(\d{1,6})\.(\d{1,6})\.(\d{1,6})(-[0-9A-Za-z.-]{1,40})?$`)

// newer reports whether version a comes after b. A version with an ending such as -rc.1 comes before the one without.
func newer(a, b string) bool {
	x, y := versionRule.FindStringSubmatch(a), versionRule.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m > n
		}
	}
	return x[4] == "" && y[4] != ""
}

// look asks GitHub for the newest version. Nothing about this panel is sent along.
func (s *Service) look(ctx context.Context) (release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "gocker")
	res, err := s.client.Do(req)
	if err != nil {
		return release{}, errNotFound.With(err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return release{}, errHidden
	}
	var in struct {
		Tag  string    `json:"tag_name"`
		Body string    `json:"body"`
		URL  string    `json:"html_url"`
		At   time.Time `json:"published_at"`
	}
	if res.StatusCode != http.StatusOK {
		return release{}, errNotFound.With(errors.New(res.Status))
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&in); err != nil {
		return release{}, errNotFound.With(err)
	}
	if !versionRule.MatchString(in.Tag) { // it becomes part of an address the installer loads from
		return release{}, errNotFound.With(fmt.Errorf("strange version %.60q", in.Tag))
	}
	r := release{Version: in.Tag, Notes: clip(in.Body), URL: in.URL, At: in.At.UnixMilli()}
	if !strings.HasPrefix(r.URL, "https://github.com/") {
		r.URL = ""
	}
	s.mu.Lock()
	s.latest = r
	s.mu.Unlock()
	return r, nil
}

func clip(s string) string {
	if len(s) > maxNotes {
		s = s[:maxNotes] + "…"
	}
	return strings.ToValidUTF8(s, "")
}

func (s *Service) path(name string) string { return filepath.Join(s.o.DataDir, name) }

func (s *Service) logFile() string { return filepath.Join(s.o.DataDir, "logs", logName) }

// Outcomes of the last update.
const (
	outRunning = "running"
	outDone    = "done"
	outFailed  = "failed"
)

type outcome struct {
	State   string `json:"state"` // "" when there was none
	From    string `json:"from"`
	To      string `json:"to"`
	Started int64  `json:"startedAt"`
	Log     string `json:"log"` // the end of what the installer said
}

// last tells how the last update went. The program that runs now is the best witness.
func (s *Service) last() (o outcome) {
	b, err := os.ReadFile(s.path(stateFile))
	var st state
	if err != nil || json.Unmarshal(b, &st) != nil || st.To == "" {
		return o
	}
	o = outcome{State: outRunning, From: st.From, To: st.To, Started: st.Started, Log: tail(s.logFile(), 4000)}
	age := s.now().Sub(time.UnixMilli(st.Started))
	switch {
	case s.o.Version == st.To:
		o.State = outDone
	case strings.Contains(o.Log, endMark), age > giveUp, age < 0:
		o.State = outFailed
	}
	o.Log = strings.TrimSpace(strings.ReplaceAll(o.Log, endMark, ""))
	return o
}

// endMark is written behind the last words of the installer. While it is missing, the installer still works.
const endMark = "[gocker update ended]"

func tail(name string, n int64) string {
	f, err := os.Open(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > n {
		_, _ = f.Seek(-n, io.SeekEnd)
	}
	b, _ := io.ReadAll(io.LimitReader(f, n))
	return strings.ToValidUTF8(string(b), "")
}

// start hands over to the installer. After that this program will soon be stopped.
func (s *Service) start(ctx context.Context, by *core.Principal, version, locale string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !versionRule.MatchString(s.o.Version) {
		return errOwnBuild
	}
	if err := s.o.Ready(ctx); err != nil {
		return err
	}
	// Only the version this panel has seen itself, and never an older one: that could not read the data any more.
	if s.latest.Version == "" || s.latest.Version != version || !newer(version, s.o.Version) {
		return errNewest
	}
	if s.last().State == outRunning {
		return errRunning
	}
	if err := os.MkdirAll(filepath.Dir(s.logFile()), 0o700); err != nil {
		return err
	}
	if err := os.Remove(s.logFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	b, err := json.Marshal(state{From: s.o.Version, To: version, Started: s.now().UnixMilli()})
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.path(stateFile), b, 0o600); err != nil {
		return err
	}
	s.o.Audit.Record(ctx, by, "panel.update", "settings", "panel", map[string]any{"name": version, "from": s.o.Version})
	slog.Info("updating", "from", s.o.Version, "to", version)
	env := []string{"VERSION=" + version, "GOCKER_LANG=" + map[bool]string{true: "tr", false: "en"}[locale == "tr"]}
	if err := s.o.Launch(ctx, s.script, env, s.logFile()); err != nil {
		_ = os.Remove(s.path(stateFile))
		return core.Unavailable("not_started", core.Tf("The installer could not be started: %s", "Kurulum başlatılamadı: %s", err.Error())).With(err)
	}
	return nil
}

func (s *Service) settings(ctx context.Context) (set settings, err error) {
	_, err = s.o.Store.Setting(ctx, settingsKey, &set)
	return set, err
}

// Run looks for a new version once a day when somebody wants that.
func (s *Service) Run(ctx context.Context) {
	if o := s.last(); o.State == outDone {
		slog.Info("this version was installed from the panel", "from", o.From, "to", o.To)
	}
	for {
		wait, err := s.daily(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("no answer about new versions", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-time.After(wait):
		}
	}
}

func (s *Service) daily(ctx context.Context) (wait time.Duration, err error) {
	set, err := s.settings(ctx)
	if err != nil {
		return time.Hour, err
	}
	if !set.Daily {
		return lookEvery, nil
	}
	if left := time.UnixMilli(set.Last).Add(lookEvery).Sub(s.now()); left > 0 && left <= lookEvery {
		return left, nil
	}
	r, err := s.look(ctx)
	if err != nil {
		return 3 * time.Hour, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if set, err = s.settings(ctx); err != nil { // somebody may have switched it off meanwhile
		return time.Hour, err
	}
	set.Last = s.now().UnixMilli()
	tell := newer(r.Version, s.o.Version) && set.Told != r.Version
	if tell {
		set.Told = r.Version
	}
	if err := s.o.Store.SetSetting(ctx, settingsKey, set); err != nil {
		return time.Hour, err
	}
	if tell && set.Daily {
		s.o.Notify.Notify(ctx, core.Event{Kind: core.EventUpdate, Severity: core.SeverityInfo, Link: "/settings/panel", Key: r.Version,
			Title: core.Tf("Gocker %s is out", "Gocker %s çıktı", r.Version),
			Body:  core.Tf("Your panel runs %s. You can read what is new and update it under Settings → Panel.", "Paneliniz %s sürümünü çalıştırıyor. Yenilikleri okuyup güncellemeyi Ayarlar → Panel bölümünden yapabilirsiniz.", s.o.Version)})
	}
	return lookEvery, nil
}
