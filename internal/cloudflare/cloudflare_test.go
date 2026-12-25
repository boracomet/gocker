package cloudflare

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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

const goodToken = "test-token-of-the-owner"

// fakeAPI is as much of Cloudflare as we use.
type fakeAPI struct {
	t       *testing.T
	mu      sync.Mutex
	n       int
	zones   []string
	records []record
	tunnels map[string]string // id → secret
	refuse  int               // answer changes with this status
	calls   []string
	fail    func(call string) bool // whether this one goes wrong
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": status < 300, "result": v, "errors": func() []any {
			if status < 300 {
				return []any{}
			}
			return []any{map[string]any{"code": 1000 + status, "message": "the real reason"}}
		}(), "result_info": map[string]int{"total_pages": 1}})
	}
	if r.Header.Get("Authorization") != "Bearer "+goodToken {
		answer(403, nil)
		return
	}
	var in record
	var tunnel struct {
		Name   string
		Src    string `json:"config_src"`
		Secret string `json:"tunnel_secret"`
	}
	if r.Method != "GET" {
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		if f.refuse != 0 {
			answer(f.refuse, nil)
			return
		}
		if f.fail != nil && f.fail(r.Method) {
			answer(502, nil)
			return
		}
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if r.Method != "GET" && parts[0] == "zones" {
		_ = json.NewDecoder(r.Body).Decode(&in)
	} else if r.Method == "POST" {
		_ = json.NewDecoder(r.Body).Decode(&tunnel)
	}
	switch {
	case len(parts) == 1:
		var out []zone
		for i, name := range f.zones {
			z := zone{ID: fmt.Sprintf("z%d", i), Name: name, Servers: []string{"ns1.example"}}
			z.Account.ID, z.Account.Name = "acc", "Home"
			out = append(out, z)
		}
		answer(200, out)
	case parts[0] == "zones" && r.Method == "GET":
		var out []record
		for _, x := range f.records {
			if x.Name == r.URL.Query().Get("name") {
				out = append(out, x)
			}
		}
		answer(200, out)
	case parts[0] == "zones" && r.Method == "POST":
		f.n++
		in.ID = fmt.Sprintf("r%d", f.n)
		f.records = append(f.records, in)
		answer(200, in)
	case parts[0] == "zones" && r.Method == "PUT":
		in.ID = parts[3]
		for i := range f.records {
			if f.records[i].ID == in.ID {
				f.records[i] = in
			}
		}
		answer(200, in)
	case parts[0] == "zones" && r.Method == "DELETE":
		f.records = slices.DeleteFunc(f.records, func(x record) bool { return x.ID == parts[3] })
		answer(200, nil)
	case len(parts) == 3 && r.Method == "POST":
		if key, err := base64.StdEncoding.DecodeString(tunnel.Secret); err != nil || len(key) < 32 || tunnel.Src != "local" {
			f.t.Errorf("tunnel %+v", tunnel)
		}
		f.n++
		id := fmt.Sprintf("t%d", f.n)
		f.tunnels[id] = tunnel.Secret
		answer(200, map[string]string{"id": id})
	case f.tunnels[parts[3]] == "":
		answer(404, nil)
	default:
		answer(200, map[string]any{"id": parts[3], "deleted_at": nil})
	}
}

func (f *fakeAPI) with(fn func()) { f.mu.Lock(); defer f.mu.Unlock(); fn() }

