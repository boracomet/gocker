// Package httpx holds the HTTP pieces every module shares: the guarded Gin engine,
// error answers, permission checks and live streams.
package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/lang"
)

const (
	principalKey = "gocker.principal"
	stillKey     = "gocker.still"
	networkKey   = "gocker.network"
)

// MaxBody is the largest JSON body the API reads.
const MaxBody = 1 << 20

// Module is a part of the panel that serves HTTP.
type Module interface {
	// Routes adds its handlers. open needs no sign-in, api does. Both live under /api/v1.
	Routes(open, api *gin.RouterGroup)
}

// Authenticator finds the person behind a request. It returns core.ErrUnauthorized when there is none.
type Authenticator interface {
	Authenticate(r *http.Request, ip string) (*core.Principal, error)
}

// Rechecker is an Authenticator that can tell later whether p still has exactly the rights it had when its
// request began. Asking does not count as activity, so an open page does not keep a session alive.
type Rechecker interface {
	Still(ctx context.Context, p *core.Principal) bool
}

// Options configures New.
type Options struct {
	Auth    Authenticator
	Net     core.NetPolicy
	Modules []Module
	Static  http.Handler // pages and assets: gets everything outside /api and /hooks
	Hooks   http.Handler // Git webhooks under /hooks/
	Dev     bool
}

// New builds the panel's handler.
func New(o Options) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.HandleMethodNotAllowed = true
	r.RedirectTrailingSlash = false // gin would answer before the checks below
	_ = r.SetTrustedProxies(nil)    // the address is the TCP peer, never a header
	r.Use(recovery(), headers(), limitBody(), guardNetwork(o.Net), guardOrigin())
	if o.Dev {
		r.Use(gin.LoggerWithWriter(gin.DefaultWriter))
	}
	open := r.Group("/api/v1")
	api := r.Group("/api/v1", requireUser(o.Auth))
	for _, m := range o.Modules {
		m.Routes(open, api)
	}
	r.NoRoute(func(c *gin.Context) {
		p := c.Request.URL.Path
		switch {
		case strings.HasPrefix(p, "/api/"):
			Fail(c, core.ErrNotFound)
		case strings.HasPrefix(p, "/hooks/") && o.Hooks != nil:
			c.Status(http.StatusOK)
			o.Hooks.ServeHTTP(c.Writer, c.Request)
		case o.Static != nil:
			c.Status(http.StatusOK)
			o.Static.ServeHTTP(c.Writer, c.Request)
		}
	})
	r.NoMethod(func(c *gin.Context) {
		Fail(c, &core.Error{Status: 405, Code: "method_not_allowed", Message: core.T("That is not possible here.", "Burada bu yapılamaz.")})
	})
	return r
}

func recovery() gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(nil, func(c *gin.Context, v any) {
		slog.Error("panic in a request", "path", c.FullPath(), "err", v, "stack", string(debug.Stack()))
		Fail(c, errors.New("panic"))
	})
}

func headers() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; object-src 'none'; base-uri 'none'; form-action 'self' https://github.com; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if strings.HasPrefix(c.Request.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		c.Next()
	}
}

// bodyTime is how long somebody may take to send a request's body.
var bodyTime = time.Minute

// limitBody gives a slow sender bodyTime. The server itself has no read timeout: Go would also cancel
// every request that takes longer, such as a live log or a large download.
func limitBody() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.ContentLength != 0 {
			_ = http.NewResponseController(c.Writer).SetReadDeadline(time.Now().Add(bodyTime))
		}
	}
}

// plainPolicy is a NetPolicy with a stricter rule for requests without TLS: opening the panel to the internet
// must not open it for passwords that anybody on the way can read.
type plainPolicy interface {
	AllowedPlain(ip netip.Addr) bool
}

func addressAllowed(p core.NetPolicy, r *http.Request, ip netip.Addr) bool {
	if strict, ok := p.(plainPolicy); ok && r.TLS == nil {
		return strict.AllowedPlain(ip)
	}
	return p.Allowed(ip)
}

