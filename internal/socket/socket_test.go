package socket

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/boracomet/gocker/internal/socket/sockettest"
)

const long = 10 * time.Minute // more than any limit of the library or of a proxy

var big = bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MB

// pair is a server and a client inside a bubble, with a proxy between them that cuts what is quiet for patience.
func pair(t *testing.T, patience time.Duration, serve func(context.Context, *Conn)) *Conn {
	dial := sockettest.Serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Accept(w, r)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		serve(r.Context(), c)
	}), patience)
	c, _, err := Dial(t.Context(), &http.Client{Transport: &http.Transport{DialContext: dial}}, "http://x", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}

// joined lets a program on one side talk to an app on the other one.
func joined(t *testing.T, app, program func(*testing.T, net.Conn)) {
	synctest.Test(t, func(t *testing.T) {
		var all sync.WaitGroup
		play := func(what func(*testing.T, net.Conn)) net.Conn {
			here, there := net.Pipe()
			all.Go(func() {
				defer here.Close()
				what(t, here)
			})
			return there
		}
		to := play(app)
		c := pair(t, time.Minute, func(ctx context.Context, c *Conn) {
			if err := c.Join(ctx, to, Pulse, nil); err != nil {
				t.Errorf("the server's side: %v", err)
			}
		})
		if err := c.Join(t.Context(), play(program), Pulse, nil); err != nil {
			t.Errorf("the client's side: %v", err)
		}
		all.Wait()
	})
}

func hear(t *testing.T, c net.Conn, want []byte) {
	t.Helper()
	got := make([]byte, len(want))
	if n, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, want) {
		t.Errorf("heard %d of %d bytes: %v", n, len(want), err)
	}
}

func TestStandstill(t *testing.T) {
	says := func(t *testing.T, c net.Conn) {
		if n, err := c.Write(big); err != nil {
			t.Errorf("said %d of %d bytes: %v", n, len(big), err)
		}
		hear(t, c, []byte("done"))
	}
	stops := func(t *testing.T, c net.Conn) {
		hear(t, c, big[:100<<10])
		time.Sleep(long)
		hear(t, c, big[100<<10:])
		_, _ = io.WriteString(c, "done")
		time.Sleep(time.Second)
	}
	t.Run("of the app", func(t *testing.T) { joined(t, stops, says) })
	t.Run("of the program", func(t *testing.T) { joined(t, says, stops) })
	quiet := func(t *testing.T, c net.Conn) {
		hear(t, c, []byte("hello"))
		time.Sleep(long)
		_, _ = io.WriteString(c, "again")
		time.Sleep(time.Second)
	}
	t.Run("of both", func(t *testing.T) {
		joined(t, quiet, func(t *testing.T, c net.Conn) {
			_, _ = io.WriteString(c, "hello")
			hear(t, c, []byte("again"))
		})
	})
}

func TestLastWords(t *testing.T) {
	says := func(_ *testing.T, c net.Conn) { _, _ = c.Write(big[:200<<10]) }
	slow := func(t *testing.T, c net.Conn) {
		n := 0
		for buf := make([]byte, 4<<10); ; time.Sleep(10 * time.Second) {
			k, err := c.Read(buf)
			n += k
			if err != nil {
				break
			}
		}
		if n != 200<<10 {
			t.Errorf("heard %d of %d bytes", n, 200<<10)
		}
	}
	t.Run("of the app", func(t *testing.T) { joined(t, says, slow) })
	t.Run("of the program", func(t *testing.T) { joined(t, slow, says) })
}

// TestPings has a program at the other end that takes nothing for a while and asks whether we are there.
func TestPings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stuck := make(chan *Conn, 1)
		c := pair(t, time.Hour, func(ctx context.Context, c *Conn) {
			ctx = c.CloseRead(ctx)
			stuck <- c
			for part := range slices.Chunk(big, 32<<10) {
				if err := c.Write(ctx, websocket.MessageBinary, part); err != nil {
					t.Error(err)
				}
			}
			<-ctx.Done()
		})
		c.SetReadLimit(-1)
		answered := make(chan error, 1)
		go func() { answered <- c.Conn.Ping(t.Context()) }()
		for range 15000 {
			short, done := context.WithTimeout(t.Context(), time.Second)
			_ = c.Conn.Ping(short)
			done()
		}
		l := (<-stuck).line
		l.mu.Lock()
		if n := len(l.waiting); n < crowded || n > crowded+200 {
			t.Errorf("%d bytes wait for somebody who asks 15000 times", n)
		}
		l.mu.Unlock()
		var got []byte
		for len(got) < len(big) {
			_, part, err := c.Read(t.Context())
			if err != nil {
				t.Fatalf("heard %d of %d bytes: %v", len(got), len(big), err)
			}
			got = append(got, part...)
		}
		if !bytes.Equal(got, big) {
			t.Error("heard something else")
		}
		c.CloseRead(t.Context())
		if err := <-answered; err != nil {
			t.Error(err)
		}
		synctest.Wait()
		if l.waiting != nil || l.sent != nil {
			t.Error("a quiet connection still holds a buffer")
		}
	})
}

func TestWriteGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := pair(t, time.Hour, func(ctx context.Context, c *Conn) {
			short, done := context.WithTimeout(ctx, time.Second)
			defer done()
			if err := c.Write(short, websocket.MessageBinary, big); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("nobody listens: %v", err)
			}
			if err := c.Write(short, websocket.MessageBinary, big); err == nil {
				t.Error("a message was sent after the time was over")
			}
			if err := c.Nudge(websocket.MessageText, nil); err != nil || len(c.line.waiting) > 0 {
				t.Errorf("a sign of life was put behind something that is on its way: %v", err)
			}
			if err := c.Write(ctx, websocket.MessageText, []byte("bye")); err != nil {
				t.Errorf("the connection has not stayed: %v", err)
			}
			_ = c.Close(websocket.StatusNormalClosure, "")
			if err := c.Nudge(websocket.MessageText, nil); err == nil {
				t.Error("a sign of life went to somebody who is gone")
			}
		})
		c.SetReadLimit(-1)
		time.Sleep(long)
		for _, want := range [][]byte{big, []byte("bye")} {
			if _, got, err := c.Read(t.Context()); err != nil || !bytes.Equal(got, want) {
				t.Errorf("heard %d of %d bytes: %v", len(got), len(want), err)
			}
		}
		if _, _, err := c.Read(t.Context()); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
			t.Error(err)
		}
	})
}

func TestMayNo(t *testing.T) {
	for name, listens := range map[string]bool{"somebody who listens": true, "somebody who takes nothing": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				to, app := net.Pipe()
				begin, over, cut := time.Now(), make(chan struct{}), make(chan time.Duration, 1)
				go func() {
					_, _ = app.Write(big)
					_, _ = app.Read(make([]byte, 1))
					cut <- time.Since(begin)
				}()
				c := pair(t, time.Hour, func(ctx context.Context, c *Conn) {
					defer close(over)
					if err := c.Join(ctx, to, Pulse, func() bool { return time.Since(begin) < 2*Pulse }); !errors.Is(err, errMayNot) {
						t.Error(err)
					}
				})
				if listens {
					var err error
					for err == nil {
						_, _, err = c.Read(t.Context())
					}
					if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
						t.Error(err)
					}
				}
				<-over
				if took := <-cut; took > 2*Pulse {
					t.Errorf("the app was in reach for %s", took)
				}
				if took := time.Since(begin); took > 2*Pulse+10*time.Second {
					t.Errorf("it took %s", took)
				}
			})
		})
	}
}

func TestGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		to, app := net.Pipe()
		over := make(chan error, 1)
		c := pair(t, time.Hour, func(ctx context.Context, c *Conn) { over <- c.Join(ctx, to, Pulse, nil) })
		said := make(chan error, 1)
		go func() {
			_, err := app.Write(big)
			said <- err
		}()
		time.Sleep(long)
		_ = c.line.Conn.Close() // as when a computer is switched off
		if err := <-over; err == nil {
			t.Error("the connection broke and nobody noticed")
		}
		if err := <-said; err == nil {
			t.Error("the app talks on to somebody who is gone")
		}
	})
}

// TestGoneMeanwhile has the other side vanish while the app takes nothing, so that only a sign of life can find out.
func TestGoneMeanwhile(t *testing.T) {
	for name, pause := range map[string]time.Duration{"and the app goes on": 2 * time.Minute, "and the app never goes on": 0} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				to, app := net.Pipe()
				over := make(chan error, 1)
				c := pair(t, time.Hour, func(ctx context.Context, c *Conn) { over <- c.Join(ctx, to, Pulse, nil) })
				if err := c.Write(t.Context(), websocket.MessageBinary, []byte("hello")); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				_ = c.line.Conn.Close()
				if pause > 0 {
					time.Sleep(pause)
					hear(t, app, []byte("hello"))
				}
				select {
				case err := <-over:
					if err == nil {
						t.Error("the connection broke and nobody noticed")
					}
				case <-time.After(long):
					t.Error("the app is still held by somebody who is gone")
					_ = app.Close()
					<-over
				}
			})
		})
	}
}
