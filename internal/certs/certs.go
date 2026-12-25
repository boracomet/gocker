// Package certs keeps the certificates that people bring along themselves, warns before one ends, and remembers which
// authority gives out all others.
package certs

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/proxy"
	"github.com/boracomet/gocker/internal/store"
)

const (
	settingAuthority = "proxy.authority"

	lookEvery = time.Hour // timers stand still while a machine sleeps, so the clock is asked now and then
	lastWeek  = 7 * 24 * time.Hour
	most      = 200
)

// What people were told about a certificate, see row.told.
const (
	toldNothing = iota
	toldSoon
	toldLastWeek
	toldEnded
)

// Options is what New needs.
type Options struct {
	Store   *store.Store
	Audit   core.Auditor
	Notify  core.Notifier
	Confirm gin.HandlerFunc
}

// Service implements httpx.Module.
type Service struct {
	o  Options
	st *store.Store

	// Set these before Run.
	Changed      func(ctx context.Context)                         // other certificates count from now on
	Moved        func(ctx context.Context)                         // another authority does
	TryAuthority func(ctx context.Context, a core.Authority) error // signs up there

	mu        sync.Mutex // held while something is changed
	all       atomic.Pointer[[]*row]
	authority atomic.Pointer[core.Authority]
	wake      chan struct{}
	now       func() time.Time
}

// row is one certificate. cert is nil when its key cannot be read.
type row struct {
	id        string
	names     []string
	pair      core.KeptCert
	cert      *tls.Certificate
	told      int
	createdAt int64
}

// New reads what is kept.
func New(o Options) (*Service, error) {
	s := &Service{o: o, st: o.Store, wake: make(chan struct{}, 1), now: func() time.Time { return time.Now().Round(0) }}
	s.Changed, s.Moved = func(context.Context) {}, func(context.Context) {}
	if err := s.load(context.Background()); err != nil {
		return nil, err
	}
	a, err := s.readAuthority(context.Background())
	if err != nil {
		return nil, err
	}
	s.authority.Store(&a)
	return s, nil
}

func scope(id string) string { return "certificates:" + id + ":key" }

