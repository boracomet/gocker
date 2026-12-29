package mail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func request(s *Service, p *core.Principal, method, path, body string) (int, string) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api/v1", func(c *gin.Context) { httpx.SetUser(c, p) })
	s.Routes(nil, api)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body)))
	return w.Code, w.Body.String()
}

var admin = &core.Principal{Caps: []core.Cap{core.CapAll}, Locale: "en"}

func confirmed(*gin.Context) {}

func TestEveryRouteNeedsTheCapability(t *testing.T) {
	s := New(Options{Store: newStore(t), Audit: &audit{}})
	for _, route := range []string{"GET /mail/settings", "PUT /mail/settings", "GET /mail/presets", "POST /mail/test",
		"GET /mail/outbox", "POST /mail/outbox/x/retry", "DELETE /mail/outbox/x", "GET /mail/dns"} {
		method, path, _ := strings.Cut(route, " ")
		if code, _ := request(s, &core.Principal{Caps: []core.Cap{core.CapAlerts}}, method, path, "{}"); code != 403 {
			t.Errorf("%s: %d", route, code)
		}
	}
}

func TestSettingsProtectThePassword(t *testing.T) {
	s := New(Options{Store: newStore(t), Audit: &audit{}, Confirm: confirmed})
	if s.Configured() {
		t.Fatal("configured before setup")
	}
	if err := s.Send(context.Background(), sample); !errors.Is(err, errNotConfigured) {
		t.Fatalf("Send: %v", err)
	}
	put := func(host, security, pw string) (int, string) {
		body := `{"host":"` + host + `","port":587,"security":"` + security + `","username":"u","password":` + pw + `,"fromName":"G","fromAddress":"g@example.com"}`
		return request(s, admin, http.MethodPut, "/mail/settings", body)
	}
	steps := []struct {
		name, host, security, password string
		status                         int
		contains                       string
	}{
		{"first save", "smtp.example.com", "starttls", `"hunter2hunter2"`, 200, `"hasPassword":true`},
		{"null keeps it", "smtp.example.com", "tls", `null`, 200, `"hasPassword":true`},
		{"new server needs it again", "evil.example.net", "starttls", `null`, 400, `"field":"password"`},
		{"never in the clear", "smtp.example.com", "none", `null`, 400, "password_needs_encryption"},
		{"public server needs encryption", "203.0.113.5", "none", `""`, 400, "encryption_required"},
		{"bad host", "smtp.example.com/x", "starttls", `null`, 400, "bad_host"},
		{"empty turns mail off", "", "starttls", `null`, 200, `"host":""`},
	}
	for _, c := range steps {
		status, body := put(c.host, c.security, c.password)
		if status != c.status || !strings.Contains(body, c.contains) || strings.Contains(body, "hunter2") {
			t.Fatalf("%s: %d %s", c.name, status, body)
		}
		if c.name == "first save" {
			var stored map[string]any
			if _, err := s.store.Setting(context.Background(), settingsKey, &stored); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(stored)
			if strings.Contains(string(raw), "hunter2") {
				t.Fatal("password stored in the clear")
			}
			if !New(Options{Store: s.store}).Configured() {
				t.Fatal("settings do not survive a restart")
			}
		}
	}
}

