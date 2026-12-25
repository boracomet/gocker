// Package drain sends what apps write, and what people do in the panel, to a log service somewhere else: it can be
// searched there and outlives the app.
package drain

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	maxTargets = 10
	maxWaiting = 5000 // lines for one place; the oldest go first when it does not take them
	maxBatch   = 500
	failsSoon  = 3 // so many in a row are shown as a problem
)

// Options is what New needs from the other modules.
type Options struct {
	Store   *store.Store
	Audit   core.Auditor
	Notify  core.Notifier // may be nil
	Confirm gin.HandlerFunc
	// Follow hands on every line an app writes until ctx ends. deploy.Service.Follow is the real one.
	Follow func(ctx context.Context, appID string, emit func(service, line string))
}

// target is one place logs are sent to.
type target struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Address   string   `json:"address"`
	Apps      []string `json:"apps"`  // IDs, none = every app
	Audit     bool     `json:"audit"` // gets the activity list too
	Enabled   bool     `json:"enabled"`
	CreatedAt int64    `json:"createdAt"`
	HasSecret bool     `json:"hasSecret"`
	secret    string
	seen      int64 // the last entry of the activity list that arrived there
}

func (t target) wants(appID string) bool {
	return t.Enabled && (len(t.Apps) == 0 || slices.Contains(t.Apps, appID))
}

// same tells whether lines go to the same place in the same way.
func (t target) same(o target) bool {
	return t.Kind == o.Kind && t.Address == o.Address && t.secret == o.secret
}

type timing struct {
	report     time.Duration // how often we look for new entries in the activity list
	collect    time.Duration // lines are sent together that come within this time
	first, max time.Duration // pauses after a failure
	look       time.Duration // how often we look for new apps
	patience   time.Duration // how long a place may take nothing before people hear of it
	refused    time.Duration // the pause for the activity list after every entry was refused
}

// Service implements httpx.Module.
type Service struct {
	o    Options
	send func(ctx context.Context, t target, lines []line) error
	tm   timing
	wake chan struct{}

	mu     sync.Mutex
	queues map[string]*queue // by target
}

func New(o Options) *Service {
	return &Service{o: o, send: newSender().send, wake: make(chan struct{}, 1), queues: map[string]*queue{},
		tm: timing{collect: 2 * time.Second, first: time.Second, max: time.Minute, look: 30 * time.Second, report: 15 * time.Second, patience: 30 * time.Minute, refused: 10 * time.Minute}}
}

// queue holds the lines that wait for one target.
type queue struct {
	t      target // guarded by the mutex of the service: its apps can change
	cancel context.CancelFunc
	done   chan struct{}
	more   chan struct{} // there is something to send

	mu      sync.Mutex
	lines   []line
	state   State
	failing int
	since   time.Time // of the first failure in a row
	told    bool

	next time.Time // when the activity list is tried again; only report uses it
}

// State tells how the sending goes.
type State struct {
	SentAt  int64  `json:"sentAt"` // of the last lines that arrived
	Sent    int64  `json:"sent"`   // lines since Gocker started
	Lost    int64  `json:"lost"`
	Failing bool   `json:"failing"`
	Error   string `json:"error"` // what the other side said
}

func (q *queue) add(l line) {
	q.mu.Lock()
	if len(q.lines) >= maxWaiting {
		cut := len(q.lines) - maxWaiting + 1
		q.lines = append(q.lines[:0], q.lines[cut:]...)
		q.state.Lost += int64(cut)
	}
	q.lines = append(q.lines, l)
	q.mu.Unlock()
	select {
	case q.more <- struct{}{}:
	default:
	}
}

// take removes the next lines. They come back with giveBack when they could not be sent.
func (q *queue) take() []line {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := min(len(q.lines), maxBatch)
	out := slices.Clone(q.lines[:n])
	q.lines = append(q.lines[:0], q.lines[n:]...)
	return out
}

func (q *queue) giveBack(lines []line) {
	q.mu.Lock()
	defer q.mu.Unlock()
	room := max(0, maxWaiting-len(q.lines))
	if cut := len(lines) - room; cut > 0 {
		lines = lines[cut:]
		q.state.Lost += int64(cut)
	}
	q.lines = append(lines, q.lines...)
}

