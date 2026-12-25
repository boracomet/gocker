package tui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/boracomet/gocker/internal/core"
)

// Options is everything the view gets from outside.
type Options struct {
	Client  Client
	Address string // of the panel
	Locale  string // such as "en"
	// Clean takes everything out of a text that could take over the terminal.
	Clean func(text string, colours bool) string
	// Open shows an address in the browser of this machine.
	Open func(address string) error
	// Speak keeps the language somebody chose for the next time.
	Speak  func(code string) error
	Input  io.Reader
	Output io.Writer
}

// Run shows the view until the person leaves it.
func Run(ctx context.Context, o Options) error {
	m := newModel(ctx, o)
	defer m.cancel()
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(o.Input), tea.WithOutput(o.Output), tea.WithFPS(30)).Run()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, tea.ErrInterrupted):
		return context.Canceled
	}
	return err
}

type page int

const (
	pageApps page = iota
	pageMachine
	pageSecurity
)

type part int

const (
	partLog part = iota
	partVersions
	partVars
	parts // how many
)

type model struct {
	Options
	ctx    context.Context
	cancel context.CancelFunc
	wait   func(try int) time.Duration // before connecting again

	w, h  int
	dark  bool
	th    theme
	mouse bool
	zones []zone
	spin  int
	turns bool // the spinner is moving
	busy  int

	caps    []string
	page    page
	turn    int // counts changes of what is on the screen, so late answers are dropped
	dialog  *dialog
	notice  string
	mood    string // of the notice: ok, bad or ""
	noticed int
	events  *feed // the whole panel
	view    *feed // what is on the screen
	offline bool

	apps      []app
	loaded    bool
	chosen    string // the app under the cursor
	filter    input
	filtering bool
	opened    string // the app whose page is open, "" = the list
	part      part
	log       logView
	versions  []version
	version   int
	shown     *core.Deployment // the version whose log is open
	vars      []core.EnvVar
	variable  int

	system  *system
	history []sample
	usage   []usage
	servers []server
	report  *report
	check   int
	copied  int
}

func newModel(ctx context.Context, o Options) *model {
	m := &model{Options: o, dark: true, mouse: true, th: newTheme(true)}
	m.ctx, m.cancel = context.WithCancel(ctx)
	m.wait = func(try int) time.Duration { return min(time.Second<<min(try, 5), 15*time.Second) }
	return m
}

func (m *model) Init() tea.Cmd {
	who := fetch(m, false, http.MethodGet, "/me", nil, func(a struct {
		User struct {
			Caps []string `json:"caps"`
		} `json:"user"`
	}) tea.Cmd {
		m.caps = a.User.Caps
		return nil
	})
	m.events = m.listen("/events")
	return tea.Batch(tea.RequestBackgroundColor, who, m.loadApps(), m.events.next)
}

func (m *model) can(what string) bool {
	return slices.Contains(m.caps, "*") || slices.Contains(m.caps, what)
}

func (m *model) t(en, tr string) string { return core.T(en, tr).In(m.Locale) }

func (m *model) tf(enFormat, trFormat string, args ...any) string {
	return core.Tf(enFormat, trFormat, args...).In(m.Locale)
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case tea.BackgroundColorMsg:
		m.dark = msg.IsDark()
		m.th = newTheme(m.dark)
	case tea.KeyPressMsg:
		cmd = m.press(msg.String(), msg.Text)
	case tea.PasteMsg:
		cmd = m.typed(msg.Content)
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			cmd = m.click(msg.X, msg.Y)
		}
	case tea.MouseWheelMsg:
		switch msg.Button {
		case tea.MouseWheelUp:
			cmd = m.wheel(-1)
		case tea.MouseWheelDown:
			cmd = m.wheel(1)
		}
	case answer:
		m.busy--
		cmd = msg()
	case batch:
		cmd = m.received(msg)
	case tick:
		m.turns = false
		m.spin++
	case quiet:
		if int(msg) == m.noticed {
			m.notice = ""
		}
	case again:
		if int(msg) == m.turn && m.page == pageMachine {
			cmd = m.loadMachine()
		}
	}
	if !m.turns && m.animated() {
		m.turns = true
		cmd = tea.Batch(cmd, tea.Tick(150*time.Millisecond, func(time.Time) tea.Msg { return tick{} }))
	}
	return m, cmd
}

