// Package sockettest puts a client and a server together inside a bubble of testing/synctest, where a test waits for
// hours in no time.
package sockettest

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

// Serve lets h answer the one connection that can be opened with the function it returns. A proxy between the two
// holds up to 32 KB in each direction, and cuts the connection when nothing has moved for patience.
func Serve(t testing.TB, h http.Handler, patience time.Duration) func(context.Context, string, string) (net.Conn, error) {
	client, in := net.Pipe()
	out, server := net.Pipe()
	go proxy(in, out, patience)
	l := &one{conn: make(chan net.Conn, 1), done: make(chan struct{})}
	l.conn <- server
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close(); _ = client.Close() })
	return func(context.Context, string, string) (net.Conn, error) { return local{client}, nil }
}

// local is a connection to this machine, for programs that look at where they send a key.
type local struct{ net.Conn }

func (local) LocalAddr() net.Addr  { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 50000} }
func (local) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7878} }

func proxy(a, b net.Conn, patience time.Duration) {
	cut := func() { _ = a.Close(); _ = b.Close() }
	quiet := time.AfterFunc(patience, cut)
	defer quiet.Stop()
	pass := func(dst, src net.Conn) {
		defer cut()
		for buf := make([]byte, 32<<10); ; {
			n, err := src.Read(buf)
			if err != nil {
				return
			}
			quiet.Reset(patience)
			if _, err = dst.Write(buf[:n]); err != nil {
				return
			}
			quiet.Reset(patience)
		}
	}
	var both sync.WaitGroup
	both.Go(func() { pass(a, b) })
	both.Go(func() { pass(b, a) })
	both.Wait()
}

// one is a listener for a single connection.
type one struct {
	conn chan net.Conn
	once sync.Once
	done chan struct{}
}

func (o *one) Accept() (net.Conn, error) {
	select {
	case c := <-o.conn:
		return c, nil
	case <-o.done:
		return nil, net.ErrClosed
	}
}

func (o *one) Close() error {
	o.once.Do(func() { close(o.done) })
	return nil
}

func (o *one) Addr() net.Addr { return &net.TCPAddr{} }
