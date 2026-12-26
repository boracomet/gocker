// Package uptime asks web addresses again and again whether they still answer, and tells people when they do not.
package uptime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	statusNew  = "new"
	statusUp   = "up"
	statusDown = "down"

	slot      = 5 * time.Minute // history is kept in pieces of this length
	keep      = 30 * 24 * time.Hour
	parallel  = 8
	maxChecks = 200
	maxPage   = 1 << 20 // how much of a page is searched for the keyword
	certSoon  = 14 * 24 * time.Hour
)

type check struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Method    string    `json:"method"`
	Every     int       `json:"every"`   // seconds
	Timeout   int       `json:"timeout"` // seconds
	Expect    int       `json:"expect"`  // status; 0 = anything below 400
	Keyword   string    `json:"keyword"`
	Fails     int       `json:"fails"` // so many in a row count as down
	Enabled   bool      `json:"enabled"`
	Status    string    `json:"status"`
	Since     int64     `json:"since"` // of that status
	Failed    int       `json:"failed"`
	Error     core.Text `json:"-"`
	LastAt    int64     `json:"lastAt"`
	LastMs    int64     `json:"lastMs"`
	CertUntil int64     `json:"certUntil"`
	certTold  int64     // the end of the certificate people were warned about
	CreatedAt int64     `json:"createdAt"`
}

// Options is what New needs.
type Options struct {
	Store  *store.Store
	Notify core.Notifier
	Audit  core.Auditor

	Pass func(host, path string) *http.Cookie // opens a site of this panel that is not open to everybody; may be nil
	Well func() bool                          // the web server for the apps listens; may be nil

	// Refuses tells whether a server turns visitors of this page away with this status because its owner wants that; may be nil.
	Refuses func(ctx context.Context, host, path string, status int) bool

	// For the name of the status page; each may be nil.
	Free  func(ctx context.Context, typed, mine string) (host string, err error) // reads what a person typed, and refuses a name that somebody else uses
	Leads func(ctx context.Context, host string) (ok bool, message core.Text)
	Where func(host string) (url string, problem core.Text) // "" while visitors do not reach it over https, and why
}

// Service implements httpx.Module.
type Service struct {
	o    Options
	st   *store.Store
	now  func() time.Time
	wake chan struct{}
	http *http.Client

	mu   sync.Mutex
	busy map[string]bool // checks that run right now
	wg   sync.WaitGroup

	lifeWhy  core.Text // why the last sign of life did not arrive, guarded by mu
	lifeSoon chan struct{}

	knock   func(context.Context) bool // whether the internet can be reached
	line    sync.Mutex                 // guards what follows
	proved  bool                       // see settingOnline
	asked   time.Time                  // the last try of prove since the start
	knocked time.Time
	lost    time.Time // since when this machine has no internet

	chosen atomic.Pointer[statusPage]
	saving sync.Mutex            // one change of it at a time
	made   atomic.Pointer[facts] // what the page said last, nil until somebody opens it
	making sync.Mutex            // guards what follows
	broken error                 // why the page could not be made the last time
	tried  time.Time             // when that was
}

func New(o Options) *Service {
	s := &Service{o: o, st: o.Store, now: time.Now, wake: make(chan struct{}, 1), busy: map[string]bool{}, lifeSoon: make(chan struct{}, 1), knock: knock}
	s.http = client(nil)
	follow := s.http.CheckRedirect
	s.http.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		s.pass(r)
		return follow(r, via)
	}
	s.loadStatus()
	return s
}

// client opens a new connection for every look: a kept one would hide that nobody can connect any more.
func client(roots *x509.CertPool) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second, Control: httpx.NotHidden}
	return &http.Client{
		Transport: &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots}, TLSHandshakeTimeout: 10 * time.Second, MaxResponseHeaderBytes: 64 << 10},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if r.Context().Value(exact{}) != nil {
				return http.ErrUseLastResponse
			}
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

type exact struct{} // a certain status is expected, so a redirect is an answer like any other

