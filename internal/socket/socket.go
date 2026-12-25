// Package socket holds the WebSockets of the terminal and of gocker connect. The other side may take nothing for as
// long as it has to, as a database does while it builds an index: a connection ends only when the other side is gone.
package socket

import (
	"cmp"
	"context"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// Pulse is the time between two signs of life. Routers and proxies on the way forget a quiet connection, many of them
// after a minute.
const Pulse = 25 * time.Second

// Conn is a WebSocket. Send with Write and Nudge only: the Writer of the library does not wait for the other side here,
// so everything would pile up in our memory.
type Conn struct {
	*websocket.Conn
	line   *line
	client bool
}

// Accept makes a WebSocket of a request and refuses pages of other sites. It has answered when there is an error.
func Accept(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	l := &line{}
	c, err := websocket.Accept(door{w, l}, r, &websocket.AcceptOptions{OnPingReceived: l.roomy})
	if err != nil {
		return nil, err
	}
	return &Conn{Conn: c, line: l}, nil
}

// Dial opens a WebSocket. The answer of the server is there too when it refuses.
func Dial(ctx context.Context, client *http.Client, url string, h http.Header) (*Conn, *http.Response, error) {
	l, own := &line{}, *client
	own.Transport = tap{cmp.Or(client.Transport, http.DefaultTransport), l}
	c, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: &own, HTTPHeader: h, OnPingReceived: l.roomy})
	if err != nil {
		return nil, res, err
	}
	return &Conn{Conn: c, line: l, client: true}, res, nil
}

// Write sends a message and waits until it is out. When ctx ends first, the message is still on its way and the
// connection stays.
func (c *Conn) Write(ctx context.Context, kind websocket.MessageType, p []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.Conn.Write(context.Background(), kind, p); err != nil { // into the line, so there is nothing to wait for
		return err
	}
	return c.line.settle(ctx)
}

// Nudge sends a sign of life unless something is on its way already, and does not wait. An error means that the other
// side is gone.
func (c *Conn) Nudge(kind websocket.MessageType, p []byte) error {
	if c.line.busy() {
		return nil
	}
	return c.Conn.Write(context.Background(), kind, p)
}
