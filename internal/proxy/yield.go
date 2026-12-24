package proxy

import (
	"net"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// turn tells who has the ports for visitors: this proxy, or for a while the web server of another panel on this machine.
type turn struct {
	mu     sync.Mutex
	theirs bool
	news   chan struct{} // closed when somebody else has the ports now, or when it is worth trying again at once
}

func (t *turn) look() (theirs bool, news <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.news == nil {
		t.news = make(chan struct{})
	}
	return t.theirs, t.news
}

func (t *turn) set(theirs bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.theirs = theirs
	if t.news != nil {
		close(t.news)
		t.news = nil
	}
}

var textYields = core.T(
	"The web server of the other panel receives the visitors at the moment.",
	"Şu anda ziyaretçileri diğer panelin web sunucusu karşılıyor.")

// Yield leaves the ports to somebody else on this machine, or takes them again without the usual wait.
func (p *Proxy) Yield(on bool) { p.turn.set(on) }

// Listening tells whether every port that is switched on is open.
func (p *Proxy) Listening() bool {
	return (!p.http.on() || p.http.up.Load()) && (!p.https.on() || p.https.up.Load())
}

// until closes a listener as soon as the ports belong to somebody else. The function it returns ends that.
func (p *Proxy) until(l net.Listener) (done func()) {
	over := make(chan struct{})
	go func() {
		for {
			theirs, news := p.turn.look()
			if theirs {
				_ = l.Close()
				return
			}
			select {
			case <-news:
			case <-over:
				return
			}
		}
	}()
	return func() { close(over) }
}

// TakeCerts keeps certificates that another web server on this machine got for these names, so that visitors do not wait
// for new ones. One that we have already, or that ends within a day, is left alone. It returns how many were taken.
func (p *Proxy) TakeCerts(all map[string][]byte) (n int, err error) {
	for host, data := range all {
		host = cleanHost(host)
		if host == "" || p.certs.files.cert(host, p.certs.now()) != nil {
			continue
		}
		c, bad := readPair(host, data)
		if bad != nil || !p.certs.now().Add(24*time.Hour).Before(c.Leaf.NotAfter) {
			continue
		}
		if err := p.certs.files.write(host, data); err != nil {
			return n, err
		}
		p.certs.mu.Lock()
		delete(p.certs.state, host) // it is read from the disk again
		p.certs.mu.Unlock()
		n++
	}
	if n > 0 {
		p.certs.wakeUp()
	}
	return n, nil
}
