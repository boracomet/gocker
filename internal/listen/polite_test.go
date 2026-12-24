package listen

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// Two visitors are let in right before the end. One asks a moment later and gets an answer, the other never says
// anything and does not hold up the end.
func TestPolite(t *testing.T) {
	t.Parallel()
	in := make(chan struct{}, 2)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }),
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				in <- struct{}{}
			}
		},
	}
	p := NewPolite(srv)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- p.Serve(l, srv.Serve) }()
	visit := func() net.Conn {
		c, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		<-in
		return c
	}
	p.patience = 3 * time.Second // the visitor may be slow, because the machine of the test is busy
	late, mute := visit(), visit()

	began, ended := time.Now(), make(chan error, 1)
	go func() { ended <- p.Shutdown(context.Background()) }()
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Serve ended with %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := io.WriteString(late, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(late), nil)
	if err != nil {
		t.Fatal("the visitor was turned away: ", err)
	}
	if b, _ := io.ReadAll(res.Body); string(b) != "hello" || !res.Close {
		t.Errorf("%q, closes: %v", b, res.Close)
	}
	if _, err := mute.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("the silent one: %v", err)
	}
	if err := <-ended; err != nil || time.Since(began) > 15*time.Second {
		t.Errorf("the end took %v: %v", time.Since(began), err)
	}
	if err := p.Serve(l, srv.Serve); !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("after the end it served again: %v", err)
	}
}
