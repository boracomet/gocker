package socket

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

var errMayNot = errors.New("rights changed")

// farewell is how many pulses to may stand still after the other side has vanished: what was said before is still for
// it, but it must not hold the place for ever.
const farewell = 12

type writer func([]byte) (int, error)

func (w writer) Write(p []byte) (int, error) { return w(p) }

// Join carries the bytes of to through the WebSocket and back, and closes to in the end. It is over when one side has
// hung up and the other one has taken in what was said before, when the connection breaks, when ctx ends, or when may
// says no, which is asked once in a pulse. Without may everybody may.
func (c *Conn) Join(ctx context.Context, to net.Conn, pulse time.Duration, may func() bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer to.Close()
	var moved atomic.Int64
	var held atomic.Bool // to takes nothing at the moment
	go func() {
		_, _ = io.Copy(writer(func(p []byte) (int, error) {
			err := c.Write(ctx, websocket.MessageBinary, p)
			moved.Add(1)
			return len(p), err
		}), to)
		_ = c.Ping(ctx) // is answered when the other side has taken in everything before it
		_ = c.Close(websocket.StatusNormalClosure, "")
	}()
	over := make(chan error, 1)
	go func() {
		from := websocket.NetConn(ctx, c.Conn, websocket.MessageBinary) // only to read from
		_, _ = io.Copy(writer(func(p []byte) (int, error) {
			held.Store(true)
			n, err := to.Write(p)
			held.Store(false)
			moved.Add(1)
			return n, err
		}), from)
		_, err := io.Copy(io.Discard, from) // when to is gone, the other side still has to hear that and say goodbye
		over <- err
	}()
	tick := time.NewTicker(pulse)
	defer tick.Stop()
	gone := 0
	for last := int64(-1); ; {
		select {
		case err := <-over:
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		if may != nil && !may() {
			_ = to.Close() // first, because the goodbye can take seconds
			_ = c.Close(websocket.StatusPolicyViolation, errMayNot.Error())
			return errMayNot
		}
		now := moved.Load()
		// The server gives the signs of life. A client only has to while it takes nothing itself, since then the server cannot
		// get a word through. Otherwise it keeps still, because the system finds a broken connection sooner that way.
		if now != last {
			gone = 0
		} else if !c.client || held.Load() {
			if err := c.Nudge(websocket.MessageBinary, nil); err != nil {
				if gone++; gone == farewell {
					return err
				}
			}
		}
		last = now
	}
}
