package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"maps"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/boracomet/gocker/internal/core"
)

const (
	patience     = 9 * time.Second    // how long a visitor waits for a new certificate; the server ends handshakes after 10
	checkEvery   = time.Minute        // how often the certificates are looked at
	tryTime      = 5 * time.Minute    // for one try
	recordTime   = 30 * time.Minute   // the same when it needs a DNS record: some companies publish one only after many minutes
	longestPause = 8 * 24 * time.Hour // no authority asks for more
	soonest      = 5 * time.Minute    // after a try that did not get as far as a check by the authority

	// Let's Encrypt allows 5 failed checks of a name and forgives one every 12 minutes. A try can cost two,
	// and one more when it begins with a DNS record; the authority then says itself how long to wait.
	allowedChecks = 5
	perTry        = 2
	forgivenIn    = 12 * time.Minute
)

// waits is how long a host is left alone after each failure in a row, always within the limit above. In the end
// it is a day: Let's Encrypt locks out a name after 1152 failures in a row, and only its owner can undo that.
var waits = []time.Duration{time.Minute, 15 * time.Minute, 2 * time.Hour, 24 * time.Hour}

var errNotOurs = errors.New("not one of our host names")

// certNeeds is what the certificates have to know about the rest of the proxy.
type certNeeds struct {
	name  func(host string) string // on its certificate, "" for a host that is not ours
	hosts func() []string
	open  func() bool                        // whether the https port is open; without it a try can only fail
	kinds func(host string) []string         // of checks that can work
	byDNS func(host string) bool             // whether we make its records ourselves; may be nil
	kept  func(host string) *tls.Certificate // one that people brought along for a name, also one that has ended; may be nil
	known <-chan struct{}                    // closed when the first table is here
}

// certs gets certificates before the first visitor needs them and renews them in time, keeps failing hosts
// away from the certificate authority for a while, and tells what happened.
type certs struct {
	certNeeds
	issuer *issuer
	files  certFiles
	report func(host string, err error)
	wake   chan struct{}
	life   context.Context // ends with Run and takes requests to the authority with it
	end    context.CancelFunc
	busy   sync.WaitGroup

	// Replaced in tests.
	issue  func(ctx context.Context, host string) ([]byte, error)
	lookup func(ctx context.Context, host string) ([]string, error)
	now    func() time.Time

	mu     sync.Mutex
	state  map[string]*certState
	pauses map[string]pause // as in the file
	era    int              // grows when another authority is chosen
}

// pause is what the authority wants from us for a host. It outlives Gocker: one that starts again and again would
// otherwise run into the limits.
type pause struct {
	Asked   time.Time `json:"asked,omitzero"`
	Settled time.Time `json:"settled,omitzero"`
	Code    string    `json:"code"` // of what went wrong, and the words for the owner
	Why     core.Text `json:"why"`
}

// certState is what we know about one host.
type certState struct {
	cert    *tls.Certificate // what visitors get, nil while there is none
	unsaved []byte           // its file, while the disk does not take it
	cause   *core.Error      // why the last try failed, nil when it did not
	told    string           // what OnCert heard last
	running chan struct{}    // closed when the try that runs now has ended
	fails   int
	last    time.Time // end of the last try
	next    time.Time // no try before this
	asked   time.Time // until then the authority wants to be left alone; nothing may shorten that
	settled time.Time // when the authority has forgiven all failed checks
}

func newCerts(o Options, needs certNeeds) *certs {
	c := &certs{
		certNeeds: needs, issuer: newIssuer(o, needs.kinds), files: certFiles(o.CertDir), report: o.OnCert,
		wake: make(chan struct{}, 1), state: map[string]*certState{}, lookup: net.DefaultResolver.LookupHost,
		// Without Round a machine that slept would count the days wrong.
		now: func() time.Time { return time.Now().Round(0) },
	}
	c.issue = c.issuer.issue
	c.pauses = c.files.pauses()
	c.life, c.end = context.WithCancel(context.Background())
	return c
}

func (c *certs) tlsConfig() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: c.get, NextProtos: []string{"h2", "http/1.1", acme.ALPNProto}}
}

// get is called for every handshake.
func (c *certs) get(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	ctx, cancel := context.WithTimeout(hello.Context(), patience)
	defer cancel()
	host := cleanHost(hello.ServerName)
	if host != "" && c.name(host) == "" {
		select { // right after the start nobody knows yet which names are ours
		case <-c.known:
		case <-ctx.Done():
		}
	}
	if c.name(host) == "" {
		return nil, errNotOurs
	}
	if len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == acme.ALPNProto {
		return c.issuer.answerTLS(host) // the authority checks that the name leads here
	}
	own := c.own(host)
	if own != nil && c.now().Before(own.Leaf.NotAfter) {
		return own, nil
	}
	c.mu.Lock()
	name := c.best(host)
	if own != nil && !c.good(name) { // a visitor can still decide to go on with that one
		c.start(name, c.of(name))
		c.mu.Unlock()
		return own, nil
	}
	c.mu.Unlock()
	return c.obtain(ctx, name)
}

