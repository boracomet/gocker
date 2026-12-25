package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/files"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/runtime"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type told struct {
	mu   sync.Mutex
	list []core.Event
}

func (n *told) Notify(_ context.Context, e core.Event) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list = append(n.list, e)
}

type world struct {
	*testing.T
	s     *Service
	st    *store.Store
	notes *told
	h     http.Handler
	dir   string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	box, err := secret.Open(dir, "test")
	must(t, err)
	st, err := store.Open(storetest.Source(t, filepath.Join(dir, "x.db")), box)
	must(t, err)
	t.Cleanup(func() { _ = st.Close() })
	w := &world{T: t, st: st, notes: &told{}, dir: dir}
	w.open()
	return w
}

// open starts the service, a second time like after a restart of the panel.
func (w *world) open() {
	w.Helper()
	if w.s != nil {
		for _, v := range w.s.list() {
			v.link.close()
		}
	}
	var err error
	w.s, err = New(Options{Store: w.st, Audit: w.st, Notify: w.notes, Drivers: core.NewDrivers(nil), Local: runtime.NewDocker(runtime.DockerOptions{Dir: w.dir}), DataDir: w.dir, Confirm: func(*gin.Context) {}})
	must(w.T, err)
	e := gin.New()
	api := e.Group("", func(c *gin.Context) { httpx.SetUser(c, &core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll}}) })
	w.s.Routes(e.Group("/open"), api)
	w.h = e
	w.Cleanup(func() {
		for _, v := range w.s.list() {
			v.link.close()
		}
	})
}