func TestSettingsProtectTheUsername(t *testing.T) {
	const token = "fake-server-api-token"
	const replacement = "new-smtp-user"
	ctx := context.Background()
	st := newStore(t)
	legacy := map[string]any{
		"host": "smtp.example.com", "port": 587, "security": "starttls", "fromAddress": "g@example.com",
		"username": token, "passwordEnc": st.Box.Seal(passwordScope, token),
	}
	if err := st.SetSetting(ctx, settingsKey, legacy); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Store: st, Audit: &audit{}, Confirm: confirmed})
	mailOnly := &core.Principal{Caps: []core.Cap{core.CapMail}, Locale: "en"}
	assertView := func(code int, body, present string) {
		t.Helper()
		if code != 200 || !strings.Contains(body, `"hasUsername":`+present) ||
			strings.Contains(body, `"username":`) || strings.Contains(body, `"usernameEnc":`) ||
			strings.Contains(body, token) || strings.Contains(body, replacement) {
			t.Fatalf("unexpected settings response: %d %s", code, body)
		}
	}
	assertStored := func(want string) {
		t.Helper()
		var raw map[string]json.RawMessage
		if ok, err := st.Setting(ctx, settingsKey, &raw); !ok || err != nil {
			t.Fatalf("reading settings: %t %v", ok, err)
		}
		if _, exists := raw["username"]; exists {
			t.Fatal("plaintext username still in settings")
		}
		if got := New(Options{Store: st}).cfg.Load().Username; got != want {
			t.Fatal("SMTP username did not survive restart")
		}
	}
	code, body := request(s, mailOnly, http.MethodGet, "/mail/settings", "")
	assertView(code, body, "true")
	assertStored(token)

	put := func(host, credentials string) (int, string) {
		t.Helper()
		return request(s, admin, http.MethodPut, "/mail/settings",
			`{"host":"`+host+`","port":587,"security":"starttls","fromAddress":"g@example.com"`+credentials+`}`)
	}
	code, body = put("smtp.example.com", `,"username":null`)
	assertView(code, body, "true")
	assertStored(token)
	if code, body = put("other.example.com", `,"password":"new-password"`); code != 400 || !strings.Contains(body, "username_again") {
		t.Fatalf("reusing username on another host: %d %s", code, body)
	}
	code, body = put("other.example.com", `,"password":"new-password","username":"`+replacement+`"`)
	assertView(code, body, "true")
	assertStored(replacement)
	code, body = put("other.example.com", `,"username":""`)
	assertView(code, body, "false")
	assertStored("")
}

func TestDetailHidesCredentials(t *testing.T) {
	const username = "fake-smtp-token"
	encode := base64.StdEncoding.EncodeToString
	msg := strings.Join([]string{username, encode([]byte(username)), password, encode([]byte(password)),
		encode([]byte("\x00" + username + "\x00" + password))}, " ")
	got := detail(&textproto.Error{Code: 535, Msg: msg}, username, password)
	if got != "535 *** *** *** *** ***" {
		t.Errorf("detail %q", got)
	}
}

func TestOutboxRoutes(t *testing.T) {
	d := startSMTP(t, &smtpd{startTLS: true, auth: "PLAIN"})
	s, _ := newService(t, d, securityStartTLS)
	if err := s.Send(context.Background(), sample); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := s.store.DB.QueryRow(`SELECT id FROM outbox`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB.Exec(`UPDATE outbox SET status='sending'`); err != nil {
		t.Fatal(err)
	}
	code, body := request(s, admin, "GET", "/mail/outbox?status=queued", "")
	if code != 200 || !strings.Contains(body, `"status":"queued"`) || !strings.Contains(body, `"queued":1`) || strings.Contains(body, "TOKEN123") {
		t.Fatalf("%d %s", code, body)
	}
	if _, body = request(s, admin, "GET", "/mail/outbox?status=failed", ""); !strings.Contains(body, `"items":[]`) {
		t.Fatal(body)
	}
	if _, err := s.store.DB.Exec(`UPDATE outbox SET status='sent'`); err != nil {
		t.Fatal(err)
	}
	if code, _ = request(s, admin, "POST", "/mail/outbox/"+id+"/retry", ""); code != 409 {
		t.Fatalf("retry of a sent mail: %d", code)
	}
	if code, _ = request(s, admin, "DELETE", "/mail/outbox/"+id, ""); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ = request(s, admin, "DELETE", "/mail/outbox/"+id, ""); code != 404 {
		t.Fatalf("delete again: %d", code)
	}
}

func TestTestRoute(t *testing.T) {
	d := startSMTP(t, &smtpd{startTLS: true, auth: "PLAIN"})
	s, _ := newService(t, d, securityStartTLS)
	if code, body := request(s, admin, "POST", "/mail/test", `{"to":"a@example.com"}`); code != 200 || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("%d %s", code, body)
	}
	s.dial = func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
	}
	if _, body := request(s, admin, "POST", "/mail/test", `{"to":"a@example.com"}`); !strings.Contains(body, `"ok":false`) || !strings.Contains(body, "no such host") {
		t.Fatal(body)
	}
}
