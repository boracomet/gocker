package proxy

import (
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"time"
)

// newTransport makes the connections to all apps. There is no limit per app: open WebSockets and live
// streams would use it up. Nothing here tries a request again; Go itself only does so when a kept
// connection turns out to be closed and the request has no body.
func newTransport() *transport {
	t := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 8,
		// Shorter than the 5 seconds after which Node.js and others close an unused connection, so a
		// request rarely meets a connection that is just being closed.
		IdleConnTimeout:        4 * time.Second,
		ExpectContinueTimeout:  time.Second,
		DisableCompression:     true, // pass on what the app sent instead of unpacking it
		MaxResponseHeaderBytes: 256 << 10,
	}
	return &transport{Transport: t, grpc: sync.OnceValue(func() *http.Transport {
		two := t.Clone()
		two.Protocols = new(http.Protocols)
		two.Protocols.SetUnencryptedHTTP2(true)
		return two
	})}
}

// transport speaks HTTP/1.1 with apps, which every app understands, except for gRPC: that only exists in HTTP/2.
type transport struct {
	*http.Transport
	grpc func() *http.Transport
}

func (t *transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if isGRPC(r) {
		return t.grpc().RoundTrip(r)
	}
	return t.Transport.RoundTrip(r)
}

// isGRPC leaves out gRPC-Web, which browsers speak and which works in HTTP/1.1.
func isGRPC(r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.Header.Get("Content-Type"), "application/grpc")
	return ok && r.ProtoMajor == 2 && (rest == "" || rest[0] == '+' || rest[0] == ';')
}

// forwarder sends requests to an app, which may run at several places. Bodies stream in both directions, WebSockets and other
// upgrades work, and whatever the app sends goes out at once.
func (p *Proxy) forwarder(name string, targets ...string) *httputil.ReverseProxy {
	var transport http.RoundTripper = p.transport
	if len(targets) > 1 {
		transport = spread{p.transport}
	}
	return &httputil.ReverseProxy{
		Transport:  transport,
		BufferPool: &p.buffers,
		ErrorLog:   p.log,
		// The answer to an upload that still runs must not wait in a buffer.
		FlushInterval: -1,
		Rewrite: func(r *httputil.ProxyRequest) {
			target := targets[0]
			if len(targets) > 1 {
				all := order(targets, p.who(r.In))
				target, r.Out = all[0], withOthers(r.Out, all[1:])
			}
			r.Out.URL.Scheme, r.Out.URL.Host = "http", target
			r.Out.URL.RawQuery = r.In.URL.RawQuery // unusual queries are the app's business
			r.Out.Host = r.In.Host
			dropPanelCookies(r.Out.Header)
			dropClaims(r.Out.Header)
			dropClaims(r.Out.Trailer)
			if path, ok := r.In.Context().Value(prefix{}).(string); ok {
				r.Out.Header.Set("X-Forwarded-Prefix", path)
			}
			if body, ok := r.Out.Body.(*upload); ok {
				body.to = r.Out.Trailer
			}
			r.SetXForwarded()
			v := p.visitor(r.In)
			if v.addr.IsValid() {
				r.Out.Header.Set("X-Forwarded-For", v.addr.String())
				r.Out.Header.Set("X-Real-Ip", v.addr.String())
			}
			if v.secure {
				r.Out.Header.Set("X-Forwarded-Proto", "https")
			}
			tellMember(r.In, r.Out.Header)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.Debug("app did not answer", "app", name, "err", err)
			showPage(w, r, pageUnreachable(name))
		},
	}
}

type prefix struct{} // the path that was taken away from a request, as a string

// unlisted asks search engines to leave the page out, whatever the app itself says.
func unlisted(r *http.Response) error {
	r.Header.Set("X-Robots-Tag", "noindex, nofollow")
	return nil
}

// buffers lends the memory answers are copied through.
type buffers struct{ pool sync.Pool }

func (b *buffers) Get() []byte {
	if v, ok := b.pool.Get().(*[]byte); ok {
		return *v
	}
	return make([]byte, 32<<10)
}

func (b *buffers) Put(v []byte) { b.pool.Put(&v) }
