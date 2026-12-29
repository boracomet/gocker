package auth

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

const goodPassword = "mor-Zürafa 81 kaşık"

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// post collects mails and events.
type post struct {
	mu     sync.Mutex
	off    bool
	mails  []core.Mail
	events []core.Event
}

func (p *post) Configured() bool { return !p.off }
func (p *post) Send(_ context.Context, m core.Mail) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mails = append(p.mails, m)
	return nil
}
func (p *post) Notify(_ context.Context, e core.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, e)
}
func (p *post) count(kind string) (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

type env struct {
	*testing.T
	s     *Service
	h     http.Handler
	clock *fakeClock
	post  *post
	dir   string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, dir+"/gocker.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{T: t, clock: &fakeClock{t: time.Now()}, post: &post{}, dir: dir}
	e.s, err = New(Options{Store: st, Mail: e.post, Notify: e.post, DataDir: dir, PanelURL: func() string { return "http://panel.test/" }, PasskeyOrigins: func() []string { return []string{"https://" + webHost, "http://localhost:7878"} }})
	if err != nil {
		t.Fatal(err)
	}
	e.s.now = e.clock.now
	e.h = httpx.New(httpx.Options{Auth: e.s, Modules: []httpx.Module{e.s}})
	t.Cleanup(func() {
		e.s.finishJobs()
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	return e
}

// goodHash is made once: hashing is slow on purpose.
var goodHash = sync.OnceValue(func() string {
	h, err := newHasher().hash(context.Background(), goodPassword)
	if err != nil {
		panic(err)
	}
	return h
})

// addUser stores somebody whose password is goodPassword.
func (e *env) addUser(id, roleID string) person {
	e.Helper()
	p := person{id: id, email: id + "@example.com", name: "Person " + id, locale: "en", passwordHash: goodHash(), roleID: roleID, createdAt: 1, changedAt: 1}
	if err := insertPerson(context.Background(), e.s.store.DB, p); err != nil {
		e.Fatal(err)
	}
	p, err := personByID(context.Background(), e.s.store.DB, id)
	if err != nil {
		e.Fatal(err)
	}
	return p
}

func (e *env) exec(q string, args ...any) {
	e.Helper()
	if _, err := e.s.store.DB.Exec(q, args...); err != nil {
		e.Fatal(err)
	}
}

func (e *env) scan(q string, args ...any) (n int64) {
	e.Helper()
	if err := e.s.store.DB.QueryRow(q, args...).Scan(&n); err != nil {
		e.Fatal(err)
	}
	return n
}

type client struct {
	e      *env
	cookie string // the session
	known  string // the note that this browser signed in before
	trip   string // on the way to a sign-in provider
	bearer string
	ip     string
	agent  string
	host   string // the name the panel is opened by
	tls    bool
}

type reply struct {
	code   int
	body   map[string]any
	raw    string
	header http.Header
}

func (r reply) errorCode() string {
	e, _ := r.body["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func (r reply) items() []any { v, _ := r.body["items"].([]any); return v }

func (r reply) str(key string) string { v, _ := r.body[key].(string); return v }

func (c *client) do(method, path string, body any) reply {
	return c.held(method, path, body, func() {})
}

// held sends a request whose body arrives late: meanwhile runs when its sender is already signed in
// and the body is still missing.
func (c *client) held(method, path string, body any, meanwhile func()) reply {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			panic(err)
		}
	}
	r := httptest.NewRequest(method, "/api/v1"+path, &lateBody{Reader: &buf, before: meanwhile})
	r.RemoteAddr = "192.0.2.1:5000"
	if c.ip != "" {
		r.RemoteAddr = c.ip + ":5000"
	}
	if c.host != "" {
		r.Host = c.host
	}
	r.Header.Set("X-Gocker", "1")
	r.Header.Set("User-Agent", c.agent)
	if c.tls {
		r.TLS = &tls.ConnectionState{}
	}
	if c.cookie != "" {
		r.AddCookie(&http.Cookie{Name: cookieName(r, sessionCookie), Value: c.cookie})
	}
	if c.known != "" {
		r.AddCookie(&http.Cookie{Name: cookieName(r, knownCookie), Value: c.known})
	}
	if c.trip != "" {
		r.AddCookie(&http.Cookie{Name: cookieName(r, tripCookie), Value: c.trip})
	}
	if c.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	w := httptest.NewRecorder()
	c.e.h.ServeHTTP(w, r)
	out := reply{code: w.Code, raw: w.Body.String(), header: w.Header()}
	_ = json.Unmarshal(w.Body.Bytes(), &out.body)
	for _, k := range w.Result().Cookies() {
		switch k.Name {
		case cookieName(r, sessionCookie):
			c.cookie = k.Value
		case cookieName(r, knownCookie):
			c.known = k.Value
		case cookieName(r, tripCookie):
			c.trip = k.Value
		}
	}
	return out
}

type lateBody struct {
	io.Reader
	before func()
	once   sync.Once
}

func (b *lateBody) Read(p []byte) (int, error) {
	b.once.Do(b.before)
	return b.Reader.Read(p)
}

// want fails the test when the answer is not the expected one. code is the error code, "" for success.
func (c *client) want(status int, code, method, path string, body any) reply {
	c.e.Helper()
	r := c.do(method, path, body)
	if r.code != status || r.errorCode() != code {
		c.e.Fatalf("%s %s: got %d %q, want %d %q\n%s", method, path, r.code, r.errorCode(), status, code, r.raw)
	}
	return r
}

type obj = map[string]any

func (e *env) visitor() *client { return &client{e: e} }

// login signs in with goodPassword.
func (e *env) login(p person) *client {
	e.Helper()
	c := e.visitor()
	c.want(200, "", "POST", "/auth/login", obj{"email": p.email, "password": goodPassword})
	if c.cookie == "" {
		e.Fatal("no session cookie")
	}
	return c
}
