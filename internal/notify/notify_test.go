package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type post struct {
	mu      sync.Mutex
	mails   []core.Mail
	trouble core.Text
}

func (p *post) Trouble(context.Context, string) core.Text { return p.trouble }
func (p *post) Configured() bool                          { return true }
func (p *post) Send(_ context.Context, m core.Mail) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mails = append(p.mails, m)
	return nil
}

type audit struct{}

func (audit) Record(context.Context, *core.Principal, string, string, string, map[string]any) {}

type hit struct {
	path, body, signature string
}

// inbox is a web server that collects what it receives.
type inbox struct {
	*httptest.Server
	mu     sync.Mutex
	hits   []hit
	status int
}

func newInbox(t *testing.T) *inbox {
	in := &inbox{status: 200}
	in.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		in.mu.Lock()
		defer in.mu.Unlock()
		in.hits = append(in.hits, hit{r.URL.Path, string(b), r.Header.Get("X-Gocker-Signature")})
		if in.status == 302 {
			w.Header().Set("Location", "https://elsewhere.example.com/")
		}
		w.WriteHeader(in.status)
	}))
	t.Cleanup(in.Close)
	return in
}

// newPlainInbox answers without TLS on this machine and writes into in.
func newPlainInbox(t *testing.T, in *inbox) string {
	plain := httptest.NewServer(in.Config.Handler)
	t.Cleanup(plain.Close)
	return plain.URL
}

func (in *inbox) got() []hit {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.hits
}

func newService(t *testing.T) (*Service, *post) {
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
	for _, u := range [][]any{
		{"user_owner", "owner@example.com", core.RoleOwner, "tr", 0, 1},
		{"user_dev", "dev@example.com", core.RoleDeveloper, "en", 0, 2},
		{"user_off", "off@example.com", core.RoleViewer, "en", 1, 3},
	} {
		if _, err := st.DB.Exec(`INSERT INTO users (id, email, name, password_hash, role_id, locale, disabled, created_at) VALUES (?,?,'n','h',?,?,?,?)`, u...); err != nil {
			t.Fatal(err)
		}
	}
	p := &post{}
	s := New(Options{Store: st, Mail: p, Audit: audit{}, PanelURL: func() string { return "https://panel.example.com/" }})
	s.machine = "server-1"
	return s, p
}

// trust lets the service reach the test server on this machine.
func trust(s *Service, in *inbox) {
	s.allow = func(netip.Addr) bool { return true }
	s.client.Transport.(*http.Transport).TLSClientConfig = in.Client().Transport.(*http.Transport).TLSClientConfig
	s.telegram = in.URL
	s.delays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
}

