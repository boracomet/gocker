// Package proxy is the only part of Gocker that faces the internet. It sends every host name to its
// app, gets certificates by itself and shows visitors a friendly page when an app cannot answer.
package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/boracomet/gocker/internal/core"
)

const (
	hooksPath     = "/hooks/"
	challengePath = "/.well-known/acme-challenge/"
	off           = "off"
)

// Options configures New.
type Options struct {
	HTTPAddr  string // e.g. ":80"; "off" disables it
	HTTPSAddr string // e.g. ":443"; "off" disables it
	CertDir   string // certificates and the account key, readable by Gocker only; lies directly in the data folder
	HTTPSPort string // the port visitors use for https; "" = 443, also when a router passes that on to another port

	// Front lists the web servers that pass visitors on to Gocker. Only they are believed when they tell who the
	// visitor is and that he came over https. Names like blog.localhost do not work through them.
	Front []netip.Prefix

	Email     func() string // told to the certificate authority when the account is created; may be ""
	PanelHost func() string // the panel's public name, "" when it has none
	Panel     http.Handler
	HookHost  func() string // the name Git webhooks arrive at, "" when there is none
	Hooks     http.Handler

	StatusHost func() string // the name of the public status page, "" when there is none; may be nil
	Status     http.Handler

	OnCert func(host string, err error) // a host got its certificate, could not, or could not renew it; called once per change

	Own func() []string // every name of the panel, also those that lead to it in another way; may be nil

	Seen   func(Visit) // called after every request that went to an app; must be quick
	Shield Shield      // may be nil

	Company core.Company // signs visitors in where an app asks for that; nil = no app opens that way

	// PrivateHost is the panel's name in a private network, "" when it has none. It can only be proven with a DNS record.
	PrivateHost func() string
	DNS         Prover // makes such records; may be nil

	Kept      func(host string) *tls.Certificate // the certificate people brought along for a name, nil without; may be nil
	Authority func() core.Authority              // who gives out all others; may be nil

	ACME *acme.Client // directory address and HTTP client to use; nil = Let's Encrypt
}

// Prover shows the certificate authority that a name is ours with a DNS record. The real one is in cmd/gocker.
type Prover interface {
	Covers(host string) bool
	Prove(ctx context.Context, host, text string) (undo func(), err error)
}

// Proxy implements core.Router.
type Proxy struct {
	o         Options
	table     atomic.Pointer[table] // nil until the first Apply
	first     sync.Once
	known     chan struct{} // closed by the first Apply
	transport *transport
	buffers   buffers
	certs     *certs
	http      side
	https     side
	turn      turn
	log       *log.Logger
	requests  *crowd      // running requests
	visits    *meter      // of apps that limit them
	own       core.Lock   // signs the passes of Gocker's own checks
	conns     connections // open connections
	gates     gates       // ports for programs that do not speak HTTP

	retry time.Duration // between two tries to open a busy port
	grace time.Duration // for running requests when Gocker stops
	stall time.Duration // see stallTime
	quiet time.Duration // instead of quietTalk, for tests
	hold  time.Duration // instead of holdPage and holdRest, for tests
}

// New builds a proxy without any route. Run opens its ports.
func New(o Options) *Proxy {
	for _, a := range []*string{&o.HTTPAddr, &o.HTTPSAddr} {
		if *a == "" {
			*a = off
		}
	}
	p := &Proxy{
		o: o, transport: newTransport(), retry: 30 * time.Second, grace: 10 * time.Second, stall: stallTime,
		known: make(chan struct{}), requests: newCrowd(requestLimit()), visits: newMeter(), own: *core.NewLock(""),
		http:  side{addr: o.HTTPAddr, variable: "GOCKER_HTTP"},
		https: side{addr: o.HTTPSAddr, variable: "GOCKER_HTTPS"},
		// Strangers cause most of these lines (broken handshakes, closed tabs), so they stay out of the normal log.
		log: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
	}
	p.conns = connections{crowd: newCrowd(2 * requestLimit()), home: p.home, open: map[net.Conn]netip.Addr{}}
	p.certs = newCerts(o, certNeeds{name: p.certFor, hosts: p.certHosts, open: p.https.up.Load, kinds: p.checkKinds, byDNS: p.byDNS, kept: o.Kept, known: p.known})
	return p
}

// Apply replaces the whole table at once. Requests that already run finish on their old target.
func (p *Proxy) Apply(routes []core.Route) {
	p.table.Store(p.build(routes))
	p.first.Do(func() { close(p.known) })
	p.certs.wakeUp()
}

// Retry is for a person who had a name checked: the reason why it has no certificate may be gone, so a long
// wait is cut short, as far as the limits of the authority allow. Apply does not do that, because it is also
// called whenever an app crashes.
func (p *Proxy) Retry(host string) { p.certs.retry(cleanHost(host)) }

// CertsChanged is called when people added or removed a certificate of their own.
func (p *Proxy) CertsChanged() { p.certs.wakeUp() }

