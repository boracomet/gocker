package mail

import (
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestDeliver(t *testing.T) {
	cases := []struct {
		name, security string
		server         *smtpd
	}{
		{"starttls with PLAIN", securityStartTLS, &smtpd{startTLS: true, auth: "PLAIN LOGIN"}},
		{"implicit tls with LOGIN", securityTLS, &smtpd{implicitTLS: true, auth: "LOGIN"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := startSMTP(t, c.server)
			s, _ := newService(t, d, c.security)
			if err := s.Send(context.Background(), sample); err != nil {
				t.Fatal(err)
			}
			if got := onlyRow(t, s); strings.Contains(got.body, "TOKEN123") {
				t.Fatal("the waiting body is not sealed")
			}
			if _, err := s.step(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := onlyRow(t, s)
			if got.status != statusSent || got.body != "" {
				t.Fatalf("after sending: status %q, body kept %v, error %q", got.status, got.body != "", got.lastError)
			}
			messages, logins := d.sent()
			if len(messages) != 1 || len(logins) != 1 || logins[0] != "me@example.com/"+password {
				t.Fatalf("messages %d, logins %v", len(messages), logins)
			}
			checkMessage(t, messages[0])
		})
	}
}

func checkMessage(t *testing.T, raw string) {
	t.Helper()
	m, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "Gocker paneliniz") || !strings.Contains(raw, "server-1") {
		t.Error("the mail does not say which machine it comes from")
	}
	for _, h := range []string{"From", "To", "Date", "Message-Id", "Mime-Version"} {
		if m.Header.Get(h) == "" {
			t.Errorf("header %s is missing", h)
		}
	}
	if m.Header.Get("Auto-Submitted") != "auto-generated" {
		t.Error("Auto-Submitted is missing")
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
	if err != nil || subject != sample.Subject.TR {
		t.Errorf("subject %q, %v", subject, err)
	}
	for _, line := range strings.Split(raw, "\r\n") {
		if len(line) > 998 || strings.ContainsAny(line, "\r\n") {
			t.Errorf("bad line %q", line)
		}
	}
	_, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	parts := multipart.NewReader(m.Body, params["boundary"])
	var bodies []string
	for {
		p, err := parts.NextPart() // decodes quoted-printable
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(p)
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, string(b))
	}
	if len(bodies) != 2 {
		t.Fatalf("%d parts", len(bodies))
	}
	if !strings.Contains(bodies[0], "İkinci paragraf.") || !strings.Contains(bodies[0], sample.Link) {
		t.Errorf("plain part: %s", bodies[0])
	}
	if strings.Contains(bodies[1], "<b>") || !strings.Contains(bodies[1], "&lt;b&gt;") || !strings.Contains(bodies[1], "TOKEN123") {
		t.Errorf("html part is not escaped or has no link: %s", bodies[1])
	}
}

type fakeAddr struct {
	net.Conn
	remote net.Addr
}

func (f fakeAddr) RemoteAddr() net.Addr { return f.remote }

func TestEncryptionRules(t *testing.T) {
	t.Run("missing STARTTLS sends nothing", func(t *testing.T) {
		d := startSMTP(t, &smtpd{auth: "PLAIN"})
		s, _ := newService(t, d, securityStartTLS)
		if err := s.Send(context.Background(), sample); err != nil {
			t.Fatal(err)
		}
		if _, err := s.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if m, l := d.sent(); len(m)+len(l) != 0 {
			t.Fatal("something was sent without encryption")
		}
		if got := onlyRow(t, s); !strings.Contains(decodeFailure(got.lastError, "en"), "STARTTLS") {
			t.Errorf("error %q", got.lastError)
		}
	})
	t.Run("no encryption to a public address", func(t *testing.T) {
		d := startSMTP(t, &smtpd{})
		s, _ := newService(t, d, securityNone)
		dial := s.dial
		s.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := dial(ctx, network, address)
			return fakeAddr{c, &net.TCPAddr{IP: net.ParseIP("203.0.113.9"), Port: 25}}, err
		}
		if err := s.Send(context.Background(), sample); err != nil {
			t.Fatal(err)
		}
		if _, err := s.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if m, _ := d.sent(); len(m) != 0 {
			t.Fatal("sent in the clear to a public server")
		}
	})
	t.Run("no encryption on this machine", func(t *testing.T) {
		d := startSMTP(t, &smtpd{})
		s, _ := newService(t, d, securityNone)
		if err := s.Send(context.Background(), sample); err != nil {
			t.Fatal(err)
		}
		if _, err := s.step(context.Background()); err != nil {
			t.Fatal(err)
		}
		if m, _ := d.sent(); len(m) != 1 {
			t.Fatal("not delivered to a local server")
		}
	})
}

