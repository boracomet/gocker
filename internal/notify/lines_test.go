package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// run starts the service and returns a function that stops it and waits.
func run(s *Service) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

func (p *post) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.mails)
}

func TestDifferentNewsIsNotARepeat(t *testing.T) {
	s, mails := newService(t)
	ctx := context.Background()
	fires := func(title, key string) {
		s.Notify(ctx, core.Event{Kind: core.EventAlertFiring, Title: core.T(title, title), Key: key})
	}
	fires("The processor is very busy", "")
	fires("The disk is almost full", "rule_1")
	fires("The disk is almost full", "rule_2")
	fires("The disk is almost full", "rule_2")
	if len(s.queue) != 3 {
		t.Fatalf("%d queued", len(s.queue))
	}
	for _, from := range []string{"203.0.113.7", "198.51.100.9", "198.51.100.9"} {
		s.Notify(ctx, core.Event{Kind: core.EventAccountChanged, UserID: "user_dev", Title: core.T("Sign-in", "Giriş"), Body: core.T(from, from)})
	}
	if mails.count() != 2 {
		t.Fatalf("%d mails", mails.count())
	}
}

// Dead services must hold up neither other channels nor the mails about somebody's account.
func TestDeadChannelsOnlyDelayThemselves(t *testing.T) {
	s, mails := newService(t)
	in := newInbox(t)
	trust(s, in)
	var asked atomic.Int32
	hang := make(chan struct{})
	dead := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1); <-hang }))
	dead.TLS = in.TLS.Clone()
	dead.StartTLS()
	defer dead.Close()
	defer close(hang)
	for range 9 {
		add(t, s, kindWebhook, config{URL: dead.URL}, core.EventAppCrashed)
	}
	add(t, s, kindWebhook, config{URL: in.URL + "/alive"}, core.EventAppCrashed)
	defer run(s)()
	for _, app := range []string{"app_1", "app_2", "app_3"} {
		s.Notify(context.Background(), core.Event{Kind: core.EventAppCrashed, AppID: app})
	}
	s.Notify(context.Background(), core.Event{Kind: core.EventAccountChanged, UserID: "user_dev", Title: core.T("Password", "Parola")})
	if mails.count() != 1 {
		t.Fatal("the mail about the account waits")
	}
	until(t, "the working channel waits for the dead ones", func() bool { return len(in.got()) == 3 && asked.Load() == 9 })
}

func TestUndeliveredMessagesSurviveARestart(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	in.status = 500
	trust(s, in)
	s.delays = []time.Duration{time.Hour}
	add(t, s, kindWebhook, config{URL: in.URL}, core.EventAlertFiring)
	stop := run(s)
	fires := func(s *Service, title string) {
		s.Notify(context.Background(), core.Event{Kind: core.EventAlertFiring, Title: core.T(title, title), Severity: core.SeverityCritical})
	}
	fires(s, "The disk is almost full")
	until(t, "not tried", func() bool { return len(in.got()) == 1 })
	fires(s, "The memory is almost full")
	stop()
	var saved string
	if err := s.store.DB.QueryRow(`SELECT value FROM settings WHERE key=?`, pendingKey).Scan(&saved); err != nil || strings.Contains(saved, "disk") {
		t.Fatalf("not kept or not sealed: %v %s", err, saved)
	}
	fires(s, "Too late") // must not block or panic

	again := New(Options{Store: s.store, Mail: s.mail, Audit: s.audit})
	trust(again, in)
	in.mu.Lock()
	first := in.hits[0]
	in.status, in.hits = 200, nil
	in.mu.Unlock()
	stop = run(again)
	until(t, "not sent after the restart", func() bool { return len(in.got()) == 2 })
	// The inbox counts a message before its answer is back. Stopping in between would rightly keep the message.
	until(t, "still in line", func() bool {
		again.mu.Lock()
		defer again.mu.Unlock()
		return len(again.lines) == 0
	})
	stop()
	id := func(body string) string { _, rest, _ := strings.Cut(body, `"id":"`); return rest[:20] }
	if id(in.got()[0].body) != id(first.body) || !strings.Contains(in.got()[1].body, "memory") {
		t.Errorf("other messages arrived: %v", in.got())
	}
	if raw, err := s.store.SecretSetting(context.Background(), pendingKey); raw != "" || err != nil {
		t.Errorf("still kept: %q %v", raw, err)
	}
}