// list shows the records of a name, without IDs.
func (f *fakeAPI) list(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.records {
		if r.Name == name {
			out = append(out, fmt.Sprintf("%s %s %v", r.Type, r.Content, r.Proxied))
		}
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

type bench struct {
	*Service
	t   *testing.T
	api *fakeAPI
	st  *store.Store
	who *core.Principal
	do  func(method, url, body string) (int, string)
}

func newBench(t *testing.T, change func(*Options)) *bench {
	box, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	b := &bench{t: t, st: st, api: &fakeAPI{t: t, zones: []string{"example.com", "dev.example.com"}, tunnels: map[string]string{}}, who: &core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll, core.CapSettings}}}
	srv := httptest.NewServer(b.api)
	t.Cleanup(srv.Close)
	o := Options{Store: st, Audit: st, Confirm: func(*gin.Context) {}, API: srv.URL}
	if change != nil {
		change(&o)
	}
	b.Service = New(o)
	b.tm = timing{spread: 5 * time.Second, look: time.Millisecond, pause: time.Millisecond}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	b.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, b.who) }))
	b.do = func(method, url, body string) (int, string) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	return b
}

func (b *bench) connect() {
	b.t.Helper()
	if code, out := b.do("PUT", "/cloudflare", `{"token":" `+goodToken+` "}`); code != 200 || !strings.Contains(out, `"dev.example.com"`) || strings.Contains(out, goodToken) {
		b.t.Fatalf("%d %s", code, out)
	}
}

func code(err error) string {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return fmt.Sprint(err)
}

func TestConnect(t *testing.T) {
	b := newBench(t, nil)
	for _, token := range []string{"", "wrong", "a b", strings.Repeat("x", 600)} {
		if code, out := b.do("PUT", "/cloudflare", `{"token":"`+token+`"}`); code != 400 || !strings.Contains(out, "bad_token") {
			t.Errorf("%q: %d %s", token, code, out)
		}
	}
	if b.Covers("a.example.com") || code(b.Lead(t.Context(), "a.example.com", []string{"203.0.113.5"}, false)) != "not_at_cloudflare" {
		t.Error("it works without an account")
	}
	b.connect()
	var raw string
	if err := b.st.DB.QueryRow(`SELECT COALESCE(group_concat(value), '') FROM settings`).Scan(&raw); err == nil && strings.Contains(raw, goodToken) {
		t.Error("the token lies in the open")
	}
	for host, want := range map[string]bool{"example.com": true, "a.b.example.com": true, "x.dev.example.com": true, "notexample.com": false, "com": false} {
		if b.Covers(host) != want {
			t.Error(host)
		}
	}
	if z, _ := b.zoneOf("x.dev.example.com"); z.Name != "dev.example.com" {
		t.Error("the shorter domain won:", z.Name)
	}
	again := New(b.o) // as after a restart
	if !again.Covers("example.com") || again.client().token != goodToken || again.sign() != b.sign() {
		t.Error("forgotten after a restart")
	}
	if code, _ := b.do("DELETE", "/cloudflare", ""); code != 200 || b.Covers("example.com") || b.client() != nil {
		t.Error("still connected", code)
	}
	b.api.with(func() { b.api.zones = nil })
	if code, out := b.do("PUT", "/cloudflare", `{"token":"`+goodToken+`"}`); code != 400 || !strings.Contains(out, "no_zones") {
		t.Error(code, out)
	}
	b.who = &core.Principal{UserID: "x"}
	if code, _ := b.do("GET", "/cloudflare", ""); code != 403 {
		t.Error("anybody may look", code)
	}
}

