// Package mail sends Gocker's mails over SMTP, keeps them in an outbox until they are delivered,
// and checks whether a domain is set up to be trusted by mail providers.
package mail

import (
	"context"
	"crypto/x509"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Options configures New.
type Options struct {
	Store    *store.Store
	Audit    core.Auditor
	PanelURL func() string
	Confirm  gin.HandlerFunc // the *confirm* rule; without it nobody can change the settings
}

// Service implements core.Mailer and serves the mail settings of the panel.
type Service struct {
	store    *store.Store
	audit    core.Auditor
	panelURL func() string
	confirm  gin.HandlerFunc

	mu    sync.Mutex // serialises changes of the settings
	cfg   atomic.Pointer[config]
	wake  chan struct{} // tells Run there is something new
	hold  hold
	tests *Pace // test mails per person

	// replaced by tests
	now         func() time.Time
	dial        func(ctx context.Context, network, address string) (net.Conn, error)
	roots       *x509.CertPool
	queue, live waits // for mails in the outbox, and for the test mail somebody waits for
	resolver    resolver
	machine     string
}

// New loads the saved settings.
func New(o Options) *Service {
	s := &Service{
		store: o.Store, audit: o.Audit, panelURL: o.PanelURL, confirm: o.Confirm,
		wake: make(chan struct{}, 1), tests: NewPace(20, time.Hour),
		now: time.Now, dial: newDialer().DialContext, queue: patient, live: brisk,
		resolver: net.DefaultResolver, machine: MachineName(),
	}
	if s.confirm == nil {
		s.confirm = func(c *gin.Context) { httpx.Fail(c, errConfirm) }
	}
	c, err := s.loadSettings(context.Background())
	if err != nil {
		slog.Error("mail settings could not be read; mail stays off", "err", err)
		c = config{}
	}
	s.cfg.Store(&c)
	return s
}

func (s *Service) loadSettings(ctx context.Context) (config, error) {
	var saved struct {
		config
		LegacyUsername string `json:"username"`
	}
	if _, err := s.store.Setting(ctx, settingsKey, &saved); err != nil {
		return config{}, err
	}
	c := saved.config
	if saved.LegacyUsername != "" {
		if c.UsernameEnc == "" {
			c.UsernameEnc = s.store.Box.Seal(usernameScope, saved.LegacyUsername)
		}
		// Preserve delivery if the rewrite fails; the next start or save can retry it.
		if err := s.store.SetSetting(ctx, settingsKey, c); err != nil {
			slog.Error("mail settings could not be updated to encrypt the saved user name", "err", err)
		}
	}
	var err error
	if c.UsernameEnc != "" {
		c.Username, err = s.store.Box.Open(usernameScope, c.UsernameEnc)
	}
	return c, err
}

// Configured reports whether outgoing mail is set up.
func (s *Service) Configured() bool { return s.cfg.Load().ready() }

func (s *Service) wakeUp() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
