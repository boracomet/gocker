package runtime

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/boracomet/gocker/internal/core"
)

func logText(t *testing.T, p *Process, id string) string {
	t.Helper()
	r, err := p.Logs(context.Background(), id, core.LogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	text, _ := io.ReadAll(r)
	return string(text)
}

func gone(pid int32) bool {
	st, err := (&process.Process{Pid: pid}).Status()
	return err != nil || slices.Contains(st, process.Zombie)
}

// A shell ends at once when it is asked to. The program it started still has the whole grace time.
func TestGraceOutlivesTheShell(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("there is no polite request without a shared console")
	}
	p := newTestProcess(t, t.TempDir())
	in := buildAndStart(t, p, testApp(self("save")+"; true"))
	eventually(t, "it is ready", func() bool { return strings.Contains(logText(t, p, in.ID), "ready") })
	began := time.Now()
	if err := p.Stop(context.Background(), in.ID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if text := logText(t, p, in.ID); !strings.Contains(text, "saved") {
		t.Errorf("killed while it was saving:\n%s", text)
	}
	if took := time.Since(began); took >= 5*time.Second {
		t.Errorf("waited %s although everything had ended", took)
	}

	// The time is limited for those programs too.
	in = buildAndStart(t, p, testApp(self("deaf")+"; true"))
	eventually(t, "it is ready", func() bool { return strings.Contains(logText(t, p, in.ID), "ready") })
	leader := p.items[in.ID].child.group.leader()
	began = time.Now()
	if err := p.Stop(context.Background(), in.ID, 200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took < 200*time.Millisecond || took > 4*time.Second {
		t.Errorf("took %s", took)
	}
	eventually(t, "nothing is left", func() bool { return len(groupPIDs(context.Background(), leader)) == 0 })
}

// Programs that start their own session are not in the group any more, but they still belong to the app.
func TestStopReachesOtherSessions(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the job object holds everything there")
	}
	for name, stop := range map[string]func(*Process, string) error{
		"stop":   func(p *Process, id string) error { return p.Stop(context.Background(), id, 5*time.Second) },
		"remove": func(p *Process, id string) error { return p.Remove(context.Background(), id) },
	} {
		p := newTestProcess(t, t.TempDir())
		in := buildAndStart(t, p, testApp(self("session")))
		child := childPID(t, p, in.ID)
		if err := stop(p, in.ID); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the other session is gone after "+name, func() bool { return gone(child) })
	}
}

// The first program of "gunicorn --daemon" ends at once. When it does so while the app is being stopped, the clean-up
// after it is over before the daemon has been found.
func TestStopReachesDaemons(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the job object holds everything there")
	}
	for _, grace := range []time.Duration{0, 5 * time.Second} {
		dir := t.TempDir()
		cmd := shellCommand(self("daemon"))
		cmd.Dir = dir
		var out bytes.Buffer
		c, err := startChild(cmd, &out, func() string { return dir })
		if err != nil {
			t.Fatal(err)
		}
		<-c.exited
		daemon := pidIn(out.String())
		if daemon == 0 || gone(daemon) {
			t.Fatalf("no daemon: %q", out.String())
		}
		c.end(grace)
		eventually(t, "the daemon is gone", func() bool { return gone(daemon) })
	}
}

// The first program may end by itself in the moment in which the app is stopped. What it left behind is stopped all the same.
func TestEndAfterTheFirstProgram(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the job object holds everything there")
	}
	for _, grace := range []time.Duration{0, 5 * time.Second} {
		dir := t.TempDir()
		cmd := shellCommand(self("daemon"))
		cmd.Dir = dir
		var out bytes.Buffer
		c, err := startChild(cmd, &out, func() string { return dir })
		if err != nil {
			t.Fatal(err)
		}
		<-c.exited
		child := pidIn(out.String())
		if child <= 0 || gone(child) {
			t.Fatalf("no daemon: %q", out.String())
		}
		c.end(grace)
		eventually(t, "the daemon is gone after "+grace.String(), func() bool { return gone(child) })
	}
}

func TestNoTerminalForPrograms(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("there is no /dev/tty")
	}
	p := newTestProcess(t, t.TempDir())
	in := buildAndStart(t, p, testApp(self("sleep")))
	pid := p.items[in.ID].child.group.leader()
	if sid := sessionOf(pid); sid != pid {
		t.Errorf("the app is in session %d of the panel, whose terminal it could wait for", sid)
	}
	if hostEnv()["GIT_TERMINAL_PROMPT"] != "0" {
		t.Error("git may ask for a password")
	}
}

