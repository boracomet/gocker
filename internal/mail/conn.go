package mail

import (
	"errors"
	"net"
	"net/netip"
	"syscall"
	"time"
)

// waits is how long a mail server may take for each kind of step.
type waits struct {
	connect time.Duration // connecting, and the TLS handshake of port 465
	answer  time.Duration // every answer before the mail is handed over
	final   time.Duration // the answer after the last byte of the mail
}

var (
	// RFC 5321 4.5.3.2 asks for minutes: servers scan a mail before they say yes, and whoever
	// gives up earlier delivers the same mail again and again.
	patient = waits{20 * time.Second, 5 * time.Minute, 10 * time.Minute}
	// For the test mail: a person is watching.
	brisk = waits{20 * time.Second, 20 * time.Second, time.Minute}
)

// maxTalk is far more than a server says while it takes one mail (a few KB).
const maxTalk = 1 << 20

var (
	errTalk   = errors.New("the server sent far more than a mail server does")
	errInside = errors.New("refusing a link-local address")
)

// shortTalk ends the connection when the server sends too much. net/smtp reads lines of any length into
// memory, and this process also serves every app of the machine.
type shortTalk struct {
	net.Conn
	left int
}

func (c *shortTalk) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errTalk
	}
	n, err := c.Conn.Read(p[:min(len(p), c.left)])
	c.left -= n
	return n, err
}

// newDialer refuses link-local addresses, where cloud providers keep the machine's own keys. It looks at the
// address right before connecting, so a name that leads there is refused too. Other inside addresses are
// fine: a mail server on this machine or in the same network is a normal setup.
func newDialer() *net.Dialer {
	return &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		if ap, err := netip.ParseAddrPort(address); err != nil || ap.Addr().Unmap().IsLinkLocalUnicast() {
			return errInside
		}
		return nil
	}}
}