func TestLineIsBounded(t *testing.T) {
	s, _ := newService(t)
	s.lines["chan_1"] = nil // a worker is busy
	for i := range 2 * lineSize {
		s.enqueue(context.Background(), nil, "chan_1", message{At: int64(i)})
	}
	line := s.lines["chan_1"]
	if len(line) != lineSize || line[0].At != 0 || line[1].At != lineSize+1 || line[lineSize-1].At != 2*lineSize-1 {
		t.Fatalf("%d in line, from %d", len(line), line[1].At)
	}
}

func TestChannelRules(t *testing.T) {
	s, mails := newService(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	blind := &core.Principal{UserID: "u1", Caps: []core.Cap{core.CapAlerts}, Locale: "en", Grants: []core.Grant{{Kind: core.GrantApp, TargetID: "app_1", Level: core.LevelManage}}}
	body := func(event string) string {
		return `{"kind":"mail","config":{"to":"team@example.com"},"events":["` + event + `"],"enabled":true}`
	}
	for _, e := range offered {
		want := 403
		if e.ID == core.EventSignIn || e.ID == core.EventUpdate {
			want = 200
		}
		if code, answer := request(s, blind, "POST", "/channels", body(e.ID)); code != want {
			t.Errorf("%s: %d %s", e.ID, code, answer)
		}
	}
	// The same rule holds for a channel somebody else made: its address could be changed.
	c := add(t, s, kindMail, config{To: "team@example.com"}, core.EventAppCrashed)
	if code, _ := request(s, blind, "PUT", "/channels/"+c.id, body(core.EventAppCrashed)); code != 403 {
		t.Errorf("change: %d", code)
	}

	mails.trouble = core.T("The server did not accept the password", "Sunucu parolayı kabul etmedi")
	if _, answer := request(s, blind, "GET", "/channels", ""); !strings.Contains(answer, "did not accept the password") {
		t.Errorf("a mail channel looks healthy although no mail leaves: %s", answer)
	}

	test := func(id string) int { code, _ := request(s, blind, "POST", "/channels/"+id+"/test", ""); return code }
	if test(c.id) != 200 || test(c.id) != 429 {
		t.Error("tests of one channel are not limited")
	}
	for range testsPerHour - 1 {
		now = now.Add(testWindow)
		if code := test(c.id); code != 200 {
			t.Fatalf("test refused: %d", code)
		}
	}
	now = now.Add(testWindow)
	if test(c.id) != 429 || mails.count() != testsPerHour {
		t.Errorf("tests of one person are not limited: %d mails", mails.count())
	}
}

func TestOwnWebhookSecretIsUsed(t *testing.T) {
	s, _ := newService(t)
	owner := &core.Principal{UserID: "u1", RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}}
	code, answer := request(s, owner, "POST", "/channels",
		`{"kind":"webhook","config":{"url":"https://hooks.example.com/x","secret":"my-own-signing-secret"},"events":["app.crashed"],"enabled":true}`)
	list, err := s.channels(context.Background())
	if code != 200 || err != nil || len(list) != 1 || list[0].config.Secret != "my-own-signing-secret" || strings.Contains(answer, "my-own") {
		t.Fatalf("%d %s %v", code, answer, err)
	}
}

func TestLinksThatWorkNowhereElse(t *testing.T) {
	s, _ := newService(t)
	s.panelURL = func() string { return "http://127.0.0.1:7878" }
	if got := s.link("/monitoring"); got != "" {
		t.Errorf("link %q opens the reader's own computer", got)
	}
}
