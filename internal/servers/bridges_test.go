package servers

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// masons put up bridges that are only notes; tests walk over them on their own.
type masons struct {
	mu      sync.Mutex
	sockets bool
	off     bool
	fail    string // the name of the one that cannot be built
	up      map[string]runtime.Bridge
}

func (m *masons) Status(context.Context) core.DriverStatus {
	return core.DriverStatus{Available: !m.off}
}
func (m *masons) SocketsReach(context.Context) (bool, error) { return m.sockets, nil }
func (m *masons) Lead(_ context.Context, b runtime.Bridge) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b.Name == m.fail {
		return errors.New("no image")
	}
	m.up[b.Name] = b
	return nil
}
func (m *masons) Bridges(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for name := range m.up {
		out = append(out, name)
	}
	slices.Sort(out)
	return out, nil
}
func (m *masons) EndBridge(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.up, name)
	return nil
}
func (m *masons) get(name string) runtime.Bridge {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.up[name]
}
func (m *masons) names() string {
	all, _ := m.Bridges(context.Background())
	return strings.Join(all, " ")
}

// walk asks the app behind a bridge, as an app next to the bridge would.
func walk(b runtime.Bridge) (string, error) {
	c := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(context.Context, string, string) (net.Conn, error) {
		if b.Folder != "" {
			return net.Dial("unix", filepath.Join(b.Folder, b.Door))
		}
		return net.Dial("tcp", "127.0.0.1:"+b.Door)
	}}}
	res, err := c.Get("http://x/")
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	return string(raw), err
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("waited in vain for " + what)
		}
	}
}

// shortDir is one whose path leaves room for a socket.
func shortDir(t *testing.T) string {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("the servers run Linux")
	}
	dir, err := os.MkdirTemp("/tmp", "gk")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func answers(t *testing.T, text string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }))
	t.Cleanup(s.Close)
	return s.Listener.Addr().String()
}

func TestBridges(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	d.home = shortDir(t)
	v := w.join(d)
	id := v.row.ID
	crews := map[string]*masons{
		"": {up: map[string]runtime.Bridge{"left-behind": {}}},
		id: {up: map[string]runtime.Bridge{}},
	}
	w.s.build = func(server string) builder { return crews[server] }
	var mu sync.Mutex
	where := map[string]string{"app_db": answers(t, "db"), "app_api": answers(t, "api")}
	w.s.Where = func(app string) string { mu.Lock(); defer mu.Unlock(); return where[app] }
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan struct{})
	go func() { w.s.Run(ctx); close(over) }()
	defer func() { stop(); <-over }()
	eventually(t, "the start", func() bool { w.s.mu.Lock(); defer w.s.mu.Unlock(); return v.running != nil })

	db := core.Bridge{Server: id, AppID: "app_db", Slug: "main-database", Port: 5432}
	api := core.Bridge{AppID: "app_api", Slug: "api", Port: 80}
	w.s.Bridge([]core.Bridge{db, api, {Server: "srv_gone", AppID: "app_db", Slug: "x", Port: 1}})
	far, near := crews[id], crews[""]
	eventually(t, "both bridges", func() bool { return far.names() == "main-database" && near.names() == "api" })
	b := far.get("main-database")
	if b.Port != 5432 || b.Door != "app_db" || !strings.HasSuffix(b.Folder, "/.gocker/"+id) {
		t.Errorf("%+v", b)
	}
	if got, err := walk(b); err != nil || got != "db" {
		t.Errorf("%q, %v", got, err)
	}
	if info, err := os.Stat(b.Folder); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("others can look into the folder of the sockets: %v, %v", info.Mode(), err)
	}
	if got, err := walk(near.get("api")); err != nil || got != "api" {
		t.Errorf("%q, %v", got, err)
	}

	// The app moves: nobody has to know.
	mu.Lock()
	where["app_db"] = answers(t, "new db")
	mu.Unlock()
	if got, err := walk(b); err != nil || got != "new db" {
		t.Errorf("%q, %v", got, err)
	}
	mu.Lock()
	where["app_db"] = ""
	mu.Unlock()
	if got, err := walk(b); err == nil {
		t.Errorf("a stopped app answers %q", got)
	}
	mu.Lock()
	where["app_db"] = where["app_api"]
	mu.Unlock()

	// After the connection broke the door opens again by itself.
	d.drop()
	broke := time.Now()
	eventually(t, "the door after a broken connection", func() bool { got, err := walk(b); return err == nil && got == "api" })
	if d := time.Since(broke); d >= bridgeAgain {
		t.Errorf("apps on two machines did not reach each other for %v", d)
	}

	// What an app needs that is about to start is there at once, and stays although it does not run yet.
	must(t, w.s.Cross(ctx, id, []core.Bridge{{Server: id, AppID: "app_api", Slug: "api", Port: 80}}))
	if got, err := walk(far.get("api")); err != nil || got != "api" {
		t.Errorf("%q, %v", got, err)
	}
	w.s.Bridge(nil)
	eventually(t, "the bridges that nobody needs to go", func() bool { return far.names() == "api" && near.names() == "" })
	// Its door closes right after it.
	eventually(t, "the door of a bridge that is gone to close", func() bool { _, err := os.Stat(filepath.Join(b.Folder, "app_db")); return err != nil })
	k := w.s.bank(id)
	k.mu.Lock()
	k.hold["app_api"] = time.Now().Add(-time.Second)
	k.mu.Unlock()
	w.s.Bridge(nil)
	eventually(t, "the last bridge to go", func() bool { return far.names() == "" })

	// One that cannot be built does not hold up the others.
	far.mu.Lock()
	far.fail = "api"
	far.mu.Unlock()
	if err := w.s.Cross(ctx, id, []core.Bridge{{Server: id, AppID: "app_api", Slug: "api", Port: 80}, db}); err == nil {
		t.Error("a bridge that is not there counts as built")
	}
	if far.names() != "main-database" {
		t.Error(far.names())
	}
	if err := w.s.Cross(ctx, "srv_gone", []core.Bridge{db}); err == nil {
		t.Error("a server that is not there")
	}
}

