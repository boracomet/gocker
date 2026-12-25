// Package notify tells people about things that happened: by mail, in a chat, through a webhook or an on-call service.
package notify

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/mail"
	"github.com/boracomet/gocker/internal/store"
)

// Options configures New.
type Options struct {
	Store    *store.Store
	Mail     core.Mailer
	Audit    core.Auditor
	PanelURL func() string
}

const (
	queueSize    = 128
	lineSize     = 200 // messages waiting for one channel
	repeatWindow = time.Minute
	testWindow   = 10 * time.Second
	testsPerHour = 20 // for each person
)

// message is an event on its way. Its ID and time are fixed when it happens, so every attempt sends the
// same words and a receiver can recognise a repeat.
type message struct {
	ID    string     `json:"id"`
	At    int64      `json:"at"`
	Event core.Event `json:"event"`
}

// Service implements core.Notifier and serves the channel settings of the panel.
type Service struct {
	store    *store.Store
	mail     core.Mailer
	audit    core.Auditor
	panelURL func() string
	queue    chan message
	client   *http.Client

	tests, channelTests *mail.Pace

	mu      sync.Mutex
	seen    map[string]time.Time     // recently accepted events, to say each thing once
	lines   map[string][]message     // for each channel ID with work to do, oldest first; the first one is being sent
	pokes   map[string]chan struct{} // for the same IDs: ends a long pause
	stopped bool                     // Run has ended

	// replaced by tests
	now                           func() time.Time
	allow                         func(netip.Addr) bool
	delays                        []time.Duration
	machine                       string
	telegram, pagerduty, pushover string
}

// New returns a service; Run delivers what Notify queues.
func New(o Options) *Service {
	s := &Service{
		store: o.Store, mail: o.Mail, audit: o.Audit, panelURL: o.PanelURL,
		queue: make(chan message, queueSize), seen: map[string]time.Time{}, lines: map[string][]message{}, pokes: map[string]chan struct{}{},
		tests: mail.NewPace(testsPerHour, time.Hour), channelTests: mail.NewPace(1, testWindow),
		now: time.Now, allow: publicAddr,
		delays:   []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute},
		telegram: "https://api.telegram.org", pagerduty: "https://events.pagerduty.com", pushover: "https://api.pushover.net", machine: mail.MachineName(),
	}
	s.client = newClient(func(ip netip.Addr) bool { return s.allow(ip) })
	return s
}

// Notify queues an event for the channels. A mail to one person goes straight into the outbox, a short write
// to the database: a warning about somebody's account must neither wait for slow channels nor get lost when
// Gocker stops. When the queue is full the event is dropped and logged.
func (s *Service) Notify(ctx context.Context, e core.Event) {
	// Two different things that happen in the same minute are both news; a repeat has the same words.
	key := strings.Join([]string{"event", e.Kind, e.Severity, e.AppID, e.UserID, e.Key, e.Title.EN}, "\x00")
	if e.UserID != "" {
		key += "\x00" + e.Body.EN // for example the address of a sign-in
	}
	if !s.first(key) {
		slog.Info("notification left out: the same one was sent a moment ago", "kind", e.Kind, "app", e.AppID)
		return
	}
	if e.UserID != "" {
		if !s.mailPerson(ctx, e) {
			s.forget(key)
		}
		// The team may want to know about new sign-ins, but never who or from where.
		if e.Kind != core.EventSignIn || !s.first("channel\x00"+e.Kind) {
			return
		}
		e = core.Event{
			Kind: e.Kind, Severity: e.Severity,
			Title: core.T("New sign-in to a Gocker account", "Bir Gocker hesabına yeni giriş yapıldı"),
			Body: core.T("Somebody signed in from a browser or address not seen before. If nobody expected this, check the activity list in the panel.",
				"Daha önce görülmemiş bir tarayıcıdan ya da adresten giriş yapıldı. Bunu kimse beklemiyorsa paneldeki işlem kayıtlarını kontrol edin."),
		}
	}
	if s.hasStopped() {
		slog.Warn("notification lost: Gocker is stopping", "kind", e.Kind, "app", e.AppID)
		return
	}
	select {
	case s.queue <- message{core.NewID("evt"), s.now().UnixMilli(), e}:
	default:
		s.forget(key)
		slog.Warn("notification dropped: too many are waiting", "kind", e.Kind, "app", e.AppID)
	}
}

func (s *Service) hasStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// first reports whether key was not seen within the last minute, and remembers it.
func (s *Service) first(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if at, ok := s.seen[key]; ok && now.Sub(at) < repeatWindow {
		return false
	}
	if len(s.seen) >= 4*queueSize {
		for k, at := range s.seen {
			if now.Sub(at) >= repeatWindow {
				delete(s.seen, k)
			}
		}
		if len(s.seen) >= 4*queueSize {
			clear(s.seen) // a flood of different events: a repeat is better than growing
		}
	}
	s.seen[key] = now
	return true
}

func (s *Service) forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seen, key)
}