func (w *world) ask(method, path string, body any) (int, map[string]any) {
	w.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (w *world) ok(method, path string, body any) map[string]any {
	w.Helper()
	code, out := w.ask(method, path, body)
	if code != 200 {
		w.Fatalf("%s %s: %d %v", method, path, code, out)
	}
	return out
}

func (w *world) refused(want, method, path string, body any) {
	w.Helper()
	if code, out := w.ask(method, path, body); code < 400 || !strings.Contains(string(mustJSON(out)), `"`+want+`"`) {
		w.Errorf("%s %s: %d %v, want %s", method, path, code, out, want)
	}
}

func mustJSON(v any) []byte { raw, _ := json.Marshal(v); return raw }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// join adds d to the panel the way the page does.
func (w *world) join(d *sshd) *server { w.Helper(); return w.joinAs("Far", d) }

func (w *world) joinAs(name string, d *sshd) *server {
	w.Helper()
	seen := w.ok("POST", "/servers/look", map[string]any{"host": d.host, "port": d.port})
	if seen["fingerprint"] != ssh.FingerprintSHA256(d.key) {
		w.Fatal(seen)
	}
	r := w.ok("POST", "/servers", map[string]any{"name": name, "host": d.host, "port": d.port, "user": "root", "hostKey": seen["hostKey"], "password": d.password})
	return w.s.get(r["item"].(map[string]any)["id"].(string))
}

func TestAddServer(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	must(t, os.MkdirAll(filepath.Dir(d.keys()), 0o700))
	must(t, os.WriteFile(d.keys(), []byte("# mine, without an end of line"), 0o600))
	key := string(ssh.MarshalAuthorizedKey(d.key))
	in := map[string]any{"name": "Far", "host": d.host, "port": d.port, "user": "root", "hostKey": key}
	w.refused("server_refused", "POST", "/servers", in) // the key is not there yet
	in["password"] = "wrong"
	w.refused("wrong_password", "POST", "/servers", in)
	in["host"] = "-oProxyCommand=x"
	w.refused("bad_host", "POST", "/servers", in)
	in["host"], in["user"] = d.host, "root; reboot"
	w.refused("bad_user", "POST", "/servers", in)
	w.refused("server_away", "POST", "/servers/look", map[string]any{"host": "127.0.0.1", "port": 1})

	v := w.join(d)
	raw, err := os.ReadFile(d.keys())
	must(t, err)
	line, err := w.s.publicKey()
	must(t, err)
	if want := "# mine, without an end of line\n" + line + "\n"; string(raw) != want {
		t.Errorf("%q", raw)
	}
	must(t, v.link.run(t.Context(), keyScript(line), io.Discard))
	if again, _ := os.ReadFile(d.keys()); !bytes.Equal(again, raw) {
		t.Errorf("the key is there twice: %q", again)
	}
	var stored int
	must(t, w.st.DB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE detail LIKE '%horse%'`).Scan(&stored))
	if stored != 0 {
		t.Error("the password was written down")
	}
	in["password"], in["user"] = "", "root"
	w.refused("name_taken", "POST", "/servers", in)

	d.password = "" // from now on only the key counts
	list := w.ok("GET", "/servers", nil)
	if len(list["items"].([]any)) != 1 || !strings.Contains(list["command"].(string), line) {
		t.Error(list)
	}
	w.s.check(t.Context(), v)
	disk := goruntime.GOOS != "windows" // the shell that plays the server there names its disk in a way no Linux does
	if got := v.view(0); got.State == "away" || got.OS == "" || got.Cores == 0 || disk && got.DiskTotal == 0 || got.MemTotal == 0 {
		t.Errorf("%+v", got)
	}

	// After a restart it is still known, with the same key.
	w.open()
	v = w.s.list()[0]
	w.s.check(t.Context(), v)
	if got := v.view(0); got.State == "away" || got.Name != "Far" {
		t.Errorf("%+v", got)
	}
	if w.s.o.Drivers.Get(core.Place(core.DriverDocker, v.row.ID)) == nil {
		t.Error("no apps can run there")
	}

	// Leaving takes the key away and nothing else.
	_, err = w.st.DB.Exec(`INSERT INTO apps (id, slug, name, source, driver, server_id, created_by, created_at, updated_at) VALUES ('app_1', 'a', 'A', 'image', 'docker', ?, 'u', 1, 1)`, v.row.ID)
	must(t, err)
	w.refused("server_in_use", "DELETE", "/servers/"+v.row.ID, nil)
	_, err = w.st.DB.Exec(`DELETE FROM apps`)
	must(t, err)
	w.ok("DELETE", "/servers/"+v.row.ID, nil)
	if raw, _ = os.ReadFile(d.keys()); string(raw) != "# mine, without an end of line\n" {
		t.Errorf("%q", raw)
	}
	if _, err := v.link.connect(t.Context()); !errors.Is(err, errGone) || len(w.s.list()) != 0 {
		t.Error(err, w.s.list())
	}
}

func TestOtherKeyIsRefused(t *testing.T) {
	w, d, other := newWorld(t), newSSHD(t), newSSHD(t)
	v := w.join(d)
	must(t, os.MkdirAll(filepath.Dir(other.keys()), 0o700))
	raw, _ := os.ReadFile(d.keys())
	must(t, os.WriteFile(other.keys(), raw, 0o600))
	at := v.link.target()
	at.Port = other.port
	v.link.reset(at)
	var e *core.Error
	if _, err := v.link.connect(t.Context()); !errors.As(err, &e) || e.Code != "server_changed" {
		t.Fatal(err)
	}
}

func TestServerThatGoesAway(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v := w.join(d)
	ctx := t.Context()
	w.s.check(ctx, v)
	good := v.link.target()
	bad := good
	bad.Port = 1
	d.drop()
	v.link.reset(bad)
	w.s.check(ctx, v)
	if len(w.notes.list) != 0 {
		t.Error("one missed look is no reason to wake people")
	}
	w.s.check(ctx, v)
	w.s.check(ctx, v)
	v.link.reset(good)
	w.s.check(ctx, v)
	if n := w.notes.list; len(n) != 2 || n[0].Kind != core.EventServerDown || n[1].Kind != core.EventServerUp {
		t.Errorf("%+v", n)
	}
	// A connection that breaks is made again by the next one who needs it.
	d.drop()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := v.link.probe(ctx); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal(err)
		}
	}
}

func TestReachThrough(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v := w.join(d)
	ctx := t.Context()

	// The port of an app.
	app := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(rw, "hello "+r.URL.Path) }))
	defer app.Close()
	near := v.link.forward(app.Listener.Addr().String())
	if near == "" || near != v.link.forward(app.Listener.Addr().String()) || near == app.Listener.Addr().String() {
		t.Fatal(near)
	}
	res, err := http.Get("http://" + near + "/x")
	must(t, err)
	raw, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(raw) != "hello /x" {
		t.Errorf("%q", raw)
	}

	// Docker's socket.
	dir, err := os.MkdirTemp("", "gk") // the path of a socket must be short
	must(t, err)
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", socket)
	must(t, err)
	engine := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/version") {
			_, _ = io.WriteString(rw, `{"Version":"29.1.0","ApiVersion":"1.52","MinAPIVersion":"1.44","Os":"linux","Arch":"amd64"}`)
			return
		}
		_, _ = io.WriteString(rw, `{}`)
	})}
	go func() { _ = engine.Serve(l) }()
	defer engine.Close()
	v.link.learned(socket)
	if st := v.drv.Status(ctx); !st.Available || st.Version != "29.1.0" {
		t.Errorf("%+v", st)
	}
	conn, err := v.link.dialEngine(ctx)
	must(t, err)
	must(t, conn.SetDeadline(time.Now().Add(20*time.Millisecond)))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("a deadline is ignored")
	}
	v.link.learned(filepath.Join(dir, "gone.sock"))
	var e *core.Error
	if _, err := v.link.dialEngine(ctx); !errors.As(err, &e) || e.Code != "server_engine_down" {
		t.Error(err)
	}
	d.forbid = true
	v.link.learned(socket)
	if _, err := v.link.dialEngine(ctx); !errors.As(err, &e) || e.Code != "server_no_forwarding" {
		t.Error(err)
	}
}

func TestShellOnServer(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v := w.join(d)
	in, typed := io.Pipe()
	out, shown := io.Pipe()
	sizes := make(chan core.TermSize, 1)
	type end struct {
		code int
		err  error
	}
	over := make(chan end, 1)
	go func() {
		code, err := w.s.Shell(t.Context(), v.row.ID, core.ExecSpec{Stdin: in, Stdout: shown, TTY: true, Size: core.TermSize{Rows: 30, Cols: 90}, Resize: sizes})
		over <- end{code, err}
	}()
	_, _ = io.WriteString(typed, "hello\r")
	buf := make([]byte, 7)
	if _, err := io.ReadFull(out, buf); err != nil || string(buf) != "HELLO\r\n" {
		t.Fatalf("%q %v", buf, err)
	}
	sizes <- core.TermSize{Rows: 40, Cols: 120}
	for stop := time.Now().Add(3 * time.Second); time.Now().Before(stop); time.Sleep(5 * time.Millisecond) {
		d.mu.Lock()
		n := len(d.sizes)
		d.mu.Unlock()
		if n == 2 {
			break
		}
	}
	d.mu.Lock()
	if len(d.sizes) != 2 || d.sizes[0] != "xterm-256color 30x90" || d.sizes[1] != "40x120" {
		t.Errorf("%q", d.sizes)
	}
	d.mu.Unlock()
	_, _ = io.WriteString(typed, "exit\r")
	if e := <-over; e.code != 3 || e.err != nil {
		t.Errorf("%+v", e)
	}
	if _, err := w.s.Shell(t.Context(), "srv_none", core.ExecSpec{}); !errors.Is(err, errGone) {
		t.Error(err)
	}
}

// Whatever shell an account has, it starts as after a login, and it understands how it is asked to.
func TestQuietShell(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the servers are not Windows")
	}
	home := t.TempDir()
	for _, name := range []string{".profile", ".bash_profile", ".zprofile"} {
		must(t, os.WriteFile(filepath.Join(home, name), []byte("echo as after a login\n"), 0o600))
	}
	for _, name := range []string{"sh", "bash", "zsh", "dash", "ksh", "fish", "tcsh"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		cmd := exec.Command(path, "-c", quietShell) // as an SSH server does it
		cmd.Env = []string{"HOME=" + home, "SHELL=" + path, "PATH=" + os.Getenv("PATH")}
		cmd.Stdin = strings.NewReader("echo it works\nexit 3\n")
		out, err := cmd.CombinedOutput()
		if !strings.Contains(string(out), "it works") || cmd.ProcessState.ExitCode() != 3 {
			t.Errorf("%s: %q %v", name, out, err)
		}
		if n := strings.Count(string(out), "as after a login"); n != 1 && name != "fish" && name != "tcsh" { // they have files of their own
			t.Errorf("%s: its profile was read %d times: %q", name, n, out)
		}
	}
}

func TestDisk(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v := w.join(d)
	disk, err := w.s.Disk(t.Context(), v.row.ID)
	var e *core.Error
	if errors.As(err, &e) && e.Code == "server_no_files" {
		t.Skip("no sftp-server here")
	}
	must(t, err)
	home, err := disk.Home(t.Context())
	must(t, err)
	if want, _ := filepath.EvalSymlinks(d.home); home != want {
		t.Errorf("%q, want %q", home, want)
	}
	if again, _ := w.s.Disk(t.Context(), v.row.ID); again != disk {
		t.Error("a second conversation")
	}
	d.drop() // the network went away
	for stop := time.Now().Add(3 * time.Second); time.Now().Before(stop); time.Sleep(5 * time.Millisecond) {
		if again, err := w.s.Disk(t.Context(), v.row.ID); err == nil && again != disk {
			if _, err := again.Home(t.Context()); err == nil {
				disk = nil
				break
			}
		}
	}
	if disk != nil {
		t.Error("it did not come back")
	}
	d.noFiles = true
	d.drop()
	time.Sleep(50 * time.Millisecond)
	if _, err := w.s.Disk(t.Context(), v.row.ID); !errors.As(err, &e) || e.Code != "server_no_files" {
		t.Error(err)
	}
	if _, err := w.s.Disk(t.Context(), "srv_none"); !errors.Is(err, errGone) {
		t.Error(err)
	}
}

// A file manager on top of real servers: from one to the other, within one, and away to the trash.
func TestTransferBetweenServers(t *testing.T) {
	w, a, b := newWorld(t), newSSHD(t), newSSHD(t)
	va, vb := w.joinAs("A", a), w.joinAs("B", b)
	da, err := w.s.Disk(t.Context(), va.row.ID)
	var e *core.Error
	if errors.As(err, &e) && e.Code == "server_no_files" {
		t.Skip("no sftp-server here")
	}
	must(t, err)
	homeA, err := da.Home(t.Context())
	must(t, err)
	db, err := w.s.Disk(t.Context(), vb.row.ID)
	must(t, err)
	homeB, err := db.Home(t.Context())
	must(t, err)
	big := strings.Repeat("0123456789abcdef", 1<<17)
	must(t, os.MkdirAll(filepath.Join(homeA, "site", "deep"), 0o755))
	must(t, os.WriteFile(filepath.Join(homeA, "site", "deep", "big"), []byte(big), 0o640))
	must(t, os.Symlink("deep/big", filepath.Join(homeA, "site", "link")))

	m := files.NewMachines(files.MachineOptions{Store: w.s.st, Servers: w.s, Audit: w.s.st, Confirm: func(*gin.Context) {}, Session: func(*gin.Context) {}})
	r := gin.New()
	m.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, &core.Principal{UserID: "u", Caps: []core.Cap{core.CapAll}}) }))
	ask := func(in gin.H) {
		t.Helper()
		raw, _ := json.Marshal(in)
		res := httptest.NewRecorder()
		r.ServeHTTP(res, httptest.NewRequest("POST", "/files/transfers", bytes.NewReader(raw)))
		if res.Code != 200 || !strings.Contains(res.Body.String(), `"id"`) {
			t.Fatalf("%d %s", res.Code, res.Body)
		}
		for stop := time.Now().Add(20 * time.Second); m.Busy() && time.Now().Before(stop); {
			time.Sleep(5 * time.Millisecond)
		}
		res = httptest.NewRecorder()
		r.ServeHTTP(res, httptest.NewRequest("GET", "/files/transfers", nil))
		if strings.Contains(res.Body.String(), `"failed"`) || strings.Contains(res.Body.String(), `"running"`) {
			t.Fatal(res.Body)
		}
	}
	same := func(p string) {
		t.Helper()
		if raw, err := os.ReadFile(p); err != nil || string(raw) != big {
			t.Errorf("%s: %d bytes, %v", p, len(raw), err)
		}
	}
	ask(gin.H{"from": va.row.ID, "paths": []string{homeA + "/site"}, "to": vb.row.ID, "dir": homeB})
	same(filepath.Join(homeB, "site", "deep", "big"))
	same(filepath.Join(homeB, "site", "link"))
	if i, err := os.Stat(filepath.Join(homeB, "site", "deep", "big")); err != nil || i.Mode() != 0o640 {
		t.Errorf("%v %v", i, err)
	}
	ask(gin.H{"from": vb.row.ID, "paths": []string{homeB + "/site"}, "to": vb.row.ID, "dir": homeB, "conflict": "both"})
	same(filepath.Join(homeB, "site (2)", "deep", "big"))
	ask(gin.H{"from": vb.row.ID, "paths": []string{homeB + "/site (2)"}, "to": va.row.ID, "dir": homeA, "move": true})
	same(filepath.Join(homeA, "site (2)", "deep", "big"))
	if old, _ := filepath.Glob(filepath.Join(homeB, ".gocker-trash", "*", "site (2)", "deep", "big")); len(old) != 1 {
		t.Errorf("the original is not in the trash: %q", old)
	}
	if _, err := os.Stat(filepath.Join(homeB, "site (2)")); err == nil {
		t.Error("the original is still there")
	}
}

func TestMachine(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v := w.join(d)
	v.mu.Lock()
	v.online, v.cpu, v.facts = true, 12, facts{os: "Ubuntu 24.04", cores: 4, uptime: 60, memTotal: 100, memUsed: 40, diskTotal: 10, diskUsed: 5}
	v.mu.Unlock()
	m, ok := w.s.Machine(v.row.ID)
	if !ok || m.Name != v.name() || m.System != "Ubuntu 24.04" || m.Uptime != time.Minute || m.CPU != 12 || m.MemTotal != 0 || m.DiskUsed != 5 {
		t.Errorf("%v %+v", ok, m) // how much memory is in use is not known, so nothing is said about it
	}
	v.mu.Lock()
	v.online = false
	v.mu.Unlock()
	if _, ok := w.s.Machine(v.row.ID); ok {
		t.Error("old figures of a server that is away")
	}
	if _, ok := w.s.Machine("srv_none"); ok {
		t.Error("figures of a server that does not exist")
	}
	if all := w.s.Machines(); len(all) != 1 || all[0].ID != v.row.ID || all[0].Name != v.name() || all[0].Cores != 4 || all[0].CPU != -1 || all[0].Load != -1 || all[0].DiskTotal != 0 {
		t.Errorf("a silent server has no figures: %+v", all)
	}
}

// A program that reads its input must not swallow the rest of a script.
func TestScriptKeepsItsEnd(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v := w.join(d)
	var out bytes.Buffer
	must(t, v.link.run(t.Context(), "cat\necho still here", &out))
	if out.String() != "still here\n" {
		t.Errorf("%q", out.String())
	}
	if err := v.link.run(t.Context(), "echo why >&2; exit 4", io.Discard); err == nil || !strings.Contains(err.Error(), "why") {
		t.Error(err)
	}
}

func TestFacts(t *testing.T) {
	f := parseFacts("kernel=Linux\narch=x86_64\nos=Ubuntu 24.04\nuser=ubuntu\ncores=4\nmem_total=1000\nmem_free=400\ncpu=cpu  100 0 50 800 40 0 10 0 5 0\nload=0.25\nuptime=99\ndisk=1000 250\ndocker=1\nlocked=/var/run/docker.sock\naddr=10.0.0.4\naddr=100.101.1.1\naddr=203.0.113.4\naddr=fd00::1\n")
	if odd := parseFacts("disk=100 130\n"); odd.diskUsed != odd.diskTotal { // some systems count the reserve as less than nothing
		t.Error("more than full:", odd.diskUsed, odd.diskTotal)
	}
	if f.memUsed != 600 || f.cpuAll != 1000 || f.cpuBusy != 160 || f.diskUsed != 250<<10 || len(f.addrs) != 1 || f.addrs[0] != "203.0.113.4" || f.root {
		t.Errorf("%+v", f)
	}
	if e := f.noEngine("x"); e.Code != "server_docker_locked" {
		t.Error(e)
	}
	if e := parseFacts("docker=1").noEngine("x"); e.Code != "server_docker_off" {
		t.Error(e)
	}
	if e := parseFacts("").noEngine("x"); e.Code != "server_no_docker" {
		t.Error(e)
	}
}

func TestSplitHost(t *testing.T) {
	for in, want := range map[string]string{"203.0.113.4": "203.0.113.4 22", "a.example.com:2222": "a.example.com 2222", "root@a.example.com": "a.example.com 22", "ssh://root@a.example.com:23": "a.example.com 23", "2001:db8::1": "2001:db8::1 22", "[2001:db8::1]": "2001:db8::1 22"} {
		host, port := splitHost(in, 22)
		if got := host + " " + itoa(port); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func itoa(n int) string { return strings.TrimSpace(string(mustJSON(n))) }

func TestFrontConfig(t *testing.T) {
	if c := frontConfig(nil, "x@example.com", nil); c == nil || len(c) != 0 {
		t.Errorf("%q", c)
	}
	raw := frontConfig([]core.Route{
		{AppID: "a", AppName: "Shop", Inside: "0123456789ab:80", Hosts: []core.RouteHost{{Host: "shop.example.com", HTTPS: true}, {Host: "old.example.com"}}},
		{AppID: "b", AppName: "<b>{x}", Hosts: []core.RouteHost{{Host: "off.example.com", HTTPS: true}}},
		{Hosts: []core.RouteHost{{Host: "www.example.com", HTTPS: true}}, Redirect: &core.Redirect{Target: "https://shop.example.com/", KeepPath: true, Permanent: true}},
		{AppID: "c", AppName: "No name", Inside: "ffffffffffff:80"},
		{AppID: "d", AppName: "Hidden", Inside: "dddddddddddd:80", NoIndex: true, Hosts: []core.RouteHost{{Host: "hidden.example.com"}}},
	}, "me@example.com", nil)
	s := string(raw)
	for _, want := range []string{`"dial":"0123456789ab:80"`, `"host":["shop.example.com"]`, `"host":["old.example.com"]`, `"listen":[":443"]`, `"listen":[":80"]`,
		`"Location":["https://shop.example.com{http.request.uri}"]`, `"status_code":308`, `"status_code":503`, `"email":"me@example.com"`} {
		if !strings.Contains(s, want) {
			t.Errorf("%s is missing in %s", want, s)
		}
	}
	if strings.Count(s, "X-Robots-Tag") != 1 || !strings.Contains(s, `"response":{"deferred":true,"set":{"X-Robots-Tag":["noindex, nofollow"]}}},{"handler":"reverse_proxy","upstreams":[{"dial":"dddddddddddd:80"}]}`) {
		t.Errorf("only the hidden app must be hidden: %s", s)
	}
	if strings.Contains(s, "load_balancing") {
		t.Errorf("one copy needs no choice: %s", s)
	}
	two := string(frontConfig([]core.Route{{AppID: "a", Inside: "aaaaaaaaaaaa:80", InsideAlso: []string{"bbbbbbbbbbbb:80"}, Hosts: []core.RouteHost{{Host: "shop.example.com"}}}}, "", nil))
	if !strings.Contains(two, `"upstreams":[{"dial":"aaaaaaaaaaaa:80"},{"dial":"bbbbbbbbbbbb:80"}]`) || !strings.Contains(two, `"retries":1`) || !strings.Contains(two, `"fail_duration":"10s"`) {
		t.Errorf("two copies: %s", two)
	}
	if strings.Contains(s, "<b>") || strings.Contains(s, "ffffffffffff") || !strings.Contains(s, `\\{x}`) {
		t.Error(s)
	}
}

// A server that receives its visitors itself gets the certificates people brought along for its names, and asks the
// authority that was chosen for all others.
func TestFrontTrust(t *testing.T) {
	routes := []core.Route{{AppID: "a", Inside: "0123456789ab:80", Hosts: []core.RouteHost{{Host: "shop.example.com", HTTPS: true}, {Host: "www.example.com", HTTPS: true}, {Host: "free.example.org", HTTPS: true}, {Host: "plain.example.com"}}}}
	at := core.Authority{}
	s := &Service{o: Options{Authority: func() core.Authority { return at }, Pair: func(host string) *core.KeptCert {
		if host == "plain.example.com" {
			t.Error("a name without https needs no certificate")
		}
		if strings.HasSuffix(host, ".example.com") {
			return &core.KeptCert{Chain: "the chain", Key: "the key"}
		}
		return nil
	}}}
	config := func(email string) string { return string(frontConfig(routes, email, nil, s.brought(routes))) }
	if c := config(""); strings.Count(c, `{"certificate":"the chain","key":"the key"}`) != 1 || !strings.Contains(c, `"tls_connection_policies":[{}]`) || strings.Contains(c, "automation") {
		t.Error(c)
	}
	at = core.Authority{URL: "https://ca.example.net/dir", KeyID: "kid", Key: "bWFj"}
	if c := config("me@example.com"); !strings.Contains(c, `{"ca":"https://ca.example.net/dir","email":"me@example.com","external_account":{"key_id":"kid","mac_key":"bWFj"},"module":"acme"},{"email":"me@example.com","module":"acme"}`) {
		t.Error(c) // Let's Encrypt comes second, or a key that is accepted only once would leave the sites without any
	}
	at.Root = "only this panel knows it"
	if c := config(""); strings.Contains(c, "ca.example.net") {
		t.Errorf("the server cannot reach that authority safely: %s", c)
	}
	none := &Service{}
	if a, b := string(frontConfig(routes, "", nil, none.brought(routes))), string(frontConfig(routes, "", nil)); a != b || strings.Contains(a, `"tls`) {
		t.Errorf("nothing changes for everybody else: %s", a)
	}
}