func isRefused(err error) bool {
	var r refused
	return errors.As(err, &r)
}

// note remembers how the sending of n lines went, and lets people know when a place took nothing for a long time.
func (s *Service) note(ctx context.Context, q *queue, n int, err error, lost bool) {
	q.noteLost(n, err, lost)
	q.mu.Lock()
	if err != nil && q.since.IsZero() {
		q.since = time.Now()
	}
	tell := err == nil && q.told || err != nil && !q.told && time.Since(q.since) >= s.tm.patience
	if q.told = err != nil && (q.told || tell); err == nil {
		q.since = time.Time{}
	}
	q.mu.Unlock()
	if !tell || s.o.Notify == nil {
		return
	}
	s.mu.Lock()
	t := q.t
	s.mu.Unlock()
	s.o.Store.SetTold(ctx, scope(t.ID), err != nil)
	e := core.Event{Kind: core.EventTaskFailed, Severity: core.SeverityWarning, Link: "/settings/logs", Key: t.ID,
		Title: core.Tf("%s takes no logs", "%s günlükleri almıyor", t.Name),
		Body: core.T("Gocker has not been able to send logs there for half an hour. Lines of apps get lost if this goes on. Settings, Logs and numbers shows what the service answers.",
			"Gocker yarım saattir oraya günlük gönderemiyor. Böyle sürerse uygulamaların satırları kaybolur. Hizmetin ne yanıt verdiği Ayarlar, Günlükler ve ölçümler sayfasında yazar.")}
	if err == nil {
		e.Severity, e.Body = core.SeverityInfo, core.Text{}
		e.Title = core.Tf("%s takes logs again", "%s günlükleri yeniden alıyor", t.Name)
	}
	s.o.Notify.Notify(ctx, e)
}

func (q *queue) noteLost(n int, err error, lost bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err == nil {
		q.failing, q.state.Failing, q.state.Error = 0, false, ""
		q.state.Sent, q.state.SentAt = q.state.Sent+int64(n), core.Now()
		return
	}
	if lost {
		q.state.Lost += int64(n)
	}
	q.failing++
	q.state.Failing, q.state.Error = q.failing >= failsSoon, err.Error()
}

// run sends until ctx ends, and what is left then once more.
func (s *Service) run(ctx context.Context, q *queue, to target) {
	defer close(q.done)
	pause := s.tm.first
	for {
		select {
		case <-ctx.Done():
			if rest := q.take(); len(rest) > 0 {
				last, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				defer cancel()
				_ = s.send(last, to, rest)
			}
			return
		case <-q.more:
		}
		s.wait(ctx, s.tm.collect)
		for ctx.Err() == nil {
			lines := q.take()
			if len(lines) == 0 {
				break
			}
			err := s.send(ctx, to, lines)
			if err != nil && ctx.Err() != nil {
				q.giveBack(lines)
				break
			}
			s.note(ctx, q, len(lines), err, isRefused(err))
			if err == nil || isRefused(err) {
				pause = s.tm.first
				continue
			}
			q.giveBack(lines)
			s.wait(ctx, pause)
			pause = min(2*pause, s.tm.max)
		}
	}
}