const cols = `id, name, url, method, every, timeout, expect, keyword, fails, enabled, status, since, failed, error, last_at, last_ms, cert_until, cert_told, created_at`

func scan(row interface{ Scan(...any) error }) (c check, err error) {
	var why string
	err = row.Scan(&c.ID, &c.Name, &c.URL, &c.Method, &c.Every, &c.Timeout, &c.Expect, &c.Keyword, &c.Fails, &c.Enabled, &c.Status, &c.Since, &c.Failed, &why, &c.LastAt, &c.LastMs, &c.CertUntil, &c.certTold, &c.CreatedAt)
	if err == nil {
		c.Error, err = core.ReadText(why)
	}
	return c, err
}

func (s *Service) all(ctx context.Context) ([]check, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT `+cols+` FROM checks ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []check{}
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) one(ctx context.Context, id string) (check, error) {
	c, err := scan(s.st.DB.QueryRowContext(ctx, `SELECT `+cols+` FROM checks WHERE id=?`, id))
	return c, store.NotFound(err)
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run looks at every address when its time has come. Between two looks nothing happens at all.
func (s *Service) Run(ctx context.Context) {
	defer s.wg.Wait()
	s.wg.Go(func() { s.runLife(ctx) })
	slots := make(chan struct{}, parallel)
	var cleaned, rolled time.Time
	for {
		wait := time.Hour
		all, err := s.all(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("site checks not read", "err", err)
			}
			wait = time.Minute
		}
		for _, c := range all {
			if !c.Enabled {
				continue
			}
			due := time.UnixMilli(c.LastAt).Add(time.Duration(c.Every) * time.Second)
			if left := due.Sub(s.now()); left > 0 {
				wait = min(wait, left)
				continue
			}
			if !s.begin(c.ID) { // still running; its end wakes us
				continue
			}
			s.wg.Go(func() {
				defer s.poke()
				defer s.end(c.ID)
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
				case <-ctx.Done():
					return
				}
				if err := s.look(ctx, c); err != nil && ctx.Err() == nil {
					slog.Warn("site check not saved", "check", c.ID, "err", err)
				}
			})
		}
		if today := s.now().Truncate(day); !today.Equal(rolled) {
			if err := s.rollDays(ctx); err == nil {
				rolled = today
			} else if ctx.Err() == nil {
				slog.Warn("days of site checks not added up", "err", err)
			}
		}
		if s.now().Sub(cleaned) >= time.Hour && !rolled.IsZero() { // what is deleted here was added up before
			cleaned = s.now()
			for q, age := range map[string]time.Duration{`DELETE FROM check_history WHERE at < ?`: keep, `DELETE FROM check_incidents WHERE ended_at > 0 AND ended_at < ?`: shownDays * day} {
				if _, err := s.st.DB.ExecContext(ctx, q, cleaned.Add(-age).UnixMilli()); err != nil && ctx.Err() == nil {
					slog.Warn("old site checks not removed", "err", err)
				}
			}
		}
		t := time.NewTimer(max(wait, 200*time.Millisecond))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-s.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

func (s *Service) begin(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy[id] {
		return false
	}
	s.busy[id] = true
	return true
}

func (s *Service) end(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.busy, id)
}

// result is one look at an address. Why is empty when all is well.
type result struct {
	why       core.Text
	ms        int64
	certUntil int64
	public    bool // an address in the internet answered
	asleep    bool // the app sleeps, so nobody was asked
	away      bool // nothing answered, and it was not an address of a network of one's own
}