// On a Linux computer the containers use a socket of the panel as well.
func TestBridgeHereBySocket(t *testing.T) {
	w := newWorld(t)
	w.s.o.DataDir = shortDir(t)
	crew := &masons{sockets: true, up: map[string]runtime.Bridge{}}
	w.s.build = func(string) builder { return crew }
	at := answers(t, "api")
	w.s.Where = func(string) string { return at }
	need := []core.Bridge{{AppID: "app_api", Slug: "api", Port: 80}}
	must(t, w.s.Cross(t.Context(), "", need))
	b := crew.get("api")
	if got, err := walk(b); err != nil || got != "api" || b.Folder != filepath.Join(w.s.o.DataDir, "bridges") {
		t.Errorf("%q, %v, %+v", got, err, b)
	}
	must(t, w.s.Cross(t.Context(), "", need))
	if got, err := walk(crew.get("api")); err != nil || got != "api" {
		t.Errorf("the second time: %q, %v", got, err)
	}
	w.s.bank("").shut()
}

func TestBridgeForbidden(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	d.home = shortDir(t)
	id := w.join(d).row.ID
	w.s.build = func(string) builder { return &masons{up: map[string]runtime.Bridge{}} }
	d.forbid = true
	var e *core.Error
	err := w.s.Cross(t.Context(), id, []core.Bridge{{Server: id, AppID: "app_db", Slug: "db", Port: 5432}})
	if !errors.As(err, &e) || e.Code != "server_no_forwarding" {
		t.Error(err)
	}
}

// Gocker ends while apps still ask for bridges: nothing starts behind the back of Run any more.
func TestBridgesAtTheEnd(t *testing.T) {
	w := newWorld(t)
	w.s.build = func(string) builder { return &masons{up: map[string]runtime.Bridge{}} }
	at := answers(t, "api")
	w.s.Where = func(string) string { return at }
	for range 50 {
		ctx, stop := context.WithCancel(t.Context())
		over, asked := make(chan struct{}), make(chan struct{})
		go func() { w.s.Run(ctx); close(over) }()
		go func() {
			defer close(asked)
			for i := 0; ctx.Err() == nil || i%2 == 1; i++ {
				w.s.Bridge([]core.Bridge{{AppID: "app_api", Slug: "api", Port: 80 + i%2}})
			}
		}()
		time.Sleep(time.Millisecond)
		stop()
		<-over
		b := w.s.bank("")
		w.s.mu.Lock()
		tended := b.tended
		w.s.mu.Unlock()
		b.mu.Lock()
		doors := len(b.doors)
		b.mu.Unlock()
		if tended || doors > 0 {
			t.Fatalf("somebody still looks after the bridges: %v, %d doors", tended, doors)
		}
		<-asked
	}
}
