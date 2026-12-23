package terminal

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// box is a driver whose containers say everything back.
type box struct {
	core.Driver
	list []core.Instance
	ids  chan string
}

func (b *box) List(context.Context) ([]core.Instance, error) { return b.list, nil }

func (b *box) Exec(ctx context.Context, id string, s core.ExecSpec) (int, error) {
	b.ids <- id
	typed := make(chan string)
	go func() {
		defer close(typed)
		for buf := make([]byte, 100); ; {
			n, err := s.Stdin.Read(buf)
			if err != nil {
				return
			}
			select {
			case typed <- string(buf[:n]):
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return 0, context.Cause(ctx)
		case size := <-s.Resize:
			_, _ = io.WriteString(s.Stdout, "size "+string(rune('0'+size.Rows)))
		case text := <-typed:
			if text == "exit" {
				return 7, nil
			}
			_, _ = s.Stdout.Write([]byte("said " + text))
		}
	}
}

type world struct {
	t   *testing.T
	s   *Service
	b   *box
	who *core.Principal
	srv *httptest.Server
}

func setup(t *testing.T) *world {
	keys, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	for _, a := range []core.App{{ID: "a", Driver: core.DriverDocker}, {ID: "p", Driver: core.DriverProcess}} {
		a.Slug, a.Name, a.Source = a.ID, a.ID, core.SourceImage
		if err := st.CreateApp(t.Context(), a, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	w := &world{t: t, b: &box{ids: make(chan string, 9), list: []core.Instance{{ID: "off", AppID: "a"}, {ID: "on", AppID: "a", Running: true}}}}
	w.s = New(Options{Store: st, Audit: st, Confirm: func(*gin.Context) {}, Drivers: core.NewDrivers(map[string]core.Driver{core.DriverDocker: w.b, core.DriverProcess: struct{ core.Driver }{}})})
	w.who = &core.Principal{UserID: "u", SessionID: "s", Caps: []core.Cap{core.CapAll}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	w.s.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, w.who) }))
	w.srv = httptest.NewServer(r)
	t.Cleanup(w.srv.Close)
	return w
}

func (w *world) post(method, path, body string) (int, map[string]any) {
	w.t.Helper()
	r, _ := http.NewRequest(method, w.srv.URL+path, strings.NewReader(body))
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func (w *world) ticket(app string) string {
	w.t.Helper()
	code, out := w.post("POST", "/terminal/tickets", `{"appId":"`+app+`"}`)
	if code != 200 {
		w.t.Fatal(code, out)
	}
	return out["ticket"].(string)
}

func (w *world) open(ticket string) *websocket.Conn {
	w.t.Helper()
	c, _, err := websocket.Dial(w.t.Context(), w.srv.URL+"/terminal/ws", nil)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = c.CloseNow() })
	w.send(c, websocket.MessageText, `{"ticket":"`+ticket+`","rows":24,"cols":80}`)
	return c
}

func (w *world) send(c *websocket.Conn, kind websocket.MessageType, text string) {
	w.t.Helper()
	if err := c.Write(w.t.Context(), kind, []byte(text)); err != nil {
		w.t.Fatal(err)
	}
}

// until reads until the output contains some text, or until the end when there is an end message.
func (w *world) until(c *websocket.Conn, want string) (string, *bye) {
	w.t.Helper()
	ctx, done := context.WithTimeout(w.t.Context(), 10*time.Second)
	defer done()
	all := ""
	for {
		kind, raw, err := c.Read(ctx)
		if err != nil {
			w.t.Fatalf("waiting for %q, got %q: %v", want, all, err)
		}
		if kind == websocket.MessageText {
			if b := new(bye); strings.Contains(string(raw), `"code"`) && json.Unmarshal(raw, b) == nil {
				_, _, _ = c.Read(ctx) // answers the goodbye
				return all, b
			}
			continue
		}
		if all += string(raw); want != "" && strings.Contains(all, want) {
			return all, nil
		}
	}
}

func TestContainer(t *testing.T) {
	w := setup(t)
	tk := w.ticket("a")
	c := w.open(tk)
	if id := <-w.b.ids; id != "on" {
		t.Errorf("opened %s", id)
	}
	w.send(c, websocket.MessageBinary, "hello")
	w.until(c, "said hello")
	w.send(c, websocket.MessageText, `{"rows":5,"cols":9}`)
	w.until(c, "size 5")
	if _, b := w.until(w.open(tk), ""); b == nil || b.Code != -1 {
		t.Errorf("a ticket worked twice: %+v", b)
	}
	w.send(c, websocket.MessageBinary, "exit")
	if _, b := w.until(c, ""); b == nil || b.Code != 7 || b.End != "" {
		t.Errorf("%+v", b)
	}
	w.settled()
}