// TryAuthority signs up at an authority, so that a mistake is found before all names depend on it.
func (p *Proxy) TryAuthority(ctx context.Context, a core.Authority) error {
	if _, err := p.certs.issuer.register(ctx, a); err != nil {
		e, _ := explainCert(err)
		if e.Code == errNoCert.Code { // no name is meant yet
			e = errNotJoined.With(err)
		}
		slog.Warn("no account at the certificate authority", "url", a.URL, "err", err)
		return theirs(e)
	}
	return nil
}

// AuthorityChanged is called when another one is chosen. Certificates that work stay until they have to be renewed.
func (p *Proxy) AuthorityChanged() { p.certs.startOver() }

// Secure tells whether visitors reach a host over https right now.
func (p *Proxy) Secure(host string) bool {
	host = cleanHost(host)
	return p.https.up.Load() && p.wantsCert(host) && p.certs.usable(host)
}

// LocalURL is where an app answers on this machine. It is "" when plain http is switched off.
func (p *Proxy) LocalURL(slug string) string {
	if !p.http.on() {
		return ""
	}
	u := "http://" + slug + ".localhost"
	if port := p.http.port(); port != "80" {
		u += ":" + port
	}
	return u
}

// Status tells whether visitors can reach the proxy.
type Status struct {
	HTTP  Listener `json:"http"`
	HTTPS Listener `json:"https"`
}

// Listener is one of the proxy's two ports.
type Listener struct {
	Addr      string    `json:"addr"` // as configured, "off" when it is not used
	Listening bool      `json:"listening"`
	Problem   core.Text `json:"problem"` // why it does not listen, with what to do about it
}

// Status returns the state of both ports.
func (p *Proxy) Status() Status { return Status{HTTP: p.http.status(), HTTPS: p.https.status()} }

// Certificate is what is known about the certificate of one host.
type Certificate struct {
	Host      string    `json:"host"`
	ExpiresAt int64     `json:"expiresAt"` // unix milliseconds, 0 while there is none
	Error     core.Text `json:"error"`     // why there is none, or why it is about to end
	Own       bool      `json:"own"`       // people brought it along
	NextTry   int64     `json:"nextTry"`   // when Gocker asks for it again by itself, 0 while nothing is wrong or a try is due
}

// Certificates lists every host that should have a certificate, in alphabetical order.
func (p *Proxy) Certificates() []Certificate {
	if !p.https.on() {
		return []Certificate{}
	}
	return p.certs.list()
}

// ServeHTTP answers for both ports; a request over TLS has r.TLS set.
func (p *Proxy) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w := newAnswer(rw, p.stall)
	defer w.finish(r.ContentLength != 0)
	// Only "METHOD /path" makes sense here. This also refuses CONNECT and addresses such as "http:@other".
	if r.URL.Opaque != "" || !strings.HasPrefix(r.URL.Path, "/") || !goodHost(r.Host) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	v := p.visitor(r)
	from := p.home(v.addr)
	if !p.requests.enter(from) {
		showPage(w, r, pageBusy())
		return
	}
	defer p.requests.leave(from)

	host := cleanHost(r.Host)
	if p.https.on() && p.wantsCert(host) {
		if p.http.on() && strings.HasPrefix(r.URL.Path, challengePath) {
			p.certs.issuer.answerHTTP(w, r)
			return
		}
		// Without a certificate the visitor would only see an error of his browser.
		if !v.secure && p.https.up.Load() && p.certs.usable(host) {
			p.toHTTPS(w, r, host)
			return
		}
	}
	if p.o.Status != nil && host != "" && host == p.statusHost() && !p.isPanel(host) && host != p.hookHost() {
		p.status(w, r)
		return
	}
	to := p.place(host).at(r.URL.Path)
	if to != nil && to.local && !v.local {
		to = nil // *.localhost is for this machine; a stranger can write any name into a request
	}
	if to != nil && to.tunnel {
		to = nil // Cloudflare may ask its visitors who they are; nobody gets around that by coming here directly
	}
	panel := p.isPanel(host)
	switch {
	case p.o.Hooks != nil && host != "" && host == p.hookHost() && strings.HasPrefix(r.URL.Path, hooksPath):
		p.o.Hooks.ServeHTTP(w, r)
	case panel && r.TLS == nil:
		showPage(w, r, pageNeedsTLS())
	case panel && p.o.Panel != nil:
		p.o.Panel.ServeHTTP(w, r)
	case to == nil && p.table.Load() == nil:
		showPage(w, r, pageStarting()) // a 404 would tell search engines that the site is gone
	case to == nil:
		if p.o.Shield != nil {
			c := p.caller(r, "")
			if p.held(w, c) {
				return
			}
			p.o.Shield.Seen(c, http.StatusNotFound)
		}
		showPage(w, r, pageUnknown())
	case to.redirect != nil:
		sendOn(w, r, to.redirect)
	default:
		p.lead(w, r, to.app)
	}
}