func add(t *testing.T, s *Service, kind string, cfg config, events ...string) channel {
	t.Helper()
	c := channel{id: core.NewID("chan"), kind: kind, name: kind, config: cfg, events: events, enabled: true}
	if err := s.save(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	return c
}

// drain delivers everything queued, one after the other.
func drain(s *Service) {
	for {
		select {
		case m := <-s.queue:
			for _, id := range s.listeners(context.Background(), m) {
				s.deliver(context.Background(), id, m)
			}
		default:
			return
		}
	}
}

var failed = core.Event{Kind: core.EventDeployFailed, Severity: core.SeverityWarning, AppID: "app_1", Link: "/apps/app_1",
	Title: core.T("Failed", "Yayınlanamadı <!channel>"), Body: core.T("Body", "Ayrıntı")}

func TestPublicAddr(t *testing.T) {
	for address, ok := range map[string]bool{
		"93.184.216.34": true, "2606:4700::1111": true,
		"127.0.0.1": false, "::1": false, "0.0.0.0": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false,
		"169.254.169.254": false, "100.100.100.200": false, "fd00:ec2::254": false, "fe80::1": false, "224.0.0.1": false,
		"::ffff:127.0.0.1": false, "64:ff9b::a9fe:a9fe": false, "2002:7f00:1::": false, "255.255.255.255": false,
	} {
		if publicAddr(netip.MustParseAddr(address)) != ok {
			t.Errorf("publicAddr(%s) = %v", address, !ok)
		}
	}
}

func TestInsideAddressesAreRefused(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	if err := s.post(context.Background(), config{}, in.URL+"/secret", []byte("{}")); err == nil || explain(err).EN != explain(errBlocked).EN {
		t.Fatalf("got %v", err)
	}
	for _, c := range []struct{ kind, url string }{
		{kindWebhook, "http://example.com/x"}, {kindWebhook, "https://127.0.0.1/x"}, {kindWebhook, "https://localhost/x"},
		{kindWebhook, "https://[::1]/x"}, {kindWebhook, "https://169.254.169.254/latest"}, {kindWebhook, "https://u:p@example.com/"},
		{kindSlack, "https://evil.example.com/services/x"}, {kindDiscord, "https://discord.com.evil.net/api/webhooks/1"},
	} {
		if s.checkURL(c.kind, config{URL: c.url}) == nil {
			t.Errorf("%s %s was accepted", c.kind, c.url)
		}
	}
	if len(in.got()) != 0 {
		t.Error("the server was reached")
	}
}

func TestChannelMessages(t *testing.T) {
	s, mails := newService(t)
	in := newInbox(t)
	trust(s, in)
	add(t, s, kindWebhook, config{URL: in.URL + "/hook", Secret: "0123456789abcdef"}, core.EventDeployFailed)
	add(t, s, kindSlack, config{URL: in.URL + "/slack"}, core.EventDeployFailed)
	add(t, s, kindDiscord, config{URL: in.URL + "/discord"}, core.EventDeployFailed)
	add(t, s, kindTelegram, config{BotToken: "123:abcdefghijk", ChatID: "-5"}, core.EventDeployFailed)
	add(t, s, kindMail, config{To: "team@example.com"}, core.EventDeployFailed)
	add(t, s, kindWebhook, config{URL: in.URL + "/other"}, core.EventBackupFailed)

	s.Notify(context.Background(), failed)
	s.Notify(context.Background(), failed) // the same thing again within a minute
	drain(s)

	got := map[string]hit{}
	for _, h := range in.got() {
		got[h.path] = h
	}
	if len(in.got()) != 4 || len(mails.mails) != 1 {
		t.Fatalf("%d requests, %d mails", len(in.got()), len(mails.mails))
	}
	mac := hmac.New(sha256.New, []byte("0123456789abcdef"))
	mac.Write([]byte(got["/hook"].body))
	if got["/hook"].signature != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Error("bad signature")
	}
	var hook map[string]any
	if err := json.Unmarshal([]byte(got["/hook"].body), &hook); err != nil {
		t.Fatal(err)
	}
	// The owner reads Turkish.
	if hook["message"] != "Ayrıntı" || hook["link"] != "https://panel.example.com/#/apps/app_1" || hook["panel"] != "server-1" {
		t.Errorf("webhook %v", hook)
	}
	var slack map[string]string
	if err := json.Unmarshal([]byte(got["/slack"].body), &slack); err != nil || strings.Contains(slack["text"], "<!channel>") || !strings.Contains(slack["text"], "server-1") {
		t.Errorf("slack text is not escaped or names no machine: %v %q", err, slack["text"])
	}
	if !strings.Contains(got["/discord"].body, `"parse":[]`) || !strings.Contains(got["/bot123:abcdefghijk/sendMessage"].body, `"chat_id":"-5"`) {
		t.Errorf("requests %v", got)
	}
}

func TestRetriesAndLastError(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	trust(s, in)
	c := add(t, s, kindWebhook, config{URL: in.URL + "/x/secretpath"}, core.EventDeployFailed)
	for _, status := range []int{500, 302} { // a redirect is not followed
		in.status, in.hits = status, nil
		s.deliver(context.Background(), c.id, message{"evt_1", 1767225600000, failed})
		saved, err := s.channel(context.Background(), c.id)
		if err != nil {
			t.Fatal(err)
		}
		v := saved.view("en")
		if len(in.got()) != 4 || !strings.Contains(v.LastError, "code") || strings.Contains(v.LastError+v.Target, "secretpath") {
			t.Fatalf("%d: %d attempts, %+v", status, len(in.got()), v)
		}
		for _, h := range in.got() { // a receiver can recognise the repeats
			if h != in.got()[0] || !strings.Contains(h.body, `"id":"evt_1"`) || !strings.Contains(h.body, `"at":1767225600000`) {
				t.Fatalf("the attempts differ: %v", h)
			}
		}
	}
	in.status = 204
	s.deliver(context.Background(), c.id, message{Event: failed})
	if saved, _ := s.channel(context.Background(), c.id); saved.lastError != "" {
		t.Error("the error was not cleared")
	}
}

func TestAccountEvents(t *testing.T) {
	s, mails := newService(t)
	in := newInbox(t)
	trust(s, in)
	add(t, s, kindSlack, config{URL: in.URL + "/s"}, core.EventSignIn, core.EventAccountChanged)
	ctx := context.Background()
	private := core.T("from 203.0.113.7", "203.0.113.7 adresinden")
	s.Notify(ctx, core.Event{Kind: core.EventSignIn, UserID: "user_dev", Title: core.T("Sign-in", "Giriş"), Body: private})
	s.Notify(ctx, core.Event{Kind: core.EventAccountChanged, UserID: "user_dev", Title: core.T("Password", "Parola"), Body: private})
	s.Notify(ctx, core.Event{Kind: core.EventAccountChanged, UserID: "user_dev", Title: core.T("2FA off", "2FA kapalı"), Body: private})
	s.Notify(ctx, core.Event{Kind: core.EventAccountChanged, UserID: "user_off", Title: core.T("Password", "Parola")})
	drain(s)
	if len(mails.mails) != 3 {
		t.Fatalf("%d mails", len(mails.mails))
	}
	for _, m := range mails.mails {
		if m.To != "dev@example.com" || m.Locale != "en" {
			t.Errorf("mail to %s in %s", m.To, m.Locale)
		}
	}
	hits := in.got()
	if len(hits) != 1 || strings.Contains(hits[0].body, "203.0.113.7") {
		t.Fatalf("channel got %v", hits)
	}
}

