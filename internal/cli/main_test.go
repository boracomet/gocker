package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "gkr_abcdefghijkmnpqrstuvwxyz23456789abcdefghijkmnpqrstuv"

// fakePanel answers like the documented API. Routes are "METHOD /path" without /api/v1.
type fakePanel struct {
	*httptest.Server
	t      *testing.T
	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	asked  []string // every request, with its query
	bodies map[string]string
}

func newFake(t *testing.T) *fakePanel {
	return newFakePanel(t, false)
}

func newFakePanel(t *testing.T, secure bool) *fakePanel {
	f := &fakePanel{t: t, routes: map[string]http.HandlerFunc{}, bodies: map[string]string{}}
	if secure {
		f.Server = httptest.NewUnstartedServer(f)
		f.Server.Config.ErrorLog = quietLog()
		f.Server.StartTLS()
	} else {
		f.Server = httptest.NewServer(f)
	}
	t.Cleanup(f.Close)
	f.json("GET /me", `{"user":{"id":"usr_1","email":"bora@example.com","name":"Bora","roleId":"owner","roleName":"owner","caps":["*"]},"version":"1.2.3"}`)
	f.json("GET /apps", `{"items":[
		{"id":"app_blog","slug":"blog","name":"Blog","tags":["web","client A"],"compose":{"file":"","service":"","trusted":false,"project":"","folder":""},"source":"git","state":"running","url":"https://blog.example.com","currentDeploymentId":"dep_12","current":{"id":"dep_12","number":12,"status":"live","trigger":"manual","commitSha":"a1b2c3d4e5f6","artifact":"img:12"},"health":{"en":"Running.","tr":"Çalışıyor."}},
		{"id":"app_shop","slug":"shop","name":"Işık Dükkânı","source":"template","state":"crashed","url":"","health":{"en":"It crashed.","tr":"Çöktü."}}]}`)
	return f
}

func (f *fakePanel) handle(route string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[route] = h
}

func (f *fakePanel) json(route, body string) { f.answer(route, 200, body) }

func (f *fakePanel) answer(route string, status int, body string) {
	f.handle(route, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}

func (f *fakePanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	h := f.routes[r.Method+" "+path]
	f.asked = append(f.asked, r.Method+" "+strings.TrimPrefix(r.URL.RequestURI(), "/api/v1"))
	f.bodies[r.Method+" "+path] = string(body)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch {
	case r.Header.Get("Authorization") != "Bearer "+testToken:
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"error":{"code":"unauthorized","message":{"en":"Please sign in.","tr":"Lütfen giriş yapın."},"field":""}}`)
	case h == nil:
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":{"en":"We could not find that.","tr":"Bunu bulamadık."},"field":""}}`)
	default:
		h(w, r)
	}
}

func (f *fakePanel) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.asked...)
}

func (f *fakePanel) body(route string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[route]
}

// streams answers one connection after the other; the last one is used for all that follow.
func (f *fakePanel) streams(route string, connections ...func(send func(event, data string), r *http.Request)) {
	n := 0
	f.handle(route, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		c := connections[min(n, len(connections)-1)]
		n++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		c(func(event, data string) {
			_, _ = io.WriteString(w, "event: "+event+"\ndata: "+data+"\n\n")
			w.(http.Flusher).Flush()
		}, r)
	})
}

// breakOff ends a connection in the middle, as a network does.
func breakOff() { panic(http.ErrAbortHandler) }

func line(text string) string {
	b, _ := json.Marshal(map[string]string{"line": text})
	return string(b)
}

type result struct {
	out, err string
	code     int
	handled  bool
}

// home gives a test its own configuration folder and an English terminal.
func home(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(v, dir)
	}
	for _, v := range []string{"GOCKER_URL", "GOCKER_TOKEN", "SUDO_UID"} {
		t.Setenv(v, "")
	}
	t.Setenv("GOCKER_LANG", "en_US.UTF-8")
}

// signIn makes the next commands use the fake panel.
func signIn(t *testing.T, f *fakePanel) {
	home(t)
	t.Setenv("GOCKER_URL", f.URL)
	t.Setenv("GOCKER_TOKEN", testToken)
}

func gocker(t *testing.T, args ...string) result { return runWith(t, nil, args...) }

// runWith runs one command quickly and checks what must hold for every command: the key is never printed.
func runWith(t *testing.T, change func(*session), args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	return runCtx(t, ctx, change, args...)
}

func runCtx(t *testing.T, ctx context.Context, change func(*session), args ...string) result {
	t.Helper()
	var out, errs safeBuffer
	s := newSession(Env{Args: args, Stdout: &out, Stderr: &errs, Version: "test"})
	s.pause = func(int) time.Duration { return time.Millisecond }
	s.settle = 40 * time.Millisecond
	s.desktop = func() bool { return false }
	s.browse = func(string) error { t.Error("a browser was opened"); return nil }
	s.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			t.Errorf("connected to %s", addr)
			return nil, errors.New("no network in tests")
		}
		return new(net.Dialer).DialContext(ctx, network, addr)
	}
	s.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		t.Errorf("a real name was looked up: %s", host)
		return nil, errors.New("no network in tests")
	}
	if change != nil {
		change(s)
	}
	handled, err := s.run(ctx)
	r := result{out: out.String(), err: errs.String(), handled: handled}
	var exit *ExitError
	switch {
	case errors.As(err, &exit):
		r.code = exit.Code
	case err != nil:
		t.Errorf("gocker %v: the error has no exit code: %T", args, err)
	}
	if strings.Contains(r.out+r.err, testToken) {
		t.Errorf("gocker %v printed the key", args)
	}
	return r
}

// safeBuffer can be read while a command writes to it.
type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func (r result) want(t *testing.T, code int, parts ...string) {
	t.Helper()
	if r.code != code || !r.handled {
		t.Errorf("exit code %d, want %d (handled %v)\nout: %s\nerr: %s", r.code, code, r.handled, r.out, r.err)
	}
	for _, p := range parts {
		if !strings.Contains(r.out+r.err, p) {
			t.Errorf("%q is missing in\nout: %s\nerr: %s", p, r.out, r.err)
		}
	}
}

func TestWhatWasNotCheckedIsNotRunning(t *testing.T) {
	if s := (appView{State: "running", Unchecked: true}).shown(); s != "unchecked" {
		t.Error(s)
	}
	if s := (appView{State: "stopped", Unchecked: true}).shown(); s != "stopped" {
		t.Error(s)
	}
}
