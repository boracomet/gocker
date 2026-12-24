package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

// fake is a machine: Docker answers as soon as something opened it.
type fake struct {
	mu    sync.Mutex
	st    core.DriverStatus
	bound string
	ran   []string
	fail  string // the command that does not work
	never bool   // opening does not help
}

func (f *fake) Bound() string { return f.bound }

func (f *fake) Status(context.Context) core.DriverStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

func (f *fake) exec(_ context.Context, out *job, env []string, name string, args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := strings.Join(append(append([]string{filepath.Base(name)}, args...), env...), " ")
	f.ran = append(f.ran, line)
	if f.fail != "" && strings.Contains(line, f.fail) {
		_, _ = io.WriteString(out, "no: "+f.fail)
		return errors.New("exit status 1")
	}
	switch filepath.Base(name) {
	case "ditto":
		return os.MkdirAll(filepath.Join(args[1], "Contents"), 0o755)
	case "open", "sh":
		f.st.Available = !f.never
	case "powershell.exe":
		f.st.Available = strings.Contains(line, runProgram)
	}
	return nil
}

func (f *fake) Record(context.Context, *core.Principal, string, string, string, map[string]any) {}

func start(t *testing.T, f *fake, goos string) (*Service, func(method, path, body string) (int, view)) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "a program") }))
	t.Cleanup(files.Close)
	if f.st.State == "" {
		f.st = core.DriverStatus{State: core.EngineMissing, Problem: core.T("Docker is not there.", "Docker yok.")}
	}
	s := New(Options{Driver: f, Audit: f, Confirm: func(*gin.Context) {}, DataDir: t.TempDir()})
	s.goos, s.goarch, s.root, s.apps, s.home, s.exec, s.pause, s.limit = goos, arm, false, t.TempDir(), t.TempDir(), f.exec, time.Millisecond, time.Second
	s.client = files.Client()
	s.client.Transport.(*http.Transport).DialTLSContext = nil
	s.client.Transport = toServer{files.Listener.Addr().String(), s.client.Transport}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	for s.running() == nil {
		time.Sleep(time.Millisecond)
	}
	e := gin.New()
	g := e.Group("/engine")
	g.GET("", s.get)
	g.POST("/open", s.open)
	g.POST("/install", s.install)
	g.DELETE("/job", s.cancel)
	return s, func(method, path, body string) (int, view) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/engine"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		e.ServeHTTP(w, r)
		var v view
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		return w.Code, v
	}
}

func (s *Service) running() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.run
}

// toServer sends every request to the test server, whatever address it names.
type toServer struct {
	addr string
	next http.RoundTripper
}

func (x toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Host = x.addr
	return x.next.RoundTrip(r)
}

func ended(t *testing.T, call func(method, path, body string) (int, view)) view {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if _, v := call("GET", "", ""); v.Job != nil && !v.Job.Running {
			return v
		}
	}
	t.Fatal("the work does not end")
	return view{}
}

func ids(v view) string {
	var out []string
	for _, x := range v.Choices {
		out = append(out, x.ID)
	}
	return strings.Join(out, " ")
}

func empty(t *testing.T, dir string) {
	t.Helper()
	if left, _ := os.ReadDir(dir); len(left) > 0 {
		t.Errorf("%s still holds %v", dir, left)
	}
}