func TestRepeatsAndFullQueue(t *testing.T) {
	s, _ := newService(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	ctx := context.Background()
	s.Notify(ctx, failed)
	s.Notify(ctx, failed)
	now = now.Add(repeatWindow)
	s.Notify(ctx, failed)
	if len(s.queue) != 2 {
		t.Fatalf("%d queued", len(s.queue))
	}
	for i := range 2 * queueSize {
		s.Notify(ctx, core.Event{Kind: core.EventAppCrashed, AppID: core.NewID("app"), Severity: string(rune(i))})
	}
	if len(s.queue) != queueSize {
		t.Fatalf("%d queued", len(s.queue))
	}
}

func TestRun(t *testing.T) {
	s, mails := newService(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	s.Notify(ctx, failed) // nothing configured: nothing happens
	add(t, s, kindMail, config{To: "team@example.com"}, core.EventBackupFailed)
	s.Notify(ctx, core.Event{Kind: core.EventBackupFailed, Title: core.T("x", "x")})
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		mails.mu.Lock()
		n := len(mails.mails)
		mails.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not delivered")
		}
	}
	cancel()
	<-done
}

func request(s *Service, p *core.Principal, method, path, body string) (int, string) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api/v1", func(c *gin.Context) { httpx.SetUser(c, p) })
	s.Routes(nil, api)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body)))
	return w.Code, w.Body.String()
}

func TestRoutes(t *testing.T) {
	s, _ := newService(t)
	admin := &core.Principal{Caps: []core.Cap{core.CapAlerts}, Locale: "en", Grants: []core.Grant{{Kind: core.GrantApp, TargetID: core.GrantAny, Level: core.LevelView}}}
	other := &core.Principal{Caps: []core.Cap{core.CapMail}}
	for _, route := range []string{"GET /channels", "POST /channels", "PUT /channels/x", "DELETE /channels/x", "POST /channels/x/test"} {
		method, path, _ := strings.Cut(route, " ")
		if code, _ := request(s, other, method, path, "{}"); code != 403 {
			t.Errorf("%s: %d", route, code)
		}
	}
	code, body := request(s, admin, "POST", "/channels",
		`{"kind":"webhook","name":"","config":{"url":"https://hooks.example.com/T0/topsecret"},"events":["app.crashed"],"enabled":true}`)
	if code != 200 || strings.Contains(body, "topsecret") || !strings.Contains(body, "https://hooks.example.com/…") {
		t.Fatalf("%d %s", code, body)
	}
	var created struct{ Item channelView }
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	before, err := s.channel(context.Background(), created.Item.ID)
	if err != nil || len(before.config.Secret) < 32 {
		t.Fatalf("no signing secret: %v", err)
	}
	var sealed string
	if err := s.store.DB.QueryRow(`SELECT config_enc FROM channels`).Scan(&sealed); err != nil || strings.Contains(sealed, "topsecret") {
		t.Fatal("config is not sealed", err)
	}
	// The page sends no config when it only renames: everything saved stays.
	code, body = request(s, admin, "PUT", "/channels/"+before.id, `{"kind":"webhook","name":"Ops","config":{},"events":[],"enabled":false}`)
	after, err := s.channel(context.Background(), before.id)
	if code != 200 || err != nil || after.config != before.config || after.name != "Ops" || after.enabled {
		t.Fatalf("%d %s %+v %v", code, body, after, err)
	}
	for _, bad := range []string{
		`{"kind":"telegram","config":{},"events":[]}`,
		`{"kind":"pager","config":{},"events":[]}`,
		`{"kind":"mail","config":{"to":"a@b.com\r\nBcc: c@d.com"},"events":[]}`,
		`{"kind":"mail","config":{"to":"a@b.com"},"events":["security.account"]}`,
	} {
		if code, body := request(s, admin, "POST", "/channels", bad); code != 400 {
			t.Errorf("%s: %d %s", bad, code, body)
		}
	}
	if code, _ := request(s, admin, "DELETE", "/channels/"+before.id, ""); code != 200 {
		t.Fatal(code)
	}
	if code, _ := request(s, admin, "POST", "/channels/"+before.id+"/test", ""); code != 404 {
		t.Fatal(code)
	}
}