// settled waits until every session was left.
func (w *world) settled() {
	w.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		w.s.mu.Lock()
		n := w.s.total + len(w.s.open)
		w.s.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(end) {
			w.t.Fatalf("%d sessions are still open", n)
		}
	}
}

func TestWhoMayOpenWhat(t *testing.T) {
	w := setup(t)
	ask := func(app string) (int, string) {
		code, out := w.post("POST", "/terminal/tickets", `{"appId":"`+app+`"}`)
		e, _ := out["error"].(map[string]any)
		s, _ := e["code"].(string)
		return code, s
	}
	want := func(app string, code int, reason string) {
		t.Helper()
		if c, r := ask(app); c != code || reason != "" && r != reason {
			t.Errorf("%q: %d %s, want %d %s", app, c, r, code, reason)
		}
	}
	want("", 409, "terminal_off")
	want("p", 409, "no_container")
	want("nope", 404, "")
	w.b.list = nil
	want("a", 409, "not_running")
	w.b.list = []core.Instance{{ID: "on", AppID: "a", Running: true}}
	w.who = &core.Principal{UserID: "u", SessionID: "s", Caps: []core.Cap{core.CapMonitoring, core.CapHostRun}}
	want("", 403, "")
	want("a", 404, "")
	w.who.Grants = []core.Grant{{Kind: core.GrantApp, TargetID: "a", Level: core.LevelUse}}
	want("a", 403, "")
	w.who.Grants[0].Level = core.LevelManage
	want("a", 200, "")
	if code, _ := w.post("PUT", "/terminal", `{"machine":true}`); code != 403 {
		t.Error("somebody without the right switched on the terminal of the machine")
	}

	tk := w.ticket("a")
	w.who = &core.Principal{UserID: "u", SessionID: "other", Caps: []core.Cap{core.CapAll}}
	if _, b := w.until(w.open(tk), ""); b == nil || b.Code != -1 {
		t.Error("another session used the ticket")
	}
	h := http.Header{"Origin": {"https://evil.example.com"}}
	if c, _, err := websocket.Dial(t.Context(), w.srv.URL+"/terminal/ws", &websocket.DialOptions{HTTPHeader: h}); err == nil {
		_ = c.CloseNow()
		t.Error("a page of another site may connect")
	}
}

func TestLimitAndIdle(t *testing.T) {
	w := setup(t)
	var all []*websocket.Conn
	for range perPerson {
		all = append(all, w.open(w.ticket("a")))
		<-w.b.ids
	}
	if code, _ := w.post("POST", "/terminal/tickets", `{"appId":"a"}`); code != 409 {
		t.Error("one more than allowed")
	}
	for _, c := range all {
		_ = c.CloseNow() // as when a tab is closed
	}
	w.settled()
}

func TestMachine(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Setenv("SHELL", "/bin/sh")
	}
	t.Setenv("GOCKER_SECRET", "topsecret")
	w := setup(t)
	if code, _ := w.post("PUT", "/terminal", `{"machine":true}`); code != 200 {
		t.Fatal(code)
	}
	if _, out := w.post("GET", "/terminal", ""); out["machine"] != true || out["user"] == "" {
		t.Errorf("%v", out)
	}
	c := w.open(w.ticket(""))
	enter := "\r"
	if runtime.GOOS == "windows" {
		w.send(c, websocket.MessageBinary, "echo ('a'+(40+2)+'b')"+enter)
		w.until(c, "a42b")
	} else {
		w.send(c, websocket.MessageBinary, "echo a$((40+2))b"+enter)
		w.until(c, "a42b")
		w.send(c, websocket.MessageBinary, "echo secret=$GOCKER_SECRET."+enter)
		w.until(c, "secret=.") // our own variables are not handed on
		w.send(c, websocket.MessageText, `{"rows":33,"cols":111}`)
		time.Sleep(200 * time.Millisecond)
		w.send(c, websocket.MessageBinary, "stty size"+enter)
		w.until(c, "33 111")
	}
	w.send(c, websocket.MessageBinary, "exit 3"+enter)
	if _, b := w.until(c, ""); b == nil || b.Code != 3 || b.End != "" {
		t.Errorf("%+v", b)
	}
	if runtime.GOOS != "windows" { // a program in the background does not keep us
		c = w.open(w.ticket(""))
		w.send(c, websocket.MessageBinary, "(sleep 20 &); exit 4"+enter)
		begin := time.Now()
		if _, b := w.until(c, ""); b == nil || b.Code != 4 || time.Since(begin) > 5*time.Second {
			t.Errorf("%+v after %s", b, time.Since(begin))
		}
	}
	// A closed tab takes its programs along.
	c = w.open(w.ticket(""))
	w.send(c, websocket.MessageBinary, "sleep 1000"+enter)
	time.Sleep(300 * time.Millisecond)
	_ = c.CloseNow()
	w.settled()
}