func TestInstallOnMac(t *testing.T) {
	f := &fake{}
	s, call := start(t, f, "darwin")
	if _, v := call("GET", "", ""); ids(v) != "docker orbstack" || v.Choices[0].Installed {
		t.Fatalf("offered: %+v", v)
	}
	if code, _ := call("POST", "/open", `{"id":"orbstack"}`); code != http.StatusConflict {
		t.Errorf("a missing program can be opened: %d", code)
	}
	if code, v := call("POST", "/install", `{"id":"orbstack"}`); code != http.StatusOK || v.Job == nil {
		t.Fatalf("install: %d %+v", code, v)
	}
	if v := ended(t, call); !v.Available || v.Job.Problem.EN != "" || ids(v) != "" {
		t.Errorf("after installing: %+v %+v", v, v.Job)
	}
	if !exists(filepath.Join(s.apps, "OrbStack.app", "Contents")) {
		t.Error("the program is not there")
	}
	var order []string
	for _, line := range f.ran {
		order = append(order, strings.Join(strings.Fields(line)[:2], " "))
	}
	if want := []string{"hdiutil attach", "ditto", "codesign --verify", "spctl --assess", "open", "hdiutil detach"}; !slices.EqualFunc(order, want, strings.HasPrefix) {
		t.Errorf("ran %q", f.ran)
	}
	if !strings.Contains(strings.Join(f.ran, "\n"), `subject.OU] = "HUAQ24HBR6"`) {
		t.Error("the maker is not checked")
	}
	empty(t, s.o.DataDir)
	if left, _ := filepath.Glob(filepath.Join(s.apps, ".gocker-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestForeignProgramIsThrownAway(t *testing.T) {
	for _, tool := range []string{"codesign", "spctl"} {
		f := &fake{fail: tool}
		s, call := start(t, f, "darwin")
		call("POST", "/install", `{"id":"docker"}`)
		if v := ended(t, call); v.Job.Problem.EN != errNotGenuine.Message.EN || !strings.Contains(v.Job.Output, "no: "+tool) || ids(v) != "docker orbstack" {
			t.Errorf("%s: %+v", tool, v.Job)
		}
		empty(t, s.apps)
		empty(t, s.o.DataDir)
		if strings.Contains(strings.Join(f.ran, "\n"), "\nopen") {
			t.Error("it was opened")
		}
	}
}

func TestOpenOnMac(t *testing.T) {
	f := &fake{st: core.DriverStatus{State: core.EngineStopped}}
	s, call := start(t, f, "darwin")
	path := filepath.Join(s.apps, "Docker.app")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, v := call("GET", "", ""); ids(v) != "docker" || !v.Choices[0].Installed {
		t.Fatalf("offered: %+v", v)
	}
	if code, _ := call("POST", "/install", `{"id":"docker"}`); code != http.StatusConflict {
		t.Errorf("it would be installed twice: %d", code)
	}
	call("POST", "/open", `{"id":"docker"}`)
	if v := ended(t, call); !v.Available || !slices.Equal(f.ran, []string{"open " + path}) {
		t.Errorf("%+v, ran %q", v, f.ran)
	}
}

func TestItDoesNotAnswer(t *testing.T) {
	f := &fake{never: true, st: core.DriverStatus{State: core.EngineStopped}}
	s, call := start(t, f, "darwin")
	_ = os.Mkdir(filepath.Join(s.apps, "OrbStack.app"), 0o755)
	s.limit = 20 * time.Millisecond
	call("POST", "/open", `{"id":"orbstack"}`)
	if v := ended(t, call); !strings.Contains(v.Job.Problem.EN, "OrbStack does not answer yet") {
		t.Errorf("%+v", v.Job)
	}
	s.limit = time.Minute
	call("POST", "/open", `{"id":"orbstack"}`)
	if code, _ := call("POST", "/open", `{"id":"orbstack"}`); code != http.StatusConflict {
		t.Errorf("it runs twice: %d", code)
	}
	call("DELETE", "/job", "")
	if v := ended(t, call); v.Job.Problem.EN != errStopped.Message.EN {
		t.Errorf("after stopping: %+v", v.Job)
	}
}

func TestWhoIsOffered(t *testing.T) {
	stopped := core.DriverStatus{State: core.EngineStopped}
	for name, x := range map[string]struct {
		goos  string
		st    core.DriverStatus
		set   func(*Service, *fake)
		there []string
		want  string
	}{
		"a service of the whole Mac": {"darwin", stopped, func(s *Service, _ *fake) { s.root = true }, nil, ""},
		"an address set by hand":     {"darwin", stopped, func(s *Service, _ *fake) { s.o.Fixed = true }, nil, ""},
		"both are there":             {"darwin", stopped, nil, []string{"Docker.app", "OrbStack.app"}, "docker orbstack"},
		"the panel uses OrbStack":    {"darwin", stopped, func(_ *Service, f *fake) { f.bound = "unix:///u/.orbstack/run/docker.sock" }, []string{"Docker.app", "OrbStack.app"}, "orbstack"},
		"a service on Windows":       {"windows", stopped, func(s *Service, _ *fake) { s.o.Hidden = true }, nil, ""},
		"Windows":                    {"windows", stopped, nil, nil, "docker"},
		"Linux without rights":       {"linux", stopped, nil, nil, ""},
		"Linux":                      {"linux", stopped, func(s *Service, _ *fake) { s.root = true }, nil, "docker"},
		"FreeBSD":                    {"freebsd", stopped, func(s *Service, _ *fake) { s.root = true }, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{st: x.st}
			s, call := start(t, f, x.goos)
			for _, app := range x.there {
				_ = os.Mkdir(filepath.Join(s.apps, app), 0o755)
			}
			if x.set != nil {
				x.set(s, f)
			}
			if _, v := call("GET", "", ""); ids(v) != x.want {
				t.Errorf("offered %q, want %q", ids(v), x.want)
			}
			f.st.State = ""
			if _, v := call("GET", "", ""); len(v.Choices) > 0 {
				t.Error("something is offered although the trouble is another one")
			}
		})
	}
}

func TestLinuxAndWindows(t *testing.T) {
	f := &fake{}
	s, call := start(t, f, "linux")
	s.root = true
	call("POST", "/install", `{"id":"docker"}`)
	if v := ended(t, call); !v.Available || len(f.ran) != 1 || !strings.HasPrefix(f.ran[0], "sh -c set -e") {
		t.Errorf("%+v, ran %q", v.Job, f.ran)
	}

	f = &fake{}
	s, call = start(t, f, "windows")
	t.Setenv("ProgramFiles", t.TempDir())
	t.Setenv("LOCALAPPDATA", "")
	call("POST", "/install", `{"id":"docker"}`)
	if v := ended(t, call); v.Job.Problem.EN != errNotFinished.Message.EN || len(f.ran) != 2 || !strings.Contains(f.ran[0], "Get-AuthenticodeSignature") {
		t.Errorf("%+v, ran %q", v.Job, f.ran)
	}
	empty(t, s.o.DataDir)
	dir := filepath.Join(os.Getenv("ProgramFiles"), `Docker\Docker`)
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "Docker Desktop.exe"), nil, 0o600)
	call("POST", "/open", `{"id":"docker"}`)
	if v := ended(t, call); !v.Available {
		t.Errorf("%+v, ran %q", v.Job, f.ran)
	}
}

func TestSweep(t *testing.T) {
	f := &fake{}
	s := New(Options{Driver: f, DataDir: t.TempDir()})
	s.goos, s.apps, s.exec = "darwin", t.TempDir(), f.exec
	old := filepath.Join(s.o.DataDir, "engine-1")
	_ = os.MkdirAll(filepath.Join(old, "mount"), 0o755)
	_ = os.MkdirAll(s.stage(old), 0o755)
	_ = os.Mkdir(filepath.Join(s.apps, ".gocker-other"), 0o755) // of another panel on this Mac
	s.sweep(t.Context())
	empty(t, s.o.DataDir)
	if left, _ := os.ReadDir(s.apps); len(left) != 1 || left[0].Name() != ".gocker-other" {
		t.Errorf("left: %v", left)
	}
}

func TestOnlyHTTPS(t *testing.T) {
	r := httptest.NewRequest("GET", "http://example.org/x", nil)
	if onlyHTTPS(r, nil) == nil {
		t.Error("it follows to an open address")
	}
	r = httptest.NewRequest("GET", "https://example.org/x", nil)
	if err := onlyHTTPS(r, nil); err != nil {
		t.Error(err)
	}
}
