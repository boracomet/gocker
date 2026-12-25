package proxy

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	stallTime = time.Minute // how long a visitor may neither take nor send anything
	leftovers = time.Second // for the rest of an upload the app does not want, so that the connection can be used again
	quietCall = time.Hour   // instead of stallTime for what a gRPC client sends: both sides of a call may have nothing to say for long
	smallBody = 64 << 10    // up to this size the app gets a request only when all of it is here
)

// answer is the ResponseWriter every handler gets. A visitor who stops reading is dropped, otherwise he
// would hold memory, a connection to the app and maybe the app's only worker for ever.
type answer struct {
	http.ResponseWriter
	ctl   *http.ResponseController
	stall time.Duration
	taken bool // by a WebSocket; its connection has its own rules

	private bool         // not everybody may see it, so no cache on the way may keep it for others
	notice  *core.Notice // what the owner of the app says when it cannot be opened
	door    bool         // the app itself was not asked, see Caller
	wrong   bool

	status int   // that was sent
	sent   int64 // bytes of the body
}

func newAnswer(w http.ResponseWriter, stall time.Duration) *answer {
	return &answer{ResponseWriter: w, ctl: http.NewResponseController(w), stall: stall}
}

// Unwrap lets a ResponseController find everything else.
func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// Hijack is not left to Unwrap, because the web framework of the panel does not know that.
func (a *answer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := a.ctl.Hijack()
	a.taken = err == nil
	return c, rw, err
}

func (a *answer) WriteHeader(code int) {
	if a.status == 0 && code >= 200 {
		a.status = code
		if a.private {
			keepPrivate(a.Header())
		}
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *answer) Write(b []byte) (n int, err error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	err = a.timed(func() error { n, err = a.ResponseWriter.Write(b); return err })
	a.sent += int64(n)
	return n, err
}

func (a *answer) Flush()            { _ = a.FlushError() }
func (a *answer) FlushError() error { return a.timed(a.ctl.Flush) }

// timed limits one write. The clock stops afterwards: HTTP/2 would also end an answer that only waits for
// the next words of the app. After an error it stays, so that nothing waits for this visitor again.
func (a *answer) timed(write func() error) error {
	_ = a.ctl.SetWriteDeadline(time.Now().Add(a.stall))
	err := write()
	if err == nil {
		_ = a.ctl.SetWriteDeadline(time.Time{})
	}
	return err
}

// finish limits what the server itself still does after the handler: it reads what nobody wanted of the body,
// and only then sends what is left of the answer.
func (a *answer) finish(body bool) {
	if a.taken {
		return
	}
	now := time.Now()
	_ = a.ctl.SetWriteDeadline(now.Add(a.stall))
	if body {
		_ = a.ctl.SetReadDeadline(now.Add(min(leftovers, a.stall/2)))
	}
}

// upload is the body of a request on its way to an app. A visitor who stops sending is dropped.
type upload struct {
	io.ReadCloser
	ctl   *http.ResponseController
	stall time.Duration
	from  *http.Request
	to    http.Header // the trailers of the request the app gets

	once    sync.Once
	mu      sync.Mutex // the transport may still read while the handler closes
	closing bool
}

func (u *upload) Read(b []byte) (int, error) {
	if !u.deadline(time.Now().Add(u.stall)) {
		return 0, http.ErrBodyReadAfterClose
	}
	n, err := u.ReadCloser.Read(b)
	if err == nil || errors.Is(err, io.EOF) {
		u.deadline(time.Time{}) // the app may take its time, and Go watches the connection after the end of the body
	}
	if errors.Is(err, io.EOF) { // only now the values of the trailers are known, and only on the original request
		for k := range u.to {
			u.to[k] = u.from.Trailer[k]
		}
	}
	return n, err
}

// deadline does nothing once the body is being closed: the handler may be over then.
func (u *upload) deadline(t time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.closing {
		_ = u.ctl.SetReadDeadline(t)
	}
	return !u.closing
}

// Close waits for a Read that still runs and takes in what is left of a small body. Neither may last.
func (u *upload) Close() (err error) {
	u.once.Do(func() {
		u.mu.Lock()
		u.closing = true
		_ = u.ctl.SetReadDeadline(time.Now().Add(min(leftovers, u.stall/2)))
		u.mu.Unlock()
		err = u.ReadCloser.Close()
		_ = u.ctl.SetReadDeadline(time.Time{})
	})
	return err
}
