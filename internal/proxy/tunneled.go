package proxy

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
)

type tunneled struct{} // marks a request that came through a tunnel

// Tunneled answers for one app, whatever name the visitor used. It belongs behind a tunnel that ends on this machine,
// so nobody can reach another app or the panel that way. Whoever runs the other end of the tunnel is believed when it
// tells who the visitor is.
func (p *Proxy) Tunneled(appID string) http.Handler {
	return p.behindTunnel(func(t *table, _ *http.Request) *place {
		if a := t.apps[appID]; a != nil {
			return &place{app: a}
		}
		return nil
	})
}

// TunneledNames answers for every name that leads through the permanent tunnel, and for no other.
func (p *Proxy) TunneledNames() http.Handler {
	return p.behindTunnel(func(t *table, r *http.Request) *place {
		if to := p.find(t, cleanHost(r.Host)); to != nil && to.tunnel {
			return to.at(r.URL.Path)
		}
		return nil
	})
}

func (p *Proxy) behindTunnel(find func(*table, *http.Request) *place) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w := newAnswer(rw, p.stall)
		defer w.finish(r.ContentLength != 0)
		if r.URL.Opaque != "" || !strings.HasPrefix(r.URL.Path, "/") || !goodHost(r.Host) {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), tunneled{}, true))
		from := p.home(p.visitor(r).addr)
		if !p.requests.enter(from) {
			showPage(w, r, pageBusy())
			return
		}
		defer p.requests.leave(from)
		t := p.table.Load()
		if t == nil {
			showPage(w, r, pageStarting())
			return
		}
		switch to := find(t, r); {
		case to == nil:
			showPage(w, r, pageUnknown())
		case p.refuses(w, r, to.app), p.paused(w, r, to.app): // it has answered already
		case to.app.target == "":
			showPage(w, r, pageStopped(to.app.name))
		default:
			p.pass(w, r, to.app)
		}
	})
}

// fromTunnel reads what Cloudflare tells about a visitor. Without an address he counts as nobody in particular.
func fromTunnel(r *http.Request) visitor {
	v := visitor{secure: strings.EqualFold(last(r.Header.Values("X-Forwarded-Proto")), "https")}
	if a, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("Cf-Connecting-Ip"))); err == nil {
		v.addr = a.Unmap().WithZone("")
	}
	return v
}
