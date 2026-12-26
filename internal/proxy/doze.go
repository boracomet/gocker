package proxy

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	holdPage = 8 * time.Second  // a person rather sees a page that says what is going on
	holdRest = 25 * time.Second // a program sees nothing, and most wait for half a minute

	asleepHeader = "Gocker-Asleep" // tells Gocker's own checks that an app sleeps instead of being down
)

// enter lets a request in to an app that may sleep, and wakes it for a visitor. It returns the app as it answers now, or
// nil when the request has got its answer already. leave is called in any case when the request is over.
func (p *Proxy) enter(w *answer, r *http.Request, to *app) (now *app, leave func()) {
	to.doze.Enter()
	if p.ownCheck(r, to.id) {
		if !to.doze.Asleep() {
			return to, to.doze.LeaveUnseen
		}
		w.Header().Set(asleepHeader, "1")
		showPage(w, r, pageWaking(to.name, false))
		return nil, to.doze.LeaveUnseen
	}
	if !to.doze.Asleep() {
		return p.again(r, to), to.doze.Leave // it may have woken up since the table was read
	}
	page := (r.Method == http.MethodGet || r.Method == http.MethodHead) && readsPages(r)
	hold := holdRest
	if page {
		hold = holdPage
	}
	ctx, cancel := context.WithTimeout(r.Context(), cmp.Or(p.hold, hold))
	defer cancel()
	switch err := to.doze.Wake(ctx); {
	case err == nil:
		return p.again(r, to), to.doze.Leave
	case r.Context().Err() != nil: // the visitor is gone
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		showPage(w, r, pageWaking(to.name, page))
	default:
		slog.Debug("app not woken", "app", to.name, "err", err)
		showPage(w, r, pageUnreachable(to.name))
	}
	return nil, to.doze.Leave
}

// again finds the app in the table of now: after it was woken it may answer somewhere else.
func (p *Proxy) again(r *http.Request, to *app) *app {
	t := p.table.Load()
	if at := p.find(t, cleanHost(r.Host)).at(r.URL.Path); at != nil && at.app != nil && at.app.id == to.id {
		return at.app
	}
	if a := t.apps[to.id]; a != nil { // a temporary address is not in the table
		return a
	}
	return to
}

// readsPages tells whether somebody looks at the answer in a browser.
func readsPages(r *http.Request) bool {
	return strings.Contains(strings.ToLower(strings.Join(r.Header.Values("Accept"), ",")), "text/html")
}

// pageWaking loads again by itself, but never what somebody sent: a form would arrive twice.
func pageWaking(name string, reload bool) page {
	pg := page{status: http.StatusServiceUnavailable, soon: true, reload: reload,
		title: named(name, "%s is waking up", "%s uyanıyor"),
		what:  core.T("Nobody was here for a while, so this app was asleep. It is starting now.", "Bir süredir kimse gelmediği için bu uygulama uyuyordu. Şimdi açılıyor."),
		todo:  core.T("This page opens by itself in a moment.", "Sayfa birazdan kendiliğinden açılacak."),
	}
	if !reload {
		pg.todo = core.T("What you sent did not reach the app. Wait a moment, go back and send it again.", "Gönderdiğiniz şey uygulamaya ulaşmadı. Biraz bekleyin, geri dönün ve yeniden gönderin.")
	}
	return pg
}
