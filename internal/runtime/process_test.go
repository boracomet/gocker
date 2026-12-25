package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/boracomet/gocker/internal/core"
)

func newTestProcess(t *testing.T, dir string) *Process {
	t.Helper()
	p, err := NewProcess(dir)
	if err != nil {
		t.Fatal(err)
	}
	p.minDelay, p.maxDelay, p.sampleGap = 10*time.Millisecond, 80*time.Millisecond, 20*time.Millisecond
	t.Cleanup(p.Close)
	return p
}

func testApp(run string) core.App {
	return core.App{ID: "app_1", Slug: "blog", Port: 3000, RunCmd: run}
}

func buildAndStart(t *testing.T, p *Process, app core.App, volumes ...core.Volume) core.Instance {
	t.Helper()
	artifact, err := p.Build(context.Background(), core.BuildRequest{App: app, DeploymentID: "dep_1", Number: 1, Dir: t.TempDir()}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	in, err := p.Start(context.Background(), core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: artifact, Volumes: volumes,
		Env: []core.EnvVar{{Key: "COLOR", Value: "blue"}, {Key: "PORT", Value: "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func (p *Process) state(t *testing.T, id string) core.Instance {
	t.Helper()
	all, err := p.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range all {
		if in.ID == id {
			return in
		}
	}
	return core.Instance{}
}

func TestProcessLifecycle(t *testing.T) {
	t.Setenv("GOCKER_SECRET", "panel secret")
	t.Setenv("SOME_TOKEN", "panel token")
	ctx := context.Background()
	p := newTestProcess(t, t.TempDir())
	in := buildAndStart(t, p, testApp(self("serve")), core.Volume{Name: "my-data", Path: "/data"})
	if !strings.HasPrefix(in.Addr, "127.0.0.1:") || !in.Running || in.AppID != "app_1" || in.DeploymentID != "dep_1" || in.StartedAt == 0 {
		t.Fatalf("%+v", in)
	}
	eventually(t, "the app answers", func() bool { return reachable(in.Addr) })
	_, body := get(t, "http://"+in.Addr)
	env := strings.Split(body, "\n")
	volume := filepath.Join(p.dir, "volumes", "app_1", "my-data")
	for _, want := range []string{"COLOR=blue", "HOST=127.0.0.1", "PORT=" + in.Addr[len("127.0.0.1:"):], "GOCKER_VOLUME_MY_DATA=" + volume} {
		if !slices.Contains(env, want) {
			t.Errorf("the app does not see %s", want)
		}
	}
	if strings.Contains(body, "panel") {
		t.Error("the app sees the panel's own variables")
	}
	if st, err := os.Stat(volume); err != nil || !st.IsDir() {
		t.Errorf("no folder for the volume: %v", err)
	}
	if err := p.RemoveVolume(ctx, "app_1", "my-data"); err == nil {
		t.Error("deleted storage that is in use")
	}
	if err := p.RemoveArtifact(ctx, "app_1/1"); err == nil {
		t.Error("deleted a release that is in use")
	}
	st, err := p.Stats(ctx, in.ID)
	if err != nil || st.MemoryBytes == 0 || st.CPUPercent < 0 {
		t.Errorf("stats %+v %v", st, err)
	}

	// A crash: the same address answers again.
	get(t, "http://"+in.Addr+"/crash")
	eventually(t, "it runs again", func() bool {
		s := p.state(t, in.ID)
		return s.Running && s.Restarts == 1 && s.Addr == in.Addr && reachable(in.Addr)
	})
	if got := p.state(t, in.ID).ExitCode; got != 7 {
		t.Errorf("exit code %d", got)
	}

	if err := p.Stop(ctx, in.ID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if s := p.state(t, in.ID); s.Running || s.ID == "" || reachable(in.Addr) {
		t.Errorf("still there after stop: %+v", s)
	}
	if left, _ := filepath.Glob(filepath.Join(p.dir, "instances", "*.json")); len(left) != 0 {
		t.Errorf("notes about programs that ended: %q", left)
	}
	again, err := p.StartExisting(ctx, in.ID)
	if err != nil || !again.Running {
		t.Fatalf("%+v %v", again, err)
	}
	eventually(t, "it answers after a new start", func() bool { return reachable(again.Addr) })

	logs, err := p.Logs(ctx, in.ID, core.LogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	text, _ := io.ReadAll(logs)
	if strings.Count(string(text), "serving on") < 2 || !strings.Contains(string(text), "exit code 7") {
		t.Errorf("log: %s", text)
	}

	if err := p.Remove(ctx, in.ID); err != nil {
		t.Fatal(err)
	}
	if err := p.Remove(ctx, in.ID); err != nil {
		t.Errorf("removing twice: %v", err)
	}
	if reachable(again.Addr) || p.state(t, in.ID).ID != "" {
		t.Error("still there after removal")
	}
	if left, _ := os.ReadDir(filepath.Join(p.dir, "instances")); len(left) != 0 {
		t.Errorf("%d files left", len(left))
	}
	if _, err := p.StartExisting(ctx, in.ID); err != core.ErrNotFound {
		t.Errorf("got %v", err)
	}
	if err := p.RemoveArtifact(ctx, "app_1/1"); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(p.dir, "releases", "app_1")); !os.IsNotExist(err) {
		t.Errorf("the release is still there: %v", err)
	}
	if _, err := os.Stat(volume); err != nil {
		t.Error("removing an instance touched its storage")
	}
	if err := p.RemoveVolume(ctx, "app_1", "my-data"); err != nil {
		t.Error(err)
	}
}

func TestProcessRestartsWithGrowingDelay(t *testing.T) {
	p := newTestProcess(t, t.TempDir())
	p.maxDelay = time.Minute // an app that lives longer starts over with a short delay; a busy machine needs a while just to start it
	in := buildAndStart(t, p, testApp(self("exit")))
	eventually(t, "it was tried several times", func() bool { return p.state(t, in.ID).Restarts >= 4 })
	if err := p.Stop(context.Background(), in.ID, time.Second); err != nil {
		t.Fatal(err)
	}
	s := p.state(t, in.ID)
	if s.Running {
		t.Errorf("%+v", s)
	}
	text := logText(t, p, in.ID)
	for _, want := range []string{"exit code 3, starting again in 10ms", "again in 20ms", "again in 40ms", "again in 80ms"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	if n := p.state(t, in.ID).Restarts; n != s.Restarts {
		t.Error("it was started again after stop")
	}
}

// childPID waits for the "parent" helper to say which child it started.
func childPID(t *testing.T, p *Process, id string) int32 {
	t.Helper()
	pid := int32(0)
	eventually(t, "the child runs", func() bool {
		logs, err := p.Logs(context.Background(), id, core.LogOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer logs.Close()
		text, _ := io.ReadAll(logs)
		pid = pidIn(string(text))
		return pid > 0
	})
	return pid
}

func pidIn(text string) int32 {
	_, after, _ := strings.Cut(text, "child ")
	pid, _ := strconv.Atoi(strings.TrimSpace(strings.SplitN(after, "\n", 2)[0]))
	return int32(pid)
}

func TestProcessStopReachesChildren(t *testing.T) {
	p := newTestProcess(t, t.TempDir())
	app := testApp(self("parent"))
	app.Port = 0
	in := buildAndStart(t, p, app)
	if in.Addr != "" {
		t.Errorf("an app without a port has the address %q", in.Addr)
	}
	child := childPID(t, p, in.ID)
	if ids := groupPIDs(context.Background(), p.items[in.ID].child.group.leader()); !slices.Contains(ids, child) {
		t.Errorf("the child is not counted: %v", ids)
	}
	if err := p.Stop(context.Background(), in.ID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the child is gone", func() bool { ok, _ := process.PidExists(child); return !ok })
}

func TestProcessKillsAfterGrace(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("there is no polite request to ignore")
	}
	p := newTestProcess(t, t.TempDir())
	in := buildAndStart(t, p, testApp(self("deaf")))
	eventually(t, "it is ready", func() bool {
		return strings.Contains(logText(t, p, in.ID), "ready")
	})
	began := time.Now()
	if err := p.Stop(context.Background(), in.ID, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took < 100*time.Millisecond || took > 5*time.Second {
		t.Errorf("took %s", took)
	}
	// Some shells replace themselves with the app (137, killed). Others stay in front of it and do leave when asked (143).
	if s := p.state(t, in.ID); s.Running || s.ExitCode != 137 && s.ExitCode != 143 {
		t.Errorf("%+v", s)
	}
}

// After a crash of the panel the next run ends what is left, but never a stranger with the same number.
func TestProcessLeftovers(t *testing.T) {
	run := func() *exec.Cmd {
		c := shellCommand(self("sleep"))
		g, err := startGroup(c)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { g.kill(); g.close() })
		return c
	}
	ours, stranger := run(), run()
	ended := make(chan struct{})
	go func() { _ = ours.Wait(); close(ended) }()
	strangerEnded := make(chan struct{})
	go func() { _ = stranger.Wait(); close(strangerEnded) }()

	dir := t.TempDir()
	note := func(name string, pid int, other string) {
		at, err := systemStart(pid)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(dir, "instances", name), leftover{PID: pid, Start: at + other, Dir: filepath.Join(dir, "releases", "app_1", "1")}); err != nil {
			t.Fatal(err)
		}
	}
	note("a.json", ours.Process.Pid, "")
	note("b.json", stranger.Process.Pid, "0")
	writeFiles(t, dir, map[string]string{"instances/a.log": "x", "instances/prc_old.app_1.dep_1.log.1": "one\n", "instances/prc_old.app_1.dep_1.log": "two\n", "instances/c.json": "not json", "instances/d.json": `{"pid":1,"start":"1"}`})
	p := newTestProcess(t, dir)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("the leftover still runs")
	}
	select {
	case <-strangerEnded:
		t.Error("a program with another start time was ended")
	default:
	}
	if all, _ := p.List(context.Background()); len(all) != 0 {
		t.Errorf("%+v", all)
	}
	var said []string
	for range 2 { // the second time there is nothing left
		p.EarlierLogs(context.Background(), func(id, appID, deploymentID string, log io.Reader) {
			b, _ := io.ReadAll(log)
			said = append(said, id+" "+appID+" "+deploymentID+": "+string(b))
		})
	}
	if len(said) != 1 || said[0] != "prc_old app_1 dep_1: one\ntwo\n" {
		t.Errorf("what the earlier run wrote: %q", said)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "instances")); len(left) != 0 {
		t.Errorf("%d files left", len(left))
	}
}

func TestProcessBuild(t *testing.T) {
	t.Setenv("GOCKER_SECRET", "panel secret")
	ctx := context.Background()
	p := newTestProcess(t, t.TempDir())
	src := writeFiles(t, t.TempDir(), map[string]string{"web/run.sh": "hi", "web/.git/config": "token", "web/sub/a.txt": "a", "other.txt": "x"})
	app := testApp("./run.sh")
	app.RootDir, app.BuildCmd = "web", self("make")
	var log bytes.Buffer
	artifact, err := p.Build(ctx, core.BuildRequest{App: app, DeploymentID: "dep_1", Number: 12, Dir: src, Env: map[string]string{"API": "https://x"}}, &log)
	if err != nil || artifact != "app_1/12" {
		t.Fatalf("%q %v\n%s", artifact, err, log.String())
	}
	dir := filepath.Join(p.dir, "releases", "app_1", "12")
	built, _ := os.ReadFile(filepath.Join(dir, "built.txt"))
	if !strings.Contains(string(built), "API=https://x") || !strings.Contains(string(built), "cwd=12") || strings.Contains(string(built), "panel secret") {
		t.Errorf("the build command saw\n%s", built)
	}
	if !strings.Contains(log.String(), "\nbuilding 100%\n") {
		t.Errorf("log: %q", log.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "sub", "a.txt")); string(b) != "a" {
		t.Error("the source was not copied")
	}
	for _, gone := range []string{".git", "other.txt"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); err == nil {
			t.Errorf("%s was copied", gone)
		}
	}

	app.BuildCmd = self("exit")
	_, err = p.Build(ctx, core.BuildRequest{App: app, Number: 13, Dir: src}, &log)
	wantCode(t, err, "build_failed")
	if _, err := os.Stat(filepath.Join(p.dir, "releases", "app_1", "13")); !os.IsNotExist(err) {
		t.Error("a failed build left its folder")
	}
	if !strings.Contains(log.String(), "bye\n") {
		t.Error("the output of a failed build is missing")
	}

	app.BuildCmd = self("sleep")
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := p.Build(short, core.BuildRequest{App: app, Number: 14, Dir: src}, io.Discard); err != context.DeadlineExceeded {
		t.Errorf("a cancelled build ended with %v", err)
	}

	app.RootDir = "../.."
	_, err = p.Build(ctx, core.BuildRequest{App: app, Number: 15, Dir: src}, io.Discard)
	wantCode(t, err, "bad_root_dir")
	_, err = p.Pull(ctx, "nginx:1", io.Discard)
	wantCode(t, err, "needs_containers")
}

func TestProcessRefusesForeignNames(t *testing.T) {
	ctx := context.Background()
	p := newTestProcess(t, t.TempDir())
	writeFiles(t, p.dir, map[string]string{"keep/1/x": "x"})
	for _, bad := range []string{"", "app_1", "../keep/1", "app_1/../../keep/1", "app_1/0", "app_1/01", "app_1/-1", "app_1/1/..", "/etc/1", "gocker/blog:1"} {
		if err := p.RemoveArtifact(ctx, bad); err != core.ErrNotFound {
			t.Errorf("RemoveArtifact(%q) = %v", bad, err)
		}
		_, err := p.Start(ctx, core.InstanceSpec{App: testApp("x"), DeploymentID: "dep_1", Artifact: bad})
		wantCode(t, err, "artifact_missing")
	}
	for _, bad := range []string{"", "..", "../../keep", "a/b", ".data.new"} {
		if err := p.RemoveVolume(ctx, "app_1", bad); err != core.ErrNotFound {
			t.Errorf("RemoveVolume(%q) = %v", bad, err)
		}
		if err := p.WriteVolume(ctx, bad, "data", bytes.NewReader(makeTar(t))); err != core.ErrNotFound {
			t.Errorf("WriteVolume(%q) = %v", bad, err)
		}
	}
	if _, err := os.Stat(filepath.Join(p.dir, "keep", "1", "x")); err != nil {
		t.Error("a file outside was deleted")
	}
}

func TestProcessVolumeRoundTrip(t *testing.T) {
	ctx := context.Background()
	p := newTestProcess(t, t.TempDir())
	if _, err := p.ReadVolume(ctx, "app_1", "data"); err != core.ErrNotFound {
		t.Errorf("a missing volume gave %v", err)
	}
	archive := makeTar(t, entry{name: "./", kind: tar.TypeDir}, entry{name: "./db/", kind: tar.TypeDir}, entry{name: "./db/a", body: "1"}, entry{name: "b", body: "2"})
	if err := p.WriteVolume(ctx, "app_1", "data", bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	content := func() []string {
		t.Helper()
		r, err := p.ReadVolume(ctx, "app_1", "data")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		return listTar(t, r)
	}
	if got := content(); !slices.Equal(got, []string{"b=2", "db/", "db/a=1"}) {
		t.Errorf("got %q", got)
	}
	// Broken files must leave the data alone.
	for name, bad := range map[string][]byte{
		"empty": nil, "no archive": []byte(strings.Repeat("hello ", 200)), "cut off": archive[:len(archive)-1500], "cut in a file": archive[:2050], "cut between files": archive[:2048],
		"leaves the folder": makeTar(t, entry{name: "c", body: "3"}, entry{name: "../evil", body: "x"}),
	} {
		wantCode(t, p.WriteVolume(ctx, "app_1", "data", bytes.NewReader(bad)), "bad_archive")
		if got := content(); !slices.Equal(got, []string{"b=2", "db/", "db/a=1"}) {
			t.Errorf("%s: the data changed to %q", name, got)
		}
	}
	if err := p.WriteVolume(ctx, "app_1", "data", bytes.NewReader(makeTar(t, entry{name: "c", body: "3"}))); err != nil {
		t.Fatal(err)
	}
	if got := content(); !slices.Equal(got, []string{"c=3"}) {
		t.Errorf("old files stayed: %q", got)
	}
	if left, _ := os.ReadDir(filepath.Join(p.dir, "volumes", "app_1")); len(left) != 1 {
		t.Errorf("%d folders beside the volume", len(left)-1)
	}
	r, err := p.ReadVolume(ctx, "app_1", "data")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil { // closing without reading must not hang
		t.Error(err)
	}
}

func TestProcessServesPages(t *testing.T) {
	ctx := context.Background()
	p := newTestProcess(t, t.TempDir())
	src := writeFiles(t, t.TempDir(), map[string]string{
		"index.html": "home", "about.html": "about", "docs/index.html": "docs", "app.js": "js", ".env": "secret", ".well-known/x.txt": "known",
	})
	app := testApp("")
	artifact, err := p.Build(ctx, core.BuildRequest{App: app, DeploymentID: "dep_1", Number: 1, Dir: src}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	in, err := p.Start(ctx, core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: artifact})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the pages answer", func() bool { return reachable(in.Addr) })
	for path, want := range map[string]string{
		"/": "home", "/about": "about", "/docs": "docs", "/docs/": "docs", "/app.js": "js", "/some/route": "home", "/.well-known/x.txt": "known",
		"/.env": "404\n", "/gone.js": "404\n", "/../../etc/passwd": "home", "/docs/..%2f.env": "404\n",
	} {
		if _, got := get(t, "http://"+in.Addr+path); got != want {
			t.Errorf("%s gave %q", path, got)
		}
	}
}

func TestProcessReleaseNoteSurvives(t *testing.T) {
	p := newTestProcess(t, t.TempDir())
	buildAndStart(t, p, testApp(self("sleep")))
	raw, err := os.ReadFile(filepath.Join(p.dir, "releases", "app_1", "1.json"))
	var note map[string]string
	if err != nil || json.Unmarshal(raw, &note) != nil {
		t.Fatalf("%s %v", raw, err)
	}
	if strings.Contains(string(raw), "blue") {
		t.Error("variables were written to disk")
	}
}