func (s *Service) load(ctx context.Context) error {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT id, names, chain, key_enc, told, created_at FROM certificates ORDER BY created_at, id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	all := []*row{}
	for rows.Next() {
		var r row
		var names, sealed string
		if err := rows.Scan(&r.id, &names, &r.pair.Chain, &sealed, &r.told, &r.createdAt); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(names), &r.names); err != nil {
			return err
		}
		if r.pair.Key, err = s.st.Box.Open(scope(r.id), sealed); err == nil {
			r.cert, err = pairOf(r.pair)
		}
		if err != nil { // the others still work
			slog.Error("the key of a certificate cannot be read", "names", r.names, "err", err)
			r.cert = nil
		}
		all = append(all, &r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.all.Store(&all)
	return nil
}

// best is the certificate for a name: one that works before one that has ended, then the one that lasts longest.
func (s *Service) best(host string) *row {
	var best *row
	for _, r := range *s.all.Load() {
		if r.cert != nil && r.cert.Leaf.VerifyHostname(host) == nil && (best == nil || r.cert.Leaf.NotAfter.After(best.cert.Leaf.NotAfter)) {
			best = r
		}
	}
	return best
}

// Kept returns the certificate people brought along for a name, also when it has ended, nil without. A name with a star
// is covered by one with the same star.
func (s *Service) Kept(host string) *tls.Certificate {
	if r := s.best(host); r != nil {
		return r.cert
	}
	return nil
}

// Pair is the same as text for a web server elsewhere, nil without or when it has ended.
func (s *Service) Pair(host string) *core.KeptCert {
	if r := s.best(host); r != nil && s.now().Before(r.cert.Leaf.NotAfter) {
		return &r.pair
	}
	return nil
}

// Authority is who gives out all other certificates.
func (s *Service) Authority() core.Authority { return *s.authority.Load() }

// kept is how the authority lies in the database.
type kept struct {
	URL    string `json:"url"`
	KeyID  string `json:"keyId,omitempty"`
	KeyEnc string `json:"keyEnc,omitempty"`
	Root   string `json:"root,omitempty"`
}

func (s *Service) readAuthority(ctx context.Context) (core.Authority, error) {
	var k kept
	if ok, err := s.st.Setting(ctx, settingAuthority, &k); err != nil || !ok {
		return core.Authority{}, err
	}
	a := core.Authority{URL: k.URL, KeyID: k.KeyID, Root: k.Root}
	if k.KeyEnc != "" {
		var err error
		if a.Key, err = s.st.Box.Open("setting:"+settingAuthority, k.KeyEnc); err != nil {
			slog.Error("the account key of the certificate authority cannot be read", "err", err)
		}
	}
	return a, nil
}

func (s *Service) keepAuthority(ctx context.Context, a core.Authority) error {
	k := kept{URL: a.URL, KeyID: a.KeyID, Root: a.Root}
	if a.Key != "" {
		k.KeyEnc = s.st.Box.Seal("setting:"+settingAuthority, a.Key)
	}
	if err := s.st.SetSetting(ctx, settingAuthority, k); err != nil {
		return err
	}
	s.authority.Store(&a)
	return nil
}

// Run warns before a certificate ends. Without any it only waits.
func (s *Service) Run(ctx context.Context) {
	for {
		s.look(ctx)
		var again <-chan time.Time
		if len(*s.all.Load()) > 0 {
			again = time.After(lookEvery)
		}
		select {
		case <-ctx.Done():
			return
		case <-again:
		case <-s.wake:
		}
	}
}

// stage is what people should have been told by now.
func (s *Service) stage(r *row) int {
	leaf, now := r.cert.Leaf, s.now()
	switch left := leaf.NotAfter.Sub(now); {
	case left <= 0:
		return toldEnded
	case left < min(lastWeek, leaf.NotAfter.Sub(leaf.NotBefore)/10):
		return toldLastWeek
	case proxy.EndsSoon(leaf, now):
		return toldSoon
	}
	return toldNothing
}

// replaced tells that a newer certificate covers every name of this one, so its end hurts nobody.
func (s *Service) replaced(r *row) bool {
	for _, n := range r.names {
		if b := s.best(n); b == nil || b == r || s.stage(b) != toldNothing {
			return false
		}
	}
	return true
}

func (s *Service) look(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ended := false
	for _, r := range *s.all.Load() {
		if r.cert == nil {
			continue
		}
		stage := s.stage(r)
		if stage <= r.told {
			continue
		}
		if _, err := s.st.DB.ExecContext(ctx, `UPDATE certificates SET told=? WHERE id=?`, stage, r.id); err != nil {
			slog.Error("a warning about a certificate was not written down", "err", err)
			return // rather late than every hour again
		}
		r.told = stage
		ended = ended || stage == toldEnded
		if s.replaced(r) || s.o.Notify == nil {
			continue
		}
		s.o.Notify.Notify(ctx, warning(r, stage))
	}
	if ended {
		s.Changed(ctx)
	}
}

func warning(r *row, stage int) core.Event {
	names := strings.Join(r.names[:min(3, len(r.names))], ", ")
	if len(r.names) > 3 {
		names += " …"
	}
	e := core.Event{
		Kind: core.EventCertificate, Severity: core.SeverityWarning, Link: "/settings/panel", Key: r.id,
		Title: core.Tf("The certificate of %s ends soon", "%s sertifikasının süresi yakında doluyor", names),
		Body: core.Tf("You added it yourself, so Gocker cannot renew it. It ends on %s. Add the new one in the settings before that.",
			"Onu siz eklediniz, bu yüzden Gocker yenileyemez. Süresi %s tarihinde doluyor. Yenisini o zamana kadar ayarlarda ekleyin.", r.cert.Leaf.NotAfter.UTC().Format(time.DateOnly)),
	}
	if stage == toldLastWeek {
		e.Severity = core.SeverityCritical
	}
	if stage == toldEnded {
		e.Severity = core.SeverityCritical
		e.Title = core.Tf("The certificate of %s has ended", "%s sertifikasının süresi doldu", names)
		e.Body = core.T("You added it yourself. Gocker now tries to get one by itself. Where that does not work, browsers warn every visitor until you add the new one in the settings.",
			"Onu siz eklediniz. Gocker artık kendisi bir sertifika almayı deniyor. Bunun olmadığı yerde, yenisini ayarlarda ekleyene kadar tarayıcılar her ziyaretçiyi uyarır.")
	}
	return e
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func issuerOf(r *row) string {
	return cmp.Or(r.cert.Leaf.Issuer.CommonName, strings.Join(r.cert.Leaf.Issuer.Organization, ", "))
}