func TestPortInUseIsNotTaken(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if !answers(port) {
		t.Error("a program that listens was not noticed")
	}
	if got, err := freePort(port); err != nil || got == port || got == 0 {
		t.Errorf("got port %d %v", got, err)
	}
	l.Close()
	if answers(port) {
		t.Error("nobody listens any more")
	}
	if got, err := freePort(port); err != nil || got != port {
		t.Errorf("a free port was not kept: %d %v", got, err)
	}
}

// While the machine goes down, apps end together with the panel. That is no crash.
func TestHoldRestarts(t *testing.T) {
	p := newTestProcess(t, t.TempDir())
	p.minDelay, p.maxDelay = 50*time.Millisecond, 50*time.Millisecond
	in := buildAndStart(t, p, testApp(self("serve")))
	eventually(t, "it answers", func() bool { return reachable(in.Addr) })
	p.HoldRestarts()
	p.HoldRestarts() // twice is fine
	get(t, "http://"+in.Addr+"/crash")
	eventually(t, "it ended", func() bool { return !p.state(t, in.ID).Running })
	time.Sleep(150 * time.Millisecond)
	if s := p.state(t, in.ID); s.Running || s.Restarts != 0 {
		t.Errorf("started again while the panel is ending: %+v", s)
	}
	closed := make(chan struct{})
	go func() { p.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("Close hangs")
	}
}

// A panel that was killed leaves programs behind whose first one, often a shell, has ended already.
func TestLeftoversWithoutTheirLeader(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the job object ends everything there")
	}
	dir := t.TempDir()
	release := filepath.Join(dir, "releases", "app_1", "1")
	if err := os.MkdirAll(release, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"deaf", "sleep"} {
		for _, leaderGone := range []bool{true, false} {
			cmd := shellCommand(self("child-"+mode) + "; true")
			cmd.Dir = release
			out, err := os.Create(filepath.Join(t.TempDir(), "out"))
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stdout = out
			g, err := startGroup(cmd)
			if err != nil {
				t.Fatal(err)
			}
			go cmd.Wait()
			var child int32
			eventually(t, "the child runs", func() bool {
				raw, _ := os.ReadFile(out.Name())
				child = pidIn(string(raw))
				return child > 0 && strings.Contains(string(raw), "ready")
			})
			out.Close()
			start, err := systemStart(g.leader())
			if err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(filepath.Join(dir, "instances", "x.json"), leftover{PID: g.leader(), Start: start, Dir: release}); err != nil {
				t.Fatal(err)
			}
			if leaderGone {
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				eventually(t, "the shell ended", func() bool { return gone(int32(g.leader())) })
			}
			q := &Process{dir: dir, leftoverGrace: 200 * time.Millisecond}
			if err := q.endLeftovers(); err != nil {
				t.Fatal(err)
			}
			eventually(t, mode+": the child is gone", func() bool { return gone(child) })
		}
	}
}

func TestReleasesWithoutNoteAreSwept(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"releases/app_1/1/a": "x", "releases/app_1/1.json": "{}", // whole
		"releases/app_1/2/a":    "x",  // the panel was killed while it was built
		"releases/app_2/7/a":    "x",  // the only one of its app
		"releases/app_3/1.json": "{}", // its folder is gone
	})
	newTestProcess(t, dir)
	var left []string
	for _, pattern := range []string{"*", "*/*"} {
		found, _ := filepath.Glob(filepath.Join(dir, "releases", filepath.FromSlash(pattern)))
		for _, f := range found {
			rel, _ := filepath.Rel(filepath.Join(dir, "releases"), f)
			left = append(left, filepath.ToSlash(rel))
		}
	}
	if !slices.Equal(left, []string{"app_1", "app_1/1", "app_1/1.json"}) {
		t.Errorf("left %q", left)
	}
}

// Go's module cache, for example, is write-protected.
func TestProtectedFoldersAreRemoved(t *testing.T) {
	p := newTestProcess(t, t.TempDir())
	src := writeFiles(t, t.TempDir(), map[string]string{"a": "x"})
	app := testApp("x")
	app.BuildCmd = self("protect")
	artifact, err := p.Build(context.Background(), core.BuildRequest{App: app, Number: 1, Dir: src}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveArtifact(context.Background(), artifact); err != nil {
		t.Error(err)
	}
	app.BuildCmd = self("protect") + " && " + self("exit")
	if _, err = p.Build(context.Background(), core.BuildRequest{App: app, Number: 2, Dir: src}, io.Discard); err == nil {
		t.Error("the build did not fail")
	}
	if left, _ := filepath.Glob(filepath.Join(p.dir, "releases", "*", "*")); len(left) != 0 {
		t.Errorf("left %q", left)
	}
}
