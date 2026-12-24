package listen

import (
	"context"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// patience is how long a visitor who came in before the end may take to say what they want. Browsers also open
// connections that they may need later, and nobody waits for those.
const patience = time.Second

// Polite ends a server without turning anybody away. http.Server.Shutdown alone drops a visitor who was let in right
// before it and whose first request arrives right after it.
type Polite struct {
	srv      *http.Server
	patience time.Duration

	mu      sync.Mutex
	waiting map[net.Conn]struct{} // let in, and not heard yet
	open    map[net.Listener]struct{}
	ended   bool
	serving sync.WaitGroup
}

type guestKey struct{}

type guest struct {
	conn  net.Conn
	heard atomic.Bool
}

// NewPolite takes over the hooks of srv, which must not run yet. Everything goes through its Serve and Shutdown then.
func NewPolite(srv *http.Server) *Polite {
	p := &Polite{srv: srv, patience: patience, waiting: map[net.Conn]struct{}{}, open: map[net.Listener]struct{}{}}
	handler, changed := srv.Handler, srv.ConnState
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g, _ := r.Context().Value(guestKey{}).(*guest); g != nil && !g.heard.Swap(true) {
			p.leave(g.conn)
		}
		handler.ServeHTTP(w, r)
	})
	srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		p.mu.Lock()
		p.waiting[c] = struct{}{}
		p.mu.Unlock()
		return context.WithValue(ctx, guestKey{}, &guest{conn: c})
	}
	srv.ConnState = func(c net.Conn, state http.ConnState) {
		if state == http.StateClosed || state == http.StateHijacked {
			p.leave(c)
		}
		if changed != nil {
			changed(c, state)
		}
	}
	return p
}

func (p *Polite) leave(c net.Conn) {
	p.mu.Lock()
	delete(p.waiting, c)
	p.mu.Unlock()
}

// Serve is serve(l), which is srv.Serve or srv.ServeTLS. After Shutdown it returns http.ErrServerClosed.
func (p *Polite) Serve(l net.Listener, serve func(net.Listener) error) error {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		_ = l.Close()
		return http.ErrServerClosed
	}
	p.open[l] = struct{}{}
	p.serving.Add(1)
	p.mu.Unlock()
	defer p.serving.Done()
	err := serve(l)
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.open, l)
	if p.ended {
		return http.ErrServerClosed
	}
	return err
}

// Shutdown lets nobody in any more, answers everybody who is in, and ends the server. Whoever knocks now is for the
// next program, when there is one (see Keep).
func (p *Polite) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	p.ended = true
	for l := range p.open {
		_ = l.Close()
	}
	p.mu.Unlock()
	p.serving.Wait()                  // now everybody who was let in is on the list
	p.srv.SetKeepAlivesEnabled(false) // one more answer each
	limit := time.NewTimer(p.patience)
	defer limit.Stop()
	look := time.NewTicker(5 * time.Millisecond)
	defer look.Stop()
	for p.anybody() {
		select {
		case <-look.C:
			continue
		case <-limit.C:
		case <-ctx.Done():
		}
		p.mu.Lock()
		for c := range p.waiting {
			_ = c.Close()
		}
		p.mu.Unlock()
		break
	}
	return p.srv.Shutdown(ctx)
}

func (p *Polite) anybody() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.waiting) > 0
}