// guardNetwork lets in only the addresses and host names the owner chose.
// Webhooks are exempt: they carry their own signature.
func guardNetwork(p core.NetPolicy) gin.HandlerFunc {
	return func(c *gin.Context) {
		if p == nil || strings.HasPrefix(c.Request.URL.Path, "/hooks/") {
			return
		}
		ip, err := netip.ParseAddr(c.RemoteIP())
		if err != nil || !addressAllowed(p, c.Request, ip.Unmap()) {
			refuse(c, &core.Error{Status: 403, Code: "address_not_allowed", Message: core.T("This panel does not accept connections from your address.", "Bu panel sizin adresinizden gelen bağlantıları kabul etmiyor.")})
			return
		}
		if !p.HostAllowed(hostOnly(c.Request.Host)) {
			refuse(c, &core.Error{Status: 421, Code: "host_not_allowed", Message: core.T("This panel does not answer to that address. Open it by its IP address, or add the name under Private access → Who can open it.", "Bu panel bu adrese yanıt vermiyor. IP adresiyle açın ya da adı Özel erişim → Kim açabilir bölümüne ekleyin.")})
			return
		}
		if ip.IsLoopback() && c.Request.TLS == nil && passedOn(c.Request) {
			refuse(c, &core.Error{Status: 403, Code: "address_not_allowed", Message: core.T("Another program on the server passes visitors on to this panel without saying which name they opened. Remove that rule, or let it pass on the name and add the name in Private access.", "Sunucudaki başka bir program ziyaretçileri, hangi adı açtıklarını bildirmeden bu panele aktarıyor. O kuralı kaldırın ya da adı da iletmesini sağlayıp Özel erişim bölümüne ekleyin.")})
			return
		}
		c.Set(networkKey, func() bool {
			return addressAllowed(p, c.Request, ip.Unmap()) && p.HostAllowed(hostOnly(c.Request.Host))
		})
	}
}

// refuse answers the program with JSON as always, and a person who typed the address with a page they can read.
func refuse(c *gin.Context, e *core.Error) {
	if strings.HasPrefix(c.Request.URL.Path, "/api/") || !strings.Contains(c.GetHeader("Accept"), "text/html") {
		Fail(c, e)
		return
	}
	locale := lang.Accept(c.Request.Header.Values("Accept-Language"))
	c.Data(e.Status, "text/html; charset=utf-8", []byte(`<!doctype html><html lang="`+lang.Tag(locale)+`"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Gocker</title>`+
		`<body style="font:17px/1.6 system-ui,sans-serif;max-width:34rem;margin:18vh auto;padding:0 1.5rem"><h1 style="font-size:1.4rem">Gocker</h1>`+
		`<p>`+html.EscapeString(e.Message.In(locale))+`</p>`))
	c.Abort()
}

// passedOn recognises a web server on this machine that forwards strangers to the panel: they all look like this
// machine. A name the owner added for such a server is fine; the machine's own names mean nobody decided it.
func passedOn(r *http.Request) bool {
	host := hostOnly(r.Host)
	_, err := netip.ParseAddr(host)
	if err != nil && host != "localhost" && host != "gocker.localhost" {
		return false
	}
	return slices.ContainsFunc([]string{"X-Forwarded-For", "Forwarded", "X-Real-Ip", "Cf-Connecting-Ip"}, func(h string) bool { return r.Header.Get(h) != "" })
}

func hostOnly(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.ToLower(strings.Trim(h, "[]"))
}

// guardOrigin stops other web sites from changing anything through a signed-in browser.
// Every change needs the X-Gocker header, which a foreign page cannot send, and a matching Origin when there is one.
func guardOrigin() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return
		}
		if strings.HasPrefix(c.Request.URL.Path, "/hooks/") || strings.HasPrefix(c.GetHeader("Authorization"), "Bearer ") {
			return
		}
		ok := c.GetHeader("X-Gocker") != ""
		if o := c.GetHeader("Origin"); ok && o != "" {
			u, err := url.Parse(o)
			ok = err == nil && strings.EqualFold(u.Host, c.Request.Host)
		}
		if !ok {
			Fail(c, &core.Error{Status: 403, Code: "bad_origin", Message: core.T("This request did not come from the panel.", "Bu istek panelden gelmedi.")})
		}
	}
}

func requireUser(a Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		p, err := a.Authenticate(c.Request, c.RemoteIP())
		if err != nil {
			Fail(c, err)
			return
		}
		if p.ReadOnly && c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			Fail(c, core.ErrForbidden)
			return
		}
		c.Set(principalKey, p)
		if r, ok := a.(Rechecker); ok {
			c.Set(stillKey, func() bool { return r.Still(c.Request.Context(), p) })
		}
	}
}

// Still reports whether the person has kept their rights since the request began. Requests can stay open long
// enough for an owner to take them away: while a body arrives slowly, and for hours on a live stream.
func Still(c *gin.Context) bool {
	if f, ok := c.Get(networkKey); ok && !f.(func() bool)() {
		return false // the owner has shut out this address since
	}
	f, ok := c.Get(stillKey)
	return !ok || f.(func() bool)()
}

