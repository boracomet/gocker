package runtime

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestEnvFile(t *testing.T) {
	got := string(envFile(map[string]string{"B": "it's $x \\ \"q\"", "A": "plain $x #y", "C": "ends\\", "D": "two\nlines"}))
	want := "A='plain $x #y'\nB=\"it's \\$x \\\\ \\\"q\\\"\"\nC=\"ends\\\\\"\nD='two\nlines'\n"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestPackVersion(t *testing.T) {
	dir := writeFiles(t, t.TempDir(), map[string]string{"compose.yaml": "x", "conf/a": "1", "conf/b": "2", ".git/config": "secret", "web/.git/x": "secret", ".gocker-files": "no"})
	for name, to := range map[string]string{"inside": "conf/a", "conf/up": "../compose.yaml", "out": "../../etc", "full": "/etc/passwd"} {
		if err := os.Symlink(to, filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			t.Skip(err) // Windows without the right to make links
		}
	}
	file := filepath.Join(t.TempDir(), "app_1", "dep_1.tar.gz")
	var log bytes.Buffer
	if err := pack(bg, dir, file, &log); err != nil {
		t.Fatal(err)
	}
	c, err := look(file)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.files, []string{"compose.yaml", "conf/a", "conf/b", "conf/up", "inside"}) || !slices.Contains(c.dirs, "conf") {
		t.Errorf("files %q, folders %q", c.files, c.dirs)
	}
	if !strings.Contains(log.String(), "out") || !strings.Contains(log.String(), "full") {
		t.Errorf("log: %s", log.String())
	}
	if name, err := c.findFile("", ""); err != nil || name != "compose.yaml" {
		t.Errorf("%q %v", name, err)
	}
	_, err = c.findFile("conf", "")
	wantCode(t, err, "no_compose_file")
	_, err = c.findFile("", "deploy.yml")
	wantCode(t, err, "no_compose_file")
	if raw, err := readPacked(file, "conf/b"); err != nil || string(raw) != "2" {
		t.Errorf("%q %v", raw, err)
	}
	was := c.seen("conf")
	if c.seen("nothing") != "" || was == "" || was == c.seen("conf/a") {
		t.Error("the sum of a folder does not tell its content")
	}
	writeFiles(t, dir, map[string]string{"conf/b": "3"})
	if err := pack(bg, dir, file, io.Discard); err != nil {
		t.Fatal(err)
	}
	if now, _ := look(file); now.seen("conf") == was || now.seen("conf/a") != c.seen("conf/a") {
		t.Error("a change of a file is not noticed")
	}
}