// status shows the public status page. Whoever is shut out from the apps does not see it either.
func (p *Proxy) status(w *answer, r *http.Request) {
	if p.o.Shield != nil {
		c := p.caller(r, "")
		if p.held(w, c) {
			return
		}
		defer func() { p.o.Shield.Seen(c, w.status) }()
	}
	p.o.Status.ServeHTTP(w, r)
}

// lead brings a visitor to an app, past everything that may keep him out. The shield comes first: it also has to see who
// tries passwords at the door of the app.
func (p *Proxy) lead(w *answer, r *http.Request, to *app) {
	if p.o.Shield != nil && !p.ownCheck(r, to.id) {
		c := p.caller(r, to.id)
		if p.held(w, c) {
			return
		}
		w.door = true
		defer func() {
			c.Door, c.Wrong = w.door, w.wrong
			p.o.Shield.Seen(c, w.status)
		}()
	}
	if p.refuses(w, r, to) || p.paused(w, r, to) { // it has answered already
		return
	}
	if to.doze != nil {
		w.door = false
		now, leave := p.enter(w, r, to)
		defer leave()
		if now == nil {
			return
		}
		to = now
	}
	switch {
	case to.target == "":
		showPage(w, r, pageStopped(to.name))
	default:
		w.door = false
		p.pass(w, r, to)
	}
}

// pass gives a request to its app.
func (p *Proxy) pass(w *answer, r *http.Request, to *app) {
	var other spare
	path, door := r.URL.Path, to
	if to.trial != nil {
		if to, r = p.side(w, r, to); to == nil {
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), spareKey{}, &other))
	}
	if door.strip {
		r = r.WithContext(context.WithValue(r.Context(), prefix{}, door.path))
		r.URL = door.inner(r.URL)
	}
	if r.ContentLength != 0 {
		body := &upload{ReadCloser: r.Body, ctl: w.ctl, stall: p.stall, from: r}
		if isGRPC(r) && r.ContentLength < 0 { // a call says no length
			body.stall = quietCall
		}
		r.Body = body
		// Many apps answer one request after the other, so a slow sender would keep everybody else waiting.
		if 0 < r.ContentLength && r.ContentLength <= smallBody {
			b, err := io.ReadAll(body)
			if err != nil {
				showPage(w, r, pageIncomplete())
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
	}
	_ = w.ctl.EnableFullDuplex() // an app may answer while the upload still runs
	if p.o.Seen != nil {
		begin := time.Now()
		defer func() {
			took := max(time.Since(begin), 1) // the clock of Windows stands still during a quick answer
			if w.taken {                      // an open connection says nothing about how fast the app is
				took = 0
			}
			status := w.status
			if other.used {
				status = http.StatusBadGateway // the visitor noticed nothing, but this version did fail
			}
			p.o.Seen(Visit{AppID: to.id, Version: to.version, Path: path, Status: status, Bytes: w.sent, Took: took})
		}()
	}
	to.forward.ServeHTTP(w, r)
}

// Visit is one request that an app answered.
type Visit struct {
	AppID   string
	Version string // the deployment that answered, only while two of them run side by side
	Path    string
	Status  int // 0 when the visitor left before an answer
	Bytes   int64
	Took    time.Duration // 0 for connections that stay open, such as WebSockets
}

// sendOn leads a visitor to another address. The host comes from the owner alone: a path begins with a slash.
func sendOn(w http.ResponseWriter, r *http.Request, to *core.Redirect) {
	u := to.Target
	if to.KeepPath {
		u = strings.TrimSuffix(u, "/") + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			u += "?" + r.URL.RawQuery
		}
	}
	code := http.StatusFound
	w.Header().Set("Cache-Control", "no-store")
	if to.Permanent {
		code = http.StatusMovedPermanently
		w.Header().Set("Cache-Control", "max-age=3600") // browsers may keep a 301 for ever, but the owner can change it
	}
	http.Redirect(w, r, u, code)
}

// toHTTPS sends a visitor to the same page over a secure connection. host is one of our own names,
// so this cannot be used to send people somewhere else.
func (p *Proxy) toHTTPS(w http.ResponseWriter, r *http.Request, host string) {
	u := "https://" + host
	if port := p.o.HTTPSPort; port != "" && port != "443" {
		u += ":" + port
	}
	u += r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		u += "?" + r.URL.RawQuery
	}
	w.Header().Set("Cache-Control", "no-store") // browsers may keep a 308 for ever, but the owner can turn https off
	http.Redirect(w, r, u, http.StatusPermanentRedirect)
}

func (p *Proxy) panelHost() string   { return hostFrom(p.o.PanelHost) }
func (p *Proxy) hookHost() string    { return hostFrom(p.o.HookHost) }
func (p *Proxy) privateHost() string { return hostFrom(p.o.PrivateHost) }
func (p *Proxy) statusHost() string  { return hostFrom(p.o.StatusHost) }

func (p *Proxy) isPanel(host string) bool {
	return host != "" && (host == p.panelHost() || host == p.privateHost())
}

func hostFrom(f func() string) string {
	if f == nil {
		return ""
	}
	return cleanHost(f())
}