func TestRecords(t *testing.T) {
	b := newBench(t, nil)
	b.connect()
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const host = "blog.example.com"
	b.api.with(func() {
		b.api.records = []record{{ID: "mx", Type: "MX", Name: host, Content: "mail"}, {ID: "old", Type: "A", Name: host, Content: "198.51.100.1", Proxied: true}}
	})
	if err := b.Lead(ctx, host, []string{"203.0.113.5"}, false); code(err) != "record_exists" || !strings.Contains(err.Error(), "198.51.100.1") {
		t.Fatal(err)
	}
	if got := b.api.list(host); got != "A 198.51.100.1 true, MX mail false" {
		t.Fatal("changed without asking: ", got)
	}
	must(b.Lead(ctx, host, []string{"203.0.113.5", "2001:db8::5", "nonsense"}, true))
	want := "A 203.0.113.5 false, AAAA 2001:db8::5 false, MX mail false"
	if got := b.api.list(host); got != want {
		t.Fatal(got)
	}
	b.api.with(func() { b.api.calls = nil })
	must(b.Lead(ctx, host, []string{"203.0.113.5", "2001:db8::5"}, false))
	if len(b.api.calls) != 0 {
		t.Error("the second time changed something:", b.api.calls)
	}
	must(b.Lead(ctx, host, []string{"203.0.113.9"}, false)) // our own record may be changed without asking
	if got := b.api.list(host); got != "A 203.0.113.9 false, MX mail false" {
		t.Error(got)
	}
	if err := b.Lead(ctx, host, nil, true); code(err) != "no_public_address" {
		t.Error(err)
	}
	b.api.with(func() {
		b.api.records = append(b.api.records, record{ID: "other", Type: "A", Name: host, Content: "198.51.100.2", Comment: "Gocker somebody"})
	})
	must(b.Forget(ctx, host))
	if got := b.api.list(host); got != "A 198.51.100.2 false, MX mail false" {
		t.Error("after forgetting: ", got)
	}
	must(b.Forget(ctx, "unknown.example.org"))

	b.api.with(func() { b.api.refuse = 403 })
	if err := b.Lead(ctx, "new.example.com", []string{"203.0.113.5"}, false); code(err) != "token_rights" {
		t.Error(err)
	}
	b.api.with(func() { b.api.refuse = 400 })
	if err := b.Lead(ctx, "new.example.com", []string{"203.0.113.5"}, false); code(err) != "cloudflare_refused" || !strings.Contains(err.Error(), "the real reason") {
		t.Error(err)
	}
	b.api.with(func() { b.api.refuse = 502 })
	if err := b.Lead(ctx, "new.example.com", []string{"203.0.113.5"}, false); code(err) != "cloudflare_away" {
		t.Error(err)
	}
}

// A name must lead somewhere at every moment, also when Cloudflare goes away in the middle.
func TestChangingARecordLeavesNoGap(t *testing.T) {
	b := newBench(t, nil)
	b.connect()
	const host = "blog.example.com"
	lead := func(ips ...string) error { return b.Lead(t.Context(), host, ips, true) }
	if err := lead("203.0.113.5"); err != nil {
		t.Fatal(err)
	}
	b.api.with(func() { b.api.calls = nil })
	if err := lead("203.0.113.9"); err != nil || b.api.list(host) != "A 203.0.113.9 false" {
		t.Fatal(err, b.api.list(host))
	}
	if len(b.api.calls) != 1 || !strings.HasPrefix(b.api.calls[0], "PUT ") {
		t.Errorf("not in one step: %v", b.api.calls)
	}

	b.api.with(func() { b.api.fail = func(call string) bool { return call == "POST" } })
	if err := lead("2001:db8::5"); err == nil || b.api.list(host) != "A 203.0.113.9 false" {
		t.Errorf("another kind: %v, %s", err, b.api.list(host))
	}

	n := 0
	b.api.with(func() {
		b.api.records = []record{{ID: "c", Type: "CNAME", Name: host, Content: "old.example.net"}}
		b.api.fail = func(call string) bool { n++; return n == 2 } // DELETE, POST, and POST to put it back
	})
	if err := lead("203.0.113.5"); err == nil || b.api.list(host) != "CNAME old.example.net false" {
		t.Errorf("a CNAME: %v, %s", err, b.api.list(host))
	}
	if err := lead("203.0.113.5"); err != nil || b.api.list(host) != "A 203.0.113.5 false" {
		t.Errorf("%v, %s", err, b.api.list(host))
	}
}