// Of a panel that was moved and the one that stayed behind, only the newer looks after the servers.
func TestOnePanelPerServer(t *testing.T) {
	w, d := newWorld(t), newSSHD(t)
	v := w.join(d)
	ctx := t.Context()
	w.s.check(ctx, v)
	file := filepath.Join(d.home, ".gocker", "turn")
	if _, err := os.Stat(file); err == nil {
		t.Error("a panel that never moved leaves nothing on a server")
	}

	must(t, w.st.SetSetting(ctx, core.SettingTurn, 1)) // the panel arrived on another computer
	w.open()
	now := w.s.get(v.row.ID)
	w.s.check(ctx, now)
	if raw, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(raw)) != "1" || !now.online {
		t.Fatalf("%q, %v, online %v", raw, err, now.online)
	}

	must(t, w.st.SetSetting(ctx, core.SettingTurn, 0)) // the one that stayed behind
	w.open()
	old := w.s.get(v.row.ID)
	w.s.check(ctx, old)
	var e *core.Error
	if _, err := old.link.dialEngine(ctx); !errors.As(err, &e) || e.Code != "server_taken" || old.online {
		t.Fatalf("it still works with the server: %v", err)
	}
	if raw, _ := os.ReadFile(file); strings.TrimSpace(string(raw)) != "1" {
		t.Errorf("it wrote %q", raw)
	}
	seen := w.ok("GET", "/servers", nil)["items"].([]any)[0].(map[string]any)
	if seen["taken"] != true || seen["state"] != "away" {
		t.Errorf("%v", seen)
	}

	// Somebody decides that this one goes on.
	w.ok("POST", "/servers/"+v.row.ID+"/claim", map[string]any{})
	raw, _ := os.ReadFile(file)
	var turn int
	_, err := w.st.Setting(ctx, core.SettingTurn, &turn)
	must(t, err)
	if !old.online || old.link.isTaken() || strings.TrimSpace(string(raw)) != "2" || turn != 2 {
		t.Errorf("online %v, file %q, turn %d", old.online, raw, turn)
	}
}

// Docker's folder can lie on a disk of its own; the fuller one is the one to know about.
func TestDiskOfDocker(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("no df")
	}
	_, line, _ := strings.Cut(factsScript, "say disk ")
	line, _, _ = strings.Cut(line, "\n")
	run := `df() { printf 'Filesystem 1024-blocks Used Available Capacity Mounted\n/dev/a 1000 100 850 11%% /\n/dev/b 4000000000 3500000000 300000000 93%% /var/lib/docker\n'; }; printf %s ` + line
	out, err := exec.Command("sh", "-c", run).Output()
	if err != nil || string(out) != "4000000000 3700000000" {
		t.Errorf("%q %v", out, err)
	}
}