func (s *Service) ask(ctx context.Context, c check) (r result) {
	limit := time.Duration(c.Timeout) * time.Second
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if c.Expect != 0 {
		ctx = context.WithValue(ctx, exact{}, true)
	}
	var reached, public, private atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{ConnectDone: func(_, at string, err error) {
		out := outside(at)
		if !out {
			private.Store(true)
		}
		if err == nil {
			reached.Store(true)
			public.CompareAndSwap(false, out)
		}
	}})
	begin := time.Now()
	defer func() {
		r.ms, r.public = time.Since(begin).Milliseconds(), public.Load()
		r.away = !r.why.IsZero() && !reached.Load() && !private.Load()
	}()
	req, err := http.NewRequestWithContext(ctx, c.Method, c.URL, nil)
	if err != nil {
		r.why = core.T("The address is not valid.", "Adres geçerli değil.")
		return r
	}
	req.Header.Set("User-Agent", "Gocker-Uptime")
	s.pass(req)
	res, err := s.http.Do(req)
	if err != nil {
		r.why = reason(err, c.Timeout)
		return r
	}
	defer res.Body.Close()
	if res.TLS != nil && len(res.TLS.PeerCertificates) > 0 {
		r.certUntil = res.TLS.PeerCertificates[0].NotAfter.UnixMilli()
	}
	if res.Header.Get("Gocker-Asleep") != "" && len(res.Request.Cookies()) > 0 { // only our own web server knows this pass
		r.asleep = true
		return r
	}
	if res.StatusCode >= 400 && res.StatusCode != c.Expect && s.o.Refuses != nil && s.o.Refuses(ctx, res.Request.URL.Hostname(), res.Request.URL.Path, res.StatusCode) {
		return r // the server does what it was told, and more cannot be seen from here
	}
	if c.Expect != 0 && res.StatusCode != c.Expect {
		r.why = core.Tf("It answered with %d instead of %d.", "%[2]d yerine %[1]d yanıtını verdi.", res.StatusCode, c.Expect)
		return r
	}
	if c.Expect == 0 && res.StatusCode >= 400 {
		r.why = core.Tf("It answered with the error %d.", "%d hatasıyla yanıt verdi.", res.StatusCode)
		return r
	}
	if c.Keyword == "" {
		return r
	}
	page, err := io.ReadAll(io.LimitReader(res.Body, maxPage))
	if !strings.Contains(string(page), c.Keyword) {
		if err != nil {
			r.why = reason(err, c.Timeout)
			return r
		}
		r.why = core.Tf("The page does not contain “%s”.", "Sayfada “%s” yok.", c.Keyword)
	}
	return r
}

// pass shows our own web server who asks, also after it sent us on to another name.
func (s *Service) pass(req *http.Request) {
	req.Header.Del("Cookie")
	if s.o.Pass == nil {
		return
	}
	if pass := s.o.Pass(req.URL.Hostname(), req.URL.Path); pass != nil {
		req.AddCookie(pass)
	}
}

func reason(err error, seconds int) core.Text {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return core.Tf("It did not answer within %d seconds.", "%d saniye içinde yanıt vermedi.", seconds)
	case errors.As(err, &dns):
		return core.T("The name does not lead anywhere.", "Ad hiçbir yere götürmüyor.")
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return core.T("Its certificate has expired.", "Sertifikasının süresi dolmuş.")
	case errors.As(err, &cert):
		return core.T("Its certificate is not valid for this name.", "Sertifikası bu ad için geçerli değil.")
	case core.Refused(err):
		return core.T("Nothing listens at this address.", "Bu adreste dinleyen bir program yok.")
	}
	var full *url.Error
	if errors.As(err, &full) {
		err = full.Err // without the address, which can hold a secret
	}
	slog.Debug("site check failed", "err", err)
	return core.T("The connection failed.", "Bağlantı kurulamadı.")
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

// look asks once and writes down what came out.
func (s *Service) look(ctx context.Context, c check) error {
	r := s.ask(ctx, c)
	if ctx.Err() != nil {
		return nil
	}
	return s.settle(ctx, c, r)
}

// settle notes what a look found, unless it is this machine that has no internet.
func (s *Service) settle(ctx context.Context, c check, r result) error {
	if r.public {
		s.prove(ctx)
	}
	if r.away && c.Status != statusDown && s.offline(ctx) {
		return s.hold(ctx, c, noLine)
	}
	if r.asleep {
		return s.hold(ctx, c, sleeps)
	}
	return s.note(ctx, c, r)
}

