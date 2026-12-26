package proxy

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/listen"
)

// side is one of the two ports.
type side struct {
	addr     string // as configured
	variable string // the setting that changes it
	up       atomic.Bool

	mu      sync.Mutex
	bound   net.Addr
	problem core.Text
}

func (s *side) on() bool { return s.addr != off }

func (s *side) set(bound net.Addr, problem core.Text) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bound, s.problem = bound, problem
	s.up.Store(bound != nil)
}

func (s *side) status() Listener {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Listener{Addr: s.addr, Listening: s.bound != nil, Problem: s.problem}
}

// port is the number people have to use: the one that is open, else the configured one.
func (s *side) port() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.bound.(*net.TCPAddr); ok {
		return strconv.Itoa(t.Port)
	}
	_, port, _ := net.SplitHostPort(s.addr)
	if n, err := net.LookupPort("tcp", port); err == nil { // ":https" is allowed too
		return strconv.Itoa(n)
	}
	return port
}

// Run opens the ports and serves until ctx ends; running requests then get 10 seconds. A port that
// cannot be opened does not stop the program: Status says why and it is tried again.
func (p *Proxy) Run(ctx context.Context) error {
	if p.https.on() {
		if err := prepareDir(p.o.CertDir); err != nil {
			slog.Error("the folder for certificates cannot be used", "dir", p.o.CertDir, "err", err)
		}
	}
	// Requests may outlive ctx, but not the time they get at the end.
	base, cut := context.WithCancel(context.WithoutCancel(ctx))
	defer cut()
	srv := &http.Server{
		Handler: p, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		TLSConfig: p.certs.tlsConfig(), ErrorLog: p.log, BaseContext: func(net.Listener) context.Context { return base },
		ConnState: p.conns.changed,
		// By default one connection may run 250 requests and send 1 MB that no app has asked for yet.
		HTTP2: &http.HTTP2Config{MaxConcurrentStreams: 100, MaxReceiveBufferPerConnection: 256 << 10, MaxReceiveBufferPerStream: 256 << 10},
	}
	visitors := listen.NewPolite(srv)
	var wg sync.WaitGroup
	if p.http.on() {
		wg.Go(func() { p.listen(ctx, &p.http, func(l net.Listener) error { return visitors.Serve(l, srv.Serve) }) })
	}
	if p.https.on() {
		wg.Go(func() {
			p.listen(ctx, &p.https, func(l net.Listener) error {
				return visitors.Serve(l, func(l net.Listener) error { return srv.ServeTLS(l, "", "") })
			})
		})
		wg.Go(func() { p.certs.run(ctx) })
	}
	<-ctx.Done()
	p.certs.stop()
	p.gates.close()
	grace, cancel := context.WithTimeout(base, p.grace)
	_ = visitors.Shutdown(grace)
	cancel()
	cut() // ends WebSockets, which Shutdown does not know about
	_ = srv.Close()
	wg.Wait()
	p.transport.CloseIdleConnections()
	return nil
}

// Forget ends the connections to apps that nobody uses at the moment. The next visitor gets a new one.
func (p *Proxy) Forget() { p.transport.CloseIdleConnections() }

func (p *Proxy) listen(ctx context.Context, s *side, serve func(net.Listener) error) {
	last := ""
	for {
		theirs, news := p.turn.look()
		if theirs {
			s.set(nil, textYields)
			select {
			case <-ctx.Done():
			case <-news:
				continue
			}
			s.set(nil, core.Text{})
			return
		}
		l, err := listen.TCP(s.addr)
		if err == nil {
			slog.Info("the proxy listens", "addr", l.Addr().String())
			s.set(l.Addr(), core.Text{})
			p.certs.wakeUp()
			done := p.until(l)
			err = serve(l)
			done()
			_ = l.Close()
			last = ""
		}
		if ctx.Err() != nil || errors.Is(err, http.ErrServerClosed) {
			s.set(nil, core.Text{})
			return
		}
		s.set(nil, explainListen(err, s.port(), s.variable, filepath.Dir(p.o.CertDir)))
		if theirs, _ := p.turn.look(); theirs {
			continue
		}
		if err.Error() != last { // once, not every 30 seconds
			last = err.Error()
			slog.Warn("the proxy cannot listen", "addr", s.addr, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-news:
		case <-time.After(p.retry):
		}
	}
}

// Why a port cannot be opened. Every system has its own numbers for these.
type listenProblem int

const (
	otherProblem listenProblem = iota
	portBusy
	portNeedsRights
	portReserved // Windows keeps it for itself or for another program
	addrMissing
)

func explainListen(err error, port, variable, dataDir string) core.Text {
	switch problemOf(err) {
	case portBusy:
		return core.Tf("Port %s is already used by another program, often another web server such as nginx, Apache or IIS. Stop that program, or choose another port with %s. If that web server is to pass visitors on to Gocker, also name its address in GOCKER_FRONT, for example 127.0.0.1. The page Configuration of the guide shows how to set both. We try again every 30 seconds.",
			"%s numaralı port başka bir program tarafından kullanılıyor; bu çoğu zaman nginx, Apache ya da IIS gibi başka bir web sunucusudur. O programı durdurun ya da %s ile başka bir port seçin. Ziyaretçileri Gocker'a o web sunucusu aktaracaksa adresini GOCKER_FRONT ile bildirin, örneğin 127.0.0.1. İkisinin nasıl ayarlandığını kılavuzun Configuration sayfası gösterir. 30 saniyede bir yeniden denenir.", port, variable)
	case portNeedsRights:
		// Without the folder the service would start with an empty one of its own, next to this Gocker.
		return core.Tf("Port %s may only be opened with administrator rights. Choose a port above 1023 with %s. Or stop this Gocker and install it as a system service that keeps your apps and accounts: sudo env GOCKER_DATA=\"%s\" gocker service install",
			"%s numaralı port yalnızca yönetici haklarıyla açılabilir. %s ile 1023'ten büyük bir port seçin. Ya da bu Gocker'ı durdurup uygulamalarınızı ve hesaplarınızı koruyan bir sistem hizmeti olarak kurun: sudo env GOCKER_DATA=\"%s\" gocker service install", port, variable, dataDir)
	case portReserved:
		return core.Tf("Windows does not let us use port %s: it is reserved, or another program holds it. Choose another port with %s.",
			"Windows %s numaralı portu kullanmamıza izin vermiyor: port ayrılmış ya da başka bir program tarafından tutuluyor. %s ile başka bir port seçin.", port, variable)
	case addrMissing:
		return core.Tf("This machine does not have the address set in %s. Correct it, or leave out the address and write only :%s.",
			"%s ayarındaki adres bu makinede yok. Düzeltin ya da adresi yazmayıp yalnızca :%s yazın.", variable, port)
	}
	return core.Tf("Port %s could not be opened. The details are in Gocker's log. We try again every 30 seconds.",
		"%s numaralı port açılamadı. Ayrıntılar Gocker günlüğünde. 30 saniyede bir yeniden denenir.", port)
}