type (
	answer func() tea.Cmd // runs where the model may be changed
	tick   struct{}
	quiet  int // the notice with this number was shown long enough
	again  int
)

func (m *model) animated() bool {
	return m.busy > 0 || m.shown != nil && !finished(m.shown.Status) ||
		m.page == pageApps && slices.ContainsFunc(m.apps, func(a app) bool { return a.State == "deploying" })
}

func finished(status string) bool {
	return !slices.Contains([]string{core.DeployQueued, core.DeployBuilding, core.DeployStarting}, status)
}

// pending tells that a version can still be canceled: it is on its way, or ready and waits.
func pending(status string) bool { return !finished(status) || status == core.DeployWaiting }

// fetch asks the panel and hands the answer to then. With bound, an answer that arrives after the person went
// somewhere else is dropped.
func fetch[T any](m *model, bound bool, method, path string, in any, then func(T) tea.Cmd) tea.Cmd {
	m.busy++
	turn, ctx := m.turn, m.ctx
	return func() tea.Msg {
		var out T
		err := m.Client.Call(ctx, method, path, in, &out)
		return answer(func() tea.Cmd {
			switch {
			case bound && turn != m.turn:
				return nil
			case err != nil:
				return m.fail(err)
			}
			if _, raw := any(out).(variables); !raw { // those are written back as they are and cleaned when shown
				m.scrub(reflect.ValueOf(&out))
			}
			return then(out)
		})
	}
}

// scrub cleans every text of an answer: names and messages come from people and programs elsewhere.
func (m *model) scrub(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			m.scrub(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			m.scrub(v.Field(i))
		}
	case reflect.Slice:
		for i := range v.Len() {
			m.scrub(v.Index(i))
		}
	case reflect.String:
		if v.CanSet() {
			v.SetString(strings.ReplaceAll(m.Clean(v.String(), false), "\t", "    "))
		}
	}
}

func (m *model) say(mood, text string) tea.Cmd {
	m.notice, m.mood = text, mood
	m.noticed++
	id, long := quiet(m.noticed), 6*time.Second
	if mood == "bad" {
		long = 15 * time.Second
	}
	return tea.Tick(long, func(time.Time) tea.Msg { return id })
}

func (m *model) explain(err error) string {
	var known *core.Error
	if errors.As(err, &known) && !known.Message.IsZero() {
		return m.Clean(known.Message.In(m.Locale), false)
	}
	return m.t("Something unexpected went wrong. Please try again.", "Beklenmeyen bir sorun oldu. Lütfen tekrar deneyin.")
}

func (m *model) fail(err error) tea.Cmd {
	if m.ctx.Err() != nil {
		return nil
	}
	return m.say("bad", m.explain(err))
}

// feed is a live route that is connected again when it breaks.
type feed struct {
	ch     chan item
	cancel context.CancelFunc
}

// item is an event of a feed. An empty name without an error means that the connection stands.
type item struct {
	name string
	data []byte
	err  error
	last bool // the panel refused: it is not tried again
}

type batch struct {
	feed  *feed
	items []item // none: it is over
}

func (m *model) listen(path string) *feed {
	ctx, cancel := context.WithCancel(m.ctx)
	f := &feed{ch: make(chan item, 256), cancel: cancel}
	go f.run(ctx, m.Client, path, m.wait)
	return f
}

