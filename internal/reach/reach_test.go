package reach

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/socket"
	"github.com/boracomet/gocker/internal/socket/sockettest"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type box struct {
	core.Driver
	list []core.Instance
}

func (b *box) List(context.Context) ([]core.Instance, error) { return b.list, nil }

// echo is a database that repeats what it hears, with a greeting before it. It hangs up when it hears "bye".
func echo(t *testing.T, greeting string) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.WriteString(c, greeting)
				for buf := make([]byte, 64<<10); ; {
					n, err := c.Read(buf)
					if err != nil || string(buf[:n]) == "bye" {
						return
					}
					_, _ = c.Write(buf[:n])
				}
			}()
		}
	}()
	return l.Addr().String()
}

type world struct {
	t   *testing.T
	s   *Service
	b   *box
	st  *store.Store
	who atomic.Pointer[core.Principal]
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
	for _, a := range []core.App{{ID: "db", Port: 5432, CurrentID: "new"}, {ID: "worker"}, {ID: "off", Port: 80}} {
		a.Slug, a.Name, a.Source, a.Driver = a.ID, a.ID, core.SourceImage, core.DriverDocker
		if err := st.CreateApp(t.Context(), a, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	w := &world{t: t, st: st, b: &box{list: []core.Instance{
		{ID: "1", AppID: "db", DeploymentID: "old", Running: true, Addr: echo(t, "old")},
		{ID: "2", AppID: "db", DeploymentID: "new", Running: true, Addr: echo(t, "hello")},
		{ID: "3", AppID: "off", Addr: "127.0.0.1:1"}}}}
	w.s = New(Options{Store: st, Audit: st, Drivers: core.NewDrivers(map[string]core.Driver{core.DriverDocker: w.b})})
	w.who.Store(&core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll}})
	gin.SetMode(gin.TestMode)
	r := gin.New()
	w.s.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, w.who.Load()) }))
	w.srv = httptest.NewServer(r)
	t.Cleanup(w.srv.Close)
	return w
}

func (w *world) dial() net.Conn {
	w.t.Helper()
	c, _, err := websocket.Dial(w.t.Context(), w.srv.URL+"/apps/db/connect", nil)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = c.CloseNow() })
	return websocket.NetConn(w.t.Context(), c, websocket.MessageBinary)
}

func hear(t *testing.T, c net.Conn, want string) {
	t.Helper()
	got := make([]byte, len(want))
	_ = c.SetReadDeadline(time.Now().Add(time.Minute))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != want {
		t.Fatalf("heard %.40q (%v), want %.40q", got, err, want)
	}
}

