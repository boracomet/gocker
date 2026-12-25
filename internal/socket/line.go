package socket

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	crowded = 64 << 10    // bytes that wait, twice what we send at once; with more than that pings are no longer answered
	parting = time.Second // for the last words of a connection that is closed
)

// line takes what a WebSocket writes and sends it in the background. The library answers a ping only between two
// writes and ends the connection when it cannot do that within five seconds, but a write lasts for as long as the
// other side takes nothing. To a line every write is over at once.
type line struct {
	net.Conn

	mu      sync.Mutex
	waiting []byte
	sent    chan struct{} // closed when all is sent; nil = nothing is on its way
	err     error         // why nothing gets through any more
}

// spare keeps the buffers of all lines, so that a quiet connection needs none.
var spare = sync.Pool{New: func() any { return new([]byte) }}

func (l *line) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return 0, l.err
	}
	if l.waiting == nil {
		l.waiting = (*spare.Get().(*[]byte))[:0]
	}
	l.waiting = append(l.waiting, p...)
	if l.sent == nil {
		l.sent = make(chan struct{})
		go l.send()
	}
	return len(p), nil
}

func (l *line) send() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.waiting) > 0 && l.err == nil {
		now := l.waiting
		l.waiting = nil
		l.mu.Unlock()
		_, err := l.Conn.Write(now)
		spare.Put(&now)
		l.mu.Lock()
		l.err = err
	}
	close(l.sent)
	l.sent = nil
}

// settle waits until all is sent or ctx is over.
func (l *line) settle(ctx context.Context) error {
	l.mu.Lock()
	sent, err := l.sent, l.err
	l.mu.Unlock()
	if sent == nil {
		return err
	}
	select {
	case <-sent:
	case <-ctx.Done():
		return ctx.Err()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

func (l *line) busy() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sent != nil
}

// roomy tells the library whether to answer a ping. Somebody who sends many and reads nothing must not fill our memory.
func (l *line) roomy(context.Context, []byte) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.waiting) < crowded
}

// Close first lets the last words out, such as the answer to a goodbye, if somebody takes them right away.
func (l *line) Close() error {
	ctx, done := context.WithTimeout(context.Background(), parting)
	defer done()
	_ = l.settle(ctx)
	return l.Conn.Close()
}

// door puts a line under the connection of a visitor.
type door struct {
	http.ResponseWriter
	line *line
}

func (d door) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := http.NewResponseController(d.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	d.line.Conn = c
	rw.Writer.Reset(d.line)
	return d.line, rw, nil
}

// WriteHeaderNow is what the library asks for, because the web framework of the panel holds the headers back.
func (d door) WriteHeaderNow() {
	if w, ok := d.ResponseWriter.(interface{ WriteHeaderNow() }); ok {
		w.WriteHeaderNow()
	}
}

// tap puts a line under the connection that the answer of a server turns into.
type tap struct {
	http.RoundTripper
	line *line
}

func (t tap) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := t.RoundTripper.RoundTrip(r)
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		return res, err
	}
	if rw, ok := res.Body.(io.ReadWriteCloser); ok {
		t.line.Conn = stream{rw: rw}
		res.Body = t.line
	}
	return res, nil
}

// stream is a net.Conn without addresses and deadlines, which nobody asks for here.
type stream struct {
	net.Conn
	rw io.ReadWriteCloser
}

func (s stream) Read(p []byte) (int, error)  { return s.rw.Read(p) }
func (s stream) Write(p []byte) (int, error) { return s.rw.Write(p) }
func (s stream) Close() error                { return s.rw.Close() }