func TestProve(t *testing.T) {
	b := newBench(t, nil)
	b.connect()
	asked := 0
	b.visible = func(_ context.Context, servers []string, name, text string) bool {
		asked++
		return asked == 3 && servers[0] == "ns1.example" && name == "_acme-challenge.panel.example.com" && text == "proof"
	}
	undo, err := b.Prove(t.Context(), "panel.example.com", "proof")
	if err != nil || asked != 3 {
		t.Fatal(err, asked)
	}
	if got := b.api.list("_acme-challenge.panel.example.com"); got != `TXT "proof" false` {
		t.Error(got)
	}
	undo()
	if got := b.api.list("_acme-challenge.panel.example.com"); got != "" {
		t.Error("left behind: ", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	b.visible = func(context.Context, []string, string, string) bool { cancel(); return false }
	if _, err := b.Prove(ctx, "panel.example.com", "proof"); !errors.Is(err, context.Canceled) || b.api.list("_acme-challenge.panel.example.com") != "" {
		t.Error("given up:", err)
	}
}

// TestTunnel follows a permanent tunnel from the first name that needs it to the last.
func TestTunnel(t *testing.T) {
	type run struct {
		name, token string
		up          func(bool)
		end         chan error
	}
	runs := make(chan run, 10)
	changed := make(chan struct{}, 100)
	b := newBench(t, func(o *Options) {
		o.Changed = func() { changed <- struct{}{} }
		o.Keep = func(ctx context.Context, name, token string, up func(bool)) error {
			r := run{name, token, up, make(chan error)}
			runs <- r
			select {
			case <-ctx.Done():
				return ctx.Err()
			case err := <-r.end:
				return err
			}
		}
	})
	b.connect()
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { defer close(ended); b.Run(ctx) }()
	next := func() run {
		t.Helper()
		select {
		case r := <-runs:
			return r
		case <-time.After(10 * time.Second):
			t.Fatal("no tunnel")
			return run{}
		}
	}
	const host = "shop.example.com"
	add := func(host string) {
		t.Helper()
		if err := b.st.AddDomain(ctx, core.Domain{ID: core.NewID("dom"), AppID: "app_1", Host: host, Via: core.ViaTunnel, Status: "pending"}); err != nil {
			t.Fatal(err)
		}
		if err := b.Through(ctx, host, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.st.DB.Exec(`INSERT INTO users (id, email, name, password_hash, role_id, created_at) SELECT 'u', 'a@example.com', 'A', '', id, 0 FROM roles LIMIT 1`); err != nil {
		t.Log(err) // not every schema needs it
	}
	if err := b.st.CreateApp(ctx, core.App{ID: "app_1", Slug: "shop", Name: "Shop", Source: core.SourceImage, Driver: core.DriverDocker, Port: 80, Web: true, Desired: core.StateRunning, CreatedAt: 1}, nil, nil); err != nil {
		t.Fatal(err)
	}
	add(host)
	r := next()
	raw, _ := base64.StdEncoding.DecodeString(r.token)
	var token map[string]string
	if err := json.Unmarshal(raw, &token); err != nil || token["a"] != "acc" || token["t"] != r.name || token["s"] != b.api.tunnels[r.name] {
		t.Fatalf("token %s", raw)
	}
	if got := b.api.list(host); got != "CNAME "+r.name+".cfargotunnel.com true" {
		t.Error(got)
	}
	if open, problem := b.Tunnel(host); open || !problem.IsZero() {
		t.Error("open too early", problem)
	}
	r.up(true)
	<-changed
	if open, _ := b.Tunnel(host); !open {
		t.Error("not open")
	}
	add("second.example.com") // the same tunnel takes all names of an account
	if len(b.api.tunnels) != 1 || len(runs) != 0 {
		t.Error("tunnels:", b.api.tunnels)
	}
	r.end <- core.Conflict("x", core.T("broken", "bozuk"))
	r = next()
	if open, problem := b.Tunnel(host); open || problem.EN != "broken" {
		t.Error(open, problem)
	}
	r.up(true)

	// Somebody deleted the tunnel at Cloudflare: checking a name makes a new one.
	first := r.name
	b.api.with(func() { clear(b.api.tunnels) })
	if err := b.Through(ctx, host, false); err != nil {
		t.Fatal(err)
	}
	if r = next(); r.name == first || b.api.list(host) != "CNAME "+r.name+".cfargotunnel.com true" {
		t.Error("still the old tunnel", r.name, b.api.list(host))
	}
	r.up(true)
	if code, out := b.do("GET", "/cloudflare", ""); code != 200 || !strings.Contains(out, `"tunnel":"open"`) {
		t.Error(code, out)
	}

	if _, err := b.st.DB.Exec(`DELETE FROM domains`); err != nil {
		t.Fatal(err)
	}
	b.Wake()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		b.mu.Lock()
		n := len(b.open)
		b.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the tunnel stays open without a name")
		}
	}
	cancel()
	<-ended
}

func TestPanelName(t *testing.T) {
	name, address, asked := "", "", 0
	b := newBench(t, func(o *Options) {
		o.PanelName, o.PanelAddress, o.OnPanel = func() string { return name }, func() string { return address }, func() { asked++ }
	})
	b.connect()
	if code, out := b.do("PUT", "/cloudflare/panel", `{"on":true}`); code != 409 || !strings.Contains(out, "no_private_panel") {
		t.Error(code, out)
	}
	name, address = "panel.example.com", "10.77.0.1"
	if code, out := b.do("PUT", "/cloudflare/panel", `{"on":true}`); code != 200 || b.PrivateName() != name || b.api.list(name) != "A 10.77.0.1 false" || asked != 1 {
		t.Error(code, out, b.api.list(name))
	}
	name = "other.example.com" // the owner chose another one; the old name means nothing any more
	if b.PrivateName() != "" {
		t.Error(b.PrivateName())
	}
	if code, _ := b.do("PUT", "/cloudflare/panel", `{"on":false}`); code != 200 || b.api.list("panel.example.com") != "" {
		t.Error("the record stays", code)
	}
	b.who = &core.Principal{UserID: "x", Caps: []core.Cap{core.CapSettings}}
	if code, _ := b.do("PUT", "/cloudflare/panel", `{"on":true}`); code != 403 {
		t.Error("not only owners may do it", code)
	}
}

type told chan core.Event

func (n told) Notify(_ context.Context, e core.Event) { n <- e }

func TestPeopleHearThatTheTunnelIsDown(t *testing.T) {
	n, up := make(told, 10), make(chan bool)
	b := newBench(t, func(o *Options) {
		o.Notify = n
		o.Keep = func(ctx context.Context, _, _ string, connected func(bool)) error {
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case v := <-up:
					connected(v)
				}
			}
		}
	})
	s := b.Service
	s.tm.patience = time.Millisecond
	begin := func() (end func()) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.keep(ctx, &running{id: "t1", status: statusStarting}, "x") }()
		return func() { cancel(); <-done }
	}
	end := begin()
	next := func() core.Event {
		select {
		case e := <-n:
			return e
		case <-time.After(10 * time.Second):
			t.Fatal("nobody is told")
		}
		return core.Event{}
	}
	// It never came up, and Gocker starts again in between.
	if e := next(); e.Kind != core.EventSiteDown || e.Severity != core.SeverityCritical {
		t.Error(e)
	}
	for i := 0; !b.st.Told(t.Context(), "tunnel t1"); time.Sleep(time.Millisecond) {
		if i++; i > 5000 {
			t.Fatal("not remembered")
		}
	}
	end()
	end = begin()
	up <- true
	if e := next(); e.Kind != core.EventSiteUp {
		t.Error(e)
	}
	end()
	s.tm.patience = time.Hour
	end = begin()
	up <- true
	up <- false
	up <- true
	end()
	if len(n) != 0 {
		t.Error("a short break is no news", <-n)
	}
}
