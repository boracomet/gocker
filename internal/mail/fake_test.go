package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"net"
	"net/http/httptest"
	"net/textproto"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// smtpd is a small mail server for tests.
type smtpd struct {
	implicitTLS, startTLS bool
	auth                  string // mechanisms offered
	rcpt                  string // answer to RCPT; "" accepts
	login                 string // answer to a sign-in; "" accepts
	silent                bool   // takes the mail and never confirms it

	tls  *tls.Config
	pool *x509.CertPool
	port int

	mu       sync.Mutex
	messages []string
	logins   []string // "user/password"
	lines    []string // every command received
	got      chan struct{}
}

func startSMTP(t *testing.T, d *smtpd) *smtpd {
	t.Helper()
	web := httptest.NewTLSServer(nil) // only for its certificate, valid for 127.0.0.1
	d.tls = &tls.Config{Certificates: web.TLS.Certificates}
	d.pool = x509.NewCertPool()
	d.pool.AddCert(web.Certificate())
	web.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d.port = l.Addr().(*net.TCPAddr).Port
	d.got = make(chan struct{}, 16)
	var wg sync.WaitGroup
	t.Cleanup(func() { l.Close(); wg.Wait() })
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { d.serve(c) })
		}
	})
	return d
}

func (d *smtpd) serve(c net.Conn) {
	defer func() { c.Close() }()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	secure := d.implicitTLS
	if secure {
		c = tls.Server(c, d.tls)
	}
	r := bufio.NewReader(c)
	say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
	read := func() (string, bool) {
		s, err := r.ReadString('\n')
		s = strings.TrimRight(s, "\r\n")
		d.mu.Lock()
		d.lines = append(d.lines, s)
		d.mu.Unlock()
		return s, err == nil
	}
	b64 := func(s string) string { b, _ := base64.StdEncoding.DecodeString(s); return string(b) }
	login := func(u, p string) {
		d.mu.Lock()
		d.logins = append(d.logins, u+"/"+p)
		answer := d.login
		d.mu.Unlock()
		if answer == "" {
			answer = "235 ok"
		}
		say(answer)
	}
	say("220 hello")
	for {
		line, ok := read()
		if !ok {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO":
			say("250-test")
			if d.startTLS && !secure {
				say("250-STARTTLS")
			}
			say("250 AUTH " + d.auth)
		case "STARTTLS":
			say("220 go")
			c = tls.Server(c, d.tls)
			r, secure = bufio.NewReader(c), true
		case "AUTH":
			mech, initial, _ := strings.Cut(arg, " ")
			if mech == "PLAIN" {
				parts := strings.Split(b64(initial), "\x00")
				login(parts[1], parts[2])
				continue
			}
			say("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
			u, _ := read()
			say("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
			p, _ := read()
			login(b64(u), b64(p))
		case "RCPT":
			d.mu.Lock()
			answer := d.rcpt
			d.mu.Unlock()
			if answer == "" {
				answer = "250 ok"
			}
			say(answer)
		case "DATA":
			say("354 go")
			var msg strings.Builder
			for {
				s, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if s == ".\r\n" {
					break
				}
				msg.WriteString(s)
			}
			d.mu.Lock()
			d.messages = append(d.messages, msg.String())
			d.mu.Unlock()
			if d.silent {
				_, _ = r.ReadByte() // until the other side gives up
				return
			}
			say("250 queued")
			d.got <- struct{}{}
		case "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

// answer changes what the server says from now on.
func (d *smtpd) answer(login, rcpt string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.login, d.rcpt = login, rcpt
}

func (d *smtpd) sent() (messages, logins []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.messages, d.logins
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type audit struct{ actions []string }

func (a *audit) Record(_ context.Context, _ *core.Principal, action, _, _ string, _ map[string]any) {
	a.actions = append(a.actions, action)
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(dir, "gocker.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

const password = "s3cret-Parola"

// newService returns a service set up to use the given server.
func newService(t *testing.T, d *smtpd, security string) (*Service, *clock) {
	t.Helper()
	s := New(Options{Store: newStore(t), Audit: &audit{}, PanelURL: func() string { return "https://panel.example.com" }})
	c := &clock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	s.now, s.roots, s.machine = c.now, d.pool, "server-1"
	s.queue = waits{3 * time.Second, 3 * time.Second, 3 * time.Second}
	s.live = s.queue
	user, pw := "me@example.com", password
	in := settingsInput{Host: "127.0.0.1", Port: d.port, Security: security, Username: &user,
		Password: &pw, FromName: "Gocker Şahin", FromAddress: "panel@example.com"}
	if security == securityNone {
		user, pw = "", ""
	}
	if _, err := s.save(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	return s, c
}

var sample = core.Mail{
	To: "ayse@example.org", Locale: "tr",
	Subject: core.T("Hello", "Merhaba Ayşe, parolanız için bağlantı hazır ve bir saat boyunca çalışacak"),
	Heading: core.T("Hi", "Selam"),
	Body:    core.T("a", "Birinci paragraf <b>.\n\nİkinci paragraf."),
	Button:  core.T("Go", "Git"),
	Link:    "https://panel.example.com/#/reset/TOKEN123",
}

type mailRow struct {
	status, body, lastError string
	attempts                int
	nextAt                  int64
}

func onlyRow(t *testing.T, s *Service) (r mailRow) {
	t.Helper()
	if err := s.store.DB.QueryRow(`SELECT status, body_enc, last_error, attempts, next_at FROM outbox`).Scan(&r.status, &r.body, &r.lastError, &r.attempts, &r.nextAt); err != nil {
		t.Fatal(err)
	}
	return r
}

func protoError(code int, msg string) *textproto.Error {
	return &textproto.Error{Code: code, Msg: msg}
}