// TestUnpackScript runs the script of the workshop with the shell of this machine. The workshop is a Linux container,
// also on Windows, whose own paths the script never sees.
func TestUnpackScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil || goruntime.GOOS == "windows" {
		t.Skip("no shell")
	}
	for _, tool := range []string{"comm", "tar", "sort"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	work, top := t.TempDir(), t.TempDir()
	script := strings.ReplaceAll(unpackScript, workDir+"/", work+"/")
	lay := func(files map[string]string, env map[string]string, own string) {
		t.Helper()
		if err := pack(bg, writeFiles(t, t.TempDir(), files), filepath.Join(work, "tree.tar.gz"), io.Discard); err != nil {
			t.Fatal(err)
		}
		c, err := look(filepath.Join(work, "tree.tar.gz"))
		if err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string]string{"dirs": strings.Join(c.dirs, "\n") + "\n", "files": strings.Join(c.files, "\n") + "\n", "env": string(envFile(env))} {
			if err := os.WriteFile(filepath.Join(work, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if out, err := exec.Command(sh, "-c", script, "sh", top, filepath.Join(top, "app"), own).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	read := func(name string) string {
		raw, err := os.ReadFile(filepath.Join(top, filepath.FromSlash(name)))
		if err != nil {
			return "-"
		}
		return string(raw)
	}
	lay(map[string]string{"app/compose.yaml": "1", "app/conf/a": "1", "app/conf/b": "1", "app/.env": "A=repo"}, map[string]string{"A": "panel"}, "yes")
	if got := read("app/.env"); got != "A=repo\nA='panel'\n" {
		t.Errorf(".env: %q", got)
	}
	writeFiles(t, top, map[string]string{"app/data/kept": "mine"})
	// A container has turned a folder into a link that leads out.
	outside := writeFiles(t, t.TempDir(), map[string]string{"a": "theirs"})
	if err := os.RemoveAll(filepath.Join(top, "app", "conf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(top, "app", "conf")); err != nil {
		t.Skip(err)
	}
	lay(map[string]string{"app/compose.yaml": "2", "app/conf/a": "2"}, map[string]string{"B": "x"}, "no")
	if raw, _ := os.ReadFile(filepath.Join(outside, "a")); string(raw) != "theirs" {
		t.Errorf("a file outside was changed: %q", raw)
	}
	if read("app/compose.yaml") != "2" || read("app/conf/a") != "2" || read("app/conf/b") != "-" || read("app/data/kept") != "mine" || read("app/.env") != "B='x'\n" {
		t.Errorf("after the second version: %q %q %q %q %q", read("app/compose.yaml"), read("app/conf/a"), read("app/conf/b"), read("app/data/kept"), read("app/.env"))
	}
}

func TestLinkScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil || goruntime.GOOS == "windows" {
		t.Skip("no shell")
	}
	top := writeFiles(t, t.TempDir(), map[string]string{"a/b/c": "1"})
	if err := os.Symlink("/etc", filepath.Join(top, "a", "out")); err != nil {
		t.Skip(err)
	}
	for p, good := range map[string]bool{"a/b/c": true, "a/b": true, "a/new/x": true, "a/out": false, "a/out/passwd": false} {
		err := exec.Command(sh, "-c", linkScript, "sh", top, filepath.Join(top, filepath.FromSlash(p))).Run()
		if (err == nil) != good {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestComposeInstance(t *testing.T) {
	c := NewCompose(ComposeOptions{Docker: NewDocker(DockerOptions{Host: "tcp://127.0.0.1:1", Dir: t.TempDir()})})
	app := core.App{ID: "app_1", CurrentID: "dep_1", Port: 80, Compose: core.Compose{Service: "web"}}
	part := func(service string, running bool, code int, ports map[string]string) composePart {
		x := composePart{}
		x.ID, x.Config.Labels = service+"1", labels{labelService: service}
		x.State.Running, x.State.ExitCode, x.State.StartedAt = running, code, x.State.StartedAt.AddDate(2025, 0, 0)
		x.NetworkSettings.Ports = map[string][]struct{ HostIp, HostPort string }{}
		for in, out := range ports {
			x.NetworkSettings.Ports[in+"/tcp"] = []struct{ HostIp, HostPort string }{{"127.0.0.1", out}}
		}
		return x
	}
	serve := map[string][]int{"web": {80}, "api": {9000}}
	web, api, done := part("web", true, 0, map[string]string{"80": "4001", "9000": "4002"}), part("api", true, 0, nil), part("job", false, 0, nil)
	api.HostConfig.NetworkMode = "container:web1" // it answers through the other one
	in := c.instance(app, []composePart{web, api, done}, serve)
	if !in.Running || in.Addr != "127.0.0.1:4001" || in.Ports["api:9000"] != "127.0.0.1:4002" || in.ID != "app_1" || in.DeploymentID != "dep_1" {
		t.Errorf("%+v", in)
	}
	if in = c.instance(app, []composePart{web, part("api", false, 3, nil)}, serve); in.Running || in.ExitCode != 3 || in.Addr == "" {
		t.Errorf("with a dead part: %+v", in)
	}
	if in = c.instance(app, []composePart{part("web", false, 0, nil), api}, serve); in.Running || in.Addr != "" {
		t.Errorf("without the main part: %+v", in)
	}
	app.Compose.Service = ""
	if in = c.instance(app, []composePart{done}, nil); in.Running {
		t.Errorf("only a job that is done: %+v", in)
	}
}

func TestArtifactNames(t *testing.T) {
	c := NewCompose(ComposeOptions{Dir: t.TempDir()})
	for _, a := range []string{"", "nginx", "compose/a", "compose/../x", "compose/a/../b", "compose/a/b/c", "compose//b"} {
		if _, err := c.stored(a); err == nil {
			t.Errorf("%q was accepted", a)
		}
	}
	if _, err := c.stored(composeArtifact("app_1", "dep_1")); err != nil {
		t.Error(err)
	}
}
