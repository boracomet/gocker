package tunnel

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type obj = map[string]any

// panel is the real guarded engine with this service as its network policy.
type panel struct {
	t    *testing.T
	s    *Service
	dir  string
	h    http.Handler
	user *core.Principal
	ip   string // where requests come from
	host string
	tls  bool

	taken map[int]bool     // UDP ports in use on this machine
	live  map[string]int64 // what the running tunnel says, nil = it cannot be asked
}

func (p *panel) Authenticate(*http.Request, string) (*core.Principal, error) { return p.user, nil }

func ifs(prefixes ...string) func() ([]iface, error) {
	var out []iface
	for _, p := range prefixes {
		out = append(out, iface{up: true, addrs: []netip.Prefix{netip.MustParsePrefix(p)}})
	}
	return func() ([]iface, error) { return out, nil }
}

func newPanel(t *testing.T, addr string) *panel {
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
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.DB.Exec(`INSERT INTO users (id, email, name, password_hash, role_id, created_at) VALUES ('user_1', 'o@example.com', 'O', 'x', 'owner', 1)`); err != nil {
		t.Fatal(err)
	}
	p := &panel{t: t, dir: dir, ip: "127.0.0.1", host: "localhost:7878", taken: map[int]bool{}, user: &core.Principal{UserID: "user_1", RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}}}
	p.open(Options{Store: st, Audit: st, PanelAddr: addr, Confirm: func(*gin.Context) {}, Person: func(*gin.Context) {}})
	return p
}

// open starts the service, as after a restart of the program when called again.
func (p *panel) open(o Options) {
	p.t.Helper()
	s, err := New(o)
	if err != nil {
		p.t.Fatal(err)
	}
	s.host = osLinux // the same instructions wherever the tests run
	s.interfaces = ifs("127.0.0.1/8", "192.168.1.10/24")
	s.udpTaken = func(port int) bool { return p.taken[port] }
	s.live = func(context.Context, string) (map[string]int64, bool) { return p.live, p.live != nil }
	p.s = s
	p.h = httpx.New(httpx.Options{Auth: p, Net: s, Modules: []httpx.Module{s}})
}

func (p *panel) call(method, path string, in any) (int, []byte) {
	p.t.Helper()
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			p.t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, "/api/v1"+path, &body)
	if p.tls {
		r.TLS = &tls.ConnectionState{}
	}
	r.Host, r.RemoteAddr = p.host, netip.AddrPortFrom(netip.MustParseAddr(p.ip), 5000).String()
	r.Header.Set("X-Gocker", "1")
	w := httptest.NewRecorder()
	p.h.ServeHTTP(w, r)
	return w.Code, w.Body.Bytes()
}

// ok expects success and decodes the answer.
func (p *panel) ok(method, path string, in, out any) []byte {
	p.t.Helper()
	code, body := p.call(method, path, in)
	if code != 200 {
		p.t.Fatalf("%s %s: %d %s", method, path, code, body)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			p.t.Fatalf("%s %s: %v: %s", method, path, err, body)
		}
	}
	return body
}

// refused expects an error with this status, code and field.
func (p *panel) refused(status int, code, field, method, path string, in any) {
	p.t.Helper()
	var e struct {
		Error struct {
			Code, Field string
			Message     core.Text
		}
	}
	got, body := p.call(method, path, in)
	_ = json.Unmarshal(body, &e)
	if got != status || e.Error.Code != code || e.Error.Field != field || e.Error.Message.EN == "" || e.Error.Message.TR == "" {
		p.t.Errorf("%s %s %v: %d %s, want %d %s at %q", method, path, in, got, body, status, code, field)
	}
}

func (p *panel) audit() string {
	p.t.Helper()
	rows, err := p.s.o.Store.DB.Query(`SELECT action || ' ' || detail FROM audit_log ORDER BY id`)
	if err != nil {
		p.t.Fatal(err)
	}
	defer rows.Close()
	var all string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			p.t.Fatal(err)
		}
		all += line + "\n"
	}
	return all
}

// onDisk is everything the program wrote to its data folder.
func (p *panel) onDisk() []byte {
	p.t.Helper()
	var all []byte
	files, err := filepath.Glob(filepath.Join(p.dir, "*"))
	if err != nil {
		p.t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			p.t.Fatal(err)
		}
		all = append(all, b...)
	}
	return all
}
