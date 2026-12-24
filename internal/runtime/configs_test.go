package runtime

import (
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestDockerConfigs(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	i := ownImage(panelOf(t, d), "app_1")
	i.Config.WorkingDir = "/app/web"
	f.images[appImage] = i
	s := dockerSpec()
	s.Files = []core.ConfigFile{{Path: "/etc/nginx/nginx.conf", Content: "worker_processes 1;"}, {Path: "config/app.toml", Content: "a = 'ş'"}, {Path: "/docker-entrypoint.d/1.sh", Content: "#!/bin/sh\ntrue\n"}}
	want := map[string]string{"0644 /etc/nginx/nginx.conf": "worker_processes 1;", "0644 /app/web/config/app.toml": "a = 'ş'", "0755 /docker-entrypoint.d/1.sh": "#!/bin/sh\ntrue\n"}
	f.logs = func(http.ResponseWriter, *http.Request) {}
	for name, start := range map[string]func() error{
		"start":  func() error { _, err := d.Start(bg, s); return err },
		"before": func() error { _, err := d.Prepare(bg, s, "true", io.Discard); return err },
		"trial":  func() error { _, _, err := d.Sandbox(bg, s); return err },
	} {
		clear(f.configs)
		if err := start(); err != nil || !maps.Equal(f.configs, want) {
			t.Errorf("%s: %v %v", name, err, f.configs)
		}
	}

	n := len(f.containers)
	f.putError = `cannot overwrite directory "/etc/nginx/nginx.conf" with non-directory "/"`
	var e *core.Error
	if _, err := d.Start(bg, s); !errors.As(err, &e) || e.Code != "folder_in_way" || !strings.Contains(e.Message.EN, "/etc/nginx/nginx.conf") || len(f.containers) != n {
		t.Errorf("%v, %d containers left", err, len(f.containers)-n)
	}
	f.putError = ""
	for _, bad := range []string{"", "/", "../x", "/a/../b", `C:\x`, "a\x00b"} {
		s.Files = []core.ConfigFile{{Path: bad}}
		if _, err := d.Start(bg, s); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestProcessConfigs(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the commands here are for a Unix shell")
	}
	p := newTestProcess(t, t.TempDir())
	src, outside := t.TempDir(), t.TempDir()
	for name, text := range map[string]string{"app.toml": "from the code", "config/keep.txt": "keep"} {
		if err := errors.Join(os.MkdirAll(filepath.Join(src, filepath.Dir(name)), 0o755), os.WriteFile(filepath.Join(src, name), []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	app := testApp("sleep 100")
	app.Driver = core.DriverProcess
	artifact, err := p.Build(bg, core.BuildRequest{App: app, DeploymentID: "dep_1", Number: 1, Dir: src}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	s := core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: artifact, Files: []core.ConfigFile{
		{Path: "app.toml", Content: "from the panel"}, {Path: "config/deep/run.sh", Content: "#!/bin/sh\necho ran\n"},
	}}
	run := func(cmd, want string) {
		t.Helper()
		var out strings.Builder
		if code, err := p.Prepare(bg, s, cmd, &out); err != nil || code != 0 || out.String() != want {
			t.Errorf("%s: %d %v %q", cmd, code, err, out.String())
		}
	}
	run("cat app.toml; ./config/deep/run.sh; cat config/keep.txt", "from the panelran\nkeep\n")
	dir, _, err := p.release(artifact)
	if err != nil {
		t.Fatal(err)
	}
	was, _ := os.Stat(filepath.Join(dir, "app.toml"))
	run("true", "")
	if now, _ := os.Stat(filepath.Join(dir, "app.toml")); !os.SameFile(was, now) {
		t.Error("written again without a reason")
	}
	if was.Mode().Perm() != 0o600 {
		t.Errorf("other people of the machine can read it: %v", was.Mode())
	}
	s.Files[0].Content = "changed"
	run("cat app.toml; ls config/deep", "changedrun.sh\n") // and nothing half-written lies around

	// A folder is in the way, and a link leads out of the release.
	var e *core.Error
	s.Files = []core.ConfigFile{{Path: "config", Content: "x"}}
	if _, err := p.Start(bg, s); !errors.As(err, &e) || e.Code != "folder_in_way" {
		t.Error(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	s.Files = []core.ConfigFile{{Path: "out/evil", Content: "x"}}
	if _, err := p.Start(bg, s); err == nil {
		t.Error("a link led out of the folder")
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Errorf("%v", left)
	}
	s.Files = []core.ConfigFile{{Path: "/etc/evil", Content: "x"}}
	if _, err := p.Start(bg, s); err == nil {
		t.Error("a full path was accepted")
	}
}