// own is what people brought along for a name, nil without.
func (c *certs) own(host string) *tls.Certificate {
	if c.kept == nil {
		return nil
	}
	return c.kept(host)
}

// shown is the certificate behind a name and what its owner should know about it.
func (c *certs) shown(host string, s *certState) (cert *tls.Certificate, e *core.Error, own bool) { // c.mu is held
	mine, now := c.own(host), c.now()
	switch {
	case mine != nil && now.Before(mine.Leaf.NotAfter):
		if EndsSoon(mine.Leaf, now) {
			e = errOwnEnds
		}
		return mine, e, true
	case mine != nil && (s == nil || s.cert == nil || !now.Before(s.cert.Leaf.NotAfter)):
		var why *core.Error
		if s != nil {
			why = s.cause
		}
		return mine, because(errOwnEnded, why), true
	case s == nil:
		return nil, nil, false
	}
	return s.cert, s.problem(now), false
}

// EndsSoon tells that somebody should look for the next certificate: a month before the end, or in the last third of a
// shorter life.
func EndsSoon(leaf *x509.Certificate, now time.Time) bool {
	return leaf.NotAfter.Sub(now) < min(leaf.NotAfter.Sub(leaf.NotBefore)/3, 30*24*time.Hour)
}

// of returns the state of a wanted host. The first time it looks for a certificate on the disk.
func (c *certs) of(host string) *certState { // c.mu is held
	s := c.state[host]
	if s == nil {
		s = &certState{cert: c.files.cert(host, c.now())}
		c.state[host] = s
		c.resume(host, s)
	}
	return s
}

// resume goes on with a pause from before the start. It leaves the shorter waits out: who repairs something and starts
// Gocker again wants to see at once whether it helped.
func (c *certs) resume(host string, s *certState) { // c.mu is held
	p, now := c.pauses[host], c.now()
	if later(p.Asked, p.Settled).After(now.Add(longestPause)) {
		return // the clock was wrong then
	}
	s.asked, s.settled = p.Asked, p.Settled
	if next := later(s.asked, s.affordable()); next.After(now) {
		s.next, s.last, s.cause = next, now, errLimited
		if p.Code != "" {
			s.cause = core.Unavailable(p.Code, p.Why)
		}
	}
}

// keepPause writes down what has to outlive Gocker, only when it changed.
func (c *certs) keepPause(host string, s *certState) { // c.mu is held
	now := c.now()
	was := len(c.pauses)
	maps.DeleteFunc(c.pauses, func(_ string, p pause) bool { return !p.Asked.After(now) && !p.Settled.After(now) })
	p := pause{Asked: s.asked, Settled: s.settled}
	if s.cause != nil {
		p.Code, p.Why = s.cause.Code, s.cause.Message
	}
	if p.Asked.After(now) || p.Settled.After(now) {
		c.pauses[host] = p
	} else if len(c.pauses) == was {
		return
	}
	if err := c.files.keepPauses(c.pauses); err != nil {
		slog.Warn("the waits for certificates were not saved", "err", err)
	}
}

// usable tells whether visitors can be sent to https.
func (c *certs) usable(host string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	name := c.best(host)
	if own := c.own(host); name != "" && own != nil && c.now().Before(own.Leaf.NotAfter) {
		return true
	}
	return name != "" && c.good(name)
}

// best is the name on the certificate a host gets now. When names begin or cease to share one, the new certificate is
// not there yet, but the one from before still works.
func (c *certs) best(host string) string { // c.mu is held
	name := c.name(host)
	if name == "" {
		return ""
	}
	for _, n := range []string{name, host, core.StarOf(host)} {
		if n != "" && c.good(n) {
			return n
		}
	}
	return name
}

// good remembers nothing about a name without a certificate: a star covers more names than anybody could count.
func (c *certs) good(name string) bool { // c.mu is held
	s := c.state[name]
	if s == nil {
		cert := c.files.cert(name, c.now())
		if cert == nil {
			return false
		}
		s = &certState{cert: cert}
		c.state[name] = s
		c.resume(name, s)
	}
	return s.cert != nil && c.now().Before(s.cert.Leaf.NotAfter)
}