func (f *feed) run(ctx context.Context, c Client, path string, wait func(int) time.Duration) {
	defer close(f.ch)
	defer f.cancel()
	put := func(i item) bool {
		select {
		case f.ch <- i:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for try := 0; ; try++ {
		ended := false
		err := c.Stream(ctx, path, func(name string, data []byte) bool {
			if name == "" {
				try = 0
			}
			ended = name == "end"
			return put(item{name: name, data: data}) && !ended
		})
		if ended || ctx.Err() != nil {
			return
		}
		var known *core.Error
		last := errors.As(err, &known) && known.Status >= 400 && known.Status < 500
		if err != nil && !put(item{err: err, last: last}) || last {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait(try)):
		}
	}
}

// next waits for the next event and takes along what else is there, so a busy log is drawn once and not per line.
func (f *feed) next() tea.Msg {
	b := batch{feed: f}
	i, open := <-f.ch
	for open {
		if b.items = append(b.items, i); len(b.items) == 500 {
			break
		}
		select {
		case i, open = <-f.ch:
			continue
		default:
		}
		break
	}
	return b
}

func (m *model) received(b batch) tea.Cmd {
	if b.feed != m.events && b.feed != m.view || len(b.items) == 0 {
		return nil
	}
	cmds := []tea.Cmd{b.feed.next}
	for _, i := range b.items {
		if b.feed != m.events && b.feed != m.view { // an event before this one closed it
			break
		}
		if b.feed == m.events {
			cmds = append(cmds, m.happened(i))
		} else {
			cmds = append(cmds, m.arrived(i))
		}
	}
	return tea.Batch(cmds...)
}

// watch replaces the live route of the screen. An empty path only ends the one before.
func (m *model) watch(path string) tea.Cmd {
	if m.view != nil {
		m.view.cancel()
		m.view = nil
	}
	if path == "" {
		return nil
	}
	m.view = m.listen(path)
	return m.view.next
}

// happened handles news about the whole panel.
func (m *model) happened(i item) tea.Cmd {
	switch {
	case i.err != nil:
		m.offline = true
		if i.last {
			return m.fail(i.err)
		}
	case i.name == "" && m.offline:
		m.offline = false
		return m.loadApps() // what happened in between was not told
	case i.name == "status":
		var e struct {
			AppID      string           `json:"appId"`
			State      string           `json:"state"`
			Deployment *core.Deployment `json:"deployment"`
		}
		if json.Unmarshal(i.data, &e) != nil {
			return nil
		}
		at := slices.IndexFunc(m.apps, func(a app) bool { return a.ID == e.AppID })
		if at < 0 || e.State == "deleted" {
			return m.loadApps()
		}
		before := m.apps[at].State
		m.apps[at].State = m.Clean(e.State, false)
		if e.Deployment == nil && before == e.State {
			return nil
		}
		cmds := []tea.Cmd{m.loadApps()}
		if e.AppID == m.opened && m.shown == nil {
			switch {
			case m.part == partVersions:
				cmds = append(cmds, m.loadVersions())
			case m.part == partLog && before != e.State && e.State == "running":
				cmds = append(cmds, m.openLog()) // the log of the new version
			}
		}
		return tea.Batch(cmds...)
	}
	return nil
}

// arrived handles news for what is on the screen.
func (m *model) arrived(i item) tea.Cmd {
	switch {
	case i.err != nil && i.last:
		m.log.note = m.explain(i.err)
	case i.err != nil:
		m.log.note = m.t("The connection broke. Trying again…", "Bağlantı koptu. Yeniden deneniyor…")
	case i.name == "":
		m.log.fresh, m.log.note = true, ""
	case i.name == "log":
		var l struct {
			Line string `json:"line"`
		}
		if json.Unmarshal(i.data, &l) == nil {
			m.log.add(strings.NewReplacer("\n", " ", "\t", "    ").Replace(m.Clean(l.Line, true)))
		}
	case i.name == "sample":
		var s sample
		if m.system != nil && json.Unmarshal(i.data, &s) == nil {
			m.system.Now = s
		}
	case i.name == "status" && m.shown != nil:
		var d core.Deployment
		if json.Unmarshal(i.data, &d) == nil && d.ID == m.shown.ID {
			m.scrub(reflect.ValueOf(&d))
			m.shown = &d
		}
	case i.name == "end" && m.shown != nil:
		return m.published(*m.shown)
	}
	return nil
}