func (s *Service) note(ctx context.Context, c check, r result) error {
	now, bad := s.now().UnixMilli(), !r.why.IsZero()
	next := c
	next.LastAt, next.LastMs, next.Error = now, r.ms, r.why
	if r.certUntil != 0 {
		next.CertUntil = r.certUntil
	}
	next.Failed = 0
	if bad {
		next.Failed = c.Failed + 1
	}
	switch {
	case bad && c.Status != statusDown && next.Failed >= c.Fails:
		next.Status, next.Since = statusDown, now
	case !bad && c.Status != statusUp:
		next.Status, next.Since = statusUp, now
	}
	warnCert := next.CertUntil != 0 && time.UnixMilli(next.CertUntil).Sub(s.now()) < certSoon && next.certTold != next.CertUntil && !bad
	if warnCert {
		next.certTold = next.CertUntil
	}
	at := s.now().Truncate(slot).UnixMilli()
	// The person may have changed or deleted the check while it ran: then this answer is about something else.
	res, err := s.st.DB.ExecContext(ctx, `UPDATE checks SET status=?, since=?, failed=?, error=?, last_at=?, last_ms=?, cert_until=?, cert_told=? WHERE id=? AND url=? AND enabled=1`,
		next.Status, next.Since, next.Failed, next.Error.JSON(), next.LastAt, next.LastMs, next.CertUntil, next.certTold, c.ID, c.URL)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	n, took := 0, r.ms
	if bad {
		n, took = 1, 0 // how long a failure took says nothing about the answer time
	}
	if _, err := s.st.DB.ExecContext(ctx, `INSERT INTO check_history (check_id, at, total, bad, ms) VALUES (?,?,1,?,?)
		ON CONFLICT (check_id, at) DO UPDATE SET total=check_history.total+1, bad=check_history.bad+excluded.bad, ms=check_history.ms+excluded.ms`, c.ID, at, n, took); err != nil {
		return err
	}
	if next.Status != c.Status {
		err = s.changed(ctx, c, next)
	}
	if warnCert {
		s.o.Notify.Notify(ctx, core.Event{Kind: core.EventCertificate, Severity: core.SeverityWarning, Link: "/sites", Key: c.ID,
			Title: core.Tf("The certificate of %s ends soon", "%s sertifikasının süresi yakında doluyor", c.Name),
			Body:  core.Tf("It is valid until %s. After that browsers warn every visitor.", "%s tarihine kadar geçerli. Sonrasında tarayıcılar her ziyaretçiyi uyarır.", time.UnixMilli(next.CertUntil).Format("2006-01-02"))})
	}
	return err
}

func (s *Service) changed(ctx context.Context, old, now check) error {
	if now.Status == statusDown {
		_, err := s.st.DB.ExecContext(ctx, `INSERT INTO check_incidents (id, check_id, started_at, error) VALUES (?,?,?,?)`, core.NewID("inc"), now.ID, now.Since, now.Error.JSON())
		s.o.Notify.Notify(ctx, core.Event{Kind: core.EventSiteDown, Severity: core.SeverityCritical, Link: "/sites", Key: now.ID,
			Title: core.Tf("%s cannot be reached", "%s açılmıyor", now.Name),
			Body:  core.Join(" ", now.Error, core.Plain(now.URL))})
		return err
	}
	if old.Status != statusDown {
		return nil
	}
	_, err := s.st.DB.ExecContext(ctx, `UPDATE check_incidents SET ended_at=? WHERE check_id=? AND ended_at=0`, now.Since, now.ID)
	s.o.Notify.Notify(ctx, core.Event{Kind: core.EventSiteUp, Severity: core.SeverityInfo, Link: "/sites", Key: now.ID,
		Title: core.Tf("%s works again", "%s yeniden çalışıyor", now.Name),
		Body:  core.Tf("It was away for %d minutes.", "%d dakika boyunca açılmadı.", max(1, (now.Since-old.Since)/60000))})
	return err
}