// StillOn makes Still look at an app again too: it may have moved to a place that this person does not see.
func StillOn(c *gin.Context, app func(context.Context, string) (core.App, error), id string, may func(core.App) bool) {
	before, _ := c.Get(stillKey)
	c.Set(stillKey, func() bool {
		if f, ok := before.(func() bool); ok && !f() {
			return false
		}
		a, err := app(c.Request.Context(), id)
		if err != nil {
			return !errors.Is(err, core.ErrNotFound) // a database that is away for a moment takes nothing from anybody
		}
		return may(a)
	})
}

var errRightsChanged = &core.Error{Status: 403, Code: "rights_changed", Message: core.T("What you may do has just changed. Reload the page.", "Yapabilecekleriniz az önce değişti. Sayfayı yenileyin.")}

// User returns the signed-in person. Only valid on routes of the api group.
func User(c *gin.Context) *core.Principal {
	p, _ := c.Get(principalKey)
	u, _ := p.(*core.Principal)
	return u
}

// SetUser is for tests and for routes that sign somebody in.
func SetUser(c *gin.Context, p *core.Principal) { c.Set(principalKey, p) }

// Need refuses people whose role lacks a capability.
func Need(want core.Cap) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !User(c).Can(want) {
			Fail(c, core.ErrForbidden)
		}
	}
}

// OK answers 200 with JSON. A nil value answers {}.
func OK(c *gin.Context, v any) {
	if v == nil {
		v = struct{}{}
	}
	c.JSON(http.StatusOK, v)
}

// Fail ends the request with an error the page can show:
// {"error":{"code":"…","message":{"en":"…","tr":"…"},"field":"…"}}
func Fail(c *gin.Context, err error) {
	var e *core.Error
	if !errors.As(err, &e) {
		slog.Error("request failed", "method", c.Request.Method, "path", c.FullPath(), "err", err)
		e = errInternal
	} else if e.Err != nil && !errors.Is(e, core.ErrNotFound) {
		slog.Warn("request refused", "method", c.Request.Method, "path", c.FullPath(), "code", e.Code, "err", e.Err)
	}
	c.AbortWithStatusJSON(e.Status, gin.H{"error": gin.H{"code": e.Code, "message": e.Message, "field": e.Field}})
}

var errInternal = &core.Error{Status: 500, Code: "internal", Message: core.T("Something went wrong on our side. The details are in Gocker's log.", "Bizim tarafımızda bir sorun oldu. Ayrıntılar Gocker günlüğünde.")}

// Message is what people are told about an error on connections that Fail cannot answer.
func Message(err error) core.Text {
	var e *core.Error
	if !errors.As(err, &e) {
		e = errInternal
	}
	return e.Message
}

// Bind reads a JSON body into v. It answers the request itself and returns false when the body is not valid.
func Bind(c *gin.Context, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, MaxBody))
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == nil && d.More() {
		err = errors.New("more than one JSON value")
	}
	if err == nil {
		_ = http.NewResponseController(c.Writer).SetReadDeadline(time.Time{}) // the body is here, the work may take longer
		if !Still(c) {
			Fail(c, errRightsChanged)
			return false
		}
		return true
	}
	var e *core.Error
	if !errors.As(err, &e) {
		e = core.Bad("", "bad_json", core.T("The panel sent something we could not read. Reload the page and try again.", "Panel okuyamadığımız bir şey gönderdi. Sayfayı yenileyip tekrar deneyin.")).With(err)
	}
	Fail(c, e)
	return false
}

// pingEvery is how often a stream shows that it is alive and checks that the person may still see it.
var pingEvery = 20 * time.Second

// Stream sends server-sent events until the browser leaves, the channel closes, the person loses their rights
// or a message with Event "end" was sent.
func Stream(c *gin.Context, ch <-chan events.Message) {
	startStream(c)
	tick := time.NewTicker(pingEvery)
	defer tick.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-tick.C:
			if !Still(c) {
				return // the browser connects again by itself and is then checked like everybody
			}
			if _, err := io.WriteString(c.Writer, ": ping\n\n"); err != nil {
				return
			}
			c.Writer.Flush()
		case m, ok := <-ch:
			if !ok {
				return
			}
			if Send(c, m) != nil || m.Event == "end" {
				return
			}
		}
	}
}

func startStream(c *gin.Context) {
	h := c.Writer.Header()
	if h.Get("Content-Type") == "text/event-stream" {
		return
	}
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	// The server has a write timeout; a stream must outlive it.
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})
	c.Writer.WriteHeader(http.StatusOK)
	c.Writer.Flush()
}

// Send writes one event: "event: <name>\ndata: <json>\n\n".
func Send(c *gin.Context, m events.Message) error {
	startStream(c)
	b, err := json.Marshal(m.Data)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(c.Writer, "event: "+m.Event+"\ndata: "+string(b)+"\n\n"); err != nil {
		return err
	}
	c.Writer.Flush()
	return nil
}