// obtain returns the certificate of a host. All callers share one try, which goes on when they leave.
func (c *certs) obtain(ctx context.Context, host string) (*tls.Certificate, error) {
	c.mu.Lock()
	s := c.of(host)
	if s.cert == nil {
		if running := c.start(host, s); running != nil {
			c.mu.Unlock()
			select {
			case <-running:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			c.mu.Lock()
		}
	}
	defer c.mu.Unlock()
	switch {
	case s.cert != nil:
		return s.cert, nil
	case s.cause != nil:
		return nil, s.cause
	}
	return nil, context.Canceled // Gocker is stopping
}

// start begins a try, or joins the one that runs. It returns nil when it is too early for another one.
func (c *certs) start(host string, s *certState) <-chan struct{} { // c.mu is held
	if s.running != nil {
		return s.running
	}
	now := c.now()
	// When the last try lies in the future, the clock was corrected and the wait means nothing.
	if (now.Before(s.next) && !now.Before(s.last)) || c.life.Err() != nil {
		return nil
	}
	running := make(chan struct{})
	s.running = running
	era := c.era
	c.busy.Go(func() { c.try(host, s, era) })
	return running
}

// try asks once and records the result.
func (c *certs) try(host string, s *certState, era int) {
	data, cert, err := c.ask(host)
	var full error
	if err == nil {
		full = c.files.write(host, data)
	}
	stopping := c.life.Err() != nil

	c.mu.Lock()
	close(s.running)
	s.running = nil
	if err != nil && (stopping || era != c.era) { // it says nothing about the host
		c.mu.Unlock()
		c.wakeUp()
		return
	}
	s.last = c.now()
	if err != nil {
		c.failed(host, s, err)
	} else {
		s.cert, s.cause, s.unsaved, s.fails = cert, nil, nil, 0
		// With a wrong clock a new certificate can look old. Without this it would be renewed again and again.
		s.next = s.last.Add(cert.Leaf.NotAfter.Sub(cert.Leaf.NotBefore) / 6)
		if full != nil { // used all the same: the authority only gives out a few per week
			s.unsaved = data
			slog.Error("a certificate could not be saved", "host", host, "err", full)
		}
	}
	c.keepPause(host, s)
	tell := c.news(host, s)
	c.mu.Unlock()
	tell()
}

// failed decides when the next try may be.
func (c *certs) failed(host string, s *certState, err error) { // c.mu is held
	e, asked := explainCert(err)
	if c.issuer.elsewhere() {
		e = theirs(e)
	}
	var checks *checksFailed
	if errors.As(err, &checks) {
		if s.settled.Before(s.last) {
			s.settled = s.last
		}
		s.settled = s.settled.Add(time.Duration(checks.count) * forgivenIn)
	}
	switch {
	case asked > 0:
		s.asked = s.last.Add(asked)
		s.next = s.asked
	case isCheap(e):
		s.next = s.last.Add(soonest)
	default:
		s.next = s.last.Add(waits[min(s.fails, len(waits)-1)])
		s.fails++
	}
	if s.cause == nil || !errors.Is(e, errLimited) { // "wait" does not tell the owner what to repair
		s.cause = e
	}
	slog.Warn("no certificate", "host", host, "renewal", s.cert != nil, "code", e.Code, "next", s.next.Format(time.DateTime), "err", err)
}

// affordable is when a try can fail without running into the limit.
func (s *certState) affordable() time.Time {
	return s.settled.Add(-(allowedChecks - perTry) * forgivenIn)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// ask gets a certificate. A name that does not exist is not taken to the authority: that would only
// use up the few failures it allows.
func (c *certs) ask(host string) ([]byte, *tls.Certificate, error) {
	if c.byDNS == nil || !c.byDNS(host) {
		if core.IsStar(host) {
			return nil, nil, errStar
		}
		ctx, cancel := context.WithTimeout(c.life, 10*time.Second)
		_, err := c.lookup(ctx, host)
		cancel()
		var dns *net.DNSError
		if errors.As(err, &dns) && dns.IsNotFound {
			return nil, nil, errNoName.With(err)
		}
	}
	limit := tryTime
	if c.byDNS != nil && c.byDNS(host) {
		limit = recordTime
	}
	ctx, cancel := context.WithTimeout(c.life, limit)
	defer cancel()
	data, err := c.issue(ctx, host)
	if err != nil {
		return nil, nil, err
	}
	cert, err := readPair(host, data)
	return data, cert, err
}

// problem is what the owner of a host should know, nil when all is well.
func (s *certState) problem(now time.Time) *core.Error {
	if s.cert == nil {
		return s.cause
	}
	leaf := s.cert.Leaf
	switch left := leaf.NotAfter.Sub(now); {
	case left <= 0:
		return because(errExpired, s.cause)
	case left < leaf.NotAfter.Sub(leaf.NotBefore)/6:
		return because(errNotRenewed, s.cause)
	case s.unsaved != nil:
		return errNotSaved
	}
	return nil
}

// due tells whether a new certificate is needed: 30 days or a third of its life before the end. This looks at
// the clock on the wall every time, because timers stand still while a machine sleeps.
func (s *certState) due(now time.Time) bool {
	if s.cert == nil {
		return true
	}
	return EndsSoon(s.cert.Leaf, now)
}

// news returns the function that tells OnCert, which does nothing when there is nothing new.
func (c *certs) news(host string, s *certState) func() { // c.mu is held
	word, err := "ok", error(nil)
	cert, e, _ := c.shown(host, s)
	if e != nil {
		word, err = e.Code, e
		if s.cause != nil {
			word += " " + s.cause.Code
		}
	} else if cert == nil {
		return func() {} // not tried yet
	}
	if word == s.told || c.report == nil {
		return func() {}
	}
	s.told = word
	return func() { c.report(host, err) }
}

// run looks after the certificates until ctx ends.
func (c *certs) run(ctx context.Context) {
	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	for {
		if c.open() {
			c.round(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
		case <-tick.C:
		}
	}
}

// round gets what is missing or about to end, one host after another. One that needs longer goes on beside the others.
func (c *certs) round(ctx context.Context) {
	for _, host := range c.hosts() {
		if ctx.Err() != nil {
			return
		}
		c.saveAgain(host)
		c.mu.Lock()
		s := c.of(host)
		var running <-chan struct{}
		own := c.own(host)
		if s.running == nil && s.due(c.now()) && (own == nil || !c.now().Before(own.Leaf.NotAfter)) {
			running = c.start(host, s)
		}
		tell := c.news(host, s)
		c.mu.Unlock()
		tell()
		if running != nil {
			select {
			case <-running:
			case <-time.After(tryTime):
			case <-ctx.Done():
				return
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for host, s := range c.state {
		if s.running == nil && c.name(host) == "" {
			delete(c.state, host)
		}
	}
}

// saveAgain writes a certificate the disk did not take before.
func (c *certs) saveAgain(host string) {
	c.mu.Lock()
	data := c.of(host).unsaved
	c.mu.Unlock()
	if data == nil || c.files.write(host, data) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.of(host); bytes.Equal(s.unsaved, data) {
		s.unsaved = nil
	}
}

// retry forgets the wait of a host, as far as the authority allows it.
func (c *certs) retry(host string) {
	c.mu.Lock()
	if s := c.state[host]; s != nil && s.cause != nil {
		early := later(s.asked, s.affordable())
		if !isCheap(s.cause) {
			early = later(early, s.last.Add(waits[0]))
		}
		if early.Before(s.next) {
			s.next = early
		}
		s.told = "" // whoever asked waits for an answer, also when it is the same again
	}
	c.mu.Unlock()
	c.wakeUp()
}

// startOver forgets every wait, because another authority is asked from now on.
func (c *certs) startOver() {
	c.mu.Lock()
	c.era++
	for _, s := range c.state {
		s.asked, s.settled, s.next, s.fails, s.cause, s.told = time.Time{}, time.Time{}, time.Time{}, 0, nil, ""
	}
	clear(c.pauses)
	if err := c.files.keepPauses(c.pauses); err != nil {
		slog.Warn("the waits for certificates were not saved", "err", err)
	}
	c.mu.Unlock()
	c.wakeUp()
}

func (c *certs) wakeUp() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *certs) list() []Certificate {
	hosts := c.hosts()
	out := make([]Certificate, 0, len(hosts))
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, host := range hosts {
		v := Certificate{Host: host}
		s := c.state[host]
		cert, e, own := c.shown(host, s)
		if v.Own = own; cert != nil {
			v.ExpiresAt = cert.Leaf.NotAfter.UnixMilli()
		}
		if e != nil {
			v.Error = e.Message
			if s != nil && e.Code != errOwnEnds.Code {
				v.NextTry = max(s.next.UnixMilli(), 0) // it has no time before the first try
			}
		}
		out = append(out, v)
	}
	return out
}

// stop ends every request to the authority and waits a moment for the tries that made them.
func (c *certs) stop() {
	c.mu.Lock() // no try starts after this
	c.end()
	c.mu.Unlock()
	done := make(chan struct{})
	go func() { c.busy.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}