func TestBytesTravel(t *testing.T) {
	w := setup(t)
	w.s.pulse = 5 * time.Millisecond // also while nothing moves
	c := w.dial()
	hear(t, c, "hello") // of the version that is live
	time.Sleep(30 * time.Millisecond)
	big := string(bytes.Repeat([]byte("0123456789abcdef"), 1<<16)) // 1 MB
	go func() { _, _ = io.WriteString(c, big) }()
	hear(t, c, big)
	_, _ = io.WriteString(c, "bye")
	if n, err := c.Read(make([]byte, 9)); n != 0 || err != io.EOF {
		t.Errorf("after the database hung up: %d %v", n, err)
	}
	w.dial().Close()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		w.s.mu.Lock()
		left := w.s.total + len(w.s.open)
		w.s.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("connections are still counted")
		}
	}
	var lines int
	if err := w.st.DB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='app.connect'`).Scan(&lines); err != nil || lines != 1 {
		t.Errorf("%d lines in the activity list (%v), want one for all connections of a program", lines, err)
	}
}

// released is what gocker connect did with a connection up to version 0.3.2. Such a program goes on without an update.
func released(ctx context.Context, conn *websocket.Conn, c net.Conn) {
	defer conn.CloseNow()
	defer c.Close()
	far := websocket.NetConn(ctx, conn, websocket.MessageBinary)
	ended := make(chan struct{}, 2)
	carry := func(dst io.Writer, src io.Reader) {
		_, _ = io.Copy(dst, src)
		ended <- struct{}{}
	}
	go carry(far, c)
	go carry(c, far)
	<-ended
	_ = conn.Close(websocket.StatusNormalClosure, "")
	_ = c.SetDeadline(time.Now())
	<-ended
}

// TestStandstill has one side say a lot while the other one takes nothing for ten minutes, as a database does while it
// builds an index. The program beside it is one that was not updated.
func TestStandstill(t *testing.T) {
	big := strings.Repeat("0123456789abcdef", 1<<16) // 1 MB
	hears := func(t *testing.T, c net.Conn, want string) {
		got := make([]byte, len(want))
		if n, err := io.ReadFull(c, got); err != nil || string(got) != want {
			t.Errorf("heard %d of %d bytes: %v", n, len(want), err)
		}
	}
	says := func(t *testing.T, c net.Conn) {
		if n, err := io.WriteString(c, big); err != nil {
			t.Errorf("said %d of %d bytes: %v", n, len(big), err)
		}
		hears(t, c, "done")
	}
	stops := func(t *testing.T, c net.Conn) {
		hears(t, c, big[:100<<10])
		time.Sleep(10 * time.Minute)
		hears(t, c, big[100<<10:])
		_, _ = io.WriteString(c, "done")
		time.Sleep(time.Second)
	}
	for name, who := range map[string]struct{ app, program func(*testing.T, net.Conn) }{
		"of the app": {stops, says}, "of the program": {says, stops},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				to, app := net.Pipe()
				gin.SetMode(gin.TestMode)
				r := gin.New()
				r.GET("/", func(c *gin.Context) {
					conn, err := socket.Accept(c.Writer, c.Request)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.CloseNow()
					defer to.Close()
					New(Options{}).join(c, conn, to)
				})
				dial := sockettest.Serve(t, r, time.Hour)
				conn, _, err := websocket.Dial(t.Context(), "http://panel/", &websocket.DialOptions{HTTPClient: &http.Client{Transport: &http.Transport{DialContext: dial}}})
				if err != nil {
					t.Fatal(err)
				}
				c, program := net.Pipe()
				go released(t.Context(), conn, c)
				heard := make(chan struct{})
				go func() {
					defer close(heard)
					defer app.Close()
					who.app(t, app)
				}()
				who.program(t, program)
				_ = program.Close()
				<-heard
			})
		})
	}
}

func TestWhoMayConnect(t *testing.T) {
	w := setup(t)
	ask := func(app string) (int, string) {
		res, err := http.Get(w.srv.URL + "/apps/" + app + "/connect")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw)
	}
	for app, want := range map[string]string{"db": `"port":5432`, "worker": "no_port", "off": "not_running", "nothing": "not_found"} {
		if _, body := ask(app); !strings.Contains(body, want) {
			t.Errorf("%s: %s", app, body)
		}
	}
	level := func(l core.Level) []core.Grant { return []core.Grant{{Kind: "app", TargetID: "db", Level: l}} }
	for name, c := range map[string]struct {
		who  core.Principal
		want int
	}{
		"nobody":                {core.Principal{UserID: "u"}, 404},
		"looks":                 {core.Principal{UserID: "u", Grants: level(core.LevelView)}, 403},
		"publishes":             {core.Principal{UserID: "u", Grants: level(core.LevelUse)}, 403},
		"manages":               {core.Principal{UserID: "u", Grants: level(core.LevelManage)}, 200},
		"a key that only looks": {core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll}, ReadOnly: true}, 403},
	} {
		w.who.Store(&c.who)
		if code, body := ask("db"); code != c.want {
			t.Errorf("%s: %d %s", name, code, body)
		}
		conn, res, err := websocket.Dial(t.Context(), w.srv.URL+"/apps/db/connect", nil)
		if err == nil {
			conn.CloseNow()
		}
		if (err == nil) != (c.want == 200) || res == nil || (err != nil && res.StatusCode != c.want) {
			t.Errorf("%s: connected %v", name, err == nil)
		}
	}
	w.who.Store(&core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll}})
	if _, res, err := websocket.Dial(t.Context(), w.srv.URL+"/apps/db/connect", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://evil.example"}}}); err == nil || res.StatusCode != 403 {
		t.Error("a page of another site got through")
	}
	for full := false; !full; time.Sleep(time.Millisecond) { // the connection from above may still be ending
		w.s.mu.Lock()
		if full = w.s.open["u"] == 0; full {
			w.s.open["u"] = perPerson
		}
		w.s.mu.Unlock()
	}
	if _, res, err := websocket.Dial(t.Context(), w.srv.URL+"/apps/db/connect", nil); err == nil || res.StatusCode != 409 {
		t.Error("no limit")
	}
}

// A connection must not outlive the way to its app: here the app moves to a place that this person does not see.
func TestAppThatMovesAway(t *testing.T) {
	w := setup(t)
	w.s.pulse = 5 * time.Millisecond
	for _, err := range []error{
		w.st.CreateProject(t.Context(), core.Project{ID: "prj", Name: "Shop", Environments: []core.Environment{{ID: "env", ProjectID: "prj", Name: "Live"}, {ID: "env2", ProjectID: "prj", Name: "Test"}}}),
		w.st.SetAppEnvironment(t.Context(), "db", "env"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	w.who.Store(&core.Principal{UserID: "u", Grants: []core.Grant{{Kind: core.GrantEnvironment, TargetID: "env", Level: core.LevelManage}}})
	c := w.dial()
	hear(t, c, "hello")
	_, _ = io.WriteString(c, "still here")
	hear(t, c, "still here")
	if err := w.st.SetAppEnvironment(t.Context(), "db", "env2"); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Time{})
	over := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, c)
		close(over)
	}()
	select {
	case <-over:
	case <-time.After(20 * time.Second):
		t.Error("it goes on")
	}
}

// A connection wakes the app and keeps it awake for as long as it is open.
func TestConnectionKeepsAnAppAwake(t *testing.T) {
	w := setup(t)
	var held atomic.Int32
	w.s.o.Awake = func(_ context.Context, id string) (func(), error) {
		if id != "db" {
			t.Errorf("woke %s", id)
		}
		held.Add(1)
		return func() { held.Add(-1) }, nil
	}
	c := w.dial()
	hear(t, c, "hello")
	if held.Load() != 1 {
		t.Error("it could fall asleep now")
	}
	_ = c.Close()
	for end := time.Now().Add(time.Minute); held.Load() != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it stays awake for ever")
		}
	}
}