func (s *Service) wait(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Run follows the apps that somebody wants to have sent, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	type source struct {
		name   string
		cancel context.CancelFunc
		done   chan struct{}
	}
	from := map[string]*source{}
	reported := make(chan struct{})
	go func() {
		defer close(reported)
		s.report(ctx)
	}()
	defer func() {
		<-reported
		for _, f := range from {
			<-f.done
		}
		s.mu.Lock()
		all := s.queues
		s.queues = map[string]*queue{}
		s.mu.Unlock()
		for _, q := range all { // last, so they still get what the apps wrote
			q.cancel()
			<-q.done
		}
	}()
	look := time.NewTicker(s.tm.look)
	defer look.Stop()
	for {
		targets, err := s.targets(ctx)
		var apps []core.App
		if err == nil && len(targets) > 0 {
			apps, err = s.o.Store.Apps(ctx)
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("the places logs are sent to cannot be read", "err", err)
			}
		} else {
			s.arrange(context.WithoutCancel(ctx), targets)
			want := map[string]string{}
			for _, a := range apps {
				if slices.ContainsFunc(targets, func(t target) bool { return t.wants(a.ID) }) {
					want[a.ID] = a.Slug
				}
			}
			for id, f := range from {
				if want[id] != f.name {
					f.cancel()
					<-f.done
					delete(from, id)
				}
			}
			for id, name := range want {
				if from[id] != nil {
					continue
				}
				fctx, cancel := context.WithCancel(ctx)
				f := &source{name: name, cancel: cancel, done: make(chan struct{})}
				from[id] = f
				go func() {
					defer close(f.done)
					s.o.Follow(fctx, id, func(service, text string) { s.hand(id, line{at: time.Now(), app: name, service: service, text: text}) })
				}()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-look.C:
		case <-s.wake:
		}
	}
}

func (s *Service) hand(appID string, l line) {
	if strings.TrimSpace(l.text) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.queues {
		if q.t.wants(appID) {
			q.add(l)
		}
	}
}

// arrange gives every target in use a queue. ctx is not the one of Run: the queues end after the apps.
func (s *Service) arrange(ctx context.Context, targets []target) {
	s.mu.Lock()
	var stop []*queue
	for id, q := range s.queues {
		i := slices.IndexFunc(targets, func(t target) bool { return t.ID == id && t.Enabled && t.same(q.t) })
		if i < 0 {
			stop = append(stop, q)
			delete(s.queues, id)
			continue
		}
		q.t = targets[i] // its apps may be others; the sender itself does not look at them
	}
	for _, t := range targets {
		if !t.Enabled || s.queues[t.ID] != nil {
			continue
		}
		qctx, cancel := context.WithCancel(ctx)
		q := &queue{t: t, cancel: cancel, done: make(chan struct{}), more: make(chan struct{}, 1), told: s.o.Store.Told(ctx, scope(t.ID))}
		s.queues[t.ID] = q
		go s.run(qctx, q, t)
	}
	s.mu.Unlock()
	for _, q := range stop {
		q.cancel()
		<-q.done
	}
}

func scope(id string) string { return "logs:" + id }

