package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	errNoStartTLS    = errors.New("the server does not offer STARTTLS")
	errNoAuth        = errors.New("the server offers no password sign-in Gocker knows (PLAIN or LOGIN)")
	errPlainPassword = errors.New("refusing to send a password without encryption")
	errNotPrivate    = errors.New("refusing to talk to a public server without encryption")
)

// accountError came before the server heard anything about the mail: the server, the connection or the
// account is the problem, so the mail itself is not to blame.
type accountError struct{ error }

func (e accountError) Unwrap() error { return e.error }

// talk is a signed-in conversation with a mail server.
type talk struct {
	*smtp.Client
	raw  net.Conn
	stop func() bool
}

// within sets the time limit of the next step. It sits on the plain connection, so it also covers the TLS
// layer on top of it.
func (t *talk) within(d time.Duration) { _ = t.raw.SetDeadline(time.Now().Add(d)) }

func (t *talk) hangUp() {
	t.stop()
	_ = t.raw.Close()
}

// transmit sends one message. maybeSent is true when the server may have the mail although an
// error is returned: the connection broke after the whole message was written.
func (s *Service) transmit(ctx context.Context, c config, password, to string, msg []byte, w waits) (maybeSent bool, err error) {
	t, err := s.open(ctx, c, password, w)
	if err != nil {
		return false, accountError{err}
	}
	defer t.hangUp()
	t.within(w.answer)
	if err := t.Mail(c.FromAddress); err != nil {
		return false, err
	}
	t.within(w.answer)
	if err := t.Rcpt(to); err != nil {
		return false, err
	}
	t.within(w.answer)
	body, err := t.Data()
	if err != nil {
		return false, err
	}
	if _, err := body.Write(msg); err != nil {
		return false, err
	}
	t.within(w.final)
	if err := body.Close(); err != nil {
		var answered *textproto.Error
		return !errors.As(err, &answered), err
	}
	t.within(w.connect)
	_ = t.Quit() // the mail is accepted; a rude goodbye changes nothing
	return false, nil
}

// open connects, encrypts and signs in.
func (s *Service) open(ctx context.Context, c config, password string, w waits) (_ *talk, err error) {
	dialCtx, cancel := context.WithTimeout(ctx, w.connect)
	defer cancel()
	raw, err := s.dial(dialCtx, "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	if err != nil {
		return nil, err
	}
	t := &talk{raw: raw, stop: context.AfterFunc(ctx, func() { _ = raw.Close() })}
	defer func() {
		if err != nil {
			t.hangUp()
		}
	}()
	if c.Security == securityNone {
		ap, perr := netip.ParseAddrPort(raw.RemoteAddr().String())
		if perr != nil || !privateAddr(ap.Addr()) {
			return nil, errNotPrivate
		}
	}
	tc := &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12, RootCAs: s.roots}
	var conn net.Conn = &shortTalk{Conn: raw, left: maxTalk}
	t.within(w.connect)
	if c.Security == securityTLS {
		secure := tls.Client(conn, tc)
		if err := secure.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		conn = secure
	}
	t.within(w.answer)
	if t.Client, err = smtp.NewClient(conn, c.Host); err != nil {
		return nil, err
	}
	_, domain, _ := strings.Cut(c.FromAddress, "@")
	t.within(w.answer)
	if err := t.Hello(domain); err != nil {
		return nil, err
	}
	if c.Security == securityStartTLS {
		if ok, _ := t.Extension("STARTTLS"); !ok {
			return nil, errNoStartTLS
		}
		t.within(w.answer)
		if err := t.StartTLS(tc); err != nil {
			return nil, err
		}
	}
	if c.Username != "" && password != "" {
		t.within(w.answer)
		if err := signIn(t.Client, c.Username, password); err != nil {
			return nil, err
		}
	}
	return t, nil
}

func signIn(cl *smtp.Client, user, password string) error {
	_, list := cl.Extension("AUTH")
	mechs := strings.Fields(strings.ToUpper(list))
	switch {
	case slices.Contains(mechs, "PLAIN"):
		return cl.Auth(&auth{mech: "PLAIN", user: user, password: password})
	case slices.Contains(mechs, "LOGIN"):
		return cl.Auth(&auth{mech: "LOGIN", user: user, password: password})
	}
	return errNoAuth
}

// auth speaks PLAIN and LOGIN and refuses to do so on an open connection.
type auth struct {
	mech, user, password string
	step                 int
}

func (a *auth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errPlainPassword
	}
	if a.mech == "PLAIN" {
		return "PLAIN", []byte("\x00" + a.user + "\x00" + a.password), nil
	}
	return "LOGIN", nil, nil
}

// Next answers LOGIN's two questions, user name first. Their wording differs between servers.
func (a *auth) Next(_ []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	a.step++
	switch {
	case a.mech == "LOGIN" && a.step == 1:
		return []byte(a.user), nil
	case a.mech == "LOGIN" && a.step == 2:
		return []byte(a.password), nil
	}
	return nil, errNoAuth
}