func TestRetries(t *testing.T) {
	d := startSMTP(t, &smtpd{startTLS: true, auth: "PLAIN", rcpt: "451 try later"})
	s, clk := newService(t, d, securityStartTLS)
	ctx := context.Background()
	if err := s.Send(ctx, sample); err != nil {
		t.Fatal(err)
	}
	for i, delay := range retryDelays {
		if _, err := s.step(ctx); err != nil {
			t.Fatal(err)
		}
		got := onlyRow(t, s)
		if got.status != statusQueued || got.attempts != i+1 || got.nextAt != clk.now().Add(delay).UnixMilli() {
			t.Fatalf("attempt %d: %+v", i+1, got)
		}
		if wait, err := s.step(ctx); err != nil || wait != delay {
			t.Fatalf("attempt %d: sleeps %v, %v; want %v", i+1, wait, err, delay)
		}
		clk.add(delay)
	}
	if _, err := s.step(ctx); err != nil {
		t.Fatal(err)
	}
	if got := onlyRow(t, s); got.status != statusFailed || got.attempts != 6 {
		t.Fatalf("after the last attempt: %+v", got)
	}
}

func TestPermanentErrorFailsAtOnce(t *testing.T) {
	d := startSMTP(t, &smtpd{startTLS: true, auth: "PLAIN", rcpt: "550 no such person"})
	s, _ := newService(t, d, securityStartTLS)
	if err := s.Send(context.Background(), sample); err != nil {
		t.Fatal(err)
	}
	if _, err := s.step(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := onlyRow(t, s)
	if got.status != statusFailed || got.attempts != 1 || !strings.Contains(decodeFailure(got.lastError, "tr"), "550 no such person") {
		t.Fatalf("%+v", got)
	}
}

func TestCrashRepeatsAtMostOnce(t *testing.T) {
	d := startSMTP(t, &smtpd{startTLS: true, auth: "PLAIN", rcpt: "451 later"})
	s, clk := newService(t, d, securityStartTLS)
	ctx := context.Background()
	if err := s.Send(ctx, sample); err != nil {
		t.Fatal(err)
	}
	set := func(status string) {
		if _, err := s.store.DB.Exec(`UPDATE outbox SET status=?`, status); err != nil {
			t.Fatal(err)
		}
	}
	restart := func(want string) {
		if err := s.recover(ctx); err != nil {
			t.Fatal(err)
		}
		if got := onlyRow(t, s).status; got != want {
			t.Fatalf("after restart: %s, want %s", got, want)
		}
	}
	set(statusSending)
	restart(statusRecovered)
	// A failed second try keeps the memory of the first crash.
	clk.add(time.Second)
	if _, err := s.step(ctx); err != nil {
		t.Fatal(err)
	}
	if got := onlyRow(t, s).status; got != statusRecovered {
		t.Fatalf("status %s", got)
	}
	set(statusResending)
	restart(statusFailed)
}

func TestRunWakesUpAndStops(t *testing.T) {
	d := startSMTP(t, &smtpd{startTLS: true, auth: "PLAIN"})
	s, _ := newService(t, d, securityStartTLS)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	for range 2 {
		if err := s.Send(ctx, sample); err != nil {
			t.Fatal(err)
		}
		select {
		case <-d.got:
		case <-time.After(5 * time.Second):
			t.Fatal("not delivered")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestHeaderInjection(t *testing.T) {
	for address, ok := range map[string]bool{
		"a@example.com": true, "a.b+c@mail.example.co": true, "root@localhost": true,
		"a@example.com\r\nBcc: x@y.z": false, "a@example.com\n": false, "Ayşe <a@example.com>": false,
		"a@example.com, b@example.com": false, "a b@example.com": false, "<a@example.com>": false,
		"example.com": false, "a@-x.com": false, "": false,
	} {
		if ValidAddress(address) != ok {
			t.Errorf("ValidAddress(%q) = %v", address, !ok)
		}
	}
	from := mail.Address{Name: "G", Address: "g@example.com"}
	for name, f := range map[string]func() error{
		"subject": func() error {
			_, err := build(from, "a@example.com", "x\r\nBcc: e@e.e", "", "", "id", time.Now())
			return err
		},
		"name": func() error {
			_, err := build(mail.Address{Name: "x\ny", Address: from.Address}, "a@example.com", "s", "", "", "id", time.Now())
			return err
		},
		"to": func() error { _, err := build(from, "a@example.com\r\n", "s", "", "", "id", time.Now()); return err },
	} {
		if f() == nil {
			t.Errorf("%s with a line break was accepted", name)
		}
	}
}

func TestOnlyWebLinks(t *testing.T) {
	text, html, err := render(letter{Heading: "h", Body: "b", Link: "javascript:alert(1)"}, "", "")
	if err != nil || strings.Contains(text+html, "javascript:") {
		t.Errorf("%v: %s", err, html)
	}
}
