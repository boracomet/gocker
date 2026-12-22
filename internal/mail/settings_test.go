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

func TestDetailHidesThePassword(t *testing.T) {
	blob := base64.StdEncoding.EncodeToString([]byte("\x00u\x00" + password))
	got := detail(&textproto.Error{Code: 535, Msg: "bad " + password + " " + blob}, "u", password)
	if !strings.HasPrefix(got, "535 bad ***") || strings.Contains(got, password) || strings.Contains(got, blob) {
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