func (s *Service) targets(ctx context.Context) ([]target, error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT id, name, kind, address, secret_enc, apps, audit, audit_seen, enabled, created_at FROM log_targets ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []target{}
	for rows.Next() {
		var t target
		var apps, sealed string
		if err := rows.Scan(&t.ID, &t.Name, &t.Kind, &t.Address, &sealed, &apps, &t.Audit, &t.seen, &t.Enabled, &t.CreatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(apps), &t.Apps); err != nil {
			return nil, err
		}
		if t.HasSecret = sealed != ""; t.HasSecret {
			if t.secret, err = s.o.Store.Box.Open(scope(t.ID), sealed); err != nil {
				slog.Error("the key for a log service cannot be read", "name", t.Name, "err", err)
				t.Enabled = false
			}
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/log-targets", httpx.Need(core.CapSettings))
	g.GET("", s.list)
	g.POST("", s.o.Confirm, s.save)
	g.PUT("/:id", s.o.Confirm, s.save)
	g.DELETE("/:id", s.o.Confirm, s.delete)
	g.POST("/:id/test", s.test)
}

var errSeesTooLittle = &core.Error{Status: 403, Code: "needs_all_apps", Field: "apps", Message: core.T(
	"This place gets the logs of apps that your role does not see. You can pause it or delete it. For everything else ask an administrator.",
	"Bu yer, rolünüzün görmediği uygulamaların günlüklerini alıyor. Onu duraklatabilir ya da silebilirsiniz. Diğer her şey için bir yöneticiye başvurun.")}

// unseen tells whether t gets logs of apps that p may not see. No apps in t means all, also those to come.
func unseen(p *core.Principal, t target, apps []core.App) bool {
	if len(t.Apps) == 0 && p.AppLevel(core.GrantAny, "") < core.LevelView {
		return true
	}
	return slices.ContainsFunc(apps, func(a core.App) bool {
		return (len(t.Apps) == 0 || slices.Contains(t.Apps, a.ID)) && p.LevelOn(a) < core.LevelView
	})
}

func (s *Service) list(c *gin.Context) {
	all, err := s.targets(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	apps, err := s.o.Store.Apps(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	type view struct {
		target
		Unseen bool   `json:"unseen"` // it gets logs of apps this person may not see
		State  *State `json:"state"`  // null while nothing is sent
	}
	out := make([]view, len(all))
	s.mu.Lock()
	for i, t := range all {
		if out[i].Unseen = unseen(httpx.User(c), t, apps); out[i].Unseen {
			t.Apps = slices.DeleteFunc(slices.Clone(t.Apps), func(id string) bool {
				return !slices.ContainsFunc(apps, func(a core.App) bool { return a.ID == id && httpx.User(c).LevelOn(a) >= core.LevelView })
			})
		}
		out[i].target = t
		if q := s.queues[t.ID]; q != nil {
			q.mu.Lock()
			now := q.state
			q.mu.Unlock()
			out[i].State = &now
		}
	}
	s.mu.Unlock()
	httpx.OK(c, gin.H{"items": out, "all": !unseen(httpx.User(c), target{}, apps)})
}

type draft struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Address string   `json:"address"`
	Secret  *string  `json:"secret"` // left out = as it is
	Apps    []string `json:"apps"`
	Audit   bool     `json:"audit"`
	Enabled bool     `json:"enabled"`
}

func (s *Service) save(c *gin.Context) {
	var in draft
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, id := c.Request.Context(), c.Param("id")
	t, isNew, err := s.checked(ctx, httpx.User(c), id, in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	sealed := ""
	if t.secret != "" {
		sealed = s.o.Store.Box.Seal(scope(t.ID), t.secret)
	}
	apps, err := json.Marshal(t.Apps)
	if err == nil {
		_, err = s.o.Store.DB.ExecContext(ctx, `INSERT INTO log_targets AS t (id, name, kind, address, secret_enc, apps, audit, audit_seen, enabled, created_at)
			VALUES (?,?,?,?,?,?,?,(SELECT COALESCE(MAX(id), 0) FROM audit_log),?,?)
			ON CONFLICT (id) DO UPDATE SET name=excluded.name, kind=excluded.kind, address=excluded.address, secret_enc=excluded.secret_enc, apps=excluded.apps, enabled=excluded.enabled,
			audit=excluded.audit, audit_seen=CASE WHEN t.audit=1 THEN t.audit_seen ELSE excluded.audit_seen END`, // it begins with what happens from now on
			t.ID, t.Name, t.Kind, t.Address, sealed, string(apps), t.Audit, t.Enabled, t.CreatedAt)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.again()
	s.o.Audit.Record(ctx, httpx.User(c), "logs.target", "settings", t.ID, map[string]any{"name": t.Name, "kind": t.Kind, "new": isNew, "on": t.Enabled, "audit": t.Audit})
	httpx.OK(c, gin.H{"id": t.ID})
}

// checked turns what a person sent into a target.
func (s *Service) checked(ctx context.Context, p *core.Principal, id string, in draft) (t target, isNew bool, err error) {
	all, err := s.targets(ctx)
	if err != nil {
		return t, false, err
	}
	apps, err := s.o.Store.Apps(ctx)
	if err != nil {
		return t, false, err
	}
	if id == "" {
		if len(all) >= maxTargets {
			return t, true, core.Conflict("too_many", core.Tf("There can be at most %d.", "En fazla %d tane olabilir.", maxTargets))
		}
		t, isNew = target{ID: core.NewID("log"), CreatedAt: core.Now()}, true
	} else if i := slices.IndexFunc(all, func(t target) bool { return t.ID == id }); i >= 0 {
		t = all[i]
	} else {
		return t, false, core.ErrNotFound
	}
	if !isNew && unseen(p, t, apps) {
		if in.Enabled || in.Kind != t.Kind || in.Address != t.Address || in.Secret != nil {
			return t, false, errSeesTooLittle
		}
		t.Enabled = false // and nothing else changes
		return t, false, nil
	}
	address, err := cleanAddress(in.Kind, in.Address)
	if err != nil {
		return t, isNew, err
	}
	// A saved key belongs to the place it was given for: nobody gets it by sending it somewhere else.
	if in.Secret == nil && t.secret != "" && (address != t.Address || in.Kind != t.Kind) {
		return t, isNew, core.Bad("secret", "secret_again", core.T("The address is another one, so please type the key again.", "Adres değişti, bu yüzden anahtarı yeniden yazın."))
	}
	if in.Secret != nil {
		t.secret = strings.TrimSpace(*in.Secret)
		if len(t.secret) > 4000 || strings.ContainsFunc(t.secret, func(r rune) bool { return r < ' ' || r > '~' }) {
			return t, isNew, core.Bad("secret", "bad_secret", core.T("This key contains characters that cannot be sent. Copy it again.", "Bu anahtarda gönderilemeyen karakterler var. Yeniden kopyalayın."))
		}
	}
	if in.Kind == kindSyslog {
		t.secret = ""
	}
	t.Name = strings.TrimSpace(in.Name)
	if t.Name == "" || len(t.Name) > 80 {
		return t, isNew, core.Bad("name", "missing_name", core.T("Please give it a name.", "Lütfen bir ad verin."))
	}
	if in.Audit && !p.Can(core.CapAudit) {
		return t, isNew, core.ErrForbidden // or this would be a way to read the list without the right to see it
	}
	t.Kind, t.Address, t.Enabled, t.Audit, t.Apps = in.Kind, address, in.Enabled, in.Audit, []string{}
	if len(in.Apps) > 0 {
		for _, a := range apps {
			if slices.Contains(in.Apps, a.ID) && p.LevelOn(a) >= core.LevelView {
				t.Apps = append(t.Apps, a.ID)
			}
		}
		if len(t.Apps) == 0 { // or it would suddenly mean all of them
			return t, isNew, core.Bad("apps", "no_apps", core.T("Choose at least one app.", "En az bir uygulama seçin."))
		}
	} else if unseen(p, t, apps) {
		return t, isNew, &core.Error{Status: 403, Code: errSeesTooLittle.Code, Field: "apps", Message: core.T(
			"Your role does not see every app, so choose the apps whose logs are sent.",
			"Rolünüz her uygulamayı görmüyor, bu yüzden günlükleri gönderilecek uygulamaları seçin.")}
	}
	return t, isNew, nil
}

func (s *Service) again() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) delete(c *gin.Context) {
	ctx, id := c.Request.Context(), c.Param("id")
	var name string
	err := s.o.Store.DB.QueryRowContext(ctx, `SELECT name FROM log_targets WHERE id=?`, id).Scan(&name)
	if err == nil {
		_, err = s.o.Store.DB.ExecContext(ctx, `DELETE FROM log_targets WHERE id=?`, id)
	}
	if err != nil {
		httpx.Fail(c, store.NotFound(err))
		return
	}
	s.again()
	s.o.Store.SetTold(ctx, scope(id), false)
	s.o.Audit.Record(ctx, httpx.User(c), "logs.target_delete", "settings", id, map[string]any{"name": name})
	httpx.OK(c, nil)
}

// test sends one line and tells what the other side said.
func (s *Service) test(c *gin.Context) {
	ctx := c.Request.Context()
	all, err := s.targets(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	i := slices.IndexFunc(all, func(t target) bool { return t.ID == c.Param("id") })
	if i < 0 {
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	if err := s.send(ctx, all[i], []line{{at: time.Now(), app: "gocker", text: "This is a test from Gocker."}}); err != nil {
		httpx.Fail(c, (&core.Error{Status: http.StatusBadGateway, Code: "not_delivered", Message: core.Tf(
			"The log service did not take the test line: %s", "Günlük hizmeti deneme satırını kabul etmedi: %s", err.Error())}).With(err))
		return
	}
	httpx.OK(c, nil)
}
