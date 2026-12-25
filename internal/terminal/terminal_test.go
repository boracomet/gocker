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
	"testing/synctest"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/metrics"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/socket"
	"github.com/boracomet/gocker/internal/socket/sockettest"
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

// An open terminal ends when its app goes to a place that the person does not see.
func TestAppThatMovesAway(t *testing.T) {
	w := setup(t)
	st := w.s.o.Store
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.CreateProject(t.Context(), core.Project{ID: "prj", Name: "Shop", Environments: []core.Environment{{ID: "env", ProjectID: "prj", Name: "Live"}, {ID: "env2", ProjectID: "prj", Name: "Test"}}}))
	must(st.SetAppEnvironment(t.Context(), "a", "env"))
	w.who = &core.Principal{UserID: "u", SessionID: "s", Grants: []core.Grant{{Kind: core.GrantEnvironment, TargetID: "env", Level: core.LevelManage}}}
	open := make(chan *gin.Context, 1)
	r := gin.New()
	r.GET("/terminal/ws", func(c *gin.Context) { httpx.SetUser(c, w.who); open <- c; w.s.serve(c) })
	tk := w.ticket("a")
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	w.srv = srv
	w.open(tk)
	c := <-open
	<-w.b.ids // the shell runs
	if !httpx.Still(c) {
		t.Error("nothing changed, and it ends")
	}
	must(st.SetAppEnvironment(t.Context(), "a", "env2"))
	if httpx.Still(c) {
		t.Error("it goes on")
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

// chatty is a machine whose shell is quiet for a while, prints a lot and then ends.
type chatty struct {
	text  string
	quiet time.Duration
}

func (chatty) Name(string) string                       { return "far" }
func (chatty) Machine(string) (core.MachineState, bool) { return core.MachineState{}, false }
func (m chatty) Shell(ctx context.Context, _ string, s core.ExecSpec) (int, error) {
	time.Sleep(m.quiet)
	if _, err := io.WriteString(s.Stdout, m.text); err != nil {
		return -1, err
	}
	return 3, ctx.Err()
}

type nobody struct{}

func (nobody) Record(context.Context, *core.Principal, string, string, string, map[string]any) {}

// asleep opens a terminal whose page takes nothing for a while, as when a phone puts it to sleep, and tells what it
// hears after that. A proxy in between cuts what is quiet for patience.
func asleep(t *testing.T, shell chatty, patience, pause time.Duration, meanwhile func(*websocket.Conn)) (heard string, end *bye) {
	who := &core.Principal{UserID: "u", SessionID: "s", Caps: []core.Cap{core.CapAll}, Locale: "en"}
	s := New(Options{Servers: shell, Audit: nobody{}})
	s.tickets["t"] = ticket{user: "u", session: "s", server: "far", until: time.Now().Add(ticketLife)}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/", func(c *gin.Context) { httpx.SetUser(c, who) }, s.serve)
	dial := sockettest.Serve(t, r, patience)
	c, _, err := websocket.Dial(t.Context(), "http://panel/", &websocket.DialOptions{HTTPClient: &http.Client{Transport: &http.Transport{DialContext: dial}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	c.SetReadLimit(-1)
	if err := c.Write(t.Context(), websocket.MessageText, []byte(`{"ticket":"t","rows":24,"cols":80}`)); err != nil {
		t.Fatal(err)
	}
	go meanwhile(c)
	time.Sleep(pause)
	for {
		kind, raw, err := c.Read(t.Context())
		if err != nil {
			return heard, end
		}
		if kind == websocket.MessageBinary {
			heard += string(raw)
		} else if strings.Contains(string(raw), `"code"`) {
			end = new(bye)
			_ = json.Unmarshal(raw, end)
		}
	}
}

func TestPageAsleep(t *testing.T) {
	text := strings.Repeat("0123456789abcdef", 1<<14) // 256 KB
	synctest.Test(t, func(t *testing.T) {
		heard, end := asleep(t, chatty{text: text}, 24*time.Hour, 10*time.Minute, func(c *websocket.Conn) {
			for range 20 { // some programs ask whether we are there
				ctx, done := context.WithTimeout(t.Context(), 20*time.Second)
				_ = c.Ping(ctx)
				done()
			}
		})
		if !strings.HasSuffix(heard, text) || end == nil || end.Code != 3 || end.End != "" {
			t.Errorf("after ten minutes the page heard %d of %d bytes, and then %+v", len(heard), len(text), end)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		heard, end := asleep(t, chatty{text: text}, 24*time.Hour, idle+socket.Pulse+time.Second, func(*websocket.Conn) {})
		if end == nil || !strings.Contains(end.End, "half an hour") {
			t.Errorf("after more than half an hour the page heard %+v", end)
		}
		if strings.HasSuffix(heard, text) {
			t.Error("the shell went on for a page that slept for more than half an hour")
		}
	})
}

func TestQuietShell(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		heard, end := asleep(t, chatty{"done", 10 * time.Minute}, time.Minute, 0, func(*websocket.Conn) {})
		if !strings.HasSuffix(heard, "done") || end == nil || end.Code != 3 {
			t.Errorf("a proxy came between: the page heard %q, and then %+v", heard, end)
		}
	})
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

// figures is a machine that is doing well, with one app in it.
type figures struct{}

func (figures) Machine(context.Context) core.MachineState {
	return core.MachineState{Name: "box\x1b[2Jone", System: "Ubuntu 24.04", Cores: 4, Uptime: 50 * time.Hour, CPU: 12.4, MemUsed: 1 << 30, MemTotal: 4 << 30, DiskUsed: 95 << 30, DiskTotal: 100 << 30}
}

func (figures) AppUsage() []metrics.AppUsage {
	now := core.Now()
	return []metrics.AppUsage{{AppID: "p", CPUPercent: 77, At: now}, {AppID: "a", CPUPercent: 150, MemoryBytes: 128 << 20, MemoryLimit: 512 << 20, At: now}}
}

func TestGreeting(t *testing.T) {
	w := setup(t)
	w.s.o.Metrics = figures{}
	w.s.o.Tally = func(_ context.Context, server string) (int, int, int, error) { return 5, 4, 1, nil }
	w.who.Locale = "tr"
	in := func(text string, wants ...string) {
		t.Helper()
		plain := ansi.Strip(text)
		for _, want := range wants {
			if !strings.Contains(plain, want) {
				t.Errorf("%q is missing in\n%s", want, plain)
			}
		}
	}

	c := w.open(w.ticket("a"))
	<-w.b.ids
	w.send(c, websocket.MessageBinary, "hello")
	all, _ := w.until(c, "said hello")
	in(all, "██████╗", "Uygulama", "%150", "%25 · 128 MB / 512 MB")
	if strings.Contains(all, "77") {
		t.Error("the figures of another app")
	}
	w.send(c, websocket.MessageBinary, "again")
	if more, _ := w.until(c, "said again"); strings.Contains(more, "█") {
		t.Error("greeted twice")
	}
	_ = c.CloseNow()
	w.settled()

	hello := func(cols int, locale string) string { return greeting(cols, locale, w.s.facts(t.Context(), ticket{})) }
	all = hello(120, "tr")
	in(all, "box[2Jone · Ubuntu 24.04 · 4 çekirdek · 2 gündür açık", "%12", "%25 · 1 GB / 4 GB", "%95 · 95 GB / 100 GB", "4 / 5 çalışıyor · sorunlu: 1", "n____n")
	if strings.Contains(all, "\x1b[2J") {
		t.Error("the name of a machine steers the terminal")
	}
	in(hello(42, "tr"), "Makine       box[2Jone · Ubuntu 24.04\r\n              4 çekirdek · 2 gündür açık\r\n")
	in(hello(120, "en"), "4 cores · up for 2 days", "4 of 5 running · with problems: 1")
	for _, cols := range []int{20, 38, 50, 53, 80, 84, 200} {
		for _, code := range []string{"en", "tr", "de", "ja"} {
			for line := range strings.SplitSeq(hello(cols, code), "\r\n") {
				if n := ansi.StringWidth(line); n > cols {
					t.Errorf("%d columns, %s: a line of %d: %s", cols, code, n, ansi.Strip(line))
				}
			}
		}
	}
	for i := range picture {
		if len(picture[i]) != len(picture[0]) || len(colours[i]) != len(picture[0]) || ansi.Strip(painted(i)) != picture[i] {
			t.Errorf("line %d of the picture", i)
		}
	}
}

// What is not known is left out, and a shell that does not open greets nobody.
func TestGreetingWithoutFigures(t *testing.T) {
	w := setup(t)
	if f := w.s.facts(t.Context(), ticket{}); len(f) != 0 {
		t.Errorf("%+v", f)
	}
	if f := machineFacts(core.T("Server", "Sunucu"), core.MachineState{Name: "x", CPU: -1}); len(f) != 1 {
		t.Errorf("%+v", f)
	}
	for n, want := range map[uint64]string{0: "0 B", 900: "900 B", 5 << 20: "5 MB", 3 << 29: "1.5 GB", 8 << 30: "8 GB", 300 << 30: "300 GB"} {
		if got := size(n).In("en"); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
	tk := w.ticket("a")
	w.b.list = nil // it stopped in between
	if all, b := w.until(w.open(tk), ""); all != "" || b == nil || b.End == "" {
		t.Errorf("%q %+v", all, b)
	}
}
