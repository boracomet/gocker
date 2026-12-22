package mail

import (
	"context"
	"errors"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func step(t *testing.T, s *Service) {
	t.Helper()
	if _, err := s.step(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func send(t *testing.T, s *Service, to string) {
	t.Helper()
	m := sample
	m.To = to
	if err := s.Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
}

func resave(t *testing.T, s *Service) {
	t.Helper()
	c := s.cfg.Load()
	pw := password
	if _, err := s.save(context.Background(), settingsInput{Host: c.Host, Port: c.Port, Security: c.Security, Username: c.Username, Password: &pw, FromAddress: c.FromAddress}); err != nil {
		t.Fatal(err)
	}
}

// A problem of the account must not cost any mail: when the account works again, everything leaves.
func TestAccountProblemsKeepTheMail(t *testing.T) {
	for name, answers := range map[string][2]string{
		"wrong password": {"535 5.7.8 not accepted", ""},
		"daily limit":    {"", "550 5.4.5 Daily user sending limit exceeded"},
	} {
		t.Run(name, func(t *testing.T) {
			d := startSMTP(t, &smtpd{startTLS: true, auth: "PLAIN"})
			d.answer(answers[0], answers[1])
			s, clk := newService(t, d, securityStartTLS)
			send(t, s, "a@example.org")
			send(t, s, "b@example.org")
			for range 8 {
				step(t, s)
				step(t, s) // the queue pauses: the second mail does not sign in as well
				if wait := s.hold.left(clk.now()); wait < time.Minute || wait > time.Hour {
					t.Fatalf("pause of %v", wait)
				}
				if s.Trouble(context.Background(), "c@example.org").IsZero() {
					t.Fatal("nobody would hear about it")
				}
				clk.add(time.Hour)
			}
			if _, logins := d.sent(); len(logins) != 8 {
				t.Fatalf("%d sign-ins", len(logins))
			}
			d.answer("", "")
			resave(t, s)
			step(t, s)
			step(t, s)
			if m, _ := d.sent(); len(m) != 2 {
				t.Fatalf("%d mails delivered after the account was corrected", len(m))
			}
			if why := s.Trouble(context.Background(), "a@example.org"); !why.IsZero() {
				t.Fatalf("still in trouble: %s", why.EN)
			}
		})
	}
}

func TestLimitIsNotConfusedWithTheMail(t *testing.T) {
	for msg, want := range map[string]bool{
		"5.4.5 Daily user sending limit exceeded": true, "5.7.1 Email rate limited": true, "5.7.1 Daily SMTP relay sending limit exceeded": true,
		"5.2.2 The recipient's quota limit exceeded": false, "5.3.4 Message size limit exceeded": false, "message size limit exceeded": false,
		"5.1.1 no such person": false, "": false,
	} {
		if limitReached(protoError(550, msg)) != want {
			t.Errorf("%q: %v", msg, !want)
		}
	}
	if !strings.Contains(explain(protoError(535, "5.7.139 Authentication unsuccessful, basic authentication is disabled."), config{}).EN, "Microsoft") {
		t.Error("Microsoft's answer is not explained")
	}
}

// A server that takes the mail and does not confirm it gets one more try, with the same Message-ID and date.
func TestUnconfirmedMailIsRepeatedOnce(t *testing.T) {
	d := startSMTP(t, &smtpd{startTLS: true, auth: "PLAIN", silent: true})
	s, clk := newService(t, d, securityStartTLS)
	s.queue.final = 50 * time.Millisecond
	send(t, s, "a@example.org")
	written := clk.now()
	for range 5 {
		step(t, s)
		clk.add(7 * time.Hour)
	}
	messages, _ := d.sent()
	if len(messages) != 2 {
		t.Fatalf("%d copies", len(messages))
	}
	var id string
	for _, raw := range messages {
		m, err := mail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if at, err := m.Header.Date(); err != nil || !at.Equal(written) {
			t.Errorf("date %v, %v", at, err)
		}
		if id != "" && m.Header.Get("Message-Id") != id {
			t.Error("the copies have different Message-IDs")
		}
		id = m.Header.Get("Message-Id")
	}
	if got := onlyRow(t, s); got.status != statusFailed || !strings.Contains(decodeFailure(got.lastError, "en"), "may already have arrived") {
		t.Fatalf("%+v", got)
	}
}

func TestOldMailDoesNotLeaveLater(t *testing.T) {
	d := startSMTP(t, &smtpd{startTLS: true, auth: "PLAIN"})
	d.answer("535 no", "")
	s, clk := newService(t, d, securityStartTLS)
	ctx := context.Background()
	m := sample
	m.Until = clk.now().Add(time.Hour).UnixMilli()
	if err := s.Send(ctx, m); err != nil {
		t.Fatal(err)
	}
	step(t, s)
	d.answer("", "")
	clk.add(time.Hour)
	resave(t, s)
	step(t, s) // the link is dead by now
	if got := onlyRow(t, s); got.status != statusFailed || !strings.Contains(decodeFailure(got.lastError, "en"), "waited too long") {
		t.Fatalf("%+v", got)
	}
	if messages, _ := d.sent(); len(messages) != 0 {
		t.Fatal("a mail with a dead link was sent")
	}

	// A mail without an end waits while mail is off, but its row and its link do not stay for ever.
	if _, err := s.store.DB.Exec(`DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}
	send(t, s, "a@example.org")
	if _, err := s.save(ctx, settingsInput{}); err != nil {
		t.Fatal(err)
	}
	clk.add(keepRows - time.Hour)
	if err := s.purge(ctx); err != nil || onlyRow(t, s).status != statusQueued {
		t.Fatalf("deleted too early: %v", err)
	}
	clk.add(2 * time.Hour)
	if err := s.purge(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.store.DB.QueryRow(`SELECT COUNT(*) FROM outbox`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d rows with their links are still there, %v", n, err)
	}
}

func TestOneAddressCannotFillTheOutbox(t *testing.T) {
	s, _ := newService(t, &smtpd{port: 1}, securityNone)
	for range maxPerAddress {
		send(t, s, "flood@example.org")
	}
	m := sample
	m.To = "Flood@example.org"
	if err := s.Send(context.Background(), m); err == nil {
		t.Fatal("the outbox takes any number of mails for one address")
	}
	send(t, s, "somebody.else@example.org")
}

func TestEndlessAnswer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	sent := make(chan int, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Write([]byte("220 "))
		n, block := 0, make([]byte, 64<<10) // zeros, never a line break
		for err == nil && n < 64<<20 {
			var w int
			w, err = c.Write(block)
			n += w
		}
		sent <- n
	}()
	s, _ := newService(t, &smtpd{port: l.Addr().(*net.TCPAddr).Port}, securityNone)
	_, err = s.transmit(context.Background(), *s.cfg.Load(), "", "a@example.org", []byte("x"), s.queue)
	if !errors.Is(err, errTalk) {
		t.Fatalf("got %v", err)
	}
	if n := <-sent; n >= 64<<20 {
		t.Fatal("everything was read")
	}
}

func TestInsideAddresses(t *testing.T) {
	s := New(Options{Store: newStore(t)})
	for _, address := range []string{"169.254.169.254:80", "[fe80::1]:25", "[::ffff:169.254.169.254]:25"} {
		if _, err := s.dial(context.Background(), "tcp", address); !errors.Is(err, errInside) {
			t.Errorf("%s: %v", address, err)
		}
	}
	for _, err := range []error{&net.OpError{Op: "dial", Err: errors.New("connect: connection refused")}, errors.New(`short response: "* OK Dovecot ready."`)} {
		if d := detail(err, "", ""); d != "" {
			t.Errorf("detail %q tells about an inside service", d)
		}
	}
}

// Whoever chooses the mail server can open every account, so mail.manage alone is not enough.
func TestWhoMayChooseTheServer(t *testing.T) {
	st := newStore(t)
	confirmed := false
	s := New(Options{Store: st, Audit: &audit{}, Confirm: func(c *gin.Context) {
		if !confirmed {
			httpx.Fail(c, errConfirm)
		}
	}})
	const body = `{"host":"mail.example.net","port":587,"security":"starttls","fromAddress":"a@example.net"}`
	put := func(s *Service, p *core.Principal, want int, code string) {
		t.Helper()
		if got, answer := request(s, p, "PUT", "/mail/settings", body); got != want || !strings.Contains(answer, code) || want != 200 && s.Configured() {
			t.Fatalf("%d %s, want %d %s", got, answer, want, code)
		}
	}
	mailOnly := &core.Principal{Caps: []core.Cap{core.CapMail, core.CapUsersManage}}
	put(s, admin, 403, "confirm_required")
	put(New(Options{Store: st, Audit: &audit{}}), admin, 403, "confirm_required") // not wired: refuse
	confirmed = true
	put(s, mailOnly, 403, "forbidden")
	put(s, admin, 200, "mail.example.net")
	if code, _ := request(s, mailOnly, "GET", "/mail/settings", ""); code != 200 {
		t.Errorf("reading the settings: %d", code)
	}
}

func TestSubjectsAreHidden(t *testing.T) {
	s, _ := newService(t, &smtpd{port: 1}, securityNone)
	mailOnly := &core.Principal{Caps: []core.Cap{core.CapMail}, Locale: "en"}
	send(t, s, "a@example.org")
	if _, body := request(s, mailOnly, "GET", "/mail/outbox", ""); strings.Contains(body, sample.Subject.TR) || !strings.Contains(body, "Hidden") {
		t.Errorf("a role without apps reads %s", body)
	}
	sees := &core.Principal{Caps: mailOnly.Caps, Grants: []core.Grant{{Kind: core.GrantApp, TargetID: core.GrantAny, Level: core.LevelView}}}
	if _, body := request(s, sees, "GET", "/mail/outbox", ""); !strings.Contains(body, sample.Subject.TR) {
		t.Errorf("subject is missing: %s", body)
	}
}

func TestTestMailsAreLimited(t *testing.T) {
	d := startSMTP(t, &smtpd{})
	d.got = make(chan struct{}, 100)
	s, clk := newService(t, d, securityNone)
	last := 0
	for range 21 {
		last, _ = request(s, admin, "POST", "/mail/test", `{"to":"a@example.com"}`)
	}
	if m, _ := d.sent(); last != 429 || len(m) != 20 {
		t.Fatalf("%d after %d mails", last, len(m))
	}
	clk.add(time.Hour)
	if last, _ = request(s, admin, "POST", "/mail/test", `{"to":"a@example.com"}`); last != 200 {
		t.Fatalf("%d after an hour", last)
	}
}

func TestOnlyHere(t *testing.T) {
	for address, want := range map[string]bool{
		"http://127.0.0.1:7878": true, "http://localhost:1": true, "http://[::1]:7878/x": true, "http://a.localhost": true,
		"https://panel.example.com": false, "http://10.8.0.1:7878": false, "": false,
	} {
		if OnlyHere(address) != want {
			t.Errorf("OnlyHere(%q) = %v", address, !want)
		}
	}
	text, _, err := render(letter{Heading: "h", Body: "b"}, "http://127.0.0.1:7878", "server-1")
	if err != nil || strings.Contains(text, "127.0.0.1") || !strings.Contains(text, "server-1") {
		t.Errorf("%v: %s", err, text)
	}
}
